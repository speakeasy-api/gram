package mcpmetadata_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/mcp_metadata"
	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/auth/sessions"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/authztest"
	"github.com/speakeasy-api/gram/server/internal/billing"
	"github.com/speakeasy-api/gram/server/internal/cache"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/customdomains"
	customdomains_repo "github.com/speakeasy-api/gram/server/internal/customdomains/repo"
	"github.com/speakeasy-api/gram/server/internal/mcpmetadata"
	"github.com/speakeasy-api/gram/server/internal/mcpservers"
	"github.com/speakeasy-api/gram/server/internal/oops"
	organizations_repo "github.com/speakeasy-api/gram/server/internal/organizations/repo"
	projects_repo "github.com/speakeasy-api/gram/server/internal/projects/repo"
	"github.com/speakeasy-api/gram/server/internal/requestorigin"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/thirdparty/workos"
)

func requireLoginRedirect(t *testing.T, rr *httptest.ResponseRecorder, wantReturnPath string) {
	t.Helper()
	require.Equal(t, http.StatusFound, rr.Code)
	require.Equal(t, "no-store", rr.Header().Get("Cache-Control"))
	loginURL, err := url.Parse(rr.Header().Get("Location"))
	require.NoError(t, err)
	require.Equal(t, "/login", loginURL.Path)
	require.Equal(t, wantReturnPath, loginURL.Query().Get("redirect"))
}

func TestServeInstallPage_SignedOut_PublicToolsetRedirectsToLogin(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestMCPMetadataService(t)

	mcpSlug := "public-signin-" + uuid.NewString()[:8]
	createServedToolset(t, ctx, ti, servedToolsetOptions{
		name: "Public Sign-in", slug: mcpSlug, mcpSlug: mcpSlug, visibility: mcpservers.VisibilityPublic,
	})

	requestURL := "/mcp/" + mcpSlug + "/install?tags=read"
	requireLoginRedirect(t, serveInstallPageAt(t, context.Background(), ti, requestURL, mcpSlug), requestURL)
}

func TestServeInstallPage_SignedOut_MissingSlugRedirectsToLogin(t *testing.T) {
	t.Parallel()
	_, ti := newTestMCPMetadataService(t)

	mcpSlug := "missing-" + uuid.NewString()[:8]
	requestURL := "/mcp/" + mcpSlug + "/install"
	requireLoginRedirect(t, serveInstallPageAt(t, context.Background(), ti, requestURL, mcpSlug), requestURL)
}

func TestServeInstallPage_SignedOut_PublicRemoteBackedRedirectsToLogin(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestMCPMetadataService(t)
	_, endpointSlug := seedPublicRemoteServer(t, ctx, ti, "remote-signin-")

	requestURL := "/mcp/" + endpointSlug + "/install"
	requireLoginRedirect(t, serveInstallPageAt(t, context.Background(), ti, requestURL, endpointSlug), requestURL)
}

func TestServeInstallPage_SignedOut_GatewayRedirectsToLogin(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestMCPMetadataService(t)

	mcpSlug := "gateway-signin-" + uuid.NewString()[:8]
	seedMetaBackedEndpoint(t, ctx, ti, mcpSlug, metaEndpointFixtureOptions{})

	requestURL := "/mcp/" + mcpSlug + "/install"
	requireLoginRedirect(t, serveInstallPageAt(t, context.Background(), ti, requestURL, mcpSlug), requestURL)
}

func TestServeInstallPage_SignedOut_InstallationOverrideNotFollowed(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestMCPMetadataService(t)
	serverUUID, endpointSlug := seedPublicRemoteServer(t, ctx, ti, "remote-signin-")
	serverID := serverUUID.String()

	override := "https://custom-install-page.example.com/install"
	_, err := ti.service.SetMcpMetadata(ctx, &gen.SetMcpMetadataPayload{
		McpServerID:             &serverID,
		InstallationOverrideURL: &override,
	})
	require.NoError(t, err)

	requestURL := "/mcp/" + endpointSlug + "/install"
	requireLoginRedirect(t, serveInstallPageAt(t, context.Background(), ti, requestURL, endpointSlug), requestURL)
}

func TestServeInstallPage_PublicRemoteBackedRendersForAnotherOrganization(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestMCPMetadataService(t)
	_, endpointSlug := seedPublicRemoteServer(t, ctx, ti, "remote-signin-")

	otherOrg := signedInContext(context.Background(), "other-org-"+uuid.NewString()[:8])
	rr := serveInstallPageAt(t, otherOrg, ti, "/mcp/"+endpointSlug+"/install", endpointSlug)
	require.Equal(t, http.StatusOK, rr.Code)
	require.Contains(t, rr.Body.String(), endpointSlug)
	require.Equal(t, "no-store", rr.Header().Get("Cache-Control"))
	require.Contains(t, rr.Body.String(), `<meta name="robots" content="noindex, nofollow" />`)
}

func TestServeInstallPage_PrivateToolsetNotFoundForAnotherOrganization(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestMCPMetadataService(t)

	mcpSlug := "private-signin-" + uuid.NewString()[:8]
	createServedToolset(t, ctx, ti, servedToolsetOptions{
		name: "Private Sign-in", slug: mcpSlug, mcpSlug: mcpSlug, visibility: mcpservers.VisibilityPrivate,
	})

	otherOrg := signedInContext(context.Background(), "other-org-"+uuid.NewString()[:8])
	rr := serveInstallPageAt(t, otherOrg, ti, "/mcp/"+mcpSlug+"/install", mcpSlug)
	require.Equal(t, http.StatusNotFound, rr.Code)
	require.Equal(t, "no-store", rr.Header().Get("Cache-Control"))

	rr = serveInstallPageAt(t, ctx, ti, "/mcp/"+mcpSlug+"/install", mcpSlug)
	require.Equal(t, http.StatusOK, rr.Code)
}

// activeCustomDomain creates a verified, activated custom domain for organizationID.
func activeCustomDomain(t *testing.T, ctx context.Context, ti *testInstance, organizationID, domainName string) customdomains_repo.CustomDomain {
	t.Helper()
	domainsRepo := customdomains_repo.New(ti.conn)
	domain, err := domainsRepo.CreateCustomDomain(ctx, customdomains_repo.CreateCustomDomainParams{
		OrganizationID: organizationID,
		Domain:         domainName,
		IngressName:    pgtype.Text{String: "", Valid: false},
		CertSecretName: pgtype.Text{String: "", Valid: false},
		IpAllowlist:    []string{},
	})
	require.NoError(t, err)
	domain, err = domainsRepo.UpdateCustomDomain(ctx, customdomains_repo.UpdateCustomDomainParams{
		ID:             domain.ID,
		Verified:       true,
		Activated:      true,
		IngressName:    pgtype.Text{String: "", Valid: false},
		CertSecretName: pgtype.Text{String: "", Valid: false},
	})
	require.NoError(t, err)
	return domain
}

// A public server on a custom domain: the signed-out visitor goes to platform
// login carrying the domain's ID, and after login only the organization that
// owns that domain sees the page.
func TestServeInstallPage_PublicCustomDomainAfterLogin(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestMCPMetadataService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	domain := activeCustomDomain(t, ctx, ti, authCtx.ActiveOrganizationID, "public-signin.example.com")

	mcpSlug := "cd-public-signin-" + uuid.NewString()[:8]
	createServedToolset(t, ctx, ti, servedToolsetOptions{
		name: "Custom Domain Public", slug: mcpSlug, mcpSlug: mcpSlug, visibility: mcpservers.VisibilityPublic, customDomainID: uuid.NullUUID{UUID: domain.ID, Valid: true},
	})

	domainCtx := customdomains.WithContext(context.Background(), &customdomains.Context{
		OrganizationID: authCtx.ActiveOrganizationID,
		Domain:         domain.Domain,
		DomainID:       domain.ID,
	})
	domainCtx = requestorigin.WithContext(domainCtx, requestorigin.Origin{
		Surface: requestorigin.SurfaceCustomDomain, BaseURL: "https://" + domain.Domain,
		OrganizationID: authCtx.ActiveOrganizationID,
	})
	returnURL := "/mcp/" + mcpSlug + "/install?domain=" + domain.ID.String()
	requireLoginRedirect(t, serveInstallPageAt(t, domainCtx, ti, "/mcp/"+mcpSlug+"/install", mcpSlug), returnURL)

	otherOrg := signedInContext(context.Background(), "other-org-"+uuid.NewString()[:8])
	require.Equal(t, http.StatusNotFound, serveInstallPageAt(t, otherOrg, ti, returnURL, mcpSlug).Code)

	owner := signedInContext(context.Background(), authCtx.ActiveOrganizationID)
	require.Equal(t, http.StatusOK, serveInstallPageAt(t, owner, ti, returnURL, mcpSlug).Code)

	// A session presented on the custom domain itself follows the same rule.
	onDomain := func(organizationID string) context.Context {
		sessionCtx := signedInContext(context.Background(), organizationID)
		signedIn, _ := contextvalues.GetAuthContext(sessionCtx)
		return contextvalues.WithValidatedGramSession(domainCtx, signedIn, false)
	}
	require.Equal(t, http.StatusNotFound, serveInstallPageAt(t, onDomain("other-org-"+uuid.NewString()[:8]), ti, "/mcp/"+mcpSlug+"/install", mcpSlug).Code)
	require.Equal(t, http.StatusOK, serveInstallPageAt(t, onDomain(authCtx.ActiveOrganizationID), ti, "/mcp/"+mcpSlug+"/install", mcpSlug).Code)
}

// Two organizations each serve the same slug on their own custom domain. A
// link naming one domain shows its server only to that domain's organization;
// the other gets not-found rather than its own server. A link that names no
// domain still resolves on the visitor's own custom domain.
func TestServeInstallPage_CustomDomainLinkNamesItsDomain(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestMCPMetadataService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	orgA := authCtx.ActiveOrganizationID
	domainA := activeCustomDomain(t, ctx, ti, orgA, "docs-a.example.com")

	orgB := "org-b-" + uuid.NewString()[:8]
	require.NoError(t, organizations_repo.New(ti.conn).CreateOrganizationMetadata(ctx, organizations_repo.CreateOrganizationMetadataParams{
		ID:   orgB,
		Name: "Org B",
		Slug: orgB,
	}))
	projectB, err := projects_repo.New(ti.conn).CreateProject(ctx, projects_repo.CreateProjectParams{
		Name:           "Org B Project",
		Slug:           "org-b-proj-" + uuid.NewString()[:8],
		OrganizationID: orgB,
	})
	require.NoError(t, err)
	domainB := activeCustomDomain(t, ctx, ti, orgB, "docs-b.example.com")

	slug := "docs-" + uuid.NewString()[:8]
	createServedToolset(t, ctx, ti, servedToolsetOptions{
		name: "Org A Docs", slug: "a-" + slug, mcpSlug: slug, visibility: mcpservers.VisibilityPublic, customDomainID: uuid.NullUUID{UUID: domainA.ID, Valid: true},
	})
	createServedToolset(t, ctx, ti, servedToolsetOptions{
		name: "Org B Docs", slug: "b-" + slug, mcpSlug: slug, visibility: mcpservers.VisibilityPublic, customDomainID: uuid.NullUUID{UUID: domainB.ID, Valid: true}, organizationID: orgB, projectID: projectB.ID,
	})

	linkA := "/mcp/" + slug + "/install?domain=" + domainA.ID.String()
	visitorA := signedInContext(context.Background(), orgA)
	visitorB := signedInContext(context.Background(), orgB)

	rr := serveInstallPageAt(t, visitorA, ti, linkA, slug)
	require.Equal(t, http.StatusOK, rr.Code)
	require.Contains(t, rr.Body.String(), "Org A Docs")

	rr = serveInstallPageAt(t, visitorB, ti, linkA, slug)
	require.Equal(t, http.StatusNotFound, rr.Code)
	require.NotContains(t, rr.Body.String(), "Org B Docs")

	legacy := "/mcp/" + slug + "/install?domain=custom"
	rr = serveInstallPageAt(t, visitorB, ti, legacy, slug)
	require.Equal(t, http.StatusOK, rr.Code)
	require.Contains(t, rr.Body.String(), "Org B Docs")

	for _, malformed := range []string{"not-a-uuid", "{" + domainA.ID.String() + "}", "urn:uuid:" + domainA.ID.String(), strings.ToUpper(domainA.ID.String())} {
		rr = serveInstallPageAt(t, visitorA, ti, "/mcp/"+slug+"/install?domain="+url.QueryEscape(malformed), slug)
		require.Equal(t, http.StatusNotFound, rr.Code, malformed)
	}
}

// A real dashboard session, authenticated by the handler itself, sees the page.
func TestServeInstallPage_RealSessionRenders(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestMCPMetadataService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	_, slug := seedPublicRemoteServer(t, ctx, ti, "remote-real-session-")

	sessionID := uuid.NewString()
	require.NoError(t, ti.sessionManager.StoreSession(ctx, sessions.Session{
		SessionID:             sessionID,
		UserID:                authCtx.UserID,
		ActiveOrganizationID:  authCtx.ActiveOrganizationID,
		WorkOSSessionID:       "",
		ImpersonatorEmail:     "",
		SupportOrganizationID: "",
		SupportExpiresAt:      time.Time{},
	}))

	reqCtx := contextvalues.SetSessionTokenInContext(context.Background(), sessionID)
	rr := serveInstallPageAt(t, reqCtx, ti, "/mcp/"+slug+"/install", slug)
	require.Equal(t, http.StatusOK, rr.Code)
	require.Contains(t, rr.Body.String(), slug)

	rr = serveInstallPageAt(t, contextvalues.SetSessionTokenInContext(context.Background(), uuid.NewString()), ti, "/mcp/"+slug+"/install", slug)
	requireLoginRedirect(t, rr, "/mcp/"+slug+"/install")
}

// An auth context the handler did not validate counts for nothing: the
// session behind it fails to authenticate, so the visitor signs in again.
func TestServeInstallPage_UnvalidatedAuthContextIsNotTrusted(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestMCPMetadataService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	_, slug := seedPublicRemoteServer(t, ctx, ti, "remote-unvalidated-")

	injected := contextvalues.SetAuthContext(context.Background(), &contextvalues.AuthContext{
		ActiveOrganizationID: authCtx.ActiveOrganizationID,
		UserID:               authCtx.UserID,
		SessionID:            authCtx.SessionID,
	})
	rr := serveInstallPageAt(t, injected, ti, "/mcp/"+slug+"/install", slug)
	requireLoginRedirect(t, rr, "/mcp/"+slug+"/install")
}

// A session store outage is an error, not a reason to sign in again.
func TestServeInstallPage_SessionStoreUnavailableIsAnError(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestMCPMetadataService(t)
	_, slug := seedPublicRemoteServer(t, ctx, ti, "remote-store-down-")

	logger := testenv.NewLogger(t)
	tracerProvider := testenv.NewTracerProvider(t)
	// Nothing listens on port 1, so every session read fails.
	unreachable := redis.NewClient(&redis.Options{Addr: "127.0.0.1:1", MaxRetries: -1})
	t.Cleanup(func() { _ = unreachable.Close() })
	brokenSessions := testenv.NewTestManager(t, logger, tracerProvider, ti.conn, unreachable, cache.Suffix("gram-test"), billing.NewStubClient(logger, tracerProvider))
	svc := mcpmetadata.NewService(logger, tracerProvider, testenv.NewMeterProvider(t), ti.conn, brokenSessions, ti.serverURL, ti.siteURL, cache.NoopCache, authz.NewEngine(logger, ti.conn, authztest.ChallengeLoggingAlwaysDisabled, workos.NewStubClient()), audit.NewLogger(), nil)

	req := httptest.NewRequest(http.MethodGet, "/mcp/"+slug+"/install", nil)
	rctx := chi.NewRouteContext()
	rctx.URLParams.Add("mcpSlug", slug)
	req = req.WithContext(context.WithValue(contextvalues.SetSessionTokenInContext(context.Background(), uuid.NewString()), chi.RouteCtxKey, rctx))
	rr := httptest.NewRecorder()

	err := svc.ServeInstallPage(rr, req)
	shareable, isShareable := errors.AsType[*oops.ShareableError](err)
	require.True(t, isShareable, "%v", err)
	require.Equal(t, oops.CodeUnavailable, shareable.Code)
	require.Empty(t, rr.Header().Get("Location"))

	// A visitor with no session cookie needs no session read.
	req = httptest.NewRequest(http.MethodGet, "/mcp/"+slug+"/install", nil)
	req = req.WithContext(context.WithValue(context.Background(), chi.RouteCtxKey, rctx))
	rr = httptest.NewRecorder()
	require.NoError(t, svc.ServeInstallPage(rr, req))
	requireLoginRedirect(t, rr, "/mcp/"+slug+"/install")
}

func TestServeInstallPage_SignedOut_BareMCPURLReturnsToInstallPath(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestMCPMetadataService(t)
	_, endpointSlug := seedPublicRemoteServer(t, ctx, ti, "remote-bare-")

	rr := serveInstallPageAt(t, context.Background(), ti, "/mcp/"+endpointSlug+"?tags=read", endpointSlug)
	requireLoginRedirect(t, rr, "/mcp/"+endpointSlug+"/install?tags=read")
}

func TestServeInstallPage_SignedInWithoutActiveOrganization(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestMCPMetadataService(t)
	noOrg := signedInContext(context.Background(), "")

	_, publicSlug := seedPublicRemoteServer(t, ctx, ti, "remote-noorg-")
	rr := serveInstallPageAt(t, noOrg, ti, "/mcp/"+publicSlug+"/install", publicSlug)
	require.Equal(t, http.StatusOK, rr.Code)
	require.Contains(t, rr.Body.String(), publicSlug)

	privateSlug := "private-noorg-" + uuid.NewString()[:8]
	createServedToolset(t, ctx, ti, servedToolsetOptions{
		name: "Private No Org", slug: privateSlug, mcpSlug: privateSlug, visibility: mcpservers.VisibilityPrivate,
	})
	rr = serveInstallPageAt(t, noOrg, ti, "/mcp/"+privateSlug+"/install", privateSlug)
	require.Equal(t, http.StatusNotFound, rr.Code)
}
