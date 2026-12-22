//go:build demoseed_safety

package demoseed

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/aivendors"
	"github.com/speakeasy-api/gram/server/internal/aivendors/catalogseed"
	"github.com/speakeasy-api/gram/server/internal/assets/assetstest"
	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/demoseed/repo"
	"github.com/speakeasy-api/gram/server/internal/encryption"
	organizationsrepo "github.com/speakeasy-api/gram/server/internal/organizations/repo"
	"github.com/speakeasy-api/gram/server/internal/orgencryption"
	"github.com/speakeasy-api/gram/server/internal/orgencryption/orgencryptiontest"
	orgrepo "github.com/speakeasy-api/gram/server/internal/orgencryption/repo"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/clientsecrets"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/clientsecrets/clientsecretstest"
	remotesessionsrepo "github.com/speakeasy-api/gram/server/internal/remotesessions/repo"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/upstreamtokens"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/upstreamtokens/upstreamtokenstest"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/testenv/testrepo"
	"github.com/speakeasy-api/gram/server/internal/thirdparty/gcp/gcpauth"
)

// oauthUseCases are the use cases whose values the seed stores.
var oauthUseCases = []orgencryption.UseCase{orgencryption.UseCaseOAuthClientSecrets, orgencryption.UseCaseOAuthSessionTokens}

// testEncryption is the seed's value stores as a process with organization
// encryption builds them: they seal every OAuth value under the
// organization's key and create that key on the organization's first write,
// over the organization encryption fixture every helper for db shares, so
// value stores built later over db open what they stored.
func testEncryption(t *testing.T, db *pgxpool.Pool, platform *encryption.Client) Encryption {
	t.Helper()

	return Encryption{ClientSecrets: clientsecretstest.New(t, db, platform), Tokens: upstreamtokenstest.New(t, db, platform)}
}

// existingKeyEncryption is the seed's value stores as `gram demo-seed` builds
// them in a deployment: they open the organization's managed key as their own
// identity and cannot create keys, so they refuse to write for an
// organization without one. Each call starts with empty caches.
func existingKeyEncryption(t *testing.T, db *pgxpool.Pool, keys *orgencryptiontest.Fixture) Encryption {
	t.Helper()

	logger := testenv.NewLogger(t)
	platform := testenv.NewEncryptionClient(t)
	cfg := keys.Keys
	cfg.OpenManagedKeysAsOwnIdentity = true
	service, err := orgencryption.NewService(logger, db, gcpauth.NewIdentity(gcpauth.NewStubResolver()), keys.KMS.Clients, cfg)
	require.NoError(t, err)
	transitions := orgencryption.NewTransitions(logger, db, audit.NewLogger(), nil, orgencryption.TransitionsConfig{ClearSettleDelay: 0})
	cipher := orgencryption.NewCipher(logger, platform, service, transitions)

	return Encryption{ClientSecrets: clientsecrets.New(logger, cipher, platform), Tokens: upstreamtokens.New(logger, cipher)}
}

// seedPostgresWith applies the tenant's Postgres seed with enc storing its
// OAuth values.
func seedPostgresWith(ctx context.Context, t *testing.T, db *pgxpool.Pool, spec Spec, enc Encryption) {
	t.Helper()

	require.NoError(t, catalogseed.EnsureCatalog(ctx, db))
	_, err := seedPostgres(ctx, testenv.NewLogger(t), db, assetstest.NewTestBlobStore(t), enc, testAssistantIssuerURL, testServerURL, spec, aivendors.CompiledSnapshot(), time.Time{})
	require.NoError(t, err)
}

// countClientSecretsUnderPlatformKey counts the tenant's client secrets the
// postflight would fail on.
func countClientSecretsUnderPlatformKey(ctx context.Context, t *testing.T, db *pgxpool.Pool, orgID string) int64 {
	t.Helper()

	n, err := repo.New(db).PostflightCountOAuthClientSecretsUnderPlatformKey(ctx, orgID)
	require.NoError(t, err)

	return n
}

// The seed stores client secrets and session tokens under the organization's
// key, which its first write creates, and value stores built afresh over the
// same database open them. A reseed reuses the organization's key and data
// keys.
func TestSeedStoresOAuthValuesUnderTheOrganizationKey(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	db, err := infra.CloneTestDatabase(t, "testdb")
	require.NoError(t, err)
	spec := DefaultSpec()

	platform := testenv.NewEncryptionClient(t)
	seedPostgresWith(ctx, t, db, spec, testEncryption(t, db, platform))
	s := &seeder{spec: spec}
	remote := remotesessionsrepo.New(db)
	issuer, err := remote.GetRemoteSessionIssuerByIDProjectOwned(ctx, remotesessionsrepo.GetRemoteSessionIssuerByIDProjectOwnedParams{
		ID:        s.det("ema-vendor-wiki"),
		ProjectID: uuid.NullUUID{UUID: s.projectID(), Valid: true},
	})
	require.NoError(t, err)
	headers, err := remote.ListIssuerHeaders(ctx, issuer.ID)
	require.NoError(t, err)
	require.Len(t, headers, 1)
	require.Equal(t, issuer.Issuer, headers[0].IssuerUrl)
	value, err := testEncryption(t, db, platform).ClientSecrets.OpenIssuerHeader(ctx, db, headers[0].OrganizationID, headers[0].ValueOrgEncrypted)
	require.NoError(t, err)
	require.Equal(t, "demo-workspace", value)

	q := orgrepo.New(db)
	config, err := q.GetOrganizationEncryptionConfig(ctx, spec.OrgID)
	require.NoError(t, err, "the seed's first write creates the organization's key")
	dataKeys, err := q.ListReadableDataEncryptionKeys(ctx, spec.OrgID)
	require.NoError(t, err)
	require.Len(t, dataKeys, len(oauthUseCases))
	require.Zero(t, countClientSecretsUnderPlatformKey(ctx, t, db, spec.OrgID), "no client secret is stored under the platform key")
	requireSeededValuesOpen(ctx, t, db, testEncryption(t, db, testenv.NewEncryptionClient(t)))

	seedPostgresWith(ctx, t, db, spec, testEncryption(t, db, testenv.NewEncryptionClient(t)))

	reseededConfig, err := q.GetOrganizationEncryptionConfig(ctx, spec.OrgID)
	require.NoError(t, err)
	require.Equal(t, config.ID, reseededConfig.ID, "a reseed reuses the organization's encryption configuration")
	require.Equal(t, config.KekExternalKeyID, reseededConfig.KekExternalKeyID, "a reseed reuses the organization's key")
	reseededDataKeys, err := q.ListReadableDataEncryptionKeys(ctx, spec.OrgID)
	require.NoError(t, err)
	require.Equal(t, dataKeys, reseededDataKeys, "a reseed reuses the organization's data keys")
	require.Zero(t, countClientSecretsUnderPlatformKey(ctx, t, db, spec.OrgID))
	requireSeededValuesOpen(ctx, t, db, testEncryption(t, db, testenv.NewEncryptionClient(t)))
}

// A seed that cannot create keys, as `gram demo-seed` runs in a deployment,
// refuses to write for an organization without one: it fails before its
// transaction and creates no key.
func TestSeedWithoutAProvisionerRefusesOrganizationsWithoutAKey(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	db, err := infra.CloneTestDatabase(t, "testdb")
	require.NoError(t, err)
	spec := DefaultSpec()
	require.NoError(t, catalogseed.EnsureCatalog(ctx, db))

	_, err = seedPostgres(ctx, testenv.NewLogger(t), db, assetstest.NewTestBlobStore(t), existingKeyEncryption(t, db, orgencryptiontest.Shared(t, db)), testAssistantIssuerURL, testServerURL, spec, aivendors.CompiledSnapshot(), time.Time{})
	require.ErrorIs(t, err, orgencryption.ErrNotProvisioned)

	_, err = orgrepo.New(db).GetOrganizationEncryptionConfig(ctx, spec.OrgID)
	require.ErrorIs(t, err, pgx.ErrNoRows, "the seed creates no key")
}

// The postflight fails the run when a client of the tenant holds a client
// secret under the platform key, which only global clients may.
func TestPostflightFailsOnClientSecretsUnderThePlatformKey(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	db, err := infra.CloneTestDatabase(t, "testdb")
	require.NoError(t, err)
	spec := DefaultSpec()
	platform := testenv.NewEncryptionClient(t)
	seedPostgresWith(ctx, t, db, spec, testEncryption(t, db, platform))

	s := &seeder{spec: spec, catalog: aivendors.CompiledSnapshot(), q: repo.New(db)}
	require.NoError(t, s.postflightEncryption(ctx))

	client, err := remotesessionsrepo.New(db).GetRemoteSessionClientRowFixture(ctx, s.det("remote-identity-client-jamf-pro"))
	require.NoError(t, err)
	require.True(t, client.ProjectID.Valid, "the fixture query updates a project client")
	secret, err := platform.Encrypt([]byte(demoInertClientSecret))
	require.NoError(t, err)
	require.NoError(t, testrepo.New(db).SetPreparationFixtureClientSecret(ctx, testrepo.SetPreparationFixtureClientSecretParams{
		Secret: conv.ToPGText(secret), ID: client.ID, ProjectID: client.ProjectID,
	}))

	require.EqualValues(t, 1, countClientSecretsUnderPlatformKey(ctx, t, db, spec.OrgID))
	require.ErrorContains(t, s.postflightEncryption(ctx), "1 seeded client secrets are stored under the platform key")
}

// A run that fails before its transaction leaves an existing organization
// row's metadata as it was.
func TestPrepareEncryptionLeavesExistingOrganizationMetadata(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	db, err := infra.CloneTestDatabase(t, "testdb")
	require.NoError(t, err)
	spec := DefaultSpec()
	enc := existingKeyEncryption(t, db, orgencryptiontest.Shared(t, db))

	require.ErrorIs(t, prepareEncryption(ctx, db, enc, spec), orgencryption.ErrNotProvisioned, "stores that cannot create keys cannot write for an organization without one")
	org, err := organizationsrepo.New(db).GetOrganizationMetadata(ctx, spec.OrgID)
	require.NoError(t, err, "the organization row is committed before the stores are asked")
	require.Equal(t, spec.OrgName, org.Name)

	renamed := spec
	renamed.OrgName = spec.OrgName + " (renamed)"
	require.ErrorIs(t, prepareEncryption(ctx, db, enc, renamed), orgencryption.ErrNotProvisioned)

	org, err = organizationsrepo.New(db).GetOrganizationMetadata(ctx, spec.OrgID)
	require.NoError(t, err)
	require.Equal(t, spec.OrgName, org.Name)
}

// dataKeyWrap is a data key wrap without its access bookkeeping.
type dataKeyWrap struct {
	dataKeyID  string
	wrapID     string
	wrappedKey []byte
	keyVersion string
}

// listDataKeyWraps lists the organization's data key wraps under one key.
func listDataKeyWraps(ctx context.Context, t *testing.T, db *pgxpool.Pool, organizationID string, keyID uuid.UUID) []dataKeyWrap {
	t.Helper()

	rows, err := orgrepo.New(db).ListDataEncryptionKeyWrapsForKey(ctx, orgrepo.ListDataEncryptionKeyWrapsForKeyParams{ExternalKeyID: keyID, OrganizationID: organizationID})
	require.NoError(t, err)
	wraps := make([]dataKeyWrap, 0, len(rows))
	for _, row := range rows {
		wraps = append(wraps, dataKeyWrap{dataKeyID: row.DataEncryptionKey.ID.String(), wrapID: row.WrapID.UUID.String(), wrappedKey: row.WrappedKey, keyVersion: row.ExternalKeyVersion.String})
	}

	return wraps
}

// requireSeededValuesOpen asserts a seeded client secret and session token of
// the demo tenant open through enc.
func requireSeededValuesOpen(ctx context.Context, t *testing.T, db *pgxpool.Pool, enc Encryption) {
	t.Helper()

	s := &seeder{spec: DefaultSpec(), catalog: aivendors.CompiledSnapshot()}
	client, err := remotesessionsrepo.New(db).GetRemoteSessionClientRowFixture(ctx, s.det("remote-identity-client-jamf-pro"))
	require.NoError(t, err)
	secret, err := enc.ClientSecrets.Open(ctx, db, clientsecrets.OwnerOf(client.OrganizationID, client.ProjectID), clientsecrets.Stored(client.ClientSecretEncrypted, client.ClientSecretOrgEncrypted))
	require.NoError(t, err)
	require.Equal(t, demoInertClientSecret, secret)

	session, err := remotesessionsrepo.New(db).GetRemoteSessionRowFixture(ctx, s.det("attachment-session"))
	require.NoError(t, err)
	token, err := enc.Tokens.Open(ctx, db, session.OrganizationID, upstreamtokens.RemoteSessionAccessToken, upstreamtokens.Stored(session.AccessTokenOrgEncrypted))
	require.NoError(t, err)
	require.NotEmpty(t, token, "the fixture servers may replace the seeded placeholder with a fixture token")
}
