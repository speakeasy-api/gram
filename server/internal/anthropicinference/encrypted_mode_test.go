package anthropicinference

import (
	"encoding/json"
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/chat/transcriptstore"
	"github.com/speakeasy-api/gram/server/internal/chat/transcriptstore/transcriptstoretest"
)

// captureInMode captures a growing conversation, redelivering each frame, in
// a project in plaintext or encrypted mode, and returns what the store serves.
func captureInMode(t *testing.T, encrypted bool) []string {
	t.Helper()
	store, db, config := newTestStore(t)
	transcriptStore := transcriptstoretest.NewStore(t, db, config.OrganizationID)
	transcripts := transcriptstore.NewTranscripts(transcriptStore)
	if encrypted {
		transcripts = transcriptstoretest.Encrypted(t, db, transcriptStore, config.ProjectID)
	}
	store.writer.WithTranscripts(transcripts)

	frame := exampleFrame()
	userID, err := store.ResolveActor(t.Context(), config, frame)
	require.NoError(t, err)
	saveFrame(t, store, config, frame, userID)
	saveFrame(t, store, config, frame, userID)
	frame.RequestID = "next-request"
	frame.Messages = append(frame.Messages,
		Message{Role: "assistant", Content: json.RawMessage(`[{"type":"text","text":"EXAMPLE reply"},{"type":"tool_use","id":"toolu_example","name":"lookup","input":{"q":"EXAMPLE"}}]`)},
		Message{Role: "user", Content: json.RawMessage(`[{"type":"tool_result","tool_use_id":"toolu_example","content":"EXAMPLE result"}]`)},
		textMessage("user", "EXAMPLE second prompt"),
	)
	saveFrame(t, store, config, frame, userID)
	saveFrame(t, store, config, frame, userID)

	messages, err := transcripts.ListLatestGenerationChatMessages(t.Context(), db, config.ProjectID, conversationID(config, frame))
	require.NoError(t, err)
	lines := make([]string, len(messages))
	for i, m := range messages {
		lines[i] = fmt.Sprintf("%s|%s|%s|%s", m.Role, m.Content, compactJSON(t, m.ContentRaw), compactJSON(t, m.ToolCalls))
		if encrypted {
			transcriptstoretest.RequireEmptyColumns(t, db, config.ProjectID, m.ID)
		}
	}
	return lines
}

func compactJSON(t *testing.T, raw []byte) string {
	t.Helper()
	if len(raw) == 0 {
		return ""
	}
	var value any
	require.NoError(t, json.Unmarshal(raw, &value))
	out, err := json.Marshal(value)
	require.NoError(t, err)
	return string(out)
}

// Inference capture stores the same conversation in encrypted mode as in
// plaintext mode, deduplicating redelivered frames the same way, with the
// protected columns empty.
func TestStoreCapturesTheSameConversationInEncryptedMode(t *testing.T) {
	t.Parallel()
	plain := captureInMode(t, false)
	encrypted := captureInMode(t, true)
	require.Equal(t, plain, encrypted)
	require.Len(t, encrypted, 5, "redelivered frames add nothing; the tool call gets its own row")
}
