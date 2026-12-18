package hooks

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/hooks"
	"github.com/speakeasy-api/gram/server/internal/chat/transcriptstore"
	"github.com/speakeasy-api/gram/server/internal/chat/transcriptstore/transcriptstoretest"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
)

// newHooksServiceInMode is the hooks service with its project in plaintext
// mode or in encrypted mode, where ingest writes the protected columns empty
// and the transcript is the only copy of each message.
func newHooksServiceInMode(t *testing.T, encrypted bool) (context.Context, *testInstance, *transcriptstore.Transcripts) {
	t.Helper()
	ctx, ti := newTestHooksService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	require.NotNil(t, authCtx.ProjectID)
	store := transcriptstoretest.NewStore(t, ti.conn, authCtx.ActiveOrganizationID)
	transcripts := transcriptstore.NewTranscripts(store)
	if encrypted {
		transcripts = transcriptstoretest.Encrypted(t, ti.conn, store, *authCtx.ProjectID)
	}
	ti.service.writer.WithTranscripts(transcripts)
	return ctx, ti, transcripts
}

// storedSession reads a session back through the store, the way every reader
// does, as comparable lines in transcript order.
func storedSession(t *testing.T, ti *testInstance, transcripts *transcriptstore.Transcripts, projectID uuid.UUID, sessionID string, encrypted bool) []string {
	t.Helper()
	chatID := sessionIDToUUID(sessionID)
	messages, err := transcripts.ListLatestGenerationChatMessages(t.Context(), ti.conn, projectID, chatID)
	require.NoError(t, err)
	lines := make([]string, len(messages))
	for i, m := range messages {
		lines[i] = fmt.Sprintf("%s|%s|%s|%s|%s|%s", m.Role, m.Content, canonicalJSON(t, m.ToolCalls), canonicalJSON(t, m.ContentRaw), m.ToolCallID.String, m.ExternalMessageID.String)
		if encrypted {
			transcriptstoretest.RequireEmptyColumns(t, ti.conn, projectID, m.ID)
		}
	}
	return lines
}

func canonicalJSON(t *testing.T, raw []byte) string {
	t.Helper()
	if len(raw) == 0 {
		return ""
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var value any
	require.NoError(t, decoder.Decode(&value))
	out, err := json.Marshal(value)
	require.NoError(t, err)
	return string(out)
}

// ingestSessions runs a Claude Code, a Cowork and a Codex session through
// hook ingest and the Claude transcript upload, and returns what each stored.
func ingestSessions(t *testing.T, encrypted bool) map[string][]string {
	t.Helper()
	ctx, ti, transcripts := newHooksServiceInMode(t, encrypted)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	ti.service.productFeatures = alwaysEnabledFeatures{}
	ti.service.riskScanner = &blockMarkerScanner{stubResultScanner: stubResultScanner{}}
	ti.service.auth = &ahpTestAuthorizer{authCtx: authCtx}
	transcriptHandler := ti.service.ahpAuthenticate(http.HandlerFunc(ti.service.serveTranscript))

	now := time.Now().UTC()
	at := func(d time.Duration) string { return now.Add(d).Format(time.RFC3339Nano) }
	transcriptLines := []string{
		`{"type":"user","uuid":"u-1","promptId":"prompt-1","timestamp":"` + at(-time.Minute) + `","message":{"role":"user","content":"hello from chat"}}`,
		`{"type":"assistant","uuid":"a-1","timestamp":"` + at(-50*time.Second) + `","message":{"id":"m1","role":"assistant","content":[{"type":"text","text":"Hi there."}]}}`,
		`{"type":"user","uuid":"u-2","promptId":"prompt-2","timestamp":"` + at(0) + `","message":{"role":"user","content":"list the files"}}`,
		`{"type":"assistant","uuid":"a-2","timestamp":"` + at(time.Second) + `","message":{"id":"m2","role":"assistant","content":[{"type":"tool_use","id":"toolu_2","name":"Bash","input":{"command":"ls"}}]}}`,
		`{"type":"user","uuid":"u-3","promptId":"prompt-2","timestamp":"` + at(2*time.Second) + `","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_2","content":"a.txt"}]}}`,
		`{"type":"assistant","uuid":"a-3","timestamp":"` + at(3*time.Second) + `","message":{"id":"m3","role":"assistant","content":[{"type":"text","text":"One file."}]}}`,
	}

	sessions := map[string]string{"claude-code": "claude-" + uuid.NewString(), "cowork": "cowork-" + uuid.NewString(), "codex": "codex-" + uuid.NewString()}
	run := func(adapter, sessionID string, surface *string) {
		t.Helper()
		event := func(eventType string) *gen.IngestPayload {
			payload := canonicalIngestPayload(adapter, eventType, sessionID)
			payload.Session.Surface = surface
			turn := "prompt-2"
			payload.Session.TurnID = &turn
			return payload
		}
		prompt := "list the files"
		promptEvent := event("prompt.submitted")
		promptEvent.Data = &gen.HookIngestData{Prompt: &gen.HookPromptData{Text: &prompt}}
		_, err := ti.service.IngestAuthenticated(ctx, authCtx, promptEvent)
		require.NoError(t, err)

		toolName := "Bash"
		blockedID := "toolu_1"
		blocked := event("tool.requested")
		blocked.Data = &gen.HookIngestData{ToolCall: &gen.HookToolCallData{ID: &blockedID, Name: &toolName, Input: map[string]any{"command": "echo BLOCK_TEST_CONTENT"}}}
		res, err := ti.service.IngestAuthenticated(ctx, authCtx, blocked)
		require.NoError(t, err)
		require.Equal(t, "deny", res.Decision, "policy is enforced in every mode")

		allowedID := "toolu_2"
		toolEvent := event("tool.requested")
		toolEvent.Data = &gen.HookIngestData{ToolCall: &gen.HookToolCallData{ID: &allowedID, Name: &toolName, Input: map[string]any{"command": "ls"}}}
		_, err = ti.service.IngestAuthenticated(ctx, authCtx, toolEvent)
		require.NoError(t, err)
		resultEvent := event("tool.completed")
		resultEvent.Data = &gen.HookIngestData{ToolCall: &gen.HookToolCallData{ID: &allowedID, Name: &toolName, Output: "a.txt"}}
		_, err = ti.service.IngestAuthenticated(ctx, authCtx, resultEvent)
		require.NoError(t, err)

		if adapter != "claude" {
			return
		}
		// The transcript repeats the turn the hooks saw and backfills the
		// rest; matching it against stored messages reads their bodies.
		for range 2 {
			w := claudeTranscriptRequest(t, transcriptHandler, claudeTranscriptUploadBody(sessionID, transcriptLines), ahpAuthHeaders)
			require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		}
	}
	cowork := surfaceCowork
	run("claude", sessions["claude-code"], nil)
	run("claude", sessions["cowork"], &cowork)
	run("codex", sessions["codex"], nil)

	stored := make(map[string][]string, len(sessions))
	for name, sessionID := range sessions {
		stored[name] = storedSession(t, ti, transcripts, *authCtx.ProjectID, sessionID, encrypted)
		require.NotEmpty(t, stored[name], name)
	}
	return stored
}

// Hook ingest stores the same messages for Claude Code, Cowork and Codex in
// encrypted mode as in plaintext mode, deduplicated the same way (matching
// reads the transcripts), with the protected columns empty.
func TestIngest_EncryptedModeStoresTheSameSessions(t *testing.T) {
	t.Parallel()
	plain := ingestSessions(t, false)
	encrypted := ingestSessions(t, true)
	require.Equal(t, plain, encrypted)
	require.Len(t, encrypted["cowork"], 7, "one row per message, as in plaintext mode")
}
