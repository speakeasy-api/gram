package upstreamtokens_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/orgencryption"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/clientsecrets"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/upstreamtokens"
	"github.com/speakeasy-api/gram/server/internal/testenv"
)

// startingTokens returns Tokens over a cipher that starts organizations
// without a transition row in org_kms on their first write.
func (ti *testInstance) startingTokens(t *testing.T) *upstreamtokens.Tokens {
	t.Helper()

	starter, err := orgencryption.NewFirstWriteStarter(testenv.NewLogger(t), ti.transitions, []orgencryption.UseCaseStores{
		{UseCase: orgencryption.UseCaseOAuthClientSecrets, Stores: []orgencryption.CopyStore{clientsecrets.NewCopyStore(ti.conn)}},
		{UseCase: orgencryption.UseCaseOAuthSessionTokens, Stores: upstreamtokens.CopyStores(ti.conn)},
	}, testenv.NewMeterProvider(t))
	require.NoError(t, err)

	return upstreamtokens.New(testenv.NewLogger(t), ti.cipher.WithFirstWriteStarter(starter), ti.platform)
}

func TestSetRemoteSessionStartsAnOrganizationWithoutATransitionInOrgKMS(t *testing.T) {
	t.Parallel()

	ti := newTestInstance(t)
	tokens := ti.startingTokens(t)
	session := ti.createSession(t)

	row, err := tokens.SetRemoteSession(t.Context(), ti.conn, session.ID, session.OrganizationID, upstreamtokens.RemoteSessionTokens{AccessToken: "access", RefreshToken: "refresh", KeepRefreshToken: false})
	require.NoError(t, err)
	require.False(t, row.AccessTokenEncrypted.Valid, "the first write stores no platform-key copy")
	require.True(t, row.AccessTokenOrgEncrypted.Valid)
	require.False(t, row.RefreshTokenEncrypted.Valid)
	require.True(t, row.RefreshTokenOrgEncrypted.Valid)

	transition, err := ti.transitions.GetFresh(t.Context(), ti.orgID, orgencryption.UseCaseOAuthSessionTokens)
	require.NoError(t, err)
	require.Equal(t, orgencryption.TransitionStateOrgKMS, transition.State)

	access, refresh := ti.open(t, row)
	require.Equal(t, "access", access)
	require.Equal(t, "refresh", refresh)
}

func TestTokensRequireUsableStartsAnOrganizationWithoutATransitionInOrgKMS(t *testing.T) {
	t.Parallel()

	ti := newTestInstance(t)
	tokens := ti.startingTokens(t)

	require.NoError(t, tokens.RequireUsable(t.Context(), nil, ti.org()))

	transition, err := ti.transitions.GetFresh(t.Context(), ti.orgID, orgencryption.UseCaseOAuthSessionTokens)
	require.NoError(t, err)
	require.Equal(t, orgencryption.TransitionStateOrgKMS, transition.State, "the key exists before any provider call")
}

func TestSetRemoteSessionWithoutAnOrganizationStaysOnThePlatformKey(t *testing.T) {
	t.Parallel()

	ti := newTestInstance(t)
	tokens := ti.startingTokens(t)
	session := ti.createUnattributedSession(t)

	row, err := tokens.SetRemoteSession(t.Context(), ti.conn, session.ID, session.OrganizationID, upstreamtokens.RemoteSessionTokens{AccessToken: "access", RefreshToken: "", KeepRefreshToken: false})
	require.NoError(t, err)
	require.True(t, row.AccessTokenEncrypted.Valid)
	require.False(t, row.AccessTokenOrgEncrypted.Valid)

	transition, err := ti.transitions.GetFresh(t.Context(), ti.orgID, orgencryption.UseCaseOAuthSessionTokens)
	require.NoError(t, err)
	require.Equal(t, orgencryption.TransitionStatePlatformKey, transition.State, "a row without an organization starts nothing")
}
