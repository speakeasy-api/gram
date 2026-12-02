package aiproviderkeys_test

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	aiintegrationsrepo "github.com/speakeasy-api/gram/server/internal/aiintegrations/repo"
	"github.com/speakeasy-api/gram/server/internal/aiproviderkeys"
	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/encryption"
	orgrepo "github.com/speakeasy-api/gram/server/internal/organizations/repo"
	"github.com/speakeasy-api/gram/server/internal/orgencryption"
	"github.com/speakeasy-api/gram/server/internal/orgencryption/orgencryptiontest"
	orgencryptionrepo "github.com/speakeasy-api/gram/server/internal/orgencryption/repo"
	projectsrepo "github.com/speakeasy-api/gram/server/internal/projects/repo"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/testenv/testrepo"
	openrouterrepo "github.com/speakeasy-api/gram/server/internal/thirdparty/openrouter/repo"
)

var infra *testenv.Environment

func TestMain(m *testing.M) {
	res, cleanup, err := testenv.Launch(context.Background(), testenv.LaunchOptions{Postgres: true})
	if err != nil {
		log.Fatalf("launch test infrastructure: %v", err)
	}
	infra = res
	code := m.Run()
	if err := cleanup(); err != nil {
		log.Fatalf("cleanup test infrastructure: %v", err)
	}
	os.Exit(code)
}

type testInstance struct {
	conn        *pgxpool.Pool
	orgID       string
	fixture     *orgencryptiontest.Fixture
	platform    *encryption.Client
	transitions *orgencryption.Transitions
	cipher      *orgencryption.Cipher
	keys        *aiproviderkeys.Keys
}

func newTestInstance(t *testing.T) *testInstance {
	t.Helper()

	conn, err := infra.CloneTestDatabase(t, "testdb")
	require.NoError(t, err)

	orgID := "org_" + uuid.NewString()
	_, err = orgrepo.New(conn).UpsertOrganizationMetadata(t.Context(), orgrepo.UpsertOrganizationMetadataParams{
		ID:          orgID,
		Name:        "AI Provider Keys Test Org",
		Slug:        "ai-provider-keys-" + uuid.NewString(),
		WorkosID:    conv.ToPGText(orgID),
		Whitelisted: pgtype.Bool{Bool: false, Valid: false},
	})
	require.NoError(t, err)

	fixture := orgencryptiontest.New(t, conn)
	platform := testenv.NewEncryptionClient(t)
	transitions := orgencryption.NewTransitions(testenv.NewLogger(t), conn, audit.NewLogger(), fixture.Provisioner, orgencryption.TransitionsConfig{ClearSettleDelay: time.Millisecond})
	cipher := orgencryption.NewCipher(testenv.NewLogger(t), platform, fixture.Service, transitions)

	return &testInstance{
		conn:        conn,
		orgID:       orgID,
		fixture:     fixture,
		platform:    platform,
		transitions: transitions,
		cipher:      cipher,
		keys:        aiproviderkeys.New(testenv.NewLogger(t), cipher).WithProvisioner(fixture.Provisioner),
	}
}

// createKey is the fenced OpenRouter key write used by the tests.
func (ti *testInstance) createKey(keyType string) aiproviderkeys.Write {
	return func(ctx context.Context, copies orgencryption.Copies, generation int64) (bool, error) {
		_, err := openrouterrepo.New(ti.conn).CreateOpenRouterAPIKey(ctx, openrouterrepo.CreateOpenRouterAPIKeyParams{
			OrganizationID:    ti.orgID,
			KeyType:           keyType,
			KeyEncrypted:      copies.Platform,
			KeyOrgEncrypted:   copies.Org,
			KeyHash:           "hash-" + keyType,
			MonthlyCredits:    10,
			DecidedGeneration: generation,
		})
		if errors.Is(err, pgx.ErrNoRows) {
			return false, nil
		}
		if err != nil {
			return false, fmt.Errorf("create openrouter key: %w", err)
		}
		return true, nil
	}
}

func (ti *testInstance) stored(t *testing.T, keyType string) orgencryption.Copies {
	t.Helper()

	row, err := openrouterrepo.New(ti.conn).GetOpenRouterAPIKey(t.Context(), openrouterrepo.GetOpenRouterAPIKeyParams{OrganizationID: ti.orgID, KeyType: keyType})
	require.NoError(t, err)

	return aiproviderkeys.Stored(row.KeyEncrypted, row.KeyOrgEncrypted)
}

func (ti *testInstance) enroll(t *testing.T) {
	t.Helper()

	_, err := ti.transitions.Enroll(t.Context(), ti.orgID, orgencryption.UseCaseAIProviderKeys, orgencryption.SystemActor())
	require.NoError(t, err)
}

func (ti *testInstance) finalize(t *testing.T) {
	t.Helper()

	stores := aiproviderkeys.CopyStores(ti.conn)

	_, err := orgencryption.NewRunner(testenv.NewLogger(t), ti.conn, ti.cipher, testenv.NewMeterProvider(t)).Run(t.Context(), ti.orgID, orgencryption.UseCaseAIProviderKeys, stores)
	require.NoError(t, err)

	err = orgencryptionrepo.New(ti.conn).SetEncryptionTransitionStateChangedAt(t.Context(), orgencryptionrepo.SetEncryptionTransitionStateChangedAtParams{
		StateChangedAt: pgtype.Timestamptz{Time: time.Now().Add(-time.Hour), InfinityModifier: pgtype.Finite, Valid: true},
		OrganizationID: ti.orgID,
		UseCase:        string(orgencryption.UseCaseAIProviderKeys),
	})
	require.NoError(t, err)

	_, err = ti.transitions.Finalize(t.Context(), ti.orgID, orgencryption.UseCaseAIProviderKeys, orgencryption.FinalizeRequest{MinimumDualWrite: time.Minute, Stores: stores}, orgencryption.SystemActor())
	require.NoError(t, err)

	_, err = ti.transitions.ClearPlatformCopies(t.Context(), ti.orgID, orgencryption.UseCaseAIProviderKeys, stores, orgencryption.SystemActor())
	require.NoError(t, err)
}

// hasDataKey reports whether the organization has a data key for useCase.
func (ti *testInstance) hasDataKey(t *testing.T, useCase orgencryption.UseCase) bool {
	t.Helper()

	_, err := orgencryptionrepo.New(ti.conn).GetActiveDataEncryptionKey(t.Context(), orgencryptionrepo.GetActiveDataEncryptionKeyParams{
		OrganizationID: ti.orgID,
		UseCase:        string(useCase),
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return false
	}
	require.NoError(t, err)

	return true
}

// createConfig adds an AI integration config with no key and returns its id.
func (ti *testInstance) createConfig(t *testing.T) uuid.UUID {
	t.Helper()

	return ti.insertConfig(t, "openai").ID
}

// insertConfig adds a config for provider, with no key, in a new project.
func (ti *testInstance) insertConfig(t *testing.T, provider string) aiintegrationsrepo.AiIntegrationConfig {
	t.Helper()

	project, err := projectsrepo.New(ti.conn).CreateProject(t.Context(), projectsrepo.CreateProjectParams{
		Name:           "AI Integration Keys Test Project",
		Slug:           "ai-integration-keys-" + uuid.NewString()[:8],
		OrganizationID: ti.orgID,
	})
	require.NoError(t, err)

	none := pgtype.Text{String: "", Valid: false}
	row, err := aiintegrationsrepo.New(ti.conn).InsertConfig(t.Context(), aiintegrationsrepo.InsertConfigParams{
		OrganizationID: ti.orgID, Provider: provider, ProjectID: project.ID,
		ExternalOrganizationID: none, Enabled: true, BillingMode: none, Settings: nil,
	})
	require.NoError(t, err)

	return row
}

// updateInferenceConfig is the fenced inference signing-secret write used by
// the tests. It records the generation each attempt was fenced on.
func (ti *testInstance) updateInferenceConfig(config aiintegrationsrepo.AiIntegrationConfig, generations *[]int64) aiproviderkeys.Write {
	return func(ctx context.Context, copies orgencryption.Copies, generation int64) (bool, error) {
		*generations = append(*generations, generation)
		_, err := aiintegrationsrepo.New(ti.conn).UpdateAnthropicInferenceConfig(ctx, aiintegrationsrepo.UpdateAnthropicInferenceConfigParams{
			OrgCopy:           copies.Org,
			Enabled:           true,
			ID:                config.ID,
			OrganizationID:    ti.orgID,
			ProjectID:         config.ProjectID,
			DecidedGeneration: generation,
		})
		if errors.Is(err, pgx.ErrNoRows) {
			return false, nil
		}
		if err != nil {
			return false, fmt.Errorf("update inference config: %w", err)
		}
		return true, nil
	}
}

// setConfigKey is the fenced AI integration key write used by the tests. It
// records the generation each attempt was fenced on.
func (ti *testInstance) setConfigKey(id uuid.UUID, generations *[]int64) aiproviderkeys.Write {
	return func(ctx context.Context, copies orgencryption.Copies, generation int64) (bool, error) {
		*generations = append(*generations, generation)
		_, err := aiintegrationsrepo.New(ti.conn).SetConfigAPIKey(ctx, aiintegrationsrepo.SetConfigAPIKeyParams{
			OrgCopy:           copies.Org,
			ID:                id,
			OrganizationID:    ti.orgID,
			DecidedGeneration: generation,
		})
		if errors.Is(err, pgx.ErrNoRows) {
			return false, nil
		}
		if err != nil {
			return false, fmt.Errorf("set ai integration key: %w", err)
		}
		return true, nil
	}
}

// configCopies reads an AI integration config's two key columns.
func (ti *testInstance) configCopies(t *testing.T, id uuid.UUID) orgencryption.Copies {
	t.Helper()

	row, err := testrepo.New(ti.conn).GetAIIntegrationKeyCopiesFixture(t.Context(), id)
	require.NoError(t, err)

	return aiproviderkeys.Stored(row.ApiKeyEncrypted, row.ApiKeyOrgEncrypted)
}

// plantConfigPlatformKey leaves an AI integration config the way a key saved
// before these keys moved to organization keys sits: a platform-key copy
// only.
func (ti *testInstance) plantConfigPlatformKey(t *testing.T, id uuid.UUID, plaintext string) orgencryption.Copies {
	t.Helper()

	ciphertext, err := ti.platform.Encrypt([]byte(plaintext))
	require.NoError(t, err)
	err = testrepo.New(ti.conn).SetAIIntegrationPlatformKeyFixture(t.Context(), testrepo.SetAIIntegrationPlatformKeyFixtureParams{
		ApiKeyEncrypted: conv.ToPGText(ciphertext),
		ID:              id,
	})
	require.NoError(t, err)

	return ti.configCopies(t, id)
}
