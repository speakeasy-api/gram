package remotesessions

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/guardian"
	"github.com/speakeasy-api/gram/server/internal/mcp/tunnelrouting"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionattempts"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/remotesessionmetrics"
	"github.com/speakeasy-api/gram/tunnel/wire"
)

func TestConnectionOutageHappened(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		kind RefreshOutageKind
		want mcpconnectionattempts.Code
	}{
		{RefreshOutageNone, mcpconnectionattempts.CodeInternalError},
		{RefreshOutageProvider, mcpconnectionattempts.CodeRemoteSessionUnavailable},
		{RefreshOutageTunnel, mcpconnectionattempts.CodeTunnelUnavailable},
	} {
		t.Run(string(tc.kind), func(t *testing.T) {
			t.Parallel()
			err := &RefreshError{IssuerURL: "", Outcome: remotesessionmetrics.RefreshOutcomeUpstreamError, retryAfter: 0, visibleOutage: tc.kind, outageCause: tc.kind, err: errors.New("outage")}
			require.Equal(t, tc.want, ConnectionOutageHappened(fmt.Errorf("check session: %w", &SessionOutageError{err: err})))
		})
	}
	require.Equal(t, mcpconnectionattempts.CodeInternalError, ConnectionOutageHappened(&SessionOutageError{err: errors.New("store unavailable")}))
	require.Equal(t, mcpconnectionattempts.CodeInternalError, ConnectionOutageHappened(ErrRemoteSessionUnavailable))
}

// The connect page may not see an outage when Redis failed; the row still names the provider or tunnel.
func TestConnectionOutageHappened_UnrecordedOutage(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name        string
		outcome     remotesessionmetrics.RefreshOutcome
		outageCause RefreshOutageKind
		cause       error
		want        mcpconnectionattempts.Code
	}{
		{"provider outage record not stored", remotesessionmetrics.RefreshOutcomeUpstreamError, RefreshOutageProvider, errors.New("outage"), mcpconnectionattempts.CodeRemoteSessionUnavailable},
		{"tunnel outage record not stored", remotesessionmetrics.RefreshOutcomeUnreachable, RefreshOutageTunnel, errors.New("outage"), mcpconnectionattempts.CodeTunnelUnavailable},
		{"cooldown with unreadable record", remotesessionmetrics.RefreshOutcomeDeferred, RefreshOutageProvider, &refreshDeferredError{wait: 0, why: refreshDeferralCooldown}, mcpconnectionattempts.CodeRemoteSessionUnavailable},
		{"another request holds the lock", remotesessionmetrics.RefreshOutcomeDeferred, RefreshOutageNone, &refreshDeferredError{wait: 0, why: refreshDeferralLockHeld}, mcpconnectionattempts.Code{}},
		{"own setup used up the lock", remotesessionmetrics.RefreshOutcomeDeferred, RefreshOutageNone, &refreshDeferredError{wait: 0, why: refreshDeferralSetupSlow}, mcpconnectionattempts.CodeInternalError},
		{"lease lost after slow setup", remotesessionmetrics.RefreshOutcomeDeferred, RefreshOutageNone, fmt.Errorf("%w: %w", errRefreshLeaseLost, &refreshDeferredError{wait: 0, why: refreshDeferralSetupSlow}), mcpconnectionattempts.CodeInternalError},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := &RefreshError{IssuerURL: "", Outcome: tc.outcome, retryAfter: 0, visibleOutage: RefreshOutageNone, outageCause: tc.outageCause, err: tc.cause}
			require.Equal(t, tc.want, ConnectionOutageHappened(&SessionOutageError{err: err}))
		})
	}
}

func TestConnectionOutageHappened_ClientCredentialTokenEndpoint(t *testing.T) {
	t.Parallel()
	require.Equal(t, mcpconnectionattempts.CodeRemoteSessionUnavailable, ConnectionOutageHappened(errors.Join(ErrRemoteSessionUnavailable, &TokenEndpointError{StatusCode: http.StatusServiceUnavailable})))
	require.Equal(t, mcpconnectionattempts.CodeInternalError, ConnectionOutageHappened(errors.Join(ErrRemoteSessionUnavailable, &TokenEndpointError{Signing: true})))
}

func TestConnectionOutageHappened_ClientCredentialSpeakeasyTunnelFault(t *testing.T) {
	t.Parallel()
	require.Equal(t, mcpconnectionattempts.CodeInternalError, ConnectionOutageHappened(errors.Join(ErrRemoteSessionUnavailable, &TokenEndpointError{StatusCode: http.StatusBadGateway, speakeasyFault: true})))
}

// A tunneled refresh's outage is paced like the tunnel's, but the row names whoever stopped it, as the refresh's own row does.
func TestConnectionOutageHappened_TunnelFollowsWhoStoppedIt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		outcome remotesessionmetrics.RefreshOutcome
		cause   error
		want    mcpconnectionattempts.Code
	}{
		{"agent offline", remotesessionmetrics.RefreshOutcomeUnreachable, fmt.Errorf("post refresh: %w: %w", errRefreshUpstreamUnreachable, tunnelrouting.ErrNoTunnelRoute), mcpconnectionattempts.CodeTunnelUnavailable},
		{"gateway says no route", remotesessionmetrics.RefreshOutcomeUpstreamError, &TokenRefreshError{statusCode: http.StatusBadGateway, tunnelError: wire.TunnelErrorNoRoute}, mcpconnectionattempts.CodeTunnelUnavailable},
		{"tunnel at capacity", remotesessionmetrics.RefreshOutcomeUpstreamError, &TokenRefreshError{statusCode: http.StatusBadGateway, tunnelError: wire.TunnelErrorTunnelBusy}, mcpconnectionattempts.CodeTunnelAtCapacity},
		{"provider 5xx through the tunnel", remotesessionmetrics.RefreshOutcomeUpstreamError, &TokenRefreshError{statusCode: http.StatusServiceUnavailable}, mcpconnectionattempts.CodeTunnelUnavailable},
		{"provider 502 through the tunnel", remotesessionmetrics.RefreshOutcomeUpstreamError, &TokenRefreshError{statusCode: http.StatusBadGateway}, mcpconnectionattempts.CodeTunnelUnavailable},
		{"provider rate limited through the tunnel", remotesessionmetrics.RefreshOutcomeRateLimited, &TokenRefreshError{statusCode: http.StatusTooManyRequests}, mcpconnectionattempts.CodeTunnelUnavailable},
		{"cooldown after an outage", remotesessionmetrics.RefreshOutcomeDeferred, &refreshDeferredError{wait: 0, why: refreshDeferralCooldown}, mcpconnectionattempts.CodeTunnelUnavailable},
		{"gateway route lookup failed", remotesessionmetrics.RefreshOutcomeUpstreamError, &TokenRefreshError{statusCode: http.StatusBadGateway, tunnelError: wire.TunnelErrorRouteLookupFailed}, mcpconnectionattempts.CodeInternalError},
		{"no tunnel transport", remotesessionmetrics.RefreshOutcomeInternalError, newTokenRefreshError("no transport", errRefreshTunnelTransport, refreshRemedyRetry), mcpconnectionattempts.CodeInternalError},
		{"tunnel transport misconfigured", remotesessionmetrics.RefreshOutcomeInternalError, fmt.Errorf("post refresh: %w", tunnelrouting.ErrTransportConfiguration), mcpconnectionattempts.CodeInternalError},
		{"our hop to the gateway failed", remotesessionmetrics.RefreshOutcomeUnreachable, fmt.Errorf("post refresh: %w: forward request via tunnel: %w: %w", errRefreshUpstreamUnreachable, tunnelrouting.ErrGatewayTransport, guardian.ErrBlockedIP), mcpconnectionattempts.CodeInternalError},
		{"route store read timed out", remotesessionmetrics.RefreshOutcomeUnreachable, fmt.Errorf("post refresh: %w: %w", errRefreshUpstreamUnreachable, errors.Join(tunnelrouting.ErrNoTunnelRoute, tunnelrouting.ErrRouteLookupTimedOut)), mcpconnectionattempts.CodeInternalError},
		{"gateway forward rejection with an unreadable body", remotesessionmetrics.RefreshOutcomeUnreachable, fmt.Errorf("read refresh response: %w: %w: %w", errRefreshUpstreamUnreachable, errRefreshUnusableAnswer, tunnelrouting.WithGatewayStatus(io.ErrUnexpectedEOF, wire.TunnelErrorForwardRejected)), mcpconnectionattempts.CodeInternalError},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := &RefreshError{IssuerURL: "", Outcome: tc.outcome, retryAfter: 0, visibleOutage: RefreshOutageTunnel, outageCause: RefreshOutageTunnel, err: tc.cause}
			require.Equal(t, tc.want, ConnectionOutageHappened(&SessionOutageError{err: err}))
		})
	}
}

func TestOutageExternal(t *testing.T) {
	t.Parallel()
	refresh := func(outcome remotesessionmetrics.RefreshOutcome, cause RefreshOutageKind, err error) error {
		return &SessionOutageError{err: &RefreshError{IssuerURL: "", Outcome: outcome, retryAfter: 0, visibleOutage: cause, outageCause: cause, err: err}}
	}
	for _, tc := range []struct {
		name     string
		err      error
		external bool
	}{
		{"provider unreachable", refresh(remotesessionmetrics.RefreshOutcomeUnreachable, RefreshOutageProvider, fmt.Errorf("post refresh: %w: %w", errRefreshUpstreamUnreachable, errors.New("context deadline exceeded"))), true},
		{"provider 5xx", refresh(remotesessionmetrics.RefreshOutcomeUpstreamError, RefreshOutageProvider, &TokenRefreshError{statusCode: http.StatusServiceUnavailable}), true},
		{"provider cooldown", refresh(remotesessionmetrics.RefreshOutcomeDeferred, RefreshOutageProvider, &refreshDeferredError{wait: 0, why: refreshDeferralCooldown}), true},
		{"provider address not found", refresh(remotesessionmetrics.RefreshOutcomeDeferred, RefreshOutageProvider, &refreshDeferredError{wait: 0, why: refreshDeferralCooldown, address: guardian.AddressNotFound}), true},
		{"tunnel agent offline", refresh(remotesessionmetrics.RefreshOutcomeUnreachable, RefreshOutageTunnel, fmt.Errorf("post refresh: %w: %w", errRefreshUpstreamUnreachable, tunnelrouting.ErrNoTunnelRoute)), true},
		{"tunnel cooldown", refresh(remotesessionmetrics.RefreshOutcomeDeferred, RefreshOutageTunnel, &refreshDeferredError{wait: 0, why: refreshDeferralCooldown}), true},
		{"tunnel at capacity", refresh(remotesessionmetrics.RefreshOutcomeUpstreamError, RefreshOutageTunnel, &TokenRefreshError{statusCode: http.StatusBadGateway, tunnelError: wire.TunnelErrorTunnelBusy}), true},
		{"client credential provider outage", errors.Join(ErrRemoteSessionUnavailable, &TokenEndpointError{StatusCode: http.StatusServiceUnavailable}), true},
		{"client credential address", errors.Join(ErrRemoteSessionUnavailable, &TokenEndpointError{Transport: true, address: guardian.AddressNotAllowed}), true},
		{"tunnel transport misconfigured", refresh(remotesessionmetrics.RefreshOutcomeInternalError, RefreshOutageTunnel, fmt.Errorf("post refresh: %w", tunnelrouting.ErrTransportConfiguration)), false},
		{"gateway route lookup failed", refresh(remotesessionmetrics.RefreshOutcomeUpstreamError, RefreshOutageTunnel, &TokenRefreshError{statusCode: http.StatusBadGateway, tunnelError: wire.TunnelErrorRouteLookupFailed}), false},
		{"another request holds the lock", refresh(remotesessionmetrics.RefreshOutcomeDeferred, RefreshOutageNone, &refreshDeferredError{wait: 0, why: refreshDeferralLockHeld}), false},
		{"own setup used up the lock", refresh(remotesessionmetrics.RefreshOutcomeDeferred, RefreshOutageNone, &refreshDeferredError{wait: 0, why: refreshDeferralSetupSlow}), false},
		{"store unavailable", &SessionOutageError{err: errors.New("redis: connection refused")}, false},
		{"unclassified", ErrRemoteSessionUnavailable, false},
		{"client credential signing", errors.Join(ErrRemoteSessionUnavailable, &TokenEndpointError{Signing: true}), false},
		{"client credential tunnel forwarding", errors.Join(ErrRemoteSessionUnavailable, &TokenEndpointError{StatusCode: http.StatusBadGateway, speakeasyFault: true}), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, tc.external, OutageExternal(tc.err))
		})
	}
}
