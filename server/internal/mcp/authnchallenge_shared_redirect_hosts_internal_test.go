package mcp

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"

	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/mcp/mcpmetrics"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionattempts"
	"github.com/speakeasy-api/gram/server/internal/mcpservers/upstreamclients/authclientbackfill"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/testenv/testrepo"
	usersessionsrepo "github.com/speakeasy-api/gram/server/internal/usersessions/repo"
)

// TestSharedAuthorizeRejectionRereadsRedirectHosts covers a rejected resource
// indicator answered from an issuer snapshot that predates a policy change.
// The response must follow the current policy, not the snapshot.
func TestSharedAuthorizeRejectionRereadsRedirectHosts(t *testing.T) {
	t.Parallel()
	pool, err := TestInfra.CloneTestDatabase(t, "mcp_shared_redirect_hosts")
	require.NoError(t, err)
	ctx := t.Context()
	org := "org_" + uuid.NewString()
	require.NoError(t, authclientbackfill.New(pool).SeedOrganizationFixture(ctx, org))

	repo := usersessionsrepo.New(pool)
	issuer, err := repo.CreateOrganizationUserSessionIssuer(ctx, usersessionsrepo.CreateOrganizationUserSessionIssuerParams{
		OrganizationID: conv.ToPGText(org), Slug: "org-issuer", AuthnChallengeMode: "interactive",
		SessionDuration: pgtype.Interval{Microseconds: int64(time.Hour / time.Microsecond), Valid: true},
	})
	require.NoError(t, err)
	rows, err := testrepo.New(pool).SetUserSessionIssuerAuthorizationServerModeFixture(ctx, testrepo.SetUserSessionIssuerAuthorizationServerModeFixtureParams{AuthorizationServerMode: "shared", IssuerID: issuer.ID, OrganizationID: org})
	require.NoError(t, err)
	require.EqualValues(t, 1, rows)

	const redirectURI = "http://127.0.0.1:33418/callback"
	client, err := repo.CreateUserSessionClient(ctx, usersessionsrepo.CreateUserSessionClientParams{
		ClientID: "client-" + uuid.NewString(), ClientName: "Test client", RedirectUris: []string{redirectURI},
		TokenEndpointAuthMethod: "none", UserSessionIssuerID: issuer.ID,
	})
	require.NoError(t, err)

	setHosts := func(hosts ...string) {
		t.Helper()
		_, err := repo.UpdateOrganizationUserSessionIssuer(ctx, usersessionsrepo.UpdateOrganizationUserSessionIssuerParams{AllowedRedirectHosts: hosts, ID: issuer.ID, OrganizationID: org})
		require.NoError(t, err)
	}

	base, err := url.Parse("https://platform.example")
	require.NoError(t, err)
	reader := sdkmetric.NewManualReader()
	logger := testenv.NewLogger(t)
	s := &Service{db: pool, serverURL: base, logger: logger, metrics: mcpmetrics.NewMetrics(sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)).Meter("test"), logger)}
	// The snapshot still allows the callback host.
	snapshot := &sharedIssuer{
		authorizationServer:  &sharedAuthorizationServer{issuerID: issuer.ID, issuer: base.String() + "/oauth/usi/" + issuer.ID.String()},
		allowedRedirectHosts: []string{"127.0.0.1"},
		organizationID:       org,
		logger:               s.logger,
	}
	reject := func() *httptest.ResponseRecorder {
		t.Helper()
		q := url.Values{
			"response_type":         {"code"},
			"client_id":             {client.ClientID},
			"redirect_uri":          {redirectURI},
			"code_challenge":        {"E9Melhoa2OwvFrEMTJguCHaoeK1t8URWbuGJSstw-cM"},
			"code_challenge_method": {"S256"},
			"state":                 {"client-state"},
		}
		r := httptest.NewRequestWithContext(ctx, http.MethodGet, "/oauth/usi/"+issuer.ID.String()+"/authorize?"+q.Encode(), nil)
		w := httptest.NewRecorder()
		require.NoError(t, s.rejectSharedAuthorizeResource(w, r, snapshot, sharedResourceMissing))
		return w
	}

	setHosts("127.0.0.1")
	w := reject()
	require.Equal(t, http.StatusFound, w.Code, "an allowed loopback callback receives the error redirect")
	require.Contains(t, w.Header().Get("Location"), "client-state")
	require.Zero(t, hostDeniedRefusals(t, reader))

	setHosts("other.example")
	w = reject()
	require.Equal(t, http.StatusBadRequest, w.Code)
	require.Empty(t, w.Header().Get("Location"))
	require.NotContains(t, w.Body.String(), "client-state")
	require.Equal(t, int64(1), hostDeniedRefusals(t, reader), "the host denial is recorded alongside the resource rejection")
}

// hostDeniedRefusals totals the no-row refusals recorded for a shared
// authorize request whose callback host the policy denied.
func hostDeniedRefusals(t *testing.T, reader *sdkmetric.ManualReader) int64 {
	t.Helper()
	var collected metricdata.ResourceMetrics
	require.NoError(t, reader.Collect(t.Context(), &collected))
	want := attr.OAuthFailureReason("authorize_" + mcpconnectionattempts.CodeRedirectHostDenied.String())
	total := int64(0)
	for _, scope := range collected.ScopeMetrics {
		for _, m := range scope.Metrics {
			if m.Name != "mcp.connection.refusals_without_row" {
				continue
			}
			sum, ok := m.Data.(metricdata.Sum[int64])
			require.True(t, ok)
			for _, point := range sum.DataPoints {
				if value, found := point.Attributes.Value(want.Key); found && value == want.Value {
					total += point.Value
				}
			}
		}
	}
	return total
}
