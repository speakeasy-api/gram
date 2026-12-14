package toolsets_test

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/toolsets"
	"github.com/speakeasy-api/gram/server/gen/types"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/mcpservers"
	mcpserversrepo "github.com/speakeasy-api/gram/server/internal/mcpservers/repo"
	"github.com/speakeasy-api/gram/server/internal/oops"
	pluginsrepo "github.com/speakeasy-api/gram/server/internal/plugins/repo"
	"github.com/speakeasy-api/gram/server/internal/testenv/testrepo"
	usersessionsrepo "github.com/speakeasy-api/gram/server/internal/usersessions/repo"
)

const publicationRequestedTopic = "gram.plugins.v1.PublicationRequested"

// newPublishingToolsetsService returns a toolsets service that records durable
// plugin publication requests, for a project whose first toolset is MCP-enabled
// and carried by the Default plugin.
func newPublishingToolsetsService(t *testing.T, connected bool) (context.Context, *testInstance, *types.Toolset) {
	t.Helper()

	ctx, ti := newTestToolsetsService(t)
	ti.service.WithPublicationRequests(true)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)

	carried, err := ti.service.CreateToolset(ctx, &gen.CreateToolsetPayload{
		Name:         "Carried toolset",
		ToolUrns:     []string{},
		ResourceUrns: []string{},
	})
	require.NoError(t, err)
	require.NotNil(t, carried.McpEnabled)
	require.True(t, *carried.McpEnabled, "the first toolset in an organization is enabled and joins the Default plugin")

	if connected {
		_, err = pluginsrepo.New(ti.conn).UpsertGitHubConnection(ctx, pluginsrepo.UpsertGitHubConnectionParams{
			ProjectID:                *authCtx.ProjectID,
			InstallationID:           1,
			RepoOwner:                "marketplace-owner",
			RepoName:                 "marketplace-repo",
			PublishedMcpFingerprints: nil,
			PublishedHooksVersion:    pgtype.Text{},
			PublishedHooksConfig:     nil,
		})
		require.NoError(t, err)
	}
	return ctx, ti, carried
}

func publicationRequests(t *testing.T, ctx context.Context, ti *testInstance) int64 {
	t.Helper()

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	count, err := testrepo.New(ti.conn).CountPublishOutboxRowsByTopic(ctx, testrepo.CountPublishOutboxRowsByTopicParams{
		OrganizationID: authCtx.ActiveOrganizationID,
		Topic:          publicationRequestedTopic,
	})
	require.NoError(t, err)
	return count
}

func TestDeleteToolsetRequestsPublicationForCarriedToolset(t *testing.T) {
	t.Parallel()

	ctx, ti, carried := newPublishingToolsetsService(t, true)

	require.NoError(t, ti.service.DeleteToolset(ctx, &gen.DeleteToolsetPayload{Slug: carried.Slug}))

	require.Equal(t, int64(1), publicationRequests(t, ctx, ti))
}

func TestHostedToolsetMutations_SupportSessionMarketplaceAttachments(t *testing.T) {
	t.Parallel()
	for _, connected := range []bool{true, false} {
		name := "disconnected"
		if connected {
			name = "connected"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx, ti, carried := newPublishingToolsetsService(t, connected)
			authCtx, ok := contextvalues.GetAuthContext(ctx)
			require.True(t, ok)
			support := *authCtx
			support.IsAdmin = true
			support.SupportOrganizationID = authCtx.ActiveOrganizationID
			supportCtx := contextvalues.WithValidatedSupportSession(ctx, &support)
			before := publicationRequests(t, ctx, ti)

			updated, err := ti.service.UpdateToolset(supportCtx, &gen.UpdateToolsetPayload{Slug: carried.Slug, Name: new("New toolset name")})
			if connected {
				var refusal *oops.ShareableError
				require.ErrorAs(t, err, &refusal)
				require.Equal(t, oops.CodeForbidden, refusal.Code)
			} else {
				require.NoError(t, err)
				require.Equal(t, "New toolset name", updated.Name)
			}

			server, err := ti.service.UpdateHostedServer(supportCtx, mcpservers.HostedServerUpdate{ToolsetID: uuid.MustParse(carried.ID), Visibility: "disabled"})
			if connected {
				var refusal *oops.ShareableError
				require.ErrorAs(t, err, &refusal)
				require.Equal(t, oops.CodeForbidden, refusal.Code)
			} else {
				require.NoError(t, err)
				require.Equal(t, "disabled", server.Visibility)
			}
			require.Equal(t, before, publicationRequests(t, ctx, ti))
		})
	}
}

func TestDeleteToolset_SupportSessionMarketplaceAttachments(t *testing.T) {
	t.Parallel()
	ctx, ti, carried := newPublishingToolsetsService(t, true)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	supportAuth := *authCtx
	supportAuth.IsAdmin = true
	supportAuth.SupportOrganizationID = authCtx.ActiveOrganizationID
	supportCtx := contextvalues.WithValidatedSupportSession(ctx, &supportAuth)

	err := ti.service.DeleteToolset(supportCtx, &gen.DeleteToolsetPayload{Slug: carried.Slug})
	var refusal *oops.ShareableError
	require.ErrorAs(t, err, &refusal)
	require.Equal(t, oops.CodeForbidden, refusal.Code)
	require.Zero(t, publicationRequests(t, ctx, ti))

	// A normal deletion still detaches the wrapper and publishes. The request
	// also proves the refused attempt left the toolset and attachment live.
	require.NoError(t, ti.service.DeleteToolset(ctx, &gen.DeleteToolsetPayload{Slug: carried.Slug}))
	require.Equal(t, int64(1), publicationRequests(t, ctx, ti))
}

func TestDeleteToolsetRequestsPublicationForWrapperBackedToolset(t *testing.T) {
	t.Parallel()

	ctx, ti, carried := newPublishingToolsetsService(t, true)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	toolsetID := uuid.MustParse(carried.ID)
	plugins := pluginsrepo.New(ti.conn)
	defaultPlugin, err := plugins.GetDefaultPlugin(ctx, pluginsrepo.GetDefaultPluginParams{OrganizationID: authCtx.ActiveOrganizationID, ProjectID: *authCtx.ProjectID})
	require.NoError(t, err)
	// Replace the direct attachment with one through the toolset's hosted
	// wrapper, which deleting the toolset removes in the same transaction. The
	// wrapper is publishable: enabled, public-only, with a platform endpoint.
	require.NoError(t, plugins.SoftDeletePluginServers(ctx, defaultPlugin.ID))
	servers := mcpserversrepo.New(ti.conn)
	_, err = servers.GetMCPServerByIDAndProjectID(ctx, mcpserversrepo.GetMCPServerByIDAndProjectIDParams{ID: toolsetID, ProjectID: *authCtx.ProjectID})
	require.NoError(t, err, "creation materializes the hosted wrapper and its platform endpoint")
	_, err = plugins.AddPluginServer(ctx, pluginsrepo.AddPluginServerParams{
		PluginID: defaultPlugin.ID, McpServerID: uuid.NullUUID{UUID: toolsetID, Valid: true},
		DisplayName: "Wrapped toolset", Policy: "required", SortOrder: 0,
	})
	require.NoError(t, err)
	carriedRows, err := plugins.ListPluginsWithMcpServersForProject(ctx, pluginsrepo.ListPluginsWithMcpServersForProjectParams{ProjectID: *authCtx.ProjectID, PluginIds: nil})
	require.NoError(t, err)
	require.Len(t, carriedRows, 1, "package generation renders the wrapper-backed server")

	require.NoError(t, ti.service.DeleteToolset(ctx, &gen.DeleteToolsetPayload{Slug: carried.Slug}))

	require.Equal(t, int64(1), publicationRequests(t, ctx, ti), "deleting the wrapper must not hide the plugin it reached")
}

func TestDeleteToolsetSkipsToolsetOutsidePackages(t *testing.T) {
	t.Parallel()

	ctx, ti, _ := newPublishingToolsetsService(t, true)
	created, err := ti.service.CreateToolset(ctx, &gen.CreateToolsetPayload{
		Name:         "Disabled toolset",
		ToolUrns:     []string{},
		ResourceUrns: []string{},
	})
	require.NoError(t, err)
	disabled := setHostedVisibility(t, ctx, ti, created, "disabled")
	require.NotNil(t, disabled.McpEnabled)
	require.False(t, *disabled.McpEnabled)
	before := publicationRequests(t, ctx, ti)

	require.NoError(t, ti.service.DeleteToolset(ctx, &gen.DeleteToolsetPayload{Slug: disabled.Slug}))

	require.Equal(t, before, publicationRequests(t, ctx, ti), "a toolset that is not an MCP server is in no package")
}

func TestDeleteToolsetSkipsProjectWithoutMarketplace(t *testing.T) {
	t.Parallel()

	ctx, ti, carried := newPublishingToolsetsService(t, false)

	require.NoError(t, ti.service.DeleteToolset(ctx, &gen.DeleteToolsetPayload{Slug: carried.Slug}))

	require.Zero(t, publicationRequests(t, ctx, ti))
}

func TestHostedServerIssuerRequestsPublicationWhenOAuthChanges(t *testing.T) {
	t.Parallel()

	ctx, ti, carried := newPublishingToolsetsService(t, true)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	newIssuer := func(slug string) uuid.UUID {
		issuer, err := usersessionsrepo.New(ti.conn).CreateOrganizationUserSessionIssuer(ctx, usersessionsrepo.CreateOrganizationUserSessionIssuerParams{
			OrganizationID:               pgtype.Text{String: authCtx.ActiveOrganizationID, Valid: true},
			Slug:                         slug,
			AuthnChallengeMode:           "interactive",
			SessionDuration:              pgtype.Interval{Microseconds: 14 * 24 * 60 * 60 * 1_000_000, Valid: true},
			TrustedRemoteSessionIssuerID: uuid.NullUUID{UUID: uuid.Nil, Valid: false},
		})
		require.NoError(t, err)
		return issuer.ID
	}
	first, second := newIssuer("publication-first"), newIssuer("publication-second")

	link := func(issuerID uuid.UUID) {
		_, err := ti.service.UpdateHostedServer(ctx, hostedUpdate(carried, "private", func(u *mcpservers.HostedServerUpdate) {
			u.UserSessionIssuerID = uuid.NullUUID{UUID: issuerID, Valid: true}
		}))
		require.NoError(t, err)
	}
	link(first)
	require.Equal(t, int64(1), publicationRequests(t, ctx, ti), "linking an issuer turns the package entry into an OAuth server")
	link(second)
	require.Equal(t, int64(1), publicationRequests(t, ctx, ti), "swapping issuers keeps the entry an OAuth server")
}
