package handler

import (
	"bytes"
	"context"
	"errors"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"sync"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/application/repository"
	appservice "github.com/Tencent/WeKnora/internal/application/service"
	sessionhandler "github.com/Tencent/WeKnora/internal/handler/session"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/alicebob/miniredis/v2"
	"github.com/gin-gonic/gin"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
)

type handlerWorkbenchRepo struct {
	binding     *types.PixLabProjectBinding
	public      map[string]*types.PixLabPublicSourceBinding
	lineages    map[string]*types.AnswerSourceLineage
	upsertCalls int
	upserted    []*types.AnswerSourceLineage
}

func (r *handlerWorkbenchRepo) GetProjectBinding(_ context.Context, _ string) (*types.PixLabProjectBinding, error) {
	copy := *r.binding
	return &copy, nil
}

func (r *handlerWorkbenchRepo) GetPublicSourceBinding(
	_ context.Context, sourceRef string,
) (*types.PixLabPublicSourceBinding, error) {
	binding := r.public[sourceRef]
	if binding == nil {
		return nil, repository.ErrPixLabPublicSourceBindingNotFound
	}
	copy := *binding
	return &copy, nil
}

func (r *handlerWorkbenchRepo) UpsertAnswerSourceLineage(
	_ context.Context, lineage *types.AnswerSourceLineage,
) error {
	r.upsertCalls++
	r.upserted = append(r.upserted, lineage)
	if r.lineages == nil {
		r.lineages = map[string]*types.AnswerSourceLineage{}
	}
	r.lineages[lineage.MessageID] = lineage
	return nil
}

func (r *handlerWorkbenchRepo) GetAnswerSourceLineageByMessageID(
	_ context.Context, messageID string,
) (*types.AnswerSourceLineage, error) {
	lineage := r.lineages[messageID]
	if lineage == nil {
		return nil, errors.New("answer source lineage not found")
	}
	copy := *lineage
	return &copy, nil
}

func (r *handlerWorkbenchRepo) ListAnswerSourceLineageBySessionIDs(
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

type handlerWorkbenchKB struct {
	interfaces.KnowledgeBaseService
	kb     *types.KnowledgeBase
	kbs    map[string]*types.KnowledgeBase
	counts map[string]int64
}

func (s *handlerWorkbenchKB) GetKnowledgeBaseByID(_ context.Context, id string) (*types.KnowledgeBase, error) {
	return s.get(id)
}

func (s *handlerWorkbenchKB) GetKnowledgeBaseByIDOnly(_ context.Context, id string) (*types.KnowledgeBase, error) {
	return s.get(id)
}

func (s *handlerWorkbenchKB) FillKnowledgeBaseCounts(_ context.Context, kb *types.KnowledgeBase) error {
	if kb != nil && s.counts != nil {
		kb.KnowledgeCount = s.counts[kb.ID]
	}
	return nil
}

func (s *handlerWorkbenchKB) get(id string) (*types.KnowledgeBase, error) {
	kb := s.kb
	if s.kbs != nil {
		kb = s.kbs[id]
	}
	if kb == nil {
		return nil, errors.New("knowledge base not found")
	}
	copy := *kb
	return &copy, nil
}

type handlerWorkbenchKnowledge struct {
	interfaces.KnowledgeService
	testT        *testing.T
	createCalls  int
	kbID         string
	metadata     map[string]string
	userID       string
	tenantID     uint64
	tenantInfoID uint64
	documents    map[string]*types.Knowledge
	kbDocuments  []*types.Knowledge
	reparseCalls int
	replaceCalls int
	replaceID    string
	replaceName  string
	replaceMeta  map[string]string
	replaceErr   error
}

func (s *handlerWorkbenchKnowledge) ReplaceKnowledgeFile(
	_ context.Context,
	id string,
	_ *multipart.FileHeader,
	customFileName string,
	metadata map[string]string,
) (*types.Knowledge, error) {
	s.replaceCalls++
	s.replaceID = id
	s.replaceName = customFileName
	s.replaceMeta = metadata
	if s.replaceErr != nil {
		return nil, s.replaceErr
	}
	document := s.documents[id]
	if document == nil {
		return nil, errors.New("knowledge not found")
	}
	cloned := *document
	cloned.FileHash = "hash-v2"
	cloned.ParseStatus = types.ParseStatusPending
	return &cloned, nil
}

func (s *handlerWorkbenchKnowledge) ListKnowledgeByKnowledgeBaseID(
	_ context.Context, _ string,
) ([]*types.Knowledge, error) {
	return s.kbDocuments, nil
}

func (s *handlerWorkbenchKnowledge) ReparseKnowledge(
	_ context.Context,
	id string,
	_ *types.KnowledgeProcessOverrides,
) (*types.Knowledge, error) {
	document := s.documents[id]
	if document == nil {
		return nil, errors.New("knowledge not found")
	}
	s.reparseCalls++
	copy := *document
	copy.ParseStatus = types.ParseStatusPending
	return &copy, nil
}

func (s *handlerWorkbenchKnowledge) GetKnowledgeByID(_ context.Context, id string) (*types.Knowledge, error) {
	document := s.documents[id]
	if document == nil {
		return nil, errors.New("knowledge not found")
	}
	copy := *document
	return &copy, nil
}

// GetKnowledgeByIDOnly serves the cross-tenant PUBLIC source fallback used by
// the document/citation reauthorization paths.
func (s *handlerWorkbenchKnowledge) GetKnowledgeByIDOnly(_ context.Context, id string) (*types.Knowledge, error) {
	return s.GetKnowledgeByID(context.Background(), id)
}

func (s *handlerWorkbenchKnowledge) CreateKnowledgeFromFile(
	ctx context.Context,
	kbID string,
	file *multipart.FileHeader,
	metadata map[string]string,
	_ *bool,
	customFileName string,
	_ []string,
	channel string,
	_ *types.KnowledgeProcessOverrides,
) (*types.Knowledge, error) {
	s.createCalls++
	s.kbID = kbID
	s.metadata = metadata
	s.tenantID, _ = types.TenantIDFromContext(ctx)
	if tenant, ok := ctx.Value(types.TenantInfoContextKey).(*types.Tenant); ok && tenant != nil {
		s.tenantInfoID = tenant.ID
	}
	s.userID, _ = types.UserIDFromContext(ctx)
	folder, name := types.SplitKnowledgeRelativePath(customFileName)
	require.Equal(s.testT, "pixlab-workbench", channel)
	return &types.Knowledge{
		ID: "knowledge-1", KnowledgeBaseID: kbID, FileName: name,
		FolderPath: folder, ParseStatus: types.ParseStatusPending,
	}, nil
}

type handlerWorkbenchTenantRepo struct {
	interfaces.TenantRepository
	tenant *types.Tenant
}

func (r *handlerWorkbenchTenantRepo) GetTenantByID(_ context.Context, _ uint64) (*types.Tenant, error) {
	copy := *r.tenant
	return &copy, nil
}

func (s *handlerWorkbenchKnowledge) withTest(t *testing.T) *handlerWorkbenchKnowledge {
	s.testT = t
	return s
}

type handlerPrincipalClient struct {
	mu          sync.RWMutex
	principal   types.PixLabPrincipal
	validateErr error
}

func (c *handlerPrincipalClient) Redeem(_ context.Context, _, _ string) (*types.PixLabPrincipal, error) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	copy := c.principal
	return &copy, nil
}

func (c *handlerPrincipalClient) Validate(_ context.Context, _ types.PixLabPrincipal) (*types.PixLabPrincipal, error) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if c.validateErr != nil {
		return nil, c.validateErr
	}
	copy := c.principal
	return &copy, nil
}

func (c *handlerPrincipalClient) failValidation(err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.validateErr = err
}

type workbenchHandlerFixture struct {
	handler         *PixLabWorkbenchHandler
	knowledge       *handlerWorkbenchKnowledge
	sessionToken    string
	csrfToken       string
	redis           *redis.Client
	principalClient *handlerPrincipalClient
	repo            *handlerWorkbenchRepo
	kbService       *handlerWorkbenchKB
	binding         *types.PixLabProjectBinding
}

// updatePrincipal mutates the principal the host validate endpoint returns.
// The next request through AuthenticateProject picks the change up.
func (f *workbenchHandlerFixture) updatePrincipal(mutate func(*types.PixLabPrincipal)) {
	f.principalClient.mu.Lock()
	defer f.principalClient.mu.Unlock()
	mutate(&f.principalClient.principal)
}

type handlerSessionService struct {
	interfaces.SessionService
	sessions []*types.Session
}

func (s *handlerSessionService) GetOwnedSession(ctx context.Context, id string) (*types.Session, error) {
	owner, _ := types.UserIDFromContext(ctx)
	for _, session := range s.sessions {
		if session != nil && session.ID == id && session.UserID == owner {
			copy := *session
			return &copy, nil
		}
	}
	return nil, errors.New("session not found")
}

func (s *handlerSessionService) GetSessionsByTenant(ctx context.Context) ([]*types.Session, error) {
	owner, _ := types.UserIDFromContext(ctx)
	result := make([]*types.Session, 0, len(s.sessions))
	for _, session := range s.sessions {
		if session != nil && session.UserID == owner {
			copy := *session
			result = append(result, &copy)
		}
	}
	return result, nil
}

type handlerMessageService struct {
	interfaces.MessageService
	messages map[string][]*types.Message
	calls    int
}

type handlerChunkService struct {
	interfaces.ChunkService
	chunks    map[string]*types.Chunk
	list      []*types.Chunk
	getCalls  int
	listCalls int
}

func (s *handlerChunkService) GetChunkByID(_ context.Context, id string) (*types.Chunk, error) {
	s.getCalls++
	chunk := s.chunks[id]
	if chunk == nil {
		return nil, errors.New("chunk not found")
	}
	copy := *chunk
	return &copy, nil
}

// GetChunkByIDOnly serves the cross-tenant PUBLIC source fallback.
func (s *handlerChunkService) GetChunkByIDOnly(ctx context.Context, id string) (*types.Chunk, error) {
	return s.GetChunkByID(ctx, id)
}

func (s *handlerChunkService) ListPagedChunksByKnowledgeID(
	_ context.Context,
	_ string,
	page *types.Pagination,
	_ []types.ChunkType,
) (*types.PageResult, error) {
	s.listCalls++
	rows := make([]*types.Chunk, 0, len(s.list))
	for _, chunk := range s.list {
		if chunk == nil {
			rows = append(rows, nil)
			continue
		}
		copy := *chunk
		rows = append(rows, &copy)
	}
	return types.NewPageResult(int64(len(rows)), page, rows), nil
}

func (s *handlerMessageService) GetRecentMessagesBySession(
	_ context.Context, sessionID string, _ int,
) ([]*types.Message, error) {
	s.calls++
	return s.messages[sessionID], nil
}

func newWorkbenchHandlerFixture(t *testing.T) *workbenchHandlerFixture {
	t.Helper()
	mini := miniredis.RunT(t)
	redisClient := redis.NewClient(&redis.Options{Addr: mini.Addr()})
	t.Cleanup(func() { _ = redisClient.Close() })
	binding := &types.PixLabProjectBinding{
		ProjectCode: "PROJECT_P", ProjectName: "Project P", TenantID: 10000,
		KnowledgeBaseID: "kb-p", AgentID: "agent-p", Status: types.PixLabBindingStatusActive, Revision: 3,
	}
	knowledge := (&handlerWorkbenchKnowledge{}).withTest(t)
	principalClient := &handlerPrincipalClient{principal: types.PixLabPrincipal{
		UserID: "pixlab-user", ProjectCode: "PROJECT_P", PixLabSessionID: "pixlab-session",
		PermissionVersion: 2, BindingRevision: 3,
		Capabilities: []string{types.PixLabCapabilityRead, types.PixLabCapabilityUpload, types.PixLabCapabilityChat},
	}}
	repo := &handlerWorkbenchRepo{binding: binding}
	kbService := &handlerWorkbenchKB{
		kbs: map[string]*types.KnowledgeBase{
			"kb-p": {ID: "kb-p", TenantID: 10000, Name: "Project KB"},
		},
		counts: map[string]int64{"kb-p": 3},
	}
	service := appservice.NewPixLabWorkbenchServiceWithConfig(
		appservice.PixLabWorkbenchConfig{
			Enabled: true, InternalBaseURL: "http://pixlab.test", KeyID: "key", Secret: "secret",
			PublicOrigin: "http://127.0.0.1:5173", SessionTTL: time.Hour, RequestTimeout: time.Second,
		},
		repo, redisClient,
		kbService, nil,
		&handlerWorkbenchTenantRepo{tenant: &types.Tenant{ID: 10000}},
		knowledge, principalClient,
	)
	sessionToken, csrfToken, _, _, err := service.ExchangeTicket(context.Background(), "ticket", "PROJECT_P")
	require.NoError(t, err)
	return &workbenchHandlerFixture{
		handler: NewPixLabWorkbenchHandler(service), knowledge: knowledge,
		sessionToken: sessionToken, csrfToken: csrfToken, redis: redisClient,
		principalClient: principalClient, repo: repo, kbService: kbService, binding: binding,
	}
}

func TestPixLabWorkbenchStreamAuthorizationRevocationCancelsRequest(t *testing.T) {
	gin.SetMode(gin.TestMode)
	fixture := newWorkbenchHandlerFixture(t)
	fixture.handler.streamAuthorizationCheckInterval = 5 * time.Millisecond
	fixture.principalClient.failValidation(errors.New("membership revoked"))

	response := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(response)
	c.Request = httptest.NewRequest(http.MethodGet, "/api/v1/pixlab-workbench/projects/PROJECT_P/sessions/s1/continue-stream", nil)
	c.Request.AddCookie(&http.Cookie{Name: appservice.PixLabWorkbenchCookieName, Value: fixture.sessionToken})
	c.Params = gin.Params{{Key: "project_code", Value: "PROJECT_P"}}

	stop := fixture.handler.watchStreamAuthorization(c, 0)
	defer stop()

	select {
	case <-c.Request.Context().Done():
	case <-time.After(time.Second):
		t.Fatal("stream request remained active after PixLab authorization was revoked")
	}
}

func TestPixLabWorkbenchResumeWithoutCookieIsQuiet(t *testing.T) {
	gin.SetMode(gin.TestMode)
	fixture := newWorkbenchHandlerFixture(t)
	router := gin.New()
	router.POST("/api/v1/pixlab-workbench/session/resume", fixture.handler.ResumeSession)

	request := httptest.NewRequest(
		http.MethodPost,
		"/api/v1/pixlab-workbench/session/resume",
		bytes.NewBufferString(`{"project_code":"PROJECT_P"}`),
	)
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Origin", "http://127.0.0.1:5173")
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)

	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	require.Contains(t, response.Body.String(), `"resumed":false`)
	require.NotContains(t, response.Body.String(), "csrf_token")
}

func TestPixLabWorkbenchResumeRotatesCSRFForValidCookie(t *testing.T) {
	gin.SetMode(gin.TestMode)
	fixture := newWorkbenchHandlerFixture(t)
	router := gin.New()
	router.POST("/api/v1/pixlab-workbench/session/resume", fixture.handler.ResumeSession)

	request := httptest.NewRequest(
		http.MethodPost,
		"/api/v1/pixlab-workbench/session/resume",
		bytes.NewBufferString(`{"project_code":"PROJECT_P"}`),
	)
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Origin", "http://127.0.0.1:5173")
	request.AddCookie(&http.Cookie{Name: appservice.PixLabWorkbenchCookieName, Value: fixture.sessionToken})
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)

	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	require.Contains(t, response.Body.String(), `"resumed":true`)
	require.Contains(t, response.Body.String(), `"project_code":"PROJECT_P"`)
	require.Contains(t, response.Body.String(), "csrf_token")
	require.NotContains(t, response.Body.String(), fixture.csrfToken)
	require.NotEmpty(t, response.Header().Values("Set-Cookie"))
}

func TestPixLabWorkbenchDocumentRetryCapabilityIsUploaderAndStatusScoped(t *testing.T) {
	principal := types.PixLabPrincipal{
		UserID:       "pixlab-user",
		Capabilities: []string{types.PixLabCapabilityRead, types.PixLabCapabilityUpload},
	}
	document := &types.Knowledge{
		ID:          "document-1",
		ParseStatus: types.ParseStatusFailed,
		Metadata:    types.JSON(`{"pixlab_uploader_user_id":"pixlab-user"}`),
	}

	require.True(t, newPixLabDocumentView(document, principal).CanReparse)

	otherUser := principal
	otherUser.UserID = "other-user"
	require.False(t, newPixLabDocumentView(document, otherUser).CanReparse)

	readOnly := principal
	readOnly.Capabilities = []string{types.PixLabCapabilityRead}
	require.False(t, newPixLabDocumentView(document, readOnly).CanReparse)

	completed := *document
	completed.ParseStatus = types.ParseStatusCompleted
	require.False(t, newPixLabDocumentView(&completed, principal).CanReparse)

	cancelled := *document
	cancelled.ParseStatus = types.ParseStatusCancelled
	require.True(t, newPixLabDocumentView(&cancelled, principal).CanReparse)
}

func TestPixLabWorkbenchUploadUsesBoundKnowledgeBaseAndTrustedMetadata(t *testing.T) {
	gin.SetMode(gin.TestMode)
	fixture := newWorkbenchHandlerFixture(t)
	router := gin.New()
	router.POST(
		"/api/v1/pixlab-workbench/projects/:project_code/documents",
		fixture.handler.AuthenticateProject(), fixture.handler.UploadDocument,
	)

	request := multipartUploadRequest(t, "/api/v1/pixlab-workbench/projects/PROJECT_P/documents", "file", "notes.txt", "spec/notes.txt")
	request.Header.Set("Origin", "http://127.0.0.1:5173")
	request.Header.Set("X-CSRF-Token", fixture.csrfToken)
	request.AddCookie(&http.Cookie{Name: appservice.PixLabWorkbenchCookieName, Value: fixture.sessionToken})
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)

	require.Equal(t, http.StatusCreated, response.Code, response.Body.String())
	require.Equal(t, 1, fixture.knowledge.createCalls)
	require.Equal(t, "kb-p", fixture.knowledge.kbID)
	require.Equal(t, "PROJECT_P", fixture.knowledge.metadata["pixlab_project_code"])
	require.Equal(t, "pixlab-user", fixture.knowledge.metadata["pixlab_uploader_user_id"])
	require.Equal(t, "pixlab:pixlab-user", fixture.knowledge.metadata["source_principal"])
	require.Equal(t, uint64(10000), fixture.knowledge.tenantID)
	require.Equal(t, uint64(10000), fixture.knowledge.tenantInfoID)
	require.Equal(t, "pixlab:pixlab-user", fixture.knowledge.userID)
}

func TestPixLabWorkbenchUploadRejectsTraversalBeforeKnowledgeService(t *testing.T) {
	gin.SetMode(gin.TestMode)
	fixture := newWorkbenchHandlerFixture(t)
	router := gin.New()
	router.POST(
		"/api/v1/pixlab-workbench/projects/:project_code/documents",
		fixture.handler.AuthenticateProject(), fixture.handler.UploadDocument,
	)

	request := multipartUploadRequest(t, "/api/v1/pixlab-workbench/projects/PROJECT_P/documents", "file", "notes.txt", "../secrets.txt")
	request.Header.Set("Origin", "http://127.0.0.1:5173")
	request.Header.Set("X-CSRF-Token", fixture.csrfToken)
	request.AddCookie(&http.Cookie{Name: appservice.PixLabWorkbenchCookieName, Value: fixture.sessionToken})
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)

	require.Equal(t, http.StatusBadRequest, response.Code, response.Body.String())
	require.Contains(t, response.Body.String(), "INVALID_FILE_NAME")
	require.Zero(t, fixture.knowledge.createCalls)
}

func TestPixLabWorkbenchReparseEnforcesUploaderStatusAndKnowledgeBase(t *testing.T) {
	tests := []struct {
		name       string
		document   *types.Knowledge
		wantStatus int
		wantCode   string
		wantCalls  int
	}{
		{
			name: "own failed document",
			document: &types.Knowledge{
				ID: "document-1", KnowledgeBaseID: "kb-p", ParseStatus: types.ParseStatusFailed,
				Metadata: types.JSON(`{"pixlab_uploader_user_id":"pixlab-user"}`),
			},
			wantStatus: http.StatusAccepted, wantCalls: 1,
		},
		{
			name: "another uploader",
			document: &types.Knowledge{
				ID: "document-1", KnowledgeBaseID: "kb-p", ParseStatus: types.ParseStatusFailed,
				Metadata: types.JSON(`{"pixlab_uploader_user_id":"other-user"}`),
			},
			wantStatus: http.StatusForbidden, wantCode: "PROJECT_FORBIDDEN",
		},
		{
			name: "completed document",
			document: &types.Knowledge{
				ID: "document-1", KnowledgeBaseID: "kb-p", ParseStatus: types.ParseStatusCompleted,
				Metadata: types.JSON(`{"pixlab_uploader_user_id":"pixlab-user"}`),
			},
			wantStatus: http.StatusConflict, wantCode: "DOCUMENT_NOT_RETRYABLE",
		},
		{
			name: "other knowledge base",
			document: &types.Knowledge{
				ID: "document-1", KnowledgeBaseID: "kb-q", ParseStatus: types.ParseStatusFailed,
				Metadata: types.JSON(`{"pixlab_uploader_user_id":"pixlab-user"}`),
			},
			wantStatus: http.StatusNotFound, wantCode: "DOCUMENT_NOT_FOUND",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			gin.SetMode(gin.TestMode)
			fixture := newWorkbenchHandlerFixture(t)
			fixture.knowledge.documents = map[string]*types.Knowledge{"document-1": test.document}
			router := gin.New()
			router.POST(
				"/api/v1/pixlab-workbench/projects/:project_code/documents/:document_id/reparse",
				fixture.handler.AuthenticateProject(), fixture.handler.ReparseDocument,
			)
			request := authenticatedWorkbenchRequest(
				t, fixture, http.MethodPost,
				"/api/v1/pixlab-workbench/projects/PROJECT_P/documents/document-1/reparse",
				bytes.NewBufferString(`{}`),
			)
			request.Header.Set("Content-Type", "application/json")
			response := httptest.NewRecorder()
			router.ServeHTTP(response, request)

			require.Equal(t, test.wantStatus, response.Code, response.Body.String())
			if test.wantCode != "" {
				require.Contains(t, response.Body.String(), test.wantCode)
			}
			require.Equal(t, test.wantCalls, fixture.knowledge.reparseCalls)
		})
	}
}

func TestPixLabWorkbenchWriteRequestsRequireCurrentCSRF(t *testing.T) {
	for _, csrf := range []string{"", "wrong-csrf"} {
		t.Run("csrf="+csrf, func(t *testing.T) {
			gin.SetMode(gin.TestMode)
			fixture := newWorkbenchHandlerFixture(t)
			fixture.knowledge.documents = map[string]*types.Knowledge{
				"document-1": {
					ID: "document-1", KnowledgeBaseID: "kb-p", ParseStatus: types.ParseStatusFailed,
					Metadata: types.JSON(`{"pixlab_uploader_user_id":"pixlab-user"}`),
				},
			}
			router := gin.New()
			router.POST(
				"/api/v1/pixlab-workbench/projects/:project_code/documents/:document_id/reparse",
				fixture.handler.AuthenticateProject(), fixture.handler.ReparseDocument,
			)
			request := authenticatedWorkbenchRequest(
				t, fixture, http.MethodPost,
				"/api/v1/pixlab-workbench/projects/PROJECT_P/documents/document-1/reparse",
				bytes.NewBufferString(`{}`),
			)
			request.Header.Set("X-CSRF-Token", csrf)
			response := httptest.NewRecorder()
			router.ServeHTTP(response, request)

			require.Equal(t, http.StatusForbidden, response.Code, response.Body.String())
			require.Contains(t, response.Body.String(), "CSRF_FAILED")
			require.Zero(t, fixture.knowledge.reparseCalls)
		})
	}
}

func TestPixLabWorkbenchSessionListIsScopedToUserAndProject(t *testing.T) {
	gin.SetMode(gin.TestMode)
	fixture := newWorkbenchHandlerFixture(t)
	projectP, projectQ := "PROJECT_P", "PROJECT_Q"
	sessions := &handlerSessionService{sessions: []*types.Session{
		{ID: "mine-p", TenantID: 10000, UserID: "pixlab:pixlab-user", PixLabProjectCode: &projectP, Title: "mine project p"},
		{ID: "mine-q", TenantID: 10000, UserID: "pixlab:pixlab-user", PixLabProjectCode: &projectQ, Title: "mine project q"},
		{ID: "other-p", TenantID: 10000, UserID: "pixlab:other-user", PixLabProjectCode: &projectP, Title: "other project p"},
	}}
	fixture.handler.sessions = sessions
	fixture.handler.messages = &handlerMessageService{}
	fixture.handler.sessionHandler = &sessionhandler.Handler{}
	router := gin.New()
	router.GET("/api/v1/pixlab-workbench/projects/:project_code/sessions", fixture.handler.AuthenticateProject(), fixture.handler.ListChatSessions)

	request := authenticatedWorkbenchRequest(t, fixture, http.MethodGet, "/api/v1/pixlab-workbench/projects/PROJECT_P/sessions", nil)
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)

	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	require.Contains(t, response.Body.String(), "mine project p")
	require.NotContains(t, response.Body.String(), "mine project q")
	require.NotContains(t, response.Body.String(), "other project p")
}

func TestPixLabWorkbenchMessagesHideCrossUserAndCrossProjectSessions(t *testing.T) {
	gin.SetMode(gin.TestMode)
	fixture := newWorkbenchHandlerFixture(t)
	projectP, projectQ := "PROJECT_P", "PROJECT_Q"
	sessions := &handlerSessionService{sessions: []*types.Session{
		{ID: "other-user", TenantID: 10000, UserID: "pixlab:other-user", PixLabProjectCode: &projectP},
		{ID: "other-project", TenantID: 10000, UserID: "pixlab:pixlab-user", PixLabProjectCode: &projectQ},
	}}
	messages := &handlerMessageService{messages: map[string][]*types.Message{}}
	fixture.handler.sessions = sessions
	fixture.handler.messages = messages
	fixture.handler.sessionHandler = &sessionhandler.Handler{}
	router := gin.New()
	router.GET("/api/v1/pixlab-workbench/projects/:project_code/sessions/:session_id/messages", fixture.handler.AuthenticateProject(), fixture.handler.ChatMessages)

	for _, sessionID := range []string{"other-user", "other-project"} {
		request := authenticatedWorkbenchRequest(t, fixture, http.MethodGet, "/api/v1/pixlab-workbench/projects/PROJECT_P/sessions/"+sessionID+"/messages", nil)
		response := httptest.NewRecorder()
		router.ServeHTTP(response, request)
		require.Equal(t, http.StatusNotFound, response.Code, response.Body.String())
		require.Contains(t, response.Body.String(), "SESSION_SCOPE_MISMATCH")
	}
	require.Zero(t, messages.calls, "message storage must not be queried for an out-of-scope session")
}

func TestPixLabWorkbenchDeleteAndStopHideCrossUserSessions(t *testing.T) {
	gin.SetMode(gin.TestMode)
	fixture := newWorkbenchHandlerFixture(t)
	projectP := "PROJECT_P"
	fixture.handler.sessions = &handlerSessionService{sessions: []*types.Session{
		{ID: "other-user-session", TenantID: 10000, UserID: "pixlab:other-user", PixLabProjectCode: &projectP},
	}}
	fixture.handler.messages = &handlerMessageService{}
	fixture.handler.sessionHandler = &sessionhandler.Handler{}
	router := gin.New()
	router.DELETE(
		"/api/v1/pixlab-workbench/projects/:project_code/sessions/:session_id",
		fixture.handler.AuthenticateProject(), fixture.handler.DeleteChatSession,
	)
	router.POST(
		"/api/v1/pixlab-workbench/projects/:project_code/sessions/:session_id/stop",
		fixture.handler.AuthenticateProject(), fixture.handler.StopChatAnswer,
	)

	for _, methodAndSuffix := range [][2]string{
		{http.MethodDelete, ""},
		{http.MethodPost, "/stop"},
	} {
		request := authenticatedWorkbenchRequest(
			t, fixture, methodAndSuffix[0],
			"/api/v1/pixlab-workbench/projects/PROJECT_P/sessions/other-user-session"+methodAndSuffix[1],
			bytes.NewBufferString(`{}`),
		)
		response := httptest.NewRecorder()
		router.ServeHTTP(response, request)
		require.Equal(t, http.StatusNotFound, response.Code, response.Body.String())
		require.Contains(t, response.Body.String(), "SESSION_SCOPE_MISMATCH")
	}
}

func TestPixLabWorkbenchPreviewHidesOtherKnowledgeBase(t *testing.T) {
	gin.SetMode(gin.TestMode)
	fixture := newWorkbenchHandlerFixture(t)
	fixture.knowledge.documents = map[string]*types.Knowledge{
		"document-q": {ID: "document-q", KnowledgeBaseID: "kb-q"},
	}
	router := gin.New()
	router.GET(
		"/api/v1/pixlab-workbench/projects/:project_code/documents/:document_id/preview",
		fixture.handler.AuthenticateProject(), fixture.handler.PreviewDocument,
	)
	request := authenticatedWorkbenchRequest(
		t, fixture, http.MethodGet,
		"/api/v1/pixlab-workbench/projects/PROJECT_P/documents/document-q/preview",
		nil,
	)
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)

	require.Equal(t, http.StatusNotFound, response.Code, response.Body.String())
	require.Contains(t, response.Body.String(), "DOCUMENT_NOT_FOUND")
}

// A legacy answer (no lineage row) is only visible while every one of its
// references still belongs to the project's private knowledge base. One foreign
// reference is enough to collapse the whole message: filtering citations while
// still returning the answer text would leak the withdrawn content (G1 閹?.3).
func TestPixLabWorkbenchMessageHistoryCollapsesLegacyAnswerWithForeignCitation(t *testing.T) {
	gin.SetMode(gin.TestMode)
	fixture := newWorkbenchHandlerFixture(t)
	projectP := "PROJECT_P"
	fixture.knowledge.documents = map[string]*types.Knowledge{
		"doc-p": {ID: "doc-p", KnowledgeBaseID: "kb-p", FileName: "allowed.md"},
		"doc-q": {ID: "doc-q", KnowledgeBaseID: "kb-q", FileName: "secret.md"},
	}
	fixture.handler.sessions = &handlerSessionService{sessions: []*types.Session{
		{ID: "mine-p", TenantID: 10000, UserID: "pixlab:pixlab-user", PixLabProjectCode: &projectP},
	}}
	fixture.handler.messages = &handlerMessageService{messages: map[string][]*types.Message{
		"mine-p": {{
			ID: "message-1", SessionID: "mine-p", Role: "assistant", Content: "answer", IsCompleted: true,
			KnowledgeReferences: types.References{
				{ID: "ref-p", KnowledgeID: "doc-p", KnowledgeBaseID: "kb-p", KnowledgeTitle: "Allowed"},
				{ID: "ref-q", KnowledgeID: "doc-q", KnowledgeBaseID: "kb-q", KnowledgeTitle: "Secret"},
			},
		}},
	}}
	fixture.handler.sessionHandler = &sessionhandler.Handler{}
	router := gin.New()
	router.GET("/api/v1/pixlab-workbench/projects/:project_code/sessions/:session_id/messages", fixture.handler.AuthenticateProject(), fixture.handler.ChatMessages)

	request := authenticatedWorkbenchRequest(t, fixture, http.MethodGet, "/api/v1/pixlab-workbench/projects/PROJECT_P/sessions/mine-p/messages", nil)
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)

	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	body := response.Body.String()
	require.Contains(t, body, `"visibility":"redacted_scope_changed"`)
	require.Contains(t, body, `"content":null`)
	require.Contains(t, body, `"citations":[]`)
	require.NotContains(t, body, "secret.md")
	require.NotContains(t, body, "allowed.md",
		"the whole message is collapsed, not just its foreign citation")
	require.NotContains(t, body, "ref-q")
}

// A legacy answer whose references all belong to the project's private
// knowledge base stays visible and its citations are labelled PROJECT.
func TestPixLabWorkbenchMessageHistoryKeepsLegacyPrivateAnswerWithSourceLabels(t *testing.T) {
	gin.SetMode(gin.TestMode)
	fixture := newWorkbenchHandlerFixture(t)
	projectP := "PROJECT_P"
	fixture.knowledge.documents = map[string]*types.Knowledge{
		"doc-p": {ID: "doc-p", KnowledgeBaseID: "kb-p", FileName: "allowed.md"},
	}
	fixture.handler.sessions = &handlerSessionService{sessions: []*types.Session{
		{ID: "mine-p", TenantID: 10000, UserID: "pixlab:pixlab-user", PixLabProjectCode: &projectP},
	}}
	fixture.handler.messages = &handlerMessageService{messages: map[string][]*types.Message{
		"mine-p": {{
			ID: "message-1", SessionID: "mine-p", Role: "assistant", Content: "answer", IsCompleted: true,
			KnowledgeReferences: types.References{
				{ID: "ref-p", KnowledgeID: "doc-p", KnowledgeBaseID: "kb-p", KnowledgeTitle: "Allowed"},
			},
		}},
	}}
	fixture.handler.sessionHandler = &sessionhandler.Handler{}
	router := gin.New()
	router.GET("/api/v1/pixlab-workbench/projects/:project_code/sessions/:session_id/messages", fixture.handler.AuthenticateProject(), fixture.handler.ChatMessages)

	request := authenticatedWorkbenchRequest(t, fixture, http.MethodGet, "/api/v1/pixlab-workbench/projects/PROJECT_P/sessions/mine-p/messages", nil)
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)

	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	body := response.Body.String()
	require.Contains(t, body, `"content":"answer"`)
	require.Contains(t, body, `"visibility":"visible"`)
	require.Contains(t, body, `"allowed.md"`)
	require.Contains(t, body, `"source_kind":"PROJECT"`)
	require.Contains(t, body, `"source_label":"Project KB"`)
}

func TestPixLabWorkbenchDocumentStagesHideDocumentsFromOtherKnowledgeBases(t *testing.T) {
	gin.SetMode(gin.TestMode)
	fixture := newWorkbenchHandlerFixture(t)
	fixture.knowledge.documents = map[string]*types.Knowledge{
		"doc-q": {ID: "doc-q", KnowledgeBaseID: "kb-q", FileName: "secret.md"},
	}
	router := gin.New()
	router.GET("/api/v1/pixlab-workbench/projects/:project_code/documents/:document_id/stages", fixture.handler.AuthenticateProject(), fixture.handler.DocumentStages)

	request := authenticatedWorkbenchRequest(t, fixture, http.MethodGet, "/api/v1/pixlab-workbench/projects/PROJECT_P/documents/doc-q/stages", nil)
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)

	require.Equal(t, http.StatusNotFound, response.Code, response.Body.String())
	require.Contains(t, response.Body.String(), "DOCUMENT_NOT_FOUND")
	require.NotContains(t, response.Body.String(), "secret.md")
}

func TestPixLabWorkbenchProjectChunkReturnsSafeView(t *testing.T) {
	gin.SetMode(gin.TestMode)
	fixture := newWorkbenchHandlerFixture(t)
	chunks := &handlerChunkService{chunks: map[string]*types.Chunk{
		"chunk-p": {
			ID: "chunk-p", TenantID: 10000, KnowledgeID: "doc-p", KnowledgeBaseID: "kb-p",
			Content: "project content", ContentRevision: 4, ChunkIndex: 2,
			ChunkType: types.ChunkTypeText, ParentChunkID: "parent-p",
			LastEditorID: "internal-editor", Metadata: types.JSON(`{"private":"value"}`),
		},
	}}
	fixture.handler.chunks = chunks
	router := gin.New()
	router.GET("/api/v1/pixlab-workbench/projects/:project_code/chunks/:chunk_id", fixture.handler.AuthenticateProject(), fixture.handler.GetProjectChunk)

	request := authenticatedWorkbenchRequest(t, fixture, http.MethodGet, "/api/v1/pixlab-workbench/projects/PROJECT_P/chunks/chunk-p", nil)
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)

	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	require.Contains(t, response.Body.String(), `"id":"chunk-p"`)
	require.Contains(t, response.Body.String(), `"knowledge_base_id":"kb-p"`)
	require.Contains(t, response.Body.String(), `"content":"project content"`)
	require.NotContains(t, response.Body.String(), "tenant_id")
	require.NotContains(t, response.Body.String(), "last_editor_id")
	require.NotContains(t, response.Body.String(), "metadata")
	require.NotContains(t, response.Body.String(), "internal-editor")
	require.NotContains(t, response.Body.String(), "private")
	require.Equal(t, 1, chunks.getCalls)
}

func TestPixLabWorkbenchProjectChunkHidesOtherKnowledgeBase(t *testing.T) {
	gin.SetMode(gin.TestMode)
	fixture := newWorkbenchHandlerFixture(t)
	chunks := &handlerChunkService{chunks: map[string]*types.Chunk{
		"chunk-q": {ID: "chunk-q", TenantID: 10000, KnowledgeID: "doc-q", KnowledgeBaseID: "kb-q", Content: "secret"},
	}}
	fixture.handler.chunks = chunks
	router := gin.New()
	router.GET("/api/v1/pixlab-workbench/projects/:project_code/chunks/:chunk_id", fixture.handler.AuthenticateProject(), fixture.handler.GetProjectChunk)

	request := authenticatedWorkbenchRequest(t, fixture, http.MethodGet, "/api/v1/pixlab-workbench/projects/PROJECT_P/chunks/chunk-q", nil)
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)

	require.Equal(t, http.StatusNotFound, response.Code, response.Body.String())
	require.Contains(t, response.Body.String(), "CHUNK_NOT_FOUND")
	require.NotContains(t, response.Body.String(), "secret")
	require.NotContains(t, response.Body.String(), "kb-q")
}

func TestPixLabWorkbenchDocumentChunkRequiresMatchingDocument(t *testing.T) {
	gin.SetMode(gin.TestMode)
	fixture := newWorkbenchHandlerFixture(t)
	chunks := &handlerChunkService{chunks: map[string]*types.Chunk{
		"chunk-p": {ID: "chunk-p", KnowledgeID: "doc-p", KnowledgeBaseID: "kb-p", Content: "project content"},
	}}
	fixture.handler.chunks = chunks
	router := gin.New()
	router.GET("/api/v1/pixlab-workbench/projects/:project_code/documents/:document_id/chunks/:chunk_id", fixture.handler.AuthenticateProject(), fixture.handler.GetDocumentChunk)

	request := authenticatedWorkbenchRequest(t, fixture, http.MethodGet, "/api/v1/pixlab-workbench/projects/PROJECT_P/documents/doc-other/chunks/chunk-p", nil)
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)

	require.Equal(t, http.StatusNotFound, response.Code, response.Body.String())
	require.Contains(t, response.Body.String(), "CHUNK_NOT_FOUND")
	require.NotContains(t, response.Body.String(), "project content")
}

func TestPixLabWorkbenchDocumentChunkListRejectsOtherKnowledgeBaseBeforeChunkQuery(t *testing.T) {
	gin.SetMode(gin.TestMode)
	fixture := newWorkbenchHandlerFixture(t)
	fixture.knowledge.documents = map[string]*types.Knowledge{
		"doc-q": {ID: "doc-q", KnowledgeBaseID: "kb-q", FileName: "secret.md"},
	}
	chunks := &handlerChunkService{list: []*types.Chunk{{ID: "chunk-q", KnowledgeID: "doc-q", KnowledgeBaseID: "kb-q"}}}
	fixture.handler.chunks = chunks
	router := gin.New()
	router.GET("/api/v1/pixlab-workbench/projects/:project_code/documents/:document_id/chunks", fixture.handler.AuthenticateProject(), fixture.handler.ListDocumentChunks)

	request := authenticatedWorkbenchRequest(t, fixture, http.MethodGet, "/api/v1/pixlab-workbench/projects/PROJECT_P/documents/doc-q/chunks", nil)
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)

	require.Equal(t, http.StatusNotFound, response.Code, response.Body.String())
	require.Contains(t, response.Body.String(), "DOCUMENT_NOT_FOUND")
	require.Zero(t, chunks.listCalls, "chunk storage must not be queried for an out-of-scope document")
	require.NotContains(t, response.Body.String(), "secret.md")
}

func TestPixLabWorkbenchDocumentListRejectsInvalidSortValues(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, query := range []string{"sort_by=tenant_id", "sort_order=sideways"} {
		t.Run(query, func(t *testing.T) {
			fixture := newWorkbenchHandlerFixture(t)
			router := gin.New()
			router.GET("/api/v1/pixlab-workbench/projects/:project_code/documents", fixture.handler.AuthenticateProject(), fixture.handler.ListDocuments)

			request := authenticatedWorkbenchRequest(t, fixture, http.MethodGet, "/api/v1/pixlab-workbench/projects/PROJECT_P/documents?"+query, nil)
			response := httptest.NewRecorder()
			router.ServeHTTP(response, request)

			require.Equal(t, http.StatusBadRequest, response.Code, response.Body.String())
			require.Contains(t, response.Body.String(), "INVALID_REQUEST")
		})
	}
}

func authenticatedWorkbenchRequest(
	t *testing.T, fixture *workbenchHandlerFixture, method, target string, body io.Reader,
) *http.Request {
	t.Helper()
	request := httptest.NewRequest(method, target, body)
	request.Header.Set("Origin", "http://127.0.0.1:5173")
	if method != http.MethodGet && method != http.MethodHead {
		request.Header.Set("X-CSRF-Token", fixture.csrfToken)
	}
	request.AddCookie(&http.Cookie{Name: appservice.PixLabWorkbenchCookieName, Value: fixture.sessionToken})
	return request
}

func multipartUploadRequest(
	t *testing.T,
	target, fieldName, uploadName, customFileName string,
) *http.Request {
	t.Helper()
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	header := make(textproto.MIMEHeader)
	header.Set("Content-Disposition", `form-data; name="`+fieldName+`"; filename="`+uploadName+`"`)
	header.Set("Content-Type", "text/plain")
	part, err := writer.CreatePart(header)
	require.NoError(t, err)
	_, err = io.WriteString(part, "unique PixLab embedding test content")
	require.NoError(t, err)
	require.NoError(t, writer.WriteField("fileName", customFileName))
	require.NoError(t, writer.Close())
	request := httptest.NewRequest(http.MethodPost, target, &body)
	request.Header.Set("Content-Type", writer.FormDataContentType())
	return request
}

// ---- in-place document update -------------------------------------------

func replaceFileWorkbenchDocument(uploader string) *types.Knowledge {
	return &types.Knowledge{
		ID: "doc-1", TenantID: 10000, KnowledgeBaseID: "kb-p", Type: "file",
		Title: "spec.md", FileName: "spec.md", FolderPath: "specs",
		FileHash: "hash-v1", FileSize: 1024,
		ParseStatus: types.ParseStatusCompleted,
		Metadata: types.JSON(`{"pixlab_uploader_user_id":"` + uploader +
			`","workbench_uploader_user_id":"` + uploader + `"}`),
	}
}

func TestPixLabWorkbenchReplaceRejectsOtherPeoplesDocumentWithoutGrant(t *testing.T) {
	gin.SetMode(gin.TestMode)
	fixture := newWorkbenchHandlerFixture(t)
	fixture.knowledge.documents = map[string]*types.Knowledge{"doc-1": replaceFileWorkbenchDocument("someone-else")}
	router := gin.New()
	router.POST(
		"/api/v1/pixlab-workbench/projects/:project_code/documents/:document_id/replace-file",
		fixture.handler.AuthenticateProject(), fixture.handler.ReplaceDocument,
	)

	request := multipartUploadRequest(t, "/api/v1/pixlab-workbench/projects/PROJECT_P/documents/doc-1/replace-file",
		"file", "spec-v2.md", "spec.md")
	copyRequest := authenticatedWorkbenchRequest(t, fixture, http.MethodPost, request.URL.String(), request.Body)
	copyRequest.Header.Set("Content-Type", request.Header.Get("Content-Type"))
	response := httptest.NewRecorder()
	router.ServeHTTP(response, copyRequest)

	require.Equal(t, http.StatusForbidden, response.Code, response.Body.String())
	require.Contains(t, response.Body.String(), "DOCUMENT_UPDATE_FORBIDDEN")
	require.Zero(t, fixture.knowledge.replaceCalls,
		"upload permission alone must not overwrite another uploader's document")
}

func TestPixLabWorkbenchReplaceAllowsGrantedPrincipalAndKeepsIdentity(t *testing.T) {
	gin.SetMode(gin.TestMode)
	fixture := newWorkbenchHandlerFixture(t)
	fixture.knowledge.documents = map[string]*types.Knowledge{"doc-1": replaceFileWorkbenchDocument("someone-else")}
	principal := fixture.principalClient.principal
	principal.Capabilities = append(principal.Capabilities, types.PixLabCapabilityDocumentUpdate)
	fixture.principalClient.principal = principal

	router := gin.New()
	router.POST(
		"/api/v1/pixlab-workbench/projects/:project_code/documents/:document_id/replace-file",
		fixture.handler.AuthenticateProject(), fixture.handler.ReplaceDocument,
	)
	request := multipartUploadRequest(t, "/api/v1/pixlab-workbench/projects/PROJECT_P/documents/doc-1/replace-file",
		"file", "spec-v2.md", "spec.md")
	copyRequest := authenticatedWorkbenchRequest(t, fixture, http.MethodPost, request.URL.String(), request.Body)
	copyRequest.Header.Set("Content-Type", request.Header.Get("Content-Type"))
	response := httptest.NewRecorder()
	router.ServeHTTP(response, copyRequest)

	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	require.Contains(t, response.Body.String(), `"id":"doc-1"`, "the document id must survive the update")
	require.Contains(t, response.Body.String(), `"changed":true`)
	require.Equal(t, 1, fixture.knowledge.replaceCalls)
	require.Equal(t, "doc-1", fixture.knowledge.replaceID)
	require.Equal(t, "spec.md", fixture.knowledge.replaceName, "an in-place update keeps the stored name by default")
	// Host-controlled ownership metadata is rewritten from the session, never
	// from the client body.
	require.Equal(t, "pixlab-user", fixture.knowledge.replaceMeta[types.WorkbenchMetadataUploaderUserID])
	require.Equal(t, "pixlab-user", fixture.knowledge.replaceMeta[types.LegacyPixLabMetadataUploaderUserID])
	require.Equal(t, "PROJECT_P", fixture.knowledge.replaceMeta[types.WorkbenchMetadataProjectCode])
	require.Equal(t, "pixlab", fixture.knowledge.replaceMeta[types.WorkbenchMetadataSource])
	// The previous owner is preserved for traceability.
	require.Equal(t, "someone-else", fixture.knowledge.replaceMeta[types.WorkbenchMetadataOriginalUploaderUserID])
}

func TestPixLabWorkbenchReplaceAcceptsOwnDocument(t *testing.T) {
	gin.SetMode(gin.TestMode)
	fixture := newWorkbenchHandlerFixture(t)
	fixture.knowledge.documents = map[string]*types.Knowledge{"doc-1": replaceFileWorkbenchDocument("pixlab-user")}
	router := gin.New()
	router.POST(
		"/api/v1/pixlab-workbench/projects/:project_code/documents/:document_id/replace-file",
		fixture.handler.AuthenticateProject(), fixture.handler.ReplaceDocument,
	)
	request := multipartUploadRequest(t, "/api/v1/pixlab-workbench/projects/PROJECT_P/documents/doc-1/replace-file",
		"file", "spec-v2.md", "specs/spec.md")
	copyRequest := authenticatedWorkbenchRequest(t, fixture, http.MethodPost, request.URL.String(), request.Body)
	copyRequest.Header.Set("Content-Type", request.Header.Get("Content-Type"))
	response := httptest.NewRecorder()
	router.ServeHTTP(response, copyRequest)

	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	require.Equal(t, "specs/spec.md", fixture.knowledge.replaceName)
}

func TestPixLabWorkbenchReplaceHidesDocumentsFromOtherProjects(t *testing.T) {
	gin.SetMode(gin.TestMode)
	fixture := newWorkbenchHandlerFixture(t)
	other := replaceFileWorkbenchDocument("pixlab-user")
	other.KnowledgeBaseID = "kb-q"
	fixture.knowledge.documents = map[string]*types.Knowledge{"doc-q": other}
	router := gin.New()
	router.POST(
		"/api/v1/pixlab-workbench/projects/:project_code/documents/:document_id/replace-file",
		fixture.handler.AuthenticateProject(), fixture.handler.ReplaceDocument,
	)
	request := multipartUploadRequest(t, "/api/v1/pixlab-workbench/projects/PROJECT_P/documents/doc-q/replace-file",
		"file", "spec-v2.md", "spec.md")
	copyRequest := authenticatedWorkbenchRequest(t, fixture, http.MethodPost, request.URL.String(), request.Body)
	copyRequest.Header.Set("Content-Type", request.Header.Get("Content-Type"))
	response := httptest.NewRecorder()
	router.ServeHTTP(response, copyRequest)

	require.Equal(t, http.StatusNotFound, response.Code, response.Body.String())
	require.Contains(t, response.Body.String(), "DOCUMENT_NOT_FOUND")
	require.Zero(t, fixture.knowledge.replaceCalls)
}

func TestPixLabWorkbenchReplaceRejectsStaleExpectedHash(t *testing.T) {
	gin.SetMode(gin.TestMode)
	fixture := newWorkbenchHandlerFixture(t)
	fixture.knowledge.documents = map[string]*types.Knowledge{"doc-1": replaceFileWorkbenchDocument("pixlab-user")}
	router := gin.New()
	router.POST(
		"/api/v1/pixlab-workbench/projects/:project_code/documents/:document_id/replace-file",
		fixture.handler.AuthenticateProject(), fixture.handler.ReplaceDocument,
	)
	request := multipartUploadRequest(t, "/api/v1/pixlab-workbench/projects/PROJECT_P/documents/doc-1/replace-file",
		"file", "spec-v2.md", "spec.md")
	// Add the stale precondition the dialog sends when it opened a while ago.
	body := &bytes.Buffer{}
	writer := multipart.NewWriter(body)
	header := make(textproto.MIMEHeader)
	header.Set("Content-Disposition", `form-data; name="file"; filename="spec-v2.md"`)
	header.Set("Content-Type", "text/plain")
	part, err := writer.CreatePart(header)
	require.NoError(t, err)
	_, err = part.Write([]byte("new content"))
	require.NoError(t, err)
	require.NoError(t, writer.WriteField("expected_file_hash", "hash-stale"))
	require.NoError(t, writer.Close())
	copyRequest := authenticatedWorkbenchRequest(t, fixture, http.MethodPost, request.URL.String(), body)
	copyRequest.Header.Set("Content-Type", writer.FormDataContentType())
	response := httptest.NewRecorder()
	router.ServeHTTP(response, copyRequest)

	require.Equal(t, http.StatusConflict, response.Code, response.Body.String())
	require.Contains(t, response.Body.String(), "UPDATE_CONFLICT")
	require.Zero(t, fixture.knowledge.replaceCalls)
}

func TestPixLabWorkbenchReplaceReportsUnchangedContentAsSuccess(t *testing.T) {
	gin.SetMode(gin.TestMode)
	fixture := newWorkbenchHandlerFixture(t)
	document := replaceFileWorkbenchDocument("pixlab-user")
	fixture.knowledge.documents = map[string]*types.Knowledge{"doc-1": document}
	fixture.knowledge.replaceErr = types.NewDuplicateFileError(document)
	router := gin.New()
	router.POST(
		"/api/v1/pixlab-workbench/projects/:project_code/documents/:document_id/replace-file",
		fixture.handler.AuthenticateProject(), fixture.handler.ReplaceDocument,
	)
	request := multipartUploadRequest(t, "/api/v1/pixlab-workbench/projects/PROJECT_P/documents/doc-1/replace-file",
		"file", "spec.md", "spec.md")
	copyRequest := authenticatedWorkbenchRequest(t, fixture, http.MethodPost, request.URL.String(), request.Body)
	copyRequest.Header.Set("Content-Type", request.Header.Get("Content-Type"))
	response := httptest.NewRecorder()
	router.ServeHTTP(response, copyRequest)

	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	require.Contains(t, response.Body.String(), `"changed":false`)
}

func TestPixLabWorkbenchDocumentDTOExposesUpdateCapability(t *testing.T) {
	gin.SetMode(gin.TestMode)
	principal := types.PixLabPrincipal{
		UserID: "user-a", ProjectCode: "PROJECT_P",
		Capabilities: []string{types.PixLabCapabilityRead, types.PixLabCapabilityUpload},
	}
	own := replaceFileWorkbenchDocument("user-a")
	require.True(t, newPixLabDocumentView(own, principal).CanUpdate)
	foreign := replaceFileWorkbenchDocument("user-b")
	require.False(t, newPixLabDocumentView(foreign, principal).CanUpdate)

	principal.Capabilities = append(principal.Capabilities, types.PixLabCapabilityDocumentUpdate)
	require.True(t, newPixLabDocumentView(foreign, principal).CanUpdate)
	// A manual document has no source file to replace.
	manual := replaceFileWorkbenchDocument("user-a")
	manual.Type = "manual"
	require.False(t, newPixLabDocumentView(manual, principal).CanUpdate)
}

func TestPixLabWorkbenchUploadPlanClassifiesBeforeUpload(t *testing.T) {
	gin.SetMode(gin.TestMode)
	fixture := newWorkbenchHandlerFixture(t)
	fixture.knowledge.kbDocuments = []*types.Knowledge{
		{
			ID: "doc-1", KnowledgeBaseID: "kb-p", Type: "file", FileName: "spec.md",
			FolderPath: "specs", FileHash: "hash-same", FileSize: 1024,
			Metadata: types.JSON(`{"workbench_uploader_user_id":"pixlab-user"}`),
		},
	}
	router := gin.New()
	router.POST(
		"/api/v1/pixlab-workbench/projects/:project_code/documents/upload-plan",
		fixture.handler.AuthenticateProject(), fixture.handler.PlanDocumentUploads,
	)
	payload := `{"files":[
		{"client_id":"a","relative_path":"specs/new.md","size":10,"content_hash":"hash-new"},
		{"client_id":"b","relative_path":"specs/spec.md","size":1024,"content_hash":"hash-same"},
		{"client_id":"c","relative_path":"specs/spec.md","size":2048,"content_hash":"hash-changed"}
	]}`
	request := authenticatedWorkbenchRequest(t, fixture, http.MethodPost,
		"/api/v1/pixlab-workbench/projects/PROJECT_P/documents/upload-plan", bytes.NewBufferString(payload))
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)

	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	body := response.Body.String()
	require.Contains(t, body, `"action":"create"`)
	require.Contains(t, body, `"action":"unchanged"`)
	require.Contains(t, body, `"action":"replace"`)
	require.Contains(t, body, `"can_replace":true`)
}

func TestPixLabWorkbenchUploadPlanRequiresUploadCapability(t *testing.T) {
	gin.SetMode(gin.TestMode)
	fixture := newWorkbenchHandlerFixture(t)
	principal := fixture.principalClient.principal
	principal.Capabilities = []string{types.PixLabCapabilityRead}
	fixture.principalClient.principal = principal
	router := gin.New()
	router.POST(
		"/api/v1/pixlab-workbench/projects/:project_code/documents/upload-plan",
		fixture.handler.AuthenticateProject(), fixture.handler.PlanDocumentUploads,
	)
	payload := `{"files":[{"client_id":"a","relative_path":"specs/new.md"}]}`
	request := authenticatedWorkbenchRequest(t, fixture, http.MethodPost,
		"/api/v1/pixlab-workbench/projects/PROJECT_P/documents/upload-plan", bytes.NewBufferString(payload))
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)

	require.Equal(t, http.StatusForbidden, response.Code, response.Body.String())
}

type handlerAuditStub struct {
	interfaces.AuditLogService
	rows []*types.AuditLog
}

func (s *handlerAuditStub) List(
	_ context.Context, _ uint64, _ *interfaces.AuditLogQuery,
) ([]*types.AuditLog, error) {
	return s.rows, nil
}

func TestPixLabWorkbenchDocumentUpdatesStayScopedToTheDocument(t *testing.T) {
	gin.SetMode(gin.TestMode)
	fixture := newWorkbenchHandlerFixture(t)
	fixture.knowledge.documents = map[string]*types.Knowledge{"doc-1": replaceFileWorkbenchDocument("pixlab-user")}
	fixture.handler.audit = &handlerAuditStub{rows: []*types.AuditLog{
		{
			ID: 7, Action: types.AuditActionKnowledgeFileReplaced, TargetID: "doc-1",
			ActorUserID: "pixlab:user-a", Outcome: types.AuditOutcomeAccepted,
			CreatedAt: time.Now(),
			Details: types.JSON(`{"changed":true,"host":"pixlab","project_code":"PROJECT_P",` +
				`"previous_file_hash":"hash-v1","new_file_hash":"hash-v2","previous_file_size":1024,"file_size":2048}`),
		},
		{
			ID: 8, Action: types.AuditActionKnowledgeFileReplaced, TargetID: "doc-other",
			ActorUserID: "pixlab:user-b", Outcome: types.AuditOutcomeAccepted, CreatedAt: time.Now(),
			Details: types.JSON(`{"changed":true}`),
		},
	}}
	router := gin.New()
	router.GET(
		"/api/v1/pixlab-workbench/projects/:project_code/documents/:document_id/updates",
		fixture.handler.AuthenticateProject(), fixture.handler.DocumentUpdates,
	)
	request := authenticatedWorkbenchRequest(t, fixture, http.MethodGet,
		"/api/v1/pixlab-workbench/projects/PROJECT_P/documents/doc-1/updates", nil)
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)

	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	body := response.Body.String()
	require.Contains(t, body, `"host":"pixlab"`)
	require.Contains(t, body, `"previous_file_hash":"hash-v1"`)
	require.NotContains(t, body, "doc-other", "another document's update history must not leak")
}
