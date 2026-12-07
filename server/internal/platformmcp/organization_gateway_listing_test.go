package platformmcp

import (
	"context"
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/mcpservers"
	"github.com/speakeasy-api/gram/server/internal/orggateway"
	"github.com/speakeasy-api/gram/server/internal/testenv"
)

func TestOrganizationGatewayListingOutput(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name            string
		unavailable     orggateway.Unavailability
		reason          string
		visibility      string
		listed          bool
		nextContains    []string
		nextNotContains []string
	}{
		{
			name:         "eligible and served",
			unavailable:  orggateway.UnavailabilityNone,
			visibility:   mcpservers.VisibilityPrivate,
			listed:       true,
			nextContains: []string{"eligible", "get_member_mcp_access", "backing toolset", "reconnects and approves", "Specific tools", "at least one"},
		},
		{
			name:         "server rule leaves it off",
			unavailable:  orggateway.UnavailabilityNone,
			reason:       "upstream_setup_incomplete",
			visibility:   mcpservers.VisibilityPrivate,
			nextContains: []string{"offer_mcp_upstream_credential"},
		},
		{
			name:            "disabled server",
			unavailable:     orggateway.UnavailabilityNone,
			reason:          "not_servable",
			visibility:      mcpservers.VisibilityDisabled,
			nextContains:    []string{"turned off", "dashboard", "enable_mcp"},
			nextNotContains: []string{"slug"},
		},
		{
			name:            "server without a slug",
			unavailable:     orggateway.UnavailabilityNone,
			reason:          "not_servable",
			visibility:      mcpservers.VisibilityPrivate,
			nextContains:    []string{"server slug", "Rename the server to a different name", "does not set it"},
			nextNotContains: []string{"enable_mcp", "current name"},
		},
		{
			name:         "hosted auth unsatisfied",
			unavailable:  orggateway.UnavailabilityNone,
			reason:       "hosted_auth_unsatisfied",
			visibility:   mcpservers.VisibilityPrivate,
			nextContains: []string{"still exists", "backing toolset's default environment"},
		},
		{
			name:            "hosted toolset unavailable",
			unavailable:     orggateway.UnavailabilityNone,
			reason:          "hosted_unavailable",
			visibility:      mcpservers.VisibilityPrivate,
			nextContains:    []string{"backing toolset"},
			nextNotContains: []string{"enable_mcp"},
		},
		{
			name:         "private network only",
			unavailable:  orggateway.UnavailabilityNone,
			reason:       "private_network_only",
			visibility:   mcpservers.VisibilityPrivate,
			nextContains: []string{"public network only", "set_mcp_network_access"},
		},
		{
			name:            "unreadable network mode",
			unavailable:     orggateway.UnavailabilityNone,
			reason:          "invalid_network_mode",
			visibility:      mcpservers.VisibilityPrivate,
			nextContains:    []string{"not recognized", "set_mcp_network_access", "clears this network requirement", "read the settings again"},
			nextNotContains: []string{"private address"},
		},
		{
			name:            "unrecognized visibility",
			unavailable:     orggateway.UnavailabilityNone,
			reason:          "unrecognized_visibility",
			visibility:      "future_visibility",
			nextContains:    []string{"support"},
			nextNotContains: []string{"Set its visibility"},
		},
		{
			name:         "gateway off but server eligible",
			unavailable:  orggateway.UnavailabilityTurnedOff,
			visibility:   mcpservers.VisibilityPrivate,
			nextContains: []string{"Organization Gateway is off", "meets the gateway's rules"},
		},
		{
			name:         "gateway off and server ineligible",
			unavailable:  orggateway.UnavailabilityTurnedOff,
			reason:       "platform_tools",
			visibility:   mcpservers.VisibilityPrivate,
			nextContains: []string{"Platform tools", "also unavailable", "Organization Gateway is off"},
		},
		{
			name:         "unknown server reason",
			unavailable:  orggateway.UnavailabilityNone,
			reason:       "future_rule",
			visibility:   mcpservers.VisibilityPrivate,
			nextContains: []string{"does not list this server"},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := organizationGatewayListingOutput(tc.unavailable, tc.reason, tc.visibility)
			require.Equal(t, tc.unavailable == orggateway.UnavailabilityNone, got.GatewayAvailable)
			require.Equal(t, tc.reason == "", got.ServerEligible)
			require.Equal(t, tc.reason, got.ServerReason)
			require.Equal(t, tc.listed, got.Listed)
			if got.GatewayAvailable {
				require.Empty(t, got.GatewayUnavailableReason)
			} else {
				require.Equal(t, string(tc.unavailable), got.GatewayUnavailableReason)
			}
			for _, part := range tc.nextContains {
				require.Contains(t, got.NextAction, part)
			}
			for _, part := range tc.nextNotContains {
				require.NotContains(t, got.NextAction, part)
			}
		})
	}
}

func TestEveryServerListingReasonHasItsOwnNextAction(t *testing.T) {
	t.Parallel()
	fallback := serverListingNextAction("future_rule", mcpservers.VisibilityPrivate)
	for _, reason := range []string{
		"not_servable", "private_network_only", "invalid_network_mode", "platform_tools", "unsupported_backend", "unrecognized_visibility", "upstream_setup_incomplete",
		"unsupported_auth_clients", "caller_headers_required", "hosted_setup_incomplete", "hosted_unavailable", "hosted_auth_unsatisfied",
	} {
		require.NotEqual(t, fallback, serverListingNextAction(reason, mcpservers.VisibilityPrivate), reason)
	}
	for _, reason := range []orggateway.Unavailability{
		orggateway.UnavailabilityNoOrganizationIssuer, orggateway.UnavailabilityMultipleOrganizationIssuers, orggateway.UnavailabilityTurnedOff,
		orggateway.UnavailabilityCustomDomainOnly, orggateway.UnavailabilityOrganizationDisabled,
	} {
		require.NotEmpty(t, gatewayUnavailableNextAction(reason), reason)
	}
}

func TestMCPServerConnectionSettingsReportOrganizationGatewayListing(t *testing.T) {
	t.Parallel()
	ctx, f := seedGatewayFixture(t, "organization_gateway_listing")
	server := f.seedRemoteMember(t, ctx, "Listed")
	ctx = authz.GrantsToContext(ctx, []authz.Grant{authz.NewGrant(authz.ScopeOrgAdmin, f.principal.OrganizationID), authz.NewGrant(authz.ScopeMCPRead, server.String())})
	input := GetMCPConnectionSettingsInput{ProjectID: f.project.ID.String(), TargetKind: MCPConnectionSettingsMCPServer, TargetID: server.String()}

	without, err := NewMCPConnectionSettingsService(f.conn).read(ctx, f.principal, input)
	require.NoError(t, err)
	require.Nil(t, without.OrganizationGateway, "a deployment without a listing reader omits the section")
	require.False(t, without.OrganizationGatewayUnavailable)

	type call struct {
		organizationID      string
		projectID, serverID uuid.UUID
	}
	var calls []call
	service := NewMCPConnectionSettingsService(f.conn).WithOrganizationGatewayListing(func(_ context.Context, organizationID string, projectID, serverID uuid.UUID) (string, error) {
		calls = append(calls, call{organizationID: organizationID, projectID: projectID, serverID: serverID})
		return "", nil
	}, testenv.NewLogger(t))
	got, err := service.read(ctx, f.principal, input)
	require.NoError(t, err)
	require.Equal(t, []call{{organizationID: f.principal.OrganizationID, projectID: f.project.ID, serverID: server}}, calls)
	require.NotNil(t, got.OrganizationGateway)
	require.False(t, got.OrganizationGatewayUnavailable)
	require.True(t, got.OrganizationGateway.ServerEligible)
	require.False(t, got.OrganizationGateway.GatewayAvailable, "the fixture organization is not served a gateway")
	require.NotEmpty(t, got.OrganizationGateway.GatewayUnavailableReason)
	require.Contains(t, got.OrganizationGateway.NextAction, "meets the gateway's rules")
	require.False(t, got.OrganizationGateway.Listed)
	require.Equal(t, without.Version, got.Version, "the listing does not change the mutation version")

	snapshot, err := service.Get(ctx, f.principal, input)
	require.NoError(t, err)
	require.Nil(t, snapshot.OrganizationGateway, "mutation snapshots do not evaluate the gateway")
}

func TestMCPServerConnectionSettingsSurviveAnUnreadableOrganizationGatewayListing(t *testing.T) {
	t.Parallel()
	ctx, f := seedGatewayFixture(t, "organization_gateway_listing_unreadable")
	server := f.seedRemoteMember(t, ctx, "Unreadable")
	ctx = authz.GrantsToContext(ctx, []authz.Grant{authz.NewGrant(authz.ScopeOrgAdmin, f.principal.OrganizationID), authz.NewGrant(authz.ScopeMCPRead, server.String())})
	input := GetMCPConnectionSettingsInput{ProjectID: f.project.ID.String(), TargetKind: MCPConnectionSettingsMCPServer, TargetID: server.String()}

	healthy, err := NewMCPConnectionSettingsService(f.conn).read(ctx, f.principal, input)
	require.NoError(t, err)

	failing := NewMCPConnectionSettingsService(f.conn).WithOrganizationGatewayListing(func(context.Context, string, uuid.UUID, uuid.UUID) (string, error) {
		return "", errors.New("listing failed")
	}, testenv.NewLogger(t))
	got, err := failing.read(ctx, f.principal, input)
	require.NoError(t, err, "an unreadable listing does not fail the read")
	require.True(t, got.OrganizationGatewayUnavailable)
	require.Nil(t, got.OrganizationGateway)
	require.Equal(t, healthy.Version, got.Version)
	require.Equal(t, healthy.UpstreamAuthentication, got.UpstreamAuthentication, "the other settings are still returned")
	require.Equal(t, healthy.Endpoints, got.Endpoints)
}
