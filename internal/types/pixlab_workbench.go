package types

import (
	"strings"
	"time"
)

const (
	PixLabBindingStatusActive = "active"
	PixLabCapabilityRead      = "read"
	PixLabCapabilityUpload    = "upload"
	PixLabCapabilityChat      = "chat"
	// PixLabCapabilityDocumentUpdate lets a principal replace a document that
	// somebody else uploaded into the project knowledge base. Upload alone only
	// allows replacing one's own documents, so "may add a file" never implies
	// "may overwrite a colleague's document".
	PixLabCapabilityDocumentUpdate = "document:update"
)

// Workbench document metadata keys.
//
// Ownership and host origin are recorded under neutral names so every host
// platform (PixLab, MemoryLab, future ones) shares one code path. The legacy
// "pixlab_*" keys are still written and still read, because documents uploaded
// before this capability existed only carry those; new writes always add the
// neutral key alongside them.
const (
	WorkbenchMetadataProjectCode            = "workbench_project_code"
	WorkbenchMetadataUploaderUserID         = "workbench_uploader_user_id"
	WorkbenchMetadataSource                 = "workbench_source"
	WorkbenchMetadataOriginalUploaderUserID = "workbench_original_uploader_user_id"
	WorkbenchMetadataFileReplacedAt         = "workbench_file_replaced_at"

	// LegacyPixLabMetadataProjectCode and LegacyPixLabMetadataUploaderUserID
	// are the pre-capability keys. Kept as read/write compatibility aliases.
	LegacyPixLabMetadataProjectCode    = "pixlab_project_code"
	LegacyPixLabMetadataUploaderUserID = "pixlab_uploader_user_id"
)

// WorkbenchDocumentProjectCode returns the host project a document was ingested
// through, preferring the neutral key over the legacy PixLab one.
func WorkbenchDocumentProjectCode(document *Knowledge) string {
	if document == nil {
		return ""
	}
	metadata := document.GetMetadata()
	if code := strings.TrimSpace(metadata[WorkbenchMetadataProjectCode]); code != "" {
		return code
	}
	return strings.TrimSpace(metadata[LegacyPixLabMetadataProjectCode])
}

// WorkbenchDocumentUploaderUserID returns the host principal that uploaded or
// most recently replaced the document.
func WorkbenchDocumentUploaderUserID(document *Knowledge) string {
	if document == nil {
		return ""
	}
	metadata := document.GetMetadata()
	if userID := strings.TrimSpace(metadata[WorkbenchMetadataUploaderUserID]); userID != "" {
		return userID
	}
	return strings.TrimSpace(metadata[LegacyPixLabMetadataUploaderUserID])
}

// CanUpdateDocument reports whether this principal may replace the document's
// source file in place.
//
// It is deliberately stricter than CanUpload: replacing a document removes the
// chunks and vectors other people's answers cite, so upload permission alone
// only covers documents the principal uploaded. Overwriting somebody else's
// document requires the explicit document:update grant from the host.
func (p PixLabPrincipal) CanUpdateDocument(document *Knowledge) bool {
	if document == nil {
		return false
	}
	if !p.HasCapability(PixLabCapabilityUpload) {
		return false
	}
	if document.Type != "file" {
		return false
	}
	if document.ParseStatus == ParseStatusDeleting {
		return false
	}
	if projectCode := WorkbenchDocumentProjectCode(document); projectCode != "" && projectCode != p.ProjectCode {
		return false
	}
	if p.HasCapability(PixLabCapabilityDocumentUpdate) {
		return true
	}
	uploader := WorkbenchDocumentUploaderUserID(document)
	return uploader != "" && uploader == p.UserID
}

// PixLabProjectBinding maps one PixLab project to a server-controlled WeKnora scope.
// Browser requests never choose these IDs.
type PixLabProjectBinding struct {
	ProjectCode     string    `json:"project_code"      gorm:"type:varchar(64);primaryKey"`
	ProjectName     string    `json:"project_name"      gorm:"type:varchar(255);not null;default:''"`
	TenantID        uint64    `json:"tenant_id"         gorm:"not null;index:idx_pixlab_project_bindings_tenant"`
	KnowledgeBaseID string    `json:"knowledge_base_id" gorm:"type:varchar(64);not null;uniqueIndex"`
	AgentID         string    `json:"agent_id"          gorm:"type:varchar(64);not null"`
	Status          string    `json:"status"            gorm:"type:varchar(24);not null;index:idx_pixlab_project_bindings_status"`
	Revision        int       `json:"revision"          gorm:"not null;default:1"`
	CreatedAt       time.Time `json:"created_at"`
	UpdatedAt       time.Time `json:"updated_at"`
}

func (PixLabProjectBinding) TableName() string { return "pixlab_project_bindings" }

// PixLabPrincipal is the authorization snapshot issued and continuously
// revalidated by PixLab. It deliberately contains no WeKnora resource IDs.
type PixLabPrincipal struct {
	UserID            string   `json:"user_id"`
	UID               string   `json:"uid,omitempty"`
	DisplayName       string   `json:"display_name,omitempty"`
	ProjectCode       string   `json:"project_code"`
	ProjectName       string   `json:"project_name,omitempty"`
	PixLabSessionID   string   `json:"pixlab_session_id"`
	PermissionVersion int      `json:"permission_version"`
	BindingRevision   int      `json:"binding_revision"`
	Capabilities      []string `json:"capabilities"`
}

func (p PixLabPrincipal) HasCapability(capability string) bool {
	for _, current := range p.Capabilities {
		if current == capability {
			return true
		}
	}
	return false
}

// PixLabWorkbenchSession is stored only in Redis. The cookie contains a random
// lookup token and the browser receives a separate CSRF token.
type PixLabWorkbenchSession struct {
	Principal PixLabPrincipal `json:"principal"`
	CSRFHash  string          `json:"csrf_hash"`
	CreatedAt time.Time       `json:"created_at"`
}
