package plugins_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"
	goahttp "goa.design/goa/v3/http"

	httpgen "github.com/speakeasy-api/gram/server/gen/http/plugins/server"
	gen "github.com/speakeasy-api/gram/server/gen/plugins"
	"github.com/speakeasy-api/gram/server/internal/authztest"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/feature"
	mcpendpointsrepo "github.com/speakeasy-api/gram/server/internal/mcpendpoints/repo"
	"github.com/speakeasy-api/gram/server/internal/mcpservers"
	metamcprepo "github.com/speakeasy-api/gram/server/internal/metamcp/repo"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/plugins"
	"github.com/speakeasy-api/gram/server/internal/shadowmcp/admission"
	"github.com/speakeasy-api/gram/server/internal/testenv/testrepo"
	usersessionsrepo "github.com/speakeasy-api/gram/server/internal/usersessions/repo"
)

const testPrivateDNS = "tail.example"

// Address fragments a plugin read or a refusal must never carry: the
// unproxied fixture's vendor URL and host, the private DNS name, the
// platform host and any MCP path.
var forbiddenAddressParts = []string{"https://vendor.example.com/mcp", "vendor.example.com", testPrivateDNS, "app.getgram.ai", "/mcp"}

func TestPluginReadsReportServerWithNoUsableAddress(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name         string
		unproxied    bool
		ingress      bool
		dropEndpoint bool
		mode         string
		wantIssue    string
		wantMessage  string
	}{
		{name: "private-only without a private network", mode: "private_only", wantIssue: "private_network_not_set_up", wantMessage: `Plugin packages can't include server "Bad API" in plugin "Mixed addresses": it is private-only, but the organization's private network is not set up.`},
		{name: "private-only without a private endpoint", ingress: true, dropEndpoint: true, mode: "private_only", wantIssue: "no_private_endpoint", wantMessage: `Plugin packages can't include server "Bad API" in plugin "Mixed addresses": it is private-only and has no private address.`},
		{name: "no public endpoint", dropEndpoint: true, mode: "public_only", wantIssue: "no_public_endpoint", wantMessage: `Plugin packages can't include server "Bad API" in plugin "Mixed addresses": it has no public address.`},
		{name: "unproxied set to private-only", unproxied: true, mode: "private_only", wantIssue: "unproxied_requires_public_only", wantMessage: `Plugin packages can't include server "Bad API" in plugin "Mixed addresses": it connects straight to its vendor, so its network access must be Public only.`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			mock := &mockGitHubPublisher{}
			ctx, ti := newTestPluginsServiceWithGitHub(t, mock)
			ac, ok := contextvalues.GetAuthContext(ctx)
			require.True(t, ok)

			plugin, err := ti.service.CreatePlugin(ctx, &gen.CreatePluginPayload{Name: "Mixed addresses"})
			require.NoError(t, err)
			good := createTestMcpServer(t, ctx, ti.conn, "Good API", mcpservers.VisibilityPublic)
			bad := createTestMcpServer(t, ctx, ti.conn, "Bad API", mcpservers.VisibilityPublic)
			if tc.unproxied {
				bad = createTestUnproxiedMcpServer(t, ctx, ti.conn, "Bad API", mcpservers.VisibilityPublic)
			}
			goodMember, err := ti.service.AddPluginServer(ctx, &gen.AddPluginServerPayload{PluginID: plugin.ID, McpServerID: conv.PtrEmpty(good.idStr), Policy: "required"})
			require.NoError(t, err)
			badMember, err := ti.service.AddPluginServer(ctx, &gen.AddPluginServerPayload{PluginID: plugin.ID, McpServerID: conv.PtrEmpty(bad.idStr), Policy: "optional"})
			require.NoError(t, err)
			if tc.ingress {
				require.NoError(t, testrepo.New(ti.conn).InsertNetworkIngressFixture(ctx, testrepo.InsertNetworkIngressFixtureParams{
					ID: uuid.New(), OrganizationID: ac.ActiveOrganizationID, DnsName: pgtype.Text{String: testPrivateDNS, Valid: true},
				}))
			}
			if tc.dropEndpoint {
				deleteServerEndpoints(t, ctx, ti, *ac.ProjectID, bad.id)
			}
			rows, err := testrepo.New(ti.conn).SetMCPServerNetworkAccessModeFixture(ctx, testrepo.SetMCPServerNetworkAccessModeFixtureParams{
				NetworkAccessMode: pgtype.Text{String: tc.mode, Valid: true}, ID: bad.id, ProjectID: *ac.ProjectID,
			})
			require.NoError(t, err)
			require.EqualValues(t, 1, rows)

			list, err := ti.service.ListPlugins(ctx, &gen.ListPluginsPayload{})
			require.NoError(t, err)
			listed := findListedPlugin(t, list, plugin.ID)
			require.False(t, listed.AgentPluginsV1Compatible)
			requireAddressIssues(t, listed, goodMember.ID, badMember.ID, tc.wantIssue)
			requireNoAddressInJSON(t, httpgen.NewListPluginsResponseBody(list), good.endpointSlug, bad.endpointSlug)

			got, err := ti.service.GetPlugin(ctx, &gen.GetPluginPayload{ID: plugin.ID})
			require.NoError(t, err)
			requireAddressIssues(t, got, goodMember.ID, badMember.ID, tc.wantIssue)
			requireNoAddressInJSON(t, httpgen.NewGetPluginResponseBody(got), good.endpointSlug, bad.endpointSlug)

			_, err = ti.service.PublishPlugins(ctx, &gen.PublishPluginsPayload{})
			requireUnpublishable(t, err, tc.wantMessage)
			require.Nil(t, mock.lastPushedFiles)

			_, _, err = ti.service.DownloadPluginPackage(ctx, &gen.DownloadPluginPackagePayload{PluginID: plugin.ID, Platform: "claude"})
			requireUnpublishable(t, err, tc.wantMessage)
		})
	}
}

func TestPluginReadsReportGatewayWithNoUsableAddress(t *testing.T) {
	t.Parallel()
	features := &feature.InMemory{}
	mock := &mockGitHubPublisher{}
	ctx, ti := newTestPluginsServiceWithGitHubAndFeatures(t, mock, features)
	ac, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	features.SetFlag(feature.FlagGatewayPluginMembership, ac.ActiveOrganizationID, true)
	ti.service.WithDistributionAdmission(admission.NewGuard())

	plugin, err := ti.service.CreatePlugin(ctx, &gen.CreatePluginPayload{Name: "Gateway addresses"})
	require.NoError(t, err)
	good := createTestMcpServer(t, ctx, ti.conn, "Good API", mcpservers.VisibilityPublic)
	goodMember, err := ti.service.AddPluginServer(ctx, &gen.AddPluginServerPayload{PluginID: plugin.ID, McpServerID: conv.PtrEmpty(good.idStr), Policy: "required"})
	require.NoError(t, err)

	issuer, err := usersessionsrepo.New(ti.conn).CreateUserSessionIssuer(ctx, usersessionsrepo.CreateUserSessionIssuerParams{
		ProjectID: *ac.ProjectID, OrganizationID: conv.ToPGText(ac.ActiveOrganizationID), Slug: "gateway-address-issuer",
		AuthnChallengeMode: "interactive", SessionDuration: pgtype.Interval{Microseconds: time.Hour.Microseconds(), Valid: true},
	})
	require.NoError(t, err)
	gateway, err := metamcprepo.New(ti.conn).CreateMetaMCPServer(ctx, metamcprepo.CreateMetaMCPServerParams{
		OrganizationID: ac.ActiveOrganizationID, ProjectID: *ac.ProjectID, Name: "Gateway", Visibility: "private",
		UserSessionIssuerID: uuid.NullUUID{UUID: issuer.ID, Valid: true}, NetworkAccessMode: pgtype.Text{},
	})
	require.NoError(t, err)
	endpoint, err := mcpendpointsrepo.New(ti.conn).CreateMCPEndpoint(ctx, mcpendpointsrepo.CreateMCPEndpointParams{
		ProjectID: *ac.ProjectID, MetaMcpServerID: uuid.NullUUID{UUID: gateway.ID, Valid: true}, Slug: "gateway-address-test",
	})
	require.NoError(t, err)
	gatewayMember, err := ti.service.AddPluginServer(ctx, &gen.AddPluginServerPayload{
		PluginID: plugin.ID, MetaMcpServerID: conv.PtrEmpty(gateway.ID.String()), Policy: "optional",
	})
	require.NoError(t, err)
	_, err = mcpendpointsrepo.New(ti.conn).DeleteMCPEndpoint(ctx, mcpendpointsrepo.DeleteMCPEndpointParams{ID: endpoint.ID, ProjectID: *ac.ProjectID})
	require.NoError(t, err)

	list, err := ti.service.ListPlugins(ctx, &gen.ListPluginsPayload{})
	require.NoError(t, err)
	listed := findListedPlugin(t, list, plugin.ID)
	require.False(t, listed.AgentPluginsV1Compatible)
	requireAddressIssues(t, listed, goodMember.ID, gatewayMember.ID, "no_public_endpoint")
	requireNoAddressInJSON(t, httpgen.NewListPluginsResponseBody(list), good.endpointSlug, endpoint.Slug)

	_, err = ti.service.PublishPlugins(ctx, &gen.PublishPluginsPayload{})
	requireUnpublishable(t, err, `Plugin packages can't include server "Gateway" in plugin "Gateway addresses": it has no public address.`)
	require.Nil(t, mock.lastPushedFiles)
}

func TestUnaddressablePackageRefusalsOverHTTP(t *testing.T) {
	t.Parallel()
	mock := &mockGitHubPublisher{}
	ctx, ti := newTestPluginsServiceWithGitHub(t, mock)
	ac, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	plugin, err := ti.service.CreatePlugin(ctx, &gen.CreatePluginPayload{Name: "HTTP refusal"})
	require.NoError(t, err)
	bad := createTestMcpServer(t, ctx, ti.conn, "Bad API", mcpservers.VisibilityPublic)
	_, err = ti.service.AddPluginServer(ctx, &gen.AddPluginServerPayload{PluginID: plugin.ID, McpServerID: conv.PtrEmpty(bad.idStr), Policy: "required"})
	require.NoError(t, err)
	_, err = testrepo.New(ti.conn).SetMCPServerNetworkAccessModeFixture(ctx, testrepo.SetMCPServerNetworkAccessModeFixtureParams{
		NetworkAccessMode: pgtype.Text{String: "private_only", Valid: true}, ID: bad.id, ProjectID: *ac.ProjectID,
	})
	require.NoError(t, err)

	mux := goahttp.NewMuxer()
	plugins.Attach(mux, ti.service)
	for _, tc := range []struct {
		name, method, path, body string
	}{
		{name: "publish", method: http.MethodPost, path: "/rpc/plugins.publishPlugins", body: `{}`},
		{name: "download", method: http.MethodGet, path: "/rpc/plugins.downloadPluginPackage?platform=claude&plugin_id=" + plugin.ID},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body)).WithContext(authztest.WithAdminGrants(ctx))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Gram-Session", *ac.SessionID)
			req.Header.Set("Gram-Project", *ac.ProjectSlug)
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, req)
			require.Equal(t, http.StatusPreconditionFailed, rec.Code, rec.Body.String())
			var body struct {
				Name    string `json:"name"`
				Message string `json:"message"`
			}
			require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
			require.Equal(t, "failed_precondition", body.Name)
			require.Contains(t, body.Message, `server "Bad API" in plugin "HTTP refusal"`)
			for _, part := range forbiddenAddressParts {
				require.NotContains(t, rec.Body.String(), part)
			}
		})
	}
}

func TestMarketplaceSettingsRepublishRefusalOverHTTP(t *testing.T) {
	t.Parallel()
	mock := &mockGitHubPublisher{}
	ctx, ti := newTestPluginsServiceWithGitHub(t, mock)
	ac, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	plugin, err := ti.service.CreatePlugin(ctx, &gen.CreatePluginPayload{Name: "Settings refusal"})
	require.NoError(t, err)
	bad := createTestMcpServer(t, ctx, ti.conn, "Bad API", mcpservers.VisibilityPublic)
	_, err = ti.service.AddPluginServer(ctx, &gen.AddPluginServerPayload{PluginID: plugin.ID, McpServerID: conv.PtrEmpty(bad.idStr), Policy: "required"})
	require.NoError(t, err)
	_, err = ti.service.PublishPlugins(ctx, &gen.PublishPluginsPayload{})
	require.NoError(t, err)
	_, err = testrepo.New(ti.conn).SetMCPServerNetworkAccessModeFixture(ctx, testrepo.SetMCPServerNetworkAccessModeFixtureParams{
		NetworkAccessMode: pgtype.Text{String: "private_only", Valid: true}, ID: bad.id, ProjectID: *ac.ProjectID,
	})
	require.NoError(t, err)

	mux := goahttp.NewMuxer()
	plugins.Attach(mux, ti.service)
	req := httptest.NewRequest(http.MethodPost, "/rpc/plugins.updateMarketplaceSettings", strings.NewReader(`{"marketplace_name":"renamed-market"}`)).WithContext(authztest.WithAdminGrants(ctx))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Gram-Session", *ac.SessionID)
	req.Header.Set("Gram-Project", *ac.ProjectSlug)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	require.Equal(t, http.StatusPreconditionFailed, rec.Code, rec.Body.String())
	var body struct {
		Name    string `json:"name"`
		Message string `json:"message"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	require.Equal(t, "failed_precondition", body.Name)
	require.Contains(t, body.Message, `server "Bad API" in plugin "Settings refusal"`)

	settings, err := ti.service.GetMarketplaceSettings(ctx, &gen.GetMarketplaceSettingsPayload{})
	require.NoError(t, err)
	require.NotNil(t, settings.MarketplaceName)
	require.Equal(t, "renamed-market", *settings.MarketplaceName)
}

func deleteServerEndpoints(t *testing.T, ctx context.Context, ti *testInstance, projectID, serverID uuid.UUID) {
	t.Helper()
	endpoints, err := mcpendpointsrepo.New(ti.conn).ListMCPEndpointsByMCPServerID(ctx, mcpendpointsrepo.ListMCPEndpointsByMCPServerIDParams{
		ProjectID: projectID, McpServerID: serverID,
	})
	require.NoError(t, err)
	require.NotEmpty(t, endpoints)
	for _, e := range endpoints {
		_, err = mcpendpointsrepo.New(ti.conn).DeleteMCPEndpoint(ctx, mcpendpointsrepo.DeleteMCPEndpointParams{ID: e.ID, ProjectID: projectID})
		require.NoError(t, err)
	}
}

func findListedPlugin(t *testing.T, list *gen.ListPluginsResult, pluginID string) *gen.Plugin {
	t.Helper()
	for _, p := range list.Plugins {
		if p.ID == pluginID {
			return p
		}
	}
	require.FailNow(t, "plugin not listed", pluginID)
	return nil
}

func requireAddressIssues(t *testing.T, plugin *gen.Plugin, goodMemberID, badMemberID, wantIssue string) {
	t.Helper()
	require.Len(t, plugin.Servers, 2)
	byID := make(map[string]*gen.PluginServer, len(plugin.Servers))
	for _, srv := range plugin.Servers {
		byID[srv.ID] = srv
	}
	require.Contains(t, byID, goodMemberID)
	require.Nil(t, byID[goodMemberID].AddressIssue)
	require.Contains(t, byID, badMemberID)
	require.NotNil(t, byID[badMemberID].AddressIssue)
	require.Equal(t, wantIssue, *byID[badMemberID].AddressIssue)
}

func requireNoAddressInJSON(t *testing.T, body any, endpointSlugs ...string) {
	t.Helper()
	raw, err := json.Marshal(body)
	require.NoError(t, err)
	for _, part := range forbiddenAddressParts {
		require.NotContains(t, string(raw), part)
	}
	for _, slug := range endpointSlugs {
		if slug != "" {
			require.NotContains(t, string(raw), slug)
		}
	}
}

func requireUnpublishable(t *testing.T, err error, wantMessage string) {
	t.Helper()
	var shareable *oops.ShareableError
	require.ErrorAs(t, err, &shareable)
	require.Equal(t, oops.CodeFailedPrecondition, shareable.Code)
	require.Equal(t, wantMessage, shareable.Error())
	for _, part := range forbiddenAddressParts {
		require.NotContains(t, shareable.Error(), part)
	}
}
