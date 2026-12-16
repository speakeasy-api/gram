package mcp_test

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"regexp"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/cache"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/dns"
	"github.com/speakeasy-api/gram/server/internal/guardian"
	"github.com/speakeasy-api/gram/server/internal/mcp"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionattempts/mcpconnectionattemptstest"
	"github.com/speakeasy-api/gram/server/internal/remotesessions"
	remotesessions_repo "github.com/speakeasy-api/gram/server/internal/remotesessions/repo"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/upstreamtokens"
	"github.com/speakeasy-api/gram/server/internal/testenv/testrepo"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

// gatewayListRow is what a gateway's server list shows for its one member.
type gatewayListRow struct {
	outcome gatewayConsentOutcome
	// action is the row's control: a Connect or Reconnect button, a Manage or Connect link, or none.
	action string
}

var gatewayRowActionPattern = regexp.MustCompile(`(?s)data-gateway-server-actions.*?(?:data-connect-link\s*>\s*(\w+)|data-gateway-server-page\s*>\s*(\w+)|</span)`)

func gatewayRowAction(page string) string {
	match := gatewayRowActionPattern.FindStringSubmatch(page)
	switch {
	case match == nil:
		return ""
	case match[1] != "":
		return match[1] + " button"
	case match[2] != "":
		return match[2] + " link"
	}
	return ""
}

// gatewayListCase is one gateway member state, rendered twice.
type gatewayListCase struct {
	name string
	// handler answers the sign-in's token endpoint; tokenEndpoint replaces it with an address.
	handler       http.HandlerFunc
	tokenEndpoint string
	// olderOutage stores a provider outage recorded before this visit.
	olderOutage bool
	// shared makes the member sign in with a shared client credential, with no personal grant.
	shared bool
	// memberStatus makes the member answer every MCP request with this status.
	memberStatus int
}

// gatewayListRenders renders the gateway list twice and returns each render's row and recorded reasons.
func gatewayListRenders(t *testing.T, tc gatewayListCase) ([]gatewayListRow, [][]string) {
	t.Helper()
	resolver := dns.NewMockResolver(dns.MockResolverConfig{
		LookupIPFunc: func(ctx context.Context, network, host string) ([]net.IP, error) {
			if host == missingMemberHost {
				return nil, &net.DNSError{Err: "no such host", Name: host, IsNotFound: true}
			}
			return net.DefaultResolver.LookupIP(ctx, network, host)
		},
	})
	ctx, ti := newTestMCPServiceWithTunnelPublicConfig(t, &mockIdentityResolver{}, mcp.TunnelPublicConfig{}, guardian.WithBlockedCIDRBlocks("192.0.2.0/24"), guardian.WithResolver(resolver))
	rec := mcpconnectionattemptstest.New(t)
	ti.service.SetConnectionRecorder(rec.Recorder)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	projectID, orgID := *authCtx.ProjectID, authCtx.ActiveOrganizationID
	_, issuer, client := seedPrivateToolsetWithIssuer(t, ctx, ti)
	slug := "gateway-first-" + uuid.NewString()[:8]
	gateway := createMetaMcpEndpoint(t, ctx, ti.conn, projectID, orgID, slug, issuer.ID)
	upstreamURL := newRecordingUpstream(t, "list_issues").url
	if tc.memberStatus != 0 {
		failing := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(tc.memberStatus) }))
		t.Cleanup(failing.Close)
		upstreamURL = failing.URL
	}
	remoteClient := createConsentRemoteClient(t, ctx, ti.conn, projectID, orgID, slug, "")
	member := createMetaMember(t, ctx, ti.conn, projectID, gateway.ID, "tracker-"+uuid.NewString()[:8], upstreamURL, conv.ToNullUUID(clientRemoteIssuerID(t, ctx, ti.conn, projectID, orgID, remoteClient)), 0)
	seedMetaMemberConnectGrant(t, ctx, ti.conn, orgID, member.mcpServerID)
	offerType := "remote_session"
	if tc.shared {
		markConsentClientSelf(t, ctx, ti.conn, projectID, orgID, remoteClient)
		offerType = "service_account"
	}
	seedConsentAuthOffer(t, ctx, ti, orgID, projectID, member.mcpServerID, remoteClient, offerType)

	subject := urn.NewUserSubject(authCtx.UserID)
	if !tc.shared {
		access := sealSessionToken(t, ctx, ti.conn, remoteClient, upstreamtokens.RemoteSessionAccessToken, "lapsed-access")
		refresh := sealSessionToken(t, ctx, ti.conn, remoteClient, upstreamtokens.RemoteSessionRefreshToken, "refresh")
		_, err := remotesessions_repo.New(ti.conn).UpsertRemoteSessionFixture(ctx, remotesessions_repo.UpsertRemoteSessionFixtureParams{
			SubjectUrn: subject, UserSessionIssuerID: issuer.ID, RemoteSessionClientID: remoteClient,
			AccessTokenOrgEncrypted: access, AccessExpiresAt: pgtype.Timestamptz{Time: time.Now().Add(-time.Minute), Valid: true, InfinityModifier: pgtype.Finite},
			RefreshTokenOrgEncrypted: conv.ToPGText(refresh), Scopes: []string{}, Resource: conv.ToPGText(upstreamURL),
		})
		require.NoError(t, err)
	}
	tokenEndpoint := tc.tokenEndpoint
	if tokenEndpoint == "" {
		provider := httptest.NewServer(tc.handler)
		t.Cleanup(provider.Close)
		tokenEndpoint = provider.URL
	}
	_, err := testrepo.New(ti.conn).ForceRemoteSessionIssuerTokenEndpointFixture(ctx, testrepo.ForceRemoteSessionIssuerTokenEndpointFixtureParams{
		TokenEndpoint: conv.ToPGText(tokenEndpoint), RemoteSessionClientID: remoteClient, ProjectID: projectID, OrganizationID: orgID,
	})
	require.NoError(t, err)
	if tc.olderOutage {
		session, err := remotesessions_repo.New(ti.conn).GetActiveRemoteSession(ctx, remotesessions_repo.GetActiveRemoteSessionParams{SubjectUrn: subject, RemoteSessionClientID: remoteClient})
		require.NoError(t, err)
		redisClient, err := infra.NewRedisClient(t, 0)
		require.NoError(t, err)
		require.NoError(t, cache.NewRedisCacheAdapter(redisClient).Set(ctx, remotesessions.RefreshOutageKey(session), remotesessions.RefreshOutageProvider, time.Hour))
	}

	stateID, _ := seedGatewayConsentChallenge(t, ctx, ti, issuer.ID, client, gateway.ID, slug)
	withConsentFlow(t, ctx, ti, stateID)
	var rows []gatewayListRow
	var reasons [][]string
	for range 2 {
		before := len(rec.Rows())
		page := consentGetPageWithContext(t, ctx, ti, slug, stateID)
		outcomes := gatewayOutcomesFromPage(page)
		require.Len(t, outcomes, 1)
		outcome := outcomes[0]
		outcome.Slug = ""
		rows = append(rows, gatewayListRow{outcome: outcome, action: gatewayRowAction(page)})
		var recorded []string
		for _, row := range rec.Rows()[before:] {
			recorded = append(recorded, row.Step+":"+row.Reason)
		}
		reasons = append(reasons, recorded)
	}
	return rows, reasons
}

// The gateway list's first render, which refreshes the lapsed sign-in itself, shows what a reload shows.
func TestGatewayConsentList_FirstRenderMatchesReload(t *testing.T) {
	t.Parallel()

	jsonError := func(code string) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, `{"error":"`+code+`"}`)
		}
	}
	renewed := func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"access_token":"renewed","token_type":"Bearer","expires_in":3600}`)
	}
	generic := gatewayConsentOutcome{Status: "unavailable", Label: "Unavailable · try again shortly, or ask your administrator"}
	signInDown := gatewayListRow{outcome: gatewayConsentOutcome{Status: "unavailable", Label: "Unavailable · Its sign-in service isn't working right now. Try again shortly."}, action: "Reconnect button"}
	signInAgain := gatewayListRow{outcome: gatewayConsentOutcome{Status: "reconnect", Label: "Needs reconnecting"}, action: "Reconnect button"}
	// The refusal ended the grant, so both renders name the state.
	expired := gatewayListRow{outcome: gatewayConsentOutcome{Status: "reconnect", Label: "Expired"}, action: "Reconnect button"}
	addressRow := func(problem string) gatewayListRow {
		return gatewayListRow{outcome: gatewayConsentOutcome{Status: "unavailable", Label: "Can't connect · " + problem + " Ask your administrator."}, action: "Manage link"}
	}
	// Pins current behaviour, not the goal: the reload's listing skips the cooling sign-in and names no address.
	addressReload := gatewayListRow{outcome: generic, action: "Manage link"}
	for _, tc := range []struct {
		gatewayListCase
		want gatewayListRow
		// reload is what a reload shows when it differs from the first render.
		reload *gatewayListRow
	}{
		{gatewayListCase: gatewayListCase{name: "provider outage", handler: serviceUnavailable}, want: signInDown},
		{gatewayListCase: gatewayListCase{name: "provider outage, older outage recorded", handler: serviceUnavailable, olderOutage: true}, want: signInDown},
		{gatewayListCase: gatewayListCase{name: "rate limited", handler: func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusTooManyRequests) }}, want: signInDown},
		{gatewayListCase: gatewayListCase{name: "rate limited, older outage recorded", handler: func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusTooManyRequests) }, olderOutage: true}, want: signInDown},
		{gatewayListCase: gatewayListCase{name: "renewal refused", handler: jsonError("invalid_grant")}, want: expired},
		{gatewayListCase: gatewayListCase{name: "renewal refused, older outage recorded", handler: jsonError("invalid_grant"), olderOutage: true}, want: expired},
		{gatewayListCase: gatewayListCase{name: "client refused", handler: jsonError("unauthorized_client")}, want: signInAgain},
		// The grant is kept, so a new sign-in would not help: the stored outage's status stands, with no Reconnect.
		{gatewayListCase: gatewayListCase{name: "client refused, older outage recorded", handler: jsonError("unauthorized_client"), olderOutage: true}, want: gatewayListRow{outcome: generic, action: "Manage link"}},
		{gatewayListCase: gatewayListCase{name: "sign-in address is private", tokenEndpoint: "https://192.0.2.10/token"}, want: addressRow("This server's sign-in address is private or internal."), reload: &addressReload},
		{gatewayListCase: gatewayListCase{name: "sign-in address is private, older outage recorded", tokenEndpoint: "https://192.0.2.10/token", olderOutage: true}, want: addressRow("This server's sign-in address is private or internal."), reload: &addressReload},
		{gatewayListCase: gatewayListCase{name: "sign-in address does not exist", tokenEndpoint: "https://" + missingMemberHost + "/token"}, want: addressRow("This server's sign-in address doesn't exist."), reload: &addressReload},
		{gatewayListCase: gatewayListCase{name: "sign-in address does not exist, older outage recorded", tokenEndpoint: "https://" + missingMemberHost + "/token", olderOutage: true}, want: addressRow("This server's sign-in address doesn't exist."), reload: &addressReload},
		{gatewayListCase: gatewayListCase{name: "renewed, member fails, older outage recorded", handler: renewed, olderOutage: true, memberStatus: http.StatusInternalServerError}, want: gatewayListRow{outcome: gatewayConsentOutcome{Status: "unavailable", Label: "Unavailable · The server had an error. Try again shortly."}, action: ""}},
		// The renewed token reached the member, so the older outage no longer says the connection is down.
		{gatewayListCase: gatewayListCase{name: "renewed, member refuses the renewed token, older outage recorded", handler: renewed, olderOutage: true, memberStatus: http.StatusForbidden}, want: signInAgain},
		// No personal connection to manage, so no action.
		{gatewayListCase: gatewayListCase{name: "shared credential, private sign-in address", tokenEndpoint: "https://192.0.2.10/token", shared: true}, want: gatewayListRow{outcome: generic, action: ""}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rows, reasons := gatewayListRenders(t, tc.gatewayListCase)
			switch tc.name {
			case "renewal refused, older outage recorded":
				// The member row and the page's problem now say a sign-in is needed, as the reload records.
				require.Equal(t, []string{"discovery_member:needs_sign_in", "inbound_consent:needs_sign_in"}, reasons[0])
			case "renewed, member refuses the renewed token, older outage recorded":
				// A 403 to the renewed token is the account's permission, which the member row keeps.
				require.Equal(t, []string{"discovery_member:provider_forbidden", "inbound_consent:needs_sign_in"}, reasons[0])
			}
			require.Equal(t, tc.want, rows[0], "first render")
			reload := rows[0]
			if tc.reload != nil {
				reload = *tc.reload
			}
			require.Equal(t, reload, rows[1], "a reload")
		})
	}
}
