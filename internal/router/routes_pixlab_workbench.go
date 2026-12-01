package router

import (
	"github.com/Tencent/WeKnora/internal/handler"
	"github.com/gin-gonic/gin"
)

// RegisterPixLabInternalRoutes registers the PixLab -> WeKnora internal
// backchannel (G1 §5). It lives under the same /api/v1/pixlab-workbench prefix
// as the browser surface but is a separate group: it never uses the workbench
// Cookie/CSRF/Origin middleware and authenticates every request with the shared
// HMAC key instead.
//
// The provisioning endpoints create the physical bindings (project -> private
// KB, public source -> shared KB); the document endpoints maintain the public
// source's knowledge base through the ordinary knowledge services, with the
// service principal "pixlab:public-maintainer".
func RegisterPixLabInternalRoutes(r *gin.Engine, internal *handler.PixLabPublicSourceHandler) {
	if internal == nil {
		return
	}
	backchannel := r.Group(
		"/api/v1/pixlab-workbench/internal",
		internal.RequireBackchannelSignature(),
	)
	backchannel.POST("/project-spaces", internal.ProvisionProjectSpace)
	backchannel.POST("/public-sources", internal.ProvisionPublicSource)
	backchannel.GET("/public-sources/:source_ref/summary", internal.PublicSourceSummary)
	backchannel.GET("/public-sources/:source_ref/documents", internal.ListPublicSourceDocuments)
	backchannel.POST("/public-sources/:source_ref/documents", internal.UploadPublicSourceDocument)
	backchannel.POST(
		"/public-sources/:source_ref/documents/:document_id/replace-file",
		internal.ReplacePublicSourceDocument,
	)
	backchannel.GET(
		"/public-sources/:source_ref/documents/:document_id/status",
		internal.PublicSourceDocumentStatus,
	)
	backchannel.GET(
		"/public-sources/:source_ref/documents/:document_id/preview",
		internal.PreviewPublicSourceDocument,
	)
}

// RegisterPixLabWorkbenchRoutes registers the self-authenticated workbench
// surface before the normal WeKnora JWT/API-key middleware.
func RegisterPixLabWorkbenchRoutes(r *gin.Engine, workbench *handler.PixLabWorkbenchHandler) {
	if workbench == nil {
		return
	}
	root := r.Group("/api/v1/pixlab-workbench")
	root.POST("/session", workbench.CreateSession)
	root.POST("/session/resume", workbench.ResumeSession)
	root.DELETE("/session", workbench.DeleteSession)

	projects := root.Group("/projects/:project_code", workbench.AuthenticateProject())
	projects.GET("/context", workbench.Context)
	projects.GET("/folders", workbench.ListFolders)
	projects.GET("/wiki/pages", workbench.ListWikiPages)
	projects.GET("/wiki/folders", workbench.ListWikiFolders)
	projects.GET("/wiki/graph", workbench.GetWikiGraph)
	projects.GET("/wiki/stats", workbench.GetWikiStats)
	projects.GET("/wiki/index", workbench.GetWikiIndex)
	projects.GET("/wiki/search", workbench.SearchWikiPages)
	projects.GET("/wiki/pages/*slug", workbench.GetWikiPage)
	projects.GET("/documents", workbench.ListDocuments)
	projects.POST("/documents", workbench.UploadDocument)
	projects.POST("/documents/status", workbench.DocumentStatuses)
	// Upload preflight: classify a batch as new / replace / unchanged / ambiguous
	// before the browser sends any file bytes.
	projects.POST("/documents/upload-plan", workbench.PlanDocumentUploads)
	projects.GET("/documents/:document_id", workbench.GetDocument)
	projects.GET("/documents/:document_id/stages", workbench.DocumentStages)
	projects.GET("/documents/:document_id/preview", workbench.PreviewDocument)
	projects.POST("/documents/:document_id/reparse", workbench.ReparseDocument)
	// In-place source-file replacement. Same underlying service as the open
	// POST /api/v1/knowledge/:id/replace-file, but authorized and scoped by the
	// project binding.
	projects.POST("/documents/:document_id/replace-file", workbench.ReplaceDocument)
	projects.GET("/documents/:document_id/updates", workbench.DocumentUpdates)
	projects.GET("/documents/:document_id/chunks", workbench.ListDocumentChunks)
	projects.GET("/documents/:document_id/chunks/:chunk_id", workbench.GetDocumentChunk)
	projects.GET("/chunks/:chunk_id", workbench.GetProjectChunk)
	projects.GET("/sessions", workbench.ListChatSessions)
	projects.POST("/sessions", workbench.CreateChatSession)
	projects.GET("/sessions/:session_id", workbench.GetChatSession)
	projects.DELETE("/sessions/:session_id", workbench.DeleteChatSession)
	projects.GET("/sessions/:session_id/messages", workbench.ChatMessages)
	projects.POST("/sessions/:session_id/answers", workbench.ChatAnswer)
	projects.POST("/sessions/:session_id/stop", workbench.StopChatAnswer)
	projects.GET("/sessions/:session_id/continue-stream", workbench.ContinueChatAnswer)
}
