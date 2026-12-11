package mcp

import (
	"errors"
	"fmt"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/mcp/mcproute"
	mcpendpoints_repo "github.com/speakeasy-api/gram/server/internal/mcpendpoints/repo"
	mcpservers_repo "github.com/speakeasy-api/gram/server/internal/mcpservers/repo"
	metamcp_repo "github.com/speakeasy-api/gram/server/internal/metamcp/repo"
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
	address := &mcpendpoints_repo.McpEndpoint{Slug: "acme-notes"}
	unnamed := NewResolvedMcpEndpointFromMcpServer(address, &mcpservers_repo.McpServer{ID: serverID, Slug: pgtype.Text{String: "notes", Valid: true}}, "org", mcproute.MCP)
	require.Equal(t, "acme-notes", consentServerName(unnamed))
	slugNamed := NewResolvedMcpEndpointFromMcpServer(address, &mcpservers_repo.McpServer{ID: serverID, Name: pgtype.Text{String: "notes", Valid: true}, Slug: pgtype.Text{String: "notes", Valid: true}}, "org", mcproute.MCP)
	require.Equal(t, "notes", consentServerName(slugNamed))
	require.Equal(t, "acme-notes", consentServerName(&ResolvedMcpEndpoint{Slug: "acme-notes"}))
}

// A gateway is named as the dashboard names it, and falls back to its slug.
func TestConsentServerNameGateway(t *testing.T) {
	t.Parallel()
	endpoint := &mcpendpoints_repo.McpEndpoint{Slug: "acme-support"}
	named := NewResolvedMcpEndpointFromMetaMcpServer(endpoint, &metamcp_repo.MetaMcpServer{ID: uuid.New(), Name: "Support Gateway"}, "org", mcproute.MCP)
	require.Equal(t, "Support Gateway", consentServerName(named))
	unnamed := NewResolvedMcpEndpointFromMetaMcpServer(endpoint, &metamcp_repo.MetaMcpServer{ID: uuid.New(), Name: ""}, "org", mcproute.MCP)
	require.Equal(t, "acme-support", consentServerName(unnamed))
	blank := NewResolvedMcpEndpointFromMetaMcpServer(endpoint, &metamcp_repo.MetaMcpServer{ID: uuid.New(), Name: "   "}, "org", mcproute.MCP)
	require.Equal(t, "acme-support", consentServerName(blank))
	organization := NewResolvedMcpEndpointFromMetaMcpServer(endpoint, &metamcp_repo.MetaMcpServer{ID: uuid.New(), Name: "Acme Inc"}, "org", mcproute.OrganizationGateway)
	require.Equal(t, "acme-support", consentServerName(organization))
}

// A page shown before sign-in names only a public server.
func TestAuthorizeServerName(t *testing.T) {
	t.Parallel()
	serverID := uuid.NullUUID{UUID: uuid.New(), Valid: true}
	public := &ResolvedMcpEndpoint{Slug: "acme-notes", McpServerID: serverID, serverDisplayName: "Acme Notes", IsPublic: true}
	require.Equal(t, "Acme Notes", authorizeServerName(public))
	private := &ResolvedMcpEndpoint{Slug: "acme-notes", McpServerID: serverID, serverDisplayName: "Acme Notes", IsPublic: false}
	require.Equal(t, "acme-notes", authorizeServerName(private))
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
