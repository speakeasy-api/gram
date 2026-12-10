package slackcredentials_test

import (
	"context"
	"fmt"
	"log"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/encryption"
	orgrepo "github.com/speakeasy-api/gram/server/internal/organizations/repo"
	"github.com/speakeasy-api/gram/server/internal/orgencryption"
	"github.com/speakeasy-api/gram/server/internal/orgencryption/orgencryptiontest"
	orgencryptionrepo "github.com/speakeasy-api/gram/server/internal/orgencryption/repo"
	"github.com/speakeasy-api/gram/server/internal/slackdirectoryconnections/repo"
	"github.com/speakeasy-api/gram/server/internal/slackdirectoryconnections/slackcredentials"
	"github.com/speakeasy-api/gram/server/internal/testenv"
)

var infra *testenv.Environment

func TestMain(m *testing.M) {
	res, cleanup, err := testenv.Launch(context.Background(), testenv.LaunchOptions{Postgres: true})
	if err != nil {
		log.Fatalf("launch test infrastructure: %v", err)
		os.Exit(1)
	}

	infra = res

	code := m.Run()

	if err := cleanup(); err != nil {
		log.Fatalf("cleanup test infrastructure: %v", err)
		os.Exit(1)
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
	credentials *slackcredentials.Credentials
}

func newTestInstance(t *testing.T) *testInstance {
	t.Helper()

	conn, err := infra.CloneTestDatabase(t, "testdb")
	require.NoError(t, err)

	orgID := "org_" + uuid.NewString()
	_, err = orgrepo.New(conn).UpsertOrganizationMetadata(t.Context(), orgrepo.UpsertOrganizationMetadataParams{
		ID:          orgID,
		Name:        "Slack Credentials Test Org",
		Slug:        "slack-credentials-" + uuid.NewString(),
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
		credentials: slackcredentials.New(testenv.NewLogger(t), cipher),
	}
}

// createConnection creates a connected Slack workspace for the test
// organization with no token bundle.
func (ti *testInstance) createConnection(t *testing.T) repo.SlackDirectoryConnection {
	t.Helper()

	row, err := repo.New(ti.conn).CreateSlackDirectoryConnection(t.Context(), repo.CreateSlackDirectoryConnectionParams{
		OrganizationID: ti.orgID,
		SlackTeamID:    "T" + uuid.NewString()[:8],
		SlackTeamName:  pgtype.Text{String: "Example workspace", Valid: true},
		GrantedScopes:  []string{"users:read"},
		Generation:     uuid.New(),
	})
	require.NoError(t, err)

	return row
}

// stored reads the connection row back from the database.
func (ti *testInstance) stored(t *testing.T, id uuid.UUID) repo.SlackDirectoryConnection {
	t.Helper()

	row, err := repo.New(ti.conn).GetSlackDirectoryConnection(t.Context(), repo.GetSlackDirectoryConnectionParams{OrganizationID: ti.orgID, ID: id})
	require.NoError(t, err)

	return row
}

// set stores document as the connection's token bundle for its current
// generation.
func (ti *testInstance) set(t *testing.T, row repo.SlackDirectoryConnection) (repo.SlackDirectoryConnection, error) {
	t.Helper()

	stored, err := ti.credentials.Set(t.Context(), ti.conn, slackcredentials.SetParams{OrganizationID: ti.orgID, ConnectionID: row.ID, Generation: row.Generation}, document)
	if err != nil {
		return stored, fmt.Errorf("set slack credentials: %w", err)
	}

	return stored, nil
}

// enroll moves the test organization's credentials to dual_write.
func (ti *testInstance) enroll(t *testing.T) {
	t.Helper()

	_, err := ti.transitions.Enroll(t.Context(), ti.orgID, slackcredentials.UseCase, orgencryption.SystemActor())
	require.NoError(t, err)
}

// finalize backfills, verifies and finalizes the test organization's
// credentials, then clears their platform-key copies.
func (ti *testInstance) finalize(t *testing.T) {
	t.Helper()

	stores := []orgencryption.CopyStore{slackcredentials.NewCopyStore(ti.conn)}

	_, err := orgencryption.NewRunner(testenv.NewLogger(t), ti.conn, ti.cipher, testenv.NewMeterProvider(t)).Run(t.Context(), ti.orgID, slackcredentials.UseCase, stores)
	require.NoError(t, err)

	err = orgencryptionrepo.New(ti.conn).SetEncryptionTransitionStateChangedAt(t.Context(), orgencryptionrepo.SetEncryptionTransitionStateChangedAtParams{
		StateChangedAt: pgtype.Timestamptz{Time: time.Now().Add(-time.Hour), InfinityModifier: pgtype.Finite, Valid: true},
		OrganizationID: ti.orgID,
		UseCase:        string(slackcredentials.UseCase),
	})
	require.NoError(t, err)

	_, err = ti.transitions.Finalize(t.Context(), ti.orgID, slackcredentials.UseCase, orgencryption.FinalizeRequest{MinimumDualWrite: time.Minute, Stores: stores}, orgencryption.SystemActor())
	require.NoError(t, err)

	_, err = ti.transitions.ClearPlatformCopies(t.Context(), ti.orgID, slackcredentials.UseCase, stores, orgencryption.SystemActor())
	require.NoError(t, err)
}
