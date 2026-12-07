// Integration tests for per-issuer DCR admission: an issuer set to disabled
// refuses registration on every route that reaches it and stops advertising
// registration_endpoint, while unset and unrecognized values keep
// registration open.

package mcp_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/attribute"
	goahttp "goa.design/goa/v3/http"

	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/mcp"
	"github.com/speakeasy-api/gram/server/internal/mcp/mcproute"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionattempts"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/testenv/testrepo"
)

// setIssuerDCRMode stores raw as the issuer's DCR admission mode; an invalid
// raw stores NULL.
func setIssuerDCRMode(t *testing.T, ctx context.Context, ti *testInstance, issuerID uuid.UUID, raw pgtype.Text) {
	t.Helper()

	err := testrepo.New(ti.conn).SetUserSessionIssuerDCRAdmissionMode(ctx, testrepo.SetUserSessionIssuerDCRAdmissionModeParams{
		DynamicClientRegistrationAdmissionMode: raw,
		ID:                                     issuerID,
	})
	require.NoError(t, err)
}

// requireDCRDisabledResponse requires the RFC 7591 refusal a disabled issuer
// answers with.
func requireDCRDisabledResponse(t *testing.T, w *httptest.ResponseRecorder) {
	t.Helper()

	require.Equal(t, http.StatusForbidden, w.Code, w.Body.String())
	var body map[string]string
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
	require.Equal(t, "access_denied", body["error"])
	require.Contains(t, body["error_description"], "does not accept dynamic client registration")
}

func TestDCRAdmission_DisabledRefusesPerEndpointRegistration(t *testing.T) {
	t.Parallel()

	ctx, o := newObservedRegisterService(t, &mockIdentityResolver{hasAccessOK: true})
	rec := recordConnections(t, o.ti)
	toolset, issuer, _ := seedPrivateToolsetWithIssuer(t, ctx, o.ti)
	setIssuerDCRMode(t, ctx, o.ti, issuer.ID, conv.ToPGText("disabled"))

	// A body that would not even parse: the policy is checked first.
	w := o.registerAt(t, ctx, toolset.McpSlug.String, "text/plain", strings.NewReader("not json"))
	requireDCRDisabledResponse(t, w)

	require.Equal(t, map[attribute.Set]int64{
		registrationPoint("denied_disabled", "disabled", "project", ""): 1,
	}, collectCounterPoints(t, o.reader, instrumentDCRRegistrations))
	row := rec.RequireEnded(mcpconnectionattempts.StepInboundAuthorize, mcpconnectionattempts.CodeRegistrationDisabled)
	require.Equal(t, "disabled", row.SubReason)

	record := requireOneLog(t, o.logs, "DCR registration rejected")
	require.Equal(t, "denied_disabled", record["gram.dcr.registration_outcome"])
	require.Equal(t, "access_denied", record["gram.oauth.error"])
}

func TestDCRAdmission_DisabledRefusesSharedRegistration(t *testing.T) {
	t.Parallel()

	ctx, o := newObservedRegisterService(t, &mockIdentityResolver{hasAccessOK: true})
	f := seedSharedIssuer(t, ctx, o.ti)
	setIssuerDCRMode(t, ctx, o.ti, f.issuer.ID, conv.ToPGText("disabled"))

	w := o.registerShared(t, ctx, f.issuer.ID.String(), "application/json", strings.NewReader(validRegistrationBody))
	requireDCRDisabledResponse(t, w)

	require.Equal(t, map[attribute.Set]int64{
		registrationPoint("denied_disabled", "disabled", "project", ""): 1,
	}, collectCounterPoints(t, o.reader, instrumentDCRRegistrations))
	refusals := collectCounterPoints(t, o.reader, "mcp.connection.refusals_without_row")
	require.Equal(t, int64(1), refusals[attribute.NewSet(attr.OAuthFailureReason("register_disabled"))], refusals)
}

func TestDCRAdmission_DisabledRefusesPrivateIngressRegistration(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestMCPService(t)
	toolset, issuer, _ := seedPrivateToolsetWithIssuer(t, ctx, ti)
	setIssuerDCRMode(t, ctx, ti, issuer.ID, conv.ToPGText("disabled"))

	router := goahttp.NewMuxer()
	mcp.AttachPrivate(router, ti.service.Service, nil)
	req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/mcp/"+toolset.McpSlug.String+"/register", strings.NewReader(validRegistrationBody))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	requireDCRDisabledResponse(t, w)
}

func TestDCRAdmission_DisabledRefusesGatewayRegistrationAndOmitsEndpoint(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestMCPService(t)
	fx := seedOrganizationGateway(t, ctx, ti)
	setIssuerDCRMode(t, ctx, ti, fx.issuerID, conv.ToPGText("disabled"))

	router := goahttp.NewMuxer()
	mcp.Attach(router, ti.service.Service, nil)
	for _, path := range []string{
		"/mcp/gateway/" + fx.organizationSlug,
		"/mcp/gateway/" + fx.organizationSlug + "/projects/" + fx.projectSlug,
	} {
		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/.well-known/oauth-authorization-server"+path, nil))
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		var metadata map[string]any
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &metadata))
		_, present := metadata["registration_endpoint"]
		require.False(t, present, "%s must not advertise registration", path)
		require.NotEmpty(t, metadata["token_endpoint"], path)

		requireDCRDisabledResponse(t, postRegistration(t, router, path+"/register"))
	}
}

func TestDCRAdmission_DisabledOmitsRegistrationEndpoint(t *testing.T) {
	t.Parallel()

	ctx, ti, _, toolset := newTestCIMDService(t)
	setIssuerDCRMode(t, ctx, ti, toolset.UserSessionIssuerID.UUID, conv.ToPGText("disabled"))

	metadata := fetchASMetadata(t, ti, toolset.McpSlug.String)
	_, present := metadata["registration_endpoint"]
	require.False(t, present, "a disabled issuer must not advertise registration")
	require.Equal(t, true, metadata["client_id_metadata_document_supported"], "CIMD advertising is independent of DCR")
}

func TestDCRAdmission_DisabledOmitsSharedRegistrationEndpoint(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestMCPService(t)
	f := seedSharedIssuer(t, ctx, ti)
	setIssuerDCRMode(t, ctx, ti, f.issuer.ID, conv.ToPGText("disabled"))

	target := "/.well-known/oauth-authorization-server/oauth/usi/" + f.issuer.ID.String()
	w := httptest.NewRecorder()
	require.NoError(t, ti.service.HandleSharedAuthorizationServerMetadata(w, sharedRequest(ctx, http.MethodGet, target, f.issuer.ID.String(), nil)))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var metadata map[string]any
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &metadata))
	_, present := metadata["registration_endpoint"]
	require.False(t, present)
	require.Equal(t, f.issuerURL+"/token", metadata["token_endpoint"])
}

// Unset, enabled, and unrecognized stored values all keep registration open:
// an unrecognized value fails open, unlike CIMD.
func TestDCRAdmission_UnsetEnabledAndUnrecognizedAccept(t *testing.T) {
	t.Parallel()

	for name, raw := range map[string]pgtype.Text{
		"unset":        {String: "", Valid: false},
		"enabled":      conv.ToPGText("enabled"),
		"unrecognized": conv.ToPGText("closed"),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			ctx, o := newObservedRegisterService(t, &mockIdentityResolver{hasAccessOK: true})
			toolset, issuer, _ := seedPrivateToolsetWithIssuer(t, ctx, o.ti)
			setIssuerDCRMode(t, ctx, o.ti, issuer.ID, raw)

			metadata := fetchASMetadata(t, o.ti, toolset.McpSlug.String)
			require.NotEmpty(t, metadata["registration_endpoint"])

			w := o.registerAt(t, ctx, toolset.McpSlug.String, "application/json", strings.NewReader(validRegistrationBody))
			require.Equal(t, http.StatusCreated, w.Code, w.Body.String())

			if name == "unrecognized" {
				require.Contains(t, o.logs.String(), "unrecognized dcr admission mode stored on issuer, failing open")
				require.Contains(t, o.logs.String(), `"gram.dcr.admission_mode":"closed"`)
			}
		})
	}
}

// Disabling registration stops new clients only: a client registered before
// keeps signing in.
func TestDCRAdmission_DisabledKeepsExistingClients(t *testing.T) {
	t.Parallel()

	idpURL, err := url.Parse("https://idp.example.com/authorize?state=challenge123")
	require.NoError(t, err)
	ctx, ti := newTestMCPServiceWithIdentityResolver(t, &mockIdentityResolver{buildAuthURLResult: idpURL})
	toolset, issuer, client := seedPrivateToolsetWithIssuer(t, ctx, ti)
	setIssuerDCRMode(t, ctx, ti, issuer.ID, conv.ToPGText("disabled"))

	w := httptest.NewRecorder()
	require.NoError(t, ti.service.HandleAuthorize(w, authorizeRequest(t, toolset.McpSlug.String, client.ClientID, client.RedirectUris[0])))
	require.Equal(t, http.StatusFound, w.Code, "a client registered before the switch still signs in")
}

func TestDCRAdmission_DisabledRefusesAuthenticationHostRegistration(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestMCPService(t)
	toolset, issuer, _ := seedPrivateToolsetWithIssuer(t, ctx, ti)
	harness := newAuthenticationHostHarness(t, ti)
	useAuthenticationHost(t, ctx, ti, issuer.OrganizationID.String, issuer.ID)
	setIssuerDCRMode(t, ctx, ti, issuer.ID, conv.ToPGText("disabled"))

	req := httptest.NewRequestWithContext(ctx, http.MethodPost, testAuthenticationHostURL+"/mcp/"+toolset.McpSlug.String+"/register", strings.NewReader(validRegistrationBody))
	req.Header.Set("Content-Type", "application/json")
	requireDCRDisabledResponse(t, harness.serveRequest("auth.example.com", req))
}

// The MCP-host document an opted-in issuer keeps serving for clients that
// recorded the old issuer also stops advertising registration.
func TestDCRAdmission_DisabledOmitsMCPHostAliasRegistrationEndpoint(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestMCPServiceWithIdentityResolver(t, &mockIdentityResolver{})
	toolset, issuer, _ := seedPrivateToolsetWithIssuer(t, ctx, ti)
	newAuthenticationHostHarness(t, ti)
	useAuthenticationHost(t, ctx, ti, issuer.OrganizationID.String, issuer.ID)
	setIssuerDCRMode(t, ctx, ti, issuer.ID, conv.ToPGText("disabled"))

	meta := fetchMCPHostAuthorizationServerMetadata(t, ti, toolset.McpSlug.String)
	_, present := meta["registration_endpoint"]
	require.False(t, present)
	require.NotEmpty(t, meta["token_endpoint"])
}

// An endpoint whose slug is "gateway" is served by the shadow route, which
// enforces the same policy.
func TestDCRAdmission_DisabledRefusesShadowedGatewayEndpointRegistration(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestMCPService(t)
	authCtx := requireProjectAuthContext(t, ctx)
	issuerID := createUserSessionIssuer(t, ctx, ti.conn, *authCtx.ProjectID)
	createMetaMcpEndpoint(t, ctx, ti.conn, *authCtx.ProjectID, authCtx.ActiveOrganizationID, "gateway", issuerID)
	setIssuerDCRMode(t, ctx, ti, issuerID, conv.ToPGText("disabled"))

	router := goahttp.NewMuxer()
	mcp.Attach(router, ti.service.Service, nil)
	requireDCRDisabledResponse(t, postRegistration(t, router, "/mcp/gateway/register"))
}

// A registration through an endpoint whose issuer settings were never loaded
// is refused as an internal error rather than treated as enabled: it is
// counted once as an error and writes no connection row.
func TestDCRAdmission_UnstampedEndpointIsRefused(t *testing.T) {
	t.Parallel()

	ctx, o := newObservedRegisterService(t, &mockIdentityResolver{hasAccessOK: true})
	rec := recordConnections(t, o.ti)
	toolset, issuer, _ := seedPrivateToolsetWithIssuer(t, ctx, o.ti)
	setIssuerDCRMode(t, ctx, o.ti, issuer.ID, conv.ToPGText("disabled"))

	resolved, err := o.ti.service.ResolveMCPEndpointAndServer(ctx, testenv.NewLogger(t), toolset.McpSlug.String)
	require.NoError(t, err)
	require.NotNil(t, resolved.Server)
	unstamped := mcp.NewResolvedMcpEndpointFromMcpServer(resolved.Endpoint, resolved.Server, issuer.OrganizationID.String, mcproute.MCP)

	req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/mcp/"+toolset.McpSlug.String+"/register", strings.NewReader(validRegistrationBody))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	err = o.ti.service.ServeRegister(w, req, unstamped)
	var shareable *oops.ShareableError
	require.ErrorAs(t, err, &shareable)
	require.Equal(t, oops.CodeUnexpected, shareable.Code)
	require.Empty(t, w.Body.String(), "nothing is registered or written")

	// An unstamped endpoint carries no attachment scope either, so the point
	// has none.
	require.Equal(t, map[attribute.Set]int64{
		attribute.NewSet(
			attribute.String("gram.dcr.registration_outcome", "error"),
			attribute.String("gram.dcr.registration_reason", "internal"),
		): 1,
	}, collectCounterPoints(t, o.reader, instrumentDCRRegistrations))
	rec.RequireNothing()
}
