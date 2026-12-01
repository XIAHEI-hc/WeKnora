package types

import (
	"encoding/json"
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

	// PixLabFeaturePublicProjectKnowledge is the capability-negotiation feature
	// that opts a project into PROJECT + PUBLIC joint retrieval. Without it the
	// workbench keeps the legacy single-private-KB behaviour even if the host
	// sends public sources (G1 §1 / §7.1).
	PixLabFeaturePublicProjectKnowledge = "public_project_knowledge"

	// Workbench source kinds. They label scope sources, citations and lineage
	// dependencies; the wire values are frozen by G1 §6.
	PixLabSourceKindProject = "PROJECT"
	PixLabSourceKindPublic  = "PUBLIC"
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

// PixLabPublicSourceRef is one public source the host currently grants to the
// project, as reported by the principal-validate response (G1 §4.4). WeKnora
// re-reads the physical binding server-side; the ref is the only identifier the
// browser and the host ever share.
type PixLabPublicSourceRef struct {
	SourceRef string `json:"source_ref"`
	Label     string `json:"label,omitempty"`
	Revision  int    `json:"revision,omitempty"`
}

// PixLabUnavailablePublicSource is a source the project still holds a grant for
// but that the host itself cannot offer right now (archived, failed
// provisioning, still provisioning, mapping missing). It is reported separately
// from PublicSourceRefs so an older WeKnora build that predates this field keeps
// its exact previous behavior: it never tries to read a source it was not
// offered, and no unavailable source can enter retrieval.
type PixLabUnavailablePublicSource struct {
	SourceRef string `json:"source_ref"`
	Label     string `json:"label,omitempty"`
	Reason    string `json:"reason,omitempty"`
}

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

	// Knowledge-space capability negotiation (G1 §1, §4.4). ScopeRevision is
	// the host's project scope version; PublicSourceRefs are the public source
	// refs currently granted to the project; Features is the negotiated
	// feature list. OrganizationID and Host identify the public-source
	// namespace. A host that predates this capability simply omits them.
	ScopeRevision    int      `json:"scope_revision,omitempty"`
	PublicSourceRefs []string `json:"public_sources,omitempty"`
	Features         []string `json:"features,omitempty"`
	OrganizationID   string   `json:"organization_id,omitempty"`
	Host             string   `json:"host,omitempty"`
	// UnavailablePublicSources lists granted sources the host cannot offer, so
	// the workbench can answer from what is readable and still report the real
	// available range (partial coverage, G1 §6.1).
	UnavailablePublicSources []PixLabUnavailablePublicSource `json:"unavailable_public_sources,omitempty"`
}

// UnmarshalJSON accepts both shapes hosts use for public_sources: the frozen
// object form `[{source_ref,label,revision}]` (G1 §4.4) and the plain string
// form. Rejecting the object form would make every scope-aware principal fail
// to decode, which is worse than tolerating an extra shape.
func (p *PixLabPrincipal) UnmarshalJSON(data []byte) error {
	type alias PixLabPrincipal
	decoded := struct {
		*alias
		PublicSources            json.RawMessage `json:"public_sources"`
		UnavailablePublicSources json.RawMessage `json:"unavailable_public_sources"`
	}{alias: (*alias)(p)}
	if err := json.Unmarshal(data, &decoded); err != nil {
		return err
	}
	p.PublicSourceRefs = decodePixLabPublicSourceRefs(decoded.PublicSources)
	p.UnavailablePublicSources = decodePixLabUnavailablePublicSources(decoded.UnavailablePublicSources)
	return nil
}

// decodePixLabUnavailablePublicSources decodes the additive
// unavailable_public_sources list. Unknown or malformed entries are dropped:
// they can only widen the reported failure range, never the readable scope.
func decodePixLabUnavailablePublicSources(
	raw json.RawMessage,
) []PixLabUnavailablePublicSource {
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	var entries []PixLabUnavailablePublicSource
	if err := json.Unmarshal(raw, &entries); err != nil {
		return nil
	}
	out := make([]PixLabUnavailablePublicSource, 0, len(entries))
	for _, entry := range entries {
		entry.SourceRef = strings.TrimSpace(entry.SourceRef)
		entry.Reason = strings.TrimSpace(entry.Reason)
		if entry.SourceRef == "" {
			continue
		}
		out = append(out, entry)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// decodePixLabPublicSourceRefs extracts source refs from either the object or
// the string encoding. Malformed payloads yield no refs rather than an error:
// the principal itself (identity and capabilities) is still usable.
func decodePixLabPublicSourceRefs(raw json.RawMessage) []string {
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	var refs []string
	if err := json.Unmarshal(raw, &refs); err == nil {
		return normalizePixLabSourceRefs(refs)
	}
	var objects []PixLabPublicSourceRef
	if err := json.Unmarshal(raw, &objects); err == nil {
		refs = make([]string, 0, len(objects))
		for _, object := range objects {
			refs = append(refs, object.SourceRef)
		}
		return normalizePixLabSourceRefs(refs)
	}
	return nil
}

func normalizePixLabSourceRefs(refs []string) []string {
	out := make([]string, 0, len(refs))
	for _, ref := range refs {
		if ref = strings.TrimSpace(ref); ref != "" {
			out = append(out, ref)
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func (p PixLabPrincipal) HasCapability(capability string) bool {
	for _, current := range p.Capabilities {
		if current == capability {
			return true
		}
	}
	return false
}

// HasFeature reports whether the host negotiated a knowledge-space feature.
func (p PixLabPrincipal) HasFeature(feature string) bool {
	for _, current := range p.Features {
		if current == feature {
			return true
		}
	}
	return false
}

// SupportsPublicProjectKnowledge is the capability gate for joint retrieval.
func (p PixLabPrincipal) SupportsPublicProjectKnowledge() bool {
	return p.HasFeature(PixLabFeaturePublicProjectKnowledge)
}

// PixLabWorkbenchSession is stored only in Redis. The cookie contains a random
// lookup token and the browser receives a separate CSRF token.
type PixLabWorkbenchSession struct {
	Principal PixLabPrincipal `json:"principal"`
	CSRFHash  string          `json:"csrf_hash"`
	CreatedAt time.Time       `json:"created_at"`
}
