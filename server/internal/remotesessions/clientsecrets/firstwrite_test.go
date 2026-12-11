package clientsecrets_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/orgencryption"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/clientsecrets"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/upstreamtokens"
	"github.com/speakeasy-api/gram/server/internal/testenv"
)

// startingSecrets returns Secrets over a cipher that starts organizations
// without a transition row in org_kms on their first write.
func (ti *testInstance) startingSecrets(t *testing.T) *clientsecrets.Secrets {
	t.Helper()

	starter, err := orgencryption.NewFirstWriteStarter(testenv.NewLogger(t), ti.transitions, []orgencryption.UseCaseStores{
		{UseCase: orgencryption.UseCaseOAuthClientSecrets, Stores: []orgencryption.CopyStore{clientsecrets.NewCopyStore(ti.conn)}},
		{UseCase: orgencryption.UseCaseOAuthSessionTokens, Stores: upstreamtokens.CopyStores(ti.conn)},
	}, testenv.NewMeterProvider(t))
	require.NoError(t, err)

	return clientsecrets.New(testenv.NewLogger(t), ti.cipher.WithFirstWriteStarter(starter), ti.platform)
}

func TestSetStartsAnOrganizationWithoutATransitionInOrgKMS(t *testing.T) {
	t.Parallel()

	ti := newTestInstance(t)
	secrets := ti.startingSecrets(t)
	owner := ti.projectOwner()
	client := ti.createClient(t, owner)

	row, err := secrets.Set(t.Context(), ti.conn, client.ID, owner, []byte("s3cret"), noExpiry())
	require.NoError(t, err)
	require.False(t, row.ClientSecretEncrypted.Valid, "the first write stores no platform-key copy")
	require.True(t, row.ClientSecretOrgEncrypted.Valid)

	transition, err := ti.transitions.GetFresh(t.Context(), ti.orgID, orgencryption.UseCaseOAuthClientSecrets)
	require.NoError(t, err)
	require.Equal(t, orgencryption.TransitionStateOrgKMS, transition.State)
	require.NotNil(t, transition.PlatformCopiesClearedAt)

	opened, err := ti.secrets.Open(t.Context(), ti.conn, owner, clientsecrets.Stored(row.ClientSecretEncrypted, row.ClientSecretOrgEncrypted))
	require.NoError(t, err)
	require.Equal(t, "s3cret", opened)
}

func TestRequireUsableStartsAnOrganizationWithoutATransitionInOrgKMS(t *testing.T) {
	t.Parallel()

	ti := newTestInstance(t)
	secrets := ti.startingSecrets(t)

	require.NoError(t, secrets.RequireUsable(t.Context(), nil, ti.organizationOwner()))

	transition, err := ti.transitions.GetFresh(t.Context(), ti.orgID, orgencryption.UseCaseOAuthClientSecrets)
	require.NoError(t, err)
	require.Equal(t, orgencryption.TransitionStateOrgKMS, transition.State, "the key exists before any provider call")
}
