package hooks

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/hooks"
	"github.com/speakeasy-api/gram/server/internal/contentmac"
	"github.com/speakeasy-api/gram/server/internal/risk"
)

func testReplyKeys(t *testing.T) contentmac.Hasher {
	t.Helper()
	pepper := base64.StdEncoding.EncodeToString([]byte("0123456789abcdef0123456789abcdef"))
	ring, err := risk.ParsePepperKeyRing([]byte(`{"current":"v1","keys":{"v1":"` + pepper + `"}}`))
	require.NoError(t, err)
	return contentmac.New(ring, claudeReplyKeyPurpose)
}

func coworkReply(text, turnID, occurredAt string) *gen.IngestPayload {
	surface := surfaceCowork
	payload := canonicalIngestPayload("claude", "assistant.responded", "sess-1")
	payload.Session.Surface = &surface
	payload.Session.TurnID = &turnID
	payload.Event.OccurredAt = &occurredAt
	payload.Data = &gen.HookIngestData{Message: &gen.HookMessageData{Text: &text}}
	return payload
}

// A Cowork reply event whose text is only NUL bytes and whitespace stores no
// row, and a real reply is stored without them.
func TestCoworkEventRow_ReplyTextIsCleaned(t *testing.T) {
	t.Parallel()

	surface := surfaceCowork
	reply := func(text string) *gen.IngestPayload {
		payload := canonicalIngestPayload("claude", "assistant.responded", "sess-1")
		payload.Session.Surface = &surface
		payload.Data = &gen.HookIngestData{Message: &gen.HookMessageData{Text: &text}}
		return payload
	}

	_, ok := coworkEventRow(reply("\x00 \x00"), time.Now(), testReplyKeys(t), "org-a")
	require.False(t, ok, "a reply that is blank once NUL bytes are removed stores nothing")

	row, ok := coworkEventRow(reply("Two\x00 files."), time.Now(), testReplyKeys(t), "org-a")
	require.True(t, ok)
	require.Equal(t, "assistant", row.role)
	require.Equal(t, "Two files.", row.content)
	require.Contains(t, row.externalID, claudeReplyKeyPrefix)
}

// The sender's idempotency token keys a reply: a retry or spool replay matches
// whatever its time, and two deliveries with different tokens stay apart.
func TestClaudeReplyKey_ByIdempotencyToken(t *testing.T) {
	t.Parallel()

	keys := testReplyKeys(t)
	reply := func(text, at, token string) *gen.IngestPayload {
		payload := coworkReply(text, "prompt-1", at)
		payload.IdempotencyKey = &token
		return payload
	}

	key := claudeReplyKey(keys, "org-a", reply("Two files.", "2026-12-09T10:00:00Z", "tok-1"), "Two files.", time.Now())
	require.True(t, strings.HasPrefix(key, claudeReplyTokenKeyPrefix), key)
	require.Len(t, strings.TrimPrefix(key, claudeReplyTokenKeyPrefix), 2*claudeReplyDigestBytes)
	require.Equal(t, key, claudeReplyKey(keys, "org-a", reply("Two files.", "", "tok-1"), "Two files.", time.Now()))
	require.NotEqual(t, key, claudeReplyKey(keys, "org-a", reply("Two files.", "2026-12-09T10:00:00Z", "tok-2"), "Two files.", time.Now()))
}

// Without a token the key is a keyed MAC: stable for a replay, distinct per org
// and per reply, and never the unkeyed digest a guessed reply could be checked against.
func TestClaudeReplyKey_KeyedPerOrganization(t *testing.T) {
	t.Parallel()

	keys := testReplyKeys(t)
	at := "2026-12-09T10:00:00.123Z"
	key := claudeReplyKey(keys, "org-a", coworkReply("Two files.", "prompt-1", at), "Two files.", time.Now())
	require.True(t, strings.HasPrefix(key, claudeReplyMACKeyPrefix+"v1:"), key)
	require.Equal(t, key, claudeReplyKey(keys, "org-a", coworkReply("Two files.", "prompt-1", at), "Two files.", time.Now()))
	require.NotEqual(t, key, claudeReplyKey(keys, "org-b", coworkReply("Two files.", "prompt-1", at), "Two files.", time.Now()))
	require.NotEqual(t, key, claudeReplyKey(keys, "org-a", coworkReply("Done.", "prompt-1", at), "Done.", time.Now()))

	unkeyed := sha256.Sum256([]byte(strings.Join([]string{"prompt-1", at, "Two files."}, "\x00")))
	require.NotContains(t, key, hex.EncodeToString(unkeyed[:16]))
}

// Without a token or keyring the key covers only the turn and sender time. With
// no sender time either, receipt time keeps distinct replies apart.
func TestClaudeReplyKey_WithoutKeyringLeavesTextOut(t *testing.T) {
	t.Parallel()

	var keys contentmac.Hasher
	at := "2026-12-09T10:00:00.123Z"
	key := claudeReplyKey(keys, "org-a", coworkReply("Two files.", "prompt-1", at), "Two files.", time.Now())
	require.Equal(t, claudeReplyTurnKeyPrefix+framedDigest("prompt-1", at), key)
	require.Equal(t, key, claudeReplyKey(keys, "org-a", coworkReply("Two files.", "prompt-1", at), "Two files.", time.Now().Add(time.Hour)))

	untimed := func(text string) *gen.IngestPayload {
		payload := coworkReply(text, "prompt-1", "")
		payload.Event.OccurredAt = nil
		return payload
	}
	now := time.Now().UTC()
	first, ok := coworkEventRow(untimed("Two files."), now, keys, "org-a")
	require.True(t, ok)
	second, ok := coworkEventRow(untimed("Done."), now.Add(time.Second), keys, "org-a")
	require.True(t, ok)
	require.NotEqual(t, first.externalID, second.externalID)

	// A receipt time equal to another reply's sender time still gives a separate key.
	timed := coworkReply("Two files.", "prompt-1", now.Format(time.RFC3339Nano))
	require.NotEqual(t, claudeReplyKey(keys, "org-a", timed, "Two files.", now), first.externalID)
}

// With a keyring, an untimed replay still matches and a different reply does not.
func TestClaudeReplyKey_UntimedReplayMatchesUnderMAC(t *testing.T) {
	t.Parallel()

	keys := testReplyKeys(t)
	untimed := func(text string) *gen.IngestPayload {
		payload := coworkReply(text, "prompt-1", "")
		payload.Event.OccurredAt = nil
		return payload
	}
	now := time.Now().UTC()
	first, ok := coworkEventRow(untimed("Two files."), now, keys, "org-a")
	require.True(t, ok)
	replay, ok := coworkEventRow(untimed("Two files."), now.Add(time.Hour), keys, "org-a")
	require.True(t, ok)
	require.Equal(t, first.externalID, replay.externalID)
	other, ok := coworkEventRow(untimed("Done."), now.Add(time.Hour), keys, "org-a")
	require.True(t, ok)
	require.NotEqual(t, first.externalID, other.externalID)
}
