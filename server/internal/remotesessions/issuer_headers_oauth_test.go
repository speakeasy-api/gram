package remotesessions_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/guardian"
	orgrepo "github.com/speakeasy-api/gram/server/internal/organizations/repo"
	"github.com/speakeasy-api/gram/server/internal/remotesessions"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/clientsecrets/clientsecretstest"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/remotesessionmetrics"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/repo"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/upstreamtokens/upstreamtokenstest"
	"github.com/speakeasy-api/gram/server/internal/testenv"
)

// seedStaticIssuerHeader stores a header on an issuer of the active
// organization, sealed as the product seals it.
func seedStaticIssuerHeader(t *testing.T, ctx context.Context, conn *pgxpool.Pool, issuer repo.RemoteSessionIssuer) {
	t.Helper()
	sealed, err := clientsecretstest.New(t, conn, testenv.NewEncryptionClient(t)).SealIssuerHeader(ctx, conn, activeOrganizationID(t, ctx), []byte("issuer-value"))
	require.NoError(t, err)
	require.NoError(t, repo.New(conn).InsertIssuerHeader(ctx, repo.InsertIssuerHeaderParams{RemoteSessionIssuerID: issuer.ID, IssuerUrl: issuer.Issuer, Name: "X-Access-Key", ValueOrgEncrypted: sealed}))
}

func withStaticIssuerHeader(o *syntheticLoginOptions) { o.staticIssuerHeader = true }

func TestStaticIssuerHeadersTokenGrants(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		trigger remotesessionmetrics.RefreshTrigger
	}{
		{"scheduled", remotesessionmetrics.RefreshTriggerScheduled},
		{"request", remotesessionmetrics.RefreshTriggerRequest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			type observed struct{ grant, client, header string }
			calls := make(chan observed, 4)
			handler := func(w http.ResponseWriter, r *http.Request) {
				calls <- observed{r.FormValue("grant_type"), r.FormValue("client_id"), r.Header.Get("X-Access-Key")}
				w.Header().Set("Content-Type", "application/json")
				_, _ = fmt.Fprint(w, `{"access_token":"access","refresh_token":"refresh","token_type":"Bearer","expires_in":3600}`)
			}
			suffix := "headers-" + tc.name
			ctx, env := newSyntheticExpiryEnv(t, suffix, handler, withStaticIssuerHeader)
			_, err := env.refresher.RefreshNow(ctx, env.session, "", tc.trigger, remotesessions.RefreshAttribution{})
			require.NoError(t, err)
			endpoint, err := env.mgr.LoadClientTokenEndpoint(ctx, env.clientID)
			require.NoError(t, err)
			_, err = endpoint.Post(ctx, url.Values{"grant_type": {"client_credentials"}})
			require.NoError(t, err)
			require.Len(t, calls, 3)
			for _, grant := range []string{"authorization_code", "refresh_token", "client_credentials"} {
				require.Equal(t, observed{grant, "synthetic-cid-" + suffix, "issuer-value"}, <-calls)
			}
		})
	}
}

func TestStaticIssuerHeadersRotation(t *testing.T) {
	t.Parallel()
	upstream := &rotationUpstream{refreshStatus: http.StatusUnauthorized, refreshBody: invalidClientBody}
	handler := upstream.handler()
	calls := make(chan string, 4)
	_, env := newSyntheticExpiryEnv(t, "headers-rotation", func(w http.ResponseWriter, r *http.Request) {
		calls <- r.Header.Get("X-Access-Key")
		handler(w, r)
	}, withStaticIssuerHeader)
	rejectedAt := time.Now().Add(-time.Hour)
	stageRegistration(t, env, issuerTokenEndpoint(t, env)+"/register", &rejectedAt, nil)
	mintLogin(t, env)
	require.EqualValues(t, 1, upstream.registrationAttempts.Load())
	require.Len(t, calls, 3)
	for range 3 {
		require.Equal(t, "issuer-value", <-calls)
	}
}

func TestStaticIssuerHeadersRegistration(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	calls := make(chan string, 6)
	origin := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls <- r.Header.Get("X-Access-Key")
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_, _ = fmt.Fprint(w, `{"client_id":"registered","client_secret":"client-secret","token_endpoint_auth_method":"client_secret_basic"}`)
	}))
	defer origin.Close()
	endpoint := origin.URL + "/register"
	q := repo.New(ti.conn)
	projectID := projectIDFromContext(t, ctx)
	params := repo.CreateRemoteSessionIssuerParams{
		ProjectID:                         conv.ToNullUUID(projectID),
		OrganizationID:                    conv.ToPGText(activeOrganizationID(t, ctx)),
		Slug:                              "headers-dcr",
		Issuer:                            origin.URL,
		AuthorizationEndpoint:             conv.ToPGText(origin.URL + "/authorize"),
		TokenEndpoint:                     conv.ToPGText(origin.URL + "/token"),
		RegistrationEndpoint:              conv.ToPGText(endpoint),
		ScopesSupported:                   []string{},
		GrantTypesSupported:               []string{},
		ResponseTypesSupported:            []string{},
		TokenEndpointAuthMethodsSupported: []string{"client_secret_basic"},
	}
	issuer, err := q.CreateRemoteSessionIssuer(ctx, params)
	require.NoError(t, err)
	seedStaticIssuerHeader(t, ctx, ti.conn, issuer)
	id := issuer.ID.String()
	legacyParams := params
	legacyParams.Slug = "legacy-project"
	legacyParams.Issuer = origin.URL + "/legacy"
	legacyParams.OrganizationID = conv.ToPGTextEmpty("")
	legacy, err := q.CreateRemoteSessionIssuer(ctx, legacyParams)
	require.NoError(t, err)
	require.False(t, legacy.OrganizationID.Valid)
	seedStaticIssuerHeader(t, ctx, ti.conn, legacy)
	legacyID := legacy.ID.String()
	orgParams := params
	orgParams.Slug = "org-headers-dcr"
	orgParams.ProjectID = uuid.NullUUID{}
	orgIssuer, err := q.CreateRemoteSessionIssuer(ctx, orgParams)
	require.NoError(t, err)
	seedStaticIssuerHeader(t, ctx, ti.conn, orgIssuer)
	orgID := orgIssuer.ID.String()
	otherOrg := "org-" + uuid.NewString()
	_, err = orgrepo.New(ti.conn).UpsertOrganizationMetadata(ctx, orgrepo.UpsertOrganizationMetadataParams{ID: otherOrg, Name: "Other", Slug: otherOrg})
	require.NoError(t, err)
	orgParams.OrganizationID = conv.ToPGText(otherOrg)
	otherOrgIssuer, err := q.CreateRemoteSessionIssuer(ctx, orgParams)
	require.NoError(t, err)
	other := createProject(t, ctx, ti.conn, "other-project-dcr")
	foreign := createRemoteIssuerInProject(t, ctx, ti.conn, other, "other-dcr").String()
	tunnelID := seedTunneledMcpServer(t, ctx, ti)
	tunnel := tunnelID.String()
	params.Slug = "headers-tunnel"
	params.Issuer = origin.URL + "/tunneled"
	params.TunneledMcpServerID = conv.ToNullUUID(tunnelID)
	tunneled, err := q.CreateRemoteSessionIssuer(ctx, params)
	require.NoError(t, err)
	for _, tc := range []struct {
		id, endpoint string
		tunnel       *string
		status       int
	}{
		{id, origin.URL + "/different", nil, http.StatusBadRequest},
		{foreign, endpoint, nil, http.StatusNotFound},
		{otherOrgIssuer.ID.String(), endpoint, nil, http.StatusNotFound},
		{tunneled.ID.String(), endpoint, nil, http.StatusBadRequest},
		{id, endpoint, &tunnel, http.StatusBadRequest},
		{"invalid", endpoint, nil, http.StatusBadRequest},
	} {
		resp := serveProxyRegister(t, ctx, ti, remotesessions.ProxyRegisterRequest{RemoteSessionIssuerID: &tc.id, RegistrationEndpoint: tc.endpoint, TunneledMcpServerID: tc.tunnel})
		require.Equal(t, tc.status, resp.Code, resp.Body.String())
	}
	require.Empty(t, calls)
	for _, selected := range []*string{nil, &id, &legacyID, &orgID} {
		resp := serveProxyRegister(t, ctx, ti, remotesessions.ProxyRegisterRequest{RemoteSessionIssuerID: selected, RegistrationEndpoint: endpoint})
		require.Equal(t, http.StatusOK, resp.Code, resp.Body.String())
	}
	userIssuer := createUserSessionIssuer(t, ctx, ti.conn, "headers-register-issuer")
	resource, _ := fakeResource(t, nil)
	target := createServerIdentityTargetAt(t, ctx, ti, "headers-register", resource.URL, userIssuer)
	result, err := ti.service.CommitServerIdentityConfiguration(ctx, autoServerIdentityPayload(target, issuer.ID))
	require.NoError(t, err)
	require.Equal(t, "registered", *result.Status)
	require.Len(t, calls, 5)
	require.Empty(t, <-calls, "the dashboard cannot infer an issuer from an endpoint")
	for range 4 {
		require.Equal(t, "issuer-value", <-calls)
	}
}

func TestStaticIssuerHeadersUserinfoAndIntrospection(t *testing.T) {
	t.Parallel()
	calls := make(chan string, 4)
	record := func(body string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			calls <- r.URL.Path + "=" + r.Header.Get("X-Access-Key")
			jsonHandler(http.StatusOK, body)(w, r)
		}
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/userinfo", record(`{"sub":"user-123"}`))
	mux.HandleFunc("/introspect", record(`{"active":true,"sub":"user-123"}`))
	mux.HandleFunc("/", plainTokenHandler(false))
	ctx, env := newSyntheticExpiryEnv(t, "headers-userinfo", mux.ServeHTTP, withStaticIssuerHeader,
		withIDTokenIssuer(newIDTokenIssuer(t)), withEnrichmentAS(newEnrichmentAS(t)))
	require.Equal(t, "user-123", env.session.UpstreamSubject.String)
	require.Equal(t, "/userinfo=issuer-value", <-calls)

	_, err := env.mgr.EnrichRemoteSession(ctx, env.ref(env.session))
	require.NoError(t, err)
	close(calls)
	var seen []string
	for call := range calls {
		seen = append(seen, call)
	}
	require.Contains(t, seen, "/introspect=issuer-value")
}

func TestStaticIssuerHeadersRevocation(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		deleted bool
	}{{"live issuer", false}, {"deleted issuer", true}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx, ti := newTestService(t)
			calls := make(chan string, 2)
			upstream := httptest.NewTLSServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
				calls <- r.Header.Get("X-Access-Key")
			}))
			t.Cleanup(upstream.Close)
			fx := seedRevocableSession(t, ctx, ti, "revoke-headers", upstream.URL+"/revoke", "s3cret", true)
			q := repo.New(ti.conn)
			_, err := q.UpdateRemoteSessionIssuer(ctx, repo.UpdateRemoteSessionIssuerParams{ID: fx.issuerID, ProjectID: conv.ToNullUUID(fx.projectID), Issuer: conv.ToPGText(upstream.URL), RevocationEndpoint: conv.ToPGText(upstream.URL + "/revoke")})
			require.NoError(t, err)
			seedStaticIssuerHeader(t, ctx, ti.conn, repo.RemoteSessionIssuer{ID: fx.issuerID, Issuer: upstream.URL})
			if tc.deleted {
				n, err := q.SoftDeleteRemoteSessionIssuerFixture(ctx, fx.issuerID)
				require.NoError(t, err)
				require.EqualValues(t, 1, n)
			}
			policy, err := guardian.NewUnsafePolicy(testenv.NewTracerProvider(t), nil, guardian.WithTLSRootCAs(testIssuerTLSRootCAs))
			require.NoError(t, err)
			enc := testenv.NewEncryptionClient(t)
			revoker := remotesessions.NewUpstreamRevoker(testenv.NewLogger(t), testenv.NewTracerProvider(t), testenv.NewMeterProvider(t), ti.conn, enc,
				clientsecretstest.New(t, ti.conn, enc), upstreamtokenstest.New(t, ti.conn, enc), policy, nil)
			revoker.RevokeUnstoredDetached(ctx, fx.clientID, "access", "refresh")
			require.Len(t, calls, 1)
			require.Equal(t, "issuer-value", <-calls)
		})
	}
}
