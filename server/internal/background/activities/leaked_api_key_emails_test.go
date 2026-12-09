package activities_test

import (
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/auth"
	"github.com/speakeasy-api/gram/server/internal/background/activities"
	"github.com/speakeasy-api/gram/server/internal/email"
	"github.com/speakeasy-api/gram/server/internal/keys"
	keysrepo "github.com/speakeasy-api/gram/server/internal/keys/repo"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/testenv/testrepo"
	"github.com/speakeasy-api/gram/server/internal/thirdparty/loops"
	usersrepo "github.com/speakeasy-api/gram/server/internal/users/repo"
)

const (
	leakedKeyTestOrg       = "org-leaked-api-key-emails"
	leakedKeyTestAdmin     = "domain-health-admin@example.com"
	leakedKeyTestFoundURL  = "https://github.com/example/repo/blob/0000000/config.env"
	leakedKeyTestCreatorID = "leaked-key-creator"
	leakedKeyTestCreator   = "key-creator@example.com"
)

type leakedKeyFixture struct {
	conn     *pgxpool.Pool
	captured *captureLoopsClient
	sender   *activities.LeakedAPIKeyEmails
}

func newLeakedKeyFixture(t *testing.T) *leakedKeyFixture {
	t.Helper()
	conn, err := infra.CloneTestDatabase(t, "leaked_api_key_emails")
	require.NoError(t, err)
	require.Equal(t, leakedKeyTestAdmin, seedCustomDomainAdminRecipient(t, conn, leakedKeyTestOrg))

	captured := &captureLoopsClient{sent: nil, failNext: 0}
	emails := email.NewService(testenv.NewLogger(t), captured, email.NewTemplateIDs(map[string]string{
		"leaked_api_key_revoked": "leaked-api-key-revoked-test-id",
	}), true)
	return &leakedKeyFixture{
		conn:     conn,
		captured: captured,
		sender:   activities.NewLeakedAPIKeyEmails(testenv.NewLogger(t), conn, emails, customDomainTestOrgHosts(t)),
	}
}

// addMember adds a user to the test organization without any role.
func (f *leakedKeyFixture) addMember(t *testing.T, userID, address string) {
	t.Helper()
	_, err := usersrepo.New(f.conn).UpsertUser(t.Context(), usersrepo.UpsertUserParams{
		ID: userID, Email: address, DisplayName: "Key Creator", PhotoUrl: pgtype.Text{String: "", Valid: false}, Admin: false,
	})
	require.NoError(t, err)
	require.NoError(t, testrepo.New(f.conn).CreateOrganizationUserRelationshipFixture(t.Context(), testrepo.CreateOrganizationUserRelationshipFixtureParams{
		OrganizationID: leakedKeyTestOrg,
		UserID:         pgtype.Text{String: userID, Valid: true},
	}))
}

// revokedKey creates a key and revokes it the way the secret scanning route
// does. It returns the key and its plaintext token.
func (f *leakedKeyFixture) revokedKey(t *testing.T, creatorID string, projectID uuid.NullUUID) (keysrepo.ApiKey, string) {
	t.Helper()
	token, hash, prefix, err := auth.GenerateAPIKeyMaterial(auth.APIKeyPrefix("prod"))
	require.NoError(t, err)
	key, err := keysrepo.New(f.conn).CreateAPIKey(t.Context(), keysrepo.CreateAPIKeyParams{
		OrganizationID: leakedKeyTestOrg, ProjectID: projectID, CreatedByUserID: creatorID,
		Name: "CI deploy key", KeyPrefix: prefix, KeyHash: hash, Scopes: []string{"consumer"},
	})
	require.NoError(t, err)
	revoked, err := keysrepo.New(f.conn).RevokeLeakedAPIKeys(t.Context(), []string{hash})
	require.NoError(t, err)
	require.Len(t, revoked, 1)
	return key, token
}

func expectedLeakedKeySend(recipient string, key keysrepo.ApiKey) loops.SendTransactionalInput {
	return loops.SendTransactionalInput{
		TransactionalID: "leaked-api-key-revoked-test-id",
		Email:           recipient,
		DataVariables: map[string]string{
			"organization_name": "Test Org",
			"key_name":          "CI deploy key",
			"key_prefix":        key.KeyPrefix,
			"found_url":         leakedKeyTestFoundURL,
			"api_keys_url":      "https://app.example.com/" + leakedKeyTestOrg + "/api-keys",
		},
		AddToAudience:  false,
		IdempotencyKey: email.RecipientIdempotencyKey(recipient, "leaked-api-key-revoked", key.ID.String()),
	}
}

func TestLeakedAPIKeyEmails_EmailsAdminsAndCreatorOnce(t *testing.T) {
	t.Parallel()
	f := newLeakedKeyFixture(t)
	f.addMember(t, leakedKeyTestCreatorID, leakedKeyTestCreator)
	key, token := f.revokedKey(t, leakedKeyTestCreatorID, uuid.NullUUID{UUID: uuid.Nil, Valid: false})
	input := keys.LeakedAPIKeyEmail{OrganizationID: leakedKeyTestOrg, KeyID: key.ID.String(), FoundURL: leakedKeyTestFoundURL}

	require.NoError(t, f.sender.Send(t.Context(), input))
	want := []loops.SendTransactionalInput{
		expectedLeakedKeySend(leakedKeyTestAdmin, key),
		expectedLeakedKeySend(leakedKeyTestCreator, key),
	}
	require.Equal(t, want, f.captured.Sent())
	for _, sent := range f.captured.Sent() {
		for name, value := range sent.DataVariables {
			require.NotContainsf(t, value, token, "variable %s carries the token", name)
		}
	}

	// A retry sends with the same idempotency keys, so the provider delivers
	// each email once.
	require.NoError(t, f.sender.Send(t.Context(), input))
	require.Equal(t, append(want, want...), f.captured.Sent())
}

func TestLeakedAPIKeyEmails_RetryAfterAFailedSend(t *testing.T) {
	t.Parallel()
	f := newLeakedKeyFixture(t)
	key, _ := f.revokedKey(t, "custom-domain-health-admin", uuid.NullUUID{UUID: uuid.Nil, Valid: false})
	input := keys.LeakedAPIKeyEmail{OrganizationID: leakedKeyTestOrg, KeyID: key.ID.String(), FoundURL: leakedKeyTestFoundURL}

	f.captured.FailNext(1)
	require.Error(t, f.sender.Send(t.Context(), input), "a failed send is returned so the workflow retries")
	require.Empty(t, f.captured.Sent())

	require.NoError(t, f.sender.Send(t.Context(), input))
	// The creator is also the admin, so there is one email, not two.
	require.Equal(t, []loops.SendTransactionalInput{expectedLeakedKeySend(leakedKeyTestAdmin, key)}, f.captured.Sent())
}

func TestLeakedAPIKeyEmails_FormerMemberIsNotEmailed(t *testing.T) {
	t.Parallel()
	f := newLeakedKeyFixture(t)
	_, err := usersrepo.New(f.conn).UpsertUser(t.Context(), usersrepo.UpsertUserParams{
		ID: "former-member", Email: "former-member@example.com", DisplayName: "Former Member", PhotoUrl: pgtype.Text{String: "", Valid: false}, Admin: false,
	})
	require.NoError(t, err)
	key, _ := f.revokedKey(t, "former-member", uuid.NullUUID{UUID: uuid.Nil, Valid: false})

	require.NoError(t, f.sender.Send(t.Context(), keys.LeakedAPIKeyEmail{OrganizationID: leakedKeyTestOrg, KeyID: key.ID.String(), FoundURL: leakedKeyTestFoundURL}))
	require.Equal(t, []loops.SendTransactionalInput{expectedLeakedKeySend(leakedKeyTestAdmin, key)}, f.captured.Sent())
}

func TestLeakedAPIKeyEmails_UnknownKeySendsNothing(t *testing.T) {
	t.Parallel()
	f := newLeakedKeyFixture(t)
	require.NoError(t, f.sender.Send(t.Context(), keys.LeakedAPIKeyEmail{OrganizationID: leakedKeyTestOrg, KeyID: uuid.NewString(), FoundURL: leakedKeyTestFoundURL}))
	require.Empty(t, f.captured.Sent())
}
