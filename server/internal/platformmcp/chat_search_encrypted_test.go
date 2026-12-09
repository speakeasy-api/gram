package platformmcp

import (
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/chat/transcriptstore/transcriptstoretest"
)

// search_chats and read_chat serve an encrypted project what they serve the
// same messages in plaintext: matches, size caps and the read window come
// from the opened transcripts and the metadata, not the empty columns.
func TestChatSearchAndReadInEncryptedModeMatchPlaintext(t *testing.T) {
	t.Parallel()
	f := newChatSearchFixture(t)
	ctx := f.context(t.Context())
	chatID := f.chat(t, ctx, "user_fixture_owner", "encrypted chat")
	seeds := []recallMessageSeed{
		{role: "user", content: "Please find the needle in the workspace"},
		{role: "assistant", toolCalls: `[{"id":"call_find","type":"function","function":{"name":"find","arguments":"{\"pattern\":\"needle\"}"}}]`},
		{role: "tool", content: `{"ok":true,"path":"/tmp/needle.txt"}`},
		{role: "assistant", content: strings.Repeat("x", 131072) + " needle"},
		{role: "assistant", content: "The needle is in /tmp/needle.txt", contentRaw: `{"text":"The needle is in /tmp/needle.txt"}`},
	}
	ids := make([]uuid.UUID, len(seeds))
	for i, seed := range seeds {
		seed.at = f.base.Add(time.Duration(i) * time.Second)
		ids[i] = seedRecallMessage(t, ctx, f.db, chatID, f.project.ID, seed)
	}

	type served struct {
		hits      []ChatMessageHit
		listing   []ChatMessageHit
		read      ReadChatOutput
		window    ReadChatOutput
		oversized ReadChatOutput
	}
	serve := func() served {
		t.Helper()
		var out served
		search := f.toolSearch("needle")
		search.SortOrder = chatSearchSortOldestFirst
		found, err := f.service.Search(ctx, f.principal, search)
		require.NoError(t, err)
		out.hits = found.Hits
		listing := f.toolSearch("")
		listing.SortOrder = chatSearchSortOldestFirst
		listed, err := f.service.Search(ctx, f.principal, listing)
		require.NoError(t, err)
		out.listing = listed.Hits
		out.read, err = f.service.Read(ctx, f.principal, ReadChatInput{ProjectID: f.project.ID.String(), ChatID: chatID.String()})
		require.NoError(t, err)
		out.window, err = f.service.Read(ctx, f.principal, ReadChatInput{ProjectID: f.project.ID.String(), ChatID: chatID.String(), MessageID: ids[2].String(), ContextSize: new(1)})
		require.NoError(t, err)
		out.oversized, err = f.service.Read(ctx, f.principal, ReadChatInput{ProjectID: f.project.ID.String(), ChatID: chatID.String(), MessageID: ids[3].String(), ContextSize: new(0)})
		require.NoError(t, err)
		return out
	}

	f.service.WithTranscripts(nil)
	plain := serve()
	require.NotEmpty(t, plain.hits)
	require.NotEmpty(t, plain.listing)

	store := transcriptstoretest.NewStore(t, f.db, f.principal.OrganizationID)
	f.service.WithTranscripts(transcriptstoretest.EncryptExisting(t, f.db, store, f.principal.OrganizationID, f.project.ID, chatID, ids))
	encrypted := serve()
	require.Equal(t, plain, encrypted)
	for _, hit := range encrypted.hits {
		require.NotEqual(t, ids[3].String(), hit.MessageID, "a body over the cap is not matched, measured from metadata")
	}
}
