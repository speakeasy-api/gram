package upstreamtokens_test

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
	"github.com/speakeasy-api/gram/server/internal/remotesessions/repo"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/upstreamtokens"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

// tokenColumns are the bare names of every column the use case stores a value
// in.
var tokenColumns = []string{
	"access_token_org_encrypted",
	"refresh_token_org_encrypted",
	"identity_assertion_org_encrypted",
	"upstream_subject_org_encrypted",
	"nonce_org_encrypted",
}

func TestUpstreamTokenQueriesFenceEveryCopyWrite(t *testing.T) {
	t.Parallel()

	queries, err := os.ReadFile(upstreamTokenQueriesPath)
	require.NoError(t, err)

	orgencryptiontest.RequireFencedWrites(t, string(queries), tokenColumns...)
}

func TestSetRemoteSessionWritesOnlyOrganizationKeyColumns(t *testing.T) {
	t.Parallel()

	ti := newTestInstance(t)
	session := ti.createSession(t)

	row, err := ti.tokens.SetRemoteSession(t.Context(), ti.conn, session.ID, session.OrganizationID, upstreamtokens.RemoteSessionTokens{AccessToken: "access", RefreshToken: "refresh", KeepRefreshToken: false})
	require.NoError(t, err)
	ti.requireSealedUnderTheOrganizationKey(t, row.AccessTokenOrgEncrypted)
	ti.requireSealedUnderTheOrganizationKey(t, row.RefreshTokenOrgEncrypted)
	require.Equal(t, session.UpdatedAt, row.UpdatedAt, "the statement that changed the session owns updated_at")
	require.Equal(t, row, ti.stored(t, session.ID))

	access, refresh := ti.open(t, row)
	require.Equal(t, "access", access)
	require.Equal(t, "refresh", refresh)
}

func TestSetRemoteSessionKeepsAnEchoedRefreshTokenAsStored(t *testing.T) {
	t.Parallel()

	ti := newTestInstance(t)
	session := ti.createSession(t)
	first, err := ti.tokens.SetRemoteSession(t.Context(), ti.conn, session.ID, session.OrganizationID, upstreamtokens.RemoteSessionTokens{AccessToken: "access", RefreshToken: "refresh", KeepRefreshToken: false})
	require.NoError(t, err)

	second, err := ti.tokens.SetRemoteSession(t.Context(), ti.conn, session.ID, session.OrganizationID, upstreamtokens.RemoteSessionTokens{AccessToken: "access 2", RefreshToken: "", KeepRefreshToken: true})
	require.NoError(t, err)
	require.Equal(t, first.RefreshTokenOrgEncrypted, second.RefreshTokenOrgEncrypted, "a kept refresh token is not sealed again")
	require.NotEqual(t, first.AccessTokenOrgEncrypted, second.AccessTokenOrgEncrypted)

	access, refresh := ti.open(t, second)
	require.Equal(t, "access 2", access)
	require.Equal(t, "refresh", refresh)
}

func TestSetRemoteSessionWithoutARefreshTokenErasesIt(t *testing.T) {
	t.Parallel()

	ti := newTestInstance(t)
	session := ti.createSession(t)
	_, err := ti.tokens.SetRemoteSession(t.Context(), ti.conn, session.ID, session.OrganizationID, upstreamtokens.RemoteSessionTokens{AccessToken: "access", RefreshToken: "refresh", KeepRefreshToken: false})
	require.NoError(t, err)

	row, err := ti.tokens.SetRemoteSession(t.Context(), ti.conn, session.ID, session.OrganizationID, upstreamtokens.RemoteSessionTokens{AccessToken: "access 2", RefreshToken: "", KeepRefreshToken: false})
	require.NoError(t, err)
	require.False(t, row.RefreshTokenOrgEncrypted.Valid)
	require.False(t, upstreamtokens.Has(upstreamtokens.Stored(row.RefreshTokenOrgEncrypted)))
}

func TestSetRemoteSessionReportsADeletedSession(t *testing.T) {
	t.Parallel()

	ti := newTestInstance(t)
	session := ti.createSession(t)
	require.NoError(t, repo.New(ti.conn).SoftDeleteRemoteSessionFixture(t.Context(), session.ID))

	_, err := ti.tokens.SetRemoteSession(t.Context(), ti.conn, session.ID, session.OrganizationID, upstreamtokens.RemoteSessionTokens{AccessToken: "access", RefreshToken: "", KeepRefreshToken: false})
	require.ErrorIs(t, err, upstreamtokens.ErrSessionNotFound)
}

func TestSetRemoteSessionRefusesAnotherOrganizationsSession(t *testing.T) {
	t.Parallel()

	ti := newTestInstance(t)
	session := ti.createSession(t)

	_, err := ti.tokens.SetRemoteSession(t.Context(), ti.conn, session.ID, conv.ToPGText(ti.createOrganization(t)), upstreamtokens.RemoteSessionTokens{AccessToken: "access", RefreshToken: "", KeepRefreshToken: false})
	require.ErrorIs(t, err, upstreamtokens.ErrSessionNotFound)
	require.False(t, ti.stored(t, session.ID).AccessTokenOrgEncrypted.Valid)
}

func TestSetRemoteSessionFailsClosedWhenTheOrganizationKeyIsSuspended(t *testing.T) {
	t.Parallel()

	ti := newTestInstance(t)
	session := ti.createSession(t)
	require.NoError(t, ti.tokens.RequireUsable(t.Context(), ti.conn, session.OrganizationID))
	require.NoError(t, ti.fixture.Provisioner.Suspend(t.Context(), ti.orgID, "customer disabled the key", orgencryption.SystemActor()))

	require.Error(t, ti.tokens.RequireUsable(t.Context(), ti.conn, session.OrganizationID), "the check before a provider call fails first")

	_, err := ti.tokens.SetRemoteSession(t.Context(), ti.conn, session.ID, session.OrganizationID, upstreamtokens.RemoteSessionTokens{AccessToken: "access", RefreshToken: "refresh", KeepRefreshToken: false})
	require.Error(t, err)
	require.True(t, orgencryption.IsKeyProblem(err), "a suspended key is a retryable key problem: %v", err)

	stored := ti.stored(t, session.ID)
	require.False(t, upstreamtokens.Has(upstreamtokens.Stored(stored.AccessTokenOrgEncrypted)), "nothing is stored under another key")
}

func TestOpenFailsClosedWhenTheOrganizationKeyIsSuspended(t *testing.T) {
	t.Parallel()

	ti := newTestInstance(t)
	session := ti.createSession(t)
	row, err := ti.tokens.SetRemoteSession(t.Context(), ti.conn, session.ID, session.OrganizationID, upstreamtokens.RemoteSessionTokens{AccessToken: "access", RefreshToken: "", KeepRefreshToken: false})
	require.NoError(t, err)
	require.NoError(t, ti.fixture.Provisioner.Suspend(t.Context(), ti.orgID, "customer disabled the key", orgencryption.SystemActor()))

	_, err = ti.tokens.Open(t.Context(), ti.conn, row.OrganizationID, upstreamtokens.RemoteSessionAccessToken, upstreamtokens.Stored(row.AccessTokenOrgEncrypted))
	require.Error(t, err)
	require.False(t, orgencryption.IsUnreadable(err), "a suspended key is retryable, never a reason to sign in again: %v", err)
	require.True(t, orgencryption.IsKeyProblem(err))
}

func TestOpenReportsAnEmptyCiphertextAsMissing(t *testing.T) {
	t.Parallel()

	ti := newTestInstance(t)

	for _, stored := range []orgencryption.Copies{upstreamtokens.Stored(nullText()), upstreamtokens.Stored(conv.ToPGText(""))} {
		_, err := ti.tokens.Open(t.Context(), ti.conn, ti.org(), upstreamtokens.RemoteSessionAccessToken, stored)
		require.ErrorIs(t, err, orgencryption.ErrMissing)
		require.False(t, upstreamtokens.Has(stored))
	}
}

func TestOpenRefusesAValueSealedForAnotherOrganization(t *testing.T) {
	t.Parallel()

	ti := newTestInstance(t)
	session := ti.createSession(t)
	row, err := ti.tokens.SetRemoteSession(t.Context(), ti.conn, session.ID, session.OrganizationID, upstreamtokens.RemoteSessionTokens{AccessToken: "access", RefreshToken: "", KeepRefreshToken: false})
	require.NoError(t, err)

	other := conv.ToPGText(ti.createOrganization(t))
	require.NoError(t, ti.tokens.RequireUsable(t.Context(), ti.conn, other))

	_, err = ti.tokens.Open(t.Context(), ti.conn, other, upstreamtokens.RemoteSessionAccessToken, upstreamtokens.Stored(row.AccessTokenOrgEncrypted))
	require.Error(t, err, "a value opens only under the key of the organization it was sealed for")
}

func TestOpenRefusesAValueOfAnotherColumn(t *testing.T) {
	t.Parallel()

	ti := newTestInstance(t)
	session := ti.createSession(t)
	row, err := ti.tokens.SetRemoteSession(t.Context(), ti.conn, session.ID, session.OrganizationID, upstreamtokens.RemoteSessionTokens{AccessToken: "access", RefreshToken: "refresh", KeepRefreshToken: false})
	require.NoError(t, err)

	_, err = ti.tokens.Open(t.Context(), ti.conn, row.OrganizationID, upstreamtokens.RemoteSessionRefreshToken, upstreamtokens.Stored(row.AccessTokenOrgEncrypted))
	require.True(t, orgencryption.IsUnreadable(err), "the column is bound into the ciphertext: %v", err)
}

func TestSetEMACredentialWritesOnlyTheOrganizationKeyColumn(t *testing.T) {
	t.Parallel()

	ti := newTestInstance(t)
	updatedAt := time.Now().Add(-time.Hour).Truncate(time.Microsecond)
	id := ti.plantEMACredential(t, ti.org(), false, updatedAt)

	row, err := ti.tokens.SetEMACredential(t.Context(), ti.conn, id, ti.org(), "ema access")
	require.NoError(t, err)
	require.Equal(t, id, row.ID)
	require.True(t, updatedAt.Equal(row.UpdatedAt.Time), "the statement that published the slot owns updated_at")
	ti.requireSealedUnderTheOrganizationKey(t, row.AccessTokenOrgEncrypted)

	opened, err := ti.tokens.Open(t.Context(), ti.conn, row.OrganizationID, upstreamtokens.EMACredentialAccessToken, upstreamtokens.Stored(row.AccessTokenOrgEncrypted))
	require.NoError(t, err)
	require.Equal(t, "ema access", opened)
}

func TestSetEMACredentialReportsARetiredCredential(t *testing.T) {
	t.Parallel()

	ti := newTestInstance(t)
	id := ti.plantEMACredential(t, ti.org(), true, time.Now())

	_, err := ti.tokens.SetEMACredential(t.Context(), ti.conn, id, ti.org(), "ema access")
	require.ErrorIs(t, err, upstreamtokens.ErrEMACredentialNotFound)
}

func TestSetTrustedIssuerSessionWritesOnlyOrganizationKeyColumns(t *testing.T) {
	t.Parallel()

	ti := newTestInstance(t)
	session := ti.createTrustedIssuerSession(t)

	row, err := ti.tokens.SetTrustedIssuerSession(t.Context(), ti.conn, session.ID, session.OrganizationID, upstreamtokens.TrustedIssuerSessionValues{
		IdentityAssertion: new("assertion"), RefreshToken: new("refresh"), UpstreamSubject: new("subject"), Nonce: new("nonce"),
	})
	require.NoError(t, err)
	require.Equal(t, session.UpdatedAt, row.UpdatedAt, "the statement that changed the session owns updated_at")

	for columns, stored := range map[orgencryption.CopyColumns]struct {
		value string
		org   pgtype.Text
	}{
		upstreamtokens.TrustedIssuerSessionIdentityAssertion: {value: "assertion", org: row.IdentityAssertionOrgEncrypted},
		upstreamtokens.TrustedIssuerSessionRefreshToken:      {value: "refresh", org: row.RefreshTokenOrgEncrypted},
		upstreamtokens.TrustedIssuerSessionUpstreamSubject:   {value: "subject", org: row.UpstreamSubjectOrgEncrypted},
		upstreamtokens.TrustedIssuerSessionNonce:             {value: "nonce", org: row.NonceOrgEncrypted},
	} {
		ti.requireSealedUnderTheOrganizationKey(t, stored.org)

		opened, err := ti.tokens.Open(t.Context(), ti.conn, row.OrganizationID, columns, upstreamtokens.Stored(stored.org))
		require.NoError(t, err)
		require.Equal(t, stored.value, opened, columns.OrgColumn)
	}
}

func TestSetTrustedIssuerSessionReplacesKeepsAndErasesEachValue(t *testing.T) {
	t.Parallel()

	ti := newTestInstance(t)
	session := ti.createTrustedIssuerSession(t)

	first, err := ti.tokens.SetTrustedIssuerSession(t.Context(), ti.conn, session.ID, session.OrganizationID, upstreamtokens.TrustedIssuerSessionValues{
		IdentityAssertion: new("assertion"), RefreshToken: new("refresh"), UpstreamSubject: new("subject"), Nonce: new("nonce"),
	})
	require.NoError(t, err)

	second, err := ti.tokens.SetTrustedIssuerSession(t.Context(), ti.conn, session.ID, session.OrganizationID, upstreamtokens.TrustedIssuerSessionValues{
		IdentityAssertion: new(""), RefreshToken: new("rotated"), UpstreamSubject: nil, Nonce: nil,
	})
	require.NoError(t, err)
	require.False(t, second.IdentityAssertionOrgEncrypted.Valid, "an empty value erases the stored value")
	require.NotEqual(t, first.RefreshTokenOrgEncrypted, second.RefreshTokenOrgEncrypted)
	require.Equal(t, first.UpstreamSubjectOrgEncrypted, second.UpstreamSubjectOrgEncrypted, "a nil value keeps the stored value")
	require.Equal(t, first.NonceOrgEncrypted, second.NonceOrgEncrypted)

	opened, err := ti.tokens.Open(t.Context(), ti.conn, second.OrganizationID, upstreamtokens.TrustedIssuerSessionRefreshToken, upstreamtokens.Stored(second.RefreshTokenOrgEncrypted))
	require.NoError(t, err)
	require.Equal(t, "rotated", opened)
}

func TestSetTrustedIssuerSessionReportsAnotherOrganizationsSession(t *testing.T) {
	t.Parallel()

	ti := newTestInstance(t)
	session := ti.createTrustedIssuerSession(t)

	_, err := ti.tokens.SetTrustedIssuerSession(t.Context(), ti.conn, session.ID, conv.ToPGText(ti.createOrganization(t)), upstreamtokens.TrustedIssuerSessionValues{
		IdentityAssertion: new("assertion"), RefreshToken: nil, UpstreamSubject: nil, Nonce: nil,
	})
	require.ErrorIs(t, err, upstreamtokens.ErrTrustedIssuerSessionNotFound)
}

func TestRequireUsableRefusesARowWithoutOrganization(t *testing.T) {
	t.Parallel()

	ti := newTestInstance(t)

	require.ErrorIs(t, ti.tokens.RequireUsable(t.Context(), ti.conn, nullText()), upstreamtokens.ErrUnattributed)
}

func TestOpenRefusesARowWithoutOrganization(t *testing.T) {
	t.Parallel()

	ti := newTestInstance(t)

	_, err := ti.tokens.Open(t.Context(), ti.conn, nullText(), upstreamtokens.RemoteSessionAccessToken, upstreamtokens.Stored(conv.ToPGText("stored")))
	require.ErrorIs(t, err, upstreamtokens.ErrUnattributed)
}

func TestSetRemoteSessionRefusesASessionWithoutOrganization(t *testing.T) {
	t.Parallel()

	ti := newTestInstance(t)
	session := ti.createUnattributedSession(t)

	_, err := ti.tokens.SetRemoteSession(t.Context(), ti.conn, session.ID, session.OrganizationID, upstreamtokens.RemoteSessionTokens{AccessToken: "access", RefreshToken: "refresh", KeepRefreshToken: false})
	require.ErrorIs(t, err, upstreamtokens.ErrUnattributed)

	stored := ti.stored(t, session.ID)
	require.False(t, stored.AccessTokenOrgEncrypted.Valid, "nothing is stored")
	require.False(t, stored.RefreshTokenOrgEncrypted.Valid)
}

func TestSetEMACredentialRefusesACredentialWithoutOrganization(t *testing.T) {
	t.Parallel()

	ti := newTestInstance(t)
	id := ti.plantEMACredential(t, nullText(), false, time.Now())

	_, err := ti.tokens.SetEMACredential(t.Context(), ti.conn, id, nullText(), "ema access")
	require.ErrorIs(t, err, upstreamtokens.ErrUnattributed)
}

func TestSetTrustedIssuerSessionRefusesASessionWithoutOrganization(t *testing.T) {
	t.Parallel()

	ti := newTestInstance(t)
	session := ti.createTrustedIssuerSession(t)

	_, err := ti.tokens.SetTrustedIssuerSession(t.Context(), ti.conn, session.ID, nullText(), upstreamtokens.TrustedIssuerSessionValues{
		IdentityAssertion: new("assertion"), RefreshToken: nil, UpstreamSubject: nil, Nonce: nil,
	})
	require.ErrorIs(t, err, upstreamtokens.ErrUnattributed)
}

func TestColumnsCoverEveryOrganizationKeyColumn(t *testing.T) {
	t.Parallel()

	ti := newTestInstance(t)
	got := map[string]bool{}
	for _, columns := range []orgencryption.CopyColumns{
		upstreamtokens.RemoteSessionAccessToken,
		upstreamtokens.RemoteSessionRefreshToken,
		upstreamtokens.EMACredentialAccessToken,
		upstreamtokens.TrustedIssuerSessionIdentityAssertion,
		upstreamtokens.TrustedIssuerSessionRefreshToken,
		upstreamtokens.TrustedIssuerSessionUpstreamSubject,
		upstreamtokens.TrustedIssuerSessionNonce,
	} {
		require.Equal(t, orgencryption.UseCaseOAuthSessionTokens, columns.UseCase, columns.OrgColumn)
		got[columns.OrgColumn] = true
	}

	want, err := repo.New(ti.conn).ListOrganizationKeyTokenColumnsFixture(t.Context())
	require.NoError(t, err)
	require.NotEmpty(t, want)
	for _, column := range want {
		require.True(t, got[column], "%s has no column of upstreamtokens to seal its values for", column)
	}
	require.Len(t, got, len(want), "every column of upstreamtokens names an organization-key column of the use case's tables")
}

func TestSessionOrganizationOfAProjectClientWithoutOrganization(t *testing.T) {
	t.Parallel()

	ti := newTestInstance(t)
	client, err := repo.New(ti.conn).CreateRemoteSessionClient(t.Context(), repo.CreateRemoteSessionClientParams{
		ProjectID:               uuid.NullUUID{UUID: ti.projectID, Valid: true},
		OrganizationID:          nullText(),
		RemoteSessionIssuerID:   ti.remoteIssuerID,
		ClientID:                "client-" + uuid.NewString(),
		TokenEndpointAuthMethod: conv.ToPGText("none"),
	})
	require.NoError(t, err)

	organization, err := repo.New(ti.conn).GetRemoteSessionClientSessionOrganization(t.Context(), client.ID)
	require.NoError(t, err)
	require.Equal(t, ti.orgID, organization, "the key check uses the organization a session under the client is stored with")

	session, err := repo.New(ti.conn).CreateRemoteSessionFixture(t.Context(), repo.CreateRemoteSessionFixtureParams{
		SubjectUrn:            urn.NewUserSubject("user_" + uuid.NewString()),
		UserSessionIssuerID:   ti.userSessionIssuer,
		RemoteSessionClientID: client.ID,
	})
	require.NoError(t, err)
	require.Equal(t, conv.ToPGText(organization), session.OrganizationID, "the same organization the session row records")
}
