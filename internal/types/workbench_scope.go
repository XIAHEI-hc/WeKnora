package types

import (
	"context"
	"database/sql/driver"
	"encoding/json"
	"strings"
	"time"
)

// Workbench coverage / status values returned to the host UI (G1 §6.1).
const (
	// WorkbenchCoverageReady means every source in scope is usable.
	WorkbenchCoverageReady = "ready"
	// WorkbenchCoveragePartial means the private source is usable but at least
	// one public source is not; retrieval continues with what is available.
	WorkbenchCoveragePartial = "partial"
	// WorkbenchCoverageUnconfigured means the private binding is unusable, so
	// the project has no knowledge scope to answer from.
	WorkbenchCoverageUnconfigured = "unconfigured"

	// WorkbenchSourceStatusActive marks a usable source.
	WorkbenchSourceStatusActive = "active"
	// WorkbenchSourceStatusUnavailable marks a mapped-but-unusable source.
	WorkbenchSourceStatusUnavailable = "unavailable"
)

// Failed-source reasons (G1 §6.1 / §7.3). They are stable wire values.
const (
	WorkbenchFailedReasonBindingUnavailable = "binding_unavailable"
	WorkbenchFailedReasonMappingMissing     = "mapping_missing"
	WorkbenchFailedReasonMappingMismatch    = "mapping_mismatch"
	WorkbenchFailedReasonArchived           = "archived"
	WorkbenchFailedReasonKBMissing          = "kb_missing"
	WorkbenchFailedReasonNotShared          = "not_shared"
	WorkbenchFailedReasonProvisioning       = "provisioning"
)

// WorkbenchSource is one knowledge source visible in a project's scope: the
// project's own private knowledge base (PROJECT) or a public source granted to
// the project (PUBLIC). Only the server decides which sources exist.
type WorkbenchSource struct {
	Ref             string
	Kind            string
	Label           string
	KnowledgeBaseID string
	TenantID        uint64
	Writable        bool
	DocumentCount   int64
	Status          string
}

// FailedSource is a source that should have been in scope but is not usable.
// Its label is safe to show; it never carries a physical ID of a foreign
// tenant's resource.
type FailedSource struct {
	Ref    string `json:"ref"`
	Label  string `json:"label"`
	Reason string `json:"reason"`
}

// WorkbenchScope is the immutable answer to "what may this project read right
// now", resolved once per request from the PixLab principal and the local
// binding tables (G1 §7). Every retrieval, citation, preview and history read
// must be bounded by AllowedKBSet().
type WorkbenchScope struct {
	ProjectCode   string
	ScopeRevision int
	Features      []string

	PrivateKBID     string
	PrivateTenantID uint64
	// Ready reports whether the private knowledge base resolved to a live
	// knowledge base in the bound tenant. Coverage is unconfigured otherwise.
	Ready bool

	Sources []WorkbenchSource
	// PublicRefs are the granted public source refs that resolved and are
	// usable, in host order.
	PublicRefs []string

	FailedSources []FailedSource
}

// PublicProjectKnowledgeEnabled reports whether the negotiated feature that
// turns on PROJECT + PUBLIC joint retrieval is present.
func (s *WorkbenchScope) PublicProjectKnowledgeEnabled() bool {
	if s == nil {
		return false
	}
	for _, feature := range s.Features {
		if feature == PixLabFeaturePublicProjectKnowledge {
			return true
		}
	}
	return false
}

// AllowedKBSet is the upper bound of every knowledge read for this request.
// Reading code must intersect with it; an empty set means no retrieval at all.
func (s *WorkbenchScope) AllowedKBSet() map[string]struct{} {
	allowed := make(map[string]struct{}, len(s.Sources))
	for _, source := range s.Sources {
		if source.KnowledgeBaseID != "" {
			allowed[source.KnowledgeBaseID] = struct{}{}
		}
	}
	return allowed
}

// AllowedKnowledgeBaseIDs returns the usable knowledge base IDs in display
// order: the project's private source first, then public sources.
func (s *WorkbenchScope) AllowedKnowledgeBaseIDs() []string {
	if s == nil {
		return nil
	}
	ids := make([]string, 0, len(s.Sources))
	for _, source := range s.Sources {
		if source.KnowledgeBaseID != "" {
			ids = append(ids, source.KnowledgeBaseID)
		}
	}
	return ids
}

// SourceByKnowledgeBaseID resolves a citation's knowledge base back to its
// scope source so the UI can label it. It also tells whether the base is in
// scope at all.
func (s *WorkbenchScope) SourceByKnowledgeBaseID(kbID string) (WorkbenchSource, bool) {
	if s == nil {
		return WorkbenchSource{}, false
	}
	for _, source := range s.Sources {
		if source.KnowledgeBaseID == kbID {
			return source, true
		}
	}
	return WorkbenchSource{}, false
}

// SourceByRef resolves a source by its logical ref (PROJECT refs are the
// knowledge base id, PUBLIC refs are the host's source_ref).
func (s *WorkbenchScope) SourceByRef(ref string) (WorkbenchSource, bool) {
	if s == nil {
		return WorkbenchSource{}, false
	}
	for _, source := range s.Sources {
		if source.Ref == ref {
			return source, true
		}
	}
	return WorkbenchSource{}, false
}

// AllowsPublicRef reports whether the public ref is part of the current scope.
func (s *WorkbenchScope) AllowsPublicRef(ref string) bool {
	if s == nil {
		return false
	}
	for _, current := range s.PublicRefs {
		if current == ref {
			return true
		}
	}
	return false
}

// CoverageStatus maps the scope to the G1 §6.1 coverage status.
func (s *WorkbenchScope) CoverageStatus() string {
	if s == nil || !s.Ready {
		return WorkbenchCoverageUnconfigured
	}
	if len(s.FailedSources) > 0 {
		return WorkbenchCoveragePartial
	}
	return WorkbenchCoverageReady
}

// HasFeature reports whether a negotiated feature is present.
func (s *WorkbenchScope) HasFeature(feature string) bool {
	if s == nil {
		return false
	}
	for _, current := range s.Features {
		if current == feature {
			return true
		}
	}
	return false
}

// AnswerSourceDependency is one (kind, source_ref, knowledge_base_id,
// document_id, chunk_id) tuple an answer actually depended on (G1 §3 / §6.2).
type AnswerSourceDependency struct {
	Kind            string `json:"kind"`
	SourceRef       string `json:"source_ref"`
	KnowledgeBaseID string `json:"knowledge_base_id"`
	DocumentID      string `json:"document_id"`
	ChunkID         string `json:"chunk_id"`
}

// AnswerSourceDependencies serializes to the dependencies_json column.
type AnswerSourceDependencies []AnswerSourceDependency

// Value implements driver.Valuer.
func (d AnswerSourceDependencies) Value() (driver.Value, error) {
	if d == nil {
		return "[]", nil
	}
	return json.Marshal(d)
}

// Scan implements sql.Scanner.
func (d *AnswerSourceDependencies) Scan(value interface{}) error {
	if value == nil {
		*d = nil
		return nil
	}
	bytes, ok := value.([]byte)
	if !ok {
		if text, isString := value.(string); isString {
			bytes = []byte(text)
		} else {
			return nil
		}
	}
	return json.Unmarshal(bytes, d)
}

// FailedSources serializes to the failed_sources_json column.
type FailedSources []FailedSource

// Value implements driver.Valuer.
func (f FailedSources) Value() (driver.Value, error) {
	if f == nil {
		return "[]", nil
	}
	return json.Marshal(f)
}

// Scan implements sql.Scanner.
func (f *FailedSources) Scan(value interface{}) error {
	if value == nil {
		*f = nil
		return nil
	}
	bytes, ok := value.([]byte)
	if !ok {
		if text, isString := value.(string); isString {
			bytes = []byte(text)
		} else {
			return nil
		}
	}
	return json.Unmarshal(bytes, f)
}

// AnswerSourceLineage is the durable record of what one answer depended on and
// under which project scope it was produced. It is the authority for history
// reauthorization: without it a message is treated conservatively (G1 §6.3).
type AnswerSourceLineage struct {
	ID               string                   `json:"id"              gorm:"column:id;type:varchar(36);primaryKey"`
	Host             string                   `json:"host"            gorm:"column:host;type:varchar(32);not null"`
	OrganizationID   string                   `json:"organization_id" gorm:"column:organization_id;type:varchar(64);not null"`
	ProjectCode      string                   `json:"project_code"    gorm:"column:project_code;type:varchar(64);not null"`
	TenantID         uint64                   `json:"tenant_id"       gorm:"column:tenant_id;not null"`
	SessionID        string                   `json:"session_id"      gorm:"column:session_id;type:varchar(36);not null;index:ix_answer_source_lineage_session"`
	MessageID        string                   `json:"message_id"      gorm:"column:message_id;type:varchar(36);not null;uniqueIndex:uq_answer_source_lineage_message"`
	UserID           string                   `json:"user_id"         gorm:"column:user_id;type:varchar(255);not null"`
	ScopeRevision    int                      `json:"scope_revision"  gorm:"column:scope_revision;not null"`
	SourceKinds      string                   `json:"source_kinds"    gorm:"column:source_kinds;type:varchar(32);not null;default:''"`
	PublicSourceRefs StringArray              `json:"public_source_refs" gorm:"column:public_source_refs_json;type:text;not null;default:'[]'"`
	Dependencies     AnswerSourceDependencies `json:"dependencies" gorm:"column:dependencies_json;type:text;not null;default:'[]'"`
	FailedSources    FailedSources            `json:"failed_sources" gorm:"column:failed_sources_json;type:text;not null;default:'[]'"`
	CreatedAt        time.Time                `json:"created_at"`
}

// TableName pins the frozen contract table name (G1 §3).
func (AnswerSourceLineage) TableName() string { return "answer_source_lineage" }

// Kinds returns the distinct source kinds of the answer's dependencies.
func (l *AnswerSourceLineage) Kinds() []string {
	seen := make(map[string]struct{}, 2)
	kinds := make([]string, 0, 2)
	for _, kind := range strings.Split(l.SourceKinds, ",") {
		kind = strings.TrimSpace(kind)
		if kind == "" {
			continue
		}
		if _, duplicate := seen[kind]; duplicate {
			continue
		}
		seen[kind] = struct{}{}
		kinds = append(kinds, kind)
	}
	return kinds
}

// SetKinds stores the distinct dependency kinds in the comma-separated column.
func (l *AnswerSourceLineage) SetKinds(kinds []string) {
	seen := make(map[string]struct{}, len(kinds))
	unique := make([]string, 0, len(kinds))
	for _, kind := range kinds {
		if kind == "" {
			continue
		}
		if _, duplicate := seen[kind]; duplicate {
			continue
		}
		seen[kind] = struct{}{}
		unique = append(unique, kind)
	}
	l.SourceKinds = strings.Join(unique, ",")
}

// RedactedHistoryMarker replaces a redacted answer's text in the model's
// history context. The model must know the turn happened but must not see the
// withdrawn content (G1 §6.2).
const RedactedHistoryMarker = "历史内容已因权限变更收起"

// AnswerCompletionHook is invoked once the host-bridge turn's assistant
// message is persisted and final. Host adapters use it to record answer source
// lineage; the callback must not fail the turn when it fails.
type AnswerCompletionHook func(ctx context.Context, message *Message) error

// WithAnswerCompletionHook attaches a turn-completion callback to ctx.
func WithAnswerCompletionHook(ctx context.Context, hook AnswerCompletionHook) context.Context {
	if hook == nil {
		return ctx
	}
	return context.WithValue(ctx, WorkbenchAnswerCompletionHookContextKey, hook)
}

// AnswerCompletionHookFromContext returns the attached completion callback, or
// nil when the request is not a host-bridge turn.
func AnswerCompletionHookFromContext(ctx context.Context) AnswerCompletionHook {
	if ctx == nil {
		return nil
	}
	hook, _ := ctx.Value(WorkbenchAnswerCompletionHookContextKey).(AnswerCompletionHook)
	return hook
}

// WithExcludedHistoryMessageIDs marks assistant messages whose content must be
// replaced by RedactedHistoryMarker when the next turn loads conversation
// history. The restriction is carried on the context because the history
// loader sits in a different package than the QA request plumbing.
func WithExcludedHistoryMessageIDs(ctx context.Context, ids []string) context.Context {
	if len(ids) == 0 {
		return ctx
	}
	excluded := make(map[string]struct{}, len(ids))
	for _, id := range ids {
		if id = strings.TrimSpace(id); id != "" {
			excluded[id] = struct{}{}
		}
	}
	if len(excluded) == 0 {
		return ctx
	}
	return context.WithValue(ctx, WorkbenchExcludedHistoryContextKey, excluded)
}

// ExcludedHistoryMessageIDsFromContext returns the redacted-message id set.
func ExcludedHistoryMessageIDsFromContext(ctx context.Context) map[string]struct{} {
	if ctx == nil {
		return nil
	}
	excluded, _ := ctx.Value(WorkbenchExcludedHistoryContextKey).(map[string]struct{})
	return excluded
}

// IsHistoryMessageExcluded reports whether a stored message must be neutralized
// when replayed into the model's history.
func IsHistoryMessageExcluded(ctx context.Context, messageID string) bool {
	if messageID == "" {
		return false
	}
	_, excluded := ExcludedHistoryMessageIDsFromContext(ctx)[messageID]
	return excluded
}

// LineageRedacted reports whether a recorded answer must be collapsed because
// a source it depends on is no longer readable under this scope (G1 §6.3
// step 2). A dependency with an unknown kind is treated conservatively: it is
// only kept when it points at the project's own private knowledge base.
func (s *WorkbenchScope) LineageRedacted(lineage *AnswerSourceLineage) bool {
	if s == nil || lineage == nil {
		return false
	}
	for _, dependency := range lineage.Dependencies {
		switch dependency.Kind {
		case PixLabSourceKindPublic:
			if !s.AllowsPublicRef(dependency.SourceRef) {
				return true
			}
		case PixLabSourceKindProject:
			if dependency.KnowledgeBaseID != s.PrivateKBID {
				return true
			}
		default:
			if dependency.KnowledgeBaseID != s.PrivateKBID {
				return true
			}
		}
	}
	return false
}

// LegacyMessageVisible reports whether a message that predates lineage
// recording may still be shown: only when every reference belongs to the
// project's own private knowledge base. Anything else is collapsed (G1 §6.3).
func (s *WorkbenchScope) LegacyMessageVisible(message *Message) bool {
	if s == nil || message == nil {
		return false
	}
	for _, reference := range message.KnowledgeReferences {
		if reference == nil {
			continue
		}
		if reference.KnowledgeBaseID != s.PrivateKBID {
			return false
		}
	}
	return true
}
