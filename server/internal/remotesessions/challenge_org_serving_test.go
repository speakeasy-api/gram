package remotesessions_test

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/remotesessions"
	remotesessions_repo "github.com/speakeasy-api/gram/server/internal/remotesessions/repo"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/testenv/testrepo"
	usersessionsrepo "github.com/speakeasy-api/gram/server/internal/usersessions/repo"
)

// TestCompleteRemoteLogin_RefusesUnservedOrganization verifies that an
// in-flight remote login callback fails closed without exchanging the upstream
// code or storing a remote_sessions row when the organization is disabled or
// not whitelisted.
func TestCompleteRemoteLogin_RefusesUnservedOrganization(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name        string
		whitelisted bool
		disabled    bool
	}{
		{name: "disabled", whitelisted: true, disabled: true},
		{name: "not_whitelisted", whitelisted: false, disabled: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			var spy upstreamSpy
			ctx, fx := setupResourceDanceFixture(t, "https://mcp.example.com/mcp", "set", &spy)

			authURL, err := fx.mgr.BuildAuthorizationUrl(ctx, fx.parent, fx.clients[0])
			require.NoError(t, err)
			parsed, err := url.Parse(authURL)
			require.NoError(t, err)

			require.NoError(t, testrepo.New(fx.ti.conn).SetOrganizationServingStateFixture(ctx, testrepo.SetOrganizationServingStateFixtureParams{
				ID:          fx.parent.OrganizationID,
				Whitelisted: tc.whitelisted,
				Disabled:    tc.disabled,
			}))

			req := httptest.NewRequestWithContext(ctx, http.MethodGet, "/mcp/remote_login_callback?code=fake-code&state="+url.QueryEscape(parsed.Query().Get("state")), nil)
			_, err = fx.mgr.CompleteRemoteLogin(req)

			var shareable *oops.ShareableError
			require.ErrorAs(t, err, &shareable)
			require.Equal(t, oops.CodeUnauthorized, shareable.Code)
			require.ErrorIs(t, err, remotesessions.ErrTypedAuthorizationChanged)
			require.Nil(t, spy.form, "upstream code exchange must not run for an unserved organization")

			count, countErr := remotesessions_repo.New(fx.ti.conn).CountActiveRemoteSessionsByClientID(ctx, fx.clients[0].ID)
			require.NoError(t, countErr)
			require.Zero(t, count)
		})
	}
}

// TestHandleRemoteLoginCallback_ConcurrentOrgServingChangeRejectsGrant verifies
// that a callback waiting on publication locks inside the grant-write
// transaction does not persist a grant or its upstream tokens when the
// organization is disabled or unwhitelisted concurrently.
func TestHandleRemoteLoginCallback_ConcurrentOrgServingChangeRejectsGrant(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name        string
		whitelisted bool
		disabled    bool
	}{
		{name: "disabled", whitelisted: true, disabled: true},
		{name: "not_whitelisted", whitelisted: false, disabled: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			spy := &revocationSpy{}
			ctx, fx := seedRemoteLoginInFlight(t, "cb-org-race-"+tc.name, spy)

			// Hold the issuer lock so the callback passes the pre-exchange and
			// post-exchange checks, exchanges the upstream code, and waits inside
			// the grant-write transaction.
			tx := testenv.BeginTx(t, ctx, fx.ti.conn)
			_, err := usersessionsrepo.New(tx).LockUserSessionIssuer(ctx, usersessionsrepo.LockUserSessionIssuerParams{
				ID:        fx.userIssuer,
				ProjectID: fx.projectID,
			})
			require.NoError(t, err)

			done := make(chan error, 1)
			go func() {
				done <- fx.mgr.HandleRemoteLoginCallback(httptest.NewRecorder(), callbackRequest(ctx, fx, "org-race-code"))
			}()

			testenv.WaitForBackendsBlockedBy(t, ctx, fx.ti.conn, testenv.BackendPID(tx), 1)

			require.NoError(t, testrepo.New(fx.ti.conn).SetOrganizationServingStateFixture(ctx, testrepo.SetOrganizationServingStateFixtureParams{
				ID:          fx.organizationID,
				Whitelisted: tc.whitelisted,
				Disabled:    tc.disabled,
			}))
			require.NoError(t, tx.Commit(ctx))

			select {
			case err = <-done:
				var shareable *oops.ShareableError
				require.ErrorAs(t, err, &shareable)
				require.Equal(t, oops.CodeUnauthorized, shareable.Code)
				require.ErrorIs(t, err, remotesessions.ErrTypedAuthorizationChanged)
			case <-time.After(5 * time.Second):
				t.Fatal("callback did not finish after issuer lock released")
			}

			q := remotesessions_repo.New(fx.ti.conn)
			_, err = q.GetActiveRemoteSession(ctx, remotesessions_repo.GetActiveRemoteSessionParams{
				SubjectUrn:            fx.subject,
				RemoteSessionClientID: fx.clientID,
			})
			require.ErrorIs(t, err, pgx.ErrNoRows, "no grant may be persisted for an unserved organization")

			accessCopies, err := q.CountRemoteSessionAccessTokenCopies(ctx, fx.organizationID)
			require.NoError(t, err)
			require.Zero(t, accessCopies.ValueCount)

			refreshCopies, err := q.CountRemoteSessionRefreshTokenCopies(ctx, fx.organizationID)
			require.NoError(t, err)
			require.Zero(t, refreshCopies.ValueCount)

			require.Equal(t, []string{"cb-refresh"}, spy.revokedTokens())
		})
	}
}

// TestCompleteRemoteLogin_OrgLookupErrorReturnsUnexpected verifies that a
// database error during organization eligibility lookup returns an internal
// server error rather than reporting revoked authorization.
func TestCompleteRemoteLogin_OrgLookupErrorReturnsUnexpected(t *testing.T) {
	t.Parallel()

	var spy upstreamSpy
	ctx, fx := setupResourceDanceFixture(t, "https://mcp.example.com/mcp", "set", &spy)

	authURL, err := fx.mgr.BuildAuthorizationUrl(ctx, fx.parent, fx.clients[0])
	require.NoError(t, err)
	parsed, err := url.Parse(authURL)
	require.NoError(t, err)

	// Close the database pool after Redis state is stored so the callback
	// consumes Redis state and hits a database failure during the organization
	// lookup.
	fx.ti.conn.Close()

	req := httptest.NewRequestWithContext(ctx, http.MethodGet, "/mcp/remote_login_callback?code=fake-code&state="+url.QueryEscape(parsed.Query().Get("state")), nil)
	_, err = fx.mgr.CompleteRemoteLogin(req)

	var shareable *oops.ShareableError
	require.ErrorAs(t, err, &shareable)
	require.Equal(t, oops.CodeUnexpected, shareable.Code)
	require.NotErrorIs(t, err, remotesessions.ErrTypedAuthorizationChanged)
	require.Nil(t, spy.form)
}
