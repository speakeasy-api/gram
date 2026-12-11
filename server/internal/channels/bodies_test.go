package channels

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/channels/messagebodies"
	"github.com/speakeasy-api/gram/server/internal/channels/repo"
	"github.com/speakeasy-api/gram/server/internal/orgencryption"
	orgrepo "github.com/speakeasy-api/gram/server/internal/orgencryption/repo"
)

// threadWithMessage enables Channels for alice, connects her and posts text to
// a new thread. It returns her instance and the thread.
func threadWithMessage(t *testing.T, f *fixture, text string) (map[string]any, map[string]any) {
	t.Helper()
	f.enable(t, "alice")
	alice := f.connect(t, "alice", "Writer")
	thread := f.post(t, "alice", "channels_create_thread", map[string]any{
		"instanceId": alice["instanceId"], "title": "Handoff",
	})
	f.post(t, "alice", "channels_post", map[string]any{
		"instanceId": alice["instanceId"], "threadId": thread["id"],
		"text": text, "idempotencyKey": "first",
	})
	return alice, thread
}

// setStoredBodies replaces both stored body columns of the message at seq.
func setStoredBodies(t *testing.T, f *fixture, seq int64, plaintext, sealed pgtype.Text) {
	t.Helper()
	require.NoError(t, repo.New(f.db).FixtureSetMessageBodies(t.Context(), repo.FixtureSetMessageBodiesParams{
		OrganizationID: testOrg, ProjectID: f.projectID(t, testOrg), Seq: seq,
		Body: plaintext, BodyOrgEncrypted: sealed,
	}))
}

// sealStoredMessage replaces the stored body of the message at seq with text
// sealed for that message, the way a sealed post stores it.
func sealStoredMessage(t *testing.T, f *fixture, seq int64, threadID any, text string) {
	t.Helper()
	projectID := f.projectID(t, testOrg)
	stored, err := repo.New(f.db).FixtureGetMessageStorage(t.Context(), repo.FixtureGetMessageStorageParams{
		OrganizationID: testOrg, ProjectID: projectID, Seq: seq,
	})
	require.NoError(t, err)
	require.NoError(t, f.handler.bodies.Prepare(t.Context(), testOrg))
	sealed, err := f.handler.bodies.Seal(t.Context(), f.db, testOrg, messagebodies.Identity{
		ProjectID: projectID, ConversationID: mustUUID(t, threadID), MessageID: stored.ID,
	}, text)
	require.NoError(t, err)
	setStoredBodies(t, f, seq, pgtype.Text{}, pgtype.Text{String: sealed, Valid: true})
}

// insertPlaintextMessage posts text from alice and stores its body the way
// messages were stored before bodies were sealed. It returns the message's
// sequence.
func insertPlaintextMessage(t *testing.T, f *fixture, alice, thread map[string]any, text string) int64 {
	t.Helper()
	posted := f.post(t, "alice", "channels_post", map[string]any{
		"instanceId": alice["instanceId"], "threadId": thread["id"],
		"text": text, "idempotencyKey": "plaintext-" + text,
	})
	id, ok := posted["id"].(float64)
	require.True(t, ok, "expected a numeric message id, got %T", posted["id"])
	seq := int64(id)
	setStoredBodies(t, f, seq, pgtype.Text{String: text, Valid: true}, pgtype.Text{})
	return seq
}

func onlyMessageText(t *testing.T, payload any) string {
	t.Helper()
	items, ok := payload.([]any)
	require.True(t, ok, "expected a message list, got %T", payload)
	require.Len(t, items, 1)
	return stringOf(t, mapOf(t, items[0])["text"])
}

func lastMessageText(t *testing.T, threads any, threadID any) string {
	t.Helper()
	thread := mapOf(t, mapOf(t, threads)[stringOf(t, threadID)])
	return stringOf(t, mapOf(t, thread["lastMessage"])["text"])
}

func TestSealedBodyIsServedByEveryRead(t *testing.T) {
	t.Parallel()
	f := newFixture(t, "channels_bodies_reads")
	const text = "Sealed handoff for the on-call agent"
	_, thread := threadWithMessage(t, f, text)
	sealStoredMessage(t, f, 1, thread["id"], text)

	require.Equal(t, text, onlyMessageText(t, f.post(t, "alice", "channels_read", map[string]any{})["messages"]))
	require.Equal(t, text, onlyMessageText(t, f.post(t, "alice", "channels_history", map[string]any{"threadId": thread["id"]})["messages"]))
	require.Equal(t, text, lastMessageText(t, f.post(t, "alice", "channels_conversations", map[string]any{})["threads"], thread["id"]))

	snapshot := f.snapshot(t, "alice")
	require.Equal(t, text, onlyMessageText(t, snapshot["messages"]))
	require.Equal(t, text, lastMessageText(t, snapshot["threads"], thread["id"]))
}

func TestRetriedPostComparesWithSealedBody(t *testing.T) {
	t.Parallel()
	f := newFixture(t, "channels_bodies_retry")
	const text = "Sealed handoff for the on-call agent"
	alice, thread := threadWithMessage(t, f, text)
	sealStoredMessage(t, f, 1, thread["id"], text)

	replay := f.post(t, "alice", "channels_post", map[string]any{
		"instanceId": alice["instanceId"], "threadId": thread["id"],
		"text": text, "idempotencyKey": "first",
	})
	require.Equal(t, text, replay["text"], "a retry returned the stored body")
	require.InDelta(t, 1, replay["id"], 0, "a retry returned another message")

	body, status := f.try(t, "alice", "channels_post", map[string]any{
		"instanceId": alice["instanceId"], "threadId": thread["id"],
		"text": "Different text", "idempotencyKey": "first",
	})
	require.Equal(t, http.StatusBadRequest, status, "%v", body)

	stats, err := repo.New(f.db).FixtureMessageSeqStats(t.Context(), repo.FixtureMessageSeqStatsParams{OrganizationID: testOrg, ProjectID: f.projectID(t, testOrg)})
	require.NoError(t, err)
	require.EqualValues(t, 1, stats.Total, "a retry stored another message")
}

func TestSealedBodyCopiedToAnotherMessageDoesNotOpen(t *testing.T) {
	t.Parallel()
	f := newFixture(t, "channels_bodies_copied")
	alice, thread := threadWithMessage(t, f, "Only for the first message")
	f.post(t, "alice", "channels_post", map[string]any{
		"instanceId": alice["instanceId"], "threadId": thread["id"],
		"text": "Second message", "idempotencyKey": "second",
	})
	sealStoredMessage(t, f, 1, thread["id"], "Only for the first message")

	first, err := repo.New(f.db).FixtureGetMessageStorage(t.Context(), repo.FixtureGetMessageStorageParams{
		OrganizationID: testOrg, ProjectID: f.projectID(t, testOrg), Seq: 1,
	})
	require.NoError(t, err)
	setStoredBodies(t, f, 2, pgtype.Text{}, first.BodyOrgEncrypted)

	body, status := f.try(t, "alice", "channels_read", map[string]any{"cursor": 1})
	require.Equal(t, http.StatusServiceUnavailable, status, "%v", body)
}

func TestMessageWithoutReadableBodyIsUnavailable(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		sealed pgtype.Text
	}{
		{name: "empty sealed body", sealed: pgtype.Text{String: "", Valid: true}},
		{name: "no body at all", sealed: pgtype.Text{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t, "channels_bodies_missing")
			const text = "Lost handoff"
			alice, thread := threadWithMessage(t, f, text)
			setStoredBodies(t, f, 1, pgtype.Text{}, tc.sealed)

			for _, call := range []struct {
				operation string
				args      map[string]any
			}{
				{operation: "channels_read", args: map[string]any{}},
				{operation: "channels_history", args: map[string]any{"threadId": thread["id"]}},
				{operation: "channels_conversations", args: map[string]any{}},
				{operation: "snapshot", args: map[string]any{}},
				{operation: "channels_post", args: map[string]any{
					"instanceId": alice["instanceId"], "threadId": thread["id"],
					"text": text, "idempotencyKey": "first",
				}},
			} {
				body, status := f.try(t, "alice", call.operation, call.args)
				require.Equal(t, http.StatusServiceUnavailable, status, "%s: %v", call.operation, body)
			}
		})
	}
}

func TestChangeIsReportedSavedWhenItsSnapshotDoesNotOpen(t *testing.T) {
	t.Parallel()
	f := newFixture(t, "channels_bodies_saved")
	alice, _ := threadWithMessage(t, f, "Lost handoff")
	setStoredBodies(t, f, 1, pgtype.Text{}, pgtype.Text{})

	body, status := f.try(t, "alice", "channels_presence", map[string]any{
		"instanceId": alice["instanceId"], "note": "Back after lunch",
	})
	require.Equal(t, http.StatusServiceUnavailable, status, "%v", body)
	require.Contains(t, body["error"], "was saved")

	setStoredBodies(t, f, 1, pgtype.Text{String: "Restored handoff", Valid: true}, pgtype.Text{})
	instance := mapOf(t, mapOf(t, f.snapshot(t, "alice")["instances"])[stringOf(t, alice["instanceId"])])
	require.Equal(t, "Back after lunch", instance["note"], "the presence change was not saved")
}

// readResource reads an MCP resource as alice. It returns the decoded resource
// and the JSON-RPC error message, one of which is empty.
func readResource(t *testing.T, f *fixture, uri string) (any, string) {
	t.Helper()
	response := f.rpc(t, "alice", "resources/read", map[string]any{"uri": uri})
	if rpcErr, ok := response["error"]; ok {
		return nil, stringOf(t, mapOf(t, rpcErr)["message"])
	}
	contents, ok := mapOf(t, response["result"])["contents"].([]any)
	require.True(t, ok, "expected resource contents, got %v", response)
	var decoded any
	require.NoError(t, json.Unmarshal([]byte(stringOf(t, mapOf(t, contents[0])["text"])), &decoded))
	return decoded, ""
}

func TestResourceReadsOpenOnlyTheBodiesTheyReturn(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name            string
		uri             string
		unreadableSeq   int64
		wantUnavailable bool
	}{
		{name: "presence opens no bodies", uri: "channels://presence", unreadableSeq: 2, wantUnavailable: false},
		{name: "threads ignore messages that are not previews", uri: "channels://threads", unreadableSeq: 1, wantUnavailable: false},
		{name: "threads require their previews", uri: "channels://threads", unreadableSeq: 2, wantUnavailable: true},
		{name: "messages require their bodies", uri: "channels://messages", unreadableSeq: 1, wantUnavailable: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t, "channels_bodies_resources")
			alice, thread := threadWithMessage(t, f, "First")
			f.post(t, "alice", "channels_post", map[string]any{
				"instanceId": alice["instanceId"], "threadId": thread["id"],
				"text": "Preview", "idempotencyKey": "second",
			})
			setStoredBodies(t, f, tc.unreadableSeq, pgtype.Text{}, pgtype.Text{})

			resource, message := readResource(t, f, tc.uri)
			if tc.wantUnavailable {
				require.Contains(t, message, "unavailable")
				return
			}
			require.Empty(t, message)
			require.NotNil(t, resource)
		})
	}
}

func TestSealedBodyThatOpensEmptyIsUnavailable(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		body any
		omit bool
	}{
		{name: "empty text", body: "", omit: false},
		{name: "null text", body: nil, omit: false},
		{name: "no text field", body: nil, omit: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t, "channels_bodies_empty")
			_, thread := threadWithMessage(t, f, "Handoff")
			projectID := f.projectID(t, testOrg)
			stored, err := repo.New(f.db).FixtureGetMessageStorage(t.Context(), repo.FixtureGetMessageStorageParams{
				OrganizationID: testOrg, ProjectID: projectID, Seq: 1,
			})
			require.NoError(t, err)

			payload := map[string]any{
				"version": 1, "project_id": projectID, "conversation_id": mustUUID(t, thread["id"]), "message_id": stored.ID,
			}
			if !tc.omit {
				payload["body"] = tc.body
			}
			plaintext, err := json.Marshal(payload)
			require.NoError(t, err)
			require.NoError(t, f.handler.bodies.Prepare(t.Context(), testOrg))
			encryptor, err := f.keys.Service.For(testOrg, orgencryption.UseCaseChannelsMessages)
			require.NoError(t, err)
			sealed, err := encryptor.Encrypt(t.Context(), messagebodies.Column, plaintext)
			require.NoError(t, err)
			setStoredBodies(t, f, 1, pgtype.Text{}, pgtype.Text{String: sealed, Valid: true})

			body, status := f.try(t, "alice", "channels_read", map[string]any{})
			require.Equal(t, http.StatusServiceUnavailable, status, "%v", body)
		})
	}
}

func TestSettingsStayAvailableWhenMessagesCannotBeOpened(t *testing.T) {
	t.Parallel()
	f := newFixture(t, "channels_bodies_settings")
	threadWithMessage(t, f, "Lost handoff")
	setStoredBodies(t, f, 1, pgtype.Text{}, pgtype.Text{})

	body, status := f.try(t, "alice", "snapshot", map[string]any{})
	require.Equal(t, http.StatusServiceUnavailable, status, "%v", body)

	settings := f.post(t, "alice", "channels_settings", map[string]any{})
	require.Equal(t, true, settings["enabled"])
	require.Equal(t, true, mapOf(t, settings["viewer"])["canAdmin"])
	require.NotNil(t, settings["grants"])
	require.Empty(t, settings["messages"])

	disabled := f.post(t, "alice", "channels_admin", map[string]any{"enabled": false})
	require.Equal(t, false, disabled["enabled"], "an administrator could not turn Channels off")

	body, status = f.try(t, "bob", "channels_settings", map[string]any{})
	require.Equal(t, http.StatusForbidden, status, "%v", body)

	response := f.rpc(t, "alice", "tools/call", map[string]any{"name": "channels_settings", "arguments": map[string]any{}})
	require.Contains(t, response, "error", "channels_settings was reachable over MCP")
}

func TestSettingsOnlyAccessChangeIsAcknowledgedWhenMessagesCannotBeOpened(t *testing.T) {
	t.Parallel()
	f := newFixture(t, "channels_bodies_settings_only")
	threadWithMessage(t, f, "Lost handoff")
	setStoredBodies(t, f, 1, pgtype.Text{}, pgtype.Text{})

	changed := f.post(t, "alice", "channels_admin", map[string]any{
		"subjectId": "bob", "canConnect": false, "settingsOnly": true,
	})
	require.Equal(t, true, changed["enabled"])
	require.Equal(t, false, mapOf(t, mapOf(t, changed["grants"])["bob"])["canConnect"])
	require.Empty(t, changed["messages"])

	body, status := f.try(t, "alice", "snapshot", map[string]any{})
	require.Equal(t, http.StatusServiceUnavailable, status, "%v", body)

	// MCP clients get the ordinary snapshot answer, which cannot open here.
	response := f.rpc(t, "alice", "tools/call", map[string]any{
		"name":      "channels_admin",
		"arguments": map[string]any{"subjectId": "bob", "canConnect": true, "settingsOnly": true},
	})
	require.Contains(t, response, "error", "settingsOnly was honored over MCP")
}

func TestPostedBodyIsStoredOnlySealed(t *testing.T) {
	t.Parallel()
	f := newFixture(t, "channels_bodies_sealed")
	const text = "Sealed handoff for the on-call agent"
	threadWithMessage(t, f, text)

	stored, err := repo.New(f.db).FixtureGetMessageStorage(t.Context(), repo.FixtureGetMessageStorageParams{
		OrganizationID: testOrg, ProjectID: f.projectID(t, testOrg), Seq: 1,
	})
	require.NoError(t, err)
	require.False(t, stored.Body.Valid, "the plaintext body column was written")
	require.True(t, stored.BodyOrgEncrypted.Valid, "the sealed body was not stored")
	require.NotContains(t, stored.BodyOrgEncrypted.String, "Sealed handoff")
	require.Equal(t, text, onlyMessageText(t, f.post(t, "alice", "channels_read", map[string]any{})["messages"]))
}

func TestPlaintextBodyIsStillServed(t *testing.T) {
	t.Parallel()
	f := newFixture(t, "channels_bodies_plaintext")
	const text = "Written before bodies were sealed"
	_, thread := threadWithMessage(t, f, "Sealed handoff")
	setStoredBodies(t, f, 1, pgtype.Text{String: text, Valid: true}, pgtype.Text{})

	require.Equal(t, text, onlyMessageText(t, f.post(t, "alice", "channels_read", map[string]any{})["messages"]))
	require.Equal(t, text, lastMessageText(t, f.post(t, "alice", "channels_conversations", map[string]any{})["threads"], thread["id"]))
}

func TestDeniedPostCreatesNoMessageKey(t *testing.T) {
	t.Parallel()
	f := newFixture(t, "channels_bodies_denied")
	f.enable(t, "alice")
	alice := f.connect(t, "alice", "Writer")
	thread := f.post(t, "alice", "channels_create_thread", map[string]any{
		"instanceId": alice["instanceId"], "title": "Handoff",
	})
	f.post(t, "alice", "channels_admin", map[string]any{"enabled": false})

	body, status := f.try(t, "alice", "channels_post", map[string]any{
		"instanceId": alice["instanceId"], "threadId": thread["id"],
		"text": "Never posted", "idempotencyKey": "first",
	})
	require.Equal(t, http.StatusForbidden, status, "%v", body)

	_, err := orgrepo.New(f.db).GetOrganizationEncryptionConfig(t.Context(), testOrg)
	require.ErrorIs(t, err, pgx.ErrNoRows, "a denied post created the organization's key")
}

func TestPostWithoutMessageEncryptionIsRefused(t *testing.T) {
	t.Parallel()
	f := newFixture(t, "channels_bodies_unavailable")
	f.handler.bodies = nil
	f.enable(t, "alice")
	alice := f.connect(t, "alice", "Writer")
	thread := f.post(t, "alice", "channels_create_thread", map[string]any{
		"instanceId": alice["instanceId"], "title": "Handoff",
	})

	body, status := f.try(t, "alice", "channels_post", map[string]any{
		"instanceId": alice["instanceId"], "threadId": thread["id"],
		"text": "Never stored in plaintext", "idempotencyKey": "first",
	})
	require.Equal(t, http.StatusServiceUnavailable, status, "%v", body)

	stats, err := repo.New(f.db).FixtureMessageSeqStats(t.Context(), repo.FixtureMessageSeqStatsParams{OrganizationID: testOrg, ProjectID: f.projectID(t, testOrg)})
	require.NoError(t, err)
	require.Zero(t, stats.Total, "a message was stored without encryption")
}
