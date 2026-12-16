package upstreamtokens_test

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/orgencryption"
	orgencryptionrepo "github.com/speakeasy-api/gram/server/internal/orgencryption/repo"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/upstreamtokens"
	"github.com/speakeasy-api/gram/server/internal/testenv"
)

// requireOrganizationKeyAndOrgKMS asserts the test organization has a
// data key for session tokens, and an org_kms transition row for them.
func (ti *testInstance) requireOrganizationKeyAndOrgKMS(t *testing.T) {
	t.Helper()

	q := orgencryptionrepo.New(ti.conn)

	_, err := q.GetActiveDataEncryptionKey(t.Context(), orgencryptionrepo.GetActiveDataEncryptionKeyParams{OrganizationID: ti.orgID, UseCase: string(orgencryption.UseCaseOAuthSessionTokens)})
	require.NoError(t, err, "the organization's key and data key exist")

	row, err := q.GetEncryptionTransition(t.Context(), orgencryptionrepo.GetEncryptionTransitionParams{OrganizationID: ti.orgID, UseCase: string(orgencryption.UseCaseOAuthSessionTokens)})
	require.NoError(t, err)
	require.Equal(t, string(orgencryption.TransitionStateOrgKMS), row.State)
}

// requireNoOrganizationKey asserts the test organization has no data key for
// session tokens.
func (ti *testInstance) requireNoOrganizationKey(t *testing.T) {
	t.Helper()

	_, err := orgencryptionrepo.New(ti.conn).GetActiveDataEncryptionKey(t.Context(), orgencryptionrepo.GetActiveDataEncryptionKeyParams{OrganizationID: ti.orgID, UseCase: string(orgencryption.UseCaseOAuthSessionTokens)})
	require.ErrorIs(t, err, pgx.ErrNoRows)
}

// tokensWithoutProvisioner returns Tokens over organization encryption whose
// cipher has no FirstWriteProvisioner, so it creates no organization key.
func (ti *testInstance) tokensWithoutProvisioner(t *testing.T) *upstreamtokens.Tokens {
	t.Helper()

	transitions := orgencryption.NewTransitions(testenv.NewLogger(t), ti.conn, audit.NewLogger(), ti.fixture.Provisioner, orgencryption.TransitionsConfig{ClearSettleDelay: time.Millisecond})

	return upstreamtokens.New(testenv.NewLogger(t), orgencryption.NewCipher(testenv.NewLogger(t), ti.platform, ti.fixture.Service, transitions))
}

func TestRequireUsableCreatesTheOrganizationKeyAndRecordsOrgKMS(t *testing.T) {
	t.Parallel()

	ti := newTestInstance(t)
	ti.requireNoOrganizationKey(t)

	require.NoError(t, ti.tokens.RequireUsable(t.Context(), nil, ti.org()))

	ti.requireOrganizationKeyAndOrgKMS(t)
}

func TestSetRemoteSessionFirstWriteCreatesTheOrganizationKeyAndRecordsOrgKMS(t *testing.T) {
	t.Parallel()

	ti := newTestInstance(t)
	session := ti.createSession(t)
	ti.requireNoOrganizationKey(t)

	row, err := ti.tokens.SetRemoteSession(t.Context(), ti.conn, session.ID, session.OrganizationID, upstreamtokens.RemoteSessionTokens{AccessToken: "access", RefreshToken: "refresh", KeepRefreshToken: false})
	require.NoError(t, err)

	ti.requireOrganizationKeyAndOrgKMS(t)

	access, refresh := ti.open(t, row)
	require.Equal(t, "access", access)
	require.Equal(t, "refresh", refresh)
}

func TestTokensWithoutAFirstWriteProvisionerFailClosed(t *testing.T) {
	t.Parallel()

	ti := newTestInstance(t)
	tokens := ti.tokensWithoutProvisioner(t)
	session := ti.createSession(t)

	require.ErrorIs(t, tokens.RequireUsable(t.Context(), ti.conn, session.OrganizationID), orgencryption.ErrNotProvisioned)

	_, err := tokens.SetRemoteSession(t.Context(), ti.conn, session.ID, session.OrganizationID, upstreamtokens.RemoteSessionTokens{AccessToken: "access", RefreshToken: "refresh", KeepRefreshToken: false})
	require.ErrorIs(t, err, orgencryption.ErrNotProvisioned, "nothing falls back to the platform key")

	stored := ti.stored(t, session.ID)
	require.False(t, stored.AccessTokenOrgEncrypted.Valid)
	require.False(t, stored.RefreshTokenOrgEncrypted.Valid)
	ti.requireNoOrganizationKey(t)
}

func TestTokensWithoutOrganizationEncryptionFailClosed(t *testing.T) {
	t.Parallel()

	ti := newTestInstance(t)
	tokens := upstreamtokens.WithoutOrganizationEncryption(testenv.NewLogger(t), ti.conn, ti.platform)
	session := ti.createSession(t)

	require.ErrorIs(t, tokens.RequireUsable(t.Context(), ti.conn, session.OrganizationID), orgencryption.ErrOrganizationEncryptionUnavailable)

	_, err := tokens.SetRemoteSession(t.Context(), ti.conn, session.ID, session.OrganizationID, upstreamtokens.RemoteSessionTokens{AccessToken: "access", RefreshToken: "", KeepRefreshToken: false})
	require.ErrorIs(t, err, orgencryption.ErrOrganizationEncryptionUnavailable)
	require.False(t, ti.stored(t, session.ID).AccessTokenOrgEncrypted.Valid)
}
