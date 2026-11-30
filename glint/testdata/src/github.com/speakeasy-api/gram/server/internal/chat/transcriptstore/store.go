package transcriptstore

import (
	"context"

	"github.com/speakeasy-api/gram/server/internal/chat/repo"
	tsrepo "github.com/speakeasy-api/gram/server/internal/chat/transcriptstore/repo"
)

type Store struct{}

func (s *Store) ResealChatMessages(_ context.Context) error { return nil }

type Transcripts struct{ store *Store }

func (t *Transcripts) InsertChatMessages(ctx context.Context) (int64, error) {
	return 0, t.store.ResealChatMessages(ctx)
}

func (t *Transcripts) UpdateChatMessage(_ context.Context) error { return nil }

func (t *Transcripts) Enabled() bool { return false }

// transcriptstore owns the transcript writes.
func seal() {
	_ = tsrepo.New(nil).WriteChatMessage(context.Background())
}

// Message inserts run through transcriptstore's own queries, not chat/repo.
func insert() {
	_, _ = repo.New(nil).CreateChatMessage(context.Background(), nil) // want "do not call CreateChatMessage directly"
}
