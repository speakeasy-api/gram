package remotemcp

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	"go.opentelemetry.io/otel/sdk/metric/metricdata/metricdatatest"

	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionattempts"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionattempts/mcpconnectionattemptstest"
	"github.com/speakeasy-api/gram/server/internal/remotemcp/proxy"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

const challenge = `Bearer resource_metadata="https://provider.example.com/.well-known/oauth-protected-resource"`

// forwardingConnections is a server that passes the app's own X-Caller-Key on as its
// Authorization, with Speakeasy attaching nothing, counting failures that write no row on reader.
func forwardingConnections(t *testing.T, rec *mcpconnectionattemptstest.Recording, reader *sdkmetric.ManualReader) connectionsUnderTest {
	t.Helper()
	return forwarding(t, rec, reader, proxy.ConfiguredHeader{Name: "Authorization", ValueFromRequestHeader: "X-Caller-Key", StaticValue: "", IsRequired: false, IsSecret: false})
}

func forwarding(t *testing.T, rec *mcpconnectionattemptstest.Recording, reader *sdkmetric.ManualReader, headers ...proxy.ConfiguredHeader) connectionsUnderTest {
	t.Helper()
	person := urn.NewUserSubject("user-1")
	attribution := &ConnectionAttribution{
		Scope:            directScope(),
		Details:          []mcpconnectionattempts.Option{mcpconnectionattempts.Subject(&person)},
		UpstreamOutcomes: true,
		SelfCredential:   false,
		Request:          nil,
	}
	metrics := proxy.NewMetrics(sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)).Meter("test"), testenv.NewLogger(t))
	return connectionsUnderTest{requestConnections: newRequestConnections(attribution, rec.Recorder, metrics, proxy.ServerIdentity{}, "https://provider.example.com/mcp", "", headers), upstreamAuth: "", headers: headers}
}

func challengingUpstream(t *testing.T) string {
	t.Helper()
	return upstreamURL(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("WWW-Authenticate", challenge)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = io.WriteString(w, `{"error":"invalid_token"}`)
	})
}

// A credential the app sent, passed on and rejected, is the person's to fix; a request that
// carried none got the sign-in challenge and writes nothing. The app gets the server's answer as is.
func TestRequestConnections_ForwardedCredentialRejected(t *testing.T) {
	t.Parallel()

	for _, method := range answeredMethods {
		t.Run(method.name+" with the app's credential", func(t *testing.T) {
			t.Parallel()

			rec := mcpconnectionattemptstest.New(t)
			reader := sdkmetric.NewManualReader()
			rr := serveRequestWith(t, forwardingConnections(t, rec, reader), challengingUpstream(t), method.body, http.Header{"X-Caller-Key": {"Bearer app-key"}})

			row := rec.RequireEnded(mcpconnectionattempts.StepMCPRequest, mcpconnectionattempts.CodeCallerCredentialRejected)
			require.Equal(t, string(mcpconnectionattempts.WhoPerson), row.WhoFixes)
			require.Equal(t, http.StatusUnauthorized, rr.Code)
			require.JSONEq(t, `{"error":"invalid_token"}`, rr.Body.String(), "the server's answer is relayed unchanged")
			require.Equal(t, challenge, rr.Header().Get("WWW-Authenticate"))
			requireNoUnrecorded(t, reader)
		})

		t.Run(method.name+" with no credential", func(t *testing.T) {
			t.Parallel()

			rec := mcpconnectionattemptstest.New(t)
			reader := sdkmetric.NewManualReader()
			rr := serveRequest(t, forwardingConnections(t, rec, reader), challengingUpstream(t), method.body)

			require.Empty(t, rec.Rows(), "the server's sign-in challenge is not a failure")
			require.Equal(t, http.StatusUnauthorized, rr.Code)
			require.Equal(t, challenge, rr.Header().Get("WWW-Authenticate"))
			metricdatatest.AssertHasAttributes(t, endingMetric(t, reader, proxy.MeterUnrecorded),
				attr.RemoteMCPProxyUnrecordedReason(string(proxy.UnrecordedSignInChallenge)))
		})
	}
}

func requireNoUnrecorded(t *testing.T, reader *sdkmetric.ManualReader) {
	t.Helper()
	var rm metricdata.ResourceMetrics
	require.NoError(t, reader.Collect(t.Context(), &rm))
	for _, scope := range rm.ScopeMetrics {
		for _, m := range scope.Metrics {
			require.NotEqual(t, proxy.MeterUnrecorded, m.Name, "a recorded failure is not counted as unrecorded")
		}
	}
}

// A 2xx JSON answer that breaks off is the server's error. The proxy's error to the app carries
// no reference, as before; a write to an app that went away blames nobody; a healthy answer is
// served once and never failed.
func TestRequestConnections_BufferedAnswerEndings(t *testing.T) {
	t.Parallel()

	brokenBody := func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Content-Length", "500")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, `{"jsonrpc":"2.0",`)
	}
	reply := func(id string) http.HandlerFunc {
		return answering("application/json", `{"jsonrpc":"2.0","id":`+id+`,"result":{"protocolVersion":"2025-06-18","capabilities":{},"serverInfo":{"name":"upstream","version":"1.0.0"},"tools":[],"content":[]}}`)
	}

	for _, method := range answeredMethods {
		id := map[string]string{"initialize": "1", "tools/list": "2", "tools/call": "7"}[method.name]

		t.Run(method.name+" broken body", func(t *testing.T) {
			t.Parallel()

			rec := mcpconnectionattemptstest.New(t)
			outer := contextvalues.WithConnectionReferenceSlot(t.Context())
			err := postWith(outer, t, servedConnections(rec, uuid.Nil), upstreamURL(t, brokenBody), method.body, httptest.NewRecorder())
			require.Error(t, err, "the proxy's caller answers a body it could not read, as before")

			rec.RequireEnded(mcpconnectionattempts.StepMCPRequest, mcpconnectionattempts.CodeProviderServerError)
			require.Len(t, rec.Rows(), 1)
			rec.RequireNoneServed()
			require.Empty(t, contextvalues.ConnectionReference(outer), "the app's error carries no reference it did not carry before")
		})

		t.Run(method.name+" app went away", func(t *testing.T) {
			t.Parallel()

			rec := mcpconnectionattemptstest.New(t)
			rr := httptest.NewRecorder()
			err := postWith(t.Context(), t, servedConnections(rec, uuid.Nil), upstreamURL(t, reply(id)), method.body, failingAppWriter{ResponseRecorder: rr})
			require.Error(t, err)
			require.Empty(t, rec.Rows(), "the app's side is not the server's fault")
			rec.RequireNoneServed()
		})

		t.Run(method.name+" served", func(t *testing.T) {
			t.Parallel()

			rec := mcpconnectionattemptstest.New(t)
			rr := httptest.NewRecorder()
			require.NoError(t, postWith(t.Context(), t, servedConnections(rec, uuid.Nil), upstreamURL(t, reply(id)), method.body, rr))
			require.Empty(t, rec.Rows())
			rec.RequireServed(true)
			require.Equal(t, http.StatusOK, rr.Code)
			require.Contains(t, rr.Body.String(), fmt.Sprintf(`"id":%s,"result"`, id))
		})
	}
}

// postWith posts body through a proxy carrying every connection interceptor, under ctx, to w.
func postWith(ctx context.Context, t *testing.T, connections connectionsUnderTest, upstream, body string, w http.ResponseWriter) error {
	t.Helper()

	p := newKillswitchTestProxy(t, upstream, NewToolsCallKillswitchInterceptor(continueCheckpoint(), "organization-id", "server-id", testenv.NewLogger(t)))
	connections.install(p)
	req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/mcp/server", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	if err := p.Post(w, req); err != nil {
		require.NotErrorIs(t, err, context.Canceled)
		return fmt.Errorf("post: %w", err)
	}
	return nil
}

// A forwarded header that carries no credential does not make the sign-in challenge a rejection.
func TestRequestConnections_ForwardedNonCredentialHeader(t *testing.T) {
	t.Parallel()

	rec := mcpconnectionattemptstest.New(t)
	reader := sdkmetric.NewManualReader()
	tenant := proxy.ConfiguredHeader{Name: "X-Tenant", ValueFromRequestHeader: "X-Tenant", StaticValue: "", IsRequired: false, IsSecret: false}
	rr := serveRequestWith(t, forwarding(t, rec, reader, tenant), challengingUpstream(t), connectionToolsList, http.Header{"X-Tenant": {"acme"}})

	require.Empty(t, rec.Rows())
	require.Equal(t, http.StatusUnauthorized, rr.Code)
	metricdatatest.AssertHasAttributes(t, endingMetric(t, reader, proxy.MeterUnrecorded),
		attr.RemoteMCPProxyUnrecordedReason(string(proxy.UnrecordedSignInChallenge)))
}

// A tool call answered with a JSON-RPC error and a failing status reached the app and still failed.
func TestRequestConnections_ToolsCallJSONRPCErrorRejected(t *testing.T) {
	t.Parallel()

	const answer = `{"jsonrpc":"2.0","id":7,"error":{"code":-32001,"message":"Unauthorized"}}`
	upstream := upstreamURL(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("WWW-Authenticate", challenge)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = io.WriteString(w, answer)
	})
	rec := mcpconnectionattemptstest.New(t)
	rr := serveRequestWith(t, forwardingConnections(t, rec, sdkmetric.NewManualReader()), upstream, connectionToolsCall, http.Header{"X-Caller-Key": {"Bearer app-key"}})

	row := rec.RequireEnded(mcpconnectionattempts.StepMCPRequest, mcpconnectionattempts.CodeCallerCredentialRejected)
	require.Empty(t, row.SubReason, "a tool call's rows carry no method, however the failure was reported")
	require.Len(t, rec.Rows(), 1)
	rec.RequireNoneServed()
	require.Equal(t, http.StatusUnauthorized, rr.Code)
	require.JSONEq(t, answer, rr.Body.String(), "the server's answer is relayed unchanged")
}

// A row for a credential only the app sent leaves the app's error without a reference, as before.
func TestRequestConnections_ForwardedRejectionKeepsTheAppsAnswer(t *testing.T) {
	t.Parallel()

	brokenChallenge := upstreamURL(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("WWW-Authenticate", challenge)
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Content-Length", "500")
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = io.WriteString(w, `{"error":`)
	})
	rec := mcpconnectionattemptstest.New(t)
	outer := contextvalues.WithConnectionReferenceSlot(t.Context())
	req := httptest.NewRequestWithContext(outer, http.MethodPost, "/mcp/server", strings.NewReader(connectionToolsList))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("X-Caller-Key", "Bearer app-key")
	p := newKillswitchTestProxy(t, brokenChallenge, NewToolsCallKillswitchInterceptor(continueCheckpoint(), "organization-id", "server-id", testenv.NewLogger(t)))
	forwardingConnections(t, rec, sdkmetric.NewManualReader()).install(p)
	require.Error(t, p.Post(httptest.NewRecorder(), req), "the caller answers a body it could not read, as before")

	rec.RequireEnded(mcpconnectionattempts.StepMCPRequest, mcpconnectionattempts.CodeCallerCredentialRejected)
	require.Empty(t, contextvalues.ConnectionReference(outer))
}

func TestCredentialName(t *testing.T) {
	t.Parallel()

	for name, want := range map[string]bool{
		"Authorization": true, "X-Api-Key": true, "X-Service-Key": true, "X-Access-Token": true, "Cookie": true,
		"Ocp-Apim-Subscription-Key": true, "X-Functions-Key": true, "X-Goog-Api-Key": true, "X-Master-Key": true, "X-App-Key": true,
		"X-Author-ID": false, "X-Tenant": false, "X-Workspace-Id": false, "Idempotency-Key": false, "X-Routing-Key": false, "X-Partition-Key": false, "X-Cache-Key": false,
	} {
		require.Equal(t, want, credentialName(name), name)
	}
}

// A failure that wrote a row before keeps its reference when the app passed its own credential on.
func TestRequestConnections_ForwardedCredentialKeepsExistingReferences(t *testing.T) {
	t.Parallel()

	rec := mcpconnectionattemptstest.New(t)
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/mcp/server", strings.NewReader(connectionInitialize))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("X-Caller-Key", "Bearer app-key")
	p := newKillswitchTestProxy(t, upstreamURL(t, answering("text/html", "<html>sign in</html>")), NewToolsCallKillswitchInterceptor(continueCheckpoint(), "organization-id", "server-id", testenv.NewLogger(t)))
	forwardingConnections(t, rec, sdkmetric.NewManualReader()).install(p)
	rr := httptest.NewRecorder()
	require.NoError(t, p.Post(rr, req))

	row := rec.RequireEnded(mcpconnectionattempts.StepMCPRequest, mcpconnectionattempts.CodeNotMCPResponse)
	require.Contains(t, appErrorMessage(t, rr.Body.String()), contextvalues.ConnectionReferenceMarker[1:]+row.AttemptID.String(), "the app gets the row's reference")
}

// A 403 with no sign-in challenge to a request carrying no credential is not counted as a challenge.
func TestRequestConnections_BareForbiddenIsNotASignInChallenge(t *testing.T) {
	t.Parallel()

	rec := mcpconnectionattemptstest.New(t)
	reader := sdkmetric.NewManualReader()
	forbidden := upstreamURL(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.WriteHeader(http.StatusForbidden)
	})
	rr := serveRequest(t, forwardingConnections(t, rec, reader), forbidden, connectionToolsList)

	require.Empty(t, rec.Rows())
	require.Equal(t, http.StatusForbidden, rr.Code)
	metricdatatest.AssertHasAttributes(t, endingMetric(t, reader, proxy.MeterUnrecorded),
		attr.RemoteMCPProxyUnrecordedReason(string(proxy.UnrecordedNotJudged)))
}

// An Azure Functions key the app passed on is the app's credential when the server rejects it.
func TestRequestConnections_ForwardedFunctionsKeyRejected(t *testing.T) {
	t.Parallel()

	rec := mcpconnectionattemptstest.New(t)
	functionsKey := proxy.ConfiguredHeader{Name: "X-Functions-Key", ValueFromRequestHeader: "X-Functions-Key", StaticValue: "", IsRequired: false, IsSecret: false}
	rr := serveRequestWith(t, forwarding(t, rec, sdkmetric.NewManualReader(), functionsKey), challengingUpstream(t), connectionToolsList, http.Header{"X-Functions-Key": {"app-key"}})

	rec.RequireEnded(mcpconnectionattempts.StepMCPRequest, mcpconnectionattempts.CodeCallerCredentialRejected)
	require.Equal(t, http.StatusUnauthorized, rr.Code)
}
