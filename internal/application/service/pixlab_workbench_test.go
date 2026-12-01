package service

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/application/access"
	"github.com/Tencent/WeKnora/internal/application/repository"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
)

type pixLabWorkbenchRepoStub struct {
	binding     *types.PixLabProjectBinding
	err         error
	public      map[string]*types.PixLabPublicSourceBinding
	lineages    map[string]*types.AnswerSourceLineage
	upsertCalls int
}

func (r *pixLabWorkbenchRepoStub) GetProjectBinding(
	_ context.Context,
	projectCode string,
) (*types.PixLabProjectBinding, error) {
	if r.err != nil {
		return nil, r.err
	}
	if r.binding == nil || r.binding.ProjectCode != projectCode {
		return nil, errTestBindingNotFound
	}
	copy := *r.binding
	return &copy, nil
}

func (r *pixLabWorkbenchRepoStub) GetPublicSourceBinding(
	_ context.Context, sourceRef string,
) (*types.PixLabPublicSourceBinding, error) {
	binding := r.public[sourceRef]
	if binding == nil {
		return nil, repository.ErrPixLabPublicSourceBindingNotFound
	}
	copy := *binding
	return &copy, nil
}

func (r *pixLabWorkbenchRepoStub) UpsertAnswerSourceLineage(
	_ context.Context, lineage *types.AnswerSourceLineage,
) error {
	r.upsertCalls++
	if r.lineages == nil {
		r.lineages = map[string]*types.AnswerSourceLineage{}
	}
	copy := *lineage
	r.lineages[lineage.MessageID] = &copy
	return nil
}

func (r *pixLabWorkbenchRepoStub) GetAnswerSourceLineageByMessageID(
	_ context.Context, messageID string,
) (*types.AnswerSourceLineage, error) {
	lineage := r.lineages[messageID]
	if lineage == nil {
		return nil, errTestLineageNotFound
	}
	copy := *lineage
	return &copy, nil
}

func (r *pixLabWorkbenchRepoStub) ListAnswerSourceLineageBySessionIDs(
	_ context.Context, sessionIDs []string,
) ([]*types.AnswerSourceLineage, error) {
	wanted := make(map[string]struct{}, len(sessionIDs))
	for _, id := range sessionIDs {
		wanted[id] = struct{}{}
	}
	rows := make([]*types.AnswerSourceLineage, 0, len(r.lineages))
	for _, lineage := range r.lineages {
		if lineage == nil {
			continue
		}
		if _, ok := wanted[lineage.SessionID]; !ok {
			continue
		}
		copy := *lineage
		rows = append(rows, &copy)
	}
	return rows, nil
}

var errTestLineageNotFound = errors.New("answer source lineage not found")

var errTestBindingNotFound = &PixLabWorkbenchError{
	Status: http.StatusNotFound, Code: "TEST_NOT_FOUND", Message: "not found",
}

type pixLabKBServiceStub struct {
	interfaces.KnowledgeBaseService
	kb     *types.KnowledgeBase
	kbs    map[string]*types.KnowledgeBase
	counts map[string]int64
}

func (s *pixLabKBServiceStub) GetKnowledgeBaseByID(_ context.Context, id string) (*types.KnowledgeBase, error) {
	return s.get(id)
}

func (s *pixLabKBServiceStub) GetKnowledgeBaseByIDOnly(_ context.Context, id string) (*types.KnowledgeBase, error) {
	return s.get(id)
}

func (s *pixLabKBServiceStub) FillKnowledgeBaseCounts(_ context.Context, kb *types.KnowledgeBase) error {
	if kb == nil {
		return nil
	}
	if s.counts != nil {
		kb.KnowledgeCount = s.counts[kb.ID]
	}
	return nil
}

func (s *pixLabKBServiceStub) get(id string) (*types.KnowledgeBase, error) {
	kb := s.kb
	if s.kbs != nil {
		kb = s.kbs[id]
	}
	if kb == nil || kb.ID != id {
		return nil, errTestBindingNotFound
	}
	copy := *kb
	return &copy, nil
}

type pixLabKnowledgeServiceStub struct {
	interfaces.KnowledgeService
}

type pixLabTenantRepoStub struct {
	interfaces.TenantRepository
	tenant *types.Tenant
}

func (s *pixLabTenantRepoStub) GetTenantByID(_ context.Context, id uint64) (*types.Tenant, error) {
	if s.tenant == nil || s.tenant.ID != id {
		return nil, errTestBindingNotFound
	}
	copy := *s.tenant
	return &copy, nil
}

type pixLabPrincipalClientStub struct {
	principal     types.PixLabPrincipal
	redeemCalls   int
	validateCalls int
}

func (s *pixLabPrincipalClientStub) Redeem(_ context.Context, _, _ string) (*types.PixLabPrincipal, error) {
	s.redeemCalls++
	copy := s.principal
	return &copy, nil
}

func (s *pixLabPrincipalClientStub) Validate(_ context.Context, _ types.PixLabPrincipal) (*types.PixLabPrincipal, error) {
	s.validateCalls++
	copy := s.principal
	return &copy, nil
}

func TestPixLabBackchannelSignsCanonicalPayload(t *testing.T) {
	t.Parallel()
	fixedNow := time.Unix(1_800_000_000, 0)
	const secret = "test-backchannel-secret"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		body, err := io.ReadAll(request.Body)
		require.NoError(t, err)
		timestamp := request.Header.Get("X-PixLab-Timestamp")
		nonce := request.Header.Get("X-PixLab-Nonce")
		digest := sha256.Sum256(body)
		canonical := strings.Join([]string{
			timestamp, nonce, http.MethodPost, request.URL.Path, hex.EncodeToString(digest[:]),
		}, "\n")
		signer := hmac.New(sha256.New, []byte(secret))
		_, _ = signer.Write([]byte(canonical))
		require.Equal(t, "test-key", request.Header.Get("X-PixLab-Key-Id"))
		require.Equal(t, hex.EncodeToString(signer.Sum(nil)), request.Header.Get("X-PixLab-Signature"))
		require.Equal(t, "1800000000", timestamp)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"data":{"user_id":"u1","project_code":"PROJECT_P","pixlab_session_id":"s1","permission_version":2,"binding_revision":3,"capabilities":["read","upload","chat"]}}`)
	}))
	defer server.Close()

	config := PixLabWorkbenchConfig{
		Enabled: true, InternalBaseURL: server.URL, KeyID: "test-key", Secret: secret,
		PublicOrigin: "http://127.0.0.1:5173", SessionTTL: time.Hour, RequestTimeout: time.Second,
	}
	client := &pixLabHTTPClient{config: config, client: server.Client(), now: func() time.Time { return fixedNow }}
	principal, err := client.Redeem(context.Background(), "one-time-ticket", "PROJECT_P")
	require.NoError(t, err)
	require.Equal(t, "u1", principal.UserID)
	require.Equal(t, 3, principal.BindingRevision)
}

func TestPixLabWorkbenchSessionScopesProjectCSRFAndBinding(t *testing.T) {
	t.Parallel()
	mini := miniredis.RunT(t)
	redisClient := redis.NewClient(&redis.Options{Addr: mini.Addr()})
	t.Cleanup(func() { _ = redisClient.Close() })

	binding := &types.PixLabProjectBinding{
		ProjectCode: "PROJECT_P", ProjectName: "Project P", TenantID: 10000,
		KnowledgeBaseID: "kb-p", AgentID: "agent-p", Status: types.PixLabBindingStatusActive, Revision: 3,
	}
	principalClient := &pixLabPrincipalClientStub{principal: types.PixLabPrincipal{
		UserID: "pixlab-user", ProjectCode: "PROJECT_P", PixLabSessionID: "pixlab-session",
		PermissionVersion: 2, BindingRevision: 3,
		Capabilities: []string{types.PixLabCapabilityRead, types.PixLabCapabilityUpload, types.PixLabCapabilityChat},
	}}
	service := NewPixLabWorkbenchServiceWithConfig(
		PixLabWorkbenchConfig{
			Enabled: true, InternalBaseURL: "http://pixlab.test", KeyID: "key", Secret: "secret",
			PublicOrigin: "http://127.0.0.1:5173", SessionTTL: time.Hour, RequestTimeout: time.Second,
		},
		&pixLabWorkbenchRepoStub{binding: binding}, redisClient,
		&pixLabKBServiceStub{kb: &types.KnowledgeBase{ID: "kb-p", TenantID: 10000}}, nil,
		&pixLabTenantRepoStub{tenant: &types.Tenant{ID: 10000}},
		&pixLabKnowledgeServiceStub{}, principalClient,
	)

	sessionToken, csrfToken, _, _, err := service.ExchangeTicket(context.Background(), "ticket", "PROJECT_P")
	require.NoError(t, err)
	require.NotEmpty(t, sessionToken)
	require.NotEmpty(t, csrfToken)
	require.NotContains(t, mini.Keys()[0], sessionToken, "raw session token must not be used as the Redis key")

	session, resolved, _, scoped, err := service.Authenticate(
		context.Background(), sessionToken, "PROJECT_P", csrfToken, true,
	)
	require.NoError(t, err)
	require.Equal(t, "pixlab-user", session.Principal.UserID)
	require.Equal(t, "kb-p", resolved.KnowledgeBaseID)
	tenantID, ok := types.TenantIDFromContext(scoped)
	require.True(t, ok)
	require.Equal(t, uint64(10000), tenantID)
	tenant, ok := scoped.Value(types.TenantInfoContextKey).(*types.Tenant)
	require.True(t, ok)
	require.Equal(t, uint64(10000), tenant.ID)
	userID, ok := types.UserIDFromContext(scoped)
	require.True(t, ok)
	require.Equal(t, "pixlab:pixlab-user", userID)
	require.Equal(t, types.TenantRoleContributor, types.TenantRoleFromContext(scoped))
	require.Equal(t, types.Caller{
		TenantID: 10000,
		UserID:   "pixlab:pixlab-user",
		Role:     types.TenantRoleContributor,
	}, types.CallerFromContext(scoped))

	mini.FastForward(10 * time.Minute)
	remainingBefore, err := redisClient.PTTL(context.Background(), sessionRedisKey(sessionToken)).Result()
	require.NoError(t, err)
	resumedCSRF, resumedTTL, resumedSession, resumedBinding, err := service.ResumeSession(
		context.Background(), sessionToken, "PROJECT_P",
	)
	require.NoError(t, err)
	require.NotEmpty(t, resumedCSRF)
	require.NotEqual(t, csrfToken, resumedCSRF)
	require.Equal(t, "pixlab-user", resumedSession.Principal.UserID)
	require.Equal(t, "kb-p", resumedBinding.KnowledgeBaseID)
	remainingAfter, err := redisClient.PTTL(context.Background(), sessionRedisKey(sessionToken)).Result()
	require.NoError(t, err)
	require.LessOrEqual(t, remainingAfter, remainingBefore)
	require.GreaterOrEqual(t, remainingAfter, remainingBefore-time.Second)
	require.LessOrEqual(t, resumedTTL, remainingBefore)
	require.GreaterOrEqual(t, resumedTTL, remainingBefore-time.Second)
	_, _, _, _, err = service.Authenticate(context.Background(), sessionToken, "PROJECT_P", csrfToken, true)
	assertWorkbenchError(t, err, http.StatusForbidden, "CSRF_FAILED")
	_, _, _, _, err = service.Authenticate(context.Background(), sessionToken, "PROJECT_P", resumedCSRF, true)
	require.NoError(t, err)
	csrfToken = resumedCSRF

	_, _, _, _, err = service.Authenticate(context.Background(), sessionToken, "PROJECT_OTHER", csrfToken, true)
	assertWorkbenchError(t, err, http.StatusNotFound, "SESSION_SCOPE_MISMATCH")
	_, _, _, _, err = service.Authenticate(context.Background(), sessionToken, "PROJECT_P", "wrong", true)
	assertWorkbenchError(t, err, http.StatusForbidden, "CSRF_FAILED")

	principalClient.principal.Capabilities = nil
	_, _, _, _, err = service.Authenticate(context.Background(), sessionToken, "PROJECT_P", csrfToken, true)
	assertWorkbenchError(t, err, http.StatusForbidden, "PROJECT_FORBIDDEN")
	principalClient.principal.Capabilities = []string{
		types.PixLabCapabilityRead, types.PixLabCapabilityUpload, types.PixLabCapabilityChat,
	}

	binding.Revision = 4
	_, _, _, _, err = service.Authenticate(context.Background(), sessionToken, "PROJECT_P", csrfToken, true)
	assertWorkbenchError(t, err, http.StatusConflict, "BINDING_CHANGED")

	err = service.DeleteAuthenticatedSession(context.Background(), sessionToken, "wrong")
	assertWorkbenchError(t, err, http.StatusForbidden, "CSRF_FAILED")
	binding.Revision = 3
	require.NoError(t, service.DeleteAuthenticatedSession(context.Background(), sessionToken, csrfToken))
	require.Empty(t, mini.Keys())
}

func TestMemoryLabWorkbenchUsesIndependentBridgeAndUserNamespace(t *testing.T) {
	t.Parallel()
	mini := miniredis.RunT(t)
	redisClient := redis.NewClient(&redis.Options{Addr: mini.Addr()})
	t.Cleanup(func() { _ = redisClient.Close() })

	binding := &types.PixLabProjectBinding{
		ProjectCode: "MEMORYLAB_MRA", ProjectName: "MemoryLab MRA", TenantID: 10000,
		KnowledgeBaseID: "kb-memorylab", AgentID: "builtin-quick-answer",
		Status: types.PixLabBindingStatusActive, Revision: 1,
	}
	pixLabClient := &pixLabPrincipalClientStub{}
	memoryLabClient := &pixLabPrincipalClientStub{principal: types.PixLabPrincipal{
		UserID: "memory-user", ProjectCode: "MEMORYLAB_MRA", PixLabSessionID: "memory-session",
		PermissionVersion: 4, BindingRevision: 1,
		Capabilities: []string{types.PixLabCapabilityRead, types.PixLabCapabilityChat},
	}}
	service := NewPixLabWorkbenchServiceWithConfig(
		PixLabWorkbenchConfig{
			Enabled: true, InternalBaseURL: "http://pixlab.test", KeyID: "pix-key", Secret: "pix-secret",
			PublicOrigin: "http://127.0.0.1:5173", SessionTTL: time.Hour, RequestTimeout: time.Second,
		},
		&pixLabWorkbenchRepoStub{binding: binding}, redisClient,
		&pixLabKBServiceStub{kb: &types.KnowledgeBase{ID: "kb-memorylab", TenantID: 10000}}, nil,
		&pixLabTenantRepoStub{tenant: &types.Tenant{ID: 10000}},
		&pixLabKnowledgeServiceStub{}, pixLabClient,
	)
	service.memoryLabProjectCode = "MEMORYLAB_MRA"
	service.memoryLabConfig = PixLabWorkbenchConfig{
		Source: "memorylab", HeaderPrefix: "X-MemoryLab", UserIDPrefix: "memorylab:",
		Channel: "memorylab-workbench", Enabled: true, InternalBaseURL: "http://memorylab.test",
		KeyID: "memory-key", Secret: "memory-secret", PublicOrigin: "http://127.0.0.1:7891",
		SessionTTL: time.Hour, RequestTimeout: time.Second,
	}
	service.memoryLabPrincipal = memoryLabClient

	sessionToken, csrfToken, _, _, err := service.ExchangeTicket(
		context.Background(), "memory-ticket", "MEMORYLAB_MRA",
	)
	require.NoError(t, err)
	require.Equal(t, 0, pixLabClient.redeemCalls)
	require.Equal(t, 1, memoryLabClient.redeemCalls)

	session, _, _, scoped, err := service.Authenticate(
		context.Background(), sessionToken, "MEMORYLAB_MRA", csrfToken, true,
	)
	require.NoError(t, err)
	require.Equal(t, "memorylab:memory-user", service.WorkbenchUserID(session.Principal))
	userID, ok := types.UserIDFromContext(scoped)
	require.True(t, ok)
	require.Equal(t, "memorylab:memory-user", userID)
	require.Equal(t, "memorylab-workbench", service.WorkbenchChannel("MEMORYLAB_MRA"))
	require.Equal(t, 0, pixLabClient.validateCalls)
	require.Equal(t, 1, memoryLabClient.validateCalls)
}

func TestMemoryLabBackchannelUsesMemoryLabHeaders(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		require.Equal(t, "memory-key", request.Header.Get("X-MemoryLab-Key-Id"))
		require.Empty(t, request.Header.Get("X-PixLab-Key-Id"))
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"data":{"user_id":"u1","project_code":"MEMORYLAB_MRA","pixlab_session_id":"s1","permission_version":1,"binding_revision":1,"capabilities":["read"]}}`)
	}))
	defer server.Close()

	client := &pixLabHTTPClient{
		config: PixLabWorkbenchConfig{
			Source: "memorylab", HeaderPrefix: "X-MemoryLab", Enabled: true,
			InternalBaseURL: server.URL, KeyID: "memory-key", Secret: "memory-secret",
			PublicOrigin: "http://127.0.0.1:7891", SessionTTL: time.Hour, RequestTimeout: time.Second,
		},
		client: server.Client(), now: time.Now,
	}
	principal, err := client.Redeem(context.Background(), "ticket", "MEMORYLAB_MRA")
	require.NoError(t, err)
	require.Equal(t, "MEMORYLAB_MRA", principal.ProjectCode)
}

func TestPixLabBackchannelErrorShapeAcceptsFastAPIDetail(t *testing.T) {
	t.Parallel()
	err := decodePixLabError(http.StatusUnauthorized, []byte(`{"detail":{"code":"UNAUTHENTICATED","message":"expired"}}`))
	assertWorkbenchError(t, err, http.StatusUnauthorized, "UNAUTHENTICATED")
}

func TestPixLabWorkbenchSessionJSONNeverContainsRawTokens(t *testing.T) {
	t.Parallel()
	raw, err := json.Marshal(types.PixLabWorkbenchSession{
		Principal: types.PixLabPrincipal{UserID: "u1"}, CSRFHash: strings.Repeat("a", 64),
	})
	require.NoError(t, err)
	require.NotContains(t, string(raw), "session-token")
	require.NotContains(t, string(raw), "csrf-token")
}

func assertWorkbenchError(t *testing.T, err error, status int, code string) {
	t.Helper()
	var target *PixLabWorkbenchError
	require.ErrorAs(t, err, &target)
	require.Equal(t, status, target.Status)
	require.Equal(t, code, target.Code)
}

// newWorkbenchGrantFixture builds the smallest workbench service that can mint a
// session, returning the service and the KB its binding points at.
func newWorkbenchGrantFixture(
	t *testing.T, capabilities []string,
) (*PixLabWorkbenchService, *types.KnowledgeBase, *pixLabPrincipalClientStub) {
	t.Helper()
	mini := miniredis.RunT(t)
	redisClient := redis.NewClient(&redis.Options{Addr: mini.Addr()})
	t.Cleanup(func() { _ = redisClient.Close() })
	binding := &types.PixLabProjectBinding{
		ProjectCode: "PROJECT_P", ProjectName: "Project P", TenantID: 10000,
		KnowledgeBaseID: "kb-p", AgentID: "agent-p", Status: types.PixLabBindingStatusActive, Revision: 3,
	}
	principalClient := &pixLabPrincipalClientStub{principal: types.PixLabPrincipal{
		UserID: "pixlab-user", ProjectCode: "PROJECT_P", PixLabSessionID: "pixlab-session",
		PermissionVersion: 2, BindingRevision: 3, Capabilities: capabilities,
	}}
	kb := &types.KnowledgeBase{ID: "kb-p", TenantID: 10000}
	service := NewPixLabWorkbenchServiceWithConfig(
		PixLabWorkbenchConfig{
			Enabled: true, InternalBaseURL: "http://pixlab.test", KeyID: "key", Secret: "secret",
			PublicOrigin: "http://127.0.0.1:5173", SessionTTL: time.Hour, RequestTimeout: time.Second,
		},
		&pixLabWorkbenchRepoStub{binding: binding}, redisClient,
		&pixLabKBServiceStub{kb: kb}, nil,
		&pixLabTenantRepoStub{tenant: &types.Tenant{ID: 10000}},
		&pixLabKnowledgeServiceStub{}, principalClient,
	)
	return service, kb, principalClient
}

func TestPixLabWorkbenchWriteGrantCoversTheBoundKnowledgeBaseOnly(t *testing.T) {
	t.Parallel()
	service, kb, _ := newWorkbenchGrantFixture(t, []string{
		types.PixLabCapabilityRead, types.PixLabCapabilityUpload, types.PixLabCapabilityChat,
	})
	sessionToken, csrfToken, _, _, err := service.ExchangeTicket(context.Background(), "ticket", "PROJECT_P")
	require.NoError(t, err)
	_, _, _, scoped, err := service.Authenticate(context.Background(), sessionToken, "PROJECT_P", csrfToken, true)
	require.NoError(t, err)

	// The service layer (in-place update, reparse) requires this grant; without it
	// every workbench write would be rejected as "no permission to modify this KB".
	require.NoError(t, access.RequireKBWrite(scoped, kb),
		"an upload-capable workbench principal may write the bound knowledge base")
	require.ErrorIs(t,
		access.RequireKBWrite(scoped, &types.KnowledgeBase{ID: "kb-other", TenantID: 10000}),
		access.ErrForbidden,
		"the grant must not extend to another knowledge base")
}

func TestPixLabWorkbenchReadOnlyPrincipalGetsNoWriteGrant(t *testing.T) {
	t.Parallel()
	service, kb, _ := newWorkbenchGrantFixture(t, []string{
		types.PixLabCapabilityRead, types.PixLabCapabilityChat,
	})
	sessionToken, csrfToken, _, _, err := service.ExchangeTicket(context.Background(), "ticket", "PROJECT_P")
	require.NoError(t, err)
	_, _, _, scoped, err := service.Authenticate(context.Background(), sessionToken, "PROJECT_P", csrfToken, true)
	require.NoError(t, err)

	require.Equal(t, types.TenantRoleViewer, types.TenantRoleFromContext(scoped))
	require.ErrorIs(t, access.RequireKBWrite(scoped, kb), access.ErrForbidden,
		"a project member without upload must not be able to modify the knowledge base")
}
