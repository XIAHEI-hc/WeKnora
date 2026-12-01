package handler

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	appservice "github.com/Tencent/WeKnora/internal/application/service"
	sessionhandler "github.com/Tencent/WeKnora/internal/handler/session"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// enableKnowledgeSpaces turns the fixture into a project that negotiated the
// PROJECT + PUBLIC knowledge-space feature: one readable public source
// (pub_x -> kb-pub) plus one granted ref whose mapping does not exist yet
// (pub_missing), so the scope is partial.
func enableKnowledgeSpaces(t *testing.T, fixture *workbenchHandlerFixture) {
	t.Helper()
	fixture.updatePrincipal(func(principal *types.PixLabPrincipal) {
		principal.ScopeRevision = 8
		principal.Features = []string{types.PixLabFeaturePublicProjectKnowledge}
		principal.PublicSourceRefs = []string{"pub_x", "pub_missing"}
		principal.OrganizationID = "org-pixlab-default"
		principal.Host = "pixlab"
	})
	fixture.repo.public = map[string]*types.PixLabPublicSourceBinding{
		"pub_x": {
			SourceRef: "pub_x", Host: "pixlab", OrganizationID: "org-pixlab-default",
			Label: "鐮斿彂浜や粯瑙勮寖", TenantID: 10000, KnowledgeBaseID: "kb-pub",
			ShareState: types.PixLabShareStateSameTenant,
			Status:     types.PixLabPublicSourceStatusActive, Revision: 3,
		},
	}
	fixture.kbService.kbs["kb-pub"] = &types.KnowledgeBase{
		ID: "kb-pub", TenantID: 10000, Name: "Public KB",
	}
	fixture.kbService.counts["kb-pub"] = 2
}

func newKnowledgeSpacesRouter(fixture *workbenchHandlerFixture) *gin.Engine {
	router := gin.New()
	base := "/api/v1/pixlab-workbench/projects/:project_code"
	router.GET(base+"/context", fixture.handler.AuthenticateProject(), fixture.handler.Context)
	router.GET(base+"/sessions", fixture.handler.AuthenticateProject(), fixture.handler.ListChatSessions)
	router.GET(base+"/sessions/:session_id", fixture.handler.AuthenticateProject(), fixture.handler.GetChatSession)
	router.GET(base+"/sessions/:session_id/messages", fixture.handler.AuthenticateProject(), fixture.handler.ChatMessages)
	router.POST(base+"/sessions/:session_id/answers", fixture.handler.AuthenticateProject(), fixture.handler.ChatAnswer)
	router.GET(base+"/documents/:document_id", fixture.handler.AuthenticateProject(), fixture.handler.GetDocument)
	return router
}

func seedAnswerSession(fixture *workbenchHandlerFixture, sessionID string) {
	project := fixture.binding.ProjectCode
	fixture.handler.sessions = &handlerSessionService{sessions: []*types.Session{
		{ID: sessionID, TenantID: 10000, UserID: "pixlab:pixlab-user", PixLabProjectCode: &project},
	}}
	fixture.handler.messages = &handlerMessageService{messages: map[string][]*types.Message{}}
	fixture.handler.sessionHandler = &sessionhandler.Handler{}
}

func decodeForwardedQARequest(t *testing.T, body []byte) sessionhandler.CreateKnowledgeQARequest {
	t.Helper()
	var forward sessionhandler.CreateKnowledgeQARequest
	require.NoError(t, json.Unmarshal(body, &forward))
	return forward
}

func TestPixLabKnowledgeSpacesContextReportsSourcesCoverageAndRevision(t *testing.T) {
	gin.SetMode(gin.TestMode)
	fixture := newWorkbenchHandlerFixture(t)
	enableKnowledgeSpaces(t, fixture)
	router := newKnowledgeSpacesRouter(fixture)

	request := authenticatedWorkbenchRequest(t, fixture, http.MethodGet,
		"/api/v1/pixlab-workbench/projects/PROJECT_P/context", nil)
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)

	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	body := response.Body.String()
	require.Contains(t, body, `"scope_revision":8`)
	require.Contains(t, body, `"features":["public_project_knowledge"]`)
	// PROJECT private source first, PUBLIC second.
	privateIndex := bytes.Index([]byte(body), []byte(`"kind":"PROJECT"`))
	publicIndex := bytes.Index([]byte(body), []byte(`"kind":"PUBLIC"`))
	require.GreaterOrEqual(t, privateIndex, 0, body)
	require.GreaterOrEqual(t, publicIndex, 0, body)
	require.Less(t, privateIndex, publicIndex, "private source must be listed before public sources")
	require.Contains(t, body, `"ref":"pub_x"`)
	require.Contains(t, body, `"document_count":3`)
	require.Contains(t, body, `"document_count":2`)
	require.Contains(t, body, `"writable":true`)
	require.Contains(t, body, `"writable":false`)
	// pub_missing has no server-side mapping, so coverage is partial but the
	// request still succeeds and the readable sources stay usable.
	require.Contains(t, body, `"status":"partial"`)
	require.Contains(t, body, `"reason":"mapping_missing"`)
}

func TestPixLabKnowledgeSpacesContextIsUnconfiguredWithoutPrivateBinding(t *testing.T) {
	gin.SetMode(gin.TestMode)
	fixture := newWorkbenchHandlerFixture(t)
	fixture.kbService.kbs = map[string]*types.KnowledgeBase{}
	router := newKnowledgeSpacesRouter(fixture)

	request := authenticatedWorkbenchRequest(t, fixture, http.MethodGet,
		"/api/v1/pixlab-workbench/projects/PROJECT_P/context", nil)
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)

	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	require.Contains(t, response.Body.String(), `"status":"unconfigured"`)
}

func TestPixLabKnowledgeSpacesAnswerUnionsScopeAndIgnoresClientOverrides(t *testing.T) {
	gin.SetMode(gin.TestMode)
	fixture := newWorkbenchHandlerFixture(t)
	enableKnowledgeSpaces(t, fixture)
	seedAnswerSession(fixture, "mine-p")

	var forwarded sessionhandler.CreateKnowledgeQARequest
	fixture.handler.knowledgeQAInvoker = func(c *gin.Context) {
		buffer := new(bytes.Buffer)
		_, _ = buffer.ReadFrom(c.Request.Body)
		forwarded = decodeForwardedQARequest(t, buffer.Bytes())
	}
	router := newKnowledgeSpacesRouter(fixture)

	payload := `{
		"query": "鍙戝竷璇勫瑕佸噯澶囧摢浜涙潗鏂欙紵",
		"mode": "quick",
		"knowledge_base_ids": ["kb-evil"],
		"allowed_knowledge_base_ids": ["kb-evil-2"],
		"excluded_history_message_ids": ["message-evil"],
		"agent_id": "agent-evil",
		"agent_enabled": false,
		"scope_revision": 99
	}`
	request := authenticatedWorkbenchRequest(t, fixture, http.MethodPost,
		"/api/v1/pixlab-workbench/projects/PROJECT_P/sessions/mine-p/answers", bytes.NewBufferString(payload))
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)

	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	require.Equal(t, []string{"kb-p", "kb-pub"}, forwarded.KnowledgeBaseIDs,
		"the forwarded retrieval scope is the server-resolved private + public union")
	require.Equal(t, []string{"kb-p", "kb-pub"}, forwarded.AllowedKnowledgeBaseIDs,
		"the clamp set must equal the union, never the client's list")
	require.Equal(t, "agent-p", forwarded.AgentID, "the binding's agent owns the answer")
	require.True(t, forwarded.AgentEnabled)
	require.Empty(t, forwarded.ExcludedHistoryMessageIDs)
}

func TestPixLabKnowledgeSpacesAnswerRejectsUnreadyPrivateBinding(t *testing.T) {
	gin.SetMode(gin.TestMode)
	fixture := newWorkbenchHandlerFixture(t)
	fixture.kbService.kbs = map[string]*types.KnowledgeBase{}
	seedAnswerSession(fixture, "mine-p")
	router := newKnowledgeSpacesRouter(fixture)

	request := authenticatedWorkbenchRequest(t, fixture, http.MethodPost,
		"/api/v1/pixlab-workbench/projects/PROJECT_P/sessions/mine-p/answers",
		bytes.NewBufferString(`{"query":"q"}`))
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)

	require.Equal(t, http.StatusConflict, response.Code, response.Body.String())
	require.Contains(t, response.Body.String(), "BINDING_NOT_READY")
}

func TestPixLabKnowledgeSpacesAnswerRoutesAgentModeAndRejectsUnknownMode(t *testing.T) {
	gin.SetMode(gin.TestMode)
	fixture := newWorkbenchHandlerFixture(t)
	seedAnswerSession(fixture, "mine-p")

	agentCalled := false
	fixture.handler.agentQAInvoker = func(*gin.Context) { agentCalled = true }
	fixture.handler.knowledgeQAInvoker = func(*gin.Context) {
		t.Fatal("quick pipeline must not run for mode=agent")
	}
	router := newKnowledgeSpacesRouter(fixture)

	request := authenticatedWorkbenchRequest(t, fixture, http.MethodPost,
		"/api/v1/pixlab-workbench/projects/PROJECT_P/sessions/mine-p/answers",
		bytes.NewBufferString(`{"query":"q","mode":"agent"}`))
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	require.True(t, agentCalled)

	request = authenticatedWorkbenchRequest(t, fixture, http.MethodPost,
		"/api/v1/pixlab-workbench/projects/PROJECT_P/sessions/mine-p/answers",
		bytes.NewBufferString(`{"query":"q","mode":"everything"}`))
	request.Header.Set("Content-Type", "application/json")
	response = httptest.NewRecorder()
	router.ServeHTTP(response, request)
	require.Equal(t, http.StatusBadRequest, response.Code, response.Body.String())
	require.Contains(t, response.Body.String(), "INVALID_REQUEST")
}

func TestPixLabKnowledgeSpacesAnswerPassesRedactedHistoryIDs(t *testing.T) {
	gin.SetMode(gin.TestMode)
	fixture := newWorkbenchHandlerFixture(t)
	enableKnowledgeSpaces(t, fixture)
	seedAnswerSession(fixture, "mine-p")
	fixture.handler.messages = &handlerMessageService{messages: map[string][]*types.Message{
		"mine-p": {
			{ID: "message-user", SessionID: "mine-p", Role: "user", Content: "question"},
			{ID: "message-revoked", SessionID: "mine-p", Role: "assistant", Content: "answered from revoked source"},
			{ID: "message-ok", SessionID: "mine-p", Role: "assistant", Content: "answered from scope"},
		},
	}}
	fixture.repo.lineages = map[string]*types.AnswerSourceLineage{
		"message-revoked": {
			MessageID: "message-revoked", SessionID: "mine-p", ScopeRevision: 7,
			Dependencies: types.AnswerSourceDependencies{{
				Kind: types.PixLabSourceKindPublic, SourceRef: "pub_revoked", KnowledgeBaseID: "kb-revoked",
			}},
		},
		"message-ok": {
			MessageID: "message-ok", SessionID: "mine-p", ScopeRevision: 8,
			Dependencies: types.AnswerSourceDependencies{{
				Kind: types.PixLabSourceKindProject, SourceRef: "kb-p", KnowledgeBaseID: "kb-p",
			}},
		},
	}
	var forwarded sessionhandler.CreateKnowledgeQARequest
	fixture.handler.knowledgeQAInvoker = func(c *gin.Context) {
		buffer := new(bytes.Buffer)
		_, _ = buffer.ReadFrom(c.Request.Body)
		forwarded = decodeForwardedQARequest(t, buffer.Bytes())
	}
	router := newKnowledgeSpacesRouter(fixture)

	request := authenticatedWorkbenchRequest(t, fixture, http.MethodPost,
		"/api/v1/pixlab-workbench/projects/PROJECT_P/sessions/mine-p/answers",
		bytes.NewBufferString(`{"query":"next question"}`))
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)

	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	require.Equal(t, []string{"message-revoked"}, forwarded.ExcludedHistoryMessageIDs)
}

func TestPixLabKnowledgeSpacesAnswerRecordsSourceLineage(t *testing.T) {
	gin.SetMode(gin.TestMode)
	fixture := newWorkbenchHandlerFixture(t)
	enableKnowledgeSpaces(t, fixture)
	seedAnswerSession(fixture, "mine-p")

	var hookResult error
	fixture.handler.knowledgeQAInvoker = func(c *gin.Context) {
		hook := types.AnswerCompletionHookFromContext(c.Request.Context())
		require.NotNil(t, hook, "the answer turn must carry a lineage completion hook")
		hookResult = hook(c.Request.Context(), &types.Message{
			ID: "message-answer", SessionID: "mine-p", Role: "assistant", Content: "answer",
			KnowledgeReferences: types.References{
				{ID: "chunk-private", KnowledgeID: "doc-private", KnowledgeBaseID: "kb-p"},
				{ID: "chunk-public", KnowledgeID: "doc-public", KnowledgeBaseID: "kb-pub"},
			},
		})
	}
	router := newKnowledgeSpacesRouter(fixture)

	request := authenticatedWorkbenchRequest(t, fixture, http.MethodPost,
		"/api/v1/pixlab-workbench/projects/PROJECT_P/sessions/mine-p/answers",
		bytes.NewBufferString(`{"query":"q"}`))
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)

	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	require.NoError(t, hookResult)
	require.Equal(t, 1, fixture.repo.upsertCalls)
	require.Len(t, fixture.repo.upserted, 1)
	lineage := fixture.repo.upserted[0]
	require.Equal(t, "message-answer", lineage.MessageID)
	require.Equal(t, "mine-p", lineage.SessionID)
	require.Equal(t, "PROJECT_P", lineage.ProjectCode)
	require.Equal(t, uint64(10000), lineage.TenantID)
	require.Equal(t, "pixlab-user", lineage.UserID)
	require.Equal(t, 8, lineage.ScopeRevision)
	require.Equal(t, "pixlab", lineage.Host)
	require.Equal(t, "org-pixlab-default", lineage.OrganizationID)
	require.ElementsMatch(t, []string{"PROJECT", "PUBLIC"}, lineage.Kinds())
	require.Len(t, lineage.Dependencies, 2)
	require.ElementsMatch(t, []string{"pub_x"}, []string(lineage.PublicSourceRefs))
	require.Len(t, lineage.FailedSources, 1, "answer-time failed sources are recorded")
	require.Equal(t, "pub_missing", lineage.FailedSources[0].Ref)
}

func TestPixLabKnowledgeSpacesMessagesReauthorizeAgainstLineage(t *testing.T) {
	gin.SetMode(gin.TestMode)
	fixture := newWorkbenchHandlerFixture(t)
	enableKnowledgeSpaces(t, fixture)
	seedAnswerSession(fixture, "mine-p")
	fixture.handler.messages = &handlerMessageService{messages: map[string][]*types.Message{
		"mine-p": {
			{
				ID: "message-visible", SessionID: "mine-p", Role: "assistant", Content: "current answer",
				KnowledgeReferences: types.References{
					{ID: "chunk-private", KnowledgeID: "doc-private", KnowledgeBaseID: "kb-p"},
					{ID: "chunk-public", KnowledgeID: "doc-public", KnowledgeBaseID: "kb-pub"},
				},
			},
			{
				ID: "message-revoked", SessionID: "mine-p", Role: "assistant", Content: "withdrawn answer",
				KnowledgeReferences: types.References{
					{ID: "chunk-revoked", KnowledgeID: "doc-revoked", KnowledgeBaseID: "kb-revoked"},
				},
			},
		},
	}}
	fixture.repo.lineages = map[string]*types.AnswerSourceLineage{
		"message-visible": {
			MessageID: "message-visible", SessionID: "mine-p", ScopeRevision: 8,
			FailedSources: types.FailedSources{{Ref: "pub_missing", Label: "", Reason: "mapping_missing"}},
			Dependencies: types.AnswerSourceDependencies{
				{Kind: types.PixLabSourceKindProject, SourceRef: "kb-p", KnowledgeBaseID: "kb-p"},
				{Kind: types.PixLabSourceKindPublic, SourceRef: "pub_x", KnowledgeBaseID: "kb-pub"},
			},
		},
		"message-revoked": {
			MessageID: "message-revoked", SessionID: "mine-p", ScopeRevision: 7,
			Dependencies: types.AnswerSourceDependencies{
				{Kind: types.PixLabSourceKindPublic, SourceRef: "pub_revoked", KnowledgeBaseID: "kb-revoked"},
			},
		},
	}
	router := newKnowledgeSpacesRouter(fixture)

	request := authenticatedWorkbenchRequest(t, fixture, http.MethodGet,
		"/api/v1/pixlab-workbench/projects/PROJECT_P/sessions/mine-p/messages", nil)
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)

	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	body := response.Body.String()
	require.Contains(t, body, `"content":"current answer"`)
	require.Contains(t, body, `"source_kind":"PUBLIC"`)
	require.Contains(t, body, `"source_ref":"pub_x"`)
	require.Contains(t, body, `"source_label":"鐮斿彂浜や粯瑙勮寖"`)
	require.Contains(t, body, `"visibility":"visible"`)
	require.Contains(t, body, `"coverage":"partial"`)
	require.Contains(t, body, `"visibility":"redacted_scope_changed"`)
	require.Contains(t, body, `"content":null`)
	require.NotContains(t, body, "withdrawn answer")
	require.NotContains(t, body, "pub_revoked")
}

func TestPixLabKnowledgeSpacesSessionTitlesAreNeutralWhenHistoryIsRedacted(t *testing.T) {
	gin.SetMode(gin.TestMode)
	fixture := newWorkbenchHandlerFixture(t)
	enableKnowledgeSpaces(t, fixture)
	seedAnswerSession(fixture, "mine-p")
	fixture.handler.sessions = &handlerSessionService{sessions: []*types.Session{
		{
			ID: "mine-p", TenantID: 10000, UserID: "pixlab:pixlab-user",
			PixLabProjectCode: &fixture.binding.ProjectCode,
			Title:             "鍙戝竷璇勫鏉愭枡", Description: "鍘熷鎻忚堪",
		},
	}}
	fixture.handler.messages = &handlerMessageService{messages: map[string][]*types.Message{}}
	fixture.repo.lineages = map[string]*types.AnswerSourceLineage{
		"message-revoked": {
			MessageID: "message-revoked", SessionID: "mine-p", ScopeRevision: 7,
			Dependencies: types.AnswerSourceDependencies{{
				Kind: types.PixLabSourceKindPublic, SourceRef: "pub_revoked", KnowledgeBaseID: "kb-revoked",
			}},
		},
	}
	router := newKnowledgeSpacesRouter(fixture)

	listRequest := authenticatedWorkbenchRequest(t, fixture, http.MethodGet,
		"/api/v1/pixlab-workbench/projects/PROJECT_P/sessions", nil)
	listResponse := httptest.NewRecorder()
	router.ServeHTTP(listResponse, listRequest)
	require.Equal(t, http.StatusOK, listResponse.Code, listResponse.Body.String())
	require.Contains(t, listResponse.Body.String(), pixLabRedactedSessionTitle)
	require.NotContains(t, listResponse.Body.String(), "鍙戝竷璇勫鏉愭枡")
	require.NotContains(t, listResponse.Body.String(), "鍘熷鎻忚堪")

	detailRequest := authenticatedWorkbenchRequest(t, fixture, http.MethodGet,
		"/api/v1/pixlab-workbench/projects/PROJECT_P/sessions/mine-p", nil)
	detailResponse := httptest.NewRecorder()
	router.ServeHTTP(detailResponse, detailRequest)
	require.Equal(t, http.StatusOK, detailResponse.Code, detailResponse.Body.String())
	require.Contains(t, detailResponse.Body.String(), pixLabRedactedSessionTitle)
	require.NotContains(t, detailResponse.Body.String(), "鍙戝竷璇勫鏉愭枡")
}

func TestPixLabKnowledgeSpacesDocumentReadsFollowCurrentScope(t *testing.T) {
	gin.SetMode(gin.TestMode)
	fixture := newWorkbenchHandlerFixture(t)
	enableKnowledgeSpaces(t, fixture)
	fixture.knowledge.documents = map[string]*types.Knowledge{
		"doc-public": {ID: "doc-public", KnowledgeBaseID: "kb-pub", FileName: "public.md"},
	}
	router := newKnowledgeSpacesRouter(fixture)

	read := func() *httptest.ResponseRecorder {
		request := authenticatedWorkbenchRequest(t, fixture, http.MethodGet,
			"/api/v1/pixlab-workbench/projects/PROJECT_P/documents/doc-public", nil)
		response := httptest.NewRecorder()
		router.ServeHTTP(response, request)
		return response
	}

	allowed := read()
	require.Equal(t, http.StatusOK, allowed.Code, allowed.Body.String())
	require.Contains(t, allowed.Body.String(), `"id":"doc-public"`)

	// Revoke the grant: the next request recomputes the scope and must hide the
	// document behind a 404 that discloses nothing.
	fixture.updatePrincipal(func(principal *types.PixLabPrincipal) {
		principal.PublicSourceRefs = nil
	})
	revoked := read()
	require.Equal(t, http.StatusNotFound, revoked.Code, revoked.Body.String())
	require.NotContains(t, revoked.Body.String(), "public.md")
}

func TestPixLabKnowledgeSpacesWatchCancelsOnScopeRevisionChange(t *testing.T) {
	gin.SetMode(gin.TestMode)
	fixture := newWorkbenchHandlerFixture(t)
	enableKnowledgeSpaces(t, fixture)
	fixture.handler.streamAuthorizationCheckInterval = 5 * time.Millisecond
	fixture.updatePrincipal(func(principal *types.PixLabPrincipal) {
		principal.ScopeRevision = 9
	})

	response := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(response)
	c.Request = httptest.NewRequest(http.MethodGet,
		"/api/v1/pixlab-workbench/projects/PROJECT_P/sessions/mine-p/continue-stream", nil)
	c.Request.AddCookie(&http.Cookie{Name: appservice.PixLabWorkbenchCookieName, Value: fixture.sessionToken})
	c.Params = gin.Params{{Key: "project_code", Value: "PROJECT_P"}}

	stop := fixture.handler.watchStreamAuthorization(c, 8)
	defer stop()

	select {
	case <-c.Request.Context().Done():
	case <-time.After(2 * time.Second):
		t.Fatal("stream request stayed active after the host changed the knowledge scope revision")
	}
}

func TestPixLabKnowledgeSpacesWatchKeepsStreamingWhenRevisionIsStable(t *testing.T) {
	gin.SetMode(gin.TestMode)
	fixture := newWorkbenchHandlerFixture(t)
	enableKnowledgeSpaces(t, fixture)
	fixture.handler.streamAuthorizationCheckInterval = 5 * time.Millisecond

	response := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(response)
	c.Request = httptest.NewRequest(http.MethodGet,
		"/api/v1/pixlab-workbench/projects/PROJECT_P/sessions/mine-p/continue-stream", nil)
	c.Request.AddCookie(&http.Cookie{Name: appservice.PixLabWorkbenchCookieName, Value: fixture.sessionToken})
	c.Params = gin.Params{{Key: "project_code", Value: "PROJECT_P"}}

	stop := fixture.handler.watchStreamAuthorization(c, 8)
	defer stop()

	select {
	case <-c.Request.Context().Done():
		t.Fatal("stream request was cancelled although the scope revision did not change")
	case <-time.After(100 * time.Millisecond):
	}
}
