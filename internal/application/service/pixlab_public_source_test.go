package service

import (
	"bytes"
	"context"
	"errors"
	"io"
	"mime/multipart"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/application/repository"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/stretchr/testify/require"
)

// ---------------------------------------------------------------------------
// Fakes
// ---------------------------------------------------------------------------

type pixLabPublicSourceRepoStub struct {
	projectBindings map[string]*types.PixLabProjectBinding
	publicBindings  map[string]*types.PixLabPublicSourceBinding

	createProjectCalls int
	createPublicCalls  int
	updateProjectCalls int
	updatePublicCalls  int
	createProjectErr   error
	createPublicErr    error
}

func newPixLabPublicSourceRepoStub() *pixLabPublicSourceRepoStub {
	return &pixLabPublicSourceRepoStub{
		projectBindings: map[string]*types.PixLabProjectBinding{},
		publicBindings:  map[string]*types.PixLabPublicSourceBinding{},
	}
}

func (r *pixLabPublicSourceRepoStub) GetProjectBinding(
	_ context.Context, projectCode string,
) (*types.PixLabProjectBinding, error) {
	binding, ok := r.projectBindings[projectCode]
	if !ok {
		return nil, repository.ErrPixLabProjectBindingNotFound
	}
	copy := *binding
	return &copy, nil
}

func (r *pixLabPublicSourceRepoStub) CreateProjectBinding(
	_ context.Context, binding *types.PixLabProjectBinding,
) error {
	r.createProjectCalls++
	if r.createProjectErr != nil {
		return r.createProjectErr
	}
	if _, exists := r.projectBindings[binding.ProjectCode]; exists {
		return repository.ErrPixLabProjectBindingExists
	}
	copy := *binding
	r.projectBindings[binding.ProjectCode] = &copy
	return nil
}

func (r *pixLabPublicSourceRepoStub) UpdateProjectBindingStatus(
	_ context.Context, projectCode, status string, revision int,
) error {
	r.updateProjectCalls++
	binding, ok := r.projectBindings[projectCode]
	if !ok {
		return repository.ErrPixLabProjectBindingNotFound
	}
	binding.Status = status
	binding.Revision = revision
	return nil
}

func (r *pixLabPublicSourceRepoStub) GetPublicSourceBinding(
	_ context.Context, sourceRef string,
) (*types.PixLabPublicSourceBinding, error) {
	binding, ok := r.publicBindings[sourceRef]
	if !ok {
		return nil, repository.ErrPixLabPublicSourceBindingNotFound
	}
	copy := *binding
	return &copy, nil
}

func (r *pixLabPublicSourceRepoStub) CreatePublicSourceBinding(
	_ context.Context, binding *types.PixLabPublicSourceBinding,
) error {
	r.createPublicCalls++
	if r.createPublicErr != nil {
		return r.createPublicErr
	}
	if _, exists := r.publicBindings[binding.SourceRef]; exists {
		return repository.ErrPixLabPublicSourceBindingExists
	}
	copy := *binding
	r.publicBindings[binding.SourceRef] = &copy
	return nil
}

func (r *pixLabPublicSourceRepoStub) UpdatePublicSourceBinding(
	_ context.Context, binding *types.PixLabPublicSourceBinding,
) error {
	r.updatePublicCalls++
	if _, exists := r.publicBindings[binding.SourceRef]; !exists {
		return repository.ErrPixLabPublicSourceBindingNotFound
	}
	copy := *binding
	r.publicBindings[binding.SourceRef] = &copy
	return nil
}

type pixLabPublicSourceKBStub struct {
	interfaces.KnowledgeBaseService
	kbs       map[string]*types.KnowledgeBase
	created   int
	createErr error
}

func newPixLabPublicSourceKBStub() *pixLabPublicSourceKBStub {
	return &pixLabPublicSourceKBStub{kbs: map[string]*types.KnowledgeBase{}}
}

func (s *pixLabPublicSourceKBStub) GetKnowledgeBaseByID(
	_ context.Context, id string,
) (*types.KnowledgeBase, error) {
	kb, ok := s.kbs[id]
	if !ok {
		return nil, errors.New("knowledge base not found")
	}
	copy := *kb
	return &copy, nil
}

func (s *pixLabPublicSourceKBStub) CreateKnowledgeBase(
	ctx context.Context, kb *types.KnowledgeBase,
) (*types.KnowledgeBase, error) {
	s.created++
	if s.createErr != nil {
		return nil, s.createErr
	}
	copy := *kb
	copy.TenantID = types.MustTenantIDFromContext(ctx)
	s.kbs[copy.ID] = &copy
	out := copy
	return &out, nil
}

type pixLabPublicSourceTenantStub struct {
	interfaces.TenantRepository
	tenants map[uint64]*types.Tenant
	created int
}

func newPixLabPublicSourceTenantStub() *pixLabPublicSourceTenantStub {
	return &pixLabPublicSourceTenantStub{tenants: map[uint64]*types.Tenant{
		10000: {ID: 10000, Name: "default"},
	}}
}

func (s *pixLabPublicSourceTenantStub) GetTenantByID(
	_ context.Context, id uint64,
) (*types.Tenant, error) {
	tenant, ok := s.tenants[id]
	if !ok {
		return nil, repository.ErrTenantNotFound
	}
	copy := *tenant
	return &copy, nil
}

func (s *pixLabPublicSourceTenantStub) CreateTenant(
	_ context.Context, tenant *types.Tenant,
) error {
	s.created++
	copy := *tenant
	s.tenants[tenant.ID] = &copy
	return nil
}

type pixLabPublicSourceOrgStub struct {
	interfaces.OrganizationRepository
	orgs       map[string]*types.Organization
	members    map[string]types.OrgMemberRole
	createOrgs int
}

func newPixLabPublicSourceOrgStub() *pixLabPublicSourceOrgStub {
	return &pixLabPublicSourceOrgStub{
		orgs:    map[string]*types.Organization{},
		members: map[string]types.OrgMemberRole{},
	}
}

func (s *pixLabPublicSourceOrgStub) memberKey(orgID string, tenantID uint64) string {
	return orgID + "|" + strconv.FormatUint(tenantID, 10)
}

func (s *pixLabPublicSourceOrgStub) GetByID(
	_ context.Context, id string,
) (*types.Organization, error) {
	org, ok := s.orgs[id]
	if !ok {
		return nil, repository.ErrOrganizationNotFound
	}
	copy := *org
	return &copy, nil
}

func (s *pixLabPublicSourceOrgStub) Create(
	_ context.Context, org *types.Organization,
) error {
	s.createOrgs++
	if _, exists := s.orgs[org.ID]; exists {
		return repository.ErrOrgMemberAlreadyExists
	}
	copy := *org
	s.orgs[org.ID] = &copy
	return nil
}

func (s *pixLabPublicSourceOrgStub) GetTenantMember(
	_ context.Context, orgID string, tenantID uint64,
) (*types.OrganizationTenantMember, error) {
	role, ok := s.members[s.memberKey(orgID, tenantID)]
	if !ok {
		return nil, repository.ErrOrgMemberNotFound
	}
	return &types.OrganizationTenantMember{
		OrganizationID: orgID, TenantID: tenantID, Role: role,
	}, nil
}

func (s *pixLabPublicSourceOrgStub) AddTenantMember(
	_ context.Context, member *types.OrganizationTenantMember, _ int,
) error {
	key := s.memberKey(member.OrganizationID, member.TenantID)
	if _, exists := s.members[key]; exists {
		return repository.ErrOrgMemberAlreadyExists
	}
	s.members[key] = member.Role
	return nil
}

func (s *pixLabPublicSourceOrgStub) UpdateTenantMemberRole(
	_ context.Context, orgID string, tenantID uint64, role types.OrgMemberRole,
) error {
	key := s.memberKey(orgID, tenantID)
	if _, exists := s.members[key]; !exists {
		return repository.ErrOrgMemberNotFound
	}
	s.members[key] = role
	return nil
}

type pixLabPublicSourceShareCall struct {
	KBID       string
	OrgID      string
	UserID     string
	TenantID   uint64
	Permission types.OrgMemberRole
}

type pixLabPublicSourceShareStub struct {
	interfaces.KBShareService
	calls []pixLabPublicSourceShareCall
	err   error
}

func (s *pixLabPublicSourceShareStub) ShareKnowledgeBase(
	_ context.Context, kbID, orgID, userID string, tenantID uint64, permission types.OrgMemberRole,
) (*types.KnowledgeBaseShare, error) {
	s.calls = append(s.calls, pixLabPublicSourceShareCall{
		KBID: kbID, OrgID: orgID, UserID: userID, TenantID: tenantID, Permission: permission,
	})
	if s.err != nil {
		return nil, s.err
	}
	return &types.KnowledgeBaseShare{
		ID: "share-1", KnowledgeBaseID: kbID, OrganizationID: orgID,
		SourceTenantID: tenantID, Permission: permission,
	}, nil
}

type pixLabPublicSourceFixture struct {
	repo    *pixLabPublicSourceRepoStub
	kbs     *pixLabPublicSourceKBStub
	tenants *pixLabPublicSourceTenantStub
	orgs    *pixLabPublicSourceOrgStub
	shares  *pixLabPublicSourceShareStub
	service *PixLabPublicSourceService
}

func newPixLabPublicSourceFixture(config PixLabPublicSourceConfig) *pixLabPublicSourceFixture {
	repo := newPixLabPublicSourceRepoStub()
	kbs := newPixLabPublicSourceKBStub()
	tenants := newPixLabPublicSourceTenantStub()
	orgs := newPixLabPublicSourceOrgStub()
	shares := &pixLabPublicSourceShareStub{}
	service := NewPixLabPublicSourceServiceWithConfig(config, repo, kbs, nil, nil, tenants, orgs, shares, nil)
	return &pixLabPublicSourceFixture{
		repo: repo, kbs: kbs, tenants: tenants, orgs: orgs, shares: shares, service: service,
	}
}

func testPixLabPublicSourceConfig() PixLabPublicSourceConfig {
	return PixLabPublicSourceConfig{
		DefaultTenantID: 10000,
		KeyID:           "test-key",
		Secret:          "test-secret",
	}
}

// ---------------------------------------------------------------------------
// Project space provisioning
// ---------------------------------------------------------------------------

func TestPixLabPublicSourceProjectSpaceIsIdempotent(t *testing.T) {
	t.Parallel()
	fixture := newPixLabPublicSourceFixture(testPixLabPublicSourceConfig())

	request := types.PixLabProjectSpaceProvisionRequest{
		OperationID: "op-1", ProjectCode: "PROJECT_A", ProjectName: "星舟控制平台", Host: "pixlab",
		ConsumerTenantID: 10000,
	}
	first, err := fixture.service.ProvisionProjectSpace(context.Background(), request)
	require.NoError(t, err)
	require.False(t, first.Idempotent)
	require.Equal(t, uint64(10000), first.TenantID)
	require.Equal(t, types.BuiltinQuickAnswerID, first.AgentID)
	require.Equal(t, types.PixLabBindingStatusActive, first.Status)
	require.NotEmpty(t, first.KnowledgeBaseID)
	require.Equal(t, 1, first.BindingRevision)

	second, err := fixture.service.ProvisionProjectSpace(context.Background(), request)
	require.NoError(t, err)
	require.True(t, second.Idempotent)
	require.Equal(t, first.KnowledgeBaseID, second.KnowledgeBaseID,
		"the same project_code must reuse the same physical knowledge base")

	require.Equal(t, 1, fixture.repo.createProjectCalls, "one binding row")
	require.Equal(t, 1, fixture.kbs.created, "exactly one knowledge base, never a second")
	kb := fixture.kbs.kbs[first.KnowledgeBaseID]
	require.NotNil(t, kb)
	require.Equal(t, "星舟控制平台 · 项目知识库", kb.Name)
	require.Equal(t, uint64(10000), kb.TenantID)

	// A different project gets its own knowledge base.
	other, err := fixture.service.ProvisionProjectSpace(context.Background(), types.PixLabProjectSpaceProvisionRequest{
		ProjectCode: "PROJECT_B", ProjectName: "采集平台",
	})
	require.NoError(t, err)
	require.NotEqual(t, first.KnowledgeBaseID, other.KnowledgeBaseID)
	require.Equal(t, 2, fixture.kbs.created)
}

func TestPixLabPublicSourceProjectSpaceRepairsFailedAttempt(t *testing.T) {
	t.Parallel()
	fixture := newPixLabPublicSourceFixture(testPixLabPublicSourceConfig())
	// A previous attempt persisted the binding but failed before/while creating
	// the knowledge base.
	fixture.repo.projectBindings["PROJECT_A"] = &types.PixLabProjectBinding{
		ProjectCode: "PROJECT_A", ProjectName: "星舟控制平台", TenantID: 10000,
		KnowledgeBaseID: "kb-reserved", AgentID: types.BuiltinQuickAnswerID,
		Status: pixLabProjectBindingFailed, Revision: 1,
	}

	response, err := fixture.service.ProvisionProjectSpace(context.Background(), types.PixLabProjectSpaceProvisionRequest{
		ProjectCode: "PROJECT_A", ProjectName: "星舟控制平台",
	})
	require.NoError(t, err)
	require.True(t, response.Idempotent)
	require.Equal(t, "kb-reserved", response.KnowledgeBaseID)
	require.Equal(t, types.PixLabBindingStatusActive, response.Status)
	require.Equal(t, 1, fixture.kbs.created)
	require.Contains(t, fixture.kbs.kbs, "kb-reserved")
	require.Equal(t, types.PixLabBindingStatusActive, fixture.repo.projectBindings["PROJECT_A"].Status)
}

func TestPixLabPublicSourceProjectSpaceRejectsInvalidProjectCode(t *testing.T) {
	t.Parallel()
	fixture := newPixLabPublicSourceFixture(testPixLabPublicSourceConfig())
	for _, projectCode := range []string{"", "has space", "semi;colon", strings.Repeat("p", 65)} {
		_, err := fixture.service.ProvisionProjectSpace(context.Background(), types.PixLabProjectSpaceProvisionRequest{
			ProjectCode: projectCode,
		})
		var sourceErr *PixLabPublicSourceError
		require.ErrorAs(t, err, &sourceErr)
		require.Equal(t, 400, sourceErr.Status)
		require.Equal(t, "INVALID_REQUEST", sourceErr.Code)
	}
}

// ---------------------------------------------------------------------------
// Public source provisioning
// ---------------------------------------------------------------------------

func TestPixLabPublicSourceSameTenantSkipsOrganizationShare(t *testing.T) {
	t.Parallel()
	config := testPixLabPublicSourceConfig()
	config.PublicSourceTenantID = 0
	fixture := newPixLabPublicSourceFixture(config)

	request := types.PixLabPublicSourceProvisionRequest{
		OperationID: "op-public-1", SourceRef: "pub_ab12cd34ef56", Host: "pixlab",
		OrganizationID: "org-pixlab-default", Label: "研发交付规范", ConsumerTenantID: 10000,
	}
	first, err := fixture.service.ProvisionPublicSource(context.Background(), request)
	require.NoError(t, err)
	require.False(t, first.Idempotent)
	require.Equal(t, types.PixLabShareStateSameTenant, first.ShareState)
	require.Empty(t, first.ShareOrganizationID)
	require.Equal(t, uint64(10000), first.TenantID)

	second, err := fixture.service.ProvisionPublicSource(context.Background(), request)
	require.NoError(t, err)
	require.True(t, second.Idempotent)
	require.Equal(t, first.KnowledgeBaseID, second.KnowledgeBaseID)

	require.Equal(t, 1, fixture.kbs.created)
	require.Equal(t, 1, fixture.repo.createPublicCalls)
	require.Empty(t, fixture.shares.calls, "same-tenant mode must not create an organization share")
	require.Empty(t, fixture.orgs.orgs, "same-tenant mode must not create an organization")
}

func TestPixLabPublicSourceCrossTenantSharesViewerToConsumer(t *testing.T) {
	t.Parallel()
	config := testPixLabPublicSourceConfig()
	config.PublicSourceTenantID = 20000
	config.ShareOrganizationID = "org-pixlab-shared"
	fixture := newPixLabPublicSourceFixture(config)

	request := types.PixLabPublicSourceProvisionRequest{
		OperationID: "op-public-2", SourceRef: "pub_00112233aabb", Host: "pixlab",
		OrganizationID: "org-pixlab-default", Label: "交付术语表", ConsumerTenantID: 10000,
	}
	first, err := fixture.service.ProvisionPublicSource(context.Background(), request)
	require.NoError(t, err)
	require.False(t, first.Idempotent)
	require.Equal(t, types.PixLabShareStateShared, first.ShareState)
	require.Equal(t, "org-pixlab-shared", first.ShareOrganizationID)
	require.Equal(t, uint64(20000), first.TenantID)

	require.Equal(t, 1, fixture.kbs.created)
	kb := fixture.kbs.kbs[first.KnowledgeBaseID]
	require.NotNil(t, kb)
	require.Equal(t, uint64(20000), kb.TenantID, "cross-tenant public KB lives in the public tenant")
	require.Equal(t, "交付术语表", kb.Name)

	require.Len(t, fixture.shares.calls, 1)
	call := fixture.shares.calls[0]
	require.Equal(t, first.KnowledgeBaseID, call.KBID)
	require.Equal(t, "org-pixlab-shared", call.OrgID)
	require.Equal(t, PixLabPublicMaintainerUserID, call.UserID)
	require.Equal(t, uint64(20000), call.TenantID)
	require.Equal(t, types.OrgRoleViewer, call.Permission)

	// Both tenants are organization members: source tenant editor (may share),
	// consumer tenant viewer (may read).
	require.Equal(t, types.OrgRoleEditor, fixture.orgs.members["org-pixlab-shared|20000"])
	require.Equal(t, types.OrgRoleViewer, fixture.orgs.members["org-pixlab-shared|10000"])

	second, err := fixture.service.ProvisionPublicSource(context.Background(), request)
	require.NoError(t, err)
	require.True(t, second.Idempotent)
	require.Equal(t, first.KnowledgeBaseID, second.KnowledgeBaseID,
		"the same source_ref must reuse the same physical knowledge base")
	require.Equal(t, 1, fixture.kbs.created, "never create a second public knowledge base")
}

func TestPixLabPublicSourceCrossTenantDefaultsOrganizationID(t *testing.T) {
	t.Parallel()
	config := testPixLabPublicSourceConfig()
	config.PublicSourceTenantID = 20000
	config.ShareOrganizationID = ""
	fixture := newPixLabPublicSourceFixture(config)

	response, err := fixture.service.ProvisionPublicSource(context.Background(), types.PixLabPublicSourceProvisionRequest{
		SourceRef: "pub_ffeeddccbbaa", Label: "公共知识", ConsumerTenantID: 10000,
	})
	require.NoError(t, err)
	require.Equal(t, PixLabDefaultPublicShareOrgID, response.ShareOrganizationID)
	require.Contains(t, fixture.orgs.orgs, PixLabDefaultPublicShareOrgID)
}

func TestPixLabPublicSourceShareFailureMarksBindingFailed(t *testing.T) {
	t.Parallel()
	config := testPixLabPublicSourceConfig()
	config.PublicSourceTenantID = 20000
	fixture := newPixLabPublicSourceFixture(config)
	fixture.shares.err = errors.New("share repository unavailable")

	_, err := fixture.service.ProvisionPublicSource(context.Background(), types.PixLabPublicSourceProvisionRequest{
		SourceRef: "pub_112233445566", Label: "公共知识", ConsumerTenantID: 10000,
	})
	var sourceErr *PixLabPublicSourceError
	require.ErrorAs(t, err, &sourceErr)
	require.Equal(t, 500, sourceErr.Status)

	binding := fixture.repo.publicBindings["pub_112233445566"]
	require.NotNil(t, binding)
	require.Equal(t, types.PixLabPublicSourceStatusFailed, binding.Status)
	require.Equal(t, types.PixLabShareStateFailed, binding.ShareState)
}

func TestPixLabPublicSourceRequiresConsumerTenant(t *testing.T) {
	t.Parallel()
	fixture := newPixLabPublicSourceFixture(testPixLabPublicSourceConfig())
	_, err := fixture.service.ProvisionPublicSource(context.Background(), types.PixLabPublicSourceProvisionRequest{
		SourceRef: "pub_ab12cd34ef56",
	})
	var sourceErr *PixLabPublicSourceError
	require.ErrorAs(t, err, &sourceErr)
	require.Equal(t, 400, sourceErr.Status)
	require.Equal(t, "INVALID_REQUEST", sourceErr.Code)
}

func TestPixLabPublicSourceBindingReadsAreExposed(t *testing.T) {
	t.Parallel()
	fixture := newPixLabPublicSourceFixture(testPixLabPublicSourceConfig())
	_, err := fixture.service.ProvisionProjectSpace(context.Background(), types.PixLabProjectSpaceProvisionRequest{
		ProjectCode: "PROJECT_A", ProjectName: "星舟控制平台",
	})
	require.NoError(t, err)

	binding, err := fixture.service.GetProjectBindingByCode(context.Background(), "PROJECT_A")
	require.NoError(t, err)
	require.Equal(t, "PROJECT_A", binding.ProjectCode)
	require.Equal(t, types.PixLabBindingStatusActive, binding.Status)
}

// ---------------------------------------------------------------------------
// Public-source document maintenance
// ---------------------------------------------------------------------------

type pixLabPublicSourceKnowledgeRepoStub struct {
	interfaces.KnowledgeRepository
	total  int64
	ready  int64
	failed int64
}

func (s *pixLabPublicSourceKnowledgeRepoStub) CountAllKnowledgeByKnowledgeBaseID(
	context.Context, uint64, string,
) (int64, error) {
	return s.total, nil
}

func (s *pixLabPublicSourceKnowledgeRepoStub) CountKnowledgeByStatus(
	_ context.Context, _ uint64, _ string, statuses []string,
) (int64, error) {
	if len(statuses) == 1 && statuses[0] == types.ParseStatusCompleted {
		return s.ready, nil
	}
	return s.failed, nil
}

type pixLabPublicSourceKnowledgeStub struct {
	interfaces.KnowledgeService
	documents   map[string]*types.Knowledge
	repo        *pixLabPublicSourceKnowledgeRepoStub
	fileContent string

	uploaded    int
	lastKBID    string
	lastChannel string
	lastTenant  uint64
}

func (s *pixLabPublicSourceKnowledgeStub) GetKnowledgeByID(
	_ context.Context, id string,
) (*types.Knowledge, error) {
	document, ok := s.documents[id]
	if !ok {
		return nil, errors.New("knowledge not found")
	}
	copy := *document
	return &copy, nil
}

func (s *pixLabPublicSourceKnowledgeStub) ListPagedKnowledgeByKnowledgeBaseID(
	_ context.Context, kbID string, page *types.Pagination, _ types.KnowledgeListFilter,
) (*types.PageResult, error) {
	documents := make([]*types.Knowledge, 0, len(s.documents))
	for _, document := range s.documents {
		if document.KnowledgeBaseID != kbID {
			continue
		}
		copy := *document
		documents = append(documents, &copy)
	}
	return types.NewPageResult(int64(len(documents)), page, documents), nil
}

func (s *pixLabPublicSourceKnowledgeStub) GetKnowledgeFile(
	_ context.Context, _ string,
) (io.ReadCloser, string, error) {
	return io.NopCloser(strings.NewReader(s.fileContent)), "preview.md", nil
}

func (s *pixLabPublicSourceKnowledgeStub) GetRepository() interfaces.KnowledgeRepository {
	return s.repo
}

func (s *pixLabPublicSourceKnowledgeStub) CreateKnowledgeFromFile(
	ctx context.Context, kbID string, file *multipart.FileHeader, metadata map[string]string,
	_ *bool, customFileName string, _ []string, channel string, _ *types.KnowledgeProcessOverrides,
) (*types.Knowledge, error) {
	s.uploaded++
	s.lastKBID = kbID
	s.lastChannel = channel
	s.lastTenant = types.MustTenantIDFromContext(ctx)
	document := &types.Knowledge{
		ID: "doc-uploaded-1", KnowledgeBaseID: kbID, Title: customFileName, FileName: customFileName,
		Type: "file", ParseStatus: types.ParseStatusPending,
	}
	s.documents[document.ID] = document
	return document, nil
}

func (f *pixLabPublicSourceFixture) withKnowledge(knowledge interfaces.KnowledgeService) {
	f.service = NewPixLabPublicSourceServiceWithConfig(
		f.service.Config(), f.repo, f.kbs, knowledge, nil, f.tenants, f.orgs, f.shares, nil,
	)
}

// provisionPublicSourceForDocumentTests provisions a same-tenant public source
// and returns its binding.
func provisionPublicSourceForDocumentTests(t *testing.T) (
	*pixLabPublicSourceFixture, *types.PixLabPublicSourceBinding, *pixLabPublicSourceKnowledgeStub,
) {
	t.Helper()
	fixture := newPixLabPublicSourceFixture(testPixLabPublicSourceConfig())
	knowledge := &pixLabPublicSourceKnowledgeStub{
		documents:   map[string]*types.Knowledge{},
		repo:        &pixLabPublicSourceKnowledgeRepoStub{total: 2, ready: 1, failed: 1},
		fileContent: "# preview body",
	}
	fixture.withKnowledge(knowledge)

	_, err := fixture.service.ProvisionPublicSource(context.Background(), types.PixLabPublicSourceProvisionRequest{
		SourceRef: "pub_ab12cd34ef56", Label: "研发交付规范", ConsumerTenantID: 10000,
	})
	require.NoError(t, err)
	binding, err := fixture.service.GetBindingBySourceRef(context.Background(), "pub_ab12cd34ef56")
	require.NoError(t, err)
	return fixture, binding, knowledge
}

func TestPixLabPublicSourceListsDocumentsFromBoundKBOnly(t *testing.T) {
	t.Parallel()
	fixture, binding, knowledge := provisionPublicSourceForDocumentTests(t)
	knowledge.documents["doc-public-1"] = &types.Knowledge{
		ID: "doc-public-1", KnowledgeBaseID: binding.KnowledgeBaseID,
		Title: "发布流程", FileName: "release.md", FileType: "md", FileSize: 42,
		ParseStatus: types.ParseStatusCompleted,
	}
	knowledge.documents["doc-other-kb"] = &types.Knowledge{
		ID: "doc-other-kb", KnowledgeBaseID: "kb-someone-else", FileName: "secret.md",
	}

	list, err := fixture.service.ListPublicSourceDocuments(context.Background(), "pub_ab12cd34ef56", 1, 20)
	require.NoError(t, err)
	require.Equal(t, int64(1), list.Total)
	require.Len(t, list.Documents, 1)
	require.Equal(t, "doc-public-1", list.Documents[0].DocumentID)
	require.Equal(t, "release.md", list.Documents[0].FileName)
}

func TestPixLabPublicSourceSummaryCountsRealParseStates(t *testing.T) {
	t.Parallel()
	fixture, _, _ := provisionPublicSourceForDocumentTests(t)
	summary, err := fixture.service.PublicSourceSummary(context.Background(), "pub_ab12cd34ef56")
	require.NoError(t, err)
	require.Equal(t, "pub_ab12cd34ef56", summary.SourceRef)
	require.Equal(t, types.PixLabPublicSourceStatusActive, summary.Status)
	require.Equal(t, int64(2), summary.Documents.Total)
	require.Equal(t, int64(1), summary.Documents.Ready)
	require.Equal(t, int64(1), summary.Documents.Failed)
}

func TestPixLabPublicSourceDocumentStatusAndPreviewAreScoped(t *testing.T) {
	t.Parallel()
	fixture, binding, knowledge := provisionPublicSourceForDocumentTests(t)
	knowledge.documents["doc-public-1"] = &types.Knowledge{
		ID: "doc-public-1", KnowledgeBaseID: binding.KnowledgeBaseID,
		FileName: "release.md", ParseStatus: types.ParseStatusCompleted,
		UpdatedAt: time.Unix(1_800_000_000, 0),
	}
	knowledge.documents["doc-other-kb"] = &types.Knowledge{
		ID: "doc-other-kb", KnowledgeBaseID: "kb-someone-else", FileName: "secret.md",
	}

	status, err := fixture.service.PublicSourceDocumentStatus(
		context.Background(), "pub_ab12cd34ef56", "doc-public-1",
	)
	require.NoError(t, err)
	require.Equal(t, types.ParseStatusCompleted, status.ParseStatus)
	require.Equal(t, int64(1_800_000_000_000), status.Version)

	file, filename, err := fixture.service.OpenPublicSourceDocument(
		context.Background(), "pub_ab12cd34ef56", "doc-public-1",
	)
	require.NoError(t, err)
	defer func() { _ = file.Close() }()
	content, err := io.ReadAll(file)
	require.NoError(t, err)
	require.Equal(t, "# preview body", string(content))
	require.Equal(t, "preview.md", filename)

	// A document from another knowledge base is invisible, never 403-with-name.
	_, err = fixture.service.PublicSourceDocumentStatus(
		context.Background(), "pub_ab12cd34ef56", "doc-other-kb",
	)
	var sourceErr *PixLabPublicSourceError
	require.ErrorAs(t, err, &sourceErr)
	require.Equal(t, 404, sourceErr.Status)
	require.Equal(t, "RESOURCE_NOT_FOUND", sourceErr.Code)
}

func TestPixLabPublicSourceRejectsMaintenanceForArchivedSource(t *testing.T) {
	t.Parallel()
	fixture, binding, _ := provisionPublicSourceForDocumentTests(t)
	binding.Status = types.PixLabPublicSourceStatusArchived
	require.NoError(t, fixture.repo.UpdatePublicSourceBinding(context.Background(), binding))

	_, err := fixture.service.PublicSourceSummary(context.Background(), binding.SourceRef)
	var sourceErr *PixLabPublicSourceError
	require.ErrorAs(t, err, &sourceErr)
	require.Equal(t, 409, sourceErr.Status)
	require.Equal(t, "SOURCE_NOT_AVAILABLE", sourceErr.Code)
}

func TestPixLabPublicSourceUploadsIntoBoundKBAsMaintainer(t *testing.T) {
	t.Parallel()
	fixture, binding, knowledge := provisionPublicSourceForDocumentTests(t)

	var buffer bytes.Buffer
	writer := multipart.NewWriter(&buffer)
	part, err := writer.CreateFormFile("file", "release.md")
	require.NoError(t, err)
	_, err = part.Write([]byte("# 发布流程"))
	require.NoError(t, err)
	require.NoError(t, writer.Close())
	reader := multipart.NewReader(&buffer, writer.Boundary())
	form, err := reader.ReadForm(int64(buffer.Len() + 1024))
	require.NoError(t, err)
	file := form.File["file"][0]

	response, err := fixture.service.UploadPublicSourceDocument(
		context.Background(), binding.SourceRef, file, "release.md",
	)
	require.NoError(t, err)
	require.Equal(t, "doc-uploaded-1", response.DocumentID)
	require.Equal(t, types.ParseStatusPending, response.ParseStatus)
	require.Equal(t, 1, knowledge.uploaded)
	require.Equal(t, binding.KnowledgeBaseID, knowledge.lastKBID,
		"uploads must target the bound physical knowledge base")
	require.Equal(t, binding.TenantID, knowledge.lastTenant,
		"the service principal must run in the binding's tenant")
	require.Equal(t, PixLabPublicSourceChannel, knowledge.lastChannel)
}

func TestPixLabPublicSourceRejectsUnsafeFileNames(t *testing.T) {
	t.Parallel()
	fixture, binding, knowledge := provisionPublicSourceForDocumentTests(t)
	require.NotNil(t, binding)

	response, err := fixture.service.UploadPublicSourceDocument(
		context.Background(), binding.SourceRef, &multipart.FileHeader{Filename: "../escape.md"},
		"../escape.md",
	)
	require.Error(t, err)
	require.Nil(t, response)
	var sourceErr *PixLabPublicSourceError
	require.ErrorAs(t, err, &sourceErr)
	require.Equal(t, 400, sourceErr.Status)
	require.Zero(t, knowledge.uploaded)
}
