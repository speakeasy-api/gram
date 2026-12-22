package remotesessions_test

import (
	"context"
	"errors"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/cache"
	"github.com/speakeasy-api/gram/server/internal/remotesessions"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/remotesessionmetrics"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/repo"
	"github.com/speakeasy-api/gram/server/internal/testenv"
)

type failingAddCache struct {
	cache.Cache
}

func (failingAddCache) Add(context.Context, string, time.Duration) (bool, error) {
	return false, errors.New("cache unavailable")
}

// A definitive invalid_grant invalidates the refresh grant, not necessarily
// the current access token. RefreshNow clears the dead grant without deleting
// the session, so proactive refresh cannot force a reconnect.
func TestRefreshNow_InvalidGrant_ClearsRefreshGrantWhenCacheUnavailable(t *testing.T) {
	t.Parallel()

	var refreshAttempts atomic.Int32
	ctx, env := newSyntheticExpiryEnv(t, "refreshnow-invalid-grant", func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if r.Form.Get("grant_type") != "refresh_token" {
			_, _ = w.Write([]byte(`{"access_token":"expired-access","refresh_token":"dead-refresh"}`))
			return
		}
		refreshAttempts.Add(1)
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"error":"invalid_grant","error_description":"Unknown or invalid refresh token."}`))
	})
	env.refresher = env.newRefresher(testenv.NewMeterProvider(t), failingAddCache{Cache: cache.NoopCache})

	session, err := env.q.GetActiveRemoteSession(ctx, repo.GetActiveRemoteSessionParams{
		SubjectUrn:            env.subject,
		RemoteSessionClientID: env.clientID,
	})
	require.NoError(t, err)

	result, err := env.refresher.RefreshNow(ctx, session, "", remotesessionmetrics.RefreshTriggerScheduled, remotesessions.RefreshAttribution{})
	require.Error(t, err)
	require.Empty(t, result.Outcome)
	require.Empty(t, result.AccessToken)

	active, err := env.q.GetActiveRemoteSession(ctx, repo.GetActiveRemoteSessionParams{
		SubjectUrn:            env.subject,
		RemoteSessionClientID: env.clientID,
	})
	require.NoError(t, err)
	require.False(t, active.RefreshTokenOrgEncrypted.Valid)
	require.False(t, active.RefreshExpiresAt.Valid)

	statuses, err := env.mgr.RemoteSessionStatuses(
		ctx,
		env.subject,
		env.projectID,
		env.organizationID,
		env.session.UserSessionIssuerID,
	)
	require.NoError(t, err)
	require.Equal(t, remotesessions.RemoteSessionActive, statuses[env.clientID].Status)
	require.False(t, statuses[env.clientID].CanRefresh)

	resolved, err := env.mgr.ResolveAccessToken(ctx, remotesessions.RefreshAttribution{}, env.clientID, env.subject, "")
	require.NoError(t, err)
	require.Equal(t, "expired-access", resolved, "unknown-expiry access remains usable")
	require.EqualValues(t, 1, refreshAttempts.Load(), "cache failure must not prevent the upstream attempt")
}

// Datadog's token endpoint wraps the RFC 6749 §5.2 invalid_grant in its
// API-wide {"errors": [string]} envelope; the flattened code is still
// definitive and clears the dead grant.
func TestRefreshNow_InvalidGrant_DatadogErrorsArray_ClearsRefreshGrant(t *testing.T) {
	t.Parallel()

	active, failure, tokenErr := refreshNowAgainstUpstreamError(
		t,
		"refreshnow-datadog-errors",
		http.StatusBadRequest,
		`{"errors": ["invalid_grant - Invalid or expired refresh token or code verifier."]}`,
	)

	require.Equal(t, remotesessionmetrics.RefreshOutcomeInvalidGrant, failure.Outcome)
	require.Equal(t, "invalid_grant: Invalid or expired refresh token or code verifier.", tokenErr.Reason)
	require.False(t, active.RefreshTokenOrgEncrypted.Valid)
	require.False(t, active.RefreshExpiresAt.Valid)
}

// Dub never emits invalid_grant; its exact "Refresh token not found" message
// is the last-chance vendor signal that clears the dead grant.
func TestRefreshNow_InvalidGrant_DubRefreshTokenNotFound_ClearsRefreshGrant(t *testing.T) {
	t.Parallel()

	active, failure, tokenErr := refreshNowAgainstUpstreamError(
		t,
		"refreshnow-dub-dead-grant",
		http.StatusUnauthorized,
		`{"error":{"code":"unauthorized","message":"Refresh token not found.","doc_url":"https://dub.co/docs/api-reference/errors#unauthorized"}}`,
	)

	require.Equal(t, remotesessionmetrics.RefreshOutcomeInvalidGrant, failure.Outcome)
	require.Equal(t, "invalid_grant: Refresh token not found.", tokenErr.Reason)
	require.False(t, active.RefreshTokenOrgEncrypted.Valid)
	require.False(t, active.RefreshExpiresAt.Valid)
}

// GitHub answers a revoked or expired refresh token with HTTP 200 and
// {"error":"bad_refresh_token"}. The 2xx status must not hide the dead grant:
// the body is read as invalid_grant, the attempt is filed as an upstream
// invalid_grant rather than an internal error, and the refresh grant is
// cleared.
func TestRefreshNow_InvalidGrant_GitHubSuccessStatusErrorBody_ClearsRefreshGrant(t *testing.T) {
	t.Parallel()

	active, failure, tokenErr := refreshNowAgainstUpstreamError(
		t,
		"refreshnow-github-200-error",
		http.StatusOK,
		`{"error":"bad_refresh_token","error_description":"The refresh token passed is incorrect or expired.","error_uri":"https://docs.github.com/apps/oauth-apps/troubleshooting"}`,
	)

	require.Equal(t, remotesessionmetrics.RefreshOutcomeInvalidGrant, failure.Outcome, "the 2xx status is carried so the attempt is not filed as internal_error")
	require.Equal(t, "invalid_grant: The refresh token passed is incorrect or expired.", tokenErr.Reason)
	require.Equal(t, "bad_refresh_token", tokenErr.UpstreamCode(), "the code is logged as the provider sent it")
	require.NotContains(t, tokenErr.Error(), "docs.github.com", "the raw body never reaches the cause")
	require.False(t, active.RefreshTokenOrgEncrypted.Valid)
	require.False(t, active.RefreshExpiresAt.Valid)
}

// A 2xx body that carries neither a token set nor an OAuth error says nothing
// about the grant, so it stays a transient failure and the refresh grant
// survives for the next attempt.
func TestRefreshNow_EmptySuccessBody_KeepsRefreshGrant(t *testing.T) {
	t.Parallel()

	active, failure, tokenErr := refreshNowAgainstUpstreamError(
		t,
		"refreshnow-empty-200",
		http.StatusOK,
		`{}`,
	)

	require.Equal(t, remotesessionmetrics.RefreshOutcomeInternalError, failure.Outcome)
	require.Equal(t, "the Authorization Server returned no access token", tokenErr.Reason)
	require.Empty(t, tokenErr.UpstreamCode())
	require.True(t, active.RefreshTokenOrgEncrypted.Valid, "an empty success body must not clear the grant")
}

// A client authentication failure under the same vendor code is fixed by
// correcting the client configuration, so the still-valid refresh grant must
// survive it.
func TestRefreshNow_DubClientAuthFailure_KeepsRefreshGrant(t *testing.T) {
	t.Parallel()

	active, failure, tokenErr := refreshNowAgainstUpstreamError(
		t,
		"refreshnow-dub-client-auth",
		http.StatusUnauthorized,
		`{"error":{"code":"unauthorized","message":"Invalid client_secret"}}`,
	)

	require.Equal(t, remotesessionmetrics.RefreshOutcomeRejected, failure.Outcome)
	require.Equal(t, "unauthorized: Invalid client_secret", tokenErr.Reason)
	require.True(t, active.RefreshTokenOrgEncrypted.Valid, "a recoverable failure must not clear the grant")
}

// vantaExpiredSignInBody is Vanta's refusal of a refresh for a sign-in it ended.
const vantaExpiredSignInBody = `{"error":"unauthorized_client","error_description":"Unauthorized client"}`

// From Vanta's issuer that refusal is a dead grant.
func TestRefreshNow_InvalidGrant_VantaUnauthorizedClient_ClearsRefreshGrant(t *testing.T) {
	t.Parallel()

	active, failure, tokenErr := refreshNowAgainstUpstreamError(
		t,
		"refreshnow-vanta-dead-grant",
		http.StatusForbidden,
		vantaExpiredSignInBody,
		func(o *syntheticLoginOptions) { o.tokenResponseIssuer = "https://mcp.vanta.com" },
	)

	require.Equal(t, remotesessionmetrics.RefreshOutcomeInvalidGrant, failure.Outcome)
	require.NotErrorIs(t, failure, remotesessions.ErrRemoteSessionMisconfigured)
	require.NotErrorIs(t, failure, remotesessions.ErrRemoteSessionUnavailable)
	require.Equal(t, "invalid_grant: the provider ended this sign-in; sign in again", tokenErr.Reason)
	require.Equal(t, "unauthorized_client", tokenErr.UpstreamCode())
	require.False(t, active.RefreshTokenOrgEncrypted.Valid)
	require.False(t, active.RefreshExpiresAt.Valid)
}

// From any other issuer it stays a client rejection.
func TestRefreshNow_UnauthorizedClientFromOtherIssuer_KeepsRefreshGrant(t *testing.T) {
	t.Parallel()

	active, failure, tokenErr := refreshNowAgainstUpstreamError(
		t,
		"refreshnow-unauthorized-client",
		http.StatusForbidden,
		vantaExpiredSignInBody,
	)

	require.Equal(t, remotesessionmetrics.RefreshOutcomeRejected, failure.Outcome)
	require.ErrorIs(t, failure, remotesessions.ErrRemoteSessionMisconfigured)
	require.Equal(t, "unauthorized_client: Unauthorized client", tokenErr.Reason)
	require.True(t, active.RefreshTokenOrgEncrypted.Valid, "a client rejection must not clear the grant")
}

// refreshNowAgainstUpstreamError links a session whose access token has
// expired, makes the outbound token endpoint answer every refresh with the
// given status and body, runs RefreshNow once, and returns the session row as
// persisted afterwards together with the classified refresh failure and the
// operator-actionable refresh error inside it.
func refreshNowAgainstUpstreamError(t *testing.T, slugSuffix string, status int, body string, opts ...syntheticLoginOption) (repo.RemoteSession, *remotesessions.RefreshError, *remotesessions.TokenRefreshError) {
	t.Helper()

	ctx, env := newSyntheticExpiryEnv(t, slugSuffix, func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if r.Form.Get("grant_type") != "refresh_token" {
			_, _ = w.Write([]byte(`{"access_token":"expired-access","refresh_token":"dead-refresh"}`))
			return
		}
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}, opts...)

	session, err := env.q.GetActiveRemoteSession(ctx, repo.GetActiveRemoteSessionParams{
		SubjectUrn:            env.subject,
		RemoteSessionClientID: env.clientID,
	})
	require.NoError(t, err)

	result, refreshErr := env.refresher.RefreshNow(ctx, session, "", remotesessionmetrics.RefreshTriggerScheduled, remotesessions.RefreshAttribution{})
	require.Error(t, refreshErr)
	require.Empty(t, result.Outcome)
	require.Empty(t, result.AccessToken)
	var failure *remotesessions.RefreshError
	require.ErrorAs(t, refreshErr, &failure)
	var tokenErr *remotesessions.TokenRefreshError
	require.ErrorAs(t, refreshErr, &tokenErr)

	active, err := env.q.GetActiveRemoteSession(ctx, repo.GetActiveRemoteSessionParams{
		SubjectUrn:            env.subject,
		RemoteSessionClientID: env.clientID,
	})
	require.NoError(t, err)
	return active, failure, tokenErr
}
