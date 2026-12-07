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
	toolsets_repo "github.com/speakeasy-api/gram/server/internal/toolsets/repo"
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

// requireIndexablePage asserts a rendered public page carries the link
// preview and search tags, all naming pageURL.
func requireIndexablePage(t *testing.T, rr *httptest.ResponseRecorder, pageURL string) {
	t.Helper()
	body := rr.Body.String()
	require.Contains(t, body, `<meta name="robots" content="index, follow" />`)
	require.Contains(t, body, `<meta property="og:url" content="`+pageURL+`" />`)
	require.Contains(t, body, `<meta property="twitter:url" content="`+pageURL+`" />`)
	require.Contains(t, body, `<meta property="twitter:card" content="summary" />`)
	require.Contains(t, body, `<link rel="canonical" href="`+pageURL+`" />`)
	require.NotContains(t, body, "noindex")
}

// platformPageURL is the address a public page on the platform host is shared at.
func platformPageURL(ti *testInstance, mcpSlug string) string {
	return ti.siteURL.String() + "/mcp/" + mcpSlug + "/install"
}

// requireUnindexedPage asserts a rendered page is hidden from search and link
// previews.
func requireUnindexedPage(t *testing.T, rr *httptest.ResponseRecorder) {
	t.Helper()
	body := rr.Body.String()
	require.Contains(t, body, `<meta name="robots" content="noindex, nofollow" />`)
	require.NotContains(t, body, "og:")
	require.NotContains(t, body, "twitter:")
	require.NotContains(t, body, `rel="canonical"`)
}

func TestServeInstallPage_SignedOut_PublicToolsetRenders(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestMCPMetadataService(t)

	mcpSlug := "public-signin-" + uuid.NewString()[:8]
	createServedToolset(t, ctx, ti, servedToolsetOptions{
		name: "Public Sign-in", slug: mcpSlug, mcpSlug: mcpSlug, visibility: mcpservers.VisibilityPublic,
	})

	rr := serveInstallPageAt(t, context.Background(), ti, "/mcp/"+mcpSlug+"/install?tags=read", mcpSlug)
	require.Equal(t, http.StatusOK, rr.Code)
	require.Contains(t, rr.Body.String(), "Public Sign-in")
	require.Equal(t, "no-store", rr.Header().Get("Cache-Control"))
	requireIndexablePage(t, rr, platformPageURL(ti, mcpSlug))
}

func TestServeInstallPage_SignedOut_PrivateToolsetRedirectsToLogin(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestMCPMetadataService(t)

	mcpSlug := "private-signin-" + uuid.NewString()[:8]
	createServedToolset(t, ctx, ti, servedToolsetOptions{
		name: "Private Sign-in", slug: mcpSlug, mcpSlug: mcpSlug, visibility: mcpservers.VisibilityPrivate,
	})

	requestURL := "/mcp/" + mcpSlug + "/install?tags=read"
	rr := serveInstallPageAt(t, context.Background(), ti, requestURL, mcpSlug)
	requireLoginRedirect(t, rr, requestURL)
	require.NotContains(t, rr.Body.String(), "Private Sign-in")
}

func TestServeInstallPage_SignedOut_MissingSlugRedirectsToLogin(t *testing.T) {
	t.Parallel()
	_, ti := newTestMCPMetadataService(t)

	mcpSlug := "missing-" + uuid.NewString()[:8]
	requestURL := "/mcp/" + mcpSlug + "/install"
	requireLoginRedirect(t, serveInstallPageAt(t, context.Background(), ti, requestURL, mcpSlug), requestURL)

	// Signed in, a missing server is not found.
	require.Equal(t, http.StatusNotFound, serveInstallPageAt(t, signedInContext(context.Background(), "other-org-"+uuid.NewString()[:8]), ti, requestURL, mcpSlug).Code)
}

// Signed out, a private, disabled or deleted server and a missing one get the
// same answer, so the page does not reveal which slugs exist.
func TestServeInstallPage_SignedOut_PrivateAndMissingLookAlike(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestMCPMetadataService(t)

	suffix := uuid.NewString()[:8]
	privateSlug := "private-" + suffix
	createServedToolset(t, ctx, ti, servedToolsetOptions{
		name: "Private Exists", slug: privateSlug, mcpSlug: privateSlug, visibility: mcpservers.VisibilityPrivate,
	})
	disabledSlug := "disabled-" + suffix
	createServedToolset(t, ctx, ti, servedToolsetOptions{
		name: "Disabled Exists", slug: disabledSlug, mcpSlug: disabledSlug, visibility: mcpservers.VisibilityDisabled,
	})
	deletedSlug := "deleted-" + suffix
	deleted := createServedToolset(t, ctx, ti, servedToolsetOptions{
		name: "Deleted Exists", slug: deletedSlug, mcpSlug: deletedSlug, visibility: mcpservers.VisibilityPublic,
	})
	_, err := ti.toolsetRepo.DeleteToolset(ctx, toolsets_repo.DeleteToolsetParams{Slug: deleted.Slug, ProjectID: deleted.ProjectID})
	require.NoError(t, err)

	missingSlug := "missing-" + suffix
	missing := serveInstallPageAt(t, context.Background(), ti, "/mcp/"+missingSlug+"/install?tags=read", missingSlug)
	require.Equal(t, http.StatusFound, missing.Code)

	for _, slug := range []string{privateSlug, disabledSlug, deletedSlug} {
		rr := serveInstallPageAt(t, context.Background(), ti, "/mcp/"+slug+"/install?tags=read", slug)
		require.Equal(t, missing.Code, rr.Code, slug)
		missingHeader := missing.Header().Clone()
		missingHeader.Set("Location", strings.ReplaceAll(missingHeader.Get("Location"), missingSlug, slug))
		require.Equal(t, missingHeader, rr.Header(), slug)
		require.Equal(t, strings.ReplaceAll(missing.Body.String(), missingSlug, slug), rr.Body.String(), slug)
	}
}

// A request on the private-network host without ?network=private does not
// resolve there. Signed out it goes to login like any other non-public page.
func TestServeInstallPage_PrivateNetworkHostWithoutSelector(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestMCPMetadataService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)

	mcpSlug := "private-host-" + uuid.NewString()[:8]
	createServedToolset(t, ctx, ti, servedToolsetOptions{
		name: "Private Host", slug: mcpSlug, mcpSlug: mcpSlug, visibility: mcpservers.VisibilityPrivate,
	})
	onPrivateHost := func(parent context.Context) context.Context {
		return requestorigin.WithContext(parent, requestorigin.Origin{
			Surface:          requestorigin.SurfacePrivateNetwork,
			BaseURL:          "https://mcp.private.example.internal",
			OrganizationID:   authCtx.ActiveOrganizationID,
			NetworkIngressID: uuid.New(),
			NetworkIdentity:  nil,
		})
	}

	requestURL := "/mcp/" + mcpSlug + "/install"
	rr := serveInstallPageAt(t, onPrivateHost(context.Background()), ti, requestURL, mcpSlug)
	requireLoginRedirect(t, rr, requestURL)
	loginURL, err := url.Parse(rr.Header().Get("Location"))
	require.NoError(t, err)
	require.Equal(t, ti.siteURL.Host, loginURL.Host)

	require.Equal(t, http.StatusNotFound, serveInstallPageAt(t, onPrivateHost(ctx), ti, requestURL, mcpSlug).Code)
}

func TestServeInstallPage_SignedOut_PublicRemoteBackedRenders(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestMCPMetadataService(t)
	_, endpointSlug := seedRemoteServer(t, ctx, ti, mcpservers.VisibilityPublic, "remote-signin-")

	rr := serveInstallPageAt(t, context.Background(), ti, "/mcp/"+endpointSlug+"/install", endpointSlug)
	require.Equal(t, http.StatusOK, rr.Code)
	require.Contains(t, rr.Body.String(), endpointSlug)
	requireIndexablePage(t, rr, platformPageURL(ti, endpointSlug))
}

func TestServeInstallPage_SignedOut_GatewayRedirectsToLogin(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestMCPMetadataService(t)

	mcpSlug := "gateway-signin-" + uuid.NewString()[:8]
	seedMetaBackedEndpoint(t, ctx, ti, mcpSlug, metaEndpointFixtureOptions{})

	requestURL := "/mcp/" + mcpSlug + "/install"
	requireLoginRedirect(t, serveInstallPageAt(t, context.Background(), ti, requestURL, mcpSlug), requestURL)
}

// A selector resolves the slug within the visitor's organization, so it needs
// a session even for a public server.
func TestServeInstallPage_SignedOut_SelectorRedirectsToLogin(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestMCPMetadataService(t)
	_, endpointSlug := seedRemoteServer(t, ctx, ti, mcpservers.VisibilityPublic, "remote-selector-")

	for _, query := range []string{"?network=private", "?domain=custom", "?domain=" + uuid.NewString()} {
		requestURL := "/mcp/" + endpointSlug + "/install" + query
		requireLoginRedirect(t, serveInstallPageAt(t, context.Background(), ti, requestURL, endpointSlug), requestURL)
	}
}

func TestServeInstallPage_SignedOut_PublicFollowsInstallationOverride(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestMCPMetadataService(t)
	serverUUID, endpointSlug := seedRemoteServer(t, ctx, ti, mcpservers.VisibilityPublic, "remote-signin-")
	serverID := serverUUID.String()

	override := "https://custom-install-page.example.com/install"
	_, err := ti.service.SetMcpMetadata(ctx, &gen.SetMcpMetadataPayload{
		McpServerID:             &serverID,
		InstallationOverrideURL: &override,
	})
	require.NoError(t, err)

	rr := serveInstallPageAt(t, context.Background(), ti, "/mcp/"+endpointSlug+"/install", endpointSlug)
	require.Equal(t, http.StatusFound, rr.Code)
	require.Equal(t, override, rr.Header().Get("Location"))
}

func TestServeInstallPage_SignedOut_PrivateDoesNotFollowInstallationOverride(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestMCPMetadataService(t)
	serverUUID, endpointSlug := seedRemoteServer(t, ctx, ti, mcpservers.VisibilityPrivate, "remote-private-override-")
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
	_, endpointSlug := seedRemoteServer(t, ctx, ti, mcpservers.VisibilityPublic, "remote-signin-")

	otherOrg := signedInContext(context.Background(), "other-org-"+uuid.NewString()[:8])
	rr := serveInstallPageAt(t, otherOrg, ti, "/mcp/"+endpointSlug+"/install", endpointSlug)
	require.Equal(t, http.StatusOK, rr.Code)
	require.Contains(t, rr.Body.String(), endpointSlug)
	require.Equal(t, "no-store", rr.Header().Get("Cache-Control"))
	requireIndexablePage(t, rr, platformPageURL(ti, endpointSlug))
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
	require.Equal(t, "no-store", rr.Header().Get("Cache-Control"))
	requireUnindexedPage(t, rr)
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

// customDomainRequestContext marks parent as a request that arrived on domain.
func customDomainRequestContext(parent context.Context, domain customdomains_repo.CustomDomain) context.Context {
	ctx := customdomains.WithContext(parent, &customdomains.Context{
		OrganizationID: domain.OrganizationID,
		Domain:         domain.Domain,
		DomainID:       domain.ID,
	})
	return requestorigin.WithContext(ctx, requestorigin.Origin{
		Surface: requestorigin.SurfaceCustomDomain, BaseURL: "https://" + domain.Domain,
		OrganizationID: domain.OrganizationID,
	})
}

// A public server on a custom domain is open to everyone on that domain,
// signed out or signed in to any organization.
func TestServeInstallPage_PublicCustomDomainRendersForEveryone(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestMCPMetadataService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	domain := activeCustomDomain(t, ctx, ti, authCtx.ActiveOrganizationID, "public-signin.example.com")

	mcpSlug := "cd-public-signin-" + uuid.NewString()[:8]
	createServedToolset(t, ctx, ti, servedToolsetOptions{
		name: "Custom Domain Public", slug: mcpSlug, mcpSlug: mcpSlug, visibility: mcpservers.VisibilityPublic, customDomainID: uuid.NullUUID{UUID: domain.ID, Valid: true},
	})
	requestURL := "/mcp/" + mcpSlug + "/install"
	pageURL := "https://public-signin.example.com/mcp/" + mcpSlug + "/install"

	for name, visitor := range map[string]context.Context{
		"signed out": context.Background(),
		"other org":  signedInContext(context.Background(), "other-org-"+uuid.NewString()[:8]),
		"owner":      ctx,
	} {
		rr := serveInstallPageAt(t, customDomainRequestContext(visitor, domain), ti, requestURL, mcpSlug)
		require.Equal(t, http.StatusOK, rr.Code, name)
		require.Contains(t, rr.Body.String(), "Custom Domain Public", name)
		requireIndexablePage(t, rr, pageURL)
	}

	// A link naming the domain from the platform host resolves within the
	// visitor's organization. Only a signed-in visitor can open it, so it is
	// not indexed.
	link := requestURL + "?domain=" + domain.ID.String()
	rr := serveInstallPageAt(t, signedInContext(context.Background(), authCtx.ActiveOrganizationID), ti, link, mcpSlug)
	require.Equal(t, http.StatusOK, rr.Code)
	require.Contains(t, rr.Body.String(), "https://public-signin.example.com/mcp/"+mcpSlug)
	requireUnindexedPage(t, rr)
	require.Equal(t, http.StatusNotFound, serveInstallPageAt(t, signedInContext(context.Background(), "other-org-"+uuid.NewString()[:8]), ti, link, mcpSlug).Code)
}

// A private server on a custom domain: the signed-out visitor goes to platform
// login carrying the domain's ID, and only the organization that owns that
// domain sees the page.
func TestServeInstallPage_PrivateCustomDomainAfterLogin(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestMCPMetadataService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	domain := activeCustomDomain(t, ctx, ti, authCtx.ActiveOrganizationID, "private-signin.example.com")

	mcpSlug := "cd-private-signin-" + uuid.NewString()[:8]
	createServedToolset(t, ctx, ti, servedToolsetOptions{
		name: "Custom Domain Private", slug: mcpSlug, mcpSlug: mcpSlug, visibility: mcpservers.VisibilityPrivate, customDomainID: uuid.NullUUID{UUID: domain.ID, Valid: true},
	})

	returnURL := "/mcp/" + mcpSlug + "/install?domain=" + domain.ID.String()
	installPath := "/mcp/" + mcpSlug + "/install"
	requireLoginRedirect(t, serveInstallPageAt(t, customDomainRequestContext(context.Background(), domain), ti, installPath, mcpSlug), returnURL)

	otherOrg := signedInContext(context.Background(), "other-org-"+uuid.NewString()[:8])
	require.Equal(t, http.StatusNotFound, serveInstallPageAt(t, otherOrg, ti, returnURL, mcpSlug).Code)
	require.Equal(t, http.StatusOK, serveInstallPageAt(t, ctx, ti, returnURL, mcpSlug).Code)

	require.Equal(t, http.StatusNotFound, serveInstallPageAt(t, customDomainRequestContext(otherOrg, domain), ti, installPath, mcpSlug).Code)
	rr := serveInstallPageAt(t, customDomainRequestContext(ctx, domain), ti, installPath, mcpSlug)
	require.Equal(t, http.StatusOK, rr.Code)
	requireUnindexedPage(t, rr)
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

// A real dashboard session, authenticated by the handler itself, sees the
// page. An unknown session signs in again on a private server's page.
func TestServeInstallPage_RealSessionRenders(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestMCPMetadataService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	_, slug := seedRemoteServer(t, ctx, ti, mcpservers.VisibilityPublic, "remote-real-session-")
	_, privateSlug := seedRemoteServer(t, ctx, ti, mcpservers.VisibilityPrivate, "remote-real-session-private-")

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

	rr = serveInstallPageAt(t, contextvalues.SetSessionTokenInContext(context.Background(), uuid.NewString()), ti, "/mcp/"+privateSlug+"/install", privateSlug)
	requireLoginRedirect(t, rr, "/mcp/"+privateSlug+"/install")
}

// An auth context the handler did not validate counts for nothing: the
// session behind it fails to authenticate, so the visitor signs in again.
func TestServeInstallPage_UnvalidatedAuthContextIsNotTrusted(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestMCPMetadataService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	_, slug := seedRemoteServer(t, ctx, ti, mcpservers.VisibilityPrivate, "remote-unvalidated-")

	injected := contextvalues.SetAuthContext(context.Background(), &contextvalues.AuthContext{
		ActiveOrganizationID: authCtx.ActiveOrganizationID,
		UserID:               authCtx.UserID,
		SessionID:            authCtx.SessionID,
	})
	rr := serveInstallPageAt(t, injected, ti, "/mcp/"+slug+"/install", slug)
	requireLoginRedirect(t, rr, "/mcp/"+slug+"/install")
}

// A session store outage leaves public pages up. Every other page answers
// with an error rather than sending the visitor to sign in again.
func TestServeInstallPage_SessionStoreUnavailable(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestMCPMetadataService(t)
	_, publicSlug := seedRemoteServer(t, ctx, ti, mcpservers.VisibilityPublic, "remote-store-down-")
	_, privateSlug := seedRemoteServer(t, ctx, ti, mcpservers.VisibilityPrivate, "remote-store-down-private-")
	gatewaySlug := "gateway-store-down-" + uuid.NewString()[:8]
	seedMetaBackedEndpoint(t, ctx, ti, gatewaySlug, metaEndpointFixtureOptions{})

	logger := testenv.NewLogger(t)
	tracerProvider := testenv.NewTracerProvider(t)
	// Nothing listens on port 1, so every session read fails.
	unreachable := redis.NewClient(&redis.Options{Addr: "127.0.0.1:1", MaxRetries: -1})
	t.Cleanup(func() { _ = unreachable.Close() })
	brokenSessions := testenv.NewTestManager(t, logger, tracerProvider, ti.conn, unreachable, cache.Suffix("gram-test"), billing.NewStubClient(logger, tracerProvider))
	svc := mcpmetadata.NewService(logger, tracerProvider, testenv.NewMeterProvider(t), ti.conn, brokenSessions, ti.serverURL, ti.siteURL, cache.NoopCache, authz.NewEngine(logger, ti.conn, authztest.ChallengeLoggingAlwaysDisabled, workos.NewStubClient()), audit.NewLogger(), nil)

	serve := func(reqCtx context.Context, slug, query string) (*httptest.ResponseRecorder, error) {
		req := httptest.NewRequest(http.MethodGet, "/mcp/"+slug+"/install"+query, nil)
		rctx := chi.NewRouteContext()
		rctx.URLParams.Add("mcpSlug", slug)
		req = req.WithContext(context.WithValue(reqCtx, chi.RouteCtxKey, rctx))
		rr := httptest.NewRecorder()
		return rr, svc.ServeInstallPage(rr, req)
	}
	withCookie := contextvalues.SetSessionTokenInContext(context.Background(), uuid.NewString())

	rr, err := serve(withCookie, publicSlug, "")
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, rr.Code)
	require.Contains(t, rr.Body.String(), publicSlug)

	for name, tc := range map[string]struct{ slug, query string }{
		"private server":            {privateSlug, ""},
		"gateway":                   {gatewaySlug, ""},
		"missing slug":              {"missing-" + uuid.NewString()[:8], ""},
		"public with domain link":   {publicSlug, "?domain=" + uuid.NewString()},
		"public on private network": {publicSlug, "?network=private"},
	} {
		rr, err = serve(withCookie, tc.slug, tc.query)
		shareable, isShareable := errors.AsType[*oops.ShareableError](err)
		require.True(t, isShareable, "%s: %v", name, err)
		require.Equal(t, oops.CodeUnavailable, shareable.Code, name)
		require.Empty(t, rr.Header().Get("Location"), name)
	}

	// A visitor with no session cookie needs no session read.
	rr, err = serve(context.Background(), privateSlug, "")
	require.NoError(t, err)
	requireLoginRedirect(t, rr, "/mcp/"+privateSlug+"/install")
}

func TestServeInstallPage_SignedOut_BareMCPURLReturnsToInstallPath(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestMCPMetadataService(t)
	_, endpointSlug := seedRemoteServer(t, ctx, ti, mcpservers.VisibilityPrivate, "remote-bare-")

	rr := serveInstallPageAt(t, context.Background(), ti, "/mcp/"+endpointSlug+"?tags=read", endpointSlug)
	requireLoginRedirect(t, rr, "/mcp/"+endpointSlug+"/install?tags=read")
}

func TestServeInstallPage_SignedInWithoutActiveOrganization(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestMCPMetadataService(t)
	noOrg := signedInContext(context.Background(), "")

	_, publicSlug := seedRemoteServer(t, ctx, ti, mcpservers.VisibilityPublic, "remote-noorg-")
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
