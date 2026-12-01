package chatpipeline

import (
	"context"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/stretchr/testify/require"
)

type historyMessageServiceStub struct {
	interfaces.MessageService
	messages []*types.Message
	calls    int
}

func (s *historyMessageServiceStub) GetRecentMessagesBySession(
	_ context.Context, _ string, _ int,
) ([]*types.Message, error) {
	s.calls++
	return s.messages, nil
}

// A withdrawn answer must not be replayed to the model: the history loader
// replaces its content with a neutral marker while keeping the turn in place
// (G1 §6.2). Answers outside the excluded set are untouched.
func TestKnowledgeSpaceHistoryRedactionReplacesWithdrawnAnswer(t *testing.T) {
	t.Parallel()
	now := time.Now()
	messages := []*types.Message{
		{ID: "user-1", RequestID: "req-1", Role: "user", Content: "first question", CreatedAt: now},
		{ID: "assistant-1", RequestID: "req-1", Role: "assistant", Content: "withdrawn answer text", CreatedAt: now},
		{ID: "user-2", RequestID: "req-2", Role: "user", Content: "second question", CreatedAt: now.Add(time.Second)},
		{ID: "assistant-2", RequestID: "req-2", Role: "assistant", Content: "visible answer", CreatedAt: now.Add(time.Second)},
	}
	ctx := types.WithExcludedHistoryMessageIDs(context.Background(), []string{"assistant-1"})

	history, err := loadAndProcessHistory(ctx, &historyMessageServiceStub{messages: messages}, "session-1", 5, 10)
	require.NoError(t, err)
	require.Len(t, history, 2)
	require.Equal(t, types.RedactedHistoryMarker, history[0].Answer)
	require.Equal(t, "first question", history[0].Query)
	require.Equal(t, "visible answer", history[1].Answer)
	require.Equal(t, "second question", history[1].Query)
}

// Without an excluded set the loader is byte-for-byte the legacy behaviour.
func TestKnowledgeSpaceHistoryRedactionOffKeepsAnswers(t *testing.T) {
	t.Parallel()
	now := time.Now()
	messages := []*types.Message{
		{ID: "user-1", RequestID: "req-1", Role: "user", Content: "question", CreatedAt: now},
		{ID: "assistant-1", RequestID: "req-1", Role: "assistant", Content: "answer", CreatedAt: now},
	}
	history, err := loadAndProcessHistory(
		context.Background(), &historyMessageServiceStub{messages: messages}, "session-1", 5, 10,
	)
	require.NoError(t, err)
	require.Len(t, history, 1)
	require.Equal(t, "answer", history[0].Answer)
}
