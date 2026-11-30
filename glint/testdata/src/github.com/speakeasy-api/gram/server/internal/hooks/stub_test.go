package hooks

import (
	"context"
	"testing"

	"github.com/speakeasy-api/gram/server/internal/chat/repo"
)

func TestSeedsMessages(t *testing.T) {
	q := repo.New(nil)
	q.CreateChatMessage(context.Background(), nil)
	q.CreateExternalChatMessage(context.Background(), repo.CreateExternalChatMessageParams{})
	q.UpsertCorrelatedChatMessage(context.Background(), repo.UpsertCorrelatedChatMessageParams{})
}
