package mcp

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
	"github.com/alicebob/miniredis/v2"
	redisCache "github.com/go-redis/cache/v9"
	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
	"github.com/speakeasy-api/gram/infra/pkg/gcp"
	"github.com/speakeasy-api/gram/server/internal/aivendors"
	"github.com/speakeasy-api/gram/server/internal/aivendors/aivendorstest"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/attribute"
	otellog "go.opentelemetry.io/otel/log"

	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/cache"
	"github.com/speakeasy-api/gram/server/internal/guardian"
	"github.com/speakeasy-api/gram/server/internal/mcp/mcpmetrics"
	"github.com/speakeasy-api/gram/server/internal/mcp/tunnelrouting"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionattempts"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionattempts/mcpconnectionattemptstest"
	"github.com/speakeasy-api/gram/server/internal/networkingress"
	"github.com/speakeasy-api/gram/server/internal/oauthwire"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/remotesessions"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/remotesessionmetrics"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/urn"
	"github.com/speakeasy-api/gram/tunnel/wire"
)

func TestCanceledConnectionChecksDoNotBlameProvider(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	rec := mcpconnectionattemptstest.New(t)
	s := &Service{aiCatalog: aivendorstest.NewStore(), connections: rec.Recorder}
	s.recordRemoteSessionVerdict(ctx, mcpconnectionattempts.FromRequest(nil), directEndpoint(), openState(), remotesessions.Client{}, validationTarget{}, uuid.New(), remotesessions.ValidationOutcomeUnknown, probeFailure{}, remotesessionmetrics.ValidationTriggerVerify)
	gate := &metaGateContext{organizationID: "org-test", projectID: uuid.New(), metaServerID: uuid.New()}
	s.recordListingFailures(ctx, gate, []unavailableMember{{member: metaMember{serverID: uuid.New()}, err: context.Canceled}})
	rec.RequireNothing()
	// A concrete refusal remains true even if the caller subsequently leaves.
	s.recordRemoteSessionVerdict(ctx, mcpconnectionattempts.FromRequest(nil), directEndpoint(), openState(), remotesessions.Client{}, validationTarget{}, uuid.New(), remotesessions.ValidationOutcomeRejectedByMember, probeFailure{}, remotesessionmetrics.ValidationTriggerVerify)
	rec.RequireStep(mcpconnectionattempts.StepProviderSignIn, mcpconnectionattempts.CodeRejectedByMember)
	s.recordListingFailures(ctx, gate, []unavailableMember{{member: metaMember{serverID: uuid.New()}, err: oops.E(oops.CodeForbidden, nil, "denied")}})
	rec.RequireEnded(mcpconnectionattempts.StepDiscoveryMember, mcpconnectionattempts.CodeNoServerAccess)
}

func TestTokenAdmissionRefusalKeepsCIMDApp(t *testing.T) {
	t.Parallel()
	for _, reason := range []string{"cimd_admission_denied", "cimd_admission_disabled"} {
		t.Run(reason, func(t *testing.T) {
			t.Parallel()
			rec := mcpconnectionattemptstest.New(t)
			s := &Service{aiCatalog: aivendorstest.NewStore(), connections: rec.Recorder}
			clientID := "https://claude.ai"
			req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/token", nil)
			s.recordTokenClientRefusal(req, directEndpoint(), oauthwire.GrantTypeAuthorizationCode, clientID, reason)
			row := rec.RequireEnded(mcpconnectionattempts.StepInboundToken, mcpconnectionattempts.CodeCIMDAdmissionDenied)
			require.Equal(t, mcpconnectionattempts.AppOf(aivendors.CompiledSnapshot(), clientID, mcpconnectionattempts.ClientIDAdmitted).String(), row.AppKey)
			require.NotEqual(t, mcpconnectionattempts.AppUnverified.String(), row.AppKey)
		})
	}
}

var testAttemptStart = time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

func directEndpoint() *ResolvedMcpEndpoint {
	return &ResolvedMcpEndpoint{OrganizationID: "org-test", ProjectID: uuid.New(), McpServerID: uuid.NullUUID{UUID: uuid.New(), Valid: true}}
}

func gatewayEndpoint() *ResolvedMcpEndpoint {
	return &ResolvedMcpEndpoint{OrganizationID: "org-test", ProjectID: uuid.New(), MetaMcpServerID: uuid.NullUUID{UUID: uuid.New(), Valid: true}}
}

func openState() AuthnChallengeState {
	subject := urn.NewUserSubject("user-test")
	return AuthnChallengeState{FlowID: uuid.NewString(), CreatedAt: testAttemptStart, Subject: &subject}
}

// Each member's status is one row under the sign-in, so a loop shows as a
// provider success followed by a status that still needs connecting.
func TestRecordConsentPage_OneRowPerGatewayMember(t *testing.T) {
	t.Parallel()

	rec := mcpconnectionattemptstest.New(t)
	service := &Service{aiCatalog: aivendorstest.NewStore(), connections: rec.Recorder}
	connected, stale, unset := uuid.New(), uuid.New(), uuid.New()
	gap := authClientResolution{outcome: authClientGap, reason: authClientReasonNoAuthStale}
	view := &gatewayConsentView{
		members: []metaMember{{serverID: stale, authClient: &gap}},
		Servers: []gatewayServer{
			{ServerID: connected.String(), Status: gatewayServerConnected},
			{ServerID: stale.String(), Status: gatewayServerReconnect},
			{ServerID: unset.String(), Status: gatewayServerNotSetUp},
		},
	}

	service.recordConsentPage(t.Context(), nil, mcpconnectionattempts.FromRequest(nil), gatewayEndpoint(), openState(), view, nil, nil)

	require.Equal(t, connected.String(), rec.RequireStep(mcpconnectionattempts.StepDiscoveryMember, mcpconnectionattempts.ResultAllowed).MemberID)
	row := rec.RequireStep(mcpconnectionattempts.StepDiscoveryMember, mcpconnectionattempts.CodeNeedsSignIn)
	require.Equal(t, stale.String(), row.MemberID)
	require.Equal(t, authClientReasonNoAuthStale, row.SubReason, "the gap that was only a debug log")
	require.Empty(t, row.AuthClientID, "that reason names no auth client")
	require.Equal(t, unset.String(), rec.RequireStep(mcpconnectionattempts.StepDiscoveryMember, mcpconnectionattempts.CodeUpstreamSignInNotSetUp).MemberID)
	rec.RequireNotEnded()
}

func memberStatusService(t *testing.T) (*Service, *mcpconnectionattemptstest.Recording, *miniredis.Miniredis) {
	t.Helper()
	mr := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = client.Close() })
	rec := mcpconnectionattemptstest.New(t)
	service := &Service{aiCatalog: aivendorstest.NewStore(), connections: rec.Recorder, userSessionRefreshReplayCoordination: cache.NewRedisCacheAdapter(client)}
	return service, rec, mr
}

func memberView(statuses map[uuid.UUID]gatewayServerStatus) *gatewayConsentView {
	view := &gatewayConsentView{}
	for id, status := range statuses {
		view.Servers = append(view.Servers, gatewayServer{ServerID: id.String(), Status: status})
	}
	return view
}

func TestRecordConsentPage_UnchangedReRenderWritesNoMemberRows(t *testing.T) {
	t.Parallel()

	service, rec, _ := memberStatusService(t)
	endpoint, state := gatewayEndpoint(), openState()
	view := memberView(map[uuid.UUID]gatewayServerStatus{uuid.New(): gatewayServerConnected, uuid.New(): gatewayServerNotConnected, uuid.New(): gatewayServerNotSetUp})

	service.recordConsentPage(t.Context(), testenv.NewLogger(t), mcpconnectionattempts.FromRequest(nil), endpoint, state, view, nil, nil)
	require.Len(t, rec.Rows(), 3)
	service.recordConsentPage(t.Context(), testenv.NewLogger(t), mcpconnectionattempts.FromRequest(nil), endpoint, state, view, nil, nil)
	require.Len(t, rec.Rows(), 3)
}

func TestRecordConsentPage_ChangedMemberWritesOneRow(t *testing.T) {
	t.Parallel()

	service, rec, _ := memberStatusService(t)
	endpoint, state := gatewayEndpoint(), openState()
	signedIn, unset := uuid.New(), uuid.New()
	render := func(status gatewayServerStatus) {
		view := memberView(map[uuid.UUID]gatewayServerStatus{signedIn: status, unset: gatewayServerNotSetUp})
		service.recordConsentPage(t.Context(), testenv.NewLogger(t), mcpconnectionattempts.FromRequest(nil), endpoint, state, view, nil, nil)
	}

	render(gatewayServerNotConnected)
	require.Len(t, rec.Rows(), 2)
	render(gatewayServerConnected)
	rows := rec.Rows()
	require.Len(t, rows, 3)
	require.Equal(t, signedIn.String(), rows[2].MemberID)
	require.Equal(t, mcpconnectionattempts.ResultAllowed.String(), rows[2].StepResult)

	render(gatewayServerNotConnected)
	rows = rec.Rows()
	require.Len(t, rows, 4, "a return to an earlier status is still a change")
	require.Equal(t, signedIn.String(), rows[3].MemberID)
}

func TestRecordConsentPage_NewAttemptRecordsMembersAgain(t *testing.T) {
	t.Parallel()

	service, rec, _ := memberStatusService(t)
	endpoint := gatewayEndpoint()
	view := memberView(map[uuid.UUID]gatewayServerStatus{uuid.New(): gatewayServerConnected, uuid.New(): gatewayServerNotSetUp})

	service.recordConsentPage(t.Context(), testenv.NewLogger(t), mcpconnectionattempts.FromRequest(nil), endpoint, openState(), view, nil, nil)
	service.recordConsentPage(t.Context(), testenv.NewLogger(t), mcpconnectionattempts.FromRequest(nil), endpoint, openState(), view, nil, nil)
	require.Len(t, rec.Rows(), 4)
}

func TestRecordConsentPage_MemberStatusCacheFailureRecordsRows(t *testing.T) {
	t.Parallel()

	service, rec, mr := memberStatusService(t)
	mr.Close()
	endpoint, state := gatewayEndpoint(), openState()
	view := memberView(map[uuid.UUID]gatewayServerStatus{uuid.New(): gatewayServerConnected, uuid.New(): gatewayServerNotSetUp})

	service.recordConsentPage(t.Context(), testenv.NewLogger(t), mcpconnectionattempts.FromRequest(nil), endpoint, state, view, nil, nil)
	service.recordConsentPage(t.Context(), testenv.NewLogger(t), mcpconnectionattempts.FromRequest(nil), endpoint, state, view, nil, nil)
	require.Len(t, rec.Rows(), 4)
}

func TestGatewayServerHappened_FirstConnectIsNotAStaleChoice(t *testing.T) {
	t.Parallel()

	noPick := func(reason string) *authClientResolution {
		return &authClientResolution{outcome: authClientGap, reason: reason}
	}
	named := &authClientResolution{outcome: authClientGap, reason: authClientReasonClientDisabled, clientID: uuid.New()}
	for name, tc := range map[string]struct {
		status     gatewayServerStatus
		authClient *authClientResolution
		want       string
	}{
		"first connect, server requires auth":    {gatewayServerNotConnected, noPick(authClientReasonNoAuthForbidden), "not_connected"},
		"first connect, clients not recorded":    {gatewayServerNotConnected, noPick(authClientReasonNoAuthStale), "not_connected"},
		"not connected, the chosen client broke": {gatewayServerNotConnected, named, authClientReasonClientDisabled},
		"lapsed connection keeps the gap":        {gatewayServerReconnect, noPick(authClientReasonNoAuthStale), authClientReasonNoAuthStale},
		"not set up keeps the gap":               {gatewayServerNotSetUp, noPick(authClientReasonNoAuthStale), authClientReasonNoAuthStale},
		"no access keeps its reason":             {gatewayServerNotConnected, &authClientResolution{outcome: authClientNoAccess, reason: authClientReasonNotPermitted}, authClientReasonNotPermitted},
	} {
		_, detail := gatewayServerHappened(tc.status, tc.authClient)
		require.Equal(t, tc.want, detail, name)
	}
}

func TestRecordConsentPage_ProblemIsAStepOnTheAttempt(t *testing.T) {
	t.Parallel()

	rec := mcpconnectionattemptstest.New(t)
	service := &Service{aiCatalog: aivendorstest.NewStore(), connections: rec.Recorder}
	service.recordConsentPage(t.Context(), nil, mcpconnectionattempts.FromRequest(nil), directEndpoint(), openState(), nil, []remoteSessionCard{{}}, mcpconnectionattempts.CodeNoServerAccess)

	rec.RequireStep(mcpconnectionattempts.StepInboundConsent, mcpconnectionattempts.CodeNoServerAccess)
	rec.RequireNotEnded()
}

func TestFirstPartyConnected(t *testing.T) {
	t.Parallel()

	done := remoteSessionCard{Connected: true}
	open := remoteSessionCard{}
	ready := gatewayServer{Status: gatewayServerConnected}
	waiting := gatewayServer{Status: gatewayServerNotConnected}

	require.True(t, firstPartyConnected(nil, nil), "nothing to connect")
	require.True(t, firstPartyConnected(nil, []remoteSessionCard{done}))
	require.False(t, firstPartyConnected(nil, []remoteSessionCard{{Connected: true, Unavailable: true}}), "an outage must not complete the sign-in")
	require.False(t, firstPartyConnected(nil, []remoteSessionCard{{Connected: true, ValidationNotice: "provider unavailable"}}), "an unresolved validation notice keeps the flow open")
	require.True(t, firstPartyConnected(nil, []remoteSessionCard{{Chained: true, ChainCheck: chainCheckConnected}}), "a chained service connects with no sign-in")
	require.False(t, firstPartyConnected(nil, []remoteSessionCard{{Chained: true, ChainCheck: chainCheckPending}}))
	require.False(t, firstPartyConnected(nil, []remoteSessionCard{done, open}))
	require.False(t, firstPartyConnected(nil, []remoteSessionCard{{Connected: true, Rejected: true}}), "a rejected sign-in can still be redone")
	require.True(t, firstPartyConnected(&gatewayConsentView{Servers: []gatewayServer{ready}}, nil))
	require.False(t, firstPartyConnected(&gatewayConsentView{Servers: []gatewayServer{ready, waiting}}, nil))
	require.False(t, firstPartyConnected(&gatewayConsentView{}, nil), "a gateway with nothing listed proves nothing")
	require.True(t, firstPartyConnected(&gatewayConsentView{Focus: &ready}, []remoteSessionCard{done}), "a code mode connect ends on its one server")
	require.False(t, firstPartyConnected(&gatewayConsentView{Focus: &waiting}, []remoteSessionCard{open}))
	require.False(t, firstPartyConnected(&gatewayConsentView{FocusUnavailable: true, Servers: []gatewayServer{ready}}, nil))
}

func TestVerdictHappened(t *testing.T) {
	t.Parallel()

	require.Equal(t, mcpconnectionattempts.Happened(mcpconnectionattempts.ResultAllowed), verdictHappened(remotesessions.ValidationOutcomeValid, false, probeFailure{}))
	require.Equal(t, mcpconnectionattempts.Happened(mcpconnectionattempts.CodeRejectedByMember), verdictHappened(remotesessions.ValidationOutcomeRejectedByMember, false, probeFailure{}))
	require.Equal(t, mcpconnectionattempts.Happened(mcpconnectionattempts.CodeProviderRejected), verdictHappened(remotesessions.ValidationOutcomeInactive, false, probeFailure{}))
	require.Equal(t, mcpconnectionattempts.Happened(mcpconnectionattempts.CodeProviderUnavailable), verdictHappened(remotesessions.ValidationOutcomeUnknown, false, probeFailure{}))
	unknownThroughTunnel := func(failure probeFailure) mcpconnectionattempts.Happened {
		return verdictHappened(remotesessions.ValidationOutcomeUnknown, true, failure)
	}
	require.Equal(t, mcpconnectionattempts.Happened(mcpconnectionattempts.CodeTunnelUnavailable), unknownThroughTunnel(probeFailure{status: http.StatusBadGateway, tunnelError: wire.TunnelErrorNoLiveSession}))
	require.Equal(t, mcpconnectionattempts.Happened(mcpconnectionattempts.CodeProviderServerError), unknownThroughTunnel(probeFailure{status: http.StatusInternalServerError}))
	require.Equal(t, mcpconnectionattempts.Happened(mcpconnectionattempts.CodeProviderServerError), unknownThroughTunnel(probeFailure{status: http.StatusBadGateway}), "a 502 without the gateway's status is the server's")
	require.Equal(t, mcpconnectionattempts.Happened(mcpconnectionattempts.CodeProviderServerError), unknownThroughTunnel(probeFailure{status: http.StatusOK, err: errors.New("decode")}), "a malformed answer")
	require.Equal(t, mcpconnectionattempts.Happened(mcpconnectionattempts.CodeProviderUnreachable), unknownThroughTunnel(probeFailure{err: context.DeadlineExceeded}))
	lookupTimedOut := probeFailure{err: errors.Join(errTunnelNoRoute, fmt.Errorf("list tunnel routes: %w", tunnelrouting.ErrRouteLookupTimedOut))}
	require.Equal(t, mcpconnectionattempts.Happened(mcpconnectionattempts.CodeInternalError), unknownThroughTunnel(lookupTimedOut), "our route store not answering is not the provider")
}

// A check names the MCP server only when it answered; a tunnel's refusal or a probe that never arrived names no one.
// A check stores where it failed only when that is certain: the member's own 401 or 403, or our gateway
// refusing to forward. Every other check row stays unmarked, as before the mark existed.
func TestRecordRemoteSessionVerdict_MarksOnlyCertainRejections(t *testing.T) {
	t.Parallel()

	tunnel := uuid.NullUUID{UUID: uuid.New(), Valid: true}
	for name, tc := range map[string]struct {
		verdict remotesessions.ValidationOutcome
		target  validationTarget
		failure probeFailure
		want    string
	}{
		"member rejects":             {remotesessions.ValidationOutcomeRejectedByMember, validationTarget{}, probeFailure{status: http.StatusUnauthorized}, mcpconnectionattempts.ElsewhereServer.String()},
		"tunneled member rejects":    {remotesessions.ValidationOutcomeRejectedByMember, validationTarget{tunnelID: tunnel}, probeFailure{status: http.StatusForbidden}, mcpconnectionattempts.ElsewhereServer.String()},
		"gateway refused to forward": {remotesessions.ValidationOutcomeRejectedByMember, validationTarget{tunnelID: tunnel}, probeFailure{status: http.StatusForbidden, tunnelError: wire.TunnelErrorForwardRejected}, mcpconnectionattempts.ElsewhereSpeakeasy.String()},
		"other gateway refusal":      {remotesessions.ValidationOutcomeRejectedByMember, validationTarget{tunnelID: tunnel}, probeFailure{status: http.StatusForbidden, tunnelError: wire.TunnelErrorNoLiveSession}, ""},
		"allowed":                    {remotesessions.ValidationOutcomeValid, validationTarget{}, probeFailure{}, ""},
		"server error":               {remotesessions.ValidationOutcomeUnknown, validationTarget{}, probeFailure{status: http.StatusInternalServerError}, ""},
		"bare 502 through a tunnel":  {remotesessions.ValidationOutcomeUnknown, validationTarget{tunnelID: tunnel}, probeFailure{status: http.StatusBadGateway}, ""},
		"tunnel down":                {remotesessions.ValidationOutcomeUnknown, validationTarget{tunnelID: tunnel}, probeFailure{status: http.StatusBadGateway, tunnelError: wire.TunnelErrorNoLiveSession}, ""},
		"tunnel at capacity":         {remotesessions.ValidationOutcomeUnknown, validationTarget{tunnelID: tunnel}, probeFailure{status: http.StatusBadGateway, tunnelError: wire.TunnelErrorTunnelBusy}, ""},
		"our tunnel gateway":         {remotesessions.ValidationOutcomeUnknown, validationTarget{tunnelID: tunnel}, probeFailure{status: http.StatusBadGateway, tunnelError: wire.TunnelErrorRouteLookupFailed}, ""},
		"never connected":            {remotesessions.ValidationOutcomeUnknown, validationTarget{}, probeFailure{err: errors.New("dial")}, ""},
		"timed out":                  {remotesessions.ValidationOutcomeUnknown, validationTarget{tunnelID: tunnel}, probeFailure{err: context.DeadlineExceeded}, ""},
	} {
		rec := mcpconnectionattemptstest.New(t)
		service := &Service{aiCatalog: aivendorstest.NewStore(), connections: rec.Recorder}
		service.recordRemoteSessionVerdict(t.Context(), mcpconnectionattempts.FromRequest(nil), directEndpoint(), openState(), remotesessions.Client{}, tc.target, uuid.New(), tc.verdict, tc.failure, remotesessionmetrics.ValidationTriggerVerify)
		rows := rec.Rows()
		require.Len(t, rows, 1, name)
		require.Equal(t, tc.want, rows[0].FailedElsewhere, name)
	}
}

// A failed check stores Speakeasy only when its own store or token resolver failed; others stay unmarked.
func TestCheckFailureAt(t *testing.T) {
	t.Parallel()

	var none mcpconnectionattempts.Elsewhere
	require.Equal(t, mcpconnectionattempts.ElsewhereSpeakeasy, checkFailureAt(mcpconnectionattempts.CodeAuthCheckUnavailable, errors.New("store")))
	require.Equal(t, mcpconnectionattempts.ElsewhereSpeakeasy, checkFailureAt(mcpconnectionattempts.CodeInternalError, errors.New("resolver")))
	require.Equal(t, none, checkFailureAt(mcpconnectionattempts.CodeNoServerAccess, errors.New("denied")))
	require.Equal(t, none, checkFailureAt(mcpconnectionattempts.CodeCredentialMisconfigured, errors.New("setup")))
	require.Equal(t, none, checkFailureAt(mcpconnectionattempts.CodeInternalError, memberConnectionError{error: errors.New("member"), code: mcpconnectionattempts.CodeInternalError}))
}

func TestRecordRemoteSessionVerdict_KeepaliveBelongsToNoAttempt(t *testing.T) {
	t.Parallel()

	rec := mcpconnectionattemptstest.New(t)
	service := &Service{aiCatalog: aivendorstest.NewStore(), connections: rec.Recorder}
	service.recordRemoteSessionVerdict(t.Context(), mcpconnectionattempts.FromRequest(nil), directEndpoint(), openState(), remotesessions.Client{}, validationTarget{}, uuid.New(), remotesessions.ValidationOutcomeRejectedByMember, probeFailure{}, remotesessionmetrics.ValidationTriggerKeepalive)
	rec.RequireNothing()
}

func TestTokenClientRefusal(t *testing.T) {
	t.Parallel()

	for reason, what := range map[string]mcpconnectionattempts.Code{
		"cimd_admission_denied":               mcpconnectionattempts.CodeCIMDAdmissionDenied,
		"cimd_admission_disabled":             mcpconnectionattempts.CodeCIMDAdmissionDenied,
		"cimd_metadata_invalid":               mcpconnectionattempts.CodeCIMDMetadataInvalid,
		"ai_tool_blocked":                     mcpconnectionattempts.CodeAIToolBlocked,
		"client_secret_mismatch":              mcpconnectionattempts.CodeClientAuthFailed,
		"public_client_presented_credentials": mcpconnectionattempts.CodeClientAuthFailed,
		"assertion_client_presented_secret":   mcpconnectionattempts.CodeClientAuthFailed,
		"assertion_verifier_unavailable":      mcpconnectionattempts.CodeAssertionVerifierMisconfigured,
		"assertion_replay_store_unavailable":  mcpconnectionattempts.CodeAssertionCheckUnavailable,
		"assertion_signature_invalid":         mcpconnectionattempts.CodeAssertionInvalid,
		"client_method_unreadable":            mcpconnectionattempts.CodeInternalError,
	} {
		rec := mcpconnectionattemptstest.New(t)
		service := &Service{aiCatalog: aivendorstest.NewStore(), connections: rec.Recorder}
		service.recordTokenClientRefusal(tokenRequest(t), directEndpoint(), oauthwire.GrantTypeAuthorizationCode, "client", reason)
		require.Equal(t, reason, rec.RequireEnded(mcpconnectionattempts.StepInboundToken, what).SubReason)
	}

	rec := mcpconnectionattemptstest.New(t)
	service := &Service{aiCatalog: aivendorstest.NewStore(), connections: rec.Recorder}
	code := oauthwire.GrantTypeAuthorizationCode
	for _, reason := range []string{"missing_client_id", "unknown_client_id", clientIDNamesEndpointReason} {
		service.recordTokenClientRefusal(tokenRequest(t), directEndpoint(), code, "client", reason)
	}
	service.recordTokenClientRefusal(tokenRequest(t), directEndpoint(), code, "", "assertion_malformed")
	service.recordTokenClientRefusal(tokenRequest(t), directEndpoint(), oauthwire.GrantTypeRefreshToken, "client", "client_secret_mismatch")
	service.recordTokenClientFailure(tokenRequest(t), directEndpoint(), oauthwire.GrantTypeRefreshToken, "https://client.example.com/app.json", mcpmetrics.IDJAGRejectionClientCheckUnavailable)
	rec.RequireNothing()

	service.recordTokenClientFailure(tokenRequest(t), directEndpoint(), code, "https://client.example.com/app.json", mcpmetrics.IDJAGRejectionClientCheckUnavailable)
	rec.RequireEnded(mcpconnectionattempts.StepInboundToken, mcpconnectionattempts.CodeAIToolCheckUnavailable)
	service.recordTokenClientFailure(tokenRequest(t), directEndpoint(), code, "https://client.example.com/app.json", mcpmetrics.IDJAGRejectionClientMetadataUnavailable)
	require.Equal(t, mcpconnectionattempts.AppOtherMetadataURL.String(), rec.RequireEnded(mcpconnectionattempts.StepInboundToken, mcpconnectionattempts.CodeCIMDFetchFailed).AppKey)
}

// Anyone can present a catalog client_id, so a row for a client that was never checked names no family.
func TestTokenClientRows_UncheckedClientNamesNoFamily(t *testing.T) {
	t.Parallel()

	const claudeCode = "https://claude.ai/oauth/claude-code-client-metadata"
	for _, tc := range []struct {
		name   string
		record func(*Service, *http.Request)
		what   mcpconnectionattempts.Code
		family string
	}{
		{"metadata fetch failed", func(s *Service, r *http.Request) {
			s.recordTokenClientFailure(r, directEndpoint(), oauthwire.GrantTypeAuthorizationCode, claudeCode, mcpmetrics.IDJAGRejectionClientMetadataUnavailable)
		}, mcpconnectionattempts.CodeCIMDFetchFailed, mcpconnectionattempts.FamilyOther},
		{"metadata invalid", func(s *Service, r *http.Request) {
			s.recordTokenClientRefusal(r, directEndpoint(), oauthwire.GrantTypeAuthorizationCode, claudeCode, "cimd_metadata_invalid")
		}, mcpconnectionattempts.CodeCIMDMetadataInvalid, mcpconnectionattempts.FamilyOther},
		{"admission denied", func(s *Service, r *http.Request) {
			s.recordTokenClientRefusal(r, directEndpoint(), oauthwire.GrantTypeAuthorizationCode, claudeCode, "cimd_admission_denied")
		}, mcpconnectionattempts.CodeCIMDAdmissionDenied, mcpconnectionattempts.FamilyOther},
		{"blocked after client authentication", func(s *Service, r *http.Request) {
			s.recordTokenClientRefusal(r, directEndpoint(), oauthwire.GrantTypeAuthorizationCode, claudeCode, "ai_tool_blocked")
		}, mcpconnectionattempts.CodeAIToolBlocked, mcpconnectionattempts.FamilyClaudeCode},
		{"block check failed after client authentication", func(s *Service, r *http.Request) {
			s.recordTokenClientFailure(r, directEndpoint(), oauthwire.GrantTypeAuthorizationCode, claudeCode, mcpmetrics.IDJAGRejectionClientCheckUnavailable)
		}, mcpconnectionattempts.CodeAIToolCheckUnavailable, mcpconnectionattempts.FamilyClaudeCode},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			rec := mcpconnectionattemptstest.New(t)
			req := tokenRequest(t)
			req.Header.Set("User-Agent", "Bun/1.4.4")
			tc.record(&Service{aiCatalog: aivendorstest.NewStore(), connections: rec.Recorder}, req)
			row := rec.RequireEnded(mcpconnectionattempts.StepInboundToken, tc.what)
			require.Equal(t, "claude.ai", row.AppKey)
			require.Equal(t, tc.family, row.ClientFamily)
		})
	}
}

func TestRecordListingFailures(t *testing.T) {
	t.Parallel()

	gate := &metaGateContext{organizationID: "org-test", projectID: uuid.New(), metaServerID: uuid.New()}
	broken, denied := uuid.New(), uuid.New()
	unavailable := []unavailableMember{
		{member: metaMember{serverID: uuid.New()}, err: memberCredentialError{&metaMemberError{message: "sign in"}}},
		{member: metaMember{serverID: broken}, err: errors.New("down")},
		{member: metaMember{serverID: denied}, err: oops.E(oops.CodeForbidden, nil, "no")},
	}

	rec := mcpconnectionattemptstest.New(t)
	service := &Service{aiCatalog: aivendorstest.NewStore(), connections: rec.Recorder}
	service.recordListingFailures(t.Context(), gate, unavailable)
	require.Len(t, rec.Rows(), 2, "waiting on sign-in is not a failure")
	require.Equal(t, broken.String(), rec.RequireEnded(mcpconnectionattempts.StepDiscoveryMember, mcpconnectionattempts.CodeMemberToolsMissing).MemberID)
	require.Equal(t, denied.String(), rec.RequireEnded(mcpconnectionattempts.StepDiscoveryMember, mcpconnectionattempts.CodeNoServerAccess).MemberID)

	orgGate := *gate
	orgGate.projectID = uuid.Nil
	orgRec := mcpconnectionattemptstest.New(t)
	orgService := &Service{aiCatalog: aivendorstest.NewStore(), connections: orgRec.Recorder}
	orgService.recordListingFailures(t.Context(), &orgGate, unavailable[1:2])
	require.Equal(t, uuid.Nil, orgRec.RequireEnded(mcpconnectionattempts.StepDiscoveryMember, mcpconnectionattempts.CodeMemberToolsMissing).ProjectID)
}

func TestAccessHappened(t *testing.T) {
	t.Parallel()

	require.Equal(t, mcpconnectionattempts.CodeNoServerAccess, accessHappened(errConsentAgentDenied))
	require.Equal(t, mcpconnectionattempts.CodeNoServerAccess, accessHappened(oops.E(oops.CodeForbidden, nil, "no")))
	require.Equal(t, mcpconnectionattempts.CodeInternalError, accessHappened(errors.New("database down")))
	require.Equal(t, mcpconnectionattempts.CodeInternalError, accessHappened(oops.E(oops.CodeUnavailable, nil, "down")))
}

func TestNoReadyServerHappened(t *testing.T) {
	t.Parallel()

	view := func(statuses ...gatewayServerStatus) *gatewayConsentView {
		servers := make([]gatewayServer, 0, len(statuses))
		for _, status := range statuses {
			servers = append(servers, gatewayServer{Status: status})
		}
		return &gatewayConsentView{Servers: servers}
	}
	for name, tc := range map[string]struct {
		gateway *gatewayConsentView
		want    mcpconnectionattempts.Code
	}{
		"waiting on sign-ins":          {view(gatewayServerNotConnected, gatewayServerReconnect), mcpconnectionattempts.CodeNeedsSignIn},
		"chain pending can connect":    {view(gatewayServerChainPending), mcpconnectionattempts.CodeNeedsSignIn},
		"no servers":                   {view(), mcpconnectionattempts.CodeResourceNotAvailable},
		"no access to any":             {view(gatewayServerNoAccess, gatewayServerNoAccess), mcpconnectionattempts.CodeResourceNotAvailable},
		"no access but one to connect": {view(gatewayServerNoAccess, gatewayServerNotConnected), mcpconnectionattempts.CodeNeedsSignIn},
		"not set up":                   {view(gatewayServerNotSetUp), mcpconnectionattempts.CodeUpstreamSignInNotSetUp},
		"not set up and one waiting":   {view(gatewayServerNotConnected, gatewayServerNotSetUp), mcpconnectionattempts.CodeUpstreamSignInNotSetUp},
		"a real outage":                {view(gatewayServerNotConnected, gatewayServerUnavailable), mcpconnectionattempts.CodeMemberToolsMissing},
	} {
		require.Equal(t, tc.want, noReadyServerHappened(tc.gateway), name)
	}
}

func TestRemoteLoginRefusalHappened(t *testing.T) {
	t.Parallel()

	require.Equal(t, mcpconnectionattempts.CodeSessionChanged, remoteLoginRefusalHappened(oops.E(oops.CodeUnauthorized, nil, "wrong browser")))
	require.Equal(t, mcpconnectionattempts.CodeSessionChanged, remoteLoginRefusalHappened(errRecoveryWrongLogin))
	require.Equal(t, mcpconnectionattempts.CodeSessionChanged, remoteLoginRefusalHappened(errRecoveryNoBrowserBinding))
	require.Equal(t, mcpconnectionattempts.CodeSessionChanged, remoteLoginRefusalHappened(errRecoveryOtherBrowser))
	require.Equal(t, mcpconnectionattempts.CodeSessionChanged, remoteLoginRefusalHappened(errRecoveryBrowserUnconfirmed))
	require.Equal(t, mcpconnectionattempts.CodeSessionChanged, remoteLoginRefusalHappened(errRecoveryOtherUser))
	require.Equal(t, mcpconnectionattempts.CodeSessionChanged, remoteLoginRefusalHappened(errRecoveryNotSignedIn))
	require.Equal(t, mcpconnectionattempts.CodeConnectionChanged, remoteLoginRefusalHappened(errToolsetEndpointMismatch))
	require.Equal(t, mcpconnectionattempts.CodeInternalError, remoteLoginRefusalHappened(errors.New("check connection user membership: down")))
	require.Equal(t, mcpconnectionattempts.CodeNoServerAccess, remoteLoginRefusalHappened(errRecoveryNoAccess))
	require.Equal(t, mcpconnectionattempts.CodeNoServerAccess, remoteLoginRefusalHappened(oops.E(oops.CodeForbidden, nil, "no")))
	require.Equal(t, mcpconnectionattempts.CodeConnectionChanged, remoteLoginRefusalHappened(errRecoveryUnavailable))
	require.Equal(t, mcpconnectionattempts.CodeInternalError, remoteLoginRefusalHappened(oops.E(oops.CodeUnavailable, nil, "redis down")))
}

func TestFederatedHappened(t *testing.T) {
	t.Parallel()
	require.Equal(t, mcpconnectionattempts.CodeInternalError, federatedHappened(errors.New("database unavailable")))

	require.Equal(t, mcpconnectionattempts.CodeConfigurationRequired, federatedHappened(remotesessions.ErrFederatedConfiguration))
	require.Equal(t, mcpconnectionattempts.CodeIDPTransientFailure, federatedHappened(remotesessions.ErrFederatedUnavailable))
	require.Equal(t, mcpconnectionattempts.CodeInternalError, federatedHappened(errors.Join(remotesessions.ErrFederatedUnavailable, remotesessions.ErrFederatedSigning)))
	require.Equal(t, mcpconnectionattempts.CodeSignInProviderError, federatedHappened(remotesessions.ErrFederatedIdentity))
	require.Equal(t, mcpconnectionattempts.CodeInternalError, federatedHappened(remotesessions.ErrFederatedSigning))
	require.Equal(t, mcpconnectionattempts.CodeInternalError, federatedHappened(fmt.Errorf("verify federated id token: %w", fmt.Errorf("issuer key set: %w", remotesessions.ErrIssuerKeySetMisconfigured))), "a key set lookup Speakeasy refused is its own fault, not the customer's setup")
}

func TestReconnectFailure(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		err      error
		code     mcpconnectionattempts.Code
		terminal bool
	}{
		"catalog expired":  {errConnectionCatalogExpired, mcpconnectionattempts.CodeConnectionCatalogExpired, true},
		"review evicted":   {redisCache.ErrCacheMiss, mcpconnectionattempts.CodeConnectionCatalogExpired, true},
		"another approval": {errReconnectCatalogSuperseded, mcpconnectionattempts.CodeConnectionCatalogExpired, true},
		"revoked":          {errReconnectConnectionInactive, mcpconnectionattempts.CodeRefreshTokenRevoked, true},
		"setup changed":    {errReconnectCatalogChanged, mcpconnectionattempts.CodeConnectionChanged, true},
		"not frozen":       {errReconnectCatalogNotFrozen, mcpconnectionattempts.CodeConnectionChanged, true},
		"config changed":   {errConsentConfigurationChanged, mcpconnectionattempts.CodeConnectionChanged, true},
		"too large":        {errConnectionCatalogTooLarge, mcpconnectionattempts.CodeCatalogTooLarge, false},
		"database down":    {errors.New("database down"), mcpconnectionattempts.CodeInternalError, false},
	} {
		code, _, terminal := reconnectFailure(tc.err)
		require.Equal(t, tc.code, code, name)
		require.Equal(t, tc.terminal, terminal, name)
	}
}

// A review not yet approved has changed nothing, so it isn't Connected however the cards read.
func TestRecordConsentPage_PendingReviewDoesNotComplete(t *testing.T) {
	t.Parallel()

	rec := mcpconnectionattemptstest.New(t)
	service := &Service{aiCatalog: aivendorstest.NewStore(), connections: rec.Recorder}
	state := openState()
	state.FirstParty = true
	state.CodeReconnect = &CodeReconnectBinding{CatalogID: uuid.New(), ReviewReady: true}
	service.recordConsentPage(t.Context(), nil, mcpconnectionattempts.FromRequest(nil), directEndpoint(), state, nil, nil, nil)
	rec.RequireNothing()
}

// addOnlyCache is the once-only marker alone, optionally stalled like an unreachable Redis.
type addOnlyCache struct {
	cache.Cache
	release chan struct{}
	mu      sync.Mutex
	seen    map[string]bool
}

func (c *addOnlyCache) Add(_ context.Context, key string, _ time.Duration) (bool, error) {
	if c.release != nil {
		<-c.release
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.seen[key] {
		return false, nil
	}
	if c.seen == nil {
		c.seen = map[string]bool{}
	}
	c.seen[key] = true
	return true, nil
}

func (c *addOnlyCache) Delete(_ context.Context, key string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.seen, key)
	return nil
}

// A stalled Redis can't hold up a sign-in: the claim runs off the request path.
func TestEndAttemptOnce_StalledRedisDoesNotBlockTheRequest(t *testing.T) {
	t.Parallel()

	stalled := &addOnlyCache{release: make(chan struct{})}
	rec := mcpconnectionattemptstest.New(t)
	service := &Service{aiCatalog: aivendorstest.NewStore(), connections: rec.Recorder, userSessionRefreshReplayCoordination: stalled, attemptEndings: newAttemptEndings()}
	state := openState()
	attempt := state.connectionAttempt(aivendors.CompiledSnapshot(), directEndpoint())
	logger := testenv.NewLogger(t)

	returned := make(chan struct{})
	go func() {
		service.endAttemptOnce(t.Context(), logger, attempt, mcpconnectionattempts.StepInboundConsent, mcpconnectionattempts.ResultComplete)
		close(returned)
	}()
	select {
	case <-returned:
	case <-time.After(5 * time.Second):
		t.Fatal("recording held up the request")
	}
	rec.RequireNothing()

	close(stalled.release)
	require.NoError(t, service.attemptEndings.drain(t.Context()))
	rec.RequireEnded(mcpconnectionattempts.StepInboundConsent, mcpconnectionattempts.ResultComplete)
}

// Past the cap an ending is dropped rather than queued without limit.
func TestEndAttemptOnce_FullQueueLeavesTheAttemptOpen(t *testing.T) {
	t.Parallel()

	stalled := &addOnlyCache{release: make(chan struct{})}
	rec := mcpconnectionattemptstest.New(t)
	endings := newAttemptEndings()
	service := &Service{aiCatalog: aivendorstest.NewStore(), connections: rec.Recorder, userSessionRefreshReplayCoordination: stalled, attemptEndings: endings}
	logger := testenv.NewLogger(t)
	for range maxPendingAttemptEndings + 5 {
		state := openState()
		service.endAttemptOnce(t.Context(), logger, state.connectionAttempt(aivendors.CompiledSnapshot(), directEndpoint()), mcpconnectionattempts.StepInboundConsent, mcpconnectionattempts.ResultComplete)
	}
	close(stalled.release)
	require.NoError(t, endings.drain(t.Context()))
	require.Len(t, rec.Rows(), maxPendingAttemptEndings)
}

// A canceled review never reads as complete, on a reload or if its own ending was lost.
func TestRecordConsentPage_CanceledReviewNeverCompletes(t *testing.T) {
	t.Parallel()

	rec := mcpconnectionattemptstest.New(t)
	service := &Service{aiCatalog: aivendorstest.NewStore(), connections: rec.Recorder, userSessionRefreshReplayCoordination: &addOnlyCache{}, attemptEndings: newAttemptEndings()}
	state := openState()
	state.FirstParty = true
	state.CodeReconnect = &CodeReconnectBinding{CatalogID: uuid.New(), ReviewReady: true, CatalogComplete: true, CatalogCanceled: true}

	service.recordConsentPage(t.Context(), testenv.NewLogger(t), mcpconnectionattempts.FromRequest(nil), directEndpoint(), state, nil, nil, nil)

	require.NoError(t, service.attemptEndings.drain(t.Context()))
	rec.RequireNothing()

	state.CodeReconnect.CatalogCanceled = false
	service.recordConsentPage(t.Context(), testenv.NewLogger(t), mcpconnectionattempts.FromRequest(nil), directEndpoint(), state, nil, nil, nil)
	require.NoError(t, service.attemptEndings.drain(t.Context()))
	rec.RequireEnded(mcpconnectionattempts.StepInboundConsent, mcpconnectionattempts.ResultComplete)
}

// A refused provider callback is Speakeasy's check, so its export never names the provider.
func TestRecordRemoteLoginRefusal_ExportOmitsProviderHost(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name     string
		err      error
		severity otellog.Severity
	}{
		{name: "connection changed", err: errRecoveryUnavailable, severity: otellog.SeverityWarn},
		{name: "expired", err: errRecoveryLoginExpired, severity: otellog.SeverityError},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			sink := &verdictExportSink{mu: sync.Mutex{}, records: nil}
			logsOn := func(context.Context, string) (bool, error) { return true, nil }
			recorder := mcpconnectionattempts.NewRecorder(testenv.NewLogger(t), testenv.NewMeterProvider(t), storingConn{}, logsOn, mcpconnectionattempts.WithExport(sink))
			service := &Service{aiCatalog: aivendorstest.NewStore(), connections: recorder, userSessionRefreshReplayCoordination: &addOnlyCache{}, attemptEndings: newAttemptEndings(), logger: testenv.NewLogger(t)}
			remote := remotesessions.RemoteLoginState{
				Attempt:      mcpconnectionattempts.Begin(mcpconnectionattempts.ServerScope("org-test", uuid.New(), uuid.New(), mcpconnectionattempts.AppDCR)),
				ProviderHost: "login.example.com:8443",
			}

			service.recordRemoteLoginRefusal(httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/callback", nil), remote, tc.err)
			require.NoError(t, service.attemptEndings.drain(t.Context()))
			require.NoError(t, recorder.Shutdown(t.Context()))

			require.Len(t, sink.records, 1)
			require.Equal(t, tc.severity, sink.records[0].Severity())
			sink.records[0].WalkAttributes(func(kv attribute.KeyValue) bool {
				require.NotEqual(t, string(attr.ServerAddressKey), string(kv.Key))
				require.NotEqual(t, string(attr.ServerPortKey), string(kv.Key))
				return true
			})
		})
	}
}

func TestRecordConsentPage_ExpiredCatalogReloadsExportOnce(t *testing.T) {
	t.Parallel()

	sink := &verdictExportSink{mu: sync.Mutex{}, records: nil}
	logsOn := func(context.Context, string) (bool, error) { return true, nil }
	recorder := mcpconnectionattempts.NewRecorder(testenv.NewLogger(t), testenv.NewMeterProvider(t), storingConn{}, logsOn, mcpconnectionattempts.WithExport(sink))
	service := &Service{aiCatalog: aivendorstest.NewStore(), connections: recorder, userSessionRefreshReplayCoordination: &addOnlyCache{}}
	endpoint, state := directEndpoint(), openState()

	for range 4 {
		service.recordConsentPage(t.Context(), testenv.NewLogger(t), mcpconnectionattempts.FromRequest(nil), endpoint, state, nil, nil, mcpconnectionattempts.CodeConnectionCatalogExpired)
	}
	service.recordConsentPage(t.Context(), testenv.NewLogger(t), mcpconnectionattempts.FromRequest(nil), endpoint, openState(), nil, nil, mcpconnectionattempts.CodeConnectionCatalogExpired)
	require.NoError(t, recorder.Shutdown(t.Context()))

	require.Len(t, sink.records, 2, "one per attempt, however often its page reloads")
	for _, record := range sink.records {
		require.Equal(t, otellog.SeverityWarn, record.Severity())
	}
}

func TestRecordConsentPage_ExpiredCatalogRejectedRowIsOfferedAgain(t *testing.T) {
	t.Parallel()

	stopped := mcpconnectionattempts.NewRecorder(testenv.NewLogger(t), testenv.NewMeterProvider(t), storingConn{}, func(context.Context, string) (bool, error) { return true, nil })
	require.NoError(t, stopped.Shutdown(t.Context()))
	service := &Service{aiCatalog: aivendorstest.NewStore(), connections: stopped, userSessionRefreshReplayCoordination: &addOnlyCache{}}
	endpoint, state := directEndpoint(), openState()
	service.recordConsentPage(t.Context(), testenv.NewLogger(t), mcpconnectionattempts.FromRequest(nil), endpoint, state, nil, nil, mcpconnectionattempts.CodeConnectionCatalogExpired)

	rec := mcpconnectionattemptstest.New(t)
	service.connections = rec.Recorder
	service.recordConsentPage(t.Context(), testenv.NewLogger(t), mcpconnectionattempts.FromRequest(nil), endpoint, state, nil, nil, mcpconnectionattempts.CodeConnectionCatalogExpired)
	service.recordConsentPage(t.Context(), testenv.NewLogger(t), mcpconnectionattempts.FromRequest(nil), endpoint, state, nil, nil, mcpconnectionattempts.CodeConnectionCatalogExpired)
	require.Len(t, rec.Rows(), 1, "the reload records the rejected row, then folds")
}

func TestRecordConsentPage_OtherProblemsRecordEachRender(t *testing.T) {
	t.Parallel()

	rec := mcpconnectionattemptstest.New(t)
	service := &Service{aiCatalog: aivendorstest.NewStore(), connections: rec.Recorder, userSessionRefreshReplayCoordination: &addOnlyCache{}}
	endpoint, state := directEndpoint(), openState()

	service.recordConsentPage(t.Context(), testenv.NewLogger(t), mcpconnectionattempts.FromRequest(nil), endpoint, state, nil, nil, mcpconnectionattempts.CodeCatalogTooLarge)
	service.recordConsentPage(t.Context(), testenv.NewLogger(t), mcpconnectionattempts.FromRequest(nil), endpoint, state, nil, nil, mcpconnectionattempts.CodeCatalogTooLarge)
	require.Len(t, rec.Rows(), 2)
}

func tokenRequest(t *testing.T) *http.Request {
	t.Helper()
	return httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/token", nil)
}

func TestRecordIDPAuthorityRefusal(t *testing.T) {
	t.Parallel()
	for _, unavailable := range []bool{true, false} {
		rec := mcpconnectionattemptstest.New(t)
		service := &Service{aiCatalog: aivendorstest.NewStore(), connections: rec.Recorder, userSessionRefreshReplayCoordination: &addOnlyCache{}, attemptEndings: newAttemptEndings()}
		endpoint, state := directEndpoint(), openState()
		err := errors.New("authority changed")
		if unavailable {
			err = networkingress.ErrAuthorityUnavailable
		}
		for range 2 {
			service.recordIDPAuthorityRefusal(t.Context(), testenv.NewLogger(t), endpoint, state, mcpconnectionattempts.FromRequest(nil), err)
		}
		require.NoError(t, service.attemptEndings.drain(t.Context()))
		if unavailable {
			rec.RequireStep(mcpconnectionattempts.StepInboundSignIn, mcpconnectionattempts.CodeInternalError)
		} else {
			require.Len(t, rec.Rows(), 1)
			rec.RequireEnded(mcpconnectionattempts.StepInboundSignIn, mcpconnectionattempts.CodeConnectionChanged)
		}
	}
}

func TestRecordRemoteSessionVerdict_SetupFailure(t *testing.T) {
	t.Parallel()
	rec := mcpconnectionattemptstest.New(t)
	service := &Service{aiCatalog: aivendorstest.NewStore(), connections: rec.Recorder}
	member := uuid.New()
	service.recordRemoteSessionVerdict(t.Context(), mcpconnectionattempts.FromRequest(nil), gatewayEndpoint(), openState(), remotesessions.Client{}, validationTarget{setupFailed: true, memberID: member}, uuid.New(), remotesessions.ValidationOutcomeUnknown, probeFailure{}, remotesessionmetrics.ValidationTriggerVerify)
	require.Equal(t, member.String(), rec.RequireStep(mcpconnectionattempts.StepProviderSignIn, mcpconnectionattempts.CodeMemberToolsMissing).MemberID)
}

func TestRecordConsentPage_AuthClientChangeWritesRow(t *testing.T) {
	t.Parallel()

	service, rec, _ := memberStatusService(t)
	endpoint, state := gatewayEndpoint(), openState()
	member := uuid.New()
	render := func(clientID uuid.UUID) {
		view := memberView(map[uuid.UUID]gatewayServerStatus{member: gatewayServerConnected})
		view.members = []metaMember{{serverID: member, authClient: &authClientResolution{clientID: clientID}}}
		service.recordConsentPage(t.Context(), testenv.NewLogger(t), mcpconnectionattempts.FromRequest(nil), endpoint, state, view, nil, nil)
	}

	first, second := uuid.New(), uuid.New()
	render(first)
	render(first)
	require.Len(t, rec.Rows(), 1)
	render(second)
	rows := rec.Rows()
	require.Len(t, rows, 2, "the same status through a different auth client is a change")
	require.Equal(t, second.String(), rows[1].AuthClientID)
}

func TestForgetMemberStatuses_DroppedRowIsRecordedAgain(t *testing.T) {
	t.Parallel()

	service, _, _ := memberStatusService(t)
	endpoint, state := gatewayEndpoint(), openState()
	attempt := state.connectionAttempt(aivendors.CompiledSnapshot(), endpoint)
	kept := memberStatus{id: uuid.NewString(), status: "allowed|connected", what: mcpconnectionattempts.ResultAllowed, opts: nil}
	dropped := memberStatus{id: uuid.NewString(), status: "needs_sign_in|needs_sign_in", what: mcpconnectionattempts.CodeNeedsSignIn, opts: nil}
	logger := testenv.NewLogger(t)

	require.Len(t, service.changedMemberStatuses(t.Context(), logger, attempt, []memberStatus{kept, dropped}, true), 2)
	service.forgetMemberStatuses(t.Context(), logger, attempt, []memberStatus{dropped})

	again := service.changedMemberStatuses(t.Context(), logger, attempt, []memberStatus{kept, dropped}, true)
	require.Len(t, again, 1, "only the dropped member is offered again")
	require.Equal(t, dropped.id, again[0].id)
}

func TestRecordConsentPage_ConcurrentRendersRecordEachMemberOnce(t *testing.T) {
	t.Parallel()

	service, rec, _ := memberStatusService(t)
	endpoint, state := gatewayEndpoint(), openState()
	view := memberView(map[uuid.UUID]gatewayServerStatus{uuid.New(): gatewayServerConnected, uuid.New(): gatewayServerNotConnected, uuid.New(): gatewayServerNotSetUp})
	logger := testenv.NewLogger(t)

	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			service.recordConsentPage(t.Context(), logger, mcpconnectionattempts.FromRequest(nil), endpoint, state, view, nil, nil)
		})
	}
	wg.Wait()

	seen := map[string]int{}
	for _, row := range rec.Rows() {
		seen[row.MemberID]++
	}
	require.Len(t, seen, 3)
	for member, n := range seen {
		require.Equal(t, 1, n, "member %s", member)
	}
}

func TestRecordConsentPage_RejectedMemberRowIsRecordedNextRender(t *testing.T) {
	t.Parallel()

	service, rec, _ := memberStatusService(t)
	endpoint, state := gatewayEndpoint(), openState()
	view := memberView(map[uuid.UUID]gatewayServerStatus{uuid.New(): gatewayServerConnected, uuid.New(): gatewayServerNotSetUp})
	logger := testenv.NewLogger(t)

	service.connections = mcpconnectionattemptstest.NewLogsOff(t).Recorder
	service.recordConsentPage(t.Context(), logger, mcpconnectionattempts.FromRequest(nil), endpoint, state, view, nil, nil)

	service.connections = rec.Recorder
	service.recordConsentPage(t.Context(), logger, mcpconnectionattempts.FromRequest(nil), endpoint, state, view, nil, nil)
	require.Len(t, rec.Rows(), 2, "rows the recorder rejected are offered again")
}

type verdictExportSink struct {
	mu      sync.Mutex
	records []otellog.Record
}

func (s *verdictExportSink) Publish(_ context.Context, _, _, _ string, record otellog.Record) gcp.PublishResult {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.records = append(s.records, record)
	return gcp.NewSuccessPublishResult()
}

func (*verdictExportSink) Close() {}

// storingConn accepts every insert, so the recorder goes on to export.
type storingConn struct{ driver.Conn }

func (storingConn) PrepareBatch(context.Context, string, ...driver.PrepareBatchOption) (driver.Batch, error) {
	return storedBatch{}, nil
}

type storedBatch struct{ driver.Batch }

func (storedBatch) Append(...any) error { return nil }
func (storedBatch) Send() error         { return nil }
func (storedBatch) Abort() error        { return nil }

// exportVerdict runs a verdict through a real recorder and returns the one event it exported.
func exportVerdict(t *testing.T, tunneled bool, verdict remotesessions.ValidationOutcome, failure probeFailure) (otellog.Record, map[string]attribute.Value) {
	t.Helper()

	sink := &verdictExportSink{mu: sync.Mutex{}, records: nil}
	logsOn := func(context.Context, string) (bool, error) { return true, nil }
	recorder := mcpconnectionattempts.NewRecorder(testenv.NewLogger(t), testenv.NewMeterProvider(t), storingConn{}, logsOn, mcpconnectionattempts.WithExport(sink))
	service := &Service{aiCatalog: aivendorstest.NewStore(), connections: recorder}
	client := remotesessions.Client{IssuerURL: "https://login.example.com"}
	target := validationTarget{memberID: uuid.New(), tunnelID: uuid.NullUUID{UUID: uuid.New(), Valid: tunneled}}

	service.recordRemoteSessionVerdict(t.Context(), mcpconnectionattempts.FromRequest(nil), gatewayEndpoint(), openState(), client, target, uuid.New(), verdict, failure, remotesessionmetrics.ValidationTriggerVerify)
	require.NoError(t, recorder.Shutdown(t.Context()))

	require.Len(t, sink.records, 1)
	got := make(map[string]attribute.Value)
	sink.records[0].WalkAttributes(func(kv attribute.KeyValue) bool {
		got[string(kv.Key)] = kv.Value
		return true
	})
	return sink.records[0], got
}

func TestVerdictExport_HealthyTunnelForwarding500IsNotATunnelFailure(t *testing.T) {
	t.Parallel()

	record, got := exportVerdict(t, true, remotesessions.ValidationOutcomeUnknown, probeFailure{status: http.StatusInternalServerError})

	require.Equal(t, mcpconnectionattempts.CodeProviderServerError.String(), got[string(attr.ErrorTypeKey)].AsString())
	require.Equal(t, string(mcpconnectionattempts.WhoProvider), got[string(attr.ExtMcpConnectionWhoFixesKey)].AsString())
	require.Equal(t, otellog.SeverityError, record.Severity())
}

func TestVerdictExport_DemonstratedTunnelFailureSaysSo(t *testing.T) {
	t.Parallel()

	_, got := exportVerdict(t, true, remotesessions.ValidationOutcomeUnknown, probeFailure{status: http.StatusBadGateway, tunnelError: wire.TunnelErrorNoLiveSession})

	require.Equal(t, mcpconnectionattempts.CodeTunnelUnavailable.String(), got[string(attr.ErrorTypeKey)].AsString())
}

// The issuer signed the person in; the MCP server is what failed.
func TestVerdictExport_MCPServerFailureDoesNotNameTheIssuer(t *testing.T) {
	t.Parallel()

	for _, verdict := range []remotesessions.ValidationOutcome{remotesessions.ValidationOutcomeUnknown, remotesessions.ValidationOutcomeRejectedByMember} {
		_, got := exportVerdict(t, false, verdict, probeFailure{status: http.StatusForbidden})
		require.NotContains(t, got, string(attr.ServerAddressKey), verdict)
		require.NotContains(t, got, string(attr.ServerPortKey), verdict)
	}
}

// A listing lost to an address Speakeasy did not dial names the address; a transport loss reads as a call does.
func TestListingFailureNamesAnAddressOnly(t *testing.T) {
	t.Parallel()

	member := metaMember{slug: "member", serverID: uuid.New()}
	lost := func(dialErr error) error {
		attempt := newMemberAttempt(nil, false)
		attempt.recordFailure(true, "tools/list", false, false, 0, "", dialErr)
		return memberClientFailure(t.Context(), testenv.NewLogger(t), attempt, memberDial{}, member, dialErr)
	}
	for _, tc := range []struct {
		name string
		err  error
		want mcpconnectionattempts.Code
	}{
		{name: "own address refused", err: lost(&net.OpError{Op: "dial", Net: "tcp", Err: fmt.Errorf("192.0.2.10: %w", guardian.ErrBlockedIP)}), want: mcpconnectionattempts.CodeAddressNotAllowed},
		{name: "own name missing", err: lost(&net.OpError{Op: "dial", Net: "tcp", Err: &net.DNSError{Err: "no such host", Name: "member.example.invalid", IsNotFound: true}}), want: mcpconnectionattempts.CodeAddressNotFound},
		{name: "sign-in provider address", err: memberAddressOutage("stopped", nil, guardian.AddressNotFound), want: mcpconnectionattempts.CodeAddressNotFound},
		{name: "lookup failing for now", err: lost(&net.OpError{Op: "dial", Net: "tcp", Err: &net.DNSError{Err: "timeout", Name: "member.example.com", IsTimeout: true}}), want: mcpconnectionattempts.CodeProviderUnreachable},
		{name: "connection reset", err: lost(&net.OpError{Op: "read", Net: "tcp", Err: syscall.ECONNRESET}), want: mcpconnectionattempts.CodeProviderUnreachable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rec := mcpconnectionattemptstest.New(t)
			s := &Service{connections: rec.Recorder}
			gate := &metaGateContext{organizationID: "org-test", projectID: uuid.New(), metaServerID: uuid.New()}
			s.recordListingFailures(t.Context(), gate, []unavailableMember{{member: member, err: tc.err}})
			rec.RequireEnded(mcpconnectionattempts.StepDiscoveryMember, tc.want)
		})
	}
}

// A card's row names the issuer as the failure site only for the issuer's own answer, such as an inactive verdict.
func TestCardExport_NamesTheIssuerOnlyForItsOwnAnswer(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		card  remoteSessionCard
		named bool
	}{
		"inactive verdict": {remoteSessionCard{ClientID: uuid.NewString(), Connected: true, Inactive: true, issuerURL: "https://login.example.com"}, true},
		"member rejected":  {remoteSessionCard{ClientID: uuid.NewString(), Connected: true, Rejected: true, issuerURL: "https://login.example.com"}, false},
		"unreadable":       {remoteSessionCard{ClientID: uuid.NewString(), Expired: true, expiredBecause: remotesessions.ExpirySignInUnreadable, issuerURL: "https://login.example.com"}, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			sink := &verdictExportSink{mu: sync.Mutex{}, records: nil}
			logsOn := func(context.Context, string) (bool, error) { return true, nil }
			recorder := mcpconnectionattempts.NewRecorder(testenv.NewLogger(t), testenv.NewMeterProvider(t), storingConn{}, logsOn, mcpconnectionattempts.WithExport(sink))
			service := &Service{aiCatalog: aivendorstest.NewStore(), connections: recorder}
			service.recordConsentPage(t.Context(), nil, mcpconnectionattempts.FromRequest(nil), directEndpoint(), openState(), nil, []remoteSessionCard{tc.card}, nil)
			require.NoError(t, recorder.Shutdown(t.Context()))
			require.Len(t, sink.records, 1)
			got := make(map[string]attribute.Value)
			sink.records[0].WalkAttributes(func(kv attribute.KeyValue) bool {
				got[string(kv.Key)] = kv.Value
				return true
			})
			if tc.named {
				require.Equal(t, "login.example.com", got[string(attr.ServerAddressKey)].AsString())
			} else {
				require.NotContains(t, got, string(attr.ServerAddressKey))
			}
		})
	}
}
