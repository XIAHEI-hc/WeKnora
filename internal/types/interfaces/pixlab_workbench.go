package interfaces

import (
	"context"

	"github.com/Tencent/WeKnora/internal/types"
)

// PixLabWorkbenchRepository owns the local half of the cross-system project
// binding: the per-project binding row, the public-source mapping rows the
// scope resolver needs, and the answer source lineage that history
// reauthorization reads.
type PixLabWorkbenchRepository interface {
	GetProjectBinding(ctx context.Context, projectCode string) (*types.PixLabProjectBinding, error)

	// GetPublicSourceBinding resolves one PixLab logical public source to the
	// physical knowledge base and share state. It is the only mapping from a
	// browser-visible source_ref to a WeKnora resource (G1 §3 / §7.3).
	GetPublicSourceBinding(ctx context.Context, sourceRef string) (*types.PixLabPublicSourceBinding, error)

	// UpsertAnswerSourceLineage writes one lineage row per assistant message.
	// The unique index on message_id makes retries idempotent.
	UpsertAnswerSourceLineage(ctx context.Context, lineage *types.AnswerSourceLineage) error

	// GetAnswerSourceLineageByMessageID returns the lineage row of one answer,
	// or a not-found sentinel.
	GetAnswerSourceLineageByMessageID(ctx context.Context, messageID string) (*types.AnswerSourceLineage, error)

	// ListAnswerSourceLineageBySessionIDs batch-loads lineage for a page of
	// sessions so history reauthorization stays one query per page.
	ListAnswerSourceLineageBySessionIDs(
		ctx context.Context, sessionIDs []string,
	) ([]*types.AnswerSourceLineage, error)
}
