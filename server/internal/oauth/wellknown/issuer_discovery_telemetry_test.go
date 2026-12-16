package wellknown

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/guardian"
	"github.com/speakeasy-api/gram/server/internal/testenv"
)

func TestHTTPStatusClass(t *testing.T) {
	t.Parallel()

	for status, want := range map[int]string{0: "none", 200: "2xx", 302: "3xx", 404: "4xx", 503: "5xx"} {
		require.Equal(t, want, httpStatusClass(status), "status %d", status)
	}
}

// A document served only at the OpenID appended location is found there, and
// the info record names that family and the issuer host so the issuers that
// need a non-standard location can be listed.
func TestIssuerDiscoveryLogsTheFamilyThatFoundMetadata(t *testing.T) {
	t.Parallel()

	var server *httptest.Server
	server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/tenant/.well-known/openid-configuration" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		assert.NoError(t, json.NewEncoder(w).Encode(map[string]string{
			"issuer":                 server.URL + "/tenant",
			"authorization_endpoint": server.URL + "/authorize",
			"token_endpoint":         server.URL + "/token",
		}))
	}))
	defer server.Close()

	policy, err := guardian.NewUnsafePolicy(testenv.NewTracerProvider(t), nil)
	require.NoError(t, err)
	var logs bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logs, nil))

	result, err := IssuerDiscoverer{Caller: "test_caller", Mode: MergedIssuerDiscoveryMode, Client: nil, Policy: policy, Logger: logger}.Discover(t.Context(), server.URL+"/tenant")
	require.NoError(t, err)
	require.Equal(t, server.URL+"/tenant", result.Document.Issuer)

	var record map[string]any
	require.NoError(t, json.Unmarshal(logs.Bytes(), &record), "exactly one probe found the document")
	host, err := url.Parse(server.URL)
	require.NoError(t, err)
	require.Equal(t, "issuer metadata found", record["msg"])
	require.Equal(t, "INFO", record["level"])
	require.Equal(t, "test_caller", record[string(attr.OAuthIssuerDiscoveryCallerKey)])
	require.Equal(t, "merged", record[string(attr.OAuthIssuerDiscoveryModeKey)])
	require.Equal(t, string(IssuerURLOIDCAppended), record[string(attr.OAuthIssuerDiscoveryURLFamilyKey)])
	require.Equal(t, true, record[string(attr.OAuthIssuerDiscoveryLoopbackHTTPKey)])
	require.Equal(t, "found", record[string(attr.OAuthIssuerDiscoveryOutcomeKey)])
	require.Equal(t, "2xx", record[string(attr.OAuthIssuerDiscoveryStatusClassKey)])
	require.Equal(t, "primary", record[string(attr.OAuthIssuerDiscoveryContributionKey)])
	require.Equal(t, host.Host, record[string(attr.ServerAddressKey)])
}

// When RFC 8414 discovery finds the document, a same-issuer OpenID document
// is still probed and merged. Telemetry separates the selected document from
// the supplement and reports whether the supplement changed the result, so
// dependence on the second specification can be measured.
func TestIssuerDiscoveryReportsWhetherTheSupplementChangedTheResult(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		openIDExtra  map[string]string
		contribution string
	}{
		"identical OpenID document":     {openIDExtra: map[string]string{}, contribution: "supplement_unchanged"},
		"OpenID document adds jwks_uri": {openIDExtra: map[string]string{"jwks_uri": "/jwks"}, contribution: "supplement_changed"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			var server *httptest.Server
			server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				document := map[string]any{
					"issuer":                 server.URL,
					"authorization_endpoint": server.URL + "/authorize",
					"token_endpoint":         server.URL + "/token",
				}
				switch r.URL.Path {
				case "/.well-known/oauth-authorization-server":
				case "/.well-known/openid-configuration":
					for k, v := range tc.openIDExtra {
						document[k] = server.URL + v
					}
				default:
					http.NotFound(w, r)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				assert.NoError(t, json.NewEncoder(w).Encode(document))
			}))
			defer server.Close()

			policy, err := guardian.NewUnsafePolicy(testenv.NewTracerProvider(t), nil)
			require.NoError(t, err)
			var logs bytes.Buffer
			logger := slog.New(slog.NewJSONHandler(&logs, nil))

			_, err = IssuerDiscoverer{Caller: "test_caller", Mode: MergedIssuerDiscoveryMode, Client: nil, Policy: policy, Logger: logger}.Discover(t.Context(), server.URL)
			require.NoError(t, err)

			got := map[string]string{}
			decoder := json.NewDecoder(&logs)
			for decoder.More() {
				var record map[string]any
				require.NoError(t, decoder.Decode(&record))
				family, _ := record[string(attr.OAuthIssuerDiscoveryURLFamilyKey)].(string)
				contribution, _ := record[string(attr.OAuthIssuerDiscoveryContributionKey)].(string)
				got[family] = contribution
			}
			require.Equal(t, map[string]string{
				string(IssuerURLRFC8414PathInserted): "primary",
				string(IssuerURLOIDCPathInserted):    tc.contribution,
			}, got)
		})
	}
}

func TestIssuerDiscoveryDoesNotLogMisses(t *testing.T) {
	t.Parallel()

	server := httptest.NewServer(http.NotFoundHandler())
	defer server.Close()

	policy, err := guardian.NewUnsafePolicy(testenv.NewTracerProvider(t), nil)
	require.NoError(t, err)
	var logs bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logs, nil))

	_, err = IssuerDiscoverer{Caller: "test_caller", Mode: MergedIssuerDiscoveryMode, Client: nil, Policy: policy, Logger: logger}.Discover(t.Context(), server.URL)
	require.Error(t, err)
	require.Empty(t, logs.String())
}

type responseAndErrorDoer struct {
	status int
	err    error
}

func (d responseAndErrorDoer) Do(*http.Request) (*http.Response, error) {
	return &http.Response{StatusCode: d.status, Header: http.Header{}, Body: http.NoBody}, d.err
}

// A refused redirect has no deciding status, but its 3xx is what the probe
// received, so telemetry reports it instead of "none".
func TestRefusedRedirectReportsItsStatusClass(t *testing.T) {
	t.Parallel()

	client := responseAndErrorDoer{status: http.StatusFound, err: &url.Error{Op: "Get", URL: "https://idp.example.com/next", Err: errIssuerDiscoveryRedirectRefused}}
	_, err := fetchIssuerDocument(t.Context(), client, MergedIssuerDiscoveryMode, "https://idp.example.com/.well-known/oauth-authorization-server")
	require.NotNil(t, err)
	require.False(t, err.Transient())
	require.Equal(t, 0, err.Status)
	require.Equal(t, "3xx", httpStatusClass(err.telemetryStatus()))
}

// Fetch reports found only for a document that names the requested issuer and
// carries both endpoints, the same bar Discover applies.
func TestFetchDoesNotReportAnotherIssuersDocumentAsFound(t *testing.T) {
	t.Parallel()

	for name, document := range map[string]map[string]string{
		"another issuer": {
			"issuer":                 "https://idp.example.com/other",
			"authorization_endpoint": "https://idp.example.com/authorize",
			"token_endpoint":         "https://idp.example.com/token",
		},
		"no token endpoint": {
			"issuer":                 "https://idp.example.com",
			"authorization_endpoint": "https://idp.example.com/authorize",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			body, err := json.Marshal(document)
			require.NoError(t, err)
			client := jsonDoer{body: body}
			var logs bytes.Buffer
			logger := slog.New(slog.NewJSONHandler(&logs, nil))

			_, fetchErr := IssuerDiscoverer{Caller: "test_caller", Mode: FederatedOIDCDiscoveryMode, Client: client, Policy: nil, Logger: logger}.Fetch(t.Context(), "https://idp.example.com", IssuerURLOIDCAppended)
			require.NotNil(t, fetchErr)
			require.ErrorIs(t, fetchErr, ErrInvalidIssuerDocument)
			require.False(t, fetchErr.Transient())
			require.Empty(t, logs.String())
		})
	}
}

// Fetch derives the URL it probes from the issuer and family, so the caller
// cannot point it at a location the mode does not allow.
func TestFetchProbesTheFamilyLocationForTheIssuer(t *testing.T) {
	t.Parallel()

	body, err := json.Marshal(map[string]string{
		"issuer":                 "https://idp.example.com/tenant/",
		"authorization_endpoint": "https://idp.example.com/authorize",
		"token_endpoint":         "https://idp.example.com/token",
	})
	require.NoError(t, err)
	client := &recordingJSONDoer{jsonDoer: jsonDoer{body: body}, urls: nil}

	_, fetchErr := IssuerDiscoverer{Caller: "test_caller", Mode: FederatedOIDCDiscoveryMode, Client: client, Policy: nil, Logger: nil}.Fetch(t.Context(), "https://idp.example.com/tenant/", IssuerURLOIDCAppended)
	require.Nil(t, fetchErr)
	require.Equal(t, []string{"https://idp.example.com/tenant/.well-known/openid-configuration"}, client.urls)
}

// origin_root is two URLs for an issuer with a path and none for one without,
// so Fetch, which probes exactly one, refuses it before any request.
func TestFetchRefusesAFamilyThatIsNotOneLocation(t *testing.T) {
	t.Parallel()

	for _, issuer := range []string{"https://idp.example.com/tenant", "https://idp.example.com"} {
		client := &recordingJSONDoer{jsonDoer: jsonDoer{body: nil}, urls: nil}
		_, fetchErr := IssuerDiscoverer{Caller: "test_caller", Mode: MergedIssuerDiscoveryMode, Client: client, Policy: nil, Logger: nil}.Fetch(t.Context(), issuer, IssuerURLOriginRoot)
		require.NotNil(t, fetchErr, issuer)
		require.True(t, fetchErr.Definitive(), issuer)
		require.Empty(t, client.urls, issuer)
	}
}

type recordingJSONDoer struct {
	jsonDoer
	urls []string
}

func (d *recordingJSONDoer) Do(req *http.Request) (*http.Response, error) {
	d.urls = append(d.urls, req.URL.String())
	return d.jsonDoer.Do(req)
}

type jsonDoer struct {
	body []byte
}

func (d jsonDoer) Do(*http.Request) (*http.Response, error) {
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(bytes.NewReader(d.body))}, nil
}
