package handler

import (
	"bytes"
	"context"
	"crypto/hmac"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/Tencent/WeKnora/internal/application/repository"
	appservice "github.com/Tencent/WeKnora/internal/application/service"
	apperrors "github.com/Tencent/WeKnora/internal/errors"
	"github.com/Tencent/WeKnora/internal/filetransport"
	sessionhandler "github.com/Tencent/WeKnora/internal/handler/session"
	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/Tencent/WeKnora/internal/utils"
	"github.com/gin-gonic/gin"
)

const (
	pixLabSessionContextKey                = "PixLabWorkbenchSession"
	pixLabBindingContextKey                = "PixLabWorkbenchBinding"
	pixLabScopeContextKey                  = "PixLabWorkbenchScope"
	pixLabStreamAuthorizationCheckInterval = 2 * time.Second
	// pixLabRedactedSessionTitle replaces a session title/summary once any of
	// its answers depends on knowledge the caller may no longer read (G1 搂6.3).
	pixLabRedactedSessionTitle = "已收起的历史对话"
)

type PixLabWorkbenchHandler struct {
	service                          *appservice.PixLabWorkbenchService
	wikiService                      interfaces.WikiPageService
	sessions                         interfaces.SessionService
	messages                         interfaces.MessageService
	chunks                           interfaces.ChunkService
	sessionHandler                   *sessionhandler.Handler
	spanRepo                         repository.KnowledgeSpanRepository
	documents                        *appservice.DocumentReplaceService
	audit                            interfaces.AuditLogService
	streamAuthorizationCheckInterval time.Duration

	// Test seams. Production leaves these nil and the session handler is
	// invoked directly; unit tests capture the forwarded QA request instead of
	// running the full chat pipeline.
	knowledgeQAInvoker func(*gin.Context)
	agentQAInvoker     func(*gin.Context)
}

func NewPixLabWorkbenchHandler(service *appservice.PixLabWorkbenchService) *PixLabWorkbenchHandler {
	return &PixLabWorkbenchHandler{
		service: service,
		// The focused constructor has no Redis or audit service; the shared
		// replacement service still serializes updates per process, so the
		// document tests exercise the same code path as production.
		documents:                        appservice.NewDocumentReplaceService(service.KnowledgeService(), nil, nil),
		streamAuthorizationCheckInterval: pixLabStreamAuthorizationCheckInterval,
	}
}

// NewPixLabWorkbenchHandlerWithDependencies is the production composition
// root. The small constructor above stays available for focused document tests.
func NewPixLabWorkbenchHandlerWithDependencies(
	service *appservice.PixLabWorkbenchService,
	wikiService interfaces.WikiPageService,
	sessions interfaces.SessionService,
	messages interfaces.MessageService,
	chunks interfaces.ChunkService,
	sessionHandler *sessionhandler.Handler,
	spanRepo repository.KnowledgeSpanRepository,
	documents *appservice.DocumentReplaceService,
	audit interfaces.AuditLogService,
) *PixLabWorkbenchHandler {
	if documents == nil {
		documents = appservice.NewDocumentReplaceService(service.KnowledgeService(), nil, audit)
	}
	return &PixLabWorkbenchHandler{
		service: service, wikiService: wikiService, sessions: sessions, messages: messages, chunks: chunks,
		sessionHandler: sessionHandler, spanRepo: spanRepo, documents: documents, audit: audit,
		streamAuthorizationCheckInterval: pixLabStreamAuthorizationCheckInterval,
	}
}

type pixLabSessionRequest struct {
	Ticket      string `json:"ticket" binding:"required"`
	ProjectCode string `json:"project_code" binding:"required"`
}

func (h *PixLabWorkbenchHandler) CreateSession(c *gin.Context) {
	var request pixLabSessionRequest
	if err := c.ShouldBindJSON(&request); err != nil {
		h.fail(c, appserviceError(http.StatusBadRequest, "INVALID_REQUEST", "Ticket and project_code are required", err))
		return
	}
	if !h.requireOrigin(c, request.ProjectCode) {
		return
	}
	sessionToken, csrfToken, principal, _, err := h.service.ExchangeTicket(
		c.Request.Context(), request.Ticket, request.ProjectCode,
	)
	if err != nil {
		h.fail(c, err)
		return
	}
	config := h.service.ConfigForProject(request.ProjectCode)
	c.SetSameSite(http.SameSiteLaxMode)
	c.SetCookie(
		appservice.PixLabWorkbenchCookieName,
		sessionToken,
		int(config.SessionTTL.Seconds()),
		"/api/v1/pixlab-workbench/",
		"",
		config.CookieSecure(),
		true,
	)
	h.success(c, http.StatusOK, gin.H{
		"project_code": principal.ProjectCode,
		"csrf_token":   csrfToken,
		"expires_in":   int(config.SessionTTL.Seconds()),
	})
}

type pixLabSessionResumeRequest struct {
	ProjectCode string `json:"project_code" binding:"required"`
}

func (h *PixLabWorkbenchHandler) ResumeSession(c *gin.Context) {
	var request pixLabSessionResumeRequest
	if err := c.ShouldBindJSON(&request); err != nil {
		h.fail(c, appserviceError(http.StatusBadRequest, "INVALID_REQUEST", "project_code is required", err))
		return
	}
	if !h.requireOrigin(c, request.ProjectCode) {
		return
	}
	token, cookieErr := c.Cookie(appservice.PixLabWorkbenchCookieName)
	if cookieErr != nil || strings.TrimSpace(token) == "" {
		h.success(c, http.StatusOK, gin.H{"resumed": false})
		return
	}
	csrfToken, remaining, session, _, err := h.service.ResumeSession(
		c.Request.Context(), token, request.ProjectCode,
	)
	if err != nil {
		h.fail(c, err)
		return
	}
	config := h.service.ConfigForProject(request.ProjectCode)
	maxAge := int((remaining + time.Second - 1) / time.Second)
	c.SetSameSite(http.SameSiteLaxMode)
	c.SetCookie(
		appservice.PixLabWorkbenchCookieName,
		token,
		maxAge,
		"/api/v1/pixlab-workbench/",
		"",
		config.CookieSecure(),
		true,
	)
	h.success(c, http.StatusOK, gin.H{
		"resumed":      true,
		"project_code": session.Principal.ProjectCode,
		"csrf_token":   csrfToken,
		"expires_in":   maxAge,
	})
}

func (h *PixLabWorkbenchHandler) DeleteSession(c *gin.Context) {
	if !h.requireOrigin(c, "") {
		return
	}
	token, _ := c.Cookie(appservice.PixLabWorkbenchCookieName)
	if err := h.service.DeleteAuthenticatedSession(c.Request.Context(), token, c.GetHeader("X-CSRF-Token")); err != nil {
		h.fail(c, err)
		return
	}
	config, ok := h.service.ConfigForOrigin(c.GetHeader("Origin"))
	if !ok {
		config = h.service.Config()
	}
	c.SetSameSite(http.SameSiteLaxMode)
	c.SetCookie(appservice.PixLabWorkbenchCookieName, "", -1, "/api/v1/pixlab-workbench/", "", config.CookieSecure(), true)
	h.success(c, http.StatusOK, gin.H{"deleted": true})
}

func (h *PixLabWorkbenchHandler) AuthenticateProject() gin.HandlerFunc {
	return func(c *gin.Context) {
		if !h.requireOrigin(c, c.Param("project_code")) {
			c.Abort()
			return
		}
		token, err := c.Cookie(appservice.PixLabWorkbenchCookieName)
		if err != nil {
			h.fail(c, appserviceError(http.StatusUnauthorized, "UNAUTHENTICATED", "Workbench session is missing", err))
			c.Abort()
			return
		}
		requireCSRF := c.Request.Method != http.MethodGet && c.Request.Method != http.MethodHead && c.Request.Method != http.MethodOptions
		session, binding, scope, scoped, err := h.service.Authenticate(
			c.Request.Context(), token, c.Param("project_code"), c.GetHeader("X-CSRF-Token"), requireCSRF,
		)
		if err != nil {
			h.fail(c, err)
			c.Abort()
			return
		}
		c.Set(pixLabSessionContextKey, session)
		c.Set(pixLabBindingContextKey, binding)
		c.Set(pixLabScopeContextKey, scope)
		c.Set(types.TenantIDContextKey.String(), binding.TenantID)
		c.Set(types.UserIDContextKey.String(), h.service.WorkbenchUserID(session.Principal))
		c.Request = c.Request.WithContext(scoped)
		c.Next()
	}
}

func (h *PixLabWorkbenchHandler) Context(c *gin.Context) {
	session, binding, ok := h.scope(c)
	if !ok {
		return
	}
	scope, ok := h.workbenchScope(c)
	if !ok {
		return
	}
	h.service.FillScopeDocumentCounts(c.Request.Context(), scope)
	projectName := binding.ProjectName
	if session.Principal.ProjectName != "" {
		projectName = session.Principal.ProjectName
	}
	knowledgeBase := gin.H{"id": binding.KnowledgeBaseID, "name": ""}
	if privateSource, found := scope.SourceByKnowledgeBaseID(scope.PrivateKBID); found && scope.Ready {
		knowledgeBase = gin.H{"id": privateSource.KnowledgeBaseID, "name": privateSource.Label}
	}
	sources := make([]gin.H, 0, len(scope.Sources))
	for _, source := range scope.Sources {
		sources = append(sources, gin.H{
			"ref":               source.Ref,
			"kind":              source.Kind,
			"label":             source.Label,
			"knowledge_base_id": source.KnowledgeBaseID,
			"writable":          source.Writable,
			"document_count":    source.DocumentCount,
			"status":            source.Status,
		})
	}
	failedSources := make([]gin.H, 0, len(scope.FailedSources))
	for _, failed := range scope.FailedSources {
		failedSources = append(failedSources, gin.H{
			"ref": failed.Ref, "label": failed.Label, "reason": failed.Reason,
		})
	}
	features := scope.Features
	if features == nil {
		features = []string{}
	}
	h.success(c, http.StatusOK, gin.H{
		"project_code":   binding.ProjectCode,
		"project_name":   projectName,
		"knowledge_base": knowledgeBase,
		"agent_id":       binding.AgentID,
		"capabilities":   session.Principal.Capabilities,
		"readiness": gin.H{
			"parser": "ready", "retrieval": "ready", "chat": "ready",
		},
		"scope_revision": scope.ScopeRevision,
		"sources":        sources,
		"coverage": gin.H{
			"status":         scope.CoverageStatus(),
			"failed_sources": failedSources,
		},
		"features": features,
	})
}

// GetWikiGraph exposes the native wiki link graph inside the project binding.
// The knowledge-base ID is deliberately taken from the server-side binding so
// a workbench client cannot use this route to read another project's KB.
func (h *PixLabWorkbenchHandler) GetWikiGraph(c *gin.Context) {
	_, binding, ok := h.scope(c)
	if !ok {
		return
	}
	if h.wikiService == nil {
		h.fail(c, appserviceError(http.StatusServiceUnavailable, "WIKI_UNAVAILABLE", "Wiki service is unavailable", nil))
		return
	}
	mode := strings.TrimSpace(c.Query("mode"))
	if mode == "" {
		mode = types.WikiGraphModeOverview
	}
	if mode != types.WikiGraphModeOverview && mode != types.WikiGraphModeEgo {
		h.fail(c, appserviceError(http.StatusBadRequest, "INVALID_REQUEST", "mode must be 'overview' or 'ego'", nil))
		return
	}
	center := strings.TrimSpace(c.Query("center"))
	if mode == types.WikiGraphModeEgo && center == "" {
		h.fail(c, appserviceError(http.StatusBadRequest, "INVALID_REQUEST", "center is required when mode=ego", nil))
		return
	}
	depth := parseBoundedInt(c.Query("depth"), 1, 1, 3)
	limit := parseBoundedInt(c.Query("limit"), 500, 1, 2000)
	var pageTypes []string
	for _, value := range strings.Split(strings.TrimSpace(c.Query("types")), ",") {
		if value = strings.TrimSpace(value); value != "" {
			pageTypes = append(pageTypes, value)
		}
	}
	graph, err := h.wikiService.GetGraph(c.Request.Context(), &types.WikiGraphRequest{
		KnowledgeBaseID: binding.KnowledgeBaseID, Mode: mode, Center: center,
		Depth: depth, Types: pageTypes, Limit: limit,
	})
	if err != nil {
		h.fail(c, err)
		return
	}
	h.success(c, http.StatusOK, graph)
}

// ListWikiPages exposes the paginated Wiki directory inside the project
// binding. The knowledge-base ID comes from the server-side binding so the
// embedded client cannot switch the read to another knowledge base.
func (h *PixLabWorkbenchHandler) ListWikiPages(c *gin.Context) {
	_, binding, ok := h.scope(c)
	if !ok {
		return
	}
	if h.wikiService == nil {
		h.fail(c, appserviceError(http.StatusServiceUnavailable, "WIKI_UNAVAILABLE", "Wiki service is unavailable", nil))
		return
	}
	page := parseBoundedInt(c.Query("page"), 1, 1, 1_000_000)
	pageSize := parseBoundedInt(c.Query("page_size"), 20, 1, 200)
	var folderID *string
	if raw, present := c.GetQuery("folder_id"); present {
		value := strings.TrimSpace(raw)
		folderID = &value
	}
	var categoryDepth *int
	if raw := strings.TrimSpace(c.Query("category_depth")); raw != "" {
		if value, err := strconv.Atoi(raw); err == nil && value >= 0 {
			categoryDepth = &value
		}
	}
	req := &types.WikiPageListRequest{
		KnowledgeBaseID: binding.KnowledgeBaseID,
		PageType:        strings.TrimSpace(c.Query("page_type")),
		Status:          strings.TrimSpace(c.Query("status")),
		Query:           strings.TrimSpace(c.Query("query")),
		FolderID:        folderID,
		CategoryPath:    types.StringArray(parseWikiCategoryPath(c.Query("category_path"))),
		CategoryDepth:   categoryDepth,
		Page:            page,
		PageSize:        pageSize,
		SortBy:          strings.TrimSpace(c.DefaultQuery("sort_by", "updated_at")),
		SortOrder:       strings.TrimSpace(c.DefaultQuery("sort_order", "desc")),
	}
	result, err := h.wikiService.ListPages(c.Request.Context(), req)
	if err != nil {
		h.fail(c, err)
		return
	}
	h.success(c, http.StatusOK, result)
}

// ListWikiFolders exposes the direct Wiki folder children for the project
// binding, including recursive page counts used by the sidebar tree.
func (h *PixLabWorkbenchHandler) ListWikiFolders(c *gin.Context) {
	_, binding, ok := h.scope(c)
	if !ok {
		return
	}
	if h.wikiService == nil {
		h.fail(c, appserviceError(http.StatusServiceUnavailable, "WIKI_UNAVAILABLE", "Wiki service is unavailable", nil))
		return
	}
	parentID := strings.TrimSpace(c.Query("parent_id"))
	folders, err := h.wikiService.ListChildFolders(
		c.Request.Context(), binding.KnowledgeBaseID, parentID,
		types.SplitWikiPageTypes(c.Query("page_types")),
	)
	if err != nil {
		h.fail(c, err)
		return
	}
	if folders == nil {
		folders = []types.WikiFolderNode{}
	}
	h.success(c, http.StatusOK, types.WikiFolderListResponse{ParentID: parentID, Folders: folders})
}

func (h *PixLabWorkbenchHandler) GetWikiStats(c *gin.Context) {
	_, binding, ok := h.scope(c)
	if !ok {
		return
	}
	if h.wikiService == nil {
		h.fail(c, appserviceError(http.StatusServiceUnavailable, "WIKI_UNAVAILABLE", "Wiki service is unavailable", nil))
		return
	}
	stats, err := h.wikiService.GetStats(c.Request.Context(), binding.KnowledgeBaseID)
	if err != nil {
		h.fail(c, err)
		return
	}
	h.success(c, http.StatusOK, stats)
}

func (h *PixLabWorkbenchHandler) GetWikiIndex(c *gin.Context) {
	_, binding, ok := h.scope(c)
	if !ok {
		return
	}
	if h.wikiService == nil {
		h.fail(c, appserviceError(http.StatusServiceUnavailable, "WIKI_UNAVAILABLE", "Wiki service is unavailable", nil))
		return
	}
	var pageTypes []string
	for _, value := range strings.Split(strings.TrimSpace(c.Query("types")), ",") {
		if value = strings.TrimSpace(value); value != "" {
			pageTypes = append(pageTypes, value)
		}
	}
	limit := parseBoundedInt(c.Query("limit"), 50, 1, 200)
	index, err := h.wikiService.GetIndexView(c.Request.Context(), binding.KnowledgeBaseID, pageTypes, limit, c.Query("cursor"))
	if err != nil {
		h.fail(c, err)
		return
	}
	h.success(c, http.StatusOK, index)
}

func (h *PixLabWorkbenchHandler) GetWikiPage(c *gin.Context) {
	_, binding, ok := h.scope(c)
	if !ok {
		return
	}
	if h.wikiService == nil {
		h.fail(c, appserviceError(http.StatusServiceUnavailable, "WIKI_UNAVAILABLE", "Wiki service is unavailable", nil))
		return
	}
	slug := strings.TrimPrefix(c.Param("slug"), "/")
	if slug == "" {
		h.fail(c, appserviceError(http.StatusBadRequest, "INVALID_REQUEST", "Page slug is required", nil))
		return
	}
	page, err := h.wikiService.GetPageBySlug(c.Request.Context(), binding.KnowledgeBaseID, slug)
	if err != nil {
		h.fail(c, err)
		return
	}
	h.success(c, http.StatusOK, page)
}

func (h *PixLabWorkbenchHandler) SearchWikiPages(c *gin.Context) {
	_, binding, ok := h.scope(c)
	if !ok {
		return
	}
	if h.wikiService == nil {
		h.fail(c, appserviceError(http.StatusServiceUnavailable, "WIKI_UNAVAILABLE", "Wiki service is unavailable", nil))
		return
	}
	query := strings.TrimSpace(c.Query("q"))
	if query == "" {
		h.fail(c, appserviceError(http.StatusBadRequest, "INVALID_REQUEST", "Search query 'q' is required", nil))
		return
	}
	limit := parseBoundedInt(c.Query("limit"), 10, 1, 100)
	pages, err := h.wikiService.SearchPages(c.Request.Context(), binding.KnowledgeBaseID, query, limit)
	if err != nil {
		h.fail(c, err)
		return
	}
	h.success(c, http.StatusOK, gin.H{"pages": pages})
}

func (h *PixLabWorkbenchHandler) ListFolders(c *gin.Context) {
	_, binding, ok := h.scope(c)
	if !ok {
		return
	}
	tree, err := h.service.KnowledgeService().ListKnowledgeFolderTree(c.Request.Context(), binding.KnowledgeBaseID)
	if err != nil {
		h.fail(c, err)
		return
	}
	h.success(c, http.StatusOK, tree)
}

func (h *PixLabWorkbenchHandler) ListDocuments(c *gin.Context) {
	session, binding, ok := h.scope(c)
	if !ok {
		return
	}
	page := parseBoundedInt(c.Query("page"), 1, 1, 1_000_000)
	size := parseBoundedInt(c.Query("size"), 20, 1, 100)
	pagination := &types.Pagination{Page: page, PageSize: size}
	filter := types.KnowledgeListFilter{}
	if rawFolder, exists := c.GetQuery("folder_path"); exists {
		filter.FolderPath = types.NormalizeKnowledgeFolderPath(rawFolder)
		filter.FolderScope = types.FolderScopeExact
	} else if rawFolder, exists := c.GetQuery("folder"); exists {
		filter.FolderPath = types.NormalizeKnowledgeFolderPath(rawFolder)
		filter.FolderScope = types.FolderScopeExact
	}
	filter.Keyword = strings.TrimSpace(c.Query("query"))
	filter.ParseStatus = strings.TrimSpace(c.Query("status"))
	if rawSortBy := strings.TrimSpace(c.Query("sort_by")); rawSortBy != "" {
		filter.SortBy = types.KnowledgeListSortField(rawSortBy)
		if !filter.SortBy.Valid() {
			h.fail(c, appserviceError(http.StatusBadRequest, "INVALID_REQUEST", "sort_by is invalid", nil))
			return
		}
	}
	if rawSortOrder := strings.TrimSpace(c.Query("sort_order")); rawSortOrder != "" {
		filter.SortOrder = types.KnowledgeListSortOrder(rawSortOrder)
		if !filter.SortOrder.Valid() {
			h.fail(c, appserviceError(http.StatusBadRequest, "INVALID_REQUEST", "sort_order is invalid", nil))
			return
		}
	}
	result, err := h.service.KnowledgeService().ListPagedKnowledgeByKnowledgeBaseID(
		c.Request.Context(), binding.KnowledgeBaseID, pagination, filter,
	)
	if err != nil {
		h.fail(c, err)
		return
	}
	documents, ok := result.Data.([]*types.Knowledge)
	if !ok {
		h.fail(c, appserviceError(http.StatusInternalServerError, "WEKNORA_ERROR", "Document list has an invalid shape", nil))
		return
	}
	views := make([]pixLabDocumentView, 0, len(documents))
	for _, document := range documents {
		if document != nil {
			views = append(views, newPixLabDocumentView(document, session.Principal))
		}
	}
	h.success(c, http.StatusOK, gin.H{
		"total": result.Total, "page": result.Page,
		"page_size": result.PageSize, "documents": views,
	})
}

func (h *PixLabWorkbenchHandler) GetDocument(c *gin.Context) {
	session, _, ok := h.scope(c)
	if !ok {
		return
	}
	scope, ok := h.workbenchScope(c)
	if !ok {
		return
	}
	document, found := h.scopedReadDocument(c, scope)
	if !found {
		return
	}
	h.success(c, http.StatusOK, newPixLabDocumentView(document, session.Principal))
}

type pixLabDocumentStatusRequest struct {
	IDs []string `json:"ids" binding:"required"`
}

func (h *PixLabWorkbenchHandler) DocumentStatuses(c *gin.Context) {
	session, binding, ok := h.scope(c)
	if !ok {
		return
	}
	var request pixLabDocumentStatusRequest
	if err := c.ShouldBindJSON(&request); err != nil || len(request.IDs) == 0 || len(request.IDs) > 100 {
		h.fail(c, appserviceError(http.StatusBadRequest, "INVALID_REQUEST", "ids must contain between 1 and 100 document IDs", err))
		return
	}
	seen := make(map[string]struct{}, len(request.IDs))
	views := make([]pixLabDocumentView, 0, len(request.IDs))
	for _, rawID := range request.IDs {
		id := strings.TrimSpace(rawID)
		if id == "" {
			h.fail(c, appserviceError(http.StatusBadRequest, "INVALID_REQUEST", "Document IDs cannot be empty", nil))
			return
		}
		if _, duplicate := seen[id]; duplicate {
			continue
		}
		seen[id] = struct{}{}
		document, err := h.service.KnowledgeService().GetKnowledgeByID(c.Request.Context(), id)
		if err != nil || document == nil || document.KnowledgeBaseID != binding.KnowledgeBaseID {
			h.fail(c, appserviceError(http.StatusNotFound, "DOCUMENT_NOT_FOUND", "Document was not found", err))
			return
		}
		views = append(views, newPixLabDocumentView(document, session.Principal))
	}
	h.success(c, http.StatusOK, gin.H{"documents": views})
}

func (h *PixLabWorkbenchHandler) DocumentStages(c *gin.Context) {
	scope, ok := h.workbenchScope(c)
	if !ok {
		return
	}
	document, found := h.scopedReadDocument(c, scope)
	if !found {
		return
	}
	requestedAttempt := parseBoundedInt(c.Query("attempt"), 0, 0, 1_000_000)
	latestAttempt, currentAttempt := 0, 0
	rows := []types.KnowledgeProcessingSpan{}
	var err error
	if h.spanRepo != nil {
		latestAttempt, err = h.spanRepo.LatestAttempt(c.Request.Context(), document.ID)
		if err != nil {
			h.fail(c, err)
			return
		}
		currentAttempt = latestAttempt
		if requestedAttempt > 0 {
			currentAttempt = requestedAttempt
		}
		if currentAttempt > 0 {
			rows, err = h.spanRepo.ListByAttempt(c.Request.Context(), document.ID, currentAttempt)
			if err != nil {
				h.fail(c, err)
				return
			}
		}
	}
	tree, currentStage, lastFailure := buildSpanTree(document.ID, currentAttempt, rows, document.ParseStatus)
	response := gin.H{
		"document_id": document.ID, "attempt": currentAttempt,
		"latest_attempt": latestAttempt, "parse_status": document.ParseStatus,
		"current_stage": currentStage, "trace": tree,
	}
	if lastFailure != nil {
		response["last_error"] = gin.H{
			"code": lastFailure.ErrorCode, "message": lastFailure.ErrorMessage,
			"stage": lastFailure.Name, "occurred_at": lastFailure.UpdatedAt,
		}
	} else if document.ErrorMessage != "" {
		response["last_error"] = gin.H{"message": document.ErrorMessage, "occurred_at": document.UpdatedAt}
	}
	h.success(c, http.StatusOK, response)
}

func (h *PixLabWorkbenchHandler) PreviewDocument(c *gin.Context) {
	scope, ok := h.workbenchScope(c)
	if !ok {
		return
	}
	document, found := h.scopedReadDocument(c, scope)
	if !found {
		return
	}
	fileCtx := sourceReadContext(c.Request.Context(), scope, document.TenantID)
	file, filename, err := h.service.KnowledgeService().GetKnowledgeFile(fileCtx, document.ID)
	if err != nil {
		h.fail(c, appserviceError(http.StatusInternalServerError, "PREVIEW_FAILED", "Failed to retrieve document preview", err))
		return
	}
	if err := filetransport.Serve(c.Writer, c.Request, file, filetransport.Options{
		Filename: filename, CacheControl: "private, no-store",
	}); err != nil {
		logger.Errorf(c.Request.Context(), "PixLab workbench preview failed: %v", err)
	}
}

func (h *PixLabWorkbenchHandler) UploadDocument(c *gin.Context) {
	session, binding, ok := h.scope(c)
	if !ok {
		return
	}
	if !session.Principal.HasCapability(types.PixLabCapabilityUpload) {
		h.fail(c, appserviceError(http.StatusForbidden, "PROJECT_FORBIDDEN", "Principal cannot upload to this project", nil))
		return
	}
	maxSizeMB := utils.GetMaxFileSizeMB()
	maxSize := maxSizeMB * 1024 * 1024
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, maxSize+1024*1024)
	file, err := c.FormFile("file")
	if err != nil {
		h.fail(c, appserviceError(http.StatusBadRequest, "UPLOAD_FAILED", "File upload failed", err))
		return
	}
	if file.Size > maxSize {
		h.fail(c, appserviceError(http.StatusRequestEntityTooLarge, "FILE_TOO_LARGE", fmt.Sprintf("File size cannot exceed %d MB", maxSizeMB), nil))
		return
	}
	customFileName := strings.TrimSpace(c.PostForm("fileName"))
	if customFileName == "" {
		customFileName = file.Filename
	}
	if err := validateWorkbenchRelativeFileName(customFileName); err != nil {
		h.fail(c, appserviceError(http.StatusBadRequest, "INVALID_FILE_NAME", "File name must be a safe relative path", err))
		return
	}
	metadata := map[string]string{}
	if raw := c.PostForm("metadata"); raw != "" {
		if err := json.Unmarshal([]byte(raw), &metadata); err != nil {
			h.fail(c, appserviceError(http.StatusBadRequest, "INVALID_METADATA", "Metadata must be a string map", err))
			return
		}
	}
	// Host-controlled ownership metadata. The neutral keys are the ones new code
	// reads; the legacy pixlab_* keys keep pre-existing documents and older
	// readers working, and are written for every host platform.
	metadata[types.WorkbenchMetadataProjectCode] = binding.ProjectCode
	metadata[types.WorkbenchMetadataUploaderUserID] = session.Principal.UserID
	metadata[types.WorkbenchMetadataSource] = h.service.WorkbenchSource(binding.ProjectCode)
	metadata[types.LegacyPixLabMetadataProjectCode] = binding.ProjectCode
	metadata[types.LegacyPixLabMetadataUploaderUserID] = session.Principal.UserID
	metadata["source_principal"] = h.service.WorkbenchUserID(session.Principal)

	var processOverrides *types.KnowledgeProcessOverrides
	if raw := c.PostForm("process_config"); raw != "" {
		processOverrides = &types.KnowledgeProcessOverrides{}
		if err := json.Unmarshal([]byte(raw), processOverrides); err != nil {
			h.fail(c, appserviceError(http.StatusBadRequest, "INVALID_PROCESS_CONFIG", "Process configuration is invalid", err))
			return
		}
	}
	var enableMultimodel *bool
	if raw := c.PostForm("enable_multimodel"); raw != "" {
		value, err := strconv.ParseBool(raw)
		if err != nil {
			h.fail(c, appserviceError(http.StatusBadRequest, "INVALID_PROCESS_CONFIG", "enable_multimodel is invalid", err))
			return
		}
		enableMultimodel = &value
	}
	if err := appservice.ValidateJSONUploadContent(path.Base(customFileName), file); err != nil {
		h.fail(c, err)
		return
	}
	document, err := h.service.KnowledgeService().CreateKnowledgeFromFile(
		c.Request.Context(), binding.KnowledgeBaseID, file, metadata, enableMultimodel,
		customFileName, nil, h.service.WorkbenchChannel(binding.ProjectCode), processOverrides,
	)
	if err != nil {
		h.fail(c, mapDocumentError(err))
		return
	}
	h.success(c, http.StatusCreated, gin.H{
		"id": document.ID, "folder_path": document.FolderPath,
		"file_name": document.FileName, "parse_status": document.ParseStatus,
	})
}

func (h *PixLabWorkbenchHandler) ReparseDocument(c *gin.Context) {
	session, binding, ok := h.scope(c)
	if !ok {
		return
	}
	if !session.Principal.HasCapability(types.PixLabCapabilityUpload) {
		h.fail(c, appserviceError(http.StatusForbidden, "PROJECT_FORBIDDEN", "Principal cannot retry project documents", nil))
		return
	}
	document, err := h.service.KnowledgeService().GetKnowledgeByID(c.Request.Context(), c.Param("document_id"))
	if err != nil || document == nil || document.KnowledgeBaseID != binding.KnowledgeBaseID {
		h.fail(c, appserviceError(http.StatusNotFound, "DOCUMENT_NOT_FOUND", "Document was not found", err))
		return
	}
	metadata := document.GetMetadata()
	if metadata[types.LegacyPixLabMetadataUploaderUserID] != session.Principal.UserID &&
		metadata[types.WorkbenchMetadataUploaderUserID] != session.Principal.UserID {
		h.fail(c, appserviceError(http.StatusForbidden, "PROJECT_FORBIDDEN", "Only the uploader can retry this document", nil))
		return
	}
	if document.ParseStatus != types.ParseStatusFailed && document.ParseStatus != types.ParseStatusCancelled {
		h.fail(c, appserviceError(http.StatusConflict, "DOCUMENT_NOT_RETRYABLE", "Document is not in a retryable state", nil))
		return
	}
	var request struct {
		ProcessConfig *types.KnowledgeProcessOverrides `json:"process_config"`
	}
	if c.Request.ContentLength > 0 {
		if err := c.ShouldBindJSON(&request); err != nil {
			h.fail(c, appserviceError(http.StatusBadRequest, "INVALID_PROCESS_CONFIG", "Process configuration is invalid", err))
			return
		}
	}
	document, err = h.service.KnowledgeService().ReparseKnowledge(c.Request.Context(), document.ID, request.ProcessConfig)
	if err != nil {
		h.fail(c, err)
		return
	}
	h.success(c, http.StatusAccepted, gin.H{"id": document.ID, "parse_status": document.ParseStatus})
}

// ReplaceDocument swaps the source file of a project document in place.
//
// It is the embedded-mode counterpart of POST /api/v1/knowledge/:id/replace-file
// and delegates to the same DocumentReplaceService, so the file swap, chunk and
// vector cleanup, reparse and stale-task invalidation happen exactly once.
//
// Authorization is stricter than upload: the caller must be able to update this
// specific document (own upload, or the host granted document:update), and the
// document must belong to the project's bound knowledge base. A document id from
// another project therefore answers 404, never 403-with-existence.
func (h *PixLabWorkbenchHandler) ReplaceDocument(c *gin.Context) {
	session, binding, ok := h.scope(c)
	if !ok {
		return
	}
	if h.documents == nil {
		h.fail(c, appserviceError(
			http.StatusServiceUnavailable, "WEKNORA_ERROR", "Document replacement is unavailable", nil,
		))
		return
	}
	document, found := h.scopedDocument(c, binding)
	if !found {
		return
	}
	if !session.Principal.CanUpdateDocument(document) {
		h.fail(c, appserviceError(
			http.StatusForbidden,
			"DOCUMENT_UPDATE_FORBIDDEN",
			"You can only update documents you uploaded; ask the host for the "+
				"document:update grant to replace someone else's document",
			nil,
		))
		return
	}

	maxSizeMB := utils.GetMaxFileSizeMB()
	maxSize := maxSizeMB * 1024 * 1024
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, maxSize+1024*1024)
	file, err := c.FormFile("file")
	if err != nil {
		h.fail(c, appserviceError(http.StatusBadRequest, "UPLOAD_FAILED", "File upload failed", err))
		return
	}
	if file.Size > maxSize {
		h.fail(c, appserviceError(
			http.StatusRequestEntityTooLarge, "FILE_TOO_LARGE",
			fmt.Sprintf("File size cannot exceed %d MB", maxSizeMB), nil,
		))
		return
	}

	// Default to the stored name: an in-place update must not silently rename the
	// document or move it out of its folder. Clients that intend to rename pass
	// fileName explicitly.
	customFileName := strings.TrimSpace(c.PostForm("fileName"))
	if customFileName == "" {
		customFileName = document.FileName
	}
	if err := validateWorkbenchRelativeFileName(customFileName); err != nil {
		h.fail(c, appserviceError(
			http.StatusBadRequest, "INVALID_FILE_NAME", "File name must be a safe relative path", err,
		))
		return
	}
	if err := appservice.ValidateJSONUploadContent(path.Base(customFileName), file); err != nil {
		h.fail(c, err)
		return
	}
	metadata := map[string]string{}
	if raw := c.PostForm("metadata"); raw != "" {
		if err := json.Unmarshal([]byte(raw), &metadata); err != nil {
			h.fail(c, appserviceError(http.StatusBadRequest, "INVALID_METADATA", "Metadata must be a string map", err))
			return
		}
	}
	// Always override the host-controlled keys after merging client metadata, so
	// a browser cannot reassign ownership or pretend to be another project.
	metadata[types.WorkbenchMetadataProjectCode] = binding.ProjectCode
	metadata[types.LegacyPixLabMetadataProjectCode] = binding.ProjectCode
	metadata[types.WorkbenchMetadataUploaderUserID] = session.Principal.UserID
	metadata[types.LegacyPixLabMetadataUploaderUserID] = session.Principal.UserID
	metadata[types.WorkbenchMetadataSource] = h.service.WorkbenchSource(binding.ProjectCode)
	metadata[types.WorkbenchMetadataFileReplacedAt] = time.Now().UTC().Format(time.RFC3339)
	if previousOwner := types.WorkbenchDocumentUploaderUserID(document); previousOwner != "" &&
		previousOwner != session.Principal.UserID {
		if _, exists := document.GetMetadata()[types.WorkbenchMetadataOriginalUploaderUserID]; !exists {
			metadata[types.WorkbenchMetadataOriginalUploaderUserID] = previousOwner
		}
	}

	actor := appservice.DocumentReplaceActor{
		Source:          h.service.WorkbenchSource(binding.ProjectCode),
		ProjectCode:     binding.ProjectCode,
		HostUserID:      session.Principal.UserID,
		WorkbenchUserID: h.service.WorkbenchUserID(session.Principal),
	}
	if !documentCanBeUpdatedByOwnerOnly(document, session.Principal) {
		actor.Capability = types.PixLabCapabilityDocumentUpdate
	}
	result, err := h.documents.Replace(c.Request.Context(), appservice.DocumentReplaceRequest{
		KnowledgeID:             document.ID,
		File:                    file,
		CustomFileName:          customFileName,
		Metadata:                metadata,
		ExpectedFileHash:        strings.TrimSpace(c.PostForm("expected_file_hash")),
		TreatUnchangedAsSuccess: true,
		Actor:                   actor,
		Origin:                  "workbench",
	})
	if err != nil {
		h.fail(c, mapDocumentUpdateError(err))
		return
	}
	h.success(c, http.StatusOK, gin.H{
		"changed":            result.Changed,
		"previous_file_hash": result.PreviousFileHash,
		"document":           newPixLabDocumentView(result.Knowledge, session.Principal),
	})
}

// documentCanBeUpdatedByOwnerOnly reports whether the principal's own upload
// ownership alone authorizes this replacement (i.e. no document:update grant was
// required), so the audit row can record which rule allowed the write.
func documentCanBeUpdatedByOwnerOnly(document *types.Knowledge, principal types.PixLabPrincipal) bool {
	if document == nil {
		return false
	}
	ownerOnly := principal
	ownerOnly.Capabilities = nil
	for _, capability := range principal.Capabilities {
		if capability != types.PixLabCapabilityDocumentUpdate {
			ownerOnly.Capabilities = append(ownerOnly.Capabilities, capability)
		}
	}
	return ownerOnly.CanUpdateDocument(document)
}

type pixLabUploadPlanRequest struct {
	Files []appservice.UploadPlanEntry `json:"files" binding:"required"`
}

// PlanDocumentUploads classifies a batch upload before any bytes are sent, so
// the browser can tell the user which files are new, which would replace an
// existing document, which are unchanged, and which same-name documents are
// ambiguous and must be resolved explicitly.
func (h *PixLabWorkbenchHandler) PlanDocumentUploads(c *gin.Context) {
	session, binding, ok := h.scope(c)
	if !ok {
		return
	}
	if !session.Principal.HasCapability(types.PixLabCapabilityUpload) {
		h.fail(c, appserviceError(
			http.StatusForbidden, "PROJECT_FORBIDDEN", "Principal cannot upload to this project", nil,
		))
		return
	}
	var request pixLabUploadPlanRequest
	if err := c.ShouldBindJSON(&request); err != nil {
		h.fail(c, appserviceError(http.StatusBadRequest, "INVALID_REQUEST", "files is required", err))
		return
	}
	if len(request.Files) == 0 || len(request.Files) > 200 {
		h.fail(c, appserviceError(
			http.StatusBadRequest, "INVALID_REQUEST",
			"files must contain between 1 and 200 entries", nil,
		))
		return
	}
	seen := make(map[string]struct{}, len(request.Files))
	for index := range request.Files {
		entry := &request.Files[index]
		entry.RelativePath = strings.TrimSpace(entry.RelativePath)
		entry.ClientID = strings.TrimSpace(entry.ClientID)
		entry.ContentHash = strings.ToLower(strings.TrimSpace(entry.ContentHash))
		if entry.ClientID == "" || len(entry.ClientID) > 128 {
			h.fail(c, appserviceError(http.StatusBadRequest, "INVALID_REQUEST", "client_id is required", nil))
			return
		}
		if _, duplicate := seen[entry.ClientID]; duplicate {
			h.fail(c, appserviceError(http.StatusBadRequest, "INVALID_REQUEST", "client_id must be unique", nil))
			return
		}
		seen[entry.ClientID] = struct{}{}
		if err := validateWorkbenchRelativeFileName(entry.RelativePath); err != nil {
			h.fail(c, appserviceError(
				http.StatusBadRequest, "INVALID_FILE_NAME", "File name must be a safe relative path", err,
			))
			return
		}
		if entry.Size < 0 {
			h.fail(c, appserviceError(http.StatusBadRequest, "INVALID_REQUEST", "size must not be negative", nil))
			return
		}
	}
	plan, err := h.documents.PlanUploads(c.Request.Context(), binding.KnowledgeBaseID, request.Files)
	if err != nil {
		h.fail(c, err)
		return
	}
	items := make([]gin.H, 0, len(plan.Items))
	for _, item := range plan.Items {
		view := gin.H{
			"client_id": item.ClientID, "relative_path": item.RelativePath,
			"file_name": item.FileName, "folder_path": item.FolderPath,
			"action": item.Action, "verification": item.Verification,
			"size_matches": item.SizeMatches,
		}
		if item.Reason != "" {
			view["reason"] = item.Reason
		}
		if item.Document != nil {
			documentView := newPixLabDocumentView(item.Document, session.Principal)
			view["document"] = documentView
			view["can_replace"] = documentView.CanUpdate
		}
		if len(item.CandidateDocuments) > 0 {
			candidates := make([]pixLabDocumentView, 0, len(item.CandidateDocuments))
			for _, candidate := range item.CandidateDocuments {
				candidates = append(candidates, newPixLabDocumentView(candidate, session.Principal))
			}
			view["candidates"] = candidates
		}
		items = append(items, view)
	}
	h.success(c, http.StatusOK, gin.H{
		"items": items, "counts": plan.Counts(),
		"document_update_granted": session.Principal.HasCapability(types.PixLabCapabilityDocumentUpdate),
	})
}

type pixLabDocumentUpdateView struct {
	ID        uint64    `json:"id"`
	CreatedAt time.Time `json:"created_at"`
	Actor     string    `json:"actor,omitempty"`
	Outcome   string    `json:"outcome"`
	Changed   bool      `json:"changed"`
	Host      string    `json:"host,omitempty"`
	Project   string    `json:"project_code,omitempty"`
	OldHash   string    `json:"previous_file_hash,omitempty"`
	NewHash   string    `json:"file_hash,omitempty"`
	OldSize   int64     `json:"previous_file_size,omitempty"`
	NewSize   int64     `json:"file_size,omitempty"`
	Error     string    `json:"error,omitempty"`
}

// DocumentUpdates lists the replacement audit rows of one project document.
//
// Records are scoped to the project's knowledge base first, then filtered to the
// requested document, so a document id from another project returns an empty
// history even if it coincidentally appears in the audit table.
func (h *PixLabWorkbenchHandler) DocumentUpdates(c *gin.Context) {
	_, binding, ok := h.scope(c)
	if !ok {
		return
	}
	if h.audit == nil {
		h.fail(c, appserviceError(http.StatusServiceUnavailable, "WEKNORA_ERROR", "Update history is unavailable", nil))
		return
	}
	document, found := h.scopedDocument(c, binding)
	if !found {
		return
	}
	limit := parseBoundedInt(c.Query("limit"), 20, 1, 50)
	rows, err := h.audit.List(c.Request.Context(), binding.TenantID, &interfaces.AuditLogQuery{
		Limit:     limit,
		Action:    types.AuditActionKnowledgeFileReplaced,
		ScopeType: "knowledge_base",
		ScopeID:   binding.KnowledgeBaseID,
	})
	if err != nil {
		h.fail(c, err)
		return
	}
	updates := make([]pixLabDocumentUpdateView, 0, len(rows))
	for _, row := range rows {
		if row == nil || row.TargetID != document.ID {
			continue
		}
		view := pixLabDocumentUpdateView{
			ID: row.ID, CreatedAt: row.CreatedAt, Actor: row.ActorUserID, Outcome: string(row.Outcome),
		}
		details, _ := row.Details.Map()
		view.Changed, _ = details["changed"].(bool)
		view.Host, _ = details["host"].(string)
		view.Project, _ = details["project_code"].(string)
		view.OldHash, _ = details["previous_file_hash"].(string)
		view.NewHash, _ = details["new_file_hash"].(string)
		view.OldSize = jsonInt64(details["previous_file_size"])
		view.NewSize = jsonInt64(details["file_size"])
		view.Error, _ = details["error"].(string)
		updates = append(updates, view)
	}
	h.success(c, http.StatusOK, gin.H{"updates": updates})
}

func jsonInt64(value any) int64 {
	switch typed := value.(type) {
	case float64:
		return int64(typed)
	case int64:
		return typed
	case int:
		return int64(typed)
	case json.Number:
		parsed, _ := typed.Int64()
		return parsed
	default:
		return 0
	}
}

// scopedDocument loads the :document_id path parameter and hides documents that
// belong to another knowledge base (or do not exist) behind a 404.
func (h *PixLabWorkbenchHandler) scopedDocument(
	c *gin.Context, binding *types.PixLabProjectBinding,
) (*types.Knowledge, bool) {
	document, err := h.service.KnowledgeService().GetKnowledgeByID(c.Request.Context(), c.Param("document_id"))
	if err != nil || document == nil || document.KnowledgeBaseID != binding.KnowledgeBaseID {
		h.fail(c, appserviceError(http.StatusNotFound, "DOCUMENT_NOT_FOUND", "Document was not found", err))
		return nil, false
	}
	return document, true
}

type pixLabChunkView struct {
	ID              string               `json:"id"`
	KnowledgeID     string               `json:"knowledge_id"`
	KnowledgeBaseID string               `json:"knowledge_base_id"`
	Content         string               `json:"content"`
	ChunkIndex      int                  `json:"chunk_index"`
	ChunkType       types.ChunkType      `json:"chunk_type"`
	ParentChunkID   string               `json:"parent_chunk_id,omitempty"`
	ContentRevision int                  `json:"content_revision"`
	SourceLocators  types.SourceLocators `json:"source_locators,omitempty"`
	ImageInfo       string               `json:"image_info,omitempty"`
}

func newPixLabChunkView(chunk *types.Chunk) pixLabChunkView {
	return pixLabChunkView{
		ID: chunk.ID, KnowledgeID: chunk.KnowledgeID, KnowledgeBaseID: chunk.KnowledgeBaseID,
		Content: chunk.Content, ChunkIndex: chunk.ChunkIndex, ChunkType: chunk.ChunkType,
		ParentChunkID: chunk.ParentChunkID, ContentRevision: chunk.ContentRevision,
		SourceLocators: chunk.SourceLocators, ImageInfo: chunk.ImageInfo,
	}
}

func (h *PixLabWorkbenchHandler) ListDocumentChunks(c *gin.Context) {
	scope, ok := h.workbenchScope(c)
	if !ok || !h.requireChunkService(c) {
		return
	}
	documentID := c.Param("document_id")
	document, found := h.scopedReadDocument(c, scope)
	if !found {
		return
	}
	pagination := &types.Pagination{
		Page:     parseBoundedInt(c.Query("page"), 1, 1, 1_000_000),
		PageSize: parseBoundedInt(c.Query("size"), 25, 1, 100),
	}
	chunkTypes := []types.ChunkType{
		types.ChunkTypeText, types.ChunkTypeParentText, types.ChunkTypeImageOCR,
		types.ChunkTypeImageCaption, types.ChunkTypeSummary, types.ChunkTypeTableSummary,
		types.ChunkTypeTableColumn,
	}
	chunkCtx := sourceReadContext(c.Request.Context(), scope, document.TenantID)
	result, err := h.chunks.ListPagedChunksByKnowledgeID(chunkCtx, documentID, pagination, chunkTypes)
	if err != nil {
		h.fail(c, err)
		return
	}
	chunks, valid := result.Data.([]*types.Chunk)
	if !valid {
		h.fail(c, appserviceError(http.StatusInternalServerError, "WEKNORA_ERROR", "Chunk list has an invalid shape", nil))
		return
	}
	views := make([]pixLabChunkView, 0, len(chunks))
	for _, chunk := range chunks {
		if chunk == nil || chunk.KnowledgeBaseID != document.KnowledgeBaseID || chunk.KnowledgeID != documentID {
			continue
		}
		views = append(views, newPixLabChunkView(chunk))
	}
	h.success(c, http.StatusOK, gin.H{
		"chunks": views, "total": result.Total, "page": result.Page, "page_size": result.PageSize,
	})
}

func (h *PixLabWorkbenchHandler) GetDocumentChunk(c *gin.Context) {
	h.getProjectChunk(c, c.Param("document_id"))
}

func (h *PixLabWorkbenchHandler) GetProjectChunk(c *gin.Context) {
	h.getProjectChunk(c, "")
}

func (h *PixLabWorkbenchHandler) getProjectChunk(c *gin.Context, documentID string) {
	scope, ok := h.workbenchScope(c)
	if !ok || !h.requireChunkService(c) {
		return
	}
	chunk, err := h.chunks.GetChunkByID(c.Request.Context(), c.Param("chunk_id"))
	if err != nil || chunk == nil {
		// A PUBLIC source can live in another tenant; re-resolve unscoped and
		// then check the chunk's knowledge base against the current scope.
		chunk, err = h.chunks.GetChunkByIDOnly(c.Request.Context(), c.Param("chunk_id"))
	}
	if err != nil || chunk == nil {
		h.fail(c, appserviceError(http.StatusNotFound, "CHUNK_NOT_FOUND", "Chunk was not found", err))
		return
	}
	_, allowed := scope.AllowedKBSet()[chunk.KnowledgeBaseID]
	if !allowed || (documentID != "" && chunk.KnowledgeID != documentID) {
		h.fail(c, appserviceError(http.StatusNotFound, "CHUNK_NOT_FOUND", "Chunk was not found", nil))
		return
	}
	h.success(c, http.StatusOK, newPixLabChunkView(chunk))
}

func (h *PixLabWorkbenchHandler) requireChunkService(c *gin.Context) bool {
	if h.chunks != nil {
		return true
	}
	h.fail(c, appserviceError(http.StatusServiceUnavailable, "WEKNORA_ERROR", "Chunk service is unavailable", nil))
	return false
}

type pixLabChatSessionView struct {
	ID          string    `json:"id"`
	Title       string    `json:"title"`
	Description string    `json:"description"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
}

func newPixLabChatSessionView(value *types.Session) pixLabChatSessionView {
	return pixLabChatSessionView{
		ID: value.ID, Title: value.Title, Description: value.Description,
		CreatedAt: value.CreatedAt, UpdatedAt: value.UpdatedAt,
	}
}

// newRedactedPixLabChatSessionView replaces the title and description of a
// session that contains withdrawn answers. The original title may describe the
// withdrawn content, so it is not safe to return (G1 鎼?.3 step 4).
func newRedactedPixLabChatSessionView(value *types.Session) pixLabChatSessionView {
	view := newPixLabChatSessionView(value)
	view.Title = pixLabRedactedSessionTitle
	view.Description = ""
	return view
}

// sessionHasRedactedAnswer reports whether a session contains at least one
// answer that is no longer readable under the current scope. Only answers with
// a lineage row can be redacted; answers that predate lineage recording were
// produced before public sources existed, so their private knowledge base is
// still readable and they stay visible.
func (h *PixLabWorkbenchHandler) sessionHasRedactedAnswer(
	c *gin.Context, scope *types.WorkbenchScope, sessionID string,
) bool {
	lineages, err := h.service.AnswerLineageBySessionIDs(c.Request.Context(), []string{sessionID})
	if err != nil {
		logger.Warnf(c.Request.Context(), "Failed to load answer lineage for session %s: %v", sessionID, err)
		return false
	}
	for _, lineage := range lineages[sessionID] {
		if lineage != nil && scope.LineageRedacted(lineage) {
			return true
		}
	}
	return false
}

func (h *PixLabWorkbenchHandler) ListChatSessions(c *gin.Context) {
	workbenchSession, binding, ok := h.scope(c)
	if !ok || !h.requireChatServices(c) {
		return
	}
	if !workbenchSession.Principal.HasCapability(types.PixLabCapabilityChat) {
		h.fail(c, appserviceError(http.StatusForbidden, "PROJECT_FORBIDDEN", "Principal cannot chat in this project", nil))
		return
	}
	rows, err := h.sessions.GetSessionsByTenant(c.Request.Context())
	if err != nil {
		h.fail(c, err)
		return
	}
	filtered := make([]*types.Session, 0, len(rows))
	for _, row := range rows {
		if row != nil && row.TenantID == binding.TenantID && row.PixLabProjectCode != nil &&
			*row.PixLabProjectCode == binding.ProjectCode {
			filtered = append(filtered, row)
		}
	}
	sort.SliceStable(filtered, func(i, j int) bool { return filtered[i].UpdatedAt.After(filtered[j].UpdatedAt) })
	page := parseBoundedInt(c.Query("page"), 1, 1, 1_000_000)
	size := parseBoundedInt(c.Query("size"), 20, 1, 100)
	start := (page - 1) * size
	if start > len(filtered) {
		start = len(filtered)
	}
	end := start + size
	if end > len(filtered) {
		end = len(filtered)
	}
	scope, scopeOK := h.workbenchScope(c)
	if !scopeOK {
		return
	}
	views := make([]pixLabChatSessionView, 0, end-start)
	for _, row := range filtered[start:end] {
		if h.sessionHasRedactedAnswer(c, scope, row.ID) {
			views = append(views, newRedactedPixLabChatSessionView(row))
			continue
		}
		views = append(views, newPixLabChatSessionView(row))
	}
	h.success(c, http.StatusOK, gin.H{
		"sessions": views, "total": len(filtered), "page": page, "page_size": size,
	})
}

func (h *PixLabWorkbenchHandler) CreateChatSession(c *gin.Context) {
	workbenchSession, binding, ok := h.scope(c)
	if !ok || !h.requireChatServices(c) {
		return
	}
	if !workbenchSession.Principal.HasCapability(types.PixLabCapabilityChat) {
		h.fail(c, appserviceError(http.StatusForbidden, "PROJECT_FORBIDDEN", "Principal cannot chat in this project", nil))
		return
	}
	var request struct {
		Title       string `json:"title"`
		Description string `json:"description"`
	}
	if c.Request.ContentLength > 0 {
		if err := c.ShouldBindJSON(&request); err != nil {
			h.fail(c, appserviceError(http.StatusBadRequest, "INVALID_REQUEST", "Session request is invalid", err))
			return
		}
	}
	request.Title = strings.TrimSpace(request.Title)
	if len(request.Title) > 255 || len(request.Description) > 2_000 {
		h.fail(c, appserviceError(http.StatusBadRequest, "INVALID_REQUEST", "Session title or description is too long", nil))
		return
	}
	projectCode := binding.ProjectCode
	created, err := h.sessions.CreateSession(c.Request.Context(), &types.Session{
		TenantID: binding.TenantID, UserID: h.service.WorkbenchUserID(workbenchSession.Principal),
		PixLabProjectCode: &projectCode, Title: request.Title,
		Description: types.SanitizeClientSessionDescription(request.Description, ""),
	})
	if err != nil {
		h.fail(c, err)
		return
	}
	h.success(c, http.StatusCreated, newPixLabChatSessionView(created))
}

func (h *PixLabWorkbenchHandler) GetChatSession(c *gin.Context) {
	if _, _, ok := h.scope(c); !ok || !h.requireChatServices(c) {
		return
	}
	scope, scopeOK := h.workbenchScope(c)
	if !scopeOK {
		return
	}
	session, ok := h.projectChatSession(c, c.Param("session_id"))
	if !ok {
		return
	}
	if h.sessionHasRedactedAnswer(c, scope, session.ID) {
		h.success(c, http.StatusOK, newRedactedPixLabChatSessionView(session))
		return
	}
	h.success(c, http.StatusOK, newPixLabChatSessionView(session))
}

func (h *PixLabWorkbenchHandler) DeleteChatSession(c *gin.Context) {
	if _, _, ok := h.scope(c); !ok || !h.requireChatServices(c) {
		return
	}
	session, ok := h.projectChatSession(c, c.Param("session_id"))
	if !ok {
		return
	}
	if err := h.sessions.DeleteSession(c.Request.Context(), session.ID); err != nil {
		h.fail(c, err)
		return
	}
	h.success(c, http.StatusOK, gin.H{"deleted": true})
}

func (h *PixLabWorkbenchHandler) ChatMessages(c *gin.Context) {
	if _, _, ok := h.scope(c); !ok || !h.requireChatServices(c) {
		return
	}
	scope, scopeOK := h.workbenchScope(c)
	if !scopeOK {
		return
	}
	sessionID := c.Param("session_id")
	if _, ok := h.projectChatSession(c, sessionID); !ok {
		return
	}
	lineages, lineageErr := h.service.AnswerLineageBySessionIDs(c.Request.Context(), []string{sessionID})
	if lineageErr != nil {
		logger.Warnf(c.Request.Context(), "Failed to load answer lineage for session %s: %v", sessionID, lineageErr)
	}
	lineageByMessage := make(map[string]*types.AnswerSourceLineage, len(lineages[sessionID]))
	for _, lineage := range lineages[sessionID] {
		if lineage != nil {
			lineageByMessage[lineage.MessageID] = lineage
		}
	}
	limit := parseBoundedInt(c.Query("limit"), 50, 1, 100)
	var (
		rows []*types.Message
		err  error
	)
	if rawBefore := strings.TrimSpace(c.Query("before_time")); rawBefore != "" {
		before, parseErr := time.Parse(time.RFC3339Nano, rawBefore)
		if parseErr != nil {
			before, parseErr = time.Parse(time.RFC3339, rawBefore)
		}
		if parseErr != nil {
			h.fail(c, appserviceError(http.StatusBadRequest, "INVALID_REQUEST", "before_time must be RFC3339", parseErr))
			return
		}
		rows, err = h.messages.GetMessagesBySessionBeforeTime(c.Request.Context(), c.Param("session_id"), before, limit)
	} else {
		rows, err = h.messages.GetRecentMessagesBySession(c.Request.Context(), c.Param("session_id"), limit)
	}
	if err != nil {
		h.fail(c, err)
		return
	}
	views := make([]pixLabMessageView, 0, len(rows))
	for _, row := range rows {
		if row != nil {
			views = append(views, h.newPixLabMessageView(c, scope, row, lineageByMessage[row.ID]))
		}
	}
	h.success(c, http.StatusOK, gin.H{"messages": views})
}

// pixLabAnswerModes are the only answer modes the host may request. "quick"
// runs the fast RAG pipeline, "agent" runs the configured agent.
const (
	pixLabAnswerModeQuick = "quick"
	pixLabAnswerModeAgent = "agent"
)

// pixLabChatAnswerRequest is the complete accepted body of POST
// /sessions/:id/answers. Anything else a client sends (knowledge_base_ids,
// agent_id, scope_*, model overrides) is ignored by construction: the server
// resolves the scope from the authenticated principal (G1 鎼?.2).
type pixLabChatAnswerRequest struct {
	Query           string `json:"query"`
	ReasoningEffort string `json:"reasoning_effort,omitempty"`
	DisableTitle    bool   `json:"disable_title,omitempty"`
	Mode            string `json:"mode,omitempty"`
}

func (h *PixLabWorkbenchHandler) ChatAnswer(c *gin.Context) {
	workbenchSession, binding, ok := h.scope(c)
	if !ok || !h.requireChatServices(c) {
		return
	}
	if !workbenchSession.Principal.HasCapability(types.PixLabCapabilityChat) {
		h.fail(c, appserviceError(http.StatusForbidden, "PROJECT_FORBIDDEN", "Principal cannot chat in this project", nil))
		return
	}
	scope, scopeOK := h.workbenchScope(c)
	if !scopeOK {
		return
	}
	session, ok := h.projectChatSession(c, c.Param("session_id"))
	if !ok {
		return
	}
	var request pixLabChatAnswerRequest
	decoder := json.NewDecoder(io.LimitReader(c.Request.Body, 256*1024))
	if err := decoder.Decode(&request); err != nil || strings.TrimSpace(request.Query) == "" {
		h.fail(c, appserviceError(http.StatusBadRequest, "INVALID_REQUEST", "A non-empty query is required", err))
		return
	}
	mode := strings.ToLower(strings.TrimSpace(request.Mode))
	if mode == "" {
		mode = pixLabAnswerModeQuick
	}
	if mode != pixLabAnswerModeQuick && mode != pixLabAnswerModeAgent {
		h.fail(c, appserviceError(http.StatusBadRequest, "INVALID_REQUEST", "mode must be 'quick' or 'agent'", nil))
		return
	}
	// The private binding must be usable, otherwise there is no project scope
	// to answer from. A project whose public sources all failed is still
	// answerable from its private source.
	if !scope.Ready {
		h.fail(c, appserviceError(
			http.StatusConflict, "BINDING_NOT_READY", "Project knowledge binding is not ready", nil,
		))
		return
	}
	if len(scope.Sources) == 0 {
		h.fail(c, appserviceError(
			http.StatusServiceUnavailable, "SCOPE_UNAVAILABLE", "No knowledge source is currently available", nil,
		))
		return
	}
	allowedKnowledgeBaseIDs := scope.AllowedKnowledgeBaseIDs()
	excludedHistoryMessageIDs := h.redactedAnswerMessageIDs(c, scope, session.ID)
	// Pairs the in-flight turn with the scope revision it runs under so a
	// continuation attempt after a scope change can be rejected (G1 §6.2).
	if err := h.service.RememberSessionScopeRevision(
		c.Request.Context(), session.ID, scope.ScopeRevision,
	); err != nil {
		logger.Warnf(c.Request.Context(), "Failed to remember session scope revision: %v", err)
	}
	forward := sessionhandler.CreateKnowledgeQARequest{
		Query:                     request.Query,
		KnowledgeBaseIDs:          allowedKnowledgeBaseIDs,
		AllowedKnowledgeBaseIDs:   allowedKnowledgeBaseIDs,
		ExcludedHistoryMessageIDs: excludedHistoryMessageIDs,
		AgentID:                   binding.AgentID,
		AgentEnabled:              true,
		Channel:                   h.service.WorkbenchChannel(binding.ProjectCode),
		ReasoningEffort:           request.ReasoningEffort,
		DisableTitle:              request.DisableTitle,
	}
	body, err := json.Marshal(forward)
	if err != nil {
		h.fail(c, err)
		return
	}
	// Record answer source lineage once the assistant message is final. The
	// callback runs from the session handler's completion path, which is the
	// only place that sees both the quick and the agent pipeline's final
	// KnowledgeReferences.
	hook := func(hookCtx context.Context, message *types.Message) error {
		lineage := h.service.BuildAnswerSourceLineage(
			binding, workbenchSession.Principal, session, scope, message,
		)
		return h.service.RecordAnswerSourceLineage(hookCtx, lineage)
	}
	c.Request = c.Request.WithContext(types.WithAnswerCompletionHook(c.Request.Context(), hook))
	c.Request.Body = io.NopCloser(bytes.NewReader(body))
	c.Request.ContentLength = int64(len(body))
	c.Request.Header.Set("Content-Type", "application/json")
	c.Request.URL.RawQuery = withoutQueryParameter(c.Request.URL.Query(), "resource_urls").Encode()
	stopAuthorizationWatch := h.watchStreamAuthorization(c, workbenchSession.Principal.ScopeRevision)
	defer stopAuthorizationWatch()
	if mode == pixLabAnswerModeAgent {
		h.invokeAgentQA(c)
		return
	}
	h.invokeKnowledgeQA(c)
}

// redactedAnswerMessageIDs returns the assistant messages whose sources are no
// longer readable under the current scope, so the next turn's history context
// can replace them with a neutral marker (G1 鎼?.2).
func (h *PixLabWorkbenchHandler) redactedAnswerMessageIDs(
	c *gin.Context, scope *types.WorkbenchScope, sessionID string,
) []string {
	rows, err := h.messages.GetRecentMessagesBySession(c.Request.Context(), sessionID, 100)
	if err != nil {
		logger.Warnf(c.Request.Context(), "Failed to load recent messages for history redaction: %v", err)
		return nil
	}
	lineages, err := h.service.AnswerLineageBySessionIDs(c.Request.Context(), []string{sessionID})
	if err != nil {
		logger.Warnf(c.Request.Context(), "Failed to load answer lineage for history redaction: %v", err)
		return nil
	}
	lineageByMessage := make(map[string]*types.AnswerSourceLineage, len(lineages[sessionID]))
	for _, lineage := range lineages[sessionID] {
		if lineage != nil {
			lineageByMessage[lineage.MessageID] = lineage
		}
	}
	redacted := make([]string, 0)
	for _, row := range rows {
		if row == nil || row.Role != "assistant" {
			continue
		}
		lineage := lineageByMessage[row.ID]
		if lineage != nil {
			if scope.LineageRedacted(lineage) {
				redacted = append(redacted, row.ID)
			}
			continue
		}
		if !scope.LegacyMessageVisible(row) {
			redacted = append(redacted, row.ID)
		}
	}
	return redacted
}

func (h *PixLabWorkbenchHandler) invokeKnowledgeQA(c *gin.Context) {
	if h.knowledgeQAInvoker != nil {
		h.knowledgeQAInvoker(c)
		return
	}
	h.sessionHandler.KnowledgeQA(c)
}

func (h *PixLabWorkbenchHandler) invokeAgentQA(c *gin.Context) {
	if h.agentQAInvoker != nil {
		h.agentQAInvoker(c)
		return
	}
	h.sessionHandler.AgentQA(c)
}

func (h *PixLabWorkbenchHandler) StopChatAnswer(c *gin.Context) {
	if _, _, ok := h.scope(c); !ok || !h.requireChatServices(c) {
		return
	}
	if _, ok := h.projectChatSession(c, c.Param("session_id")); !ok {
		return
	}
	h.sessionHandler.StopSession(c)
}

func (h *PixLabWorkbenchHandler) ContinueChatAnswer(c *gin.Context) {
	if _, _, ok := h.scope(c); !ok || !h.requireChatServices(c) {
		return
	}
	scope, scopeOK := h.workbenchScope(c)
	if !scopeOK {
		return
	}
	session, ok := h.projectChatSession(c, c.Param("session_id"))
	if !ok {
		return
	}
	// A browser that kept an interrupted stream open must not resume it with
	// stale access after a grant/membership change (G1 §6.2): the pending turn
	// records the revision it started under, and the referenced answer's
	// lineage must still be readable under the current scope.
	if !scope.Ready {
		h.fail(c, appserviceError(
			http.StatusConflict, "BINDING_NOT_READY", "Project knowledge binding is not ready", nil,
		))
		return
	}
	rejectContinuation := false
	if stored, found := h.service.SessionScopeRevision(c.Request.Context(), session.ID); found &&
		stored != scope.ScopeRevision {
		rejectContinuation = true
	}
	if messageID := strings.TrimSpace(c.Query("message_id")); messageID != "" {
		if lineage, err := h.service.AnswerLineageByMessageID(c.Request.Context(), messageID); err == nil &&
			lineage != nil && scope.LineageRedacted(lineage) {
			rejectContinuation = true
		}
	}
	if rejectContinuation {
		h.fail(c, appserviceError(
			http.StatusConflict, "SCOPE_CHANGED",
			"Knowledge scope changed; start a new question", nil,
		))
		return
	}
	c.Request.URL.RawQuery = withoutQueryParameter(c.Request.URL.Query(), "resource_urls").Encode()
	stopAuthorizationWatch := h.watchStreamAuthorization(c, scope.ScopeRevision)
	defer stopAuthorizationWatch()
	h.sessionHandler.ContinueStream(c)
}

// watchStreamAuthorization cancels an in-flight answer when the host revokes the
// principal, or when the project knowledge scope changed while the answer was
// streaming (a revoked PUBLIC grant or a project scope revision bump). The
// snapshot revision is captured when the stream starts; a different revision
// from the host's validate response means the answer is being generated against
// sources the caller may no longer read (G1 鎼?.2).
func (h *PixLabWorkbenchHandler) watchStreamAuthorization(
	c *gin.Context, snapshotScopeRevision int,
) func() {
	interval := h.streamAuthorizationCheckInterval
	if interval <= 0 {
		interval = pixLabStreamAuthorizationCheckInterval
	}
	token, _ := c.Cookie(appservice.PixLabWorkbenchCookieName)
	projectCode := c.Param("project_code")
	requestCtx, cancelRequest := context.WithCancel(c.Request.Context())
	revoked := make(chan struct{})
	stopped := make(chan struct{})
	c.Request = c.Request.WithContext(sessionhandler.WithAuthorizationRevocation(requestCtx, revoked))

	go func() {
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-stopped:
				return
			case <-requestCtx.Done():
				return
			case <-ticker.C:
				checkTimeout := h.service.ConfigForProject(projectCode).RequestTimeout
				if checkTimeout <= 0 {
					checkTimeout = interval
				}
				checkCtx, cancelCheck := context.WithTimeout(context.Background(), checkTimeout)
				principal, err := h.service.RevalidateScope(checkCtx, token, projectCode)
				cancelCheck()
				revocationReason := ""
				if err != nil {
					revocationReason = err.Error()
				} else if principal != nil && principal.ScopeRevision != snapshotScopeRevision {
					revocationReason = fmt.Sprintf(
						"knowledge scope revision changed from %d to %d",
						snapshotScopeRevision, principal.ScopeRevision,
					)
				}
				if revocationReason == "" {
					continue
				}
				select {
				case <-stopped:
					return
				case <-requestCtx.Done():
					return
				default:
				}
				logger.Warnf(requestCtx,
					"PixLab workbench stream authorization was revoked: %s", revocationReason)
				close(revoked)
				cancelRequest()
				return
			}
		}
	}()

	return func() {
		close(stopped)
		cancelRequest()
	}
}

func (h *PixLabWorkbenchHandler) projectChatSession(c *gin.Context, id string) (*types.Session, bool) {
	_, binding, ok := h.scope(c)
	if !ok {
		return nil, false
	}
	value, err := h.sessions.GetOwnedSession(c.Request.Context(), strings.TrimSpace(id))
	if err != nil || value == nil || value.TenantID != binding.TenantID ||
		value.PixLabProjectCode == nil || *value.PixLabProjectCode != binding.ProjectCode {
		h.fail(c, appserviceError(http.StatusNotFound, "SESSION_SCOPE_MISMATCH", "Session was not found", err))
		return nil, false
	}
	return value, true
}

func (h *PixLabWorkbenchHandler) requireChatServices(c *gin.Context) bool {
	if h.sessions == nil || h.messages == nil || h.sessionHandler == nil {
		h.fail(c, appserviceError(http.StatusServiceUnavailable, "CHAT_UNAVAILABLE", "Workbench chat is unavailable", nil))
		return false
	}
	return true
}

type pixLabCitationView struct {
	ID               string               `json:"id"`
	DocumentID       string               `json:"document_id"`
	DocumentTitle    string               `json:"document_title"`
	DocumentFileName string               `json:"document_file_name"`
	Content          string               `json:"content"`
	ChunkIndex       int                  `json:"chunk_index"`
	StartAt          int                  `json:"start_at"`
	EndAt            int                  `json:"end_at"`
	SourceLocators   types.SourceLocators `json:"source_locators,omitempty"`
	// SourceKind/SourceRef/SourceLabel identify which knowledge space the
	// citation came from; they are computed from the current scope, never
	// trusted from stored references (G1 搂6.3).
	SourceKind      string `json:"source_kind,omitempty"`
	SourceRef       string `json:"source_ref,omitempty"`
	SourceLabel     string `json:"source_label,omitempty"`
	KnowledgeBaseID string `json:"knowledge_base_id,omitempty"`
}

type pixLabSourceUsedView struct {
	Kind  string `json:"kind"`
	Ref   string `json:"ref"`
	Label string `json:"label"`
}

type pixLabFailedSourceView struct {
	Ref    string `json:"ref"`
	Label  string `json:"label"`
	Reason string `json:"reason"`
}

type pixLabMessageView struct {
	ID        string               `json:"id"`
	Role      string               `json:"role"`
	Content   *string              `json:"content"`
	Completed bool                 `json:"completed"`
	Fallback  bool                 `json:"fallback,omitempty"`
	Citations []pixLabCitationView `json:"citations"`
	// Visibility is "visible" or "redacted_scope_changed"; a redacted message
	// carries content=null and no citations (G1 搂6.3).
	Visibility    string                   `json:"visibility"`
	SourcesUsed   []pixLabSourceUsedView   `json:"sources_used"`
	Coverage      string                   `json:"coverage"`
	FailedSources []pixLabFailedSourceView `json:"failed_sources"`
	// NoMatch marks a completed answer that used the whole readable scope and
	// still had no evidence. The UI shows an explicit "没有找到依据" hint for
	// it; all_failed answers (retrieval unavailable) must not use this flag.
	NoMatch   bool      `json:"no_match,omitempty"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

func (h *PixLabWorkbenchHandler) newPixLabMessageView(
	c *gin.Context,
	scope *types.WorkbenchScope,
	message *types.Message,
	lineage *types.AnswerSourceLineage,
) pixLabMessageView {
	view := pixLabMessageView{
		ID: message.ID, Role: message.Role, Completed: message.IsCompleted,
		Fallback: message.IsFallback, Visibility: "visible", Coverage: "complete",
		Citations: []pixLabCitationView{}, SourcesUsed: []pixLabSourceUsedView{},
		FailedSources: []pixLabFailedSourceView{},
		CreatedAt:     message.CreatedAt, UpdatedAt: message.UpdatedAt,
	}
	// Redaction only ever applies to answers. Reauthorization rules (G1 搂6.3):
	// a message with lineage is collapsed when any dependency is no longer in
	// scope; a legacy message without lineage is collapsed unless every
	// reference still belongs to the project's private knowledge base.
	if message.Role == "assistant" {
		redacted := false
		if lineage != nil {
			redacted = scope.LineageRedacted(lineage)
		} else {
			redacted = !scope.LegacyMessageVisible(message)
		}
		if redacted {
			view.Visibility = "redacted_scope_changed"
			view.Coverage = "all_failed"
			return view
		}
	}
	content := message.Content
	view.Content = &content

	citations := make([]pixLabCitationView, 0, len(message.KnowledgeReferences))
	sourcesUsed := make([]pixLabSourceUsedView, 0)
	usedSeen := make(map[string]struct{}, 2)
	for _, reference := range message.KnowledgeReferences {
		if reference == nil || reference.KnowledgeID == "" {
			continue
		}
		source, inScope := scope.SourceByKnowledgeBaseID(reference.KnowledgeBaseID)
		fileName := reference.KnowledgeFilename
		if !inScope {
			// Older references may not carry a knowledge_base_id; resolve the
			// document once and re-check it against the current scope.
			document, err := h.service.KnowledgeService().GetKnowledgeByID(
				c.Request.Context(), reference.KnowledgeID,
			)
			if err != nil || document == nil {
				document, err = h.service.KnowledgeService().GetKnowledgeByIDOnly(
					c.Request.Context(), reference.KnowledgeID,
				)
			}
			if err != nil || document == nil || !h.allowedDocument(scope, document) {
				continue
			}
			source, inScope = scope.SourceByKnowledgeBaseID(document.KnowledgeBaseID)
			if !inScope {
				continue
			}
			if fileName == "" {
				fileName = document.FileName
			}
		} else if fileName == "" && source.Kind == types.PixLabSourceKindProject {
			// Legacy references stored before KnowledgeFilename was populated.
			// Only project documents are loaded: a cross-tenant public document
			// is not readable through the project-tenant lookup.
			if document, err := h.service.KnowledgeService().GetKnowledgeByID(
				c.Request.Context(), reference.KnowledgeID,
			); err == nil && document != nil {
				fileName = document.FileName
			}
		}
		citations = append(citations, pixLabCitationView{
			ID: reference.ID, DocumentID: reference.KnowledgeID,
			DocumentTitle: reference.KnowledgeTitle, DocumentFileName: fileName,
			Content: reference.Content, ChunkIndex: reference.ChunkIndex,
			StartAt: reference.StartAt, EndAt: reference.EndAt,
			SourceLocators: reference.SourceLocators,
			SourceKind:     source.Kind, SourceRef: source.Ref, SourceLabel: source.Label,
			KnowledgeBaseID: source.KnowledgeBaseID,
		})
		key := source.Kind + "\x00" + source.Ref
		if _, seen := usedSeen[key]; !seen {
			usedSeen[key] = struct{}{}
			sourcesUsed = append(sourcesUsed, pixLabSourceUsedView{
				Kind: source.Kind, Ref: source.Ref, Label: source.Label,
			})
		}
	}
	view.Citations = citations
	view.SourcesUsed = sourcesUsed
	if lineage != nil {
		for _, failed := range lineage.FailedSources {
			view.FailedSources = append(view.FailedSources, pixLabFailedSourceView{
				Ref: failed.Ref, Label: failed.Label, Reason: failed.Reason,
			})
		}
		switch {
		case len(view.FailedSources) == 0:
			view.Coverage = "complete"
		case len(citations) > 0:
			view.Coverage = "partial"
		default:
			view.Coverage = "all_failed"
		}
	}
	if message.Role == "assistant" && message.IsCompleted &&
		len(citations) == 0 && view.Coverage == "complete" {
		view.NoMatch = true
	}
	return view
}

func withoutQueryParameter(values url.Values, name string) url.Values {
	cleaned := make(url.Values, len(values))
	for key, value := range values {
		if key != name {
			cleaned[key] = append([]string(nil), value...)
		}
	}
	return cleaned
}

func (h *PixLabWorkbenchHandler) scope(c *gin.Context) (*types.PixLabWorkbenchSession, *types.PixLabProjectBinding, bool) {
	sessionValue, sessionOK := c.Get(pixLabSessionContextKey)
	bindingValue, bindingOK := c.Get(pixLabBindingContextKey)
	session, sessionTypeOK := sessionValue.(*types.PixLabWorkbenchSession)
	binding, bindingTypeOK := bindingValue.(*types.PixLabProjectBinding)
	if !sessionOK || !bindingOK || !sessionTypeOK || !bindingTypeOK {
		h.fail(c, appserviceError(http.StatusUnauthorized, "UNAUTHENTICATED", "Workbench authorization is missing", nil))
		return nil, nil, false
	}
	return session, binding, true
}

// workbenchScope returns the knowledge scope resolved by Authenticate for this
// request. Every knowledge read must be bounded by it.
func (h *PixLabWorkbenchHandler) workbenchScope(c *gin.Context) (*types.WorkbenchScope, bool) {
	value, present := c.Get(pixLabScopeContextKey)
	scope, typeOK := value.(*types.WorkbenchScope)
	if !present || !typeOK || scope == nil {
		h.fail(c, appserviceError(http.StatusUnauthorized, "UNAUTHENTICATED", "Workbench authorization is missing", nil))
		return nil, false
	}
	return scope, true
}

// allowedDocument reports whether the document belongs to a knowledge base in
// the current scope. It is recomputed on every request: revoking a public
// source removes its documents from the allowed set immediately.
func (h *PixLabWorkbenchHandler) allowedDocument(
	scope *types.WorkbenchScope, document *types.Knowledge,
) bool {
	if scope == nil || document == nil {
		return false
	}
	_, allowed := scope.AllowedKBSet()[document.KnowledgeBaseID]
	return allowed
}

// scopedReadDocument loads the :document_id path parameter and hides documents
// outside the current knowledge scope behind a 404 that names nothing. PUBLIC
// sources can live in another tenant, so a tenant-scoped miss falls back to the
// unscoped lookup and is still checked against the scope.
func (h *PixLabWorkbenchHandler) scopedReadDocument(
	c *gin.Context, scope *types.WorkbenchScope,
) (*types.Knowledge, bool) {
	document, err := h.service.KnowledgeService().GetKnowledgeByID(c.Request.Context(), c.Param("document_id"))
	if err != nil || document == nil || !h.allowedDocument(scope, document) {
		document, err = h.service.KnowledgeService().GetKnowledgeByIDOnly(c.Request.Context(), c.Param("document_id"))
	}
	if err != nil || document == nil || !h.allowedDocument(scope, document) {
		h.fail(c, appserviceError(http.StatusNotFound, "DOCUMENT_NOT_FOUND", "Document was not found", err))
		return nil, false
	}
	return document, true
}

// sourceReadContext re-scopes a read of an already-authorized source to that
// source's tenant. It is only used after the knowledge base has been matched
// against the current scope, so a cross-tenant PUBLIC document can be read.
func sourceReadContext(
	ctx context.Context, scope *types.WorkbenchScope, kbTenantID uint64,
) context.Context {
	if scope == nil || kbTenantID == 0 || kbTenantID == scope.PrivateTenantID {
		return ctx
	}
	return context.WithValue(ctx, types.TenantIDContextKey, kbTenantID)
}

func (h *PixLabWorkbenchHandler) requireOrigin(c *gin.Context, projectCode string) bool {
	origin := strings.TrimRight(strings.TrimSpace(c.GetHeader("Origin")), "/")
	config := h.service.ConfigForProject(projectCode)
	if projectCode == "" {
		var ok bool
		config, ok = h.service.ConfigForOrigin(origin)
		if !ok {
			h.fail(c, appserviceError(http.StatusForbidden, "ORIGIN_FORBIDDEN", "Request origin is not allowed", nil))
			return false
		}
	} else if err := h.service.RequireEnabledForProject(projectCode); err != nil {
		h.fail(c, err)
		return false
	}
	expected := config.PublicOrigin
	if expected == "" {
		h.fail(c, appserviceError(http.StatusServiceUnavailable, "BACKCHANNEL_NOT_CONFIGURED", "Host public origin is not configured", nil))
		return false
	}
	safeMethod := c.Request.Method == http.MethodGet || c.Request.Method == http.MethodHead || c.Request.Method == http.MethodOptions
	if origin == "" && safeMethod {
		fetchSite := strings.TrimSpace(c.GetHeader("Sec-Fetch-Site"))
		if fetchSite == "" || fetchSite == "same-origin" {
			return true
		}
	}
	if origin == "" || !hmac.Equal([]byte(origin), []byte(expected)) {
		h.fail(c, appserviceError(http.StatusForbidden, "ORIGIN_FORBIDDEN", "Request origin is not allowed", nil))
		return false
	}
	return true
}

type pixLabTagView struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Color string `json:"color"`
}

type pixLabDocumentView struct {
	ID                   string          `json:"id"`
	Title                string          `json:"title"`
	Description          string          `json:"description"`
	FileName             string          `json:"file_name"`
	FolderPath           string          `json:"folder_path"`
	FileType             string          `json:"file_type"`
	FileSize             int64           `json:"file_size"`
	FileHash             string          `json:"file_hash,omitempty"`
	ParseStatus          string          `json:"parse_status"`
	SummaryStatus        string          `json:"summary_status"`
	PendingSubtasksCount int             `json:"pending_subtasks_count"`
	ErrorMessage         string          `json:"error_message,omitempty"`
	Tags                 []pixLabTagView `json:"tags"`
	CreatedAt            time.Time       `json:"created_at"`
	UpdatedAt            time.Time       `json:"updated_at"`
	ProcessedAt          *time.Time      `json:"processed_at,omitempty"`
	LastActivityAt       *time.Time      `json:"last_activity_at,omitempty"`
	StallState           string          `json:"stall_state,omitempty"`
	CanReparse           bool            `json:"can_reparse"`
	// CanUpdate reports whether this principal may replace the stored file in
	// place. Upload permission alone only covers documents the principal
	// uploaded; replacing someone else's document needs document:update.
	CanUpdate bool `json:"can_update"`
}

func newPixLabDocumentView(document *types.Knowledge, principal types.PixLabPrincipal) pixLabDocumentView {
	tags := make([]pixLabTagView, 0, len(document.Tags))
	for _, tag := range document.Tags {
		if tag != nil {
			tags = append(tags, pixLabTagView{ID: tag.ID, Name: tag.Name, Color: tag.Color})
		}
	}
	return pixLabDocumentView{
		ID: document.ID, Title: document.Title, Description: document.Description,
		FileName: document.FileName, FolderPath: document.FolderPath,
		FileType: document.FileType, FileSize: document.FileSize, FileHash: document.FileHash,
		ParseStatus: document.ParseStatus, SummaryStatus: document.SummaryStatus,
		PendingSubtasksCount: document.PendingSubtasksCount,
		ErrorMessage:         document.ErrorMessage, Tags: tags,
		CreatedAt: document.CreatedAt, UpdatedAt: document.UpdatedAt,
		ProcessedAt: document.ProcessedAt, LastActivityAt: document.LastActivityAt,
		StallState: document.StallState, CanReparse: canReparsePixLabDocument(document, principal),
		CanUpdate: principal.CanUpdateDocument(document),
	}
}

func canReparsePixLabDocument(document *types.Knowledge, principal types.PixLabPrincipal) bool {
	if document == nil || !principal.HasCapability(types.PixLabCapabilityUpload) {
		return false
	}
	if document.ParseStatus != types.ParseStatusFailed && document.ParseStatus != types.ParseStatusCancelled {
		return false
	}
	return types.WorkbenchDocumentUploaderUserID(document) == principal.UserID
}

func (h *PixLabWorkbenchHandler) success(c *gin.Context, status int, data any) {
	c.JSON(status, gin.H{"data": data, "request_id": c.GetString(types.RequestIDContextKey.String())})
}

func (h *PixLabWorkbenchHandler) fail(c *gin.Context, err error) {
	status, code, message := http.StatusInternalServerError, "WEKNORA_ERROR", "Workbench request failed"
	var workbenchErr *appservice.PixLabWorkbenchError
	if errors.As(err, &workbenchErr) {
		status, code, message = workbenchErr.Status, workbenchErr.Code, workbenchErr.Message
	} else if appErr, ok := apperrors.IsAppError(err); ok {
		status, code, message = appErr.HTTPCode, strconv.Itoa(int(appErr.Code)), appErr.Message
	}
	if status >= 500 {
		logger.Errorf(c.Request.Context(), "PixLab workbench request failed: %v", err)
	}
	c.AbortWithStatusJSON(status, gin.H{
		"code": code, "message": message,
		"request_id": c.GetString(types.RequestIDContextKey.String()),
	})
}

func appserviceError(status int, code, message string, cause error) error {
	return &appservice.PixLabWorkbenchError{Status: status, Code: code, Message: message, Cause: cause}
}

func mapDocumentError(err error) error {
	var duplicate *types.DuplicateKnowledgeError
	if errors.As(err, &duplicate) {
		return appserviceError(http.StatusConflict, "DUPLICATE_FILE", "A document with the same content already exists", err)
	}
	if errors.Is(err, appservice.ErrInvalidFileType) {
		return appserviceError(http.StatusBadRequest, "UNSUPPORTED_FILE", "File type is not supported", err)
	}
	return err
}

// mapDocumentUpdateError translates the shared replacement service's sentinels
// into workbench error codes the browser can act on: retry a busy document, or
// refresh and re-pick when the document moved underneath the dialog.
func mapDocumentUpdateError(err error) error {
	if errors.Is(err, appservice.ErrDocumentReplaceInProgress) {
		return appserviceError(
			http.StatusConflict, "UPDATE_IN_PROGRESS",
			"This document is already being updated; try again when that update finishes", err,
		)
	}
	var precondition *appservice.DocumentReplacePreconditionError
	if errors.As(err, &precondition) {
		return appserviceError(
			http.StatusConflict, "UPDATE_CONFLICT",
			"This document changed after you opened it; refresh it and try again", err,
		)
	}
	return mapDocumentError(err)
}

func validateWorkbenchRelativeFileName(value string) error {
	if value == "" || strings.ContainsRune(value, '\x00') {
		return errors.New("empty or invalid filename")
	}
	normalized := strings.ReplaceAll(value, "\\", "/")
	if strings.HasPrefix(normalized, "/") || path.IsAbs(normalized) || strings.Contains(normalized, ":/") {
		return errors.New("absolute path is not allowed")
	}
	segments := strings.Split(normalized, "/")
	for _, segment := range segments {
		if strings.TrimSpace(segment) == "" || segment == "." || segment == ".." {
			return errors.New("empty or traversal path segment")
		}
	}
	_, fileName := types.SplitKnowledgeRelativePath(normalized)
	if fileName == "" || strings.Contains(fileName, "..") {
		return errors.New("invalid base filename")
	}
	return nil
}

func parseBoundedInt(raw string, fallback, minimum, maximum int) int {
	value, err := strconv.Atoi(raw)
	if err != nil || value < minimum || value > maximum {
		return fallback
	}
	return value
}
