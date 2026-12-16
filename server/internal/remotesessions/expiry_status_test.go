package remotesessions_test

import (
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/remotesessions"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/repo"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/upstreamtokens"
)

// The consent statuses name, from stored rows alone, which fact keeps an expired grant from being used.
func TestRemoteSessionStatuses_NameWhyAGrantExpired(t *testing.T) {
	t.Parallel()

	past := time.Now().Add(-2 * time.Hour)
	for _, tc := range []struct {
		name  string
		setup func(t *testing.T, env syntheticExpiryEnv)
		want  remotesessions.ExpiryCause
	}{
		{name: "no refresh token", want: remotesessions.ExpiryNoRefreshToken, setup: func(t *testing.T, env syntheticExpiryEnv) {
			t.Helper()
			setGrant(t, env, "", pgtype.Timestamptz{}, pgtype.Timestamptz{})
		}},
		{name: "refresh deadline", want: remotesessions.ExpiryRefreshExpired, setup: func(t *testing.T, env syntheticExpiryEnv) {
			t.Helper()
			setGrant(t, env, "refresh", conv.ToPGTimestamptz(past), pgtype.Timestamptz{})
		}},
		{name: "authorization deadline", want: remotesessions.ExpiryAuthorizationEnded, setup: func(t *testing.T, env syntheticExpiryEnv) {
			t.Helper()
			setGrant(t, env, "refresh", pgtype.Timestamptz{}, conv.ToPGTimestamptz(past))
		}},
		{name: "client maximum duration", want: remotesessions.ExpiryMaximumDuration, setup: func(t *testing.T, env syntheticExpiryEnv) {
			t.Helper()
			setClientLimits(t, env, pgtype.Int4{}, pgtype.Int4{Int32: 3600, Valid: true})
			setSessionTimes(t, env, past, time.Now())
		}},
		{name: "client inactivity limit", want: remotesessions.ExpiryInactivityLimit, setup: func(t *testing.T, env syntheticExpiryEnv) {
			t.Helper()
			setClientLimits(t, env, pgtype.Int4{Int32: 3600, Valid: true}, pgtype.Int4{})
			setSessionTimes(t, env, time.Now(), past)
		}},
		{name: "registration rejected", want: remotesessions.ExpiryRegistrationRejected, setup: func(t *testing.T, env syntheticExpiryEnv) {
			t.Helper()
			setGrant(t, env, "", pgtype.Timestamptz{}, pgtype.Timestamptz{})
			client, err := env.q.GetRemoteSessionClientWithIssuerByID(t.Context(), env.clientID)
			require.NoError(t, err)
			_, err = env.q.MarkRemoteSessionClientUpstreamRejected(t.Context(), repo.MarkRemoteSessionClientUpstreamRejectedParams{ID: env.clientID, ClientID: client.ExternalClientID})
			require.NoError(t, err)
		}},
		{name: "unreadable sign-in", want: remotesessions.ExpirySignInUnreadable, setup: func(t *testing.T, env syntheticExpiryEnv) {
			t.Helper()
			storeTokens(t, env, "", "", time.Hour)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var refreshes atomic.Int32
			env, _ := unreadableEnv(t, "expiry-cause", &refreshes, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusServiceUnavailable) })
			require.Equal(t, remotesessions.ExpiryNone, storedSessionStatus(t, env).ExpiredBecause, "a live grant names no cause")
			tc.setup(t, env)
			state := storedSessionStatus(t, env)
			require.Equal(t, remotesessions.RemoteSessionExpired, state.Status)
			require.Equal(t, tc.want, state.ExpiredBecause)
		})
	}
}

// setGrant stores a readable access token that has expired, with refresh as the refresh token (none when empty).
func setGrant(t *testing.T, env syntheticExpiryEnv, refresh string, refreshExpiresAt, authorizationExpiresAt pgtype.Timestamptz) {
	t.Helper()
	refreshToken := pgtype.Text{}
	if refresh != "" {
		refreshToken = conv.ToPGText(sealSessionToken(t, env.db, env.clientID, upstreamtokens.RemoteSessionRefreshToken, refresh))
	}
	current, err := env.q.GetActiveRemoteSession(t.Context(), repo.GetActiveRemoteSessionParams{SubjectUrn: env.subject, RemoteSessionClientID: env.clientID})
	require.NoError(t, err)
	_, err = env.q.UpdateRemoteSessionTokensIfUnchangedFixture(t.Context(), repo.UpdateRemoteSessionTokensIfUnchangedFixtureParams{
		SubjectUrn: env.subject, RemoteSessionClientID: env.clientID, ExpectedUpdatedAt: current.UpdatedAt,
		AccessTokenOrgEncrypted: sealSessionToken(t, env.db, env.clientID, upstreamtokens.RemoteSessionAccessToken, "access"), AccessExpiresAt: conv.ToPGTimestamptz(time.Now().Add(-time.Hour)),
		RefreshTokenOrgEncrypted: refreshToken, RefreshTokenRotated: true, RefreshExpiresAt: refreshExpiresAt,
		AuthorizationExpiresAt: authorizationExpiresAt, Scopes: current.Scopes,
	})
	require.NoError(t, err)
}

func setClientLimits(t *testing.T, env syntheticExpiryEnv, inactivity, maximum pgtype.Int4) {
	t.Helper()
	require.NoError(t, env.q.SetRemoteSessionClientLifetimeFixture(t.Context(), repo.SetRemoteSessionClientLifetimeFixtureParams{
		SessionInactivityTimeoutSeconds: inactivity, SessionMaximumDurationSeconds: maximum,
		ID: env.clientID, ProjectID: conv.ToNullUUID(env.projectID),
	}))
}

func setSessionTimes(t *testing.T, env syntheticExpiryEnv, authorizedAt, lastUsedAt time.Time) {
	t.Helper()
	require.NoError(t, env.q.SetRemoteSessionLifetimeFixture(t.Context(), repo.SetRemoteSessionLifetimeFixtureParams{
		AuthorizedAt: conv.ToPGTimestamptz(authorizedAt), LastUsedAt: conv.ToPGTimestamptz(lastUsedAt),
		ID: env.session.ID, ProjectID: conv.ToNullUUID(env.projectID),
	}))
}
