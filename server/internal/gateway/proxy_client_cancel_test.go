package gateway

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	"github.com/speakeasy-api/gram/server/internal/guardian"
	"github.com/speakeasy-api/gram/server/internal/shutdowndrain"
	tm "github.com/speakeasy-api/gram/server/internal/telemetry"
	"github.com/speakeasy-api/gram/server/internal/testenv"
)

// clientCancelTestProxy is a ToolProxy whose logs and spans the test can read
// once the call returns.
type clientCancelTestProxy struct {
	proxy *ToolProxy
	logs  *bytes.Buffer
	spans *tracetest.SpanRecorder
}

func newClientCancelTestProxy(t *testing.T) *clientCancelTestProxy {
	t.Helper()

	logs := &bytes.Buffer{}
	spans := tracetest.NewSpanRecorder()
	tracerProvider := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(spans))
	t.Cleanup(func() { require.NoError(t, tracerProvider.Shutdown(context.Background())) })

	policy, err := guardian.NewUnsafePolicy(tracerProvider, []string{})
	require.NoError(t, err)

	proxy := NewToolProxy(
		slog.New(slog.NewJSONHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug})),
		tracerProvider,
		testenv.NewMeterProvider(t),
		ToolCallSourceMCP,
		testenv.NewEncryptionClient(t),
		nil,
		policy,
		funcs,
		nil,
		shutdowndrain.New(),
	)

	return &clientCancelTestProxy{proxy: proxy, logs: logs, spans: spans}
}

// relayingWriter records the response the gateway relays and closes relayed
// once the gateway writes the first bytes of the body.
type relayingWriter struct {
	*httptest.ResponseRecorder

	relayed chan struct{}
	once    sync.Once
}

func newRelayingWriter() *relayingWriter {
	return &relayingWriter{ResponseRecorder: httptest.NewRecorder(), relayed: make(chan struct{}), once: sync.Once{}}
}

func (w *relayingWriter) Write(b []byte) (int, error) {
	n, err := w.ResponseRecorder.Write(b)
	w.once.Do(func() { close(w.relayed) })
	if err != nil {
		return n, fmt.Errorf("record response body: %w", err)
	}

	return n, nil
}

// run calls plan under ctx, writing the response to w, and returns a channel
// that delivers Do's error.
func (p *clientCancelTestProxy) run(t *testing.T, ctx context.Context, w http.ResponseWriter, plan *ToolCallPlan) <-chan error {
	t.Helper()

	body := emptyToolCallBody(t)
	done := make(chan error, 1)
	go func() {
		done <- p.proxy.Do(ctx, w, bytes.NewReader(body), emptyToolCallEnv(), plan, tm.HTTPLogAttributes{})
	}()

	return done
}

// logLevel returns the level of the record logged with msg, failing the test
// when there is none.
func (p *clientCancelTestProxy) logLevel(t *testing.T, msg string) string {
	t.Helper()

	scanner := bufio.NewScanner(bytes.NewReader(p.logs.Bytes()))
	for scanner.Scan() {
		var record struct {
			Level string `json:"level"`
			Msg   string `json:"msg"`
		}
		require.NoError(t, json.Unmarshal(scanner.Bytes(), &record))
		if record.Msg == msg {
			return record.Level
		}
	}
	require.NoError(t, scanner.Err())
	t.Fatalf("no log record with message %q in:\n%s", msg, p.logs.String())

	return ""
}

func (p *clientCancelTestProxy) requireNoErrorLogs(t *testing.T) {
	t.Helper()

	require.NotContains(t, p.logs.String(), `"level":"ERROR"`)
}

// spanStatus returns the status code of the ended span whose name starts with
// prefix, failing the test when there is none.
func (p *clientCancelTestProxy) spanStatus(t *testing.T, prefix string) codes.Code {
	t.Helper()

	for _, span := range p.spans.Ended() {
		if strings.HasPrefix(span.Name(), prefix) {
			return span.Status().Code
		}
	}
	t.Fatalf("no ended span named %s*", prefix)

	return codes.Unset
}

// cancelAwaitingResponse starts a call to upstream, which answers nothing,
// cancels the caller's context once the call reaches it, and returns Do's
// error.
func cancelAwaitingResponse(t *testing.T, p *clientCancelTestProxy, upstream *heldToolServer) error {
	t.Helper()

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	done := p.run(t, ctx, httptest.NewRecorder(), newShutdownTestHTTPPlan(upstream.server.URL))
	waitForSignal(t, upstream.reached, "the tool's server to receive the call")

	cancel()

	return waitForToolCall(t, done)
}

// cancelMidBody starts a call to upstream, which answers with part of a body,
// cancels the caller's context once the gateway has relayed that part, and
// returns Do's error.
func cancelMidBody(t *testing.T, p *clientCancelTestProxy, upstream *heldToolServer) error {
	t.Helper()

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	w := newRelayingWriter()
	done := p.run(t, ctx, w, newShutdownTestHTTPPlan(upstream.server.URL))
	waitForSignal(t, w.relayed, "the gateway to relay the start of the body")

	cancel()

	return waitForToolCall(t, done)
}

func TestToolProxy_Do_ClientCancelAwaitingResponseIsNotAnError(t *testing.T) {
	t.Parallel()

	upstream := newHeldToolServer(t, "", "")
	p := newClientCancelTestProxy(t)

	err := cancelAwaitingResponse(t, p, upstream)
	require.Error(t, err)

	require.Equal(t, "INFO", p.logLevel(t, "failed to execute request"))
	p.requireNoErrorLogs(t)
	require.NotEqual(t, codes.Error, p.spanStatus(t, "gateway_proxy."))
	require.NotEqual(t, codes.Error, p.spanStatus(t, "gateway.toolCall"))
}

func TestToolProxy_Do_ClientCancelMidBodyIsNotAnError(t *testing.T) {
	t.Parallel()

	upstream := newHeldToolServer(t, "application/json", `{"rows":[`)
	p := newClientCancelTestProxy(t)

	require.NoError(t, cancelMidBody(t, p, upstream))

	require.Equal(t, "INFO", p.logLevel(t, "failed to copy response body"))
	p.requireNoErrorLogs(t)
	require.NotEqual(t, codes.Error, p.spanStatus(t, "gateway_proxy."))
	require.NotEqual(t, codes.Error, p.spanStatus(t, "gateway.toolCall"))
}

func TestToolProxy_Do_ClientCancelMidStreamIsNotAnError(t *testing.T) {
	t.Parallel()

	upstream := newHeldToolServer(t, "text/event-stream", "data: {\"partial\":true}\n\n")
	p := newClientCancelTestProxy(t)

	require.NoError(t, cancelMidBody(t, p, upstream))

	require.Equal(t, "INFO", p.logLevel(t, "upstream read failed"))
	p.requireNoErrorLogs(t)
	require.NotEqual(t, codes.Error, p.spanStatus(t, "gateway_proxy."))
	require.NotEqual(t, codes.Error, p.spanStatus(t, "gateway.toolCall"))
}

func TestToolProxy_Do_FailedRequestWithLiveClientIsAnError(t *testing.T) {
	t.Parallel()

	// The tool's server answers with something that is not HTTP, so the
	// request fails before any response while the caller is still waiting.
	// A malformed response is not a transport error the gateway retries.
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		conn, buf, err := http.NewResponseController(w).Hijack()
		if err != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		_, _ = buf.WriteString("NOT HTTP\r\n\r\n")
		_ = buf.Flush()
	}))
	t.Cleanup(upstream.Close)
	p := newClientCancelTestProxy(t)

	err := waitForToolCall(t, p.run(t, t.Context(), httptest.NewRecorder(), newShutdownTestHTTPPlan(upstream.URL)))
	require.Error(t, err)

	require.Equal(t, "ERROR", p.logLevel(t, "failed to execute request"))
	require.Equal(t, codes.Error, p.spanStatus(t, "gateway_proxy."))
	require.Equal(t, codes.Error, p.spanStatus(t, "gateway.toolCall"))
}

func TestToolProxy_Do_TruncatedBodyWithLiveClientIsAnError(t *testing.T) {
	t.Parallel()

	// The tool's server promises more body than it sends and then drops the
	// connection, so the copy fails while the caller is still waiting.
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		conn, buf, err := http.NewResponseController(w).Hijack()
		if err != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		_, _ = buf.WriteString("HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nContent-Length: 100\r\n\r\n{\"rows\":[")
		_ = buf.Flush()
	}))
	t.Cleanup(upstream.Close)
	p := newClientCancelTestProxy(t)

	err := waitForToolCall(t, p.run(t, t.Context(), httptest.NewRecorder(), newShutdownTestHTTPPlan(upstream.URL)))
	require.NoError(t, err)

	require.Equal(t, "ERROR", p.logLevel(t, "failed to copy response body"))
	require.Equal(t, codes.Error, p.spanStatus(t, "gateway_proxy."))
}
