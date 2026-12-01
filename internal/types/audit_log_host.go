package types

// AuditActionKnowledgeFileReplaced records an in-place source-file replacement.
//
// The details payload of such a row carries the previous and new file hash and
// size plus the host platform and project the replacement came through, which is
// what lets an operator answer "what changed, who changed it, and did it land".
//
// It lives in its own file so the large audit action list in audit_log.go stays
// untouched: that file is not gofmt-clean upstream and reformatting it would add
// unrelated churn to every merge.
const AuditActionKnowledgeFileReplaced AuditAction = "knowledge.file_replaced"
