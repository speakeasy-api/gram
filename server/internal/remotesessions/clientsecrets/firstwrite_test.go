package clientsecrets_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/orgencryption"
	orgencryptionrepo "github.com/speakeasy-api/gram/server/internal/orgencryption/repo"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/clientsecrets"
	"github.com/speakeasy-api/gram/server/internal/testenv"
)

// withoutFirstWriteProvisioner returns Secrets over a cipher with
// organization encryption but no FirstWriteProvisioner, so nothing creates an
// organization's key on its first write.
func (ti *testInstance) withoutFirstWriteProvisioner(t *testing.T) *clientsecrets.Secrets {
	t.Helper()

	transitions := orgencryption.NewTransitions(testenv.NewLogger(t), ti.conn, audit.NewLogger(), ti.fixture.Provisioner, orgencryption.TransitionsConfig{ClearSettleDelay: 0})

	return clientsecrets.New(testenv.NewLogger(t), orgencryption.NewCipher(testenv.NewLogger(t), ti.platform, ti.fixture.Service, transitions), ti.platform)
}

// requireKeyAndOrgKMS asserts the test organization has a data key
// for client secrets and an org_kms transition row for them.
func (ti *testInstance) requireKeyAndOrgKMS(t *testing.T) {
	t.Helper()

	q := orgencryptionrepo.New(ti.conn)
	_, err := q.GetActiveDataEncryptionKey(t.Context(), orgencryptionrepo.GetActiveDataEncryptionKeyParams{OrganizationID: ti.orgID, UseCase: string(orgencryption.UseCaseOAuthClientSecrets)})
	require.NoError(t, err, "the organization's data key exists")

	row, err := q.GetEncryptionTransition(t.Context(), orgencryptionrepo.GetEncryptionTransitionParams{OrganizationID: ti.orgID, UseCase: string(orgencryption.UseCaseOAuthClientSecrets)})
	require.NoError(t, err)
	require.Equal(t, string(orgencryption.TransitionStateOrgKMS), row.State)
}

func TestSetCreatesTheOrganizationKeyOnItsFirstWrite(t *testing.T) {
	t.Parallel()

	ti := newTestInstance(t)
	owner := ti.projectOwner()
	client := ti.createClient(t, owner)

	row, err := ti.secrets.Set(t.Context(), ti.conn, client.ID, owner, []byte("s3cret"), noExpiry())
	require.NoError(t, err)
	require.False(t, row.ClientSecretEncrypted.Valid, "the first write stores no platform-key copy")
	require.True(t, row.ClientSecretOrgEncrypted.Valid)
	ti.requireKeyAndOrgKMS(t)

	opened, err := ti.secrets.Open(t.Context(), ti.conn, owner, clientsecrets.Stored(row.ClientSecretEncrypted, row.ClientSecretOrgEncrypted))
	require.NoError(t, err)
	require.Equal(t, "s3cret", opened)
}

func TestRequireUsableCreatesTheOrganizationKeyBeforeItsFirstWrite(t *testing.T) {
	t.Parallel()

	ti := newTestInstance(t)

	require.NoError(t, ti.secrets.RequireUsable(t.Context(), nil, ti.organizationOwner()))
	ti.requireKeyAndOrgKMS(t)
}

func TestSecretsWithoutAFirstWriteProvisionerFailClosedForAnOrganizationWithoutKeys(t *testing.T) {
	t.Parallel()

	ti := newTestInstance(t)
	secrets := ti.withoutFirstWriteProvisioner(t)
	owner := ti.organizationOwner()
	client := ti.createClient(t, owner)

	require.ErrorIs(t, secrets.RequireUsable(t.Context(), ti.conn, owner), orgencryption.ErrNotProvisioned)

	_, err := secrets.Set(t.Context(), ti.conn, client.ID, owner, []byte("s3cret"), noExpiry())
	require.ErrorIs(t, err, orgencryption.ErrNotProvisioned, "nothing falls back to the platform key")
	ti.requireNoSecret(t, client.ID)
}
