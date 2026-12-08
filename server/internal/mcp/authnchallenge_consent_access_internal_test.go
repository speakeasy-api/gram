package mcp

import (
	"errors"
	"fmt"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

// A failed agent lookup renders the page as before; only a real answer refuses.
func TestAccessWithAgents(t *testing.T) {
	t.Parallel()
	agent := []consentAgentOption{{ID: "agent", Name: "Agent"}}
	for _, tc := range []struct {
		name   string
		agents []consentAgentOption
		err    error
		want   consentAccess
	}{
		{name: "eligible agent", agents: agent, err: nil, want: consentAccessAgentOnly},
		{name: "no eligible agent", agents: nil, err: nil, want: consentAccessRefused},
		{name: "agent mode does not apply", agents: nil, err: fmt.Errorf("%w: target", errConsentAgentDenied), want: consentAccessRefused},
		{name: "lookup outage", agents: nil, err: errors.New("database unavailable"), want: consentAccessAgentsUnknown},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, tc.want, accessWithAgents(tc.agents, tc.err))
		})
	}
}

// The request-access link names the server as the dashboard does, and falls
// back to the endpoint's slug.
func TestConsentServerName(t *testing.T) {
	t.Parallel()
	serverID := uuid.New()
	named := &ResolvedMcpEndpoint{Slug: "acme-notes", McpServerID: uuid.NullUUID{UUID: serverID, Valid: true}, serverDisplayName: "Acme Notes"}
	require.Equal(t, "Acme Notes", consentServerName(named))
	unnamed := &ResolvedMcpEndpoint{Slug: "acme-notes", McpServerID: uuid.NullUUID{UUID: serverID, Valid: true}, serverDisplayName: serverID.String()}
	require.Equal(t, "acme-notes", consentServerName(unnamed))
	require.Equal(t, "acme-notes", consentServerName(&ResolvedMcpEndpoint{Slug: "acme-notes"}))
}

// A switch check that could not finish is an outage, never "no switch".
func TestPickAccountSwitch(t *testing.T) {
	t.Parallel()
	chained := []remoteSessionCard{{ClientID: "own"}, {ClientID: "chained", Chained: true}}
	outage := errors.New("database unavailable")
	for _, tc := range []struct {
		name    string
		verdict accountSwitchVerdict
		cards   []remoteSessionCard
		err     error
		want    string
		wantErr error
	}{
		{name: "switch on offer", verdict: accountSwitchOK, cards: chained, want: "chained"},
		{name: "not a personal account", verdict: accountSwitchNotOffered, cards: chained},
		{name: "too late to switch", verdict: accountSwitchExpired, cards: chained},
		{name: "no chained service", verdict: accountSwitchOK, cards: []remoteSessionCard{{ClientID: "own"}}},
		{name: "sign-in check failed", verdict: accountSwitchNotOffered, err: outage, wantErr: outage},
		{name: "service lookup failed", verdict: accountSwitchOK, err: outage, wantErr: outage},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := pickAccountSwitch(tc.verdict, tc.cards, tc.err)
			require.Equal(t, tc.want, got)
			require.ErrorIs(t, err, tc.wantErr)
		})
	}
}
