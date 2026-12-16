package clientsecrets_test

import (
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/orgencryption"
	"github.com/speakeasy-api/gram/server/internal/orgencryption/orgencryptiontest"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/clientsecrets"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/repo"
)

// secretColumns are the bare column names of both copies.
var secretColumns = []string{"client_secret_encrypted", "client_secret_org_encrypted"}

// clientSecretQueriesPath is the only queries file allowed to write either
// copy, relative to this package.
const clientSecretQueriesPath = "../clientsecret_queries.sql"

func noExpiry() pgtype.Timestamptz {
	return pgtype.Timestamptz{Time: time.Time{}, InfinityModifier: pgtype.Finite, Valid: false}
}

func TestClientSecretQueriesFenceEveryCopyWrite(t *testing.T) {
	t.Parallel()

	queries, err := os.ReadFile(clientSecretQueriesPath)
	require.NoError(t, err)

	orgencryptiontest.RequireFencedWrites(t, string(queries), secretColumns...)
}

func TestSetOfAnOrganizationClientWritesOnlyTheOrganizationCopy(t *testing.T) {
	t.Parallel()

	ti := newTestInstance(t)
	owner := ti.organizationOwner()
	client := ti.createClient(t, owner)

	row, err := ti.secrets.Set(t.Context(), ti.conn, client.ID, owner, []byte("s3cret"), noExpiry())
	require.NoError(t, err)
	require.False(t, row.ClientSecretEncrypted.Valid, "an organization's secret is never stored under the platform key")
	require.True(t, row.ClientSecretOrgEncrypted.Valid)
	require.Equal(t, client.ClientSecretGeneration+1, row.ClientSecretGeneration)

	opened, err := ti.secrets.Open(t.Context(), ti.conn, owner, clientsecrets.Stored(row.ClientSecretEncrypted, row.ClientSecretOrgEncrypted))
	require.NoError(t, err)
	require.Equal(t, "s3cret", opened)
}

func TestSetReportsAMissingClient(t *testing.T) {
	t.Parallel()

	ti := newTestInstance(t)
	owner := ti.organizationOwner()
	client := ti.createClient(t, owner)

	_, err := repo.New(ti.conn).SoftDeleteRemoteSessionClientFixture(t.Context(), client.ID)
	require.NoError(t, err)

	_, err = ti.secrets.Set(t.Context(), ti.conn, client.ID, owner, []byte("s3cret"), noExpiry())
	require.ErrorIs(t, err, clientsecrets.ErrClientNotFound)
}

func TestSetRefusesAnotherOrganizationsClient(t *testing.T) {
	t.Parallel()

	ti := newTestInstance(t)
	client := ti.createClient(t, ti.organizationOwner())
	other := clientsecrets.OwnerOf(conv.ToPGText(ti.createOrganization(t)), uuid.NullUUID{UUID: uuid.Nil, Valid: false})

	_, err := ti.secrets.Set(t.Context(), ti.conn, client.ID, other, []byte("s3cret"), noExpiry())
	require.ErrorIs(t, err, clientsecrets.ErrClientNotFound)
	ti.requireNoSecret(t, client.ID)
}

func TestSetFailsClosedWhenTheOrganizationKeyIsSuspended(t *testing.T) {
	t.Parallel()

	ti := newTestInstance(t)
	owner := ti.organizationOwner()
	client := ti.createClient(t, owner)
	require.NoError(t, ti.secrets.RequireUsable(t.Context(), ti.conn, owner))
	require.NoError(t, ti.fixture.Provisioner.Suspend(t.Context(), ti.orgID, "customer disabled the key", orgencryption.SystemActor()))

	_, err := ti.secrets.Set(t.Context(), ti.conn, client.ID, owner, []byte("s3cret"), noExpiry())
	require.Error(t, err)
	require.True(t, orgencryption.IsKeyProblem(err), "a suspended key is a retryable key problem: %v", err)
	ti.requireNoSecret(t, client.ID)
}

func TestOpenFailsClosedWhenTheOrganizationKeyIsSuspended(t *testing.T) {
	t.Parallel()

	ti := newTestInstance(t)
	owner := ti.organizationOwner()
	client := ti.createClient(t, owner)
	row, err := ti.secrets.Set(t.Context(), ti.conn, client.ID, owner, []byte("s3cret"), noExpiry())
	require.NoError(t, err)
	require.NoError(t, ti.fixture.Provisioner.Suspend(t.Context(), ti.orgID, "customer disabled the key", orgencryption.SystemActor()))

	_, err = ti.secrets.Open(t.Context(), ti.conn, owner, clientsecrets.Stored(row.ClientSecretEncrypted, row.ClientSecretOrgEncrypted))
	require.Error(t, err)
	require.False(t, orgencryption.IsUnreadable(err), "a suspended key is retryable, not a broken secret: %v", err)
	require.True(t, orgencryption.IsKeyProblem(err))
}

func TestClearErasesBothCopies(t *testing.T) {
	t.Parallel()

	ti := newTestInstance(t)
	owner := ti.organizationOwner()
	client := ti.createClient(t, owner)

	set, err := ti.secrets.Set(t.Context(), ti.conn, client.ID, owner, []byte("s3cret"), noExpiry())
	require.NoError(t, err)

	cleared, err := ti.secrets.Clear(t.Context(), ti.conn, client.ID, owner)
	require.NoError(t, err)
	require.False(t, cleared.ClientSecretEncrypted.Valid)
	require.False(t, cleared.ClientSecretOrgEncrypted.Valid)
	require.Equal(t, set.ClientSecretGeneration+1, cleared.ClientSecretGeneration)
	require.False(t, clientsecrets.Has(clientsecrets.Stored(cleared.ClientSecretEncrypted, cleared.ClientSecretOrgEncrypted)))
}

func TestGlobalClientStaysOnThePlatformKey(t *testing.T) {
	t.Parallel()

	ti := newTestInstance(t)
	owner := globalOwner()
	client := ti.createClient(t, owner)

	row, err := ti.secrets.Set(t.Context(), ti.conn, client.ID, owner, []byte("s3cret"), noExpiry())
	require.NoError(t, err)
	require.True(t, row.ClientSecretEncrypted.Valid)
	require.False(t, row.ClientSecretOrgEncrypted.Valid)

	plaintext, err := ti.platform.Decrypt(row.ClientSecretEncrypted.String)
	require.NoError(t, err)
	require.Equal(t, "s3cret", plaintext, "a global client's secret is sealed under the platform key")

	opened, err := ti.secrets.Open(t.Context(), ti.conn, owner, clientsecrets.Stored(row.ClientSecretEncrypted, row.ClientSecretOrgEncrypted))
	require.NoError(t, err)
	require.Equal(t, "s3cret", opened)
}

func TestProjectClientWithoutOrganizationIsRefused(t *testing.T) {
	t.Parallel()

	ti := newTestInstance(t)
	owner := ti.unattributedOwner()
	client := ti.createClient(t, owner)

	_, err := ti.secrets.Set(t.Context(), ti.conn, client.ID, owner, []byte("s3cret"), noExpiry())
	require.ErrorIs(t, err, clientsecrets.ErrUnattributed)
	require.False(t, orgencryption.IsKeyProblem(err))
	ti.requireNoSecret(t, client.ID)

	require.ErrorIs(t, ti.secrets.RequireUsable(t.Context(), ti.conn, owner), clientsecrets.ErrUnattributed, "a registration for it is refused before the provider is asked")

	ciphertext, err := ti.platform.Encrypt([]byte("s3cret"))
	require.NoError(t, err)
	_, err = ti.secrets.Open(t.Context(), ti.conn, owner, clientsecrets.Stored(conv.ToPGText(ciphertext), pgtype.Text{String: "", Valid: false}))
	require.ErrorIs(t, err, clientsecrets.ErrUnattributed, "a platform-key copy left on it is never read")
}

func TestCopyOpensTheSourceAndSealsForTheTarget(t *testing.T) {
	t.Parallel()

	ti := newTestInstance(t)
	global := globalOwner()
	source := ti.createClient(t, global)
	sourceRow, err := ti.secrets.Set(t.Context(), ti.conn, source.ID, global, []byte("s3cret"), noExpiry())
	require.NoError(t, err)

	owner := ti.organizationOwner()
	target := ti.createClient(t, owner)
	row, copied, err := ti.secrets.Copy(t.Context(), ti.conn, global, clientsecrets.Stored(sourceRow.ClientSecretEncrypted, sourceRow.ClientSecretOrgEncrypted), target.ID, owner, noExpiry())
	require.NoError(t, err)
	require.True(t, copied)
	require.False(t, row.ClientSecretEncrypted.Valid, "the platform-key ciphertext is never copied as stored")
	require.True(t, row.ClientSecretOrgEncrypted.Valid, "a global client's secret is sealed again for the organization")

	opened, err := ti.secrets.Open(t.Context(), ti.conn, owner, clientsecrets.Stored(row.ClientSecretEncrypted, row.ClientSecretOrgEncrypted))
	require.NoError(t, err)
	require.Equal(t, "s3cret", opened)
}

func TestCopyOfASourceWithoutASecretCopiesNothing(t *testing.T) {
	t.Parallel()

	ti := newTestInstance(t)
	owner := ti.organizationOwner()
	target := ti.createClient(t, owner)
	none := pgtype.Text{String: "", Valid: false}

	_, copied, err := ti.secrets.Copy(t.Context(), ti.conn, globalOwner(), clientsecrets.Stored(none, none), target.ID, owner, noExpiry())
	require.NoError(t, err)
	require.False(t, copied)
	ti.requireNoSecret(t, target.ID)
}
