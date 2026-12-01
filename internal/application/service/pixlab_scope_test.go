package service

import (
	"context"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/stretchr/testify/require"
)

// pixLabShareServiceStub answers the underlying-share permission check the
// scope resolver performs for cross-tenant public sources.
type pixLabShareServiceStub struct {
	interfaces.KBShareService
	allowed map[string]bool
}

func (s *pixLabShareServiceStub) HasTenantKBPermission(
	_ context.Context, kbID string, _ uint64, _ types.TenantRole, _ types.OrgMemberRole,
) (bool, error) {
	return s.allowed[kbID], nil
}

type scopeFixture struct {
	service *PixLabWorkbenchService
	repo    *pixLabWorkbenchRepoStub
	kb      *pixLabKBServiceStub
	share   *pixLabShareServiceStub
	binding *types.PixLabProjectBinding
}

func newScopeFixture(t *testing.T) *scopeFixture {
	t.Helper()
	binding := &types.PixLabProjectBinding{
		ProjectCode: "PROJECT_P", ProjectName: "Project P", TenantID: 10000,
		KnowledgeBaseID: "kb-p", AgentID: "agent-p",
		Status: types.PixLabBindingStatusActive, Revision: 3,
	}
	repo := &pixLabWorkbenchRepoStub{
		binding: binding,
		public:  map[string]*types.PixLabPublicSourceBinding{},
	}
	kb := &pixLabKBServiceStub{
		kbs: map[string]*types.KnowledgeBase{
			"kb-p": {ID: "kb-p", TenantID: 10000, Name: "Project KB"},
		},
		counts: map[string]int64{"kb-p": 3},
	}
	share := &pixLabShareServiceStub{allowed: map[string]bool{}}
	service := NewPixLabWorkbenchServiceWithConfig(
		PixLabWorkbenchConfig{
			Enabled: true, InternalBaseURL: "http://pixlab.test", KeyID: "key", Secret: "secret",
			PublicOrigin: "http://127.0.0.1:5173", SessionTTL: time.Hour,
		},
		repo, nil, kb, share, nil, &pixLabKnowledgeServiceStub{}, nil,
	)
	return &scopeFixture{service: service, repo: repo, kb: kb, share: share, binding: binding}
}

func publicPrincipal(refs ...string) types.PixLabPrincipal {
	return types.PixLabPrincipal{
		UserID: "pixlab-user", ProjectCode: "PROJECT_P", PixLabSessionID: "pixlab-session",
		PermissionVersion: 2, BindingRevision: 3,
		Capabilities:     []string{types.PixLabCapabilityRead, types.PixLabCapabilityChat},
		ScopeRevision:    8,
		Features:         []string{types.PixLabFeaturePublicProjectKnowledge},
		PublicSourceRefs: refs,
		OrganizationID:   "org-pixlab-default",
		Host:             "pixlab",
	}
}

func TestPixLabScopeLegacyFeatureOffKeepsPrivateSourceOnly(t *testing.T) {
	fixture := newScopeFixture(t)
	fixture.repo.public["pub_x"] = &types.PixLabPublicSourceBinding{
		SourceRef: "pub_x", Host: "pixlab", OrganizationID: "org-pixlab-default",
		Label: "Public", TenantID: 10000, KnowledgeBaseID: "kb-pub",
		Status: types.PixLabPublicSourceStatusActive,
	}
	principal := publicPrincipal("pub_x")
	principal.Features = nil
	principal.ScopeRevision = 0

	scope, err := fixture.service.ResolveScope(context.Background(), fixture.binding, principal, types.TenantRoleViewer)
	require.NoError(t, err)
	require.Equal(t, 0, scope.ScopeRevision)
	require.Empty(t, scope.PublicRefs, "feature-off principals behave exactly like the single-KB legacy mode")
	require.Len(t, scope.Sources, 1)
	require.Equal(t, types.PixLabSourceKindProject, scope.Sources[0].Kind)
	require.Equal(t, types.WorkbenchCoverageReady, scope.CoverageStatus())
}

func TestPixLabScopeIncludesSameTenantPublicSource(t *testing.T) {
	fixture := newScopeFixture(t)
	fixture.repo.public["pub_x"] = &types.PixLabPublicSourceBinding{
		SourceRef: "pub_x", Host: "pixlab", OrganizationID: "org-pixlab-default",
		Label: "鐮斿彂浜や粯瑙勮寖", TenantID: 10000, KnowledgeBaseID: "kb-pub",
		ShareState: types.PixLabShareStateSameTenant,
		Status:     types.PixLabPublicSourceStatusActive,
	}
	fixture.kb.kbs["kb-pub"] = &types.KnowledgeBase{ID: "kb-pub", TenantID: 10000, Name: "Public KB"}

	scope, err := fixture.service.ResolveScope(
		context.Background(), fixture.binding, publicPrincipal("pub_x"), types.TenantRoleViewer,
	)
	require.NoError(t, err)
	require.Equal(t, 8, scope.ScopeRevision)
	require.True(t, scope.Ready)
	require.Equal(t, []string{"pub_x"}, scope.PublicRefs)
	require.Len(t, scope.Sources, 2)
	require.Equal(t, types.PixLabSourceKindProject, scope.Sources[0].Kind)
	require.Equal(t, "kb-p", scope.Sources[0].KnowledgeBaseID)
	require.True(t, scope.Sources[0].Writable)
	require.Equal(t, types.PixLabSourceKindPublic, scope.Sources[1].Kind)
	require.Equal(t, "pub_x", scope.Sources[1].Ref)
	require.Equal(t, "kb-pub", scope.Sources[1].KnowledgeBaseID)
	require.Equal(t, "鐮斿彂浜や粯瑙勮寖", scope.Sources[1].Label)
	require.False(t, scope.Sources[1].Writable)
	require.Equal(t, []string{"kb-p", "kb-pub"}, scope.AllowedKnowledgeBaseIDs())
	require.Equal(t, types.WorkbenchCoverageReady, scope.CoverageStatus())
}

func TestPixLabScopeCrossTenantPublicSourceRequiresShare(t *testing.T) {
	fixture := newScopeFixture(t)
	fixture.repo.public["pub_x"] = &types.PixLabPublicSourceBinding{
		SourceRef: "pub_x", Host: "pixlab", OrganizationID: "org-pixlab-default",
		Label: "Shared", TenantID: 20000, KnowledgeBaseID: "kb-shared",
		ShareState: types.PixLabShareStateShared,
		Status:     types.PixLabPublicSourceStatusActive,
	}
	fixture.kb.kbs["kb-shared"] = &types.KnowledgeBase{ID: "kb-shared", TenantID: 20000}
	ctx := types.WithExecutionTenant(context.Background(), fixture.binding.TenantID)

	// Missing organization share: the source is granted by the host but not
	// physically readable, so it must not enter retrieval.
	scope, err := fixture.service.ResolveScope(ctx, fixture.binding, publicPrincipal("pub_x"), types.TenantRoleViewer)
	require.NoError(t, err)
	require.Len(t, scope.Sources, 1)
	require.Equal(t, []string{types.WorkbenchFailedReasonNotShared}, failedReasons(scope))
	require.Equal(t, types.WorkbenchCoveragePartial, scope.CoverageStatus())
	require.False(t, scope.AllowsPublicRef("pub_x"))

	// With a live viewer-level share the same source becomes readable.
	fixture.share.allowed["kb-shared"] = true
	scope, err = fixture.service.ResolveScope(ctx, fixture.binding, publicPrincipal("pub_x"), types.TenantRoleViewer)
	require.NoError(t, err)
	require.Len(t, scope.Sources, 2)
	require.Equal(t, []string{"pub_x"}, scope.PublicRefs)
	require.Equal(t, types.WorkbenchCoverageReady, scope.CoverageStatus())
}

func TestPixLabScopeFailsClosedPerPublicSource(t *testing.T) {
	fixture := newScopeFixture(t)
	fixture.repo.public["pub_archived"] = &types.PixLabPublicSourceBinding{
		SourceRef: "pub_archived", Host: "pixlab", OrganizationID: "org-pixlab-default",
		Label: "Archived", TenantID: 10000, KnowledgeBaseID: "kb-archived",
		Status: types.PixLabPublicSourceStatusArchived,
	}
	fixture.repo.public["pub_foreign_host"] = &types.PixLabPublicSourceBinding{
		SourceRef: "pub_foreign_host", Host: "memorylab", OrganizationID: "org-pixlab-default",
		Label: "Other host", TenantID: 10000, KnowledgeBaseID: "kb-foreign",
		Status: types.PixLabPublicSourceStatusActive,
	}
	fixture.repo.public["pub_no_kb"] = &types.PixLabPublicSourceBinding{
		SourceRef: "pub_no_kb", Host: "pixlab", OrganizationID: "org-pixlab-default",
		Label: "Orphan", TenantID: 10000, KnowledgeBaseID: "kb-gone",
		Status: types.PixLabPublicSourceStatusActive,
	}

	scope, err := fixture.service.ResolveScope(
		context.Background(), fixture.binding,
		publicPrincipal("pub_archived", "pub_missing", "pub_foreign_host", "pub_no_kb"),
		types.TenantRoleViewer,
	)
	require.NoError(t, err)
	require.Len(t, scope.Sources, 1, "only the private source is usable")
	require.ElementsMatch(t, []string{
		types.WorkbenchFailedReasonArchived,
		types.WorkbenchFailedReasonMappingMissing,
		types.WorkbenchFailedReasonMappingMismatch,
		types.WorkbenchFailedReasonKBMissing,
	}, failedReasons(scope))
	require.Equal(t, types.WorkbenchCoveragePartial, scope.CoverageStatus())
}

func TestPixLabScopePrivateBindingMissingIsUnconfigured(t *testing.T) {
	fixture := newScopeFixture(t)
	fixture.kb.kbs = map[string]*types.KnowledgeBase{}

	scope, err := fixture.service.ResolveScope(
		context.Background(), fixture.binding, publicPrincipal("pub_x"), types.TenantRoleViewer,
	)
	require.NoError(t, err)
	require.False(t, scope.Ready)
	require.Empty(t, scope.Sources)
	require.Equal(t, types.WorkbenchCoverageUnconfigured, scope.CoverageStatus())
}

func TestPixLabScopeDeduplicatesPhysicalKnowledgeBases(t *testing.T) {
	fixture := newScopeFixture(t)
	for _, ref := range []string{"pub_x", "pub_x_alias"} {
		fixture.repo.public[ref] = &types.PixLabPublicSourceBinding{
			SourceRef: ref, Host: "pixlab", OrganizationID: "org-pixlab-default",
			Label: "Same base", TenantID: 10000, KnowledgeBaseID: "kb-shared",
			Status: types.PixLabPublicSourceStatusActive,
		}
	}
	fixture.kb.kbs["kb-shared"] = &types.KnowledgeBase{ID: "kb-shared", TenantID: 10000}

	scope, err := fixture.service.ResolveScope(
		context.Background(), fixture.binding, publicPrincipal("pub_x", "pub_x_alias"),
		types.TenantRoleViewer,
	)
	require.NoError(t, err)
	require.Len(t, scope.Sources, 2, "one physical base contributes exactly one source")
	require.Equal(t, []string{"pub_x"}, scope.PublicRefs)
}

func TestPixLabScopeFillsDocumentCounts(t *testing.T) {
	fixture := newScopeFixture(t)
	fixture.repo.public["pub_x"] = &types.PixLabPublicSourceBinding{
		SourceRef: "pub_x", Host: "pixlab", OrganizationID: "org-pixlab-default",
		Label: "Public", TenantID: 10000, KnowledgeBaseID: "kb-pub",
		Status: types.PixLabPublicSourceStatusActive,
	}
	fixture.kb.kbs["kb-pub"] = &types.KnowledgeBase{ID: "kb-pub", TenantID: 10000}
	fixture.kb.counts["kb-pub"] = 2

	scope, err := fixture.service.ResolveScope(
		context.Background(), fixture.binding, publicPrincipal("pub_x"), types.TenantRoleViewer,
	)
	require.NoError(t, err)
	fixture.service.FillScopeDocumentCounts(context.Background(), scope)
	require.Equal(t, int64(3), scope.Sources[0].DocumentCount)
	require.Equal(t, int64(2), scope.Sources[1].DocumentCount)
}

func TestPixLabScopeLineageRedactionRules(t *testing.T) {
	fixture := newScopeFixture(t)
	fixture.repo.public["pub_x"] = &types.PixLabPublicSourceBinding{
		SourceRef: "pub_x", Host: "pixlab", OrganizationID: "org-pixlab-default",
		Label: "Public", TenantID: 10000, KnowledgeBaseID: "kb-pub",
		Status: types.PixLabPublicSourceStatusActive,
	}
	fixture.kb.kbs["kb-pub"] = &types.KnowledgeBase{ID: "kb-pub", TenantID: 10000}
	scope, err := fixture.service.ResolveScope(
		context.Background(), fixture.binding, publicPrincipal("pub_x"), types.TenantRoleViewer,
	)
	require.NoError(t, err)

	visible := &types.AnswerSourceLineage{Dependencies: types.AnswerSourceDependencies{
		{Kind: types.PixLabSourceKindProject, SourceRef: "kb-p", KnowledgeBaseID: "kb-p"},
		{Kind: types.PixLabSourceKindPublic, SourceRef: "pub_x", KnowledgeBaseID: "kb-pub"},
	}}
	require.False(t, scope.LineageRedacted(visible))

	revokedPublic := &types.AnswerSourceLineage{Dependencies: types.AnswerSourceDependencies{
		{Kind: types.PixLabSourceKindPublic, SourceRef: "pub_y", KnowledgeBaseID: "kb-other"},
	}}
	require.True(t, scope.LineageRedacted(revokedPublic))

	foreignProject := &types.AnswerSourceLineage{Dependencies: types.AnswerSourceDependencies{
		{Kind: types.PixLabSourceKindProject, SourceRef: "kb-q", KnowledgeBaseID: "kb-q"},
	}}
	require.True(t, scope.LineageRedacted(foreignProject))

	unknownKind := &types.AnswerSourceLineage{Dependencies: types.AnswerSourceDependencies{
		{KnowledgeBaseID: "kb-unknown"},
	}}
	require.True(t, scope.LineageRedacted(unknownKind), "unknown dependency kinds are conservative")

	legacyPrivate := &types.Message{KnowledgeReferences: types.References{
		{ID: "chunk-1", KnowledgeID: "doc-1", KnowledgeBaseID: "kb-p"},
	}}
	require.True(t, scope.LegacyMessageVisible(legacyPrivate))
	legacyForeign := &types.Message{KnowledgeReferences: types.References{
		{ID: "chunk-2", KnowledgeID: "doc-2", KnowledgeBaseID: "kb-other"},
	}}
	require.False(t, scope.LegacyMessageVisible(legacyForeign))
}

func TestPixLabScopeClampIntersectsEveryResolvedTarget(t *testing.T) {
	service := &sessionService{}
	ctx := context.Background()

	kbIDs, knowledgeIDs, tagScopes, err := service.clampKnowledgeScopeToAllowed(
		ctx,
		[]string{"kb-p"},
		[]string{"kb-p", "kb-extra"},
		nil,
		[]types.TagScope{{KnowledgeBaseID: "kb-p"}, {KnowledgeBaseID: "kb-extra"}},
	)
	require.NoError(t, err)
	require.Equal(t, []string{"kb-p"}, kbIDs)
	require.Empty(t, knowledgeIDs)
	require.Len(t, tagScopes, 1)
	require.Equal(t, "kb-p", tagScopes[0].KnowledgeBaseID)

	// An empty allowed set means the turn must retrieve from nothing; it never
	// falls back to the tenant's default knowledge bases.
	kbIDs, knowledgeIDs, tagScopes, err = service.clampKnowledgeScopeToAllowed(
		ctx, []string{}, []string{"kb-p"}, nil, []types.TagScope{{KnowledgeBaseID: "kb-p"}},
	)
	require.NoError(t, err)
	require.Empty(t, kbIDs)
	require.Empty(t, knowledgeIDs)
	require.Empty(t, tagScopes)
}

func TestPixLabScopeBuildLineageRecordsDependenciesAndFailures(t *testing.T) {
	fixture := newScopeFixture(t)
	fixture.repo.public["pub_x"] = &types.PixLabPublicSourceBinding{
		SourceRef: "pub_x", Host: "pixlab", OrganizationID: "org-pixlab-default",
		Label: "Public", TenantID: 10000, KnowledgeBaseID: "kb-pub",
		Status: types.PixLabPublicSourceStatusActive,
	}
	fixture.kb.kbs["kb-pub"] = &types.KnowledgeBase{ID: "kb-pub", TenantID: 10000}
	principal := publicPrincipal("pub_x", "pub_missing")
	scope, err := fixture.service.ResolveScope(context.Background(), fixture.binding, principal, types.TenantRoleViewer)
	require.NoError(t, err)
	session := &types.Session{ID: "session-1", TenantID: 10000}
	message := &types.Message{
		ID: "message-1", SessionID: "session-1", Role: "assistant",
		KnowledgeReferences: types.References{
			{ID: "chunk-p", KnowledgeID: "doc-p", KnowledgeBaseID: "kb-p"},
			{ID: "chunk-public", KnowledgeID: "doc-public", KnowledgeBaseID: "kb-pub"},
			{ID: "chunk-p", KnowledgeID: "doc-p", KnowledgeBaseID: "kb-p"},
		},
	}

	lineage := fixture.service.BuildAnswerSourceLineage(fixture.binding, principal, session, scope, message)
	require.Equal(t, "message-1", lineage.MessageID)
	require.Equal(t, "session-1", lineage.SessionID)
	require.Equal(t, 8, lineage.ScopeRevision)
	require.ElementsMatch(t, []string{"PROJECT", "PUBLIC"}, lineage.Kinds())
	require.Len(t, lineage.Dependencies, 2, "identical dependencies are recorded once")
	require.Equal(t, []string{"pub_x"}, []string(lineage.PublicSourceRefs))
	require.Len(t, lineage.FailedSources, 1)
	require.Equal(t, "pub_missing", lineage.FailedSources[0].Ref)
	require.Equal(t, types.WorkbenchFailedReasonMappingMissing, lineage.FailedSources[0].Reason)
	require.NoError(t, fixture.service.RecordAnswerSourceLineage(context.Background(), lineage))
	require.Equal(t, 1, fixture.repo.upsertCalls)
	loaded, err := fixture.service.AnswerLineageByMessageID(context.Background(), "message-1")
	require.NoError(t, err)
	require.NotNil(t, loaded)
	require.Equal(t, "session-1", loaded.SessionID)
}

func failedReasons(scope *types.WorkbenchScope) []string {
	reasons := make([]string, 0, len(scope.FailedSources))
	for _, failed := range scope.FailedSources {
		reasons = append(reasons, failed.Reason)
	}
	return reasons
}

func TestPixLabScopeReportsHostUnavailablePublicSourcesAsPartial(t *testing.T) {
	fixture := newScopeFixture(t)
	fixture.repo.public["pub_ready"] = &types.PixLabPublicSourceBinding{
		SourceRef: "pub_ready", Host: "pixlab", OrganizationID: "org-pixlab-default",
		Label: "Ready public", TenantID: 10000, KnowledgeBaseID: "kb-ready",
		ShareState: types.PixLabShareStateSameTenant,
		Status:     types.PixLabPublicSourceStatusActive,
	}
	fixture.kb.kbs["kb-ready"] = &types.KnowledgeBase{ID: "kb-ready", TenantID: 10000, Name: "Ready KB"}
	principal := publicPrincipal("pub_ready")
	principal.UnavailablePublicSources = []types.PixLabUnavailablePublicSource{
		{SourceRef: "pub_archived", Label: "Archived public", Reason: "archived"},
		{SourceRef: "pub_failed", Label: "Failed public", Reason: "provision_failed"},
		{SourceRef: "pub_ready", Label: "duplicate", Reason: "archived"},
	}

	scope, err := fixture.service.ResolveScope(
		context.Background(), fixture.binding, principal, types.TenantRoleViewer,
	)
	require.NoError(t, err)
	require.True(t, scope.Ready)
	require.Equal(t, []string{"pub_ready"}, scope.PublicRefs)
	require.Len(t, scope.Sources, 2, "unavailable sources never enter the retrieval scope")
	require.Equal(t, types.WorkbenchCoveragePartial, scope.CoverageStatus())
	byRef := map[string]types.FailedSource{}
	for _, failed := range scope.FailedSources {
		byRef[failed.Ref] = failed
	}
	require.Equal(t, types.WorkbenchFailedReasonArchived, byRef["pub_archived"].Reason)
	require.Equal(t, "Archived public", byRef["pub_archived"].Label)
	require.Equal(t, types.WorkbenchFailedReasonKBMissing, byRef["pub_failed"].Reason)
	require.NotContains(t, byRef, "pub_ready", "a readable source is never reported as failed")
}
