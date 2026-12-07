package mcpmetadata_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/mcp_metadata"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/authztest"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/conv"
	mcpmetadata_repo "github.com/speakeasy-api/gram/server/internal/mcpmetadata/repo"
	"github.com/speakeasy-api/gram/server/internal/mcpservers"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/remotemcp/remotemcptest"
	remotemcp_repo "github.com/speakeasy-api/gram/server/internal/remotemcp/repo"
)

// rejectedOverrideURLs are installation override URLs that the save path
// refuses and the install page never redirects to.
var rejectedOverrideURLs = map[string]string{
	"http scheme":         "http://install.example.com/setup",
	"custom scheme":       "vscode://example.extension/install?server=x",
	"javascript scheme":   "javascript:alert(1)",
	"data scheme":         "data:text/html,hello",
	"scheme-relative":     "//install.example.com/setup",
	"relative path":       "/install",
	"no host":             "https:///install",
	"opaque https":        "https:install.example.com",
	"userinfo":            "https://user@install.example.com/setup",
	"userinfo with pass":  "https://user:pass@install.example.com/setup",
	"backslash authority": "https://install.example.com\\@other.example.com/",
	"bad path escape":     "https://install.example.com/%zz",
	"bad query escape":    "https://install.example.com/?q=%zz",
	"non-breaking space":  "https://install.example.com/setup\u00a0guide",
	"line separator":      "https://install.example.com/setup\u2028guide",
	"leading space":       " https://install.example.com/",
	"non-ascii host":      "https://bücher.example.com/",
	"port above range":    "https://install.example.com:65536/setup",
	"escaped host":        "https://install%2eexample.com/setup",
	"ipv4 out of range":   "https://192.0.2.999/setup",
	"ipv4 literal":        "https://192.0.2.1/setup",
	"bracketed name":      "https://[install.example.com]/setup",
	"ipv6 literal":        "https://[2001:db8::1]/setup",
	"single label host":   "https://localhost/setup",
	"empty label":         "https://install..example.com/setup",
	"dash label edge":     "https://-install.example.com/setup",
}

func seedRemoteServer(t *testing.T, ctx context.Context, ti *testInstance, visibility, slugPrefix string) (uuid.UUID, string) {
	t.Helper()

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	require.NotNil(t, authCtx.ProjectID)

	remoteServer := remotemcptest.SeedServer(t, ctx, ti.conn, remotemcp_repo.CreateServerParams{
		ProjectID:     *authCtx.ProjectID,
		TransportType: "streamable-http",
		Url:           "https://upstream.example.com/mcp",
	})
	issuer := createUserSessionIssuer(t, ctx, ti, *authCtx.ProjectID)
	endpointSlug := slugPrefix + uuid.NewString()[:8]
	server, _ := createMcpServerWithEndpoint(t, ctx, ti, mcpServerFixtureOptions{
		visibility:          visibility,
		endpointSlug:        endpointSlug,
		remoteMcpServerID:   uuid.NullUUID{UUID: remoteServer.ID, Valid: true},
		userSessionIssuerID: uuid.NullUUID{UUID: issuer.ID, Valid: true},
	})
	return server.ID, endpointSlug
}

func serveInstallPageAt(t *testing.T, reqCtx context.Context, ti *testInstance, requestURL, mcpSlug string) *httptest.ResponseRecorder {
	t.Helper()

	req := httptest.NewRequest("GET", requestURL, nil)
	rctx := chi.NewRouteContext()
	rctx.URLParams.Add("mcpSlug", mcpSlug)
	req = req.WithContext(context.WithValue(reqCtx, chi.RouteCtxKey, rctx))
	rr := httptest.NewRecorder()
	require.NoError(t, ti.service.ServeInstallPage(rr, req))
	return rr
}

func TestSetMcpMetadata_InstallationOverrideURL_RejectsUnsafeURLs(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestMCPMetadataService(t)
	serverID, endpointSlug := seedRemoteServer(t, ctx, ti, mcpservers.VisibilityPublic, "override-reject-")
	serverIDStr := serverID.String()

	for name, override := range rejectedOverrideURLs {
		_, err := ti.service.SetMcpMetadata(ctx, &gen.SetMcpMetadataPayload{
			McpServerID:             &serverIDStr,
			InstallationOverrideURL: &override,
		})
		var shareable *oops.ShareableError
		require.ErrorAs(t, err, &shareable, name)
		require.Equal(t, oops.CodeBadRequest, shareable.Code, name)
	}

	rr := serveInstallPageAt(t, ctx, ti, "/mcp/"+endpointSlug+"/install", endpointSlug)
	require.Equal(t, http.StatusOK, rr.Code)
	require.Empty(t, rr.Header().Get("Location"))
}

func TestSetMcpMetadata_InstallationOverrideURL_AcceptsHTTPSAndEmpty(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestMCPMetadataService(t)
	serverID, _ := seedRemoteServer(t, ctx, ti, mcpservers.VisibilityPublic, "override-accept-")
	serverIDStr := serverID.String()

	for _, override := range []string{"https://install.example.com/setup?ref=docs#top", "HTTPS://Install.Example.com", "https://install.example.com:8443/setup%20guide", ""} {
		_, err := ti.service.SetMcpMetadata(ctx, &gen.SetMcpMetadataPayload{
			McpServerID:             &serverIDStr,
			InstallationOverrideURL: &override,
		})
		require.NoError(t, err, override)
	}
}

// A stored override that fails the check renders the default install page.
func TestServeInstallPage_StoredUnsafeOverrideRendersDefaultPage(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestMCPMetadataService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)

	for name, override := range rejectedOverrideURLs {
		serverID, endpointSlug := seedRemoteServer(t, ctx, ti, mcpservers.VisibilityPublic, "override-stored-")
		_, err := mcpmetadata_repo.New(ti.conn).UpsertMetadataByMcpServerID(ctx, mcpmetadata_repo.UpsertMetadataByMcpServerIDParams{
			McpServerID:               serverID,
			ProjectID:                 *authCtx.ProjectID,
			ExternalDocumentationUrl:  pgtype.Text{String: "", Valid: false},
			ExternalDocumentationText: pgtype.Text{String: "", Valid: false},
			LogoID:                    uuid.NullUUID{UUID: uuid.Nil, Valid: false},
			Instructions:              pgtype.Text{String: "", Valid: false},
			DefaultEnvironmentID:      uuid.NullUUID{UUID: uuid.Nil, Valid: false},
			InstallationOverrideUrl:   conv.ToPGText(override),
		})
		require.NoError(t, err, name)

		rr := serveInstallPageAt(t, ctx, ti, "/mcp/"+endpointSlug+"/install?x=1", endpointSlug)
		require.Equal(t, http.StatusOK, rr.Code, name)
		require.Empty(t, rr.Header().Get("Location"), name)
	}
}

// The redirect goes to the stored URL exactly; the visitor's query string is
// not appended.
func TestServeInstallPage_OverrideRedirectDropsVisitorQuery(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestMCPMetadataService(t)
	serverID, endpointSlug := seedRemoteServer(t, ctx, ti, mcpservers.VisibilityPublic, "override-query-")
	serverIDStr := serverID.String()

	override := "https://install.example.com/setup?configured=1#top"
	_, err := ti.service.SetMcpMetadata(ctx, &gen.SetMcpMetadataPayload{
		McpServerID:             &serverIDStr,
		InstallationOverrideURL: &override,
	})
	require.NoError(t, err)

	rr := serveInstallPageAt(t, ctx, ti, "/mcp/"+endpointSlug+"/install?next=vscode%3A%2F%2Fx&configured=2", endpointSlug)
	require.Equal(t, http.StatusFound, rr.Code)
	require.Equal(t, override, rr.Header().Get("Location"))

	emptyFragment := "https://install.example.com/setup#"
	_, err = ti.service.SetMcpMetadata(ctx, &gen.SetMcpMetadataPayload{
		McpServerID:             &serverIDStr,
		InstallationOverrideURL: &emptyFragment,
	})
	require.NoError(t, err)
	rr = serveInstallPageAt(t, ctx, ti, "/mcp/"+endpointSlug+"/install", endpointSlug)
	require.Equal(t, http.StatusFound, rr.Code)
	require.Equal(t, emptyFragment, rr.Header().Get("Location"))
}

func TestServeInstallPage_PrivateServerRequiresServerReadGrant(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestMCPMetadataService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	require.NotNil(t, authCtx.ProjectID)
	require.NotNil(t, authCtx.SessionID)

	remoteServer := remotemcptest.SeedServer(t, ctx, ti.conn, remotemcp_repo.CreateServerParams{
		ProjectID:     *authCtx.ProjectID,
		TransportType: "streamable-http",
		Url:           "https://upstream.example.com/mcp",
	})
	issuer := createUserSessionIssuer(t, ctx, ti, *authCtx.ProjectID)
	endpointSlug := "private-read-gate-" + uuid.NewString()[:8]
	server, _ := createMcpServerWithEndpoint(t, ctx, ti, mcpServerFixtureOptions{
		name:                "Private Read Gate",
		visibility:          mcpservers.VisibilityPrivate,
		endpointSlug:        endpointSlug,
		remoteMcpServerID:   uuid.NullUUID{UUID: remoteServer.ID, Valid: true},
		userSessionIssuerID: uuid.NullUUID{UUID: issuer.ID, Valid: true},
	})
	requestURL := "/mcp/" + endpointSlug + "/install"

	sessionCtx := contextvalues.SetAuthContext(context.Background(), authCtx)

	noGrants := serveInstallPageAt(t, authztest.WithExactGrants(t, sessionCtx), ti, requestURL, endpointSlug)
	require.Equal(t, http.StatusNotFound, noGrants.Code)
	require.Contains(t, noGrants.Body.String(), "Server Not Found")
	require.NotContains(t, noGrants.Body.String(), "Private Read Gate")

	projectRead := authz.NewGrant(authz.ScopeProjectRead, authCtx.ProjectID.String())
	serverRead := authz.NewGrant(authz.ScopeMCPRead, server.ID.String())

	otherServer := serveInstallPageAt(t, authztest.WithExactGrants(t, sessionCtx, projectRead, authz.NewGrant(authz.ScopeMCPRead, uuid.NewString())), ti, requestURL, endpointSlug)
	require.Equal(t, http.StatusNotFound, otherServer.Code)

	serverOnly := serveInstallPageAt(t, authztest.WithExactGrants(t, sessionCtx, serverRead), ti, requestURL, endpointSlug)
	require.Equal(t, http.StatusNotFound, serverOnly.Code)

	projectOnly := serveInstallPageAt(t, authztest.WithExactGrants(t, sessionCtx, projectRead), ti, requestURL, endpointSlug)
	require.Equal(t, http.StatusNotFound, projectOnly.Code)

	withGrant := serveInstallPageAt(t, authztest.WithExactGrants(t, sessionCtx, projectRead, serverRead), ti, requestURL, endpointSlug)
	require.Equal(t, http.StatusOK, withGrant.Code)
	require.Contains(t, withGrant.Body.String(), "Private Read Gate")
}

func TestServeInstallPage_PrivateToolsetBackedServerReadGrantNamesToolset(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestMCPMetadataService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)

	toolset := createServedToolset(t, ctx, ti, servedToolsetOptions{
		name: "Read Gate Toolset", slug: "read-gate-ts-" + uuid.NewString()[:8], mcpSlug: "read-gate-mcp-" + uuid.NewString()[:8], description: "Private toolset behind a read grant",
	})
	endpointSlug := "read-gate-endpoint-" + uuid.NewString()[:8]
	createMcpServerWithEndpoint(t, ctx, ti, mcpServerFixtureOptions{
		name:         "Read Gate Bridged Server",
		visibility:   mcpservers.VisibilityPrivate,
		endpointSlug: endpointSlug,
		toolsetID:    uuid.NullUUID{UUID: toolset.ID, Valid: true},
	})
	requestURL := "/mcp/" + endpointSlug + "/install"
	sessionCtx := contextvalues.SetAuthContext(context.Background(), authCtx)

	denied := serveInstallPageAt(t, authztest.WithExactGrants(t, sessionCtx), ti, requestURL, endpointSlug)
	require.Equal(t, http.StatusNotFound, denied.Code)

	allowed := serveInstallPageAt(t, authztest.WithExactGrants(t, sessionCtx, authz.NewGrant(authz.ScopeProjectRead, authCtx.ProjectID.String()), authz.NewGrant(authz.ScopeMCPRead, toolset.ID.String())), ti, requestURL, endpointSlug)
	require.Equal(t, http.StatusOK, allowed.Code)
}

func TestServeInstallPage_GatewayRequiresProjectAndGatewayRead(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestMCPMetadataService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	require.NotNil(t, authCtx.ProjectID)

	mcpSlug := "meta-read-gate-" + uuid.NewString()[:8]
	meta := seedMetaBackedEndpoint(t, ctx, ti, mcpSlug, metaEndpointFixtureOptions{
		visibility:          "",
		userSessionIssuerID: uuid.NullUUID{UUID: uuid.Nil, Valid: false},
	})
	sessionCtx := contextvalues.SetAuthContext(context.Background(), authCtx)
	projectRead := authz.NewGrant(authz.ScopeProjectRead, authCtx.ProjectID.String())
	gatewayRead := authz.NewGrant(authz.ScopeMCPRead, meta.ID.String())

	denied := serveMetaInstallPage(t, authztest.WithExactGrants(t, sessionCtx), ti, mcpSlug)
	require.Equal(t, http.StatusNotFound, denied.Code)
	require.Contains(t, denied.Body.String(), "Server Not Found")

	mcpOnly := serveMetaInstallPage(t, authztest.WithExactGrants(t, sessionCtx, gatewayRead), ti, mcpSlug)
	require.Equal(t, http.StatusNotFound, mcpOnly.Code)

	otherGateway := serveMetaInstallPage(t, authztest.WithExactGrants(t, sessionCtx, projectRead, authz.NewGrant(authz.ScopeMCPRead, uuid.NewString())), ti, mcpSlug)
	require.Equal(t, http.StatusNotFound, otherGateway.Code)

	blocked := serveMetaInstallPage(t, authztest.WithExactGrants(t, sessionCtx, projectRead, authz.NewGrant(authz.ScopeMCPRead, authz.WildcardResource), authz.NewGrant(authz.ScopeMCPBlockedRead, meta.ID.String())), ti, mcpSlug)
	require.Equal(t, http.StatusNotFound, blocked.Code)

	allowed := serveMetaInstallPage(t, authztest.WithExactGrants(t, sessionCtx, projectRead, gatewayRead), ti, mcpSlug)
	require.Equal(t, http.StatusOK, allowed.Code)
}
