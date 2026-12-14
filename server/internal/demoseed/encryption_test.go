//go:build demoseed_safety

package demoseed

import (
	"context"
	"crypto/sha256"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/aivendors"
	"github.com/speakeasy-api/gram/server/internal/aivendors/catalogseed"
	"github.com/speakeasy-api/gram/server/internal/assets/assetstest"
	"github.com/speakeasy-api/gram/server/internal/audit"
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
	"github.com/speakeasy-api/gram/server/internal/thirdparty/gcp/gcpauth"
)

// oauthUseCases are the use cases whose values the seed stores.
var oauthUseCases = []orgencryption.UseCase{orgencryption.UseCaseOAuthClientSecrets, orgencryption.UseCaseOAuthSessionTokens}

// platformKeyEncryption is the seed's value stores in a process without
// organization encryption, as tests and previews run: organizations in
// platform_key work and any other state fails closed.
func platformKeyEncryption(t *testing.T, db *pgxpool.Pool, platform *encryption.Client) Encryption {
	t.Helper()

	return Encryption{ClientSecrets: clientsecretstest.New(t, db, platform), Tokens: upstreamtokenstest.New(t, db, platform), PinMissingTransitionsToPlatformKey: false}
}

// orgKeyEncryption is the seed's value stores in a process with organization
// encryption over the local KMS stand-in, as the server builds them: an
// organization without a transition row starts in org_kms on its first OAuth
// write.
func orgKeyEncryption(t *testing.T, db *pgxpool.Pool, keys *orgencryptiontest.Fixture) (Encryption, *orgencryption.Transitions) {
	t.Helper()

	logger := testenv.NewLogger(t)
	platform := testenv.NewEncryptionClient(t)
	transitions := orgencryption.NewTransitions(logger, db, audit.NewLogger(), keys.Provisioner, orgencryption.TransitionsConfig{ClearSettleDelay: 0})
	starter, err := orgencryption.NewFirstWriteStarter(logger, transitions, oauthUseCaseStores(db), testenv.NewMeterProvider(t))
	require.NoError(t, err)
	cipher := orgencryption.NewCipher(logger, platform, keys.Service, transitions).WithFirstWriteStarter(starter)

	return Encryption{ClientSecrets: clientsecrets.New(logger, cipher, platform), Tokens: upstreamtokens.New(logger, cipher, platform), PinMissingTransitionsToPlatformKey: false}, transitions
}

// existingKeyEncryption is the seed's value stores as `gram demo-seed` builds
// them in a deployment: they open the organization's managed key as their own
// identity, cannot create keys or start transitions, and pin organizations
// without transitions to platform_key. Each call starts with empty caches.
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

	return Encryption{ClientSecrets: clientsecrets.New(logger, cipher, platform), Tokens: upstreamtokens.New(logger, cipher, platform), PinMissingTransitionsToPlatformKey: true}
}

// oauthUseCaseStores reach every value of the OAuth use cases.
func oauthUseCaseStores(db *pgxpool.Pool) []orgencryption.UseCaseStores {
	return []orgencryption.UseCaseStores{
		{UseCase: orgencryption.UseCaseOAuthClientSecrets, Stores: []orgencryption.CopyStore{clientsecrets.NewCopyStore(db)}},
		{UseCase: orgencryption.UseCaseOAuthSessionTokens, Stores: upstreamtokens.CopyStores(db)},
	}
}

// seedPostgresWith applies the tenant's Postgres seed with enc storing its
// OAuth values.
func seedPostgresWith(ctx context.Context, t *testing.T, db *pgxpool.Pool, spec Spec, enc Encryption) {
	t.Helper()

	require.NoError(t, catalogseed.EnsureCatalog(ctx, db))
	_, err := seedPostgres(ctx, testenv.NewLogger(t), db, assetstest.NewTestBlobStore(t), enc, testAssistantIssuerURL, testServerURL, spec, aivendors.CompiledSnapshot(), time.Time{})
	require.NoError(t, err)
}

// requireOAuthCopies asserts how many of the tenant's values of each OAuth use
// case hold a platform-key copy and wait for an organization-key copy, and
// returns how many values each holds.
func requireOAuthCopies(ctx context.Context, t *testing.T, db *pgxpool.Pool, orgID string, wantPlatformCopies, wantWaiting func(values int64) int64) {
	t.Helper()

	for _, move := range oauthUseCaseStores(db) {
		counts, err := orgencryption.CountStores(ctx, orgID, move.Stores)
		require.NoError(t, err)
		require.Positive(t, counts.Values, "%s: the seed stores values", move.UseCase)
		require.Equal(t, wantPlatformCopies(counts.Values), counts.PlatformCopies, "%s: platform-key copies", move.UseCase)
		require.Equal(t, wantWaiting(counts.Values), counts.Waiting, "%s: values waiting for an organization-key copy", move.UseCase)
		require.Zero(t, counts.Unreadable, "%s: unreadable values", move.UseCase)
	}
}

func none(int64) int64       { return 0 }
func all(values int64) int64 { return values }

// On a database where the tenant has no transition rows, the seed starts both
// OAuth use cases in org_kms before its transaction and stores organization-key
// copies only. A reseed reuses the organization's key and data keys.
func TestSeedStartsOAuthUseCasesInOrgKMS(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	db, err := infra.CloneTestDatabase(t, "testdb")
	require.NoError(t, err)
	spec := DefaultSpec()
	keys := orgencryptiontest.New(t, db)
	enc, _ := orgKeyEncryption(t, db, keys)

	seedPostgresWith(ctx, t, db, spec, enc)

	q := orgrepo.New(db)
	for _, useCase := range oauthUseCases {
		transition, err := q.GetEncryptionTransition(ctx, orgrepo.GetEncryptionTransitionParams{OrganizationID: spec.OrgID, UseCase: string(useCase)})
		require.NoError(t, err, useCase)
		require.Equal(t, string(orgencryption.TransitionStateOrgKMS), transition.State, useCase)
	}
	requireOAuthCopies(ctx, t, db, spec.OrgID, none, none)

	config, err := q.GetOrganizationEncryptionConfig(ctx, spec.OrgID)
	require.NoError(t, err)
	dataKeys, err := q.ListReadableDataEncryptionKeys(ctx, spec.OrgID)
	require.NoError(t, err)
	require.Len(t, dataKeys, len(oauthUseCases))

	seedPostgresWith(ctx, t, db, spec, enc)

	reseededConfig, err := q.GetOrganizationEncryptionConfig(ctx, spec.OrgID)
	require.NoError(t, err)
	require.Equal(t, config.ID, reseededConfig.ID, "a reseed reuses the organization's encryption configuration")
	require.Equal(t, config.KekExternalKeyID, reseededConfig.KekExternalKeyID, "a reseed reuses the organization's key")
	reseededDataKeys, err := q.ListReadableDataEncryptionKeys(ctx, spec.OrgID)
	require.NoError(t, err)
	require.Equal(t, dataKeys, reseededDataKeys, "a reseed reuses the organization's data keys")
	requireOAuthCopies(ctx, t, db, spec.OrgID, none, none)

	s := &seeder{spec: spec, catalog: aivendors.CompiledSnapshot()}
	client, err := remotesessionsrepo.New(db).GetRemoteSessionClientRowFixture(ctx, s.det("remote-identity-client-jamf-pro"))
	require.NoError(t, err)
	secret, err := enc.ClientSecrets.Open(ctx, db, clientsecrets.OwnerOf(client.OrganizationID, client.ProjectID), clientsecrets.Stored(client.ClientSecretEncrypted, client.ClientSecretOrgEncrypted))
	require.NoError(t, err)
	require.Equal(t, demoInertClientSecret, secret)
}

// An organization whose OAuth use cases stay in platform_key, as the demo
// organization's do until someone enrolls it, keeps platform-key copies only,
// and the seed creates no key for it.
func TestSeedKeepsPlatformKeyOrganizationsOnThePlatformKey(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	db, err := infra.CloneTestDatabase(t, "testdb")
	require.NoError(t, err)
	spec := DefaultSpec()
	seedPostgresWith(ctx, t, db, spec, platformKeyEncryption(t, db, testenv.NewEncryptionClient(t)))

	q := orgrepo.New(db)
	for _, useCase := range oauthUseCases {
		_, err := q.CreateEncryptionTransition(ctx, orgrepo.CreateEncryptionTransitionParams{
			OrganizationID: spec.OrgID, UseCase: string(useCase), State: string(orgencryption.TransitionStatePlatformKey), PlatformCopiesClearedAt: pgtype.Timestamptz{},
		})
		require.NoError(t, err, useCase)
	}
	enc, _ := orgKeyEncryption(t, db, orgencryptiontest.New(t, db))

	seedPostgresWith(ctx, t, db, spec, enc)

	requireOAuthCopies(ctx, t, db, spec.OrgID, all, all)
	_, err = q.GetOrganizationEncryptionConfig(ctx, spec.OrgID)
	require.ErrorIs(t, err, pgx.ErrNoRows, "an organization in platform_key gets no key")
}

// An organization enrolled in both OAuth use cases gets both copies of every
// value on a reseed, so nothing waits for the backfill, and the records of
// values the backfill could not read go with the values they named.
func TestSeedWritesBothCopiesInDualWrite(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	db, err := infra.CloneTestDatabase(t, "testdb")
	require.NoError(t, err)
	spec := DefaultSpec()
	seedPostgresWith(ctx, t, db, spec, platformKeyEncryption(t, db, testenv.NewEncryptionClient(t)))

	enc, transitions := orgKeyEncryption(t, db, orgencryptiontest.New(t, db))
	for _, useCase := range oauthUseCases {
		transition, err := transitions.Enroll(ctx, spec.OrgID, useCase, orgencryption.SystemActor())
		require.NoError(t, err, useCase)
		require.Equal(t, orgencryption.TransitionStateDualWrite, transition.State, useCase)
	}
	requireOAuthCopies(ctx, t, db, spec.OrgID, all, all)

	s := &seeder{spec: spec, catalog: aivendors.CompiledSnapshot()}
	jamfClient := s.det("remote-identity-client-jamf-pro").String()
	unreadable := orgrepo.UpsertEncryptionUnreadableValueParams{
		OrganizationID:           spec.OrgID,
		UseCase:                  string(orgencryption.UseCaseOAuthClientSecrets),
		SourceColumn:             clientsecrets.Columns.PlatformColumn,
		RowID:                    jamfClient,
		PlatformCiphertextSha256: sha256.New().Sum(nil),
		ErrorCode:                "ENC-5",
	}
	require.NoError(t, orgrepo.New(db).UpsertEncryptionUnreadableValue(ctx, unreadable))

	seedPostgresWith(ctx, t, db, spec, enc)

	requireOAuthCopies(ctx, t, db, spec.OrgID, all, none)
	_, err = orgrepo.New(db).GetEncryptionUnreadableValue(ctx, orgrepo.GetEncryptionUnreadableValueParams{
		OrganizationID: spec.OrgID, UseCase: unreadable.UseCase, SourceColumn: unreadable.SourceColumn, RowID: jamfClient,
	})
	require.ErrorIs(t, err, pgx.ErrNoRows, "the reseed drops the record of the value it replaced")
}

// The postflight counts every value its organization's transition state would
// not have written: values with platform-key copies only fail it in dual_write
// and org_kms, cleared or not, and pass it in platform_key.
func TestPostflightCountsValuesNotStoredAsTheirStateWrites(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	db, err := infra.CloneTestDatabase(t, "testdb")
	require.NoError(t, err)
	spec := DefaultSpec()
	seedPostgresWith(ctx, t, db, spec, platformKeyEncryption(t, db, testenv.NewEncryptionClient(t)))

	count := func() int64 {
		t.Helper()
		n, err := repo.New(db).PostflightCountOAuthValuesMissingStateCopies(ctx, spec.OrgID)
		require.NoError(t, err)
		return n
	}
	require.Zero(t, count(), "without transition rows the platform-key copies are what the state writes")

	q := orgrepo.New(db)
	for _, useCase := range oauthUseCases {
		_, err := q.CreateEncryptionTransition(ctx, orgrepo.CreateEncryptionTransitionParams{
			OrganizationID: spec.OrgID, UseCase: string(useCase), State: string(orgencryption.TransitionStateDualWrite), PlatformCopiesClearedAt: pgtype.Timestamptz{},
		})
		require.NoError(t, err, useCase)
	}
	missing := count()
	require.Positive(t, missing, "dual_write writes organization-key copies too")

	advance := func(useCase orgencryption.UseCase, generation int64, state orgencryption.TransitionState, clearPlatformCopies bool) int64 {
		t.Helper()
		row, err := q.UpdateEncryptionTransitionState(ctx, orgrepo.UpdateEncryptionTransitionStateParams{
			State: string(state), OrganizationID: spec.OrgID, UseCase: string(useCase), Generation: generation,
		})
		require.NoError(t, err, useCase)
		if clearPlatformCopies {
			_, err = q.MarkEncryptionTransitionPlatformCopiesCleared(ctx, orgrepo.MarkEncryptionTransitionPlatformCopiesClearedParams{
				OrganizationID: spec.OrgID, UseCase: string(useCase), Generation: row.Generation,
			})
			require.NoError(t, err, useCase)
		}
		return row.Generation
	}

	generations := make(map[orgencryption.UseCase]int64, len(oauthUseCases))
	for _, useCase := range oauthUseCases {
		transition, err := q.GetEncryptionTransition(ctx, orgrepo.GetEncryptionTransitionParams{OrganizationID: spec.OrgID, UseCase: string(useCase)})
		require.NoError(t, err, useCase)
		generations[useCase] = advance(useCase, transition.Generation, orgencryption.TransitionStateOrgKMS, false)
	}
	require.Equal(t, missing, count(), "org_kms reads organization-key copies only")

	for _, useCase := range oauthUseCases {
		generations[useCase] = advance(useCase, generations[useCase], orgencryption.TransitionStateOrgKMS, true)
	}
	require.Equal(t, missing, count(), "cleared org_kms reads organization-key copies only")

	for _, useCase := range oauthUseCases {
		advance(useCase, generations[useCase], orgencryption.TransitionStatePlatformKey, false)
	}
	require.Zero(t, count(), "platform_key reads the platform-key copies")
}

// A seed that cannot start transitions pins a tenant without them to
// platform_key, so the product's first OAuth write does not start one under a
// key the seed has no access to, and creates no key.
func TestSeedPinsOrganizationsWithoutTransitionsWhenItCannotStartThem(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	db, err := infra.CloneTestDatabase(t, "testdb")
	require.NoError(t, err)
	spec := DefaultSpec()

	seedPostgresWith(ctx, t, db, spec, existingKeyEncryption(t, db, orgencryptiontest.New(t, db)))

	q := orgrepo.New(db)
	for _, useCase := range oauthUseCases {
		transition, err := q.GetEncryptionTransition(ctx, orgrepo.GetEncryptionTransitionParams{OrganizationID: spec.OrgID, UseCase: string(useCase)})
		require.NoError(t, err, useCase)
		require.Equal(t, string(orgencryption.TransitionStatePlatformKey), transition.State, useCase)
	}
	requireOAuthCopies(ctx, t, db, spec.OrgID, all, all)
	_, err = q.GetOrganizationEncryptionConfig(ctx, spec.OrgID)
	require.ErrorIs(t, err, pgx.ErrNoRows, "the seed creates no key")
}

// A run that fails before its transaction leaves an existing organization
// row's metadata as it was.
func TestPrepareEncryptionLeavesExistingOrganizationMetadata(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	db, err := infra.CloneTestDatabase(t, "testdb")
	require.NoError(t, err)
	spec := DefaultSpec()
	seedPostgresWith(ctx, t, db, spec, platformKeyEncryption(t, db, testenv.NewEncryptionClient(t)))

	renamed := spec
	renamed.OrgName = spec.OrgName + " (renamed)"
	enc := platformKeyEncryption(t, db, testenv.NewEncryptionClient(t))
	keys := orgencryptiontest.New(t, db)
	transitions := orgencryption.NewTransitions(testenv.NewLogger(t), db, audit.NewLogger(), keys.Provisioner, orgencryption.TransitionsConfig{ClearSettleDelay: 0})
	_, err = transitions.Enroll(ctx, spec.OrgID, orgencryption.UseCaseOAuthClientSecrets, orgencryption.SystemActor())
	require.NoError(t, err)

	require.Error(t, prepareEncryption(ctx, db, enc, renamed), "platform-key stores cannot write for an enrolled organization")

	org, err := organizationsrepo.New(db).GetOrganizationMetadata(ctx, spec.OrgID)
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
	token, err := enc.Tokens.Open(ctx, db, session.OrganizationID, upstreamtokens.RemoteSessionAccessToken, upstreamtokens.Stored(session.AccessTokenEncrypted, session.AccessTokenOrgEncrypted))
	require.NoError(t, err)
	require.NotEmpty(t, token, "the fixture servers may replace the seeded placeholder with a fixture token")
}
