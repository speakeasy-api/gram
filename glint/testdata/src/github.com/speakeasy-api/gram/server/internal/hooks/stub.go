package hooks

import (
	"context"

	"github.com/speakeasy-api/gram/server/internal/chat/repo"
)

func bad() {
	q := repo.New(nil)
	q.CreateChatMessage(context.Background(), nil)                                            // want `do not call "CreateChatMessage" here: it inserts into chat_messages`
	q.CreateExternalChatMessage(context.Background(), repo.CreateExternalChatMessageParams{}) // want `do not call "CreateExternalChatMessage" here`
	q.CreatePlaceholderMessage(context.Background(), "chat")                                  // want `do not call "CreatePlaceholderMessage" here`
	insert := q.CreatePlaceholderMessage                                                      // want `do not call "CreatePlaceholderMessage" here`
	_ = insert
}

func good() {
	q := repo.New(nil)
	q.CreateChatContentPart(context.Background(), nil)
	q.ListChatMessageIDs(context.Background(), "chat")
}

// Seed may insert directly: the test lists it as sanctioned.
func Seed() {
	repo.New(nil).CreatePlaceholderMessage(context.Background(), "chat")
}
