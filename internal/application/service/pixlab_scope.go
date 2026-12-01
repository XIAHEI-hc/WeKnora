package service

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/Tencent/WeKnora/internal/application/repository"
	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/google/uuid"
)

// knowledgeBaseCountFiller is the narrow slice of KnowledgeBaseService the
// scope display needs. It is asserted rather than declared on the big service
// interface so the resolver does not require every test double to implement it.
type knowledgeBaseCountFiller interface {
	FillKnowledgeBaseCounts(ctx context.Context, kb *types.KnowledgeBase) error
}

// ResolveScope resolves what this project may read right now (G1 搂7).
//
// It is the single authority for PROJECT + PUBLIC retrieval scope. Failure of
// one public source never fails the whole scope: the source is recorded in
// FailedSources and left out of Sources, so retrieval continues with what is
// actually readable. Only infrastructure errors (for example the binding table
// being unreachable) abort resolution.
func (s *PixLabWorkbenchService) ResolveScope(
	ctx context.Context,
	binding *types.PixLabProjectBinding,
	principal types.PixLabPrincipal,
	callerTenantRole types.TenantRole,
) (*types.WorkbenchScope, error) {
	if binding == nil {
		return nil, workbenchError(http.StatusConflict, "BINDING_NOT_READY", "Project knowledge binding is unavailable", nil)
	}
	scope := &types.WorkbenchScope{
		ProjectCode:     binding.ProjectCode,
		PrivateKBID:     binding.KnowledgeBaseID,
		PrivateTenantID: binding.TenantID,
		Features:        append([]string{}, principal.Features...),
		Sources:         make([]types.WorkbenchSource, 0, 1+len(principal.PublicSourceRefs)),
		FailedSources:   []types.FailedSource{},
		PublicRefs:      []string{},
	}

	// 1. Legacy behaviour when the host did not negotiate the feature: only the
	// private knowledge base is in scope and the scope revision is not used.
	publicEnabled := principal.SupportsPublicProjectKnowledge()
	if publicEnabled {
		scope.ScopeRevision = principal.ScopeRevision
	}

	// 2. The private source must resolve to a live knowledge base inside the
	// bound tenant. A missing or foreign base leaves the project unconfigured
	// rather than failing the whole request: the host UI shows "寰呴厤缃?.
	privateKB, err := s.kbService.GetKnowledgeBaseByID(ctx, binding.KnowledgeBaseID)
	if err != nil || privateKB == nil || privateKB.TenantID != binding.TenantID {
		logger.Warnf(ctx, "PixLab workbench private knowledge base %s is unavailable: %v",
			binding.KnowledgeBaseID, err)
		scope.Ready = false
		return scope, nil
	}
	scope.Ready = true
	scope.Sources = append(scope.Sources, types.WorkbenchSource{
		Ref:             privateKB.ID,
		Kind:            types.PixLabSourceKindProject,
		Label:           privateKB.Name,
		KnowledgeBaseID: privateKB.ID,
		TenantID:        privateKB.TenantID,
		Writable:        true,
		Status:          types.WorkbenchSourceStatusActive,
	})

	if !publicEnabled {
		return scope, nil
	}

	// 3. Public sources, in host order. One entry per physical knowledge base:
	// two refs pointing at the same base are the same source.
	host := strings.TrimSpace(principal.Host)
	if host == "" {
		host = s.ConfigForProject(binding.ProjectCode).normalizedSource()
	}
	organizationID := strings.TrimSpace(principal.OrganizationID)
	seenRefs := make(map[string]struct{}, len(principal.PublicSourceRefs))
	seenKBs := map[string]struct{}{privateKB.ID: {}}
	for _, rawRef := range principal.PublicSourceRefs {
		ref := strings.TrimSpace(rawRef)
		if ref == "" {
			continue
		}
		if _, duplicate := seenRefs[ref]; duplicate {
			continue
		}
		seenRefs[ref] = struct{}{}

		publicBinding, resolveErr := s.repository.GetPublicSourceBinding(ctx, ref)
		if errors.Is(resolveErr, repository.ErrPixLabPublicSourceBindingNotFound) {
			scope.FailedSources = append(scope.FailedSources, types.FailedSource{
				Ref: ref, Reason: types.WorkbenchFailedReasonMappingMissing,
			})
			continue
		}
		if resolveErr != nil {
			return nil, workbenchError(
				http.StatusServiceUnavailable, "AUTHORIZATION_UNAVAILABLE",
				"Knowledge scope is temporarily unavailable", resolveErr,
			)
		}
		label := publicBinding.Label
		fail := func(reason string) {
			scope.FailedSources = append(scope.FailedSources, types.FailedSource{
				Ref: ref, Label: label, Reason: reason,
			})
		}
		if publicBinding.Status != types.PixLabPublicSourceStatusActive {
			fail(types.WorkbenchFailedReasonArchived)
			continue
		}
		if publicBinding.Host != "" && host != "" && !strings.EqualFold(publicBinding.Host, host) {
			fail(types.WorkbenchFailedReasonMappingMismatch)
			continue
		}
		if organizationID != "" && publicBinding.OrganizationID != "" &&
			organizationID != publicBinding.OrganizationID {
			fail(types.WorkbenchFailedReasonMappingMismatch)
			continue
		}
		publicKB, kbErr := s.kbService.GetKnowledgeBaseByIDOnly(ctx, publicBinding.KnowledgeBaseID)
		if kbErr != nil || publicKB == nil || publicKB.TenantID != publicBinding.TenantID {
			logger.Warnf(ctx, "PixLab public source %s knowledge base %s is unavailable: %v",
				ref, publicBinding.KnowledgeBaseID, kbErr)
			fail(types.WorkbenchFailedReasonKBMissing)
			continue
		}
		if _, duplicate := seenKBs[publicKB.ID]; duplicate {
			continue
		}
		// Underlying read access (G1 §7.3c): a knowledge base in the consumer's
		// own tenant needs nothing, a cross-tenant one needs a live
		// organization share at viewer level.
		if publicKB.TenantID != binding.TenantID {
			if !s.hasSharedKBReadAccess(ctx, publicKB.ID, binding.TenantID, callerTenantRole) {
				fail(types.WorkbenchFailedReasonNotShared)
				continue
			}
		}
		if label == "" {
			label = publicKB.Name
		}
		seenKBs[publicKB.ID] = struct{}{}
		scope.PublicRefs = append(scope.PublicRefs, ref)
		scope.Sources = append(scope.Sources, types.WorkbenchSource{
			Ref:             ref,
			Kind:            types.PixLabSourceKindPublic,
			Label:           label,
			KnowledgeBaseID: publicKB.ID,
			TenantID:        publicKB.TenantID,
			Writable:        false,
			Status:          types.WorkbenchSourceStatusActive,
		})
	}

	// 4. Sources the project still holds a grant for but the host cannot offer
	// right now (archived, failed provisioning, still provisioning, mapping
	// missing). They never enter Sources; reporting them keeps coverage
	// "partial" so the answer can name the unavailable range (R6, G1 §6.1).
	for _, unavailable := range principal.UnavailablePublicSources {
		ref := strings.TrimSpace(unavailable.SourceRef)
		if ref == "" {
			continue
		}
		if _, duplicate := seenRefs[ref]; duplicate {
			continue
		}
		seenRefs[ref] = struct{}{}
		scope.FailedSources = append(scope.FailedSources, types.FailedSource{
			Ref:    ref,
			Label:  strings.TrimSpace(unavailable.Label),
			Reason: normalizePixLabUnavailableReason(unavailable.Reason),
		})
	}
	return scope, nil
}

// normalizePixLabUnavailableReason maps the host's governance reason onto the
// workbench's own failure vocabulary. Unknown values become "kb_missing" so the
// UI still says "source unavailable" instead of showing nothing.
func normalizePixLabUnavailableReason(reason string) string {
	switch strings.TrimSpace(reason) {
	case "archived":
		return types.WorkbenchFailedReasonArchived
	case "provision_failed":
		return types.WorkbenchFailedReasonKBMissing
	case "provisioning":
		return types.WorkbenchFailedReasonProvisioning
	case "mapping_missing":
		return types.WorkbenchFailedReasonMappingMissing
	case "not_shared":
		return types.WorkbenchFailedReasonNotShared
	default:
		return types.WorkbenchFailedReasonKBMissing
	}
}

// hasSharedKBReadAccess answers whether the consuming tenant may read a public
// source knowledge base through an organization share.
func (s *PixLabWorkbenchService) hasSharedKBReadAccess(
	ctx context.Context,
	kbID string,
	consumerTenantID uint64,
	callerTenantRole types.TenantRole,
) bool {
	if s.kbShareService == nil || consumerTenantID == 0 {
		return false
	}
	if callerTenantRole == "" {
		callerTenantRole = types.TenantRoleViewer
	}
	allowed, err := s.kbShareService.HasTenantKBPermission(
		ctx, kbID, consumerTenantID, callerTenantRole, types.OrgRoleViewer,
	)
	if err != nil {
		logger.Warnf(ctx, "PixLab public source permission check failed for knowledge base %s: %v", kbID, err)
		return false
	}
	return allowed
}

// FillScopeDocumentCounts populates the per-source document counts the host
// context view displays. It is separate from ResolveScope so the per-request
// authorization path does not pay for counts it never shows.
func (s *PixLabWorkbenchService) FillScopeDocumentCounts(
	ctx context.Context, scope *types.WorkbenchScope,
) {
	if scope == nil {
		return
	}
	filler, ok := s.kbService.(knowledgeBaseCountFiller)
	if !ok || filler == nil {
		return
	}
	for index := range scope.Sources {
		source := &scope.Sources[index]
		kb, err := s.kbService.GetKnowledgeBaseByIDOnly(ctx, source.KnowledgeBaseID)
		if err != nil || kb == nil {
			continue
		}
		if err := filler.FillKnowledgeBaseCounts(ctx, kb); err != nil {
			logger.Warnf(ctx, "Failed to count documents for knowledge base %s: %v", source.KnowledgeBaseID, err)
			continue
		}
		source.DocumentCount = kb.KnowledgeCount
	}
}

// BuildAnswerSourceLineage converts a finished assistant message into the
// lineage row recorded under the scope the answer was generated in.
func (s *PixLabWorkbenchService) BuildAnswerSourceLineage(
	binding *types.PixLabProjectBinding,
	principal types.PixLabPrincipal,
	session *types.Session,
	scope *types.WorkbenchScope,
	message *types.Message,
) *types.AnswerSourceLineage {
	lineage := &types.AnswerSourceLineage{
		ID:             uuid.New().String(),
		Host:           strings.TrimSpace(principal.Host),
		OrganizationID: strings.TrimSpace(principal.OrganizationID),
		ProjectCode:    binding.ProjectCode,
		TenantID:       binding.TenantID,
		ScopeRevision:  scope.ScopeRevision,
		CreatedAt:      time.Now().UTC(),
	}
	if lineage.Host == "" {
		lineage.Host = s.ConfigForProject(binding.ProjectCode).normalizedSource()
	}
	if message != nil {
		lineage.MessageID = message.ID
		lineage.SessionID = message.SessionID
	}
	if lineage.SessionID == "" && session != nil {
		lineage.SessionID = session.ID
	}
	lineage.UserID = principal.UserID
	lineage.PublicSourceRefs = types.StringArray(append([]string{}, scope.PublicRefs...))
	if len(scope.FailedSources) > 0 {
		lineage.FailedSources = append(types.FailedSources{}, scope.FailedSources...)
	}
	if message == nil {
		return lineage
	}
	dependencies := make([]types.AnswerSourceDependency, 0, len(message.KnowledgeReferences))
	kinds := make([]string, 0, 2)
	seen := make(map[string]struct{}, len(message.KnowledgeReferences))
	for _, reference := range message.KnowledgeReferences {
		if reference == nil || reference.KnowledgeID == "" {
			continue
		}
		source, inScope := scope.SourceByKnowledgeBaseID(reference.KnowledgeBaseID)
		dependency := types.AnswerSourceDependency{
			KnowledgeBaseID: reference.KnowledgeBaseID,
			DocumentID:      reference.KnowledgeID,
			ChunkID:         reference.ID,
		}
		if inScope {
			dependency.Kind = source.Kind
			dependency.SourceRef = source.Ref
			kinds = append(kinds, source.Kind)
		}
		key := dependency.Kind + "\x00" + dependency.SourceRef + "\x00" +
			dependency.KnowledgeBaseID + "\x00" + dependency.DocumentID + "\x00" + dependency.ChunkID
		if _, duplicate := seen[key]; duplicate {
			continue
		}
		seen[key] = struct{}{}
		dependencies = append(dependencies, dependency)
	}
	if len(dependencies) > 0 {
		lineage.Dependencies = dependencies
		lineage.SetKinds(kinds)
	}
	return lineage
}

// RecordAnswerSourceLineage persists one lineage row idempotently.
func (s *PixLabWorkbenchService) RecordAnswerSourceLineage(
	ctx context.Context, lineage *types.AnswerSourceLineage,
) error {
	if lineage == nil || lineage.MessageID == "" {
		return nil
	}
	if err := s.repository.UpsertAnswerSourceLineage(ctx, lineage); err != nil {
		return workbenchError(
			http.StatusInternalServerError, "WEKNORA_ERROR",
			"Failed to record answer source lineage", err,
		)
	}
	return nil
}

// AnswerLineageByMessageID loads the lineage row of one answer, or (nil, nil)
// when the answer predates lineage recording.
func (s *PixLabWorkbenchService) AnswerLineageByMessageID(
	ctx context.Context, messageID string,
) (*types.AnswerSourceLineage, error) {
	lineage, err := s.repository.GetAnswerSourceLineageByMessageID(ctx, messageID)
	if errors.Is(err, repository.ErrAnswerSourceLineageNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return lineage, nil
}

// AnswerLineageBySessionIDs loads the lineage rows of a page of sessions,
// grouped by session id.
func (s *PixLabWorkbenchService) AnswerLineageBySessionIDs(
	ctx context.Context, sessionIDs []string,
) (map[string][]*types.AnswerSourceLineage, error) {
	grouped := make(map[string][]*types.AnswerSourceLineage, len(sessionIDs))
	if len(sessionIDs) == 0 {
		return grouped, nil
	}
	rows, err := s.repository.ListAnswerSourceLineageBySessionIDs(ctx, sessionIDs)
	if err != nil {
		return nil, err
	}
	for _, row := range rows {
		if row == nil {
			continue
		}
		grouped[row.SessionID] = append(grouped[row.SessionID], row)
	}
	return grouped, nil
}
