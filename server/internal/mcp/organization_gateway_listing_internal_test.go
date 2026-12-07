package mcp

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/mcpservers"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/testenv/testrepo"
	"github.com/speakeasy-api/gram/server/internal/thirdparty/workos"
)

// The listing must agree with the serving organization gateway for every
// proxied server: listed servers are exactly the ones the resolver serves on
// the public network, where the gateway is mounted.
func TestOrganizationGatewayListingMatchesServingGatewayForProxiedServers(t *testing.T) {
	t.Parallel()

	pool, err := TestInfra.CloneTestDatabase(t, "mcp_organization_gateway_listing")
	require.NoError(t, err)
	f := newEnforcedCallerFixture(t, pool)
	fixtures := testrepo.New(pool)

	expected := map[uuid.UUID]OrganizationGatewayListingReason{}
	setVisibility := func(visibility string) {
		require.NoError(t, fixtures.SetMCPServerVisibilityFixture(t.Context(), testrepo.SetMCPServerVisibilityFixtureParams{Visibility: visibility, ID: f.serverID, ProjectID: f.projectID}))
	}

	// A shared static credential the gateway can send.
	setVisibility(mcpservers.VisibilityPublic)
	static := f.adminClient(authClientTypeStaticCredential, uuid.NullUUID{})
	f.copyHeader(static, "X-Api-Key", true, true, text("configured"), pgtype.Text{})
	expected[f.serverID] = OrganizationGatewayListed

	// No auth client and no credential: needs no upstream authentication.
	f.serverID, f.remoteID = f.server()
	setVisibility(mcpservers.VisibilityPublic)
	expected[f.serverID] = OrganizationGatewayListed

	// A credential header on the source that no auth client records yet.
	f.serverID, f.remoteID = f.server()
	setVisibility(mcpservers.VisibilityPublic)
	f.sourceHeader("X-Api-Key", true, text("stored-secret"), pgtype.Text{})
	expected[f.serverID] = OrganizationGatewayUpstreamSetupIncomplete

	// A static credential whose only header comes from the caller.
	f.serverID, f.remoteID = f.server()
	setVisibility(mcpservers.VisibilityPublic)
	forwarded := f.adminClient(authClientTypeStaticCredential, uuid.NullUUID{})
	f.copyHeader(forwarded, "X-Api-Key", true, true, pgtype.Text{}, text("X-Caller-Key"))
	expected[f.serverID] = OrganizationGatewayUnsupportedAuthClients

	// Reachable only on the private network, where the gateway is not served.
	f.serverID, f.remoteID = f.server()
	setVisibility(mcpservers.VisibilityPublic)
	updated, err := fixtures.SetMCPServerNetworkAccessModeFixture(t.Context(), testrepo.SetMCPServerNetworkAccessModeFixtureParams{NetworkAccessMode: conv.ToPGText("private_only"), ID: f.serverID, ProjectID: f.projectID})
	require.NoError(t, err)
	require.Equal(t, int64(1), updated)
	expected[f.serverID] = OrganizationGatewayPrivateNetworkOnly

	// A stored network access mode that does not parse is served nowhere.
	f.serverID, f.remoteID = f.server()
	setVisibility(mcpservers.VisibilityPublic)
	updated, err = fixtures.SetMCPServerNetworkAccessModeFixture(t.Context(), testrepo.SetMCPServerNetworkAccessModeFixtureParams{NetworkAccessMode: conv.ToPGText("future_mode"), ID: f.serverID, ProjectID: f.projectID})
	require.NoError(t, err)
	require.Equal(t, int64(1), updated)
	expected[f.serverID] = OrganizationGatewayInvalidNetworkMode

	// A stored visibility that is neither public nor private.
	f.serverID, f.remoteID = f.server()
	setVisibility("future_visibility")
	expected[f.serverID] = OrganizationGatewayUnrecognizedVisibility

	// Every grant, so only caller-independent rules can leave a server off.
	f.service.authz = authz.NewEngine(testenv.NewLogger(t), nil, func(context.Context, string) (bool, error) { return false, nil }, workos.NewStubClient())
	grants := make([]authz.Grant, 0, len(expected))
	for serverID := range expected {
		grants = append(grants, authz.NewGrant(authz.ScopeMCPConnect, serverID.String()))
	}
	ctx := sessionContext(t, f.orgID, grants...)
	_, members, _, err := f.service.resolveOrganizationMemberSnapshot(ctx, f.service.logger, mandatorySurfaceGatewayMember, f.orgID, true, f.signIn, f.projectID, true)
	require.NoError(t, err)
	served := map[uuid.UUID]bool{}
	for _, member := range members {
		served[member.serverID] = true
	}

	for serverID, want := range expected {
		reason, err := f.service.OrganizationGatewayListing(t.Context(), f.orgID, f.projectID, serverID)
		require.NoError(t, err)
		require.Equal(t, want, reason, serverID)
		require.Equal(t, served[serverID], reason == OrganizationGatewayListed, "listing and serving disagree for %s", serverID)
	}
}

func TestOrganizationGatewayListingReportsServerOutsideTheProject(t *testing.T) {
	t.Parallel()

	pool, err := TestInfra.CloneTestDatabase(t, "mcp_organization_gateway_listing_missing")
	require.NoError(t, err)
	f := newEnforcedCallerFixture(t, pool)

	reason, err := f.service.OrganizationGatewayListing(t.Context(), f.orgID, uuid.New(), f.serverID)
	require.NoError(t, err)
	require.Equal(t, OrganizationGatewayNotServable, reason)

	reason, err = f.service.OrganizationGatewayListing(t.Context(), f.orgID, f.projectID, uuid.New())
	require.NoError(t, err)
	require.Equal(t, OrganizationGatewayNotServable, reason)
}
