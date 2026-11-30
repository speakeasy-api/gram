package chat

import (
	"context"

	"github.com/speakeasy-api/gram/server/internal/chat/repo"
	"github.com/speakeasy-api/gram/server/internal/chat/transcriptstore"
	tsrepo "github.com/speakeasy-api/gram/server/internal/chat/transcriptstore/repo"
)

// The chat writer is the one package that calls Transcripts writes.
func write(t *transcriptstore.Transcripts) {
	_, _ = t.InsertChatMessages(context.Background())
	_ = t.UpdateChatMessage(context.Background())
}

// transcriptstore runs the production inserts; the chat/repo copies are for
// tests, even inside the owning package.
func insert() {
	_, _ = repo.New(nil).CreateChatMessage(context.Background(), nil) // want "do not call CreateChatMessage directly"
}

// Seed queries are for tests, even inside the owning package.
func seed() {
	_ = repo.New(nil).SeedChatMessage(context.Background()) // want "do not call SeedChatMessage directly"
}

// The transcript writes belong to transcriptstore, not to the chat writer.
func transcript(s *transcriptstore.Store) {
	_ = tsrepo.New(nil).WriteChatMessage(context.Background()) // want "do not call WriteChatMessage directly"
	_ = s.ResealChatMessages(context.Background())             // want "do not call ResealChatMessages directly"
}

// Reads stay open to every package.
func read(t *transcriptstore.Transcripts) {
	_ = t.Enabled()
}
