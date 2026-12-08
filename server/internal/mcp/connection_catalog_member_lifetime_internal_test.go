package mcp

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/mcpservers/upstreamclients/authclientbackfill"
	remotesessionsrepo "github.com/speakeasy-api/gram/server/internal/remotesessions/repo"
)

func TestGatewayMemberSessionLifetimeReadsGlobalRegistration(t *testing.T) {
	t.Parallel()
	pool, err := TestInfra.CloneTestDatabase(t, "gateway_member_global_registration")
	require.NoError(t, err)
	f := newAuthClientFixture(t, pool)
	ctx := t.Context()

	globalIssuer, globalClient := uuid.New(), uuid.New()
	require.NoError(t, f.q.SeedRemoteSessionIssuerFixture(ctx, authclientbackfill.SeedRemoteSessionIssuerFixtureParams{ID: globalIssuer, ProjectID: uuid.NullUUID{}, Slug: "rsi-" + globalIssuer.String()[:8], Issuer: "https://global.example.com/" + globalIssuer.String()[:8], Name: pgtype.Text{String: "Global", Valid: true}}))
	require.NoError(t, f.q.SeedRemoteSessionClientFixture(ctx, authclientbackfill.SeedRemoteSessionClientFixtureParams{ID: globalClient, ProjectID: uuid.NullUUID{}, OrganizationID: pgtype.Text{}, RemoteSessionIssuerID: globalIssuer, ClientID: "cid-" + globalClient.String()[:8], CredentialOwner: "subject", TokenEndpointAuthMethod: pgtype.Text{}}))

	inventory := func(registration uuid.UUID) *consentToolInventory {
		return &consentToolInventory{MemberBindings: map[string]connectionCatalogMember{
			"member": {ServerID: f.serverID, ProjectID: f.projectID, Auth: &connectionCatalogAuth{ClientID: uuid.New(), RegistrationID: uuid.NullUUID{UUID: registration, Valid: true}}},
		}}
	}

	lifetime, err := f.service.gatewayMemberSessionLifetime(ctx, f.orgID, inventory(globalClient), 8*time.Hour)
	require.NoError(t, err, "a global registration without a lifetime does not block approval")
	require.Equal(t, 8*time.Hour, lifetime)

	require.NoError(t, remotesessionsrepo.New(pool).SetGlobalRemoteSessionClientLifetimeFixture(ctx, remotesessionsrepo.SetGlobalRemoteSessionClientLifetimeFixtureParams{
		SessionInactivityTimeoutSeconds: pgtype.Int4{},
		SessionMaximumDurationSeconds:   pgtype.Int4{Int32: int32((12 * time.Hour) / time.Second), Valid: true},
		ID:                              globalClient,
	}))
	lifetime, err = f.service.gatewayMemberSessionLifetime(ctx, f.orgID, inventory(globalClient), 8*time.Hour)
	require.NoError(t, err)
	require.Equal(t, 12*time.Hour, lifetime, "the global registration's maximum duration is read")

	lifetime, err = f.service.gatewayMemberSessionLifetime(ctx, f.orgID, inventory(f.registration), 8*time.Hour)
	require.NoError(t, err)
	require.Equal(t, 8*time.Hour, lifetime)

	_, err = f.service.gatewayMemberSessionLifetime(ctx, "org_"+uuid.NewString(), inventory(f.registration), 8*time.Hour)
	require.Error(t, err, "a registration outside the organization's reach is not read")
}
