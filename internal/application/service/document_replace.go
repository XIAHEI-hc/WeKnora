package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"mime/multipart"
	"sort"
	"strings"
	"sync"
	"time"

	werrors "github.com/Tencent/WeKnora/internal/errors"
	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/redis/go-redis/v9"
)

// DocumentReplaceService is the single in-place document update path shared by
// the open WeKnora knowledge API and the restricted embedding workbench API.
//
// It exists so the two HTTP surfaces never grow their own replacement logic:
// both call Replace, which wraps the upstream knowledgeService.ReplaceKnowledgeFile
// (file swap, task dequeue, chunk/vector/graph cleanup, reparse enqueue) and adds
// only the cross-cutting concerns the embedding extension needs:
//
//   - one in-flight replacement per document, so two concurrent update requests
//     cannot interleave their file swaps and reparses;
//   - an optional expected-file-hash precondition, so a client that read the
//     document before choosing a file is told when someone replaced it first
//     instead of silently overwriting their change;
//   - an update audit record carrying the host platform, project, actor and both
//     file hashes — the upstream audit row only says "knowledge.updated".
//
// Everything that has to do with parsing, chunk/vector cleanup, summary/Wiki/graph
// rebuild and stale-task invalidation stays inside the upstream method.
type DocumentReplaceService struct {
	knowledge interfaces.KnowledgeService
	redis     *redis.Client
	audit     interfaces.AuditLogService
	locks     documentReplaceLocalLocks
}

// DocumentReplaceActor describes who asked for the replacement, for the audit
// trail. The zero value means "an ordinary WeKnora caller": the actor is then
// resolved from the request context by the audit service itself.
type DocumentReplaceActor struct {
	// Source is the host platform id, e.g. "pixlab" or "memorylab". Empty for
	// the native WeKnora API.
	Source string
	// ProjectCode is the host project the request came through.
	ProjectCode string
	// HostUserID is the platform-native user id (unnamespaced).
	HostUserID string
	// WorkbenchUserID is the namespaced WeKnora user id, e.g. "pixlab:<uuid>".
	WorkbenchUserID string
	// Capability is the grant that authorized an update of somebody else's
	// document, empty when the actor is the document's own uploader.
	Capability string
}

// DocumentReplaceRequest is one in-place update request.
type DocumentReplaceRequest struct {
	KnowledgeID    string
	File           *multipart.FileHeader
	CustomFileName string
	// Metadata entries are merged into the stored metadata, never replacing it.
	Metadata map[string]string
	// ExpectedFileHash, when set, must match the document's current file hash.
	// Callers pass the hash they saw when the user picked the replacement file.
	ExpectedFileHash string
	// TreatUnchangedAsSuccess turns "the uploaded content is byte-identical to
	// the stored file" into a successful no-op instead of a duplicate-file
	// error. The workbench uses it so retrying an update is idempotent.
	TreatUnchangedAsSuccess bool
	Actor                   DocumentReplaceActor
	// Origin identifies the HTTP surface ("workbench" / "api") for the audit row.
	Origin string
}

// DocumentReplaceResult reports what happened to the caller.
type DocumentReplaceResult struct {
	Knowledge *types.Knowledge
	// Changed is false when the stored content was already identical; no
	// reparse was queued and the row keeps its existing parse state.
	Changed bool
	// PreviousFileHash / PreviousFileSize describe what was replaced. They are
	// zero when Changed is false.
	PreviousFileHash string
	PreviousFileSize int64
}

// ErrDocumentReplaceInProgress means another replacement of the same document
// is running. It is retryable once that attempt settles.
var ErrDocumentReplaceInProgress = errors.New("another update of this document is in progress")

// ErrDocumentReplacePrecondition means the caller's expected file hash no
// longer matches the stored document.
var ErrDocumentReplacePrecondition = errors.New("the document was changed by another update")

// DocumentReplacePreconditionError carries both hashes so the client can tell
// the user which document moved underneath them and refresh.
type DocumentReplacePreconditionError struct {
	Expected string
	Current  string
}

func (e *DocumentReplacePreconditionError) Error() string {
	return fmt.Sprintf("%s (expected file hash %s, stored file hash %s)",
		ErrDocumentReplacePrecondition, e.Expected, e.Current)
}

func (e *DocumentReplacePreconditionError) Unwrap() error { return ErrDocumentReplacePrecondition }

const (
	documentReplaceLockTTL     = 90 * time.Second
	documentReplaceLockPrefix  = "weknora:document-replace:"
	documentReplaceAuditTarget = "knowledge"
	documentReplaceScopeKB     = "knowledge_base"
)

// NewDocumentReplaceService builds the shared replacement service. redisClient
// and audit are optional: without Redis the service still serializes updates per
// process, and without an audit service it still performs the replacement, so a
// partially configured deployment degrades rather than breaks.
func NewDocumentReplaceService(
	knowledge interfaces.KnowledgeService,
	redisClient *redis.Client,
	audit interfaces.AuditLogService,
) *DocumentReplaceService {
	return &DocumentReplaceService{
		knowledge: knowledge,
		redis:     redisClient,
		audit:     audit,
		locks:     documentReplaceLocalLocks{held: map[string]struct{}{}},
	}
}

// Replace swaps the source file of an existing document in place.
func (s *DocumentReplaceService) Replace(
	ctx context.Context, request DocumentReplaceRequest,
) (*DocumentReplaceResult, error) {
	if s == nil || s.knowledge == nil {
		return nil, errors.New("document replacement is unavailable")
	}
	if request.File == nil {
		return nil, errors.New("file is required")
	}
	knowledgeID := strings.TrimSpace(request.KnowledgeID)
	if knowledgeID == "" {
		return nil, errors.New("knowledge id is required")
	}

	release, err := s.acquire(ctx, knowledgeID)
	if err != nil {
		return nil, err
	}
	defer release()

	previous, err := s.knowledge.GetKnowledgeByID(ctx, knowledgeID)
	if err != nil {
		return nil, err
	}
	if previous == nil {
		return nil, werrors.NewNotFoundError("知识不存在")
	}
	if request.ExpectedFileHash != "" && !strings.EqualFold(request.ExpectedFileHash, previous.FileHash) {
		return nil, &DocumentReplacePreconditionError{
			Expected: request.ExpectedFileHash, Current: previous.FileHash,
		}
	}

	replaced, err := s.knowledge.ReplaceKnowledgeFile(
		ctx, knowledgeID, request.File, request.CustomFileName, request.Metadata,
	)
	if err != nil {
		var duplicate *types.DuplicateKnowledgeError
		if errors.As(err, &duplicate) && request.TreatUnchangedAsSuccess {
			existing := duplicate.Knowledge
			if existing == nil {
				existing = previous
			}
			s.record(ctx, request, previous, existing, types.AuditOutcomeSuccess, false, nil)
			return &DocumentReplaceResult{Knowledge: existing, Changed: false}, nil
		}
		s.record(ctx, request, previous, nil, types.AuditOutcomeFailed, false, err)
		return nil, err
	}
	if replaced == nil {
		replaced = previous
	}
	changed := previous.FilePath != replaced.FilePath || !strings.EqualFold(previous.FileHash, replaced.FileHash)
	s.record(ctx, request, previous, replaced, types.AuditOutcomeAccepted, changed, nil)
	return &DocumentReplaceResult{
		Knowledge:        replaced,
		Changed:          changed,
		PreviousFileHash: previous.FileHash,
		PreviousFileSize: previous.FileSize,
	}, nil
}

// ---- update audit -------------------------------------------------------

// record appends one update audit row. It is best effort: a failed audit write
// never fails a completed replacement, matching the audit service's semantics.
func (s *DocumentReplaceService) record(
	ctx context.Context,
	request DocumentReplaceRequest,
	previous *types.Knowledge,
	current *types.Knowledge,
	outcome types.AuditOutcome,
	changed bool,
	cause error,
) {
	if s.audit == nil || previous == nil {
		return
	}
	// Attribution: the host principal for an embedded update, otherwise the
	// signed-in WeKnora user that called the open API.
	actorUserID := request.Actor.WorkbenchUserID
	if actorUserID == "" {
		actorUserID = request.Actor.HostUserID
	}
	if actorUserID == "" {
		actorUserID, _ = types.UserIDFromContext(ctx)
	}
	details := map[string]any{
		"title":              previous.Title,
		"file_name":          previous.FileName,
		"folder_path":        previous.FolderPath,
		"file_type":          previous.FileType,
		"previous_file_hash": previous.FileHash,
		"previous_file_size": previous.FileSize,
		"changed":            changed,
		"origin":             request.Origin,
		"host":               request.Actor.Source,
		"project_code":       request.Actor.ProjectCode,
		"actor_user_id":      actorUserID,
		"processing_status":  "pending",
	}
	if request.Actor.Capability != "" {
		details["authorizing_capability"] = request.Actor.Capability
	}
	if current != nil {
		details["file_name"] = current.FileName
		details["folder_path"] = current.FolderPath
		details["file_type"] = current.FileType
		details["new_file_hash"] = current.FileHash
		details["new_file_size"] = current.FileSize
		details["parse_status"] = current.ParseStatus
	}
	if !changed {
		details["processing_status"] = "unchanged"
	}
	if cause != nil {
		details["processing_status"] = "failed"
		details["error"] = cause.Error()
	}
	payload, err := json.Marshal(details)
	if err != nil {
		return
	}
	entry := &types.AuditLog{
		TenantID:    previous.TenantID,
		ActorUserID: actorUserID,
		Action:      types.AuditActionKnowledgeFileReplaced,
		ScopeType:   documentReplaceScopeKB,
		ScopeID:     previous.KnowledgeBaseID,
		TargetType:  documentReplaceAuditTarget,
		TargetID:    previous.ID,
		Outcome:     outcome,
		Details:     types.JSON(payload),
	}
	if err := s.audit.Log(context.WithoutCancel(ctx), entry); err != nil {
		logger.Warnf(ctx, "Failed to record the update audit row for knowledge %s: %v", previous.ID, err)
	}
}

// ---- per-document serialization ----------------------------------------

// documentReplaceLocalLocks serializes replacements inside one process. It is
// the fallback when Redis is unavailable, and the second line of defence in a
// single-instance deployment.
type documentReplaceLocalLocks struct {
	mu   sync.Mutex
	held map[string]struct{}
}

func (l *documentReplaceLocalLocks) tryLock(id string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if _, busy := l.held[id]; busy {
		return false
	}
	l.held[id] = struct{}{}
	return true
}

func (l *documentReplaceLocalLocks) unlock(id string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.held, id)
}

var documentReplaceReleaseScript = redis.NewScript(`
if redis.call("GET", KEYS[1]) == ARGV[1] then
  return redis.call("DEL", KEYS[1])
end
return 0
`)

// acquire takes the update slot for one document. It always takes the local
// lock first, then the Redis lease when one is configured, so two API instances
// cannot replace the same document at the same time.
func (s *DocumentReplaceService) acquire(ctx context.Context, knowledgeID string) (func(), error) {
	if !s.locks.tryLock(knowledgeID) {
		return nil, ErrDocumentReplaceInProgress
	}
	if s.redis == nil {
		return func() { s.locks.unlock(knowledgeID) }, nil
	}
	token, err := randomToken(16)
	if err != nil {
		return func() { s.locks.unlock(knowledgeID) }, nil
	}
	key := documentReplaceLockPrefix + knowledgeID
	acquired, err := s.redis.SetNX(ctx, key, token, documentReplaceLockTTL).Result()
	if err != nil {
		// Redis being down must not block a native replacement entirely; the
		// local lock still serializes this instance. The workbench session
		// layer already fails requests when Redis is unreachable, so embedded
		// updates stay unavailable in that case.
		logger.Warnf(ctx, "Falling back to the in-process document update lock for %s: %v", knowledgeID, err)
		return func() { s.locks.unlock(knowledgeID) }, nil
	}
	if !acquired {
		s.locks.unlock(knowledgeID)
		return nil, ErrDocumentReplaceInProgress
	}
	return func() {
		releaseCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if err := documentReplaceReleaseScript.Run(releaseCtx, s.redis, []string{key}, token).Err(); err != nil {
			logger.Warnf(ctx, "Failed to release the document update lease for %s: %v", knowledgeID, err)
		}
		s.locks.unlock(knowledgeID)
	}, nil
}

// ---- upload conflict planning ------------------------------------------

// Upload plan actions. They tell a client, before it sends any file bytes, what
// a batch upload would do to the knowledge base.
const (
	UploadPlanCreate    = "create"
	UploadPlanReplace   = "replace"
	UploadPlanUnchanged = "unchanged"
	UploadPlanAmbiguous = "ambiguous"
)

// Upload plan verification levels for a proposed replacement.
const (
	UploadPlanVerifiedByHash    = "hash"
	UploadPlanHashMissing       = "hash_missing"
	UploadPlanHashSizeConflict  = "hash_size_conflict"
	UploadPlanVerifiedByNothing = "no_match"
)

// UploadPlanEntry is one file the client intends to upload.
type UploadPlanEntry struct {
	ClientID string `json:"client_id"`
	// RelativePath is the folder-qualified name, e.g. "specs/api.md".
	RelativePath string `json:"relative_path"`
	Size         int64  `json:"size"`
	// ContentHash is the client's MD5 of the file bytes, the same digest the
	// server computes. Empty when the client could not read the file.
	ContentHash string `json:"content_hash"`
}

// UploadPlanCandidate is one possible target of an ambiguous entry.
type UploadPlanCandidate struct {
	ID         string    `json:"id"`
	FileName   string    `json:"file_name"`
	FolderPath string    `json:"folder_path"`
	FileHash   string    `json:"file_hash,omitempty"`
	FileSize   int64     `json:"file_size"`
	UpdatedAt  time.Time `json:"updated_at"`
}

// UploadPlanItem is the server's verdict for one entry.
type UploadPlanItem struct {
	ClientID     string `json:"client_id"`
	RelativePath string `json:"relative_path"`
	FileName     string `json:"file_name"`
	FolderPath   string `json:"folder_path"`
	Action       string `json:"action"`
	// Reason explains an ambiguous verdict; empty otherwise.
	Reason string `json:"reason,omitempty"`
	// Verification reports how a replace/unchanged verdict was established.
	Verification string `json:"verification"`
	// SizeMatches is false when the stored file has a different byte size, i.e.
	// the file definitely changed even if the client sent no hash.
	SizeMatches bool `json:"size_matches"`
	// DocumentID and the fields beside it identify the exact match, so a client
	// that only needs ids (the open API) can act without a second lookup.
	DocumentID        string     `json:"document_id,omitempty"`
	DocumentFileName  string     `json:"document_file_name,omitempty"`
	DocumentFileHash  string     `json:"document_file_hash,omitempty"`
	DocumentFileSize  int64      `json:"document_file_size,omitempty"`
	DocumentUpdatedAt *time.Time `json:"document_updated_at,omitempty"`
	// Candidates lists every document an ambiguous entry could target.
	Candidates []UploadPlanCandidate `json:"candidates,omitempty"`
	// Document / CandidateDocuments keep the full rows for the workbench handler,
	// which renders them through the same restricted DTO as the document list.
	Document           *types.Knowledge   `json:"-"`
	CandidateDocuments []*types.Knowledge `json:"-"`
}

// UploadPlan is the full preflight verdict for a batch.
type UploadPlan struct {
	Items []*UploadPlanItem `json:"items"`
}

// Counts summarises the plan for clients and tests.
func (p *UploadPlan) Counts() map[string]int {
	counts := map[string]int{
		UploadPlanCreate: 0, UploadPlanReplace: 0,
		UploadPlanUnchanged: 0, UploadPlanAmbiguous: 0,
	}
	for _, item := range p.Items {
		counts[item.Action]++
	}
	return counts
}

const uploadPlanMaxCandidates = 20

// PlanUploads classifies a batch of intended uploads against the documents that
// already exist in the knowledge base.
//
// The rules are the ones the product promises:
//   - same folder + same name + same content hash  -> unchanged (skip)
//   - same folder + same name + different content  -> replace (in place)
//   - same folder + same name, several documents   -> ambiguous (the user picks)
//   - nothing with that folder + name             -> create
//
// Case-insensitive same-name matches in the same folder are reported as
// ambiguous rather than silently overwriting a differently-cased document, and
// an unknown hash downgrades "unchanged" to "replace" but never to a silent
// overwrite: the caller still has to confirm the replacement.
func (s *DocumentReplaceService) PlanUploads(
	ctx context.Context, knowledgeBaseID string, entries []UploadPlanEntry,
) (*UploadPlan, error) {
	if s == nil || s.knowledge == nil {
		return nil, errors.New("upload planning is unavailable")
	}
	knowledgeBaseID = strings.TrimSpace(knowledgeBaseID)
	if knowledgeBaseID == "" {
		return nil, errors.New("knowledge base id is required")
	}
	if len(entries) == 0 {
		return &UploadPlan{Items: []*UploadPlanItem{}}, nil
	}
	existing, err := s.knowledge.ListKnowledgeByKnowledgeBaseID(ctx, knowledgeBaseID)
	if err != nil {
		return nil, err
	}
	byPath := map[string][]*types.Knowledge{}
	byLowerName := map[string][]*types.Knowledge{}
	for _, document := range existing {
		if document == nil || document.Type != "file" || document.ParseStatus == types.ParseStatusDeleting {
			continue
		}
		folder := types.NormalizeKnowledgeFolderPath(document.FolderPath)
		byPath[uploadPlanPathKey(folder, document.FileName)] = append(
			byPath[uploadPlanPathKey(folder, document.FileName)], document)
		byLowerName[uploadPlanLowerPathKey(folder, document.FileName)] = append(
			byLowerName[uploadPlanLowerPathKey(folder, document.FileName)], document)
	}

	plan := &UploadPlan{Items: make([]*UploadPlanItem, 0, len(entries))}
	for _, entry := range entries {
		folder, name := types.SplitKnowledgeRelativePath(strings.TrimSpace(entry.RelativePath))
		if name == "" {
			name = strings.TrimSpace(entry.RelativePath)
		}
		folder = types.NormalizeKnowledgeFolderPath(folder)
		item := &UploadPlanItem{
			ClientID: entry.ClientID, RelativePath: entry.RelativePath,
			FileName: name, FolderPath: folder, SizeMatches: true,
		}
		matches := byPath[uploadPlanPathKey(folder, name)]
		switch len(matches) {
		case 1:
			item.resolveKnownEntry(matches[0], entry)
		case 0:
			if caseMatches := byLowerName[uploadPlanLowerPathKey(folder, name)]; len(caseMatches) > 0 {
				item.Action = UploadPlanAmbiguous
				item.Reason = "case_insensitive_name_match"
				item.Verification = UploadPlanVerifiedByNothing
				item.setCandidates(caseMatches)
			} else {
				item.Action = UploadPlanCreate
				item.Verification = UploadPlanVerifiedByNothing
			}
		default:
			item.Action = UploadPlanAmbiguous
			item.Reason = "multiple_documents_match"
			item.Verification = UploadPlanVerifiedByNothing
			item.setCandidates(matches)
		}
		plan.Items = append(plan.Items, item)
	}
	return plan, nil
}

func (p *UploadPlanItem) resolveKnownEntry(
	document *types.Knowledge, entry UploadPlanEntry,
) {
	item := p
	item.Document = document
	item.DocumentID = document.ID
	item.DocumentFileName = document.FileName
	item.DocumentFileHash = document.FileHash
	item.DocumentFileSize = document.FileSize
	updatedAt := document.UpdatedAt
	item.DocumentUpdatedAt = &updatedAt
	item.Verification = UploadPlanVerifiedByHash
	if entry.Size > 0 && document.FileSize > 0 && entry.Size != document.FileSize {
		item.SizeMatches = false
	}
	hash := strings.TrimSpace(entry.ContentHash)
	switch {
	case hash == "":
		// The client could not hash the file (or has an old cached plan). Never
		// claim "unchanged" without evidence: offer the replacement and let the
		// server's own hash comparison turn it into a no-op if it is identical.
		item.Action = UploadPlanReplace
		item.Verification = UploadPlanHashMissing
	case strings.EqualFold(hash, document.FileHash):
		if !item.SizeMatches {
			// Equal content cannot have a different size: one of the two facts the
			// client sent is stale, so treat the file as changed rather than
			// skipping an upload that might matter.
			item.Action = UploadPlanReplace
			item.Verification = UploadPlanHashSizeConflict
			return
		}
		item.Action = UploadPlanUnchanged
	default:
		item.Action = UploadPlanReplace
	}
}

func (p *UploadPlanItem) setCandidates(documents []*types.Knowledge) {
	limited := limitCandidates(documents)
	p.CandidateDocuments = limited
	p.Candidates = make([]UploadPlanCandidate, 0, len(limited))
	for _, document := range limited {
		p.Candidates = append(p.Candidates, UploadPlanCandidate{
			ID: document.ID, FileName: document.FileName, FolderPath: document.FolderPath,
			FileHash: document.FileHash, FileSize: document.FileSize, UpdatedAt: document.UpdatedAt,
		})
	}
}

func limitCandidates(documents []*types.Knowledge) []*types.Knowledge {
	sorted := make([]*types.Knowledge, 0, len(documents))
	for _, document := range documents {
		if document != nil {
			sorted = append(sorted, document)
		}
	}
	sort.SliceStable(sorted, func(i, j int) bool {
		return sorted[i].UpdatedAt.After(sorted[j].UpdatedAt)
	})
	if len(sorted) > uploadPlanMaxCandidates {
		return sorted[:uploadPlanMaxCandidates]
	}
	return sorted
}

func uploadPlanPathKey(folder, name string) string {
	return types.NormalizeKnowledgeFolderPath(folder) + "\x00" + name
}

func uploadPlanLowerPathKey(folder, name string) string {
	return types.NormalizeKnowledgeFolderPath(folder) + "\x00" + strings.ToLower(name)
}
