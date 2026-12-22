package remotesessions

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/remotesessions/remotesessionmetrics"
)

// Pins the mapping from every failure shape RefreshNow can produce onto the
// outbound refresh metric's outcome set. The ordering matters at three
// points: the POST and the store run detached, so their deadlines are never the
// caller's, any other deadline is the caller's only when its context has expired,
// and invalid_grant and invalid_client win over the 429 and 5xx buckets because
// the grant is cleared on any status.
func TestRefreshOutcomeForError(t *testing.T) {
	t.Parallel()

	expired, cancel := context.WithDeadline(t.Context(), time.Now().Add(-time.Second))
	defer cancel()

	cases := []struct {
		name string
		// callerGone runs the case against a context whose own deadline has
		// already passed, standing in for a caller that stopped waiting.
		callerGone bool
		err        error
		want       remotesessionmetrics.RefreshOutcome
	}{
		{
			name: "no refresh grant",
			err:  ErrNoValidToken,
			want: remotesessionmetrics.RefreshOutcomeNoGrant,
		},
		{
			name: "caller canceled before the POST",
			err:  fmt.Errorf("re-read active remote_session: %w", context.Canceled),
			want: remotesessionmetrics.RefreshOutcomeCanceled,
		},
		{
			name:       "caller's own deadline expired before the POST",
			callerGone: true,
			err:        fmt.Errorf("re-read active remote_session: %w", context.DeadlineExceeded),
			want:       remotesessionmetrics.RefreshOutcomeCanceled,
		},
		{
			name:       "POST's internal timeout after the caller left",
			callerGone: true,
			err:        fmt.Errorf("post refresh: %w: %w", errRefreshUpstreamUnreachable, context.DeadlineExceeded),
			want:       remotesessionmetrics.RefreshOutcomeUnreachable,
		},
		{
			name:       "tokens not stored after the caller left",
			callerGone: true,
			err:        fmt.Errorf("persist refreshed session: %w: %w", errRefreshOutcomeNotStored, context.DeadlineExceeded),
			want:       remotesessionmetrics.RefreshOutcomeInternalError,
		},
		{
			name: "POST's internal timeout with a live caller",
			err:  fmt.Errorf("post refresh: %w: %w", errRefreshUpstreamUnreachable, context.DeadlineExceeded),
			want: remotesessionmetrics.RefreshOutcomeUnreachable,
		},
		{
			name: "connection refused",
			err:  fmt.Errorf("post refresh: %w: %w", errRefreshUpstreamUnreachable, errors.New("dial tcp: connection refused")),
			want: remotesessionmetrics.RefreshOutcomeUnreachable,
		},
		{
			name: "database failure",
			err:  errors.New("re-read active remote_session: connection reset"),
			want: remotesessionmetrics.RefreshOutcomeInternalError,
		},
		{
			name: "configuration error before the POST",
			err:  newTokenRefreshError("the Authorization Server has no token endpoint configured", nil, refreshRemedyAdministrator),
			want: remotesessionmetrics.RefreshOutcomeInternalError,
		},
		{
			name: "lost compare-and-swap after the POST",
			err:  newTokenRefreshError("the session was rotated by another request", errRefreshNotApplied, refreshRemedyRetry),
			want: remotesessionmetrics.RefreshOutcomeInternalError,
		},
		{
			name: "rate limited",
			err:  newTokenRefreshErrorFromHTTP("", http.StatusTooManyRequests, "429 Too Many Requests", []byte(`{"error":"temporarily_unavailable"}`)),
			want: remotesessionmetrics.RefreshOutcomeRateLimited,
		},
		{
			name: "rate limited with no body",
			err:  newTokenRefreshErrorFromHTTP("", http.StatusTooManyRequests, "429 Too Many Requests", nil),
			want: remotesessionmetrics.RefreshOutcomeRateLimited,
		},
		{
			name: "5xx with a parsed non-invalid_grant body",
			err:  newTokenRefreshErrorFromHTTP("", http.StatusServiceUnavailable, "503 Service Unavailable", []byte(`{"error":"temporarily_unavailable"}`)),
			want: remotesessionmetrics.RefreshOutcomeUpstreamError,
		},
		{
			name: "5xx with no body",
			err:  newTokenRefreshErrorFromHTTP("", http.StatusBadGateway, "502 Bad Gateway", nil),
			want: remotesessionmetrics.RefreshOutcomeUpstreamError,
		},
		{
			name: "invalid_grant",
			err:  newTokenRefreshErrorFromHTTP("", http.StatusBadRequest, "400 Bad Request", []byte(`{"error":"invalid_grant","error_description":"expired"}`)),
			want: remotesessionmetrics.RefreshOutcomeInvalidGrant,
		},
		{
			name: "vendor-shaped invalid_grant",
			err:  newTokenRefreshErrorFromHTTP("", http.StatusBadRequest, "400 Bad Request", []byte(`{"errors": ["invalid_grant - Invalid or expired refresh token or code verifier."]}`)),
			want: remotesessionmetrics.RefreshOutcomeInvalidGrant,
		},
		{
			name: "invalid_grant on a 429 still cleared the grant",
			err:  newTokenRefreshErrorFromHTTP("", http.StatusTooManyRequests, "429 Too Many Requests", []byte(`{"error":"invalid_grant"}`)),
			want: remotesessionmetrics.RefreshOutcomeInvalidGrant,
		},
		{
			name: "invalid_grant on a 5xx still cleared the grant",
			err:  newTokenRefreshErrorFromHTTP("", http.StatusInternalServerError, "500 Internal Server Error", []byte(`{"error":"invalid_grant"}`)),
			want: remotesessionmetrics.RefreshOutcomeInvalidGrant,
		},
		{
			name: "invalid_client: the issuer no longer recognizes the client",
			err:  newTokenRefreshErrorFromHTTP("", http.StatusUnauthorized, "401 Unauthorized", []byte(`{"error":"invalid_client","error_description":"Client not found"}`)),
			want: remotesessionmetrics.RefreshOutcomeInvalidClient,
		},
		{
			name: "invalid_client on a 429 still marked the client",
			err:  newTokenRefreshErrorFromHTTP("", http.StatusTooManyRequests, "429 Too Many Requests", []byte(`{"error":"invalid_client"}`)),
			want: remotesessionmetrics.RefreshOutcomeInvalidClient,
		},
		{
			name: "invalid_client on a 5xx still marked the client",
			err:  newTokenRefreshErrorFromHTTP("", http.StatusBadGateway, "502 Bad Gateway", []byte(`{"error":"invalid_client"}`)),
			want: remotesessionmetrics.RefreshOutcomeInvalidClient,
		},
		{
			name: "parsed non-invalid_grant code",
			err:  newTokenRefreshErrorFromHTTP("", http.StatusUnauthorized, "401 Unauthorized", []byte(`{"error":"unauthorized_client"}`)),
			want: remotesessionmetrics.RefreshOutcomeRejected,
		},
		{
			name: "unparsed 4xx body",
			err:  newTokenRefreshErrorFromHTTP("", http.StatusForbidden, "403 Forbidden", []byte(`<html>forbidden</html>`)),
			want: remotesessionmetrics.RefreshOutcomeRejectedUnparsed,
		},
		{
			name: "2xx body carrying a vendor dead-grant code (GitHub)",
			err:  mustSuccessBodyError(t, http.StatusOK, "200 OK", []byte(`{"error":"bad_refresh_token","error_description":"The refresh token passed is incorrect or expired."}`)),
			want: remotesessionmetrics.RefreshOutcomeInvalidGrant,
		},
		{
			name: "2xx body carrying invalid_client",
			err:  mustSuccessBodyError(t, http.StatusOK, "200 OK", []byte(`{"error":"invalid_client"}`)),
			want: remotesessionmetrics.RefreshOutcomeInvalidClient,
		},
		{
			name: "2xx body carrying another code",
			err:  mustSuccessBodyError(t, http.StatusOK, "200 OK", []byte(`{"error":"unauthorized_client"}`)),
			want: remotesessionmetrics.RefreshOutcomeRejected,
		},
		{
			name: "2xx fallback with no status code",
			err:  newTokenRefreshError("the Authorization Server returned no access token", nil, refreshRemedyAdministrator),
			want: remotesessionmetrics.RefreshOutcomeInternalError,
		},
		{
			name: "wrapped in context",
			err:  fmt.Errorf("resolve access token: %w", newTokenRefreshErrorFromHTTP("", http.StatusBadRequest, "400 Bad Request", []byte(`{"error":"invalid_grant"}`))),
			want: remotesessionmetrics.RefreshOutcomeInvalidGrant,
		},
	}

	for _, tc := range cases {
		ctx := t.Context()
		if tc.callerGone {
			ctx = expired
		}
		require.Equal(t, tc.want, refreshOutcomeForError(ctx, tc.err), tc.name)
	}
}

// mustSuccessBodyError builds the error refreshSessionTokens returns for a 2xx
// token response whose body carries an OAuth error; the body must parse.
func mustSuccessBodyError(t *testing.T, statusCode int, status string, body []byte) error {
	t.Helper()
	err, ok := newTokenRefreshErrorFromSuccessBody("", statusCode, status, body)
	require.True(t, ok, "body carries no recognizable OAuth error")
	return err
}

func TestRefreshPostDeadlineStaysInsideLease(t *testing.T) {
	t.Parallel()

	now := time.Now()
	require.Equal(t, now.Add(refreshUpstreamTimeout), refreshPostDeadline(now, now), "a fresh lease leaves the full timeout")

	lateSetup := now.Add(-5 * time.Second)
	require.Equal(t, lateSetup.Add(refreshLockTTL-refreshLeaseMargin), refreshPostDeadline(lateSetup, now), "slow setup shortens the POST, never the lease")

	spent := now.Add(-refreshLockTTL)
	require.False(t, refreshPostDeadline(spent, now).After(now), "a spent lease allows no POST")
}
