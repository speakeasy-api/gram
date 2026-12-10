package platformmcp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"testing/iotest"
	"time"
	"unicode/utf8"

	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/oauthwire"
	platformoauth "github.com/speakeasy-api/gram/server/internal/platformmcp/oauth"
	"github.com/speakeasy-api/gram/server/internal/requestorigin"
	"github.com/speakeasy-api/gram/server/internal/usersessions/dcr"
)

// newRegistrationTestOAuthHTTP builds an authorization server with the given
// registration admission mode whose telemetry records every registration.
func newRegistrationTestOAuthHTTP(t *testing.T, mode dcr.Mode) (*OAuthHTTP, *testOAuthTelemetry) {
	t.Helper()

	service := newTestOAuthHTTP(t)
	telemetry := &testOAuthTelemetry{}
	service.telemetry = telemetry
	service.dcrAdmissionMode = mode
	return service, telemetry
}

func serveRegistration(t *testing.T, service *OAuthHTTP, contentType string, body io.Reader) *httptest.ResponseRecorder {
	t.Helper()

	request := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/platform-mcp/register", body)
	if contentType != "" {
		request.Header.Set("Content-Type", contentType)
	}
	response := httptest.NewRecorder()
	service.RegisterHandler().ServeHTTP(response, request)
	return response
}

func requireOAuthErrorCode(t *testing.T, response *httptest.ResponseRecorder, code string) {
	t.Helper()

	var body struct {
		Error string `json:"error"`
	}
	require.NoError(t, json.Unmarshal(response.Body.Bytes(), &body), response.Body.String())
	require.Equal(t, code, body.Error)
}

func authorizationServerMetadata(t *testing.T, service *OAuthHTTP) map[string]any {
	t.Helper()

	response := httptest.NewRecorder()
	service.AuthorizationServerHandler().ServeHTTP(response, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/.well-known/oauth-authorization-server/platform-mcp", nil))
	require.Equal(t, http.StatusOK, response.Code)
	var metadata map[string]any
	require.NoError(t, json.Unmarshal(response.Body.Bytes(), &metadata))
	return metadata
}

// unreadBody fails the test if the handler reads the request body.
type unreadBody struct {
	t *testing.T
}

func (b unreadBody) Read([]byte) (int, error) {
	b.t.Error("the registration request body was read")
	return 0, io.EOF
}

// cutShortBody delivers the start of a JSON document and then fails the way
// a transport does when the caller goes away mid-body.
type cutShortBody struct {
	delivered bool
}

func (b *cutShortBody) Read(p []byte) (int, error) {
	if b.delivered {
		return 0, io.ErrUnexpectedEOF
	}
	b.delivered = true
	return copy(p, `{"client_name":`), nil
}

// failingWriteResponseWriter accepts headers but fails every body write, as
// a connection the caller has dropped does.
type failingWriteResponseWriter struct {
	header http.Header
}

func (w *failingWriteResponseWriter) Header() http.Header { return w.header }

func (w *failingWriteResponseWriter) WriteHeader(int) {}

func (w *failingWriteResponseWriter) Write([]byte) (int, error) { return 0, io.ErrClosedPipe }

// refusalReadTimeout bounds how long the HTTP/1.1 refusal test waits for the
// 403. The server answers in milliseconds once it stops draining the body;
// without the fix it waits for a body that never arrives, so any generous
// bound tells the two apart.
const refusalReadTimeout = 5 * time.Second

// failingRegisterStore refuses to store registered clients.
type failingRegisterStore struct {
	platformoauth.Store
}

func (failingRegisterStore) RegisterClient(context.Context, platformoauth.Client) error {
	return errors.New("store unavailable")
}

func TestNewOAuthHTTPAppliesPlatformDCRAdmissionMode(t *testing.T) {
	t.Parallel()

	service := newTestOAuthHTTP(t)

	require.Equal(t, platformDCRAdmissionMode, service.dcrAdmissionMode)
}

func TestOAuthHTTPMetadataOmitsRegistrationEndpointWhileDCRDisabled(t *testing.T) {
	t.Parallel()

	service, _ := newRegistrationTestOAuthHTTP(t, dcr.ModeDisabled)

	metadata := authorizationServerMetadata(t, service)

	require.NotContains(t, metadata, "registration_endpoint")
	require.ElementsMatch(t, []any{oauthwire.AuthMethodClientSecretBasic, oauthwire.AuthMethodClientSecretPost, oauthwire.AuthMethodNone}, metadata["token_endpoint_auth_methods_supported"], "confidential clients registered earlier still authenticate at the token endpoint")
	require.NotContains(t, metadata["grant_types_supported"], oauthwire.GrantTypeJWTBearer)
}

func TestOAuthHTTPMetadataAdvertisesRegistrationEndpointWhileDCREnabled(t *testing.T) {
	t.Parallel()

	service, _ := newRegistrationTestOAuthHTTP(t, dcr.ModeEnabled)

	metadata := authorizationServerMetadata(t, service)

	require.Equal(t, "https://gram.example/platform-mcp/register", metadata["registration_endpoint"])
}

func TestOAuthHTTPRegisterRefusesWithoutReadingBodyWhileDCRDisabled(t *testing.T) {
	t.Parallel()

	service, telemetry := newRegistrationTestOAuthHTTP(t, dcr.ModeDisabled)

	response := serveRegistration(t, service, "application/json", unreadBody{t: t})

	require.Equal(t, http.StatusForbidden, response.Code)
	requireOAuthErrorCode(t, response, "access_denied")
	require.Contains(t, response.Body.String(), "client ID metadata documents")
	require.Equal(t, []ClientRegistration{{Outcome: dcr.OutcomeDeniedDisabled, Reason: dcr.ReasonDisabled, AuthMethod: ""}}, telemetry.registrations)
}

func TestOAuthHTTPRegisterRefusesHTTP1BeforeTheBodyArrives(t *testing.T) {
	t.Parallel()

	service, _ := newRegistrationTestOAuthHTTP(t, dcr.ModeDisabled)
	server := httptest.NewServer(service.RegisterHandler())
	t.Cleanup(server.Close)
	conn, err := (&net.Dialer{}).DialContext(t.Context(), "tcp", server.Listener.Addr().String())
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })
	require.NoError(t, conn.SetDeadline(time.Now().Add(refusalReadTimeout)))

	// Declare a full registration body but send only its first byte, as a
	// slow or stalled upload does.
	body := `{"client_name":"test client","redirect_uris":["http://127.0.0.1:3000/callback"],"token_endpoint_auth_method":"none"}`
	_, err = fmt.Fprintf(conn, "POST /platform-mcp/register HTTP/1.1\r\nHost: gram.example\r\nContent-Type: application/json\r\nContent-Length: %d\r\n\r\n%s", len(body), body[:1])
	require.NoError(t, err)

	response, err := http.ReadResponse(bufio.NewReader(conn), nil)
	require.NoError(t, err, "the refusal must not wait for the rest of the body")
	t.Cleanup(func() { _ = response.Body.Close() })
	require.Equal(t, http.StatusForbidden, response.StatusCode)
	require.True(t, response.Close)
}

func TestOAuthHTTPRegisterRefusalKeepsHTTP2ConnectionOpen(t *testing.T) {
	t.Parallel()

	service, _ := newRegistrationTestOAuthHTTP(t, dcr.ModeDisabled)
	request := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/platform-mcp/register", unreadBody{t: t})
	request.Proto, request.ProtoMajor, request.ProtoMinor = "HTTP/2.0", 2, 0
	response := httptest.NewRecorder()

	service.RegisterHandler().ServeHTTP(response, request)

	require.Equal(t, http.StatusForbidden, response.Code)
	require.Empty(t, response.Header().Get("Connection"))
}

func TestOAuthHTTPRegisterRefusesWhenAdmissionModeIsUnset(t *testing.T) {
	t.Parallel()

	service, telemetry := newRegistrationTestOAuthHTTP(t, "")

	response := serveRegistration(t, service, "application/json", strings.NewReader(`{"client_name":"test client","redirect_uris":["http://127.0.0.1:3000/callback"],"token_endpoint_auth_method":"none"}`))

	require.Equal(t, http.StatusForbidden, response.Code)
	require.NotContains(t, authorizationServerMetadata(t, service), "registration_endpoint")
	require.Equal(t, []ClientRegistration{{Outcome: dcr.OutcomeDeniedDisabled, Reason: dcr.ReasonDisabled, AuthMethod: ""}}, telemetry.registrations)
}

func TestOAuthHTTPRegisterRecordsRegisteredPublicClient(t *testing.T) {
	t.Parallel()

	service, telemetry := newRegistrationTestOAuthHTTP(t, dcr.ModeEnabled)

	response := serveRegistration(t, service, "application/json", strings.NewReader(`{"client_name":"test client","redirect_uris":["http://127.0.0.1:3000/callback"],"token_endpoint_auth_method":"none"}`))

	require.Equal(t, http.StatusCreated, response.Code, response.Body.String())
	var registered struct {
		ClientID     string `json:"client_id"`
		ClientSecret string `json:"client_secret"`
	}
	require.NoError(t, json.Unmarshal(response.Body.Bytes(), &registered))
	require.NotEmpty(t, registered.ClientID)
	require.Empty(t, registered.ClientSecret)
	stored, err := service.store.GetClient(t.Context(), registered.ClientID)
	require.NoError(t, err)
	require.Equal(t, "test client", stored.Name)
	require.Equal(t, []ClientRegistration{{Outcome: dcr.OutcomeRegistered, Reason: dcr.ReasonNone, AuthMethod: oauthwire.AuthMethodNone}}, telemetry.registrations)
}

func TestOAuthHTTPRegisterRecordsRegisteredConfidentialClient(t *testing.T) {
	t.Parallel()

	service, telemetry := newRegistrationTestOAuthHTTP(t, dcr.ModeEnabled)

	response := serveRegistration(t, service, "application/json", strings.NewReader(`{"client_name":"test client","redirect_uris":["https://client.example/callback"],"token_endpoint_auth_method":"client_secret_basic"}`))

	require.Equal(t, http.StatusCreated, response.Code, response.Body.String())
	require.Contains(t, response.Body.String(), `"client_secret"`)
	require.Equal(t, []ClientRegistration{{Outcome: dcr.OutcomeRegistered, Reason: dcr.ReasonNone, AuthMethod: oauthwire.AuthMethodClientSecretBasic}}, telemetry.registrations)
}

func TestOAuthHTTPRegisterRecordsMalformedRequests(t *testing.T) {
	t.Parallel()

	validBody := `{"client_name":"test client","redirect_uris":["http://127.0.0.1:3000/callback"],"token_endpoint_auth_method":"none"}`
	for _, tc := range []struct {
		name        string
		contentType string
		body        string
		reason      dcr.Reason
	}{
		{name: "form content type", contentType: "application/x-www-form-urlencoded", body: validBody, reason: dcr.ReasonContentType},
		{name: "missing content type", contentType: "", body: validBody, reason: dcr.ReasonContentType},
		{name: "oversized body", contentType: "application/json", body: `{"client_name":"` + strings.Repeat("a", registrationMaxBodyBytes) + `"}`, reason: dcr.ReasonBodyTooLarge},
		{name: "truncated JSON", contentType: "application/json", body: `{"client_name":`, reason: dcr.ReasonInvalidJSON},
		{name: "not JSON", contentType: "application/json", body: `client_name=test`, reason: dcr.ReasonInvalidJSON},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			service, telemetry := newRegistrationTestOAuthHTTP(t, dcr.ModeEnabled)

			response := serveRegistration(t, service, tc.contentType, strings.NewReader(tc.body))

			require.Equal(t, http.StatusBadRequest, response.Code, response.Body.String())
			requireOAuthErrorCode(t, response, "invalid_client_metadata")
			require.Equal(t, []ClientRegistration{{Outcome: dcr.OutcomeMalformed, Reason: tc.reason, AuthMethod: ""}}, telemetry.registrations)
		})
	}
}

func TestOAuthHTTPRegisterRecordsInvalidClientMetadata(t *testing.T) {
	t.Parallel()

	service, telemetry := newRegistrationTestOAuthHTTP(t, dcr.ModeEnabled)
	body := fmt.Sprintf(`{"client_name":"ID-JAG client","grant_types":[%q],"token_endpoint_auth_method":"client_secret_basic"}`, oauthwire.GrantTypeJWTBearer)

	response := serveRegistration(t, service, "application/json", strings.NewReader(body))

	require.Equal(t, http.StatusBadRequest, response.Code)
	requireOAuthErrorCode(t, response, "invalid_client_metadata")
	require.Equal(t, []ClientRegistration{{Outcome: dcr.OutcomeInvalid, Reason: dcr.ReasonInvalidClientMetadata, AuthMethod: ""}}, telemetry.registrations)
}

func TestOAuthHTTPRegisterRecordsBodyCutShortAsCanceled(t *testing.T) {
	t.Parallel()

	service, telemetry := newRegistrationTestOAuthHTTP(t, dcr.ModeEnabled)

	response := serveRegistration(t, service, "application/json", &cutShortBody{})

	require.Equal(t, http.StatusBadRequest, response.Code)
	requireOAuthErrorCode(t, response, "invalid_request")
	require.Equal(t, []ClientRegistration{{Outcome: dcr.OutcomeError, Reason: dcr.ReasonCanceled, AuthMethod: ""}}, telemetry.registrations)
}

// A body that ends cleanly partway through a value after the deadline has run
// out is reported by the decoder as io.ErrUnexpectedEOF, the same error a
// caller cutting its body short gives. The deadline decides, so it is an
// internal error rather than a canceled request.
func TestOAuthHTTPRegisterRecordsBodyCutShortAfterTheDeadlineAsInternal(t *testing.T) {
	t.Parallel()

	service, telemetry := newRegistrationTestOAuthHTTP(t, dcr.ModeEnabled)
	ctx, cancel := context.WithDeadline(t.Context(), time.Now().Add(-time.Second))
	defer cancel()
	request := httptest.NewRequestWithContext(ctx, http.MethodPost, "/platform-mcp/register", strings.NewReader(`{"client_name":`))
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()

	service.RegisterHandler().ServeHTTP(response, request)

	require.Equal(t, http.StatusInternalServerError, response.Code)
	requireOAuthErrorCode(t, response, "server_error")
	require.Equal(t, []ClientRegistration{{Outcome: dcr.OutcomeError, Reason: dcr.ReasonInternal, AuthMethod: ""}}, telemetry.registrations)
}

// An HTTP/2 stream the caller reset mid-body is the caller going away, even
// when its body reports the reset before the request context is canceled.
func TestOAuthHTTPRegisterRecordsStreamResetAsCanceled(t *testing.T) {
	t.Parallel()

	service, telemetry := newRegistrationTestOAuthHTTP(t, dcr.ModeEnabled)

	response := serveRegistration(t, service, "application/json", iotest.ErrReader(errors.New("client disconnected")))

	require.Equal(t, http.StatusBadRequest, response.Code)
	requireOAuthErrorCode(t, response, "invalid_request")
	require.Equal(t, []ClientRegistration{{Outcome: dcr.OutcomeError, Reason: dcr.ReasonCanceled, AuthMethod: ""}}, telemetry.registrations)
}

// A body read the server timed out says nothing of the caller, so it is
// Speakeasy's error, and still not a malformed request.
func TestOAuthHTTPRegisterRecordsBodyReadTimeoutAsInternal(t *testing.T) {
	t.Parallel()

	service, telemetry := newRegistrationTestOAuthHTTP(t, dcr.ModeEnabled)

	response := serveRegistration(t, service, "application/json", iotest.ErrReader(fmt.Errorf("%w", os.ErrDeadlineExceeded)))

	require.Equal(t, http.StatusInternalServerError, response.Code)
	requireOAuthErrorCode(t, response, "server_error")
	require.Equal(t, []ClientRegistration{{Outcome: dcr.OutcomeError, Reason: dcr.ReasonInternal, AuthMethod: ""}}, telemetry.registrations)
}

func TestOAuthHTTPRegisterRecordsInternalError(t *testing.T) {
	t.Parallel()

	service, telemetry := newRegistrationTestOAuthHTTP(t, dcr.ModeEnabled)
	service.store = failingRegisterStore{Store: service.store}

	response := serveRegistration(t, service, "application/json", strings.NewReader(`{"client_name":"test client","redirect_uris":["http://127.0.0.1:3000/callback"],"token_endpoint_auth_method":"none"}`))

	require.Equal(t, http.StatusInternalServerError, response.Code)
	requireOAuthErrorCode(t, response, "server_error")
	require.Equal(t, []ClientRegistration{{Outcome: dcr.OutcomeError, Reason: dcr.ReasonInternal, AuthMethod: ""}}, telemetry.registrations)
}

func TestOAuthHTTPRegisterRecordsUndeliveredResponseAsError(t *testing.T) {
	t.Parallel()

	service, telemetry := newRegistrationTestOAuthHTTP(t, dcr.ModeEnabled)
	request := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/platform-mcp/register", strings.NewReader(`{"client_name":"test client","redirect_uris":["https://client.example/callback"],"token_endpoint_auth_method":"client_secret_basic"}`))
	request.Header.Set("Content-Type", "application/json")

	service.RegisterHandler().ServeHTTP(&failingWriteResponseWriter{header: http.Header{}}, request)

	require.Equal(t, []ClientRegistration{{Outcome: dcr.OutcomeError, Reason: dcr.ReasonInternal, AuthMethod: ""}}, telemetry.registrations)
}

func TestOAuthHTTPRegisterRefusalLogNamesBoundedUserAgentAndStampedHost(t *testing.T) {
	t.Parallel()

	service, _ := newRegistrationTestOAuthHTTP(t, dcr.ModeDisabled)
	var logs bytes.Buffer
	service.logger = slog.New(slog.NewJSONHandler(&logs, nil))
	userAgent := "python-requests/2.31.0 " + strings.Repeat("x", 4*registrationLogValueBytes)
	request := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/platform-mcp/register", unreadBody{t: t})
	request.Host = "attacker.example.test"
	request.Header.Set("User-Agent", userAgent)
	request = withRequestOrigin(request, requestorigin.SurfaceCustomDomain, "https://mcp.example.test")

	service.RegisterHandler().ServeHTTP(httptest.NewRecorder(), request)

	var line map[string]any
	require.NoError(t, json.Unmarshal(logs.Bytes(), &line), logs.String())
	require.Equal(t, "platform mcp client registration refused", line["msg"])
	require.Equal(t, "INFO", line["level"])
	require.Equal(t, "denied_disabled", line["gram.dcr.registration_outcome"])
	require.Equal(t, "disabled", line["gram.dcr.registration_reason"])
	require.Equal(t, "mcp.example.test", line["server.address"], "the host comes from the stamped origin, never the raw Host header")
	loggedUserAgent, ok := line["http.request.header.user_agent"].(string)
	require.True(t, ok)
	require.Len(t, loggedUserAgent, registrationLogValueBytes)
	require.True(t, strings.HasPrefix(userAgent, loggedUserAgent))
}

func TestOAuthHTTPRegisterLogFallsBackToServerHost(t *testing.T) {
	t.Parallel()

	service, _ := newRegistrationTestOAuthHTTP(t, dcr.ModeDisabled)
	var logs bytes.Buffer
	service.logger = slog.New(slog.NewJSONHandler(&logs, nil))

	serveRegistration(t, service, "application/json", unreadBody{t: t})

	var line map[string]any
	require.NoError(t, json.Unmarshal(logs.Bytes(), &line), logs.String())
	require.Equal(t, "gram.example", line["server.address"])
}

func TestTruncateLogValueKeepsValidUTF8(t *testing.T) {
	t.Parallel()

	value := strings.Repeat("a", registrationLogValueBytes-1) + "é"

	truncated := truncateLogValue(value)

	require.True(t, utf8.ValidString(truncated))
	require.Equal(t, strings.Repeat("a", registrationLogValueBytes-1), truncated)
	require.Equal(t, "short", truncateLogValue("short"))
}
