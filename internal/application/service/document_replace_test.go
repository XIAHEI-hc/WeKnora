package service

import (
	"bytes"
	"context"
	"errors"
	"mime/multipart"
	"net/textproto"
	"sync"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/alicebob/miniredis/v2"
	"github.com/gin-gonic/gin"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
)

// documentReplaceKnowledgeStub is the narrow KnowledgeService the replacement
// service depends on. Everything else stays unimplemented so a new dependency
// inside Replace or PlanUploads fails loudly instead of silently passing.
type documentReplaceKnowledgeStub struct {
	interfaces.KnowledgeService

	mu        sync.Mutex
	documents map[string]*types.Knowledge
	kbDocs    []*types.Knowledge

	getCalls     int
	replaceCalls int
	lastFile     string
	lastCustom   string
	lastMetadata map[string]string

	replaceErr error
	// replaceGate, when set, blocks ReplaceKnowledgeFile until it is closed, so a
	// test can observe a replacement that is still in flight.
	replaceGate chan struct{}
}

func (s *documentReplaceKnowledgeStub) GetKnowledgeByID(_ context.Context, id string) (*types.Knowledge, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.getCalls++
	document := s.documents[id]
	if document == nil {
		return nil, errors.New("knowledge not found")
	}
	cloned := *document
	return &cloned, nil
}

func (s *documentReplaceKnowledgeStub) ListKnowledgeByKnowledgeBaseID(
	_ context.Context, _ string,
) ([]*types.Knowledge, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	result := make([]*types.Knowledge, 0, len(s.kbDocs))
	for _, document := range s.kbDocs {
		cloned := *document
		result = append(result, &cloned)
	}
	return result, nil
}

func (s *documentReplaceKnowledgeStub) ReplaceKnowledgeFile(
	_ context.Context, id string, file *multipart.FileHeader, customFileName string, metadata map[string]string,
) (*types.Knowledge, error) {
	s.mu.Lock()
	s.replaceCalls++
	s.lastFile = file.Filename
	s.lastCustom = customFileName
	s.lastMetadata = metadata
	gate := s.replaceGate
	err := s.replaceErr
	document := s.documents[id]
	s.mu.Unlock()

	if gate != nil {
		<-gate
	}
	if err != nil {
		return nil, err
	}
	if document == nil {
		return nil, errors.New("knowledge not found")
	}
	cloned := *document
	cloned.FileHash = "hash-v2"
	cloned.FileSize = 2048
	cloned.FilePath = "/data/knowledge-v2"
	cloned.ParseStatus = types.ParseStatusPending
	cloned.UpdatedAt = time.Now()
	s.mu.Lock()
	s.documents[id] = &cloned
	s.mu.Unlock()
	return &cloned, nil
}

type documentReplaceAuditStub struct {
	mu      sync.Mutex
	entries []*types.AuditLog
	err     error
}

func (s *documentReplaceAuditStub) Log(_ context.Context, entry *types.AuditLog) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.err != nil {
		return s.err
	}
	cloned := *entry
	s.entries = append(s.entries, &cloned)
	return nil
}

func (s *documentReplaceAuditStub) LogDenied(
	context.Context, *gin.Context, uint64, string, string, types.TenantRole,
) error {
	return nil
}

func (s *documentReplaceAuditStub) List(
	context.Context, uint64, *interfaces.AuditLogQuery,
) ([]*types.AuditLog, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]*types.AuditLog(nil), s.entries...), nil
}

func (s *documentReplaceAuditStub) Purge(context.Context, int) (int64, error) { return 0, nil }

func newMultipartFile(t *testing.T, name, content string) *multipart.FileHeader {
	t.Helper()
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	header := make(textproto.MIMEHeader)
	header.Set("Content-Disposition", `form-data; name="file"; filename="`+name+`"`)
	header.Set("Content-Type", "text/plain")
	part, err := writer.CreatePart(header)
	require.NoError(t, err)
	_, err = part.Write([]byte(content))
	require.NoError(t, err)
	require.NoError(t, writer.Close())

	reader := multipart.NewReader(&body, writer.Boundary())
	form, err := reader.ReadForm(int64(body.Len()) + 1024)
	require.NoError(t, err)
	return form.File["file"][0]
}

func newDocumentReplaceFixture(
	t *testing.T,
) (*DocumentReplaceService, *documentReplaceKnowledgeStub, *documentReplaceAuditStub) {
	t.Helper()
	knowledge := &documentReplaceKnowledgeStub{
		documents: map[string]*types.Knowledge{
			"doc-1": {
				ID: "doc-1", TenantID: 10000, KnowledgeBaseID: "kb-1", Type: "file",
				Title: "spec.md", FileName: "spec.md", FolderPath: "specs",
				FileHash: "hash-v1", FileSize: 1024, FilePath: "/data/knowledge-v1",
				ParseStatus: types.ParseStatusCompleted,
				Metadata:    types.JSON(`{"pixlab_uploader_user_id":"owner"}`),
			},
		},
		kbDocs: []*types.Knowledge{
			{
				ID: "doc-1", KnowledgeBaseID: "kb-1", Type: "file", FileName: "spec.md",
				FolderPath: "specs", FileHash: "hash-same", FileSize: 1024,
			},
			{
				ID: "doc-2", KnowledgeBaseID: "kb-1", Type: "file", FileName: "api.md",
				FolderPath: "specs", FileHash: "hash-api", FileSize: 2048,
			},
			{
				ID: "doc-3", KnowledgeBaseID: "kb-1", Type: "file", FileName: "dup.md",
				FolderPath: "specs", FileHash: "hash-dup-a", FileSize: 100,
			},
			{
				ID: "doc-4", KnowledgeBaseID: "kb-1", Type: "file", FileName: "dup.md",
				FolderPath: "specs", FileHash: "hash-dup-b", FileSize: 100,
			},
			{
				ID: "doc-5", KnowledgeBaseID: "kb-1", Type: "file", FileName: "Case.md",
				FolderPath: "specs", FileHash: "hash-case", FileSize: 10,
			},
			{
				ID: "doc-6", KnowledgeBaseID: "kb-1", Type: "file", FileName: "archived.md",
				FolderPath: "specs", FileHash: "hash-archived", FileSize: 10,
				ParseStatus: types.ParseStatusDeleting,
			},
		},
	}
	audit := &documentReplaceAuditStub{}
	return NewDocumentReplaceService(knowledge, nil, audit), knowledge, audit
}

func TestDocumentReplaceKeepsIDAndRecordsHostAudit(t *testing.T) {
	svc, knowledge, audit := newDocumentReplaceFixture(t)
	file := newMultipartFile(t, "spec-v2.md", "new content")

	result, err := svc.Replace(context.Background(), DocumentReplaceRequest{
		KnowledgeID: "doc-1",
		File:        file,
		Metadata:    map[string]string{types.WorkbenchMetadataProjectCode: "PROJECT_P"},
		Actor: DocumentReplaceActor{
			Source: "pixlab", ProjectCode: "PROJECT_P", HostUserID: "user-a",
			WorkbenchUserID: "pixlab:user-a", Capability: types.PixLabCapabilityDocumentUpdate,
		},
		Origin: "workbench",
	})
	require.NoError(t, err)
	require.True(t, result.Changed)
	require.Equal(t, "doc-1", result.Knowledge.ID, "the knowledge id must be preserved")
	require.Equal(t, "hash-v1", result.PreviousFileHash)
	require.Equal(t, int64(1024), result.PreviousFileSize)
	require.Equal(t, 1, knowledge.replaceCalls)
	require.Equal(t, map[string]string{types.WorkbenchMetadataProjectCode: "PROJECT_P"}, knowledge.lastMetadata)

	require.Len(t, audit.entries, 1)
	entry := audit.entries[0]
	require.Equal(t, types.AuditActionKnowledgeFileReplaced, entry.Action)
	require.Equal(t, "kb-1", entry.ScopeID)
	require.Equal(t, "doc-1", entry.TargetID)
	require.Equal(t, "pixlab:user-a", entry.ActorUserID)
	require.Equal(t, types.AuditOutcomeAccepted, entry.Outcome)
	details, err := entry.Details.Map()
	require.NoError(t, err)
	require.Equal(t, "pixlab", details["host"])
	require.Equal(t, "PROJECT_P", details["project_code"])
	require.Equal(t, "hash-v1", details["previous_file_hash"])
	require.Equal(t, "hash-v2", details["new_file_hash"])
	require.Equal(t, float64(1024), details["previous_file_size"])
	require.Equal(t, float64(2048), details["new_file_size"])
	require.Equal(t, "workbench", details["origin"])
	require.Equal(t, types.PixLabCapabilityDocumentUpdate, details["authorizing_capability"])
}

func TestDocumentReplaceUnchangedContentIsIdempotentWhenRequested(t *testing.T) {
	svc, knowledge, audit := newDocumentReplaceFixture(t)
	knowledge.replaceErr = types.NewDuplicateFileError(knowledge.documents["doc-1"])
	file := newMultipartFile(t, "spec.md", "same content")

	result, err := svc.Replace(context.Background(), DocumentReplaceRequest{
		KnowledgeID: "doc-1", File: file, TreatUnchangedAsSuccess: true,
	})
	require.NoError(t, err)
	require.False(t, result.Changed)
	require.Equal(t, "doc-1", result.Knowledge.ID)
	require.Len(t, audit.entries, 1)
	details, err := audit.entries[0].Details.Map()
	require.NoError(t, err)
	require.Equal(t, "unchanged", details["processing_status"])
	require.Equal(t, false, details["changed"])
}

func TestDocumentReplaceUnchangedContentStillConflictsOnTheOpenAPI(t *testing.T) {
	svc, knowledge, _ := newDocumentReplaceFixture(t)
	knowledge.replaceErr = types.NewDuplicateFileError(knowledge.documents["doc-1"])
	file := newMultipartFile(t, "spec.md", "same content")

	_, err := svc.Replace(context.Background(), DocumentReplaceRequest{
		KnowledgeID: "doc-1", File: file, TreatUnchangedAsSuccess: false,
	})
	var duplicate *types.DuplicateKnowledgeError
	require.ErrorAs(t, err, &duplicate, "the open API keeps upstream's 409 duplicate_file contract")
}

func TestDocumentReplaceExpectedHashMismatchDoesNotReplace(t *testing.T) {
	svc, knowledge, _ := newDocumentReplaceFixture(t)
	file := newMultipartFile(t, "spec-v2.md", "new content")

	_, err := svc.Replace(context.Background(), DocumentReplaceRequest{
		KnowledgeID: "doc-1", File: file, ExpectedFileHash: "hash-stale",
	})
	var precondition *DocumentReplacePreconditionError
	require.ErrorAs(t, err, &precondition)
	require.True(t, errors.Is(err, ErrDocumentReplacePrecondition))
	require.Equal(t, "hash-v1", precondition.Current)
	require.Zero(t, knowledge.replaceCalls, "a stale precondition must not touch the file")
}

func TestDocumentReplaceSerializesConcurrentUpdates(t *testing.T) {
	svc, knowledge, _ := newDocumentReplaceFixture(t)
	gate := make(chan struct{})
	knowledge.replaceGate = gate
	file := newMultipartFile(t, "spec-v2.md", "new content")

	done := make(chan error, 1)
	go func() {
		_, err := svc.Replace(context.Background(), DocumentReplaceRequest{
			KnowledgeID: "doc-1", File: file, TreatUnchangedAsSuccess: true,
		})
		done <- err
	}()
	// Wait until the first replacement really holds the slot.
	require.Eventually(t, func() bool {
		knowledge.mu.Lock()
		defer knowledge.mu.Unlock()
		return knowledge.replaceCalls == 1
	}, time.Second, 5*time.Millisecond)

	_, err := svc.Replace(context.Background(), DocumentReplaceRequest{
		KnowledgeID: "doc-1", File: file, TreatUnchangedAsSuccess: true,
	})
	require.ErrorIs(t, err, ErrDocumentReplaceInProgress)

	close(gate)
	require.NoError(t, <-done)
	// The slot is free again once the first update settles.
	knowledge.mu.Lock()
	knowledge.replaceGate = nil
	knowledge.mu.Unlock()
	_, err = svc.Replace(context.Background(), DocumentReplaceRequest{
		KnowledgeID: "doc-1", File: file, TreatUnchangedAsSuccess: true,
	})
	require.NoError(t, err)
}

func TestDocumentReplaceRedisLeaseBlocksOtherInstances(t *testing.T) {
	mini := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: mini.Addr()})
	t.Cleanup(func() { _ = client.Close() })

	_, knowledge, _ := newDocumentReplaceFixture(t)
	gate := make(chan struct{})
	knowledge.replaceGate = gate
	first := NewDocumentReplaceService(knowledge, client, nil)
	second := NewDocumentReplaceService(knowledge, client, nil)
	file := newMultipartFile(t, "spec-v2.md", "new content")

	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = first.Replace(context.Background(), DocumentReplaceRequest{
			KnowledgeID: "doc-1", File: file, TreatUnchangedAsSuccess: true,
		})
	}()
	require.Eventually(t, func() bool {
		knowledge.mu.Lock()
		defer knowledge.mu.Unlock()
		return knowledge.replaceCalls == 1
	}, time.Second, 5*time.Millisecond)

	_, err := second.Replace(context.Background(), DocumentReplaceRequest{
		KnowledgeID: "doc-1", File: file, TreatUnchangedAsSuccess: true,
	})
	require.ErrorIs(t, err, ErrDocumentReplaceInProgress,
		"a second API instance must not start a parallel replacement")

	close(gate)
	<-done
}

func TestDocumentReplaceSurvivesAnAuditFailure(t *testing.T) {
	svc, _, audit := newDocumentReplaceFixture(t)
	audit.err = errors.New("audit store unavailable")
	file := newMultipartFile(t, "spec-v2.md", "new content")

	result, err := svc.Replace(context.Background(), DocumentReplaceRequest{
		KnowledgeID: "doc-1", File: file,
	})
	require.NoError(t, err, "a failed audit write must not roll back a completed replacement")
	require.True(t, result.Changed)
}

func TestDocumentReplacePlanClassifiesBatch(t *testing.T) {
	svc, _, _ := newDocumentReplaceFixture(t)
	plan, err := svc.PlanUploads(context.Background(), "kb-1", []UploadPlanEntry{
		{ClientID: "new", RelativePath: "specs/new.md", ContentHash: "hash-new"},
		{ClientID: "changed", RelativePath: "specs/spec.md", Size: 4096, ContentHash: "hash-same"},
		{ClientID: "same", RelativePath: "specs/spec.md", Size: 1024, ContentHash: "hash-same"},
		{ClientID: "ambiguous", RelativePath: "specs/dup.md", ContentHash: "hash-dup-a"},
		{ClientID: "case", RelativePath: "specs/case.md", ContentHash: "hash-case"},
		{ClientID: "noHash", RelativePath: "specs/api.md"},
	})
	require.NoError(t, err)
	require.Len(t, plan.Items, 6)
	byID := map[string]*UploadPlanItem{}
	for _, item := range plan.Items {
		byID[item.ClientID] = item
	}

	require.Equal(t, UploadPlanCreate, byID["new"].Action)
	require.Equal(t, UploadPlanVerifiedByNothing, byID["new"].Verification)

	require.Equal(t, UploadPlanUnchanged, byID["same"].Action)
	require.Equal(t, "doc-1", byID["same"].DocumentID)
	require.Equal(t, UploadPlanVerifiedByHash, byID["same"].Verification)

	// Same hash, different size: contradictory evidence, so the batch must not
	// claim "unchanged" and skip the file.
	require.Equal(t, UploadPlanReplace, byID["changed"].Action)
	require.Equal(t, UploadPlanHashSizeConflict, byID["changed"].Verification)
	require.False(t, byID["changed"].SizeMatches)

	require.Equal(t, UploadPlanAmbiguous, byID["ambiguous"].Action)
	require.Equal(t, "multiple_documents_match", byID["ambiguous"].Reason)
	require.Len(t, byID["ambiguous"].Candidates, 2)

	require.Equal(t, UploadPlanAmbiguous, byID["case"].Action)
	require.Equal(t, "case_insensitive_name_match", byID["case"].Reason)

	require.Equal(t, UploadPlanReplace, byID["noHash"].Action)
	require.Equal(t, UploadPlanHashMissing, byID["noHash"].Verification)

	require.Equal(t, map[string]int{
		UploadPlanCreate: 1, UploadPlanReplace: 2, UploadPlanUnchanged: 1, UploadPlanAmbiguous: 2,
	}, plan.Counts())
}

func TestDocumentReplacePlanSkipsDocumentsBeingDeleted(t *testing.T) {
	svc, _, _ := newDocumentReplaceFixture(t)
	plan, err := svc.PlanUploads(context.Background(), "kb-1", []UploadPlanEntry{
		{ClientID: "deleting", RelativePath: "specs/archived.md", ContentHash: "hash-archived"},
	})
	require.NoError(t, err)
	require.Equal(t, UploadPlanCreate, plan.Items[0].Action,
		"a deleting document is not a replacement target")
}

func TestDocumentReplacePlanRejectsEmptyKnowledgeBase(t *testing.T) {
	svc, _, _ := newDocumentReplaceFixture(t)
	_, err := svc.PlanUploads(context.Background(), "", []UploadPlanEntry{{ClientID: "a", RelativePath: "a.md"}})
	require.Error(t, err)
}
