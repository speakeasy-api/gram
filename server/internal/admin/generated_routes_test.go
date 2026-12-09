package admin

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	goahttp "goa.design/goa/v3/http"

	gen "github.com/speakeasy-api/gram/server/gen/admin"
	adminserver "github.com/speakeasy-api/gram/server/gen/http/admin/server"
	"github.com/speakeasy-api/gram/server/internal/constants"
	"github.com/speakeasy-api/gram/server/internal/oops"
)

func TestGeneratedAdminRoutes_ExposeExactMigratedMounts(t *testing.T) {
	t.Parallel()

	svc := newTestSessionService(t, newTestOIDCClient(t, userinfoOK("sub-mounts", "operator@example.com")))
	mux := goahttp.NewMuxer()
	server := adminserver.New(gen.NewEndpoints(svc), mux, goahttp.RequestDecoder, goahttp.ResponseEncoder, nil, nil)

	want := map[string]string{
		"MigrateToGlobalIssuer":                      "POST /admin/remote-session-issuers.migrateToGlobalIssuer",
		"GetGlobalIssuerMigratePreflight":            "GET /admin/remote-session-issuers.getGlobalIssuerMigratePreflight",
		"ListGlobalIssuerConvergenceCandidates":      "GET /admin/remote-session-issuers.listGlobalIssuerConvergenceCandidates",
		"RefreshGlobalIssuerMetadata":                "POST /admin/remote-session-issuers.refreshGlobalIssuerMetadata",
		"FetchGlobalIssuerMetadata":                  "POST /admin/remote-session-issuers.fetchGlobalIssuerMetadata",
		"DeleteGlobalIssuer":                         "DELETE /admin/remote-session-issuers.deleteGlobalIssuer",
		"UpdateGlobalIssuer":                         "POST /admin/remote-session-issuers.updateGlobalIssuer",
		"GetGlobalIssuer":                            "GET /admin/remote-session-issuers.getGlobalIssuer",
		"GetGlobalIssuerDuplicatePreflight":          "GET /admin/remote-session-issuers.getGlobalIssuerDuplicatePreflight",
		"CreateGlobalIssuer":                         "POST /admin/remote-session-issuers.createGlobalIssuer",
		"ListGlobalIssuers":                          "GET /admin/remote-session-issuers.list",
		"GetSession":                                 "GET /admin/session.get",
		"GetOrganizationFeatures":                    "GET /admin/organization.features",
		"SetOrganizationFeature":                     "POST /admin/organization.features",
		"GetOrganizationChatAnalysisSettings":        "GET /admin/organization.chatAnalysisSettings",
		"SetOrganizationChatAnalysisSettings":        "POST /admin/organization.chatAnalysisSettings",
		"TriggerOrganizationChatAnalysis":            "POST /admin/organization.chatAnalysisTrigger",
		"GetStripeCustomer":                          "GET /admin/organization.stripeCustomer",
		"SetStripeCustomer":                          "POST /admin/organization.setStripeCustomer",
		"GetStripeSubscriptionCandidate":             "GET /admin/organization.stripeSubscriptionCandidate",
		"SetStripeSubscription":                      "POST /admin/organization.setStripeSubscription",
		"OpenOrganizationInDashboard":                "POST /admin/organization.open-dashboard",
		"GetMeterUsage":                              "GET /admin/organizations.getMeterUsage",
		"GetSpendBreakdown":                          "GET /admin/organization.spendBreakdown",
		"ListCustomerUsage":                          "GET /admin/organizations.customerUsage",
		"ListPlatformExternalCredentials":            "GET /admin/externalCredentials.list",
		"GetGcpIamPlatformCredential":                "GET /admin/externalCredentials.getGcpIam",
		"CreateGcpIamPlatformCredential":             "POST /admin/externalCredentials.createGcpIam",
		"UpdateGcpIamPlatformCredential":             "POST /admin/externalCredentials.updateGcpIam",
		"VerifyGcpIamPlatformCredential":             "POST /admin/externalCredentials.verifyGcpIam",
		"DeleteGcpIamPlatformCredential":             "POST /admin/externalCredentials.deleteGcpIam",
		"ListAssistantOrganizations":                 "GET /admin/assistants.organizations",
		"RepairOrganizationAssistantAgentNames":      "POST /admin/organization.repairAssistantAgentNames",
		"BackfillOrganizationAssistantBuiltinGrants": "POST /admin/organization.backfillAssistantBuiltinGrants",
		"MigrateOrganizationAssistantSlack":          "POST /admin/organization.migrateAssistantSlack",
		"ListOrganizationAssistants":                 "GET /admin/organization.assistants",
		"MigrateOrganizationAssistantIdentities":     "POST /admin/organization.migrateAssistantIdentities",
		"MigrateOrganizationAssistantsToKit":         "POST /admin/organization.migrateAssistantsToKit",
		"ListPluginRepositoryMigrations":             "GET /admin/plugin-repository-migrations",
		"ApplyPluginRepositoryMigrations":            "POST /admin/plugin-repository-migrations/apply",
		"ReprovisionPluginRepository":                "POST /admin/plugin-repository-migrations/reprovision",
	}
	got := map[string]string{}
	for _, mount := range server.Mounts {
		if _, ok := want[mount.Method]; ok {
			got[mount.Method] = mount.Verb + " " + mount.Pattern
		}
	}
	require.Equal(t, want, got)
}

func TestGeneratedAdminBillingRoutes_MapUnavailable(t *testing.T) {
	t.Parallel()

	_, svc, _ := newTestAdminService(t)
	sessionID, err := svc.sessions.Store(t.Context(), StoreParams{
		Email: "operator@example.com", Name: "Test Operator", OIDCSubject: "sub-admin", HD: testAdminHD,
		AccessToken: "access-token", RefreshToken: "refresh-token", ExpiresAt: time.Now().Add(time.Hour),
	})
	require.NoError(t, err)

	mux := goahttp.NewMuxer()
	Attach(mux, svc)
	handler := SessionMiddleware(mux)

	for name, request := range map[string]*http.Request{
		"summary":                    httptest.NewRequest(http.MethodGet, "/admin/organization.paygBillingSummary?organization_id=org_test", nil),
		"get customer":               httptest.NewRequest(http.MethodGet, "/admin/organization.stripeCustomer?organization_id=org_test&stripe_customer_id=cus_test", nil),
		"set customer":               httptest.NewRequest(http.MethodPost, "/admin/organization.setStripeCustomer", bytes.NewBufferString(`{"organization_id":"org_test","stripe_customer_id":"cus_test"}`)),
		"get subscription candidate": httptest.NewRequest(http.MethodGet, "/admin/organization.stripeSubscriptionCandidate?organization_id=org_test&stripe_subscription_id=sub_test", nil),
		"set subscription":           httptest.NewRequest(http.MethodPost, "/admin/organization.setStripeSubscription", bytes.NewBufferString(`{"organization_id":"org_test","stripe_subscription_id":"sub_test"}`)),
		"get subscription":           httptest.NewRequest(http.MethodGet, "/admin/organization.stripeSubscription?organization_id=org_test", nil),
		"cancel subscription":        httptest.NewRequest(http.MethodPost, "/admin/organization.cancelStripeSubscription", bytes.NewBufferString(`{"organization_id":"org_test"}`)),
		"resume subscription":        httptest.NewRequest(http.MethodPost, "/admin/organization.resumeStripeSubscription", bytes.NewBufferString(`{"organization_id":"org_test"}`)),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			request.AddCookie(&http.Cookie{Name: constants.AdminSessionCookie, Value: sessionID})
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, request)
			require.Equal(t, http.StatusServiceUnavailable, rec.Code)
			require.Equal(t, string(oops.CodeUnavailable), rec.Header().Get("goa-error"))
		})
	}
}

func TestGeneratedAdminRoutes_AuthenticateBeforeDecode(t *testing.T) {
	t.Parallel()

	svc := newTestSessionService(t, newTestOIDCClient(t, userinfoOK("sub-auth-first", "operator@example.com")))
	mux := goahttp.NewMuxer()
	Attach(mux, svc)
	handler := SessionMiddleware(mux)
	unauthenticatedHandler := handler

	for name, request := range map[string]*http.Request{
		"assistant organizations":           httptest.NewRequest(http.MethodGet, "/admin/assistants.organizations", nil),
		"repair assistant names":            httptest.NewRequest(http.MethodPost, "/admin/organization.repairAssistantAgentNames", bytes.NewBufferString(`{`)),
		"backfill assistant builtin grants": httptest.NewRequest(http.MethodPost, "/admin/organization.backfillAssistantBuiltinGrants", bytes.NewBufferString(`{`)),
		"session":                           httptest.NewRequest(http.MethodGet, "/admin/session.get", nil),
		"features get":                      httptest.NewRequest(http.MethodGet, "/admin/organization.features", nil),
		"features set":                      httptest.NewRequest(http.MethodPost, "/admin/organization.features", bytes.NewBufferString(`{`)),
		"settings get":                      httptest.NewRequest(http.MethodGet, "/admin/organization.chatAnalysisSettings", nil),
		"settings set":                      httptest.NewRequest(http.MethodPost, "/admin/organization.chatAnalysisSettings", bytes.NewBufferString(`{`)),
		"set Stripe customer":               httptest.NewRequest(http.MethodPost, "/admin/organization.setStripeCustomer", bytes.NewBufferString(`{`)),
		"get Stripe customer":               httptest.NewRequest(http.MethodGet, "/admin/organization.stripeCustomer", nil),
		"set Stripe subscription":           httptest.NewRequest(http.MethodPost, "/admin/organization.setStripeSubscription", bytes.NewBufferString(`{`)),
		"get Stripe subscription candidate": httptest.NewRequest(http.MethodGet, "/admin/organization.stripeSubscriptionCandidate", nil),
		"meter usage":                       httptest.NewRequest(http.MethodGet, "/admin/organizations.getMeterUsage", nil),
		"spend breakdown":                   httptest.NewRequest(http.MethodGet, "/admin/organization.spendBreakdown", nil),
		// An invalid interval must still read as unauthenticated, not as a bad request.
		"customer usage":   httptest.NewRequest(http.MethodGet, "/admin/organizations.customerUsage?interval=yearly", nil),
		"analysis trigger": httptest.NewRequest(http.MethodPost, "/admin/organization.chatAnalysisTrigger", bytes.NewBufferString(`{`)),
		"open dashboard":   httptest.NewRequest(http.MethodPost, "/admin/organization.open-dashboard", nil),
		// Malformed candidate requests must read as unauthenticated too.
		"candidate list":    httptest.NewRequest(http.MethodGet, "/admin/cimdClientCandidates.list?status=bogus", nil),
		"candidate get":     httptest.NewRequest(http.MethodGet, "/admin/cimdClientCandidates.get?id=not-a-uuid", nil),
		"candidate decide":  httptest.NewRequest(http.MethodPost, "/admin/cimdClientCandidates.decide", bytes.NewBufferString(`{`)),
		"product list":      httptest.NewRequest(http.MethodGet, "/admin/aiProducts.list?query=x&include_deleted=maybe", nil),
		"product get":       httptest.NewRequest(http.MethodGet, "/admin/aiProducts.get", nil),
		"product create":    httptest.NewRequest(http.MethodPost, "/admin/aiProducts.create", bytes.NewBufferString(`{`)),
		"product update":    httptest.NewRequest(http.MethodPost, "/admin/aiProducts.update", bytes.NewBufferString(`{`)),
		"product delete":    httptest.NewRequest(http.MethodPost, "/admin/aiProducts.delete", bytes.NewBufferString(`{`)),
		"product restore":   httptest.NewRequest(http.MethodPost, "/admin/aiProducts.restore", bytes.NewBufferString(`{`)),
		"document create":   httptest.NewRequest(http.MethodPost, "/admin/aiProductDocuments.create", bytes.NewBufferString(`{`)),
		"document toggle":   httptest.NewRequest(http.MethodPost, "/admin/aiProductDocuments.setEnabled", bytes.NewBufferString(`{`)),
		"document delete":   httptest.NewRequest(http.MethodPost, "/admin/aiProductDocuments.delete", bytes.NewBufferString(`{`)),
		"document reverify": httptest.NewRequest(http.MethodPost, "/admin/aiProductDocuments.reverify", bytes.NewBufferString(`{`)),
		"candidate approve": httptest.NewRequest(http.MethodPost, "/admin/cimdClientCandidates.approve", bytes.NewBufferString(`{`)),
		// The list's filters are checked only after the session is: a bad or
		// empty value must not tell an anonymous caller which filters exist.
		"organizations list":                 httptest.NewRequest(http.MethodGet, "/admin/organizations.list", nil),
		"organizations empty internal":       httptest.NewRequest(http.MethodGet, "/admin/organizations.list?internal_status=", nil),
		"organizations unknown internal":     httptest.NewRequest(http.MethodGet, "/admin/organizations.list?internal_status=invalid", nil),
		"organizations empty disabled":       httptest.NewRequest(http.MethodGet, "/admin/organizations.list?disabled_status=", nil),
		"organizations unknown disabled":     httptest.NewRequest(http.MethodGet, "/admin/organizations.list?disabled_status=invalid", nil),
		"organizations out of range members": httptest.NewRequest(http.MethodGet, "/admin/organizations.list?min_members=-1", nil),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rec := httptest.NewRecorder()
			unauthenticatedHandler.ServeHTTP(rec, request)
			require.Equal(t, http.StatusUnauthorized, rec.Code)
		})
	}

	userinfoCalls := 0
	userinfo := userinfoOK("sub-auth-once", "operator@example.com")
	svc = newTestSessionService(t, newTestOIDCClient(t, func(w http.ResponseWriter, r *http.Request) {
		userinfoCalls++
		userinfo(w, r)
	}))
	sessionID, err := svc.sessions.Store(t.Context(), StoreParams{
		Email: "operator@example.com", Name: "Test Operator", OIDCSubject: "sub-auth-once", HD: testAdminHD,
		AccessToken: "access-token", RefreshToken: "refresh-token", ExpiresAt: time.Now().Add(time.Hour),
	})
	require.NoError(t, err)
	mux = goahttp.NewMuxer()
	Attach(mux, svc)
	req := httptest.NewRequest(http.MethodPost, "/admin/organization.features", bytes.NewBufferString(`{`))
	req.AddCookie(&http.Cookie{Name: constants.AdminSessionCookie, Value: sessionID})
	rec := httptest.NewRecorder()
	SessionMiddleware(mux).ServeHTTP(rec, req)
	require.Equal(t, http.StatusBadRequest, rec.Code)
	require.Equal(t, 1, userinfoCalls, "session must be verified before decoding the request body")
}

func TestGeneratedAdminRoutes_RejectOversizedJSONBody(t *testing.T) {
	t.Parallel()

	svc := newTestSessionService(t, newTestOIDCClient(t, userinfoOK("sub-oversized", "operator@example.com")))
	sessionID, err := svc.sessions.Store(t.Context(), StoreParams{
		Email: "operator@example.com", Name: "Test Operator", OIDCSubject: "sub-oversized", HD: testAdminHD,
		AccessToken: "access-token", RefreshToken: "refresh-token", ExpiresAt: time.Now().Add(time.Hour),
	})
	require.NoError(t, err)

	mux := goahttp.NewMuxer()
	Attach(mux, svc)
	req := httptest.NewRequest(http.MethodPost, "/admin/organization.features", bytes.NewReader(make([]byte, 1<<20+1)))
	req.AddCookie(&http.Cookie{Name: constants.AdminSessionCookie, Value: sessionID})
	rec := httptest.NewRecorder()
	SessionMiddleware(mux).ServeHTTP(rec, req)

	require.Equal(t, http.StatusRequestEntityTooLarge, rec.Code)
}
