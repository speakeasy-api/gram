package mcpregistry

import (
	"encoding/json"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/speakeasy-api/gram/server/internal/mcpregistry/repo"
	"github.com/stretchr/testify/require"
)

func insertDiscoverable(t *testing.T, s *Service, db *pgxpool.Pool, name string) {
	t.Helper()
	data, err := json.Marshal(map[string]any{"server": map[string]any{"name": name, "version": "1", "description": "synthetic record"}})
	require.NoError(t, err)
	require.Empty(t, s.validator.Validate(data))
	require.NoError(t, repo.New(db).InsertRegistryEntryFixture(t.Context(), repo.InsertRegistryEntryFixtureParams{ID: uuid.New(), Data: data, Published: true}))
}

func insertGlobalIssuer(t *testing.T, db *pgxpool.Pool, slug string) uuid.UUID {
	t.Helper()
	id, err := repo.New(db).InsertGlobalIssuerFixture(t.Context(), repo.InsertGlobalIssuerFixtureParams{Slug: slug, Issuer: "https://" + slug + ".example.test"})
	require.NoError(t, err)
	return id
}

func insertGlobalClient(t *testing.T, db *pgxpool.Pool, issuer uuid.UUID, deleted bool) {
	t.Helper()
	insertGlobalClientWith(t, db, issuer, deleted, "", "")
}

func insertGlobalClientWith(t *testing.T, db *pgxpool.Pool, issuer uuid.UUID, deleted bool, method, encryptedSecret string) {
	t.Helper()
	require.NoError(t, repo.New(db).InsertGlobalIssuerClientFixture(t.Context(), repo.InsertGlobalIssuerClientFixtureParams{
		RemoteSessionIssuerID:   issuer,
		Deleted:                 deleted,
		TokenEndpointAuthMethod: pgtype.Text{String: method, Valid: method != ""},
		ClientSecretEncrypted:   pgtype.Text{String: encryptedSecret, Valid: encryptedSecret != ""},
	}))
}

func TestDiscoveryHidesEntriesMissingARequiredSecret(t *testing.T) {
	t.Parallel()
	ctx, s, db := newTestService(t)
	slots := map[string][]SecretSlot{
		"io.example/needs-vendor": {{Key: "oauth_client", Description: "x", Required: true, Kind: SecretKindOAuthClient, Issuer: "vendor"}},
		"io.example/optional":     {{Key: "oauth_client", Description: "x", Required: false, Kind: SecretKindOAuthClient, Issuer: "other"}},
	}
	s.WithSecretSlots(func(name string) []SecretSlot { return slots[name] })
	for _, name := range []string{"io.example/needs-vendor", "io.example/optional", "io.example/plain"} {
		insertDiscoverable(t, s, db, name)
	}

	names := func() []string {
		t.Helper()
		page, err := s.Discover(ctx, DiscoveryOptions{})
		require.NoError(t, err)
		var out []string
		for _, record := range page.Records {
			var body struct {
				Server struct {
					Name string `json:"name"`
				} `json:"server"`
			}
			require.NoError(t, json.Unmarshal(record, &body))
			out = append(out, body.Server.Name)
		}
		return out
	}

	require.ElementsMatch(t, []string{"io.example/optional", "io.example/plain"}, names())
	_, err := s.LookupDiscoveryVersion(ctx, "io.example/needs-vendor", "latest", false)
	require.ErrorIs(t, err, ErrNotFound)

	// An issuer without a live global client is not enough.
	issuer := insertGlobalIssuer(t, db, "vendor")
	insertGlobalClient(t, db, issuer, true)
	require.ElementsMatch(t, []string{"io.example/optional", "io.example/plain"}, names())

	insertGlobalClient(t, db, issuer, false)
	require.ElementsMatch(t, []string{"io.example/needs-vendor", "io.example/optional", "io.example/plain"}, names())
	_, err = s.LookupDiscoveryVersion(ctx, "io.example/needs-vendor", "latest", false)
	require.NoError(t, err)

	statuses, err := s.SecretSlotStatuses(ctx, "io.example/needs-vendor")
	require.NoError(t, err)
	require.Len(t, statuses, 1)
	require.True(t, statuses[0].Set)
}

func TestMissingRequiredSecretsReportsOnlyUnsetRequiredSlots(t *testing.T) {
	t.Parallel()
	ctx, _, db := newTestService(t)
	required := SecretSlot{Key: "oauth_client", Description: "x", Required: true, Kind: SecretKindOAuthClient, Issuer: "vendor"}
	optional := SecretSlot{Key: "later", Description: "x", Required: false, Kind: SecretKindOAuthClient, Issuer: "vendor"}

	missing, err := MissingRequiredSecrets(ctx, db, []SecretSlot{required, optional})
	require.NoError(t, err)
	require.Equal(t, []SecretSlot{required}, missing)

	insertGlobalClient(t, db, insertGlobalIssuer(t, db, "vendor"), false)
	missing, err = MissingRequiredSecrets(ctx, db, []SecretSlot{required, optional})
	require.NoError(t, err)
	require.Empty(t, missing)
}

func TestConfidentialGlobalClientNeedsASecret(t *testing.T) {
	t.Parallel()
	ctx, _, db := newTestService(t)
	slot := SecretSlot{Key: "oauth_client", Description: "x", Required: true, Kind: SecretKindOAuthClient, Issuer: "vendor"}
	issuer := insertGlobalIssuer(t, db, "vendor")

	// Sign-in refuses a confidential client with no secret, so it doesn't count.
	insertGlobalClientWith(t, db, issuer, false, "client_secret_basic", "")
	missing, err := MissingRequiredSecrets(ctx, db, []SecretSlot{slot})
	require.NoError(t, err)
	require.Equal(t, []SecretSlot{slot}, missing)

	insertGlobalClientWith(t, db, issuer, false, "client_secret_post", "sealed")
	missing, err = MissingRequiredSecrets(ctx, db, []SecretSlot{slot})
	require.NoError(t, err)
	require.Empty(t, missing)
}

func TestPublicGlobalClientSetsTheSlot(t *testing.T) {
	t.Parallel()
	ctx, _, db := newTestService(t)
	slot := SecretSlot{Key: "oauth_client", Description: "x", Required: true, Kind: SecretKindOAuthClient, Issuer: "vendor"}
	insertGlobalClientWith(t, db, insertGlobalIssuer(t, db, "vendor"), false, "none", "")
	missing, err := MissingRequiredSecrets(ctx, db, []SecretSlot{slot})
	require.NoError(t, err)
	require.Empty(t, missing)
}
