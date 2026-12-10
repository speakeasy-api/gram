package devicecredentials_test

import (
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/deviceintegrations/devicecredentials"
	"github.com/speakeasy-api/gram/server/internal/deviceintegrations/repo"
	"github.com/speakeasy-api/gram/server/internal/orgencryption"
	"github.com/speakeasy-api/gram/server/internal/orgencryption/orgencryptiontest"
	"github.com/speakeasy-api/gram/server/internal/testenv"
)

// credentialColumns are the bare column names of both copies.
var credentialColumns = []string{"credentials_encrypted", "credentials_org_encrypted"}

// credentialQueriesPath is the only queries file allowed to write either
// copy, relative to this package.
const credentialQueriesPath = "../credential_queries.sql"

// document is a credential document as the store saves it.
var document = []byte(`{"api_key":"secret-token"}`)

func stored(row repo.DeviceIntegrationConfig) orgencryption.Copies {
	return devicecredentials.Stored(row.CredentialsEncrypted, row.CredentialsOrgEncrypted)
}

func TestCredentialQueriesFenceEveryCopyWrite(t *testing.T) {
	t.Parallel()

	queries, err := os.ReadFile(credentialQueriesPath)
	require.NoError(t, err)

	orgencryptiontest.RequireFencedWrites(t, string(queries), credentialColumns...)
}

func TestSetInPlatformKeyWritesOnlyThePlatformCopy(t *testing.T) {
	t.Parallel()

	ti := newTestInstance(t)
	config := ti.createConfig(t, "jamf")

	row, err := ti.credentials.Set(t.Context(), ti.conn, config.ID, ti.orgID, document)
	require.NoError(t, err)
	require.True(t, row.CredentialsEncrypted.Valid)
	require.False(t, row.CredentialsOrgEncrypted.Valid)

	opened, err := ti.credentials.Open(t.Context(), ti.conn, ti.orgID, stored(row))
	require.NoError(t, err)
	require.JSONEq(t, string(document), string(opened))
}

func TestSetInDualWriteWritesBothCopies(t *testing.T) {
	t.Parallel()

	ti := newTestInstance(t)
	ti.enroll(t)
	config := ti.createConfig(t, "jamf")

	row, err := ti.credentials.Set(t.Context(), ti.conn, config.ID, ti.orgID, document)
	require.NoError(t, err)
	require.True(t, row.CredentialsEncrypted.Valid)
	require.True(t, row.CredentialsOrgEncrypted.Valid)

	plaintext, err := ti.platform.Decrypt(row.CredentialsEncrypted.String)
	require.NoError(t, err)
	require.JSONEq(t, string(document), plaintext, "the platform-key copy stays usable for a rollback")

	orgOnly := devicecredentials.Stored(pgtype.Text{String: "", Valid: false}, row.CredentialsOrgEncrypted)
	opened, err := ti.credentials.Open(t.Context(), ti.conn, ti.orgID, orgOnly)
	require.NoError(t, err)
	require.JSONEq(t, string(document), string(opened), "dual_write reads the organization-key copy")
}

func TestOpenInDualWriteDoesNotFallBackToTheBrokenPlatformCopy(t *testing.T) {
	t.Parallel()

	ti := newTestInstance(t)
	ti.enroll(t)
	config := ti.createConfig(t, "jamf")

	row, err := ti.credentials.Set(t.Context(), ti.conn, config.ID, ti.orgID, document)
	require.NoError(t, err)
	row, err = repo.New(ti.conn).SetDeviceIntegrationCredentialCopiesFixture(t.Context(), repo.SetDeviceIntegrationCredentialCopiesFixtureParams{
		PlatformCopy: pgtype.Text{String: "not a platform ciphertext", Valid: true}, OrgCopy: row.CredentialsOrgEncrypted, ID: config.ID, OrganizationID: ti.orgID,
	})
	require.NoError(t, err)

	opened, err := ti.credentials.Open(t.Context(), ti.conn, ti.orgID, stored(row))
	require.NoError(t, err)
	require.JSONEq(t, string(document), string(opened), "reads come from the organization-key copy")
}

func TestSetAfterFinalizeWritesOnlyTheOrganizationCopy(t *testing.T) {
	t.Parallel()

	ti := newTestInstance(t)
	ti.enroll(t)
	ti.finalize(t)
	config := ti.createConfig(t, "jamf")

	row, err := ti.credentials.Set(t.Context(), ti.conn, config.ID, ti.orgID, document)
	require.NoError(t, err)
	require.False(t, row.CredentialsEncrypted.Valid)
	require.True(t, row.CredentialsOrgEncrypted.Valid)

	opened, err := ti.credentials.Open(t.Context(), ti.conn, ti.orgID, stored(row))
	require.NoError(t, err)
	require.JSONEq(t, string(document), string(opened))
}

func TestSetSealsAgainWhenTheTransitionMovesAfterTheDecision(t *testing.T) {
	t.Parallel()

	ti := newTestInstance(t)
	config := ti.createConfig(t, "jamf")

	// Cache platform_key in this process, then enroll through another
	// process's transition state so the cached decision is stale.
	_, err := ti.credentials.Set(t.Context(), ti.conn, config.ID, ti.orgID, document)
	require.NoError(t, err)
	other := orgencryption.NewTransitions(testenv.NewLogger(t), ti.conn, audit.NewLogger(), ti.fixture.Provisioner, orgencryption.TransitionsConfig{ClearSettleDelay: time.Millisecond})
	_, err = other.Enroll(t.Context(), ti.orgID, devicecredentials.UseCase, orgencryption.SystemActor())
	require.NoError(t, err)

	row, err := ti.credentials.Set(t.Context(), ti.conn, config.ID, ti.orgID, document)
	require.NoError(t, err)
	require.True(t, row.CredentialsEncrypted.Valid)
	require.True(t, row.CredentialsOrgEncrypted.Valid, "the fenced write sealed again under dual_write")
}

func TestSetRefusesAnotherOrganizationsConfig(t *testing.T) {
	t.Parallel()

	ti := newTestInstance(t)
	config := ti.createConfig(t, "jamf")

	_, err := ti.credentials.Set(t.Context(), ti.conn, config.ID, "org_"+uuid.NewString(), document)
	require.ErrorIs(t, err, devicecredentials.ErrConfigNotFound)
}

func TestSetFailsClosedWhenTheOrganizationKeyIsSuspended(t *testing.T) {
	t.Parallel()

	ti := newTestInstance(t)
	ti.enroll(t)
	config := ti.createConfig(t, "jamf")
	require.NoError(t, ti.fixture.Provisioner.Suspend(t.Context(), ti.orgID, "customer disabled the key", orgencryption.SystemActor()))

	_, err := ti.credentials.Set(t.Context(), ti.conn, config.ID, ti.orgID, document)
	require.Error(t, err)
	require.True(t, orgencryption.IsKeyProblem(err), "a suspended key is a key problem: %v", err)

	row := ti.stored(t, config.ID)
	require.False(t, row.CredentialsEncrypted.Valid, "nothing falls back to the platform key")
	require.False(t, row.CredentialsOrgEncrypted.Valid)
}

func TestOpenReportsASuspendedKeyAsAKeyProblem(t *testing.T) {
	t.Parallel()

	ti := newTestInstance(t)
	ti.enroll(t)
	config := ti.createConfig(t, "jamf")
	row, err := ti.credentials.Set(t.Context(), ti.conn, config.ID, ti.orgID, document)
	require.NoError(t, err)
	require.NoError(t, ti.fixture.Provisioner.Suspend(t.Context(), ti.orgID, "customer disabled the key", orgencryption.SystemActor()))

	_, err = ti.credentials.Open(t.Context(), ti.conn, ti.orgID, stored(row))
	require.Error(t, err)
	require.True(t, orgencryption.IsKeyProblem(err), "callers retry a key problem instead of asking for new credentials: %v", err)
	require.False(t, orgencryption.IsUnreadable(err))
}

func TestOpenAfterFinalizeRefusesAPlatformOnlyCopy(t *testing.T) {
	t.Parallel()

	ti := newTestInstance(t)
	ti.enroll(t)
	ti.finalize(t)
	config := ti.createConfig(t, "jamf")

	platform, err := ti.platform.Encrypt(document)
	require.NoError(t, err)
	row, err := repo.New(ti.conn).SetDeviceIntegrationCredentialCopiesFixture(t.Context(), repo.SetDeviceIntegrationCredentialCopiesFixtureParams{
		PlatformCopy: pgtype.Text{String: platform, Valid: true}, OrgCopy: pgtype.Text{String: "", Valid: false}, ID: config.ID, OrganizationID: ti.orgID,
	})
	require.NoError(t, err)

	_, err = ti.credentials.Open(t.Context(), ti.conn, ti.orgID, stored(row))
	require.True(t, orgencryption.IsUnreadable(err), "org_kms never reads a platform-key copy: %v", err)
}

func TestBackfillVerifyAndFinalizeMoveCredentialsToTheOrganizationKey(t *testing.T) {
	t.Parallel()

	ti := newTestInstance(t)
	config := ti.createConfig(t, "jamf")

	liveRow, err := ti.credentials.Set(t.Context(), ti.conn, config.ID, ti.orgID, document)
	require.NoError(t, err)
	err = repo.New(ti.conn).SoftDeleteConfig(t.Context(), repo.SoftDeleteConfigParams{OrganizationID: ti.orgID, Provider: "jamf"})
	require.NoError(t, err)
	deleted := ti.stored(t, config.ID)
	require.True(t, deleted.Deleted)

	store := devicecredentials.NewCopyStore(ti.conn)
	counts, err := store.Count(t.Context(), ti.orgID)
	require.NoError(t, err)
	require.True(t, deleted.UpdatedAt.Time.Equal(counts.LastWrittenAt), "want %s, got %s", deleted.UpdatedAt.Time, counts.LastWrittenAt)
	require.Equal(t, orgencryption.CopyCounts{Waiting: 1, Unreadable: 0, Unattributed: 0, PlatformCopies: 1, Values: 1, LastWrittenAt: counts.LastWrittenAt}, counts)

	ti.enroll(t)
	result, err := orgencryption.NewRunner(testenv.NewLogger(t), ti.conn, ti.cipher, testenv.NewMeterProvider(t)).Run(t.Context(), ti.orgID, devicecredentials.UseCase, []orgencryption.CopyStore{store})
	require.NoError(t, err)
	require.Equal(t, int64(1), result.Converted, "soft-deleted configs are backfilled too")

	sealed := ti.stored(t, config.ID)
	require.True(t, sealed.CredentialsOrgEncrypted.Valid)
	require.Equal(t, deleted.UpdatedAt, sealed.UpdatedAt, "the backfill is not a change an admin made")

	ti.finalize(t)

	finalized := ti.stored(t, config.ID)
	require.False(t, finalized.CredentialsEncrypted.Valid)
	require.Equal(t, deleted.UpdatedAt, finalized.UpdatedAt, "clearing the platform-key copies is not a change an admin made")
	require.NotEqual(t, liveRow.CredentialsOrgEncrypted, finalized.CredentialsOrgEncrypted)

	opened, err := ti.credentials.Open(t.Context(), ti.conn, ti.orgID, stored(finalized))
	require.NoError(t, err)
	require.JSONEq(t, string(document), string(opened))
}

func TestCopyStoreCountsUnreadableCredentials(t *testing.T) {
	t.Parallel()

	ti := newTestInstance(t)
	config := ti.createConfig(t, "jamf")
	_, err := repo.New(ti.conn).SetDeviceIntegrationCredentialCopiesFixture(t.Context(), repo.SetDeviceIntegrationCredentialCopiesFixtureParams{
		PlatformCopy: pgtype.Text{String: "not a platform ciphertext", Valid: true}, OrgCopy: pgtype.Text{String: "", Valid: false}, ID: config.ID, OrganizationID: ti.orgID,
	})
	require.NoError(t, err)

	ti.enroll(t)
	store := devicecredentials.NewCopyStore(ti.conn)
	result, err := orgencryption.NewRunner(testenv.NewLogger(t), ti.conn, ti.cipher, testenv.NewMeterProvider(t)).Run(t.Context(), ti.orgID, devicecredentials.UseCase, []orgencryption.CopyStore{store})
	require.NoError(t, err)
	require.Equal(t, int64(0), result.Converted)

	counts, err := store.Count(t.Context(), ti.orgID)
	require.NoError(t, err)
	require.False(t, counts.LastWrittenAt.IsZero())
	require.Equal(t, orgencryption.CopyCounts{Waiting: 0, Unreadable: 1, Unattributed: 0, PlatformCopies: 1, Values: 1, LastWrittenAt: counts.LastWrittenAt}, counts)
}
