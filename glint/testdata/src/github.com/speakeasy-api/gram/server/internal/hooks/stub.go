package hooks

import (
	"context"

	"github.com/speakeasy-api/gram/server/internal/chat/repo"
)

func bad() {
	q := repo.New(nil)
	q.CreateChatMessage(context.Background(), nil)                                                // want "do not call CreateChatMessage directly"
	q.CreateExternalChatMessage(context.Background(), repo.CreateExternalChatMessageParams{})     // want "do not call CreateExternalChatMessage directly"
	q.UpsertCorrelatedChatMessage(context.Background(), repo.UpsertCorrelatedChatMessageParams{}) // want "do not call UpsertCorrelatedChatMessage directly"
}
