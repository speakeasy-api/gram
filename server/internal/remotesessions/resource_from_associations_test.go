package remotesessions_test

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/cache"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/feature"
	"github.com/speakeasy-api/gram/server/internal/guardian"
	mcpserversrepo "github.com/speakeasy-api/gram/server/internal/mcpservers/repo"
	projectsrepo "github.com/speakeasy-api/gram/server/internal/projects/repo"
	"github.com/speakeasy-api/gram/server/internal/remotesessions"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/repo"
	"github.com/speakeasy-api/gram/server/internal/testenv"
)

// sharedIssuerFixture is one client on an inbound session issuer that fronts two
// remote servers with different URLs, associated with the first only.
type sharedIssuerFixture struct {
	ti             *testInstance
	organizationID string
	projectID      uuid.UUID
	userIssuerID   uuid.UUID
	ownServerID    uuid.UUID
	clientID       uuid.UUID
	siblingID      uuid.UUID
	ownURL         string
	otherURL       string
}

func seedSharedIssuerFixture(t *testing.T, slug string) (context.Context, sharedIssuerFixture) {
	t.Helper()

	ctx, ti := newTestService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	require.NotNil(t, authCtx.ProjectID)

	fx := sharedIssuerFixture{
		ti:             ti,
		organizationID: authCtx.ActiveOrganizationID,
		projectID:      *authCtx.ProjectID,
		userIssuerID:   uuid.Nil,
		ownServerID:    uuid.Nil,
		clientID:       uuid.Nil,
		siblingID:      uuid.Nil,
		ownURL:         "https://own.example.com/mcp",
		otherURL:       "https://other.example.com/mcp",
	}
	fx.userIssuerID = createUserSessionIssuer(t, ctx, ti.conn, "usi-"+slug)
	fx.clientID, _ = seedActiveClient(t, ctx, ti.conn, *authCtx.ProjectID, fx.userIssuerID, fx.organizationID, "rsi-"+slug)
	fx.siblingID, _ = seedActiveClient(t, ctx, ti.conn, *authCtx.ProjectID, fx.userIssuerID, fx.organizationID, "rsi-sibling-"+slug)
	fx.ownServerID = seedRemoteMCPServerForIssuer(t, ctx, ti, fx.userIssuerID, slug+"-own", fx.ownURL)
	other := seedRemoteMCPServerForIssuer(t, ctx, ti, fx.userIssuerID, slug+"-other", fx.otherURL)
	associateClient(t, ctx, ti.conn, fx.organizationID, *authCtx.ProjectID, fx.ownServerID, fx.clientID)
	associateClient(t, ctx, ti.conn, fx.organizationID, *authCtx.ProjectID, other, fx.siblingID)
	return ctx, fx
}

func newFlaggedResolveManager(t *testing.T, fx sharedIssuerFixture, enabled bool) *remotesessions.ChallengeManager {
	t.Helper()

	flags := &feature.InMemory{}
	flags.SetFlag(feature.FlagUpstreamIssuerFromAssociations, fx.organizationID, enabled)
	policy, err := guardian.NewUnsafePolicy(testenv.NewTracerProvider(t), []string{})
	require.NoError(t, err)
	return remotesessions.NewChallengeManager(
		testenv.NewLogger(t),
		testenv.NewTracerProvider(t),
		testenv.NewMeterProvider(t),
		fx.ti.conn,
		testenv.NewEncryptionClient(t),
		policy,
		nil,
		cache.NoopCache,
		mustURL(t, "http://localhost"),
		remotesessions.WithFeatureFlags(flags),
	)
}

func TestFallbackResourceForClient_SharedIssuerUsesAssociationsWithoutFlag(t *testing.T) {
	t.Parallel()

	ctx, fx := seedSharedIssuerFixture(t, "fallback-bindings")
	mgr := newFlaggedResolveManager(t, fx, false)

	resource, err := mgr.FallbackResourceForClient(ctx, fx.organizationID, fx.clientID)
	require.NoError(t, err)
	require.Equal(t, fx.ownURL, resource, "only the explicitly associated server counts")
}

func TestFallbackResourceForClient_DoesNotInferTenantFromPlacement(t *testing.T) {
	t.Parallel()
	ctx, fx := seedSharedIssuerFixture(t, "fallback-missing-tenant")
	mgr := newFlaggedResolveManager(t, fx, true)
	resource, err := mgr.FallbackResourceForClient(ctx, "", fx.clientID)
	require.NoError(t, err)
	require.Empty(t, resource, "placements must not supply a resource without a trusted tenant")
}

func TestFallbackResourceForClient_SharedIssuerFromAssociations(t *testing.T) {
	t.Parallel()

	ctx, fx := seedSharedIssuerFixture(t, "fallback-associations")
	mgr := newFlaggedResolveManager(t, fx, true)

	resource, err := mgr.FallbackResourceForClient(ctx, fx.organizationID, fx.clientID)
	require.NoError(t, err)
	require.Equal(t, fx.ownURL, resource, "only the associated server counts")
}

func TestResourceForClientAtUpstream_SharedIssuerFromAssociations(t *testing.T) {
	t.Parallel()

	ctx, fx := seedSharedIssuerFixture(t, "upstream-associations")
	mgr := newFlaggedResolveManager(t, fx, true)

	resource, err := mgr.ResourceForClientAtUpstream(ctx, fx.organizationID, fx.clientID, []uuid.UUID{fx.siblingID}, fx.ownURL)
	require.NoError(t, err)
	require.Equal(t, fx.ownURL, resource)

	applies, err := mgr.ResourceAppliesToClients(ctx, fx.organizationID, []uuid.UUID{fx.clientID, fx.siblingID}, fx.ownURL)
	require.NoError(t, err)
	require.True(t, applies[fx.clientID])
	require.False(t, applies[fx.siblingID], "the sibling is associated with the other server")
}

func TestResourceForClientAtUpstream_SharedIssuerUnqualifiedFromBindings(t *testing.T) {
	t.Parallel()

	ctx, fx := seedSharedIssuerFixture(t, "upstream-bindings")
	mgr := newFlaggedResolveManager(t, fx, false)

	resource, err := mgr.ResourceForClientAtUpstream(ctx, fx.organizationID, fx.clientID, []uuid.UUID{fx.siblingID}, fx.ownURL)
	require.NoError(t, err)
	require.Equal(t, fx.ownURL, resource, "sharing an issuer does not make the sibling serve this upstream")
}

func TestResourceOwnersAmong_SharedIssuerFromAssociations(t *testing.T) {
	t.Parallel()

	ctx, fx := seedSharedIssuerFixture(t, "owners-associations")

	owners, err := remotesessions.ResourceOwnersAmong(ctx, fx.ti.conn, fx.organizationID, []uuid.UUID{fx.clientID, fx.siblingID}, fx.ownURL, true)
	require.NoError(t, err)
	require.Equal(t, map[uuid.UUID]bool{fx.clientID: true, fx.siblingID: false}, owners)

	foreign, err := remotesessions.ResourceOwnersAmong(ctx, fx.ti.conn, "org-not-"+fx.organizationID, []uuid.UUID{fx.clientID, fx.siblingID}, fx.ownURL, true)
	require.NoError(t, err)
	require.Equal(t, map[uuid.UUID]bool{fx.clientID: false, fx.siblingID: false}, foreign, "another organization's caller sees no associations")
}

func TestFallbackResourceForClient_IgnoresDeletedAssociatedServer(t *testing.T) {
	t.Parallel()

	ctx, fx := seedSharedIssuerFixture(t, "deleted-server")
	_, err := mcpserversrepo.New(fx.ti.conn).DeleteMCPServer(ctx, mcpserversrepo.DeleteMCPServerParams{ID: fx.ownServerID, ProjectID: fx.projectID})
	require.NoError(t, err)
	mgr := newFlaggedResolveManager(t, fx, true)

	resource, err := mgr.FallbackResourceForClient(ctx, fx.organizationID, fx.clientID)
	require.NoError(t, err)
	require.Empty(t, resource, "the client's only associated server is deleted")

	owners, err := remotesessions.ResourceOwnersAmong(ctx, fx.ti.conn, fx.organizationID, []uuid.UUID{fx.clientID, fx.siblingID}, fx.ownURL, true)
	require.NoError(t, err)
	require.Equal(t, map[uuid.UUID]bool{fx.clientID: false, fx.siblingID: false}, owners)
}

func TestGetRemoteSessionClientTenantOrganizationID(t *testing.T) {
	t.Parallel()

	ctx, fx := seedSharedIssuerFixture(t, "tenant-org")
	q := repo.New(fx.ti.conn)

	organizationClient, err := q.GetRemoteSessionClientTenantOrganizationID(ctx, fx.clientID)
	require.NoError(t, err)
	require.Equal(t, fx.organizationID, organizationClient)

	projectClientID, _ := seedActiveClient(t, ctx, fx.ti.conn, fx.projectID, fx.userIssuerID, "", "rsi-tenant-org-project")
	projectClient, err := q.GetRemoteSessionClientTenantOrganizationID(ctx, projectClientID)
	require.NoError(t, err)
	require.Equal(t, fx.organizationID, projectClient, "a project client belongs to its project's organization")

	_, err = projectsrepo.New(fx.ti.conn).DeleteProject(ctx, fx.projectID)
	require.NoError(t, err)
	deletedProjectClient, err := q.GetRemoteSessionClientTenantOrganizationID(ctx, projectClientID)
	require.NoError(t, err)
	require.Equal(t, fx.organizationID, deletedProjectClient, "a deleted project still names its organization")
}

// Typed offers remain authoritative during the association-derived rollout.
func TestResourceForClientAtUpstream_AssociationsPreserveOfferPrecedence(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		enforced bool
	}{
		{name: "enforced", enforced: true},
		{name: "not-enforced", enforced: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx, fx := seedSharedIssuerFixture(t, "association-offer-"+tc.name)
			const offeredURL = "https://offered.example.com/mcp"
			serverID := seedRemoteMCPServerForIssuer(t, ctx, fx.ti, fx.userIssuerID, "association-offered", offeredURL)
			offerRegistration(t, ctx, fx.ti.conn, fx.organizationID, fx.projectID, serverID, fx.clientID)
			if tc.enforced {
				enforceUpstreamAuth(t, ctx, fx.ti.conn, fx.organizationID)
			}
			mgr := newFlaggedResolveManager(t, fx, true)
			want := fx.ownURL
			if tc.enforced {
				want = offeredURL
			}
			resource, err := mgr.ResourceForClientAtUpstream(ctx, fx.organizationID, fx.clientID, []uuid.UUID{fx.siblingID}, want)
			require.NoError(t, err)
			require.Equal(t, want, resource)

			resource, err = mgr.FallbackResourceForClient(ctx, fx.organizationID, fx.clientID)
			require.NoError(t, err)
			require.Equal(t, want, resource)

			owners, err := remotesessions.ResourceOwnersAmong(ctx, fx.ti.conn, fx.organizationID, []uuid.UUID{fx.clientID, fx.siblingID}, want, true)
			require.NoError(t, err)
			require.Equal(t, map[uuid.UUID]bool{fx.clientID: true, fx.siblingID: false}, owners)
		})
	}
}
