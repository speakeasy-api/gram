package slackcredentials_test

import (
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/orgencryption"
	"github.com/speakeasy-api/gram/server/internal/orgencryption/orgencryptiontest"
	"github.com/speakeasy-api/gram/server/internal/slackdirectoryconnections/repo"
	"github.com/speakeasy-api/gram/server/internal/slackdirectoryconnections/slackcredentials"
	"github.com/speakeasy-api/gram/server/internal/testenv"
)

// credentialColumns are the bare column names of both copies.
var credentialColumns = []string{"credentials_encrypted", "credentials_org_encrypted"}

// credentialQueriesPath is the only queries file allowed to write either
// copy, relative to this package.
const credentialQueriesPath = "../credential_queries.sql"

// document is a token bundle as the service stores it.
var document = []byte(`{"version":1,"access_token":"synthetic-access","refresh_token":"synthetic-refresh","token_type":"bot"}`)

func TestCredentialQueriesFenceEveryCopyWrite(t *testing.T) {
	t.Parallel()

	queries, err := os.ReadFile(credentialQueriesPath)
	require.NoError(t, err)

	orgencryptiontest.RequireFencedWrites(t, string(queries), credentialColumns...)
}

func TestSetInPlatformKeyWritesOnlyThePlatformCopy(t *testing.T) {
	t.Parallel()

	ti := newTestInstance(t)
	connection := ti.createConnection(t)

	row, err := ti.set(t, connection)
	require.NoError(t, err)
	require.True(t, row.CredentialsEncrypted.Valid)
	require.False(t, row.CredentialsOrgEncrypted.Valid)

	opened, err := ti.credentials.Open(t.Context(), ti.conn, ti.orgID, slackcredentials.Stored(row))
	require.NoError(t, err)
	require.JSONEq(t, string(document), string(opened))
}

func TestSetInDualWriteWritesBothCopies(t *testing.T) {
	t.Parallel()

	ti := newTestInstance(t)
	ti.enroll(t)
	connection := ti.createConnection(t)

	row, err := ti.set(t, connection)
	require.NoError(t, err)
	require.True(t, row.CredentialsEncrypted.Valid)
	require.True(t, row.CredentialsOrgEncrypted.Valid)

	plaintext, err := ti.platform.Decrypt(row.CredentialsEncrypted.String)
	require.NoError(t, err)
	require.JSONEq(t, string(document), plaintext, "the platform-key copy stays usable for a rollback")

	orgOnly := orgencryption.Copies{Platform: pgtype.Text{String: "", Valid: false}, Org: row.CredentialsOrgEncrypted}
	opened, err := ti.credentials.Open(t.Context(), ti.conn, ti.orgID, orgOnly)
	require.NoError(t, err)
	require.JSONEq(t, string(document), string(opened), "dual_write reads the organization-key copy")
}

func TestOpenInDualWriteDoesNotFallBackToTheBrokenPlatformCopy(t *testing.T) {
	t.Parallel()

	ti := newTestInstance(t)
	ti.enroll(t)
	connection := ti.createConnection(t)

	row, err := ti.set(t, connection)
	require.NoError(t, err)
	row, err = repo.New(ti.conn).SetSlackDirectoryCredentialCopiesFixture(t.Context(), repo.SetSlackDirectoryCredentialCopiesFixtureParams{
		PlatformCopy: pgtype.Text{String: "not a platform ciphertext", Valid: true}, OrgCopy: row.CredentialsOrgEncrypted, ID: connection.ID, OrganizationID: ti.orgID,
	})
	require.NoError(t, err)

	opened, err := ti.credentials.Open(t.Context(), ti.conn, ti.orgID, slackcredentials.Stored(row))
	require.NoError(t, err)
	require.JSONEq(t, string(document), string(opened), "reads come from the organization-key copy")
}

func TestSetAfterFinalizeWritesOnlyTheOrganizationCopy(t *testing.T) {
	t.Parallel()

	ti := newTestInstance(t)
	ti.enroll(t)
	ti.finalize(t)
	connection := ti.createConnection(t)

	row, err := ti.set(t, connection)
	require.NoError(t, err)
	require.False(t, row.CredentialsEncrypted.Valid)
	require.True(t, row.CredentialsOrgEncrypted.Valid)
	require.True(t, slackcredentials.Has(row))

	opened, err := ti.credentials.Open(t.Context(), ti.conn, ti.orgID, slackcredentials.Stored(row))
	require.NoError(t, err)
	require.JSONEq(t, string(document), string(opened))
}

func TestSetSealsAgainWhenTheTransitionMovesAfterTheDecision(t *testing.T) {
	t.Parallel()

	ti := newTestInstance(t)
	connection := ti.createConnection(t)

	// Cache platform_key in this process, then enroll through another
	// process's transition state so the cached decision is stale.
	_, err := ti.set(t, connection)
	require.NoError(t, err)
	other := orgencryption.NewTransitions(testenv.NewLogger(t), ti.conn, audit.NewLogger(), ti.fixture.Provisioner, orgencryption.TransitionsConfig{ClearSettleDelay: time.Millisecond})
	_, err = other.Enroll(t.Context(), ti.orgID, slackcredentials.UseCase, orgencryption.SystemActor())
	require.NoError(t, err)

	row, err := ti.set(t, connection)
	require.NoError(t, err)
	require.True(t, row.CredentialsEncrypted.Valid)
	require.True(t, row.CredentialsOrgEncrypted.Valid, "the fenced write sealed again under dual_write")
}

func TestSetRefusesAnotherGeneration(t *testing.T) {
	t.Parallel()

	ti := newTestInstance(t)
	connection := ti.createConnection(t)

	_, err := ti.credentials.Set(t.Context(), ti.conn, slackcredentials.SetParams{OrganizationID: ti.orgID, ConnectionID: connection.ID, Generation: uuid.New()}, document)
	require.ErrorIs(t, err, slackcredentials.ErrConnectionSuperseded)
	require.False(t, slackcredentials.Has(ti.stored(t, connection.ID)))
}

func TestSetRefusesADisconnectedWorkspace(t *testing.T) {
	t.Parallel()

	ti := newTestInstance(t)
	connection := ti.createConnection(t)
	_, err := ti.set(t, connection)
	require.NoError(t, err)

	disconnected, err := repo.New(ti.conn).DisconnectSlackDirectoryConnection(t.Context(), repo.DisconnectSlackDirectoryConnectionParams{
		OrganizationID: ti.orgID, ID: connection.ID, ExpectedGeneration: connection.Generation, Generation: uuid.New(),
	})
	require.NoError(t, err)
	require.False(t, slackcredentials.Has(disconnected), "disconnecting erases both copies")

	_, err = ti.set(t, disconnected)
	require.ErrorIs(t, err, slackcredentials.ErrConnectionSuperseded)
}

func TestDisconnectInDualWriteErasesBothCopies(t *testing.T) {
	t.Parallel()

	ti := newTestInstance(t)
	ti.enroll(t)
	connection := ti.createConnection(t)
	row, err := ti.set(t, connection)
	require.NoError(t, err)
	require.True(t, row.CredentialsEncrypted.Valid)
	require.True(t, row.CredentialsOrgEncrypted.Valid)

	disconnected, err := repo.New(ti.conn).DisconnectSlackDirectoryConnection(t.Context(), repo.DisconnectSlackDirectoryConnectionParams{
		OrganizationID: ti.orgID, ID: connection.ID, ExpectedGeneration: connection.Generation, Generation: uuid.New(),
	})
	require.NoError(t, err)
	require.False(t, disconnected.CredentialsEncrypted.Valid)
	require.False(t, disconnected.CredentialsOrgEncrypted.Valid)
}

func TestSetFailsClosedWhenTheOrganizationKeyIsSuspended(t *testing.T) {
	t.Parallel()

	ti := newTestInstance(t)
	ti.enroll(t)
	connection := ti.createConnection(t)
	require.NoError(t, ti.fixture.Provisioner.Suspend(t.Context(), ti.orgID, "customer disabled the key", orgencryption.SystemActor()))

	_, err := ti.set(t, connection)
	require.Error(t, err)
	require.True(t, orgencryption.IsKeyProblem(err), "a suspended key is a key problem: %v", err)
	require.False(t, slackcredentials.Has(ti.stored(t, connection.ID)), "nothing falls back to the platform key")
}

func TestRequireUsableRefusesASuspendedKey(t *testing.T) {
	t.Parallel()

	ti := newTestInstance(t)
	require.NoError(t, ti.credentials.RequireUsable(t.Context(), ti.conn, ti.orgID), "platform_key needs no organization key")

	ti.enroll(t)
	require.NoError(t, ti.credentials.RequireUsable(t.Context(), ti.conn, ti.orgID))

	require.NoError(t, ti.fixture.Provisioner.Suspend(t.Context(), ti.orgID, "customer disabled the key", orgencryption.SystemActor()))
	err := ti.credentials.RequireUsable(t.Context(), ti.conn, ti.orgID)
	require.Error(t, err)
	require.True(t, orgencryption.IsKeyProblem(err), "a suspended key is a key problem: %v", err)
}

func TestOpenAfterFinalizeRefusesAPlatformOnlyCopy(t *testing.T) {
	t.Parallel()

	ti := newTestInstance(t)
	ti.enroll(t)
	ti.finalize(t)
	connection := ti.createConnection(t)

	platform, err := ti.platform.Encrypt(document)
	require.NoError(t, err)
	row, err := repo.New(ti.conn).SetSlackDirectoryCredentialCopiesFixture(t.Context(), repo.SetSlackDirectoryCredentialCopiesFixtureParams{
		PlatformCopy: pgtype.Text{String: platform, Valid: true}, OrgCopy: pgtype.Text{String: "", Valid: false}, ID: connection.ID, OrganizationID: ti.orgID,
	})
	require.NoError(t, err)

	_, err = ti.credentials.Open(t.Context(), ti.conn, ti.orgID, slackcredentials.Stored(row))
	require.True(t, orgencryption.IsUnreadable(err), "org_kms never reads a platform-key copy: %v", err)
}

func TestBackfillVerifyAndFinalizeMoveTokensToTheOrganizationKey(t *testing.T) {
	t.Parallel()

	ti := newTestInstance(t)
	connection := ti.createConnection(t)

	before, err := ti.set(t, connection)
	require.NoError(t, err)

	store := slackcredentials.NewCopyStore(ti.conn)
	counts, err := store.Count(t.Context(), ti.orgID)
	require.NoError(t, err)
	require.True(t, before.UpdatedAt.Time.Equal(counts.LastWrittenAt), "want %s, got %s", before.UpdatedAt.Time, counts.LastWrittenAt)
	require.Equal(t, orgencryption.CopyCounts{Waiting: 1, Unreadable: 0, Unattributed: 0, PlatformCopies: 1, Values: 1, LastWrittenAt: counts.LastWrittenAt}, counts)

	ti.enroll(t)
	result, err := orgencryption.NewRunner(testenv.NewLogger(t), ti.conn, ti.cipher, testenv.NewMeterProvider(t)).Run(t.Context(), ti.orgID, slackcredentials.UseCase, []orgencryption.CopyStore{store})
	require.NoError(t, err)
	require.Equal(t, int64(1), result.Converted)

	sealed := ti.stored(t, connection.ID)
	require.True(t, sealed.CredentialsOrgEncrypted.Valid)
	require.Equal(t, before.UpdatedAt, sealed.UpdatedAt, "the backfill is not a change to the connection")

	ti.finalize(t)

	finalized := ti.stored(t, connection.ID)
	require.False(t, finalized.CredentialsEncrypted.Valid)
	require.Equal(t, before.UpdatedAt, finalized.UpdatedAt, "clearing the platform-key copies is not a change to the connection")

	opened, err := ti.credentials.Open(t.Context(), ti.conn, ti.orgID, slackcredentials.Stored(finalized))
	require.NoError(t, err)
	require.JSONEq(t, string(document), string(opened))
}

func TestCopyStoreCountsUnreadableTokens(t *testing.T) {
	t.Parallel()

	ti := newTestInstance(t)
	connection := ti.createConnection(t)
	_, err := repo.New(ti.conn).SetSlackDirectoryCredentialCopiesFixture(t.Context(), repo.SetSlackDirectoryCredentialCopiesFixtureParams{
		PlatformCopy: pgtype.Text{String: "not a platform ciphertext", Valid: true}, OrgCopy: pgtype.Text{String: "", Valid: false}, ID: connection.ID, OrganizationID: ti.orgID,
	})
	require.NoError(t, err)

	ti.enroll(t)
	store := slackcredentials.NewCopyStore(ti.conn)
	result, err := orgencryption.NewRunner(testenv.NewLogger(t), ti.conn, ti.cipher, testenv.NewMeterProvider(t)).Run(t.Context(), ti.orgID, slackcredentials.UseCase, []orgencryption.CopyStore{store})
	require.NoError(t, err)
	require.Equal(t, int64(0), result.Converted)

	counts, err := store.Count(t.Context(), ti.orgID)
	require.NoError(t, err)
	require.False(t, counts.LastWrittenAt.IsZero())
	require.Equal(t, orgencryption.CopyCounts{Waiting: 0, Unreadable: 1, Unattributed: 0, PlatformCopies: 1, Values: 1, LastWrittenAt: counts.LastWrittenAt}, counts)
}
