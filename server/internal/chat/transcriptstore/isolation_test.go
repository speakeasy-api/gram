package transcriptstore

import (
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/chat/transcriptcrypto"
	"github.com/speakeasy-api/gram/server/internal/chat/transcriptstore/fixturerepo"
	"github.com/speakeasy-api/gram/server/internal/encryption"
	"github.com/speakeasy-api/gram/server/internal/orgencryption"
)

// tenant is one organization with a project in shadow mode and its messages.
type tenant struct {
	org      string
	project  uuid.UUID
	chat     uuid.UUID
	messages []uuid.UUID
}

// addTenant seeds another organization beside the fixture's own, with its own
// key, in the same database and served by the same store.
func (f *fixture) addTenant(t *testing.T) tenant {
	t.Helper()
	ctx := t.Context()
	fixtures := fixturerepo.New(f.db)
	other := tenant{org: "org_" + uuid.NewString(), project: uuid.New(), chat: uuid.New(), messages: nil}
	_, err := fixtures.CreateOrganization(ctx, other.org)
	require.NoError(t, err)
	_, err = fixtures.CreateProject(ctx, other.project, other.org)
	require.NoError(t, err)
	_, err = fixtures.CreateChat(ctx, other.chat, other.project, other.org)
	require.NoError(t, err)
	require.NoError(t, f.keys.Provisioner.EnsureUseCase(ctx, other.org, orgencryption.UseCaseChatTranscripts, orgencryption.SystemActor()))
	return other
}

func (f *fixture) addMessages(t *testing.T, owner *tenant, n int) {
	t.Helper()
	for range n {
		id, err := uuid.NewV7()
		require.NoError(t, err)
		_, err = fixturerepo.New(f.db).CreateMessage(t.Context(), id, owner.chat, project(owner.project))
		require.NoError(t, err)
		owner.messages = append(owner.messages, id)
	}
}

// requireUntouched checks that nothing sealed or measured the messages.
func (f *fixture) requireUntouched(t *testing.T, owner tenant) {
	t.Helper()
	fixtures := fixturerepo.New(f.db)
	for _, id := range owner.messages {
		_, err := fixtures.Ciphertext(t.Context(), id, owner.project, owner.org)
		require.ErrorIs(t, err, pgx.ErrNoRows, "no transcript")
		_, err = fixtures.MessageMetadata(t.Context(), id)
		require.ErrorIs(t, err, pgx.ErrNoRows, "no metadata")
	}
}

func TestBackfillKeepsOrganizationsApart(t *testing.T) {
	t.Parallel()
	f := setup(t, true)
	ctx := t.Context()
	first := tenant{org: f.org, project: f.project, chat: f.chat, messages: nil}
	second := f.addTenant(t)
	// Interleaved, so their message IDs overlap in order.
	for range 3 {
		f.addMessages(t, &first, 1)
		f.addMessages(t, &second, 1)
	}
	transcripts := shadowTranscripts(t, f.store, first.project, second.project)

	page, err := transcripts.Backfill(ctx, first.org, first.project, uuid.Nil, uuid.Nil, MaxBackfillPage)
	require.NoError(t, err)
	require.Equal(t, 3, page.Sealed)
	f.requireUntouched(t, second)

	page, err = transcripts.Backfill(ctx, second.org, second.project, uuid.Nil, uuid.Nil, MaxBackfillPage)
	require.NoError(t, err)
	require.Equal(t, 3, page.Sealed)

	keyOf := map[string]uuid.UUID{}
	for _, pair := range [][2]tenant{{first, second}, {second, first}} {
		owner, stranger := pair[0], pair[1]
		own, err := transcriptcrypto.New(f.keys.Service, owner.org)
		require.NoError(t, err)
		foreign, err := transcriptcrypto.New(f.keys.Service, stranger.org)
		require.NoError(t, err)
		for _, id := range owner.messages {
			ciphertext, err := fixturerepo.New(f.db).Ciphertext(ctx, id, owner.project, owner.org)
			require.NoError(t, err)
			envelope, err := encryption.ParseEnvelope(ciphertext)
			require.NoError(t, err)
			if _, ok := keyOf[owner.org]; !ok {
				keyOf[owner.org] = envelope.DataKeyID
			}
			require.Equal(t, keyOf[owner.org], envelope.DataKeyID, "one key seals the whole organization")

			identity := transcriptcrypto.Identity{ProjectID: owner.project, ChatID: owner.chat, MessageID: id}
			_, err = own.Decrypt(ctx, identity, ciphertext)
			require.NoError(t, err)
			_, err = foreign.Decrypt(ctx, identity, ciphertext)
			require.ErrorIs(t, err, orgencryption.ErrInvalidCiphertext, "the other organization's key must not open it")
		}
	}
	require.NotEqual(t, keyOf[first.org], keyOf[second.org], "each organization has its own key")
}

// A mix-up of two tenants must fail. Every query matches nothing for a wrong
// pair, so without the check the project would read as finished.
func TestBackfillRefusesAnotherOrganizationsProject(t *testing.T) {
	t.Parallel()
	f := setup(t, true)
	ctx := t.Context()
	second := f.addTenant(t)
	f.addMessages(t, &second, 2)
	transcripts := shadowTranscripts(t, f.store, second.project)

	_, err := transcripts.Backfill(ctx, f.org, second.project, uuid.Nil, uuid.Nil, MaxBackfillPage)
	require.ErrorIs(t, err, ErrNotOwned)
	_, err = transcripts.BackfillSlices(ctx, f.org, second.project, MaxBackfillPage)
	require.ErrorIs(t, err, ErrNotOwned)
	f.requireUntouched(t, second)
}

// Every query here must name both the project and the organization it is for.
// One that cannot says why, so adding an unscoped query is a decision that a
// reviewer sees.
func TestEveryQueryIsScopedToAProjectAndOrganization(t *testing.T) {
	t.Parallel()
	const (
		projectArg      = "@project_id"
		organizationArg = "@organization_id"
	)
	insertReason := "an insert: foreign keys tie the message to its project, and the caller checks every row's project"
	exempt := map[string]struct {
		missing []string
		reason  string
	}{
		"CanonicalJSON":               {missing: []string{projectArg, organizationArg}, reason: "reads no table"},
		"ListOrganizationCompletion":  {missing: []string{projectArg, organizationArg}, reason: "counts rows per organization for staff, over the organizations asked for, and reads no body or key"},
		"HasUnsealedMessages":         {missing: []string{organizationArg}, reason: "answers yes or no for one project"},
		"WriteChatMessage":            {missing: []string{organizationArg}, reason: "writes the row LockChatMessage locked for the project and organization"},
		"InsertChatMessages":          {missing: []string{organizationArg}, reason: insertReason},
		"InsertExternalChatMessage":   {missing: []string{organizationArg}, reason: insertReason},
		"UpsertCorrelatedChatMessage": {missing: []string{organizationArg}, reason: insertReason},
	}

	source, err := os.ReadFile("queries.sql")
	require.NoError(t, err)
	names := regexp.MustCompile(`(?m)^-- name: (\w+) :\w+$`)
	comments := regexp.MustCompile(`(?m)--.*$`)
	headers := names.FindAllSubmatchIndex(source, -1)
	require.NotEmpty(t, headers)

	seen := map[string]bool{}
	for i, header := range headers {
		end := len(source)
		if i+1 < len(headers) {
			end = headers[i+1][0]
		}
		name := string(source[header[2]:header[3]])
		body := comments.ReplaceAllString(string(source[header[1]:end]), "")
		seen[name] = true

		var missing []string
		for _, arg := range []string{projectArg, organizationArg} {
			if !regexp.MustCompile(arg + `\b`).MatchString(body) {
				missing = append(missing, arg)
			}
		}
		require.Equal(t, exempt[name].missing, missing, "%s must be scoped to %s, or be listed here with a reason", name, strings.Join([]string{projectArg, organizationArg}, " and "))
	}
	for name, e := range exempt {
		require.True(t, seen[name], "%s no longer exists", name)
		require.NotEmpty(t, e.reason)
	}
}
