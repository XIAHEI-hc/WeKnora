package types

import (
	"context"
	"time"
)

// PixLab public-source binding status values, persisted in
// pixlab_public_source_bindings.status.
//
// Contract: G1 §3 / §5. The row is created in "provisioning" state so a
// concurrent retry reuses the same physical knowledge base instead of
// creating a second one; the http surface only accepts "active" rows as the
// mapped source.
const (
	PixLabPublicSourceStatusProvisioning = "provisioning"
	PixLabPublicSourceStatusActive       = "active"
	PixLabPublicSourceStatusFailed       = "failed"
	PixLabPublicSourceStatusArchived     = "archived"
)

// PixLab public-source share state values, persisted in
// pixlab_public_source_bindings.share_state.
const (
	// PixLabShareStateSameTenant means the physical knowledge base lives in
	// the consuming project's tenant; no organization share is needed.
	PixLabShareStateSameTenant = "same_tenant"
	// PixLabShareStateShared means the physical knowledge base lives in the
	// public-source tenant and was shared to the consumer tenant through an
	// organization with viewer permission.
	PixLabShareStateShared = "shared"
	// PixLabShareStateUnshared means a cross-tenant binding exists but the
	// organization share is missing (for example a retry after a partial
	// failure). Scope resolution treats it as unavailable.
	PixLabShareStateUnshared = "unshared"
	// PixLabShareStateFailed marks a share attempt that failed.
	PixLabShareStateFailed = "failed"
)

// PixLabPublicSourceBinding maps one PixLab logical public source
// (`pub_<12 hex>`) to the physical WeKnora knowledge base holding its
// documents, and records the cross-tenant organization share that makes the
// knowledge base readable from the consuming project tenant.
//
// Contract: G1 §3. The table is read by the scope resolver (wk-core reads it
// through the workbench repository) and written only by the internal
// provisioning backchannel (this fork's pk-prov scope).
type PixLabPublicSourceBinding struct {
	SourceRef      string `json:"source_ref"      gorm:"column:source_ref;type:varchar(64);primaryKey"`
	Host           string `json:"host"            gorm:"column:host;type:varchar(32);not null"`
	OrganizationID string `json:"organization_id" gorm:"column:organization_id;type:varchar(64);not null"`
	Label          string `json:"label"           gorm:"column:label;type:varchar(255);not null;default:''"`
	TenantID       uint64 `json:"tenant_id"       gorm:"column:tenant_id;not null"`
	// KnowledgeBaseID is the physical WeKnora knowledge base. It is unique
	// across the table so two source refs can never map to the same library.
	KnowledgeBaseID string `json:"knowledge_base_id" gorm:"column:knowledge_base_id;type:varchar(64);not null;uniqueIndex"`
	// ShareState is same_tenant | shared | unshared | failed.
	ShareState string `json:"share_state" gorm:"column:share_state;type:varchar(24);not null;default:'same_tenant'"`
	// ShareOrganizationID is the organization used for a cross-tenant share;
	// empty in same-tenant mode.
	ShareOrganizationID string    `json:"share_organization_id" gorm:"column:share_organization_id;type:varchar(36)"`
	OperationID         string    `json:"operation_id"          gorm:"column:operation_id;type:varchar(128);not null;default:''"`
	Status              string    `json:"status"                gorm:"column:status;type:varchar(16);not null;default:'active'"`
	Revision            int       `json:"revision"              gorm:"column:revision;not null;default:1"`
	CreatedAt           time.Time `json:"created_at"`
	UpdatedAt           time.Time `json:"updated_at"`
}

// TableName pins the contract table name.
func (PixLabPublicSourceBinding) TableName() string { return "pixlab_public_source_bindings" }

// PixLabPublicSourceRepository is the storage surface the provisioning service
// needs. It lives here (rather than internal/types/interfaces) because the
// fork's public-source files own it and wk-core's workbench repository
// interface must not grow fork-provisioning methods.
type PixLabPublicSourceRepository interface {
	// Project bindings: one row per host project, created before the physical
	// knowledge base so a concurrent retry converges on the same base.
	GetProjectBinding(ctx context.Context, projectCode string) (*PixLabProjectBinding, error)
	CreateProjectBinding(ctx context.Context, binding *PixLabProjectBinding) error
	UpdateProjectBindingStatus(ctx context.Context, projectCode, status string, revision int) error

	// Public-source bindings: one row per source_ref.
	GetPublicSourceBinding(ctx context.Context, sourceRef string) (*PixLabPublicSourceBinding, error)
	CreatePublicSourceBinding(ctx context.Context, binding *PixLabPublicSourceBinding) error
	UpdatePublicSourceBinding(ctx context.Context, binding *PixLabPublicSourceBinding) error
}

// PixLabProjectSpaceProvisionRequest is the POST
// /api/v1/pixlab-workbench/internal/project-spaces body (G1 §5).
type PixLabProjectSpaceProvisionRequest struct {
	OperationID string `json:"operation_id"`
	ProjectCode string `json:"project_code"`
	ProjectName string `json:"project_name"`
	Host        string `json:"host"`
	// ConsumerTenantID is informational; the private KB always lives in
	// PIXLAB_DEFAULT_TENANT_ID.
	ConsumerTenantID uint64 `json:"consumer_tenant_id,omitempty"`
}

// PixLabProjectSpaceProvisionResponse is the project-spaces response body.
type PixLabProjectSpaceProvisionResponse struct {
	ProjectCode     string `json:"project_code"`
	TenantID        uint64 `json:"tenant_id"`
	KnowledgeBaseID string `json:"knowledge_base_id"`
	AgentID         string `json:"agent_id"`
	BindingRevision int    `json:"binding_revision"`
	Status          string `json:"status"`
	Idempotent      bool   `json:"idempotent"`
}

// PixLabPublicSourceProvisionRequest is the POST
// /api/v1/pixlab-workbench/internal/public-sources body (G1 §5).
type PixLabPublicSourceProvisionRequest struct {
	OperationID      string `json:"operation_id"`
	SourceRef        string `json:"source_ref"`
	Host             string `json:"host"`
	OrganizationID   string `json:"organization_id"`
	Label            string `json:"label"`
	ConsumerTenantID uint64 `json:"consumer_tenant_id"`
}

// PixLabPublicSourceProvisionResponse is the public-sources response body.
type PixLabPublicSourceProvisionResponse struct {
	SourceRef           string `json:"source_ref"`
	TenantID            uint64 `json:"tenant_id"`
	KnowledgeBaseID     string `json:"knowledge_base_id"`
	ShareState          string `json:"share_state"`
	ShareOrganizationID string `json:"share_organization_id"`
	Revision            int    `json:"revision"`
	Idempotent          bool   `json:"idempotent"`
}

// PixLabDocumentCounts is the document rollup in the internal summary.
type PixLabDocumentCounts struct {
	Total  int64 `json:"total"`
	Ready  int64 `json:"ready"`
	Failed int64 `json:"failed"`
}

// PixLabPublicSourceSummaryResponse is the GET
// .../internal/public-sources/{source_ref}/summary body.
type PixLabPublicSourceSummaryResponse struct {
	SourceRef string               `json:"source_ref"`
	KBID      string               `json:"kb_id"`
	TenantID  uint64               `json:"tenant_id"`
	Documents PixLabDocumentCounts `json:"documents"`
	Status    string               `json:"status"`
}

// PixLabPublicSourceDocument is one document row returned by the internal
// document-list endpoint (and proxied by PixLab for its own document list).
type PixLabPublicSourceDocument struct {
	DocumentID  string    `json:"document_id"`
	Title       string    `json:"title"`
	FileName    string    `json:"file_name"`
	FileType    string    `json:"file_type"`
	FileSize    int64     `json:"file_size"`
	ParseStatus string    `json:"parse_status"`
	UpdatedAt   time.Time `json:"updated_at"`
}

// PixLabPublicSourceDocumentList is the GET .../documents body.
type PixLabPublicSourceDocumentList struct {
	Documents []PixLabPublicSourceDocument `json:"documents"`
	Total     int64                        `json:"total"`
	Page      int                          `json:"page"`
	PageSize  int                          `json:"page_size"`
}

// PixLabPublicSourceUploadResponse is the POST .../documents body.
type PixLabPublicSourceUploadResponse struct {
	DocumentID  string `json:"document_id"`
	ParseStatus string `json:"parse_status"`
}

// PixLabPublicSourceReplaceResponse is the POST
// .../documents/{id}/replace-file body. It mirrors the shared
// DocumentReplaceService result.
type PixLabPublicSourceReplaceResponse struct {
	Changed          bool                       `json:"changed"`
	PreviousFileHash string                     `json:"previous_file_hash"`
	Document         PixLabPublicSourceDocument `json:"document"`
}

// PixLabPublicSourceDocumentStatusResponse is the GET
// .../documents/{id}/status body. Version is a monotonically increasing
// millisecond timestamp derived from the stored document's updated_at, so a
// host can poll for changes without WeKnora exposing internal revision
// columns.
type PixLabPublicSourceDocumentStatusResponse struct {
	ParseStatus string    `json:"parse_status"`
	Version     int64     `json:"version"`
	UpdatedAt   time.Time `json:"updated_at"`
}
