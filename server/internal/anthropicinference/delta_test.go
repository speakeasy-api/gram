package anthropicinference

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/contentmac"
)

func textMessage(role, text string) Message {
	return Message{Role: role, Content: json.RawMessage(fmt.Sprintf(`[{"type":"text","text":%q}]`, text))}
}

func testMessageHasher(t *testing.T) messageHasher {
	t.Helper()
	return messageHasher{hasher: testHasher(t, "v1", "v1"), organizationID: "org_example"}
}

// chainIdentities hashes a stored conversation the way Save records it.
func chainIdentities(t *testing.T, hasher messageHasher, messages ...Message) []messageIdentity {
	t.Helper()
	stored, err := prefixIdentities(hasher, messages)
	require.NoError(t, err)
	return stored
}

// keyedAnchors reads stored identities back the way alignFrame does.
func keyedAnchors(t *testing.T, identities []messageIdentity) []storedAnchor {
	t.Helper()
	anchors := make([]storedAnchor, 0, len(identities))
	for _, identity := range identities {
		anchors = append(anchors, storedAnchorFor(messageIdentityID(identity), nil))
	}
	return anchors
}

func TestAlignTranscriptContinuesStoredHistory(t *testing.T) {
	t.Parallel()
	hasher := testMessageHasher(t)
	prompt, reply, next := textMessage("user", "EXAMPLE prompt"), textMessage("assistant", "EXAMPLE reply"), textMessage("user", "EXAMPLE next")
	stored := chainIdentities(t, hasher, prompt, reply)

	start, anchor, ok, err := alignTranscript(hasher, keyedAnchors(t, stored), []Message{prompt, reply, next})
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, 2, start)
	require.Equal(t, stored[1].chain, anchor.keyed.chain)

	// A redelivery of stored history adds nothing.
	start, _, ok, err = alignTranscript(hasher, keyedAnchors(t, stored), []Message{prompt, reply})
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, 2, start)
}

func TestAlignTranscriptSkipsCompactedHistory(t *testing.T) {
	t.Parallel()
	hasher := testMessageHasher(t)
	// Rolling compaction replaces early turns with a summary and keeps the
	// recent ones verbatim. Only the message after the kept history is new.
	var history []Message
	for index := range 20 {
		history = append(history, textMessage("user", fmt.Sprintf("turn %d", index)))
	}
	stored := chainIdentities(t, hasher, history...)
	summary := textMessage("user", "EXAMPLE summary of earlier turns")
	next := textMessage("user", "turn 20")
	frame := append([]Message{summary}, history[15:]...)
	frame = append(frame, next)

	start, anchor, ok, err := alignTranscript(hasher, keyedAnchors(t, stored), frame)
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, len(frame)-1, start)
	require.Equal(t, stored[len(stored)-1].chain, anchor.keyed.chain)
}

func TestAlignTranscriptStopsAtNewestRepeatedAnchor(t *testing.T) {
	t.Parallel()
	hasher := testMessageHasher(t)
	first, again := textMessage("user", "start"), textMessage("user", "continue")
	stored := chainIdentities(t, hasher, first, again, again)

	start, _, ok, err := alignTranscript(hasher, keyedAnchors(t, stored), []Message{first, again, again, again})
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, 4, start)

	// Identical messages at different positions carry different identities.
	require.NotEqual(t, stored[1].chain, stored[2].chain)
}

func TestAlignTranscriptIgnoresHistoryBeforeFirstAnchor(t *testing.T) {
	t.Parallel()
	hasher := testMessageHasher(t)
	old, anchor := textMessage("user", "old"), textMessage("assistant", "anchor")
	stored := chainIdentities(t, hasher, old, anchor)
	frame := []Message{old, anchor, textMessage("user", "rewritten"), anchor, textMessage("user", "new")}

	start, matched, ok, err := alignTranscript(hasher, keyedAnchors(t, stored), frame)
	require.NoError(t, err)
	require.True(t, ok)
	// The earlier anchor has a longer history match, but the newest wins.
	require.Equal(t, 4, start)
	require.Equal(t, stored[1].chain, matched.keyed.chain)
}

func TestAlignTranscriptToleratesRewrittenNewestMessage(t *testing.T) {
	t.Parallel()
	hasher := testMessageHasher(t)
	prompt, reply, result := textMessage("user", "EXAMPLE prompt"), textMessage("assistant", "EXAMPLE reply"), textMessage("user", "tool output")
	stored := chainIdentities(t, hasher, prompt, reply, result)
	truncated := textMessage("user", "tool output [truncated]")
	next := textMessage("assistant", "EXAMPLE follow-up")

	start, anchor, ok, err := alignTranscript(hasher, keyedAnchors(t, stored), []Message{prompt, reply, truncated, next})
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, 2, start)
	require.Equal(t, stored[1].chain, anchor.keyed.chain)
}

func TestAlignTranscriptReportsUnrelatedFrames(t *testing.T) {
	t.Parallel()
	hasher := testMessageHasher(t)
	prompt := textMessage("user", "EXAMPLE prompt")
	stored := chainIdentities(t, hasher, prompt)

	_, _, ok, err := alignTranscript(hasher, keyedAnchors(t, stored), []Message{textMessage("user", "something else")})
	require.NoError(t, err)
	require.False(t, ok)

	_, _, ok, err = alignTranscript(hasher, nil, []Message{prompt})
	require.NoError(t, err)
	require.False(t, ok)

	// After a rotation, identities stay comparable while their pepper is
	// still in the keyring, and stop alignment once it is gone.
	rotated := messageHasher{hasher: testHasher(t, "v2", "v1", "v2"), organizationID: "org_example"}
	start, _, ok, err := alignTranscript(rotated, keyedAnchors(t, stored), []Message{prompt, textMessage("assistant", "EXAMPLE reply")})
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, 1, start)
	retired := messageHasher{hasher: testHasher(t, "v2", "v2"), organizationID: "org_example"}
	_, _, ok, err = alignTranscript(retired, keyedAnchors(t, stored), []Message{prompt})
	require.NoError(t, err)
	require.False(t, ok)
}

func TestAlignTranscriptStopsAtIncomparableAnchor(t *testing.T) {
	t.Parallel()
	hasher := testMessageHasher(t)
	first, second := textMessage("user", "EXAMPLE prompt"), textMessage("assistant", "EXAMPLE reply")
	// The newest row was stored by position, so the frame may already hold it.
	stored := append(keyedAnchors(t, chainIdentities(t, hasher, first)), storedAnchorFor(ordinalIdentityID(1), nil))
	_, _, ok, err := alignTranscript(hasher, stored, []Message{first, second, textMessage("user", "EXAMPLE next")})
	require.NoError(t, err)
	require.False(t, ok)
}

func TestAlignTranscriptMatchesUnkeyedHistory(t *testing.T) {
	t.Parallel()
	hasher := testMessageHasher(t)
	prompt, reply, next := textMessage("user", "EXAMPLE prompt"), textMessage("assistant", "EXAMPLE reply"), textMessage("user", "EXAMPLE next")
	digest := sha256.Sum256([]byte("EXAMPLE chain"))
	stored := []storedAnchor{
		storedAnchorFor(messageIdentityPrefix+hex.EncodeToString(digest[:]), unkeyedContentHash(prompt)),
		storedAnchorFor(messageIdentityPrefix+hex.EncodeToString(digest[:]), unkeyedContentHash(reply)),
	}
	start, anchor, ok, err := alignTranscript(hasher, stored, []Message{reply, next})
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, 1, start)
	require.Nil(t, anchor.keyed)
}

func TestContentHashIgnoresEncodingWhitespace(t *testing.T) {
	t.Parallel()
	hasher := testMessageHasher(t)
	compact := Message{Role: "user", Content: json.RawMessage(`[{"type":"text","text":"EXAMPLE"}]`)}
	spaced := Message{Role: "user", Content: json.RawMessage("[ {\"type\": \"text\",\n  \"text\": \"EXAMPLE\"} ]")}

	compactHash, err := hasher.content(compact)
	require.NoError(t, err)
	spacedHash, err := hasher.content(spaced)
	require.NoError(t, err)
	assistantHash, err := hasher.content(Message{Role: "assistant", Content: compact.Content})
	require.NoError(t, err)

	require.Equal(t, compactHash, spacedHash)
	require.NotEqual(t, compactHash, assistantHash)
}

func TestContentHashIsKeyedPerOrganization(t *testing.T) {
	t.Parallel()
	hasher := testMessageHasher(t)
	msg := textMessage("user", "EXAMPLE prompt")

	ours, err := hasher.content(msg)
	require.NoError(t, err)
	theirs, err := messageHasher{hasher: hasher.hasher, organizationID: "org_other_example"}.content(msg)
	require.NoError(t, err)
	require.NotEqual(t, ours, theirs)

	// The unkeyed digest capture used to store cannot be recomputed into it.
	unkeyed := sha256.Sum256([]byte(msg.Role + "\x00" + string(msg.Content)))
	require.NotContains(t, ours, hex.EncodeToString(unkeyed[:]))
}

func TestHashingWithoutKeyringIsUnavailable(t *testing.T) {
	t.Parallel()
	hasher := messageHasher{hasher: contentmac.New(nil, identityPurpose), organizationID: "org_example"}
	_, err := prefixIdentities(hasher, []Message{textMessage("user", "EXAMPLE prompt")})
	require.ErrorIs(t, err, contentmac.ErrUnavailable)
}

func TestMessageIdentityIDRoundTrips(t *testing.T) {
	t.Parallel()
	hasher := testMessageHasher(t)
	stored := chainIdentities(t, hasher, textMessage("user", "EXAMPLE prompt"), textMessage("assistant", "EXAMPLE reply"))
	for _, identity := range stored {
		id := messageIdentityID(identity)
		require.True(t, strings.HasPrefix(id, messageIdentityPrefix+"djE:"), id)
		parsed, ok := parseMessageIdentity(id)
		require.True(t, ok, id)
		require.Equal(t, identity, parsed)
	}
}

func TestMessageIdentityIDEncodesPepperVersion(t *testing.T) {
	t.Parallel()
	for _, version := range []string{"release:2", "release/block", "release/block:2", "release\x00v2"} {
		hasher := messageHasher{hasher: testHasher(t, version, version), organizationID: "org_example"}
		identity := chainIdentities(t, hasher, textMessage("user", "EXAMPLE prompt"))[0]
		id := messageIdentityID(identity)
		require.NotContains(t, id, "/block:", version)
		require.NotContains(t, id, "\x00", version)
		parsed, ok := parseMessageIdentity(id)
		require.True(t, ok, version)
		require.Equal(t, identity, parsed, version)
	}
}

func TestParseMessageIdentityRejectsIDsWithoutKeyedHashes(t *testing.T) {
	t.Parallel()
	digest := sha256.Sum256([]byte("EXAMPLE"))
	hexDigest := hex.EncodeToString(digest[:])
	for _, id := range []string{
		"anthropic-inference:3",
		"anthropic-inference:" + hexDigest,
		"anthropic-inference:" + hexDigest + "/block:0",
		"anthropic-inference::" + hexDigest + ":" + hexDigest,
		"anthropic-inference:v1:" + hexDigest + ":" + hexDigest[1:],
		"claude-reply:v1:" + hexDigest + ":" + hexDigest,
	} {
		_, ok := parseMessageIdentity(id)
		require.False(t, ok, id)
	}
}

func TestLatestExchangeStartsAtLastAssistantMessage(t *testing.T) {
	t.Parallel()
	require.Equal(t, 0, latestExchangeStart(nil))
	require.Equal(t, 0, latestExchangeStart([]Message{textMessage("user", "a")}))
	require.Equal(t, 1, latestExchangeStart([]Message{textMessage("user", "a"), textMessage("assistant", "b"), textMessage("user", "c"), textMessage("user", "d")}))
	require.Equal(t, 2, latestExchangeStart([]Message{textMessage("user", "a"), textMessage("assistant", "b"), textMessage("assistant", "c")}))
}
