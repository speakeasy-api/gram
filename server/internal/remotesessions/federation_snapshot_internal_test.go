package remotesessions

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/remotesessions/repo"
)

// baseFederatedClientSnapshotDigest is the digest of fixedFederatedClient's
// snapshot as encoded before remote session clients had session policy
// columns. Login challenges store a configuration version derived from this
// encoding, so a client with no session policy must keep encoding to the same
// bytes or callbacks that cross a deploy are rejected as configuration drift.
const baseFederatedClientSnapshotDigest = "c0da125f0dd39a41c752a57ec2f0c4f8d5c3bc410eab4de51e321c75324457a9"

func fixedFederatedClient() repo.RemoteSessionClient {
	at := pgtype.Timestamptz{Time: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC), Valid: true}
	return repo.RemoteSessionClient{
		ID:                      uuid.MustParse("00000000-0000-0000-0000-000000000001"),
		RemoteSessionIssuerID:   uuid.MustParse("00000000-0000-0000-0000-000000000002"),
		OrganizationID:          pgtype.Text{String: "org-fixture", Valid: true},
		ClientID:                "client-fixture",
		ClientSecretGeneration:  3,
		TokenEndpointAuthMethod: pgtype.Text{String: "client_secret_basic", Valid: true},
		Scope:                   []string{"openid", "email"},
		GrantTypes:              []string{"authorization_code", "refresh_token"},
		CredentialOwner:         "user",
		CreatedAt:               at,
		UpdatedAt:               at,
	}
}

func federatedClientSnapshotDigest(t *testing.T, client repo.RemoteSessionClient) string {
	t.Helper()
	encoded, err := json.Marshal(federatedClientSnapshot(client))
	require.NoError(t, err)
	digest := sha256.Sum256(encoded)
	return hex.EncodeToString(digest[:])
}

func TestFederatedClientSnapshotUnchangedWithoutSessionPolicy(t *testing.T) {
	t.Parallel()

	require.Equal(t, baseFederatedClientSnapshotDigest, federatedClientSnapshotDigest(t, fixedFederatedClient()))
}

func TestFederatedClientSnapshotIncludesConfiguredSessionPolicy(t *testing.T) {
	t.Parallel()

	client := fixedFederatedClient()
	client.SessionInactivityTimeoutSeconds = pgtype.Int4{Int32: 90 * 24 * 60 * 60, Valid: true}
	require.NotEqual(t, baseFederatedClientSnapshotDigest, federatedClientSnapshotDigest(t, client))

	client = fixedFederatedClient()
	client.SessionMaximumDurationSeconds = pgtype.Int4{Int32: 30 * 24 * 60 * 60, Valid: true}
	require.NotEqual(t, baseFederatedClientSnapshotDigest, federatedClientSnapshotDigest(t, client))
}
