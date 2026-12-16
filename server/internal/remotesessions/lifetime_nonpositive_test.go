package remotesessions_test

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/remotesessions"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/remotesessionmetrics"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/repo"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/upstreamtokens"
)

// reconnectSyntheticLogin runs a second sign-in for the subject and client of env.
func reconnectSyntheticLogin(t *testing.T, ctx context.Context, env syntheticExpiryEnv) repo.RemoteSession {
	t.Helper()
	clients, err := env.mgr.ListClients(ctx, env.projectID, env.organizationID, env.session.UserSessionIssuerID)
	require.NoError(t, err)
	require.Len(t, clients, 1)
	subject := env.subject
	authURL, err := env.mgr.BuildAuthorizationUrl(ctx, remotesessions.ParentChallenge{
		ID:                  env.parentID,
		ProjectID:           env.projectID,
		OrganizationID:      env.organizationID,
		UserSessionIssuerID: env.session.UserSessionIssuerID,
		Subject:             &subject,
		McpSlug:             "synthetic-mcp-reconnect",
		McpServerID:         env.mcpServerID,
		FinalRedirectURI:    "",
		Resource:            "",
	}, clients[0])
	require.NoError(t, err)
	parsed, err := url.Parse(authURL)
	require.NoError(t, err)
	query := url.Values{"code": {"upstream-code"}, "state": {parsed.Query().Get("state")}}
	_, err = env.callback(t, query.Encode())
	require.NoError(t, err)
	return activeSession(t, ctx, env)
}

func activeSession(t *testing.T, ctx context.Context, env syntheticExpiryEnv) repo.RemoteSession {
	t.Helper()
	row, err := env.q.GetActiveRemoteSession(ctx, repo.GetActiveRemoteSessionParams{SubjectUrn: env.subject, RemoteSessionClientID: env.clientID})
	require.NoError(t, err)
	return row
}

func sessionStatus(t *testing.T, ctx context.Context, env syntheticExpiryEnv) remotesessions.RemoteSessionStatus {
	t.Helper()
	states, err := env.mgr.RemoteSessionStatuses(ctx, env.subject, env.projectID, env.organizationID, env.session.UserSessionIssuerID)
	require.NoError(t, err)
	return states[env.clientID].Status
}

func requireNoToken(t *testing.T, ctx context.Context, env syntheticExpiryEnv) {
	t.Helper()
	token, err := env.mgr.ResolveAccessToken(ctx, remotesessions.RefreshAttribution{}, env.clientID, env.subject, "")
	require.NoError(t, err)
	require.Empty(t, token)
}

// storeGrantDeadlines overwrites the grant's deadlines.
func storeGrantDeadlines(t *testing.T, ctx context.Context, env syntheticExpiryEnv, access, refresh, authorization pgtype.Timestamptz) {
	t.Helper()
	row := activeSession(t, ctx, env)
	_, err := env.q.UpsertRemoteSessionFixture(ctx, repo.UpsertRemoteSessionFixtureParams{
		SubjectUrn:               row.SubjectUrn,
		UserSessionIssuerID:      row.UserSessionIssuerID,
		RemoteSessionClientID:    row.RemoteSessionClientID,
		AccessTokenOrgEncrypted:  row.AccessTokenOrgEncrypted.String,
		AccessExpiresAt:          access,
		RefreshTokenOrgEncrypted: row.RefreshTokenOrgEncrypted,
		AuthorizationExpiresAt:   authorization,
		RefreshExpiresAt:         refresh,
		Scopes:                   row.Scopes,
		Resource:                 row.Resource,
		AutoRefresh:              row.AutoRefresh,
		UpstreamSubject:          row.UpstreamSubject,
		UpstreamEmail:            row.UpstreamEmail,
		UpstreamDisplayName:      row.UpstreamDisplayName,
		IdentitySource:           row.IdentitySource,
		Enrichment:               row.Enrichment,
	})
	require.NoError(t, err)
}

func TestRemoteLoginCallback_UnusableLifetimeIsUnreported(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name   string
		fields string
	}{
		{name: "zero authorization", fields: `"authorization_expires_in":0`},
		{name: "negative authorization", fields: `"authorization_expires_in":-1`},
		{name: "zero refresh timeout", fields: `"refresh_token_timeout":0`},
		{name: "negative refresh timeout", fields: `"refresh_token_timeout":-3600`},
		{name: "both zero", fields: `"authorization_expires_in":0,"refresh_token_timeout":0`},
		{name: "overflowing authorization", fields: `"authorization_expires_in":9223372036854775807`},
		{name: "beyond int64", fields: `"authorization_expires_in":18446744073709551615`},
		{name: "fractional", fields: `"refresh_token_timeout":3600.5`},
		{name: "zero string", fields: `"authorization_expires_in":"0"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx, env := newSyntheticExpiryEnv(t, "unusable-"+uuid.NewString()[:8], func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = fmt.Fprintf(w, `{"access_token":"live-access","refresh_token":"live-refresh","token_type":"Bearer",%s}`, tc.fields)
			})

			require.False(t, env.session.AuthorizationExpiresAt.Valid)
			require.False(t, env.session.RefreshExpiresAt.Valid)
			require.Equal(t, remotesessions.RemoteSessionActive, sessionStatus(t, ctx, env))
			token, err := env.mgr.ResolveAccessToken(ctx, remotesessions.RefreshAttribution{}, env.clientID, env.subject, "")
			require.NoError(t, err)
			require.Equal(t, "live-access", token)
		})
	}
}

// A stored deadline that has passed stays final, and no refresh is tried against it.
func TestGenuinelyExpiredGrantStaysExpired(t *testing.T) {
	t.Parallel()

	past := conv.ToPGTimestamptz(time.Now().Add(-time.Minute))
	future := conv.ToPGTimestamptz(time.Now().Add(time.Hour))
	none := pgtype.Timestamptz{}
	for _, tc := range []struct {
		name                           string
		access, refresh, authorization pgtype.Timestamptz
	}{
		{name: "authorization ended", access: future, refresh: none, authorization: past},
		{name: "refresh ended with access expired", access: past, refresh: past, authorization: none},
		{name: "authorization ended with refresh live", access: past, refresh: future, authorization: past},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var tokenCalls atomic.Int64
			ctx, env := newSyntheticExpiryEnv(t, "genuine-"+uuid.NewString()[:8], func(w http.ResponseWriter, _ *http.Request) {
				tokenCalls.Add(1)
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"access_token":"live-access","refresh_token":"live-refresh","token_type":"Bearer"}`))
			})
			storeGrantDeadlines(t, ctx, env, tc.access, tc.refresh, tc.authorization)
			exchanged := tokenCalls.Load()

			require.Equal(t, remotesessions.RemoteSessionExpired, sessionStatus(t, ctx, env))
			requireNoToken(t, ctx, env)
			require.Equal(t, exchanged, tokenCalls.Load())
		})
	}
}

func TestReconnectRecoversGrantStoredDead(t *testing.T) {
	t.Parallel()

	stored := conv.ToPGTimestamptz(time.Now().Add(-time.Hour))
	none := pgtype.Timestamptz{}
	for _, tc := range []struct {
		name                           string
		access, refresh, authorization pgtype.Timestamptz
	}{
		{name: "authorization stored dead", access: none, refresh: none, authorization: stored},
		{name: "refresh stored dead", access: stored, refresh: stored, authorization: none},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx, env := newSyntheticExpiryEnv(t, "reconnect-dead-"+uuid.NewString()[:8], func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"access_token":"reconnected-access","refresh_token":"live-refresh","token_type":"Bearer","authorization_expires_in":0,"refresh_token_timeout":0}`))
			})
			storeGrantDeadlines(t, ctx, env, tc.access, tc.refresh, tc.authorization)
			require.Equal(t, remotesessions.RemoteSessionExpired, sessionStatus(t, ctx, env))
			requireNoToken(t, ctx, env)

			row := reconnectSyntheticLogin(t, ctx, env)

			require.False(t, row.AuthorizationExpiresAt.Valid)
			require.False(t, row.RefreshExpiresAt.Valid)
			require.Equal(t, remotesessions.RemoteSessionActive, sessionStatus(t, ctx, env))
			token, err := env.mgr.ResolveAccessToken(ctx, remotesessions.RefreshAttribution{}, env.clientID, env.subject, "")
			require.NoError(t, err)
			require.Equal(t, "reconnected-access", token)
		})
	}
}

func TestRefreshHandlesUnusableLifetimes(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name              string
		fields            string
		keepAuthorization bool
		keepRefresh       bool
		refreshDeadline   time.Duration
		authorization     time.Duration
	}{
		{name: "zero authorization keeps the known deadline", fields: `"refresh_token":"rotated","authorization_expires_in":0`, keepAuthorization: true},
		{name: "negative authorization keeps the known deadline", fields: `"refresh_token":"rotated","authorization_expires_in":-1`, keepAuthorization: true},
		{name: "fractional authorization keeps the known deadline", fields: `"refresh_token":"rotated","authorization_expires_in":3600.5`, keepAuthorization: true},
		{name: "zero timeout on a rotated token stores none", fields: `"refresh_token":"rotated","refresh_token_timeout":0`, keepAuthorization: true},
		{name: "negative timeout on a rotated token stores none", fields: `"refresh_token":"rotated","refresh_token_timeout":-1`, keepAuthorization: true},
		{name: "beyond int64 timeout on a rotated token stores none", fields: `"refresh_token":"rotated","refresh_token_timeout":18446744073709551615`, keepAuthorization: true},
		{name: "zero timeout on the same token keeps the known deadline", fields: `"refresh_token":"live-refresh","refresh_token_timeout":0`, keepAuthorization: true, keepRefresh: true},
		{name: "positive lifetimes replace", fields: `"refresh_token":"rotated","authorization_expires_in":600,"refresh_token_timeout":300`, authorization: 10 * time.Minute, refreshDeadline: 5 * time.Minute},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx, env := newSyntheticExpiryEnv(t, "refresh-life-"+uuid.NewString()[:8], func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				if err := r.ParseForm(); err == nil && r.PostForm.Get("grant_type") == "refresh_token" {
					_, _ = fmt.Fprintf(w, `{"access_token":"refreshed","token_type":"Bearer","expires_in":3600,%s}`, tc.fields)
					return
				}
				_, _ = w.Write([]byte(`{"access_token":"first","refresh_token":"live-refresh","token_type":"Bearer","expires_in":3600,"authorization_expires_in":86400,"refresh_token_timeout":7200}`))
			})
			known, knownRefresh := env.session.AuthorizationExpiresAt.Time, env.session.RefreshExpiresAt.Time

			_, err := env.refresher.RefreshNow(ctx, env.session, "", remotesessionmetrics.RefreshTriggerScheduled, remotesessions.RefreshAttribution{})
			require.NoError(t, err)

			row := activeSession(t, ctx, env)
			require.Equal(t, "refreshed", openStoredToken(t, env.db, row.OrganizationID, upstreamtokens.RemoteSessionAccessToken, row.AccessTokenOrgEncrypted))
			if tc.keepAuthorization {
				require.WithinDuration(t, known, row.AuthorizationExpiresAt.Time, time.Second)
			} else {
				require.WithinDuration(t, time.Now().Add(tc.authorization), row.AuthorizationExpiresAt.Time, 30*time.Second)
			}
			switch {
			case tc.keepRefresh:
				require.WithinDuration(t, knownRefresh, row.RefreshExpiresAt.Time, time.Second)
			case tc.refreshDeadline == 0:
				require.False(t, row.RefreshExpiresAt.Valid)
			default:
				require.WithinDuration(t, time.Now().Add(tc.refreshDeadline), row.RefreshExpiresAt.Time, 30*time.Second)
			}
			require.Equal(t, remotesessions.RemoteSessionActive, sessionStatus(t, ctx, env))
		})
	}
}
