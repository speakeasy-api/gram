package remotemcp

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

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
	"github.com/speakeasy-api/gram/server/internal/shutdowndrain"
	"github.com/speakeasy-api/gram/server/internal/testenv"
)

// streamEnding is one way a POST stream ends, with the proxy's reason for it.
type streamEnding struct {
	name   string
	reason proxy.StreamEndReason
	// appSide is a relay failure writing to the app, not reading from the server.
	appSide bool
}

var streamEndings = []streamEnding{
	{name: "server closed", reason: proxy.StreamEndUpstreamClosed, appSide: false},
	{name: "server went idle", reason: proxy.StreamEndIdleTimeout, appSide: false},
	{name: "server stream broke", reason: proxy.StreamEndError, appSide: false},
	{name: "write to app failed", reason: proxy.StreamEndError, appSide: true},
	{name: "app went away", reason: proxy.StreamEndRequestCanceled, appSide: false},
	{name: "drained after reply", reason: proxy.StreamEndShutdown, appSide: false},
	{name: "interrupted by shutdown", reason: proxy.StreamEndShutdownInterrupted, appSide: false},
	{name: "rotated after reply", reason: proxy.StreamEndMaxAge, appSide: false},
}

// endingMethod is a request the app sends, with the id its reply carries.
type endingMethod struct {
	name string
	body string
	id   string
}

var (
	endingToolsCall    = endingMethod{name: "tools/call", body: connectionToolsCall, id: "7"}
	endingInitialize   = endingMethod{name: "initialize", body: connectionInitialize, id: "1"}
	endingToolsList    = endingMethod{name: "tools/list", body: connectionToolsList, id: "2"}
	endingOtherRequest = endingMethod{name: "resources/read", body: connectionRead, id: "3"}
	endingNotification = endingMethod{name: "notification", body: connectionNotice, id: ""}
	endingListen       = endingMethod{name: "subscriptions/listen", body: `{"jsonrpc":"2.0","id":5,"method":"subscriptions/listen","params":{}}`, id: "5"}
	endingMethods      = []endingMethod{endingToolsCall, endingInitialize, endingToolsList, endingOtherRequest, endingNotification, endingListen}
	endingStatuses     = []int{http.StatusOK, http.StatusUnauthorized, http.StatusInternalServerError}
)

type endingKind int

const (
	endingExempt endingKind = iota
	endingServed
	endingFailed
	// endingUnreachable is an ending the proxy cannot reach for the method: a stream owed no
	// reply is never drained or rotated, and a listen stream is never interrupted.
	endingUnreachable
)

type endingOutcome struct {
	kind endingKind
	code mcpconnectionattempts.Code
}

var (
	exempt      = endingOutcome{kind: endingExempt, code: mcpconnectionattempts.Code{}}
	served      = endingOutcome{kind: endingServed, code: mcpconnectionattempts.Code{}}
	unreachable = endingOutcome{kind: endingUnreachable, code: mcpconnectionattempts.Code{}}
)

func failed(code mcpconnectionattempts.Code) endingOutcome {
	return endingOutcome{kind: endingFailed, code: code}
}

// expectedEnding is what one request whose stream ended this way leaves in the connection log.
// The credential sent is Speakeasy's own, so a 401 rejects it.
func expectedEnding(status int, method endingMethod, ending streamEnding) endingOutcome {
	owed := method != endingNotification && method != endingListen
	afterReply := ending.reason == proxy.StreamEndShutdown || ending.reason == proxy.StreamEndMaxAge
	switch {
	case afterReply && method == endingNotification, ending.reason == proxy.StreamEndShutdownInterrupted && method == endingListen:
		return unreachable
	case ending.reason == proxy.StreamEndRequestCanceled:
		return exempt
	}

	if status != http.StatusOK {
		// The status decides: a tool call the shutdown interrupted is not reported, and one whose
		// JSON-RPC reply reached the app is classified like any other request.
		if method == endingToolsCall {
			if ending.reason == proxy.StreamEndShutdownInterrupted {
				return exempt
			}
			if afterReply && status != http.StatusUnauthorized {
				return exempt
			}
			if status == http.StatusUnauthorized {
				return failed(mcpconnectionattempts.CodeProviderRejected)
			}
			return failed(mcpconnectionattempts.CodeProviderServerError)
		}
		if status == http.StatusUnauthorized {
			return failed(mcpconnectionattempts.CodeProviderRejected)
		}
		if method == endingInitialize || method == endingToolsList {
			return failed(mcpconnectionattempts.CodeProviderServerError)
		}
		return exempt
	}

	if !owed {
		return exempt
	}
	switch ending.reason {
	case proxy.StreamEndUpstreamClosed:
		return failed(mcpconnectionattempts.CodeProviderServerError)
	case proxy.StreamEndIdleTimeout:
		return failed(mcpconnectionattempts.CodeProviderUnreachable)
	case proxy.StreamEndError:
		if ending.appSide {
			return exempt
		}
		return failed(mcpconnectionattempts.CodeProviderServerError)
	case proxy.StreamEndShutdown, proxy.StreamEndMaxAge:
		return served
	case proxy.StreamEndShutdownInterrupted, proxy.StreamEndRequestCanceled:
		return exempt
	}
	panic("no decision for stream ending " + string(ending.reason))
}

// Every way a stream ends, on every status class and kind of request, is served, failed with a
// reason, or exempt. Never both served and failed. The app's answer carries no reference to a
// row recorded after it was written.
func TestRequestConnections_EveryStreamEndingIsDecided(t *testing.T) {
	t.Parallel()

	for _, ending := range streamEndings {
		for _, status := range endingStatuses {
			for _, method := range endingMethods {
				want := expectedEnding(status, method, ending)
				if want.kind == endingUnreachable {
					continue
				}
				t.Run(fmt.Sprintf("%s on %d %s", ending.name, status, method.name), func(t *testing.T) {
					t.Parallel()

					rec := mcpconnectionattemptstest.New(t)
					reader := sdkmetric.NewManualReader()
					rr := serveEnding(t, rec, reader, status, method, ending)

					metricdatatest.AssertHasAttributes(t, endingMetric(t, reader, proxy.MeterStreams),
						attr.RemoteMCPProxyStreamEndReason(string(ending.reason)))
					require.Equal(t, status, rr.Code, "the app gets the server's status")

					switch want.kind {
					case endingServed:
						require.Empty(t, rec.Rows(), "a served request is not also failed")
						rec.RequireServed(true)
					case endingFailed:
						row := rec.RequireEnded(mcpconnectionattempts.StepMCPRequest, want.code)
						require.Len(t, rec.Rows(), 1)
						rec.RequireNoneServed()
						if status == http.StatusOK && ending.reason != proxy.StreamEndUpstreamClosed {
							require.NotContains(t, rr.Body.String(), contextvalues.ConnectionReferenceMarker[1:]+row.AttemptID.String(),
								"recorded after the app was answered, so the answer is unchanged")
						}
					case endingExempt:
						require.Empty(t, rec.Rows())
						rec.RequireNoneServed()
					case endingUnreachable:
						require.Fail(t, "an unreachable ending is not run")
					}
				})
			}
		}
	}
}

// The table covers every stream end reason the proxy declares, so a new one needs a decision.
func TestRequestConnections_StreamEndingsCoverEveryReason(t *testing.T) {
	t.Parallel()

	file, err := parser.ParseFile(token.NewFileSet(), "proxy/metrics.go", nil, 0)
	require.NoError(t, err)
	declared := map[string]bool{}
	ast.Inspect(file, func(n ast.Node) bool {
		spec, ok := n.(*ast.ValueSpec)
		if !ok {
			return true
		}
		if ident, typed := spec.Type.(*ast.Ident); typed && ident.Name == "StreamEndReason" {
			for _, value := range spec.Values {
				if lit, isLit := value.(*ast.BasicLit); isLit {
					declared[strings.Trim(lit.Value, `"`)] = true
				}
			}
		}
		return true
	})
	require.NotEmpty(t, declared)
	covered := map[string]bool{}
	for _, ending := range streamEndings {
		covered[string(ending.reason)] = true
	}
	require.ElementsMatch(t, slices.Collect(maps.Keys(declared)), slices.Collect(maps.Keys(covered)))
}

// serveEnding posts method through a proxy whose upstream answers with status and ends its stream as ending does.
func serveEnding(t *testing.T, rec *mcpconnectionattemptstest.Recording, reader *sdkmetric.ManualReader, status int, method endingMethod, ending streamEnding) *httptest.ResponseRecorder {
	t.Helper()

	relaying := &relayingSignal{relaying: make(chan struct{}), once: sync.Once{}}
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })

	notification := `data: {"jsonrpc":"2.0","method":"notifications/progress","params":{"progressToken":1,"progress":1}}` + "\n\n"
	first := notification
	afterReply := ending.reason == proxy.StreamEndShutdown || ending.reason == proxy.StreamEndMaxAge
	if afterReply && method != endingListen {
		first = `data: {"jsonrpc":"2.0","id":` + method.id + `,"result":{"protocolVersion":"2025-06-18","capabilities":{},"serverInfo":{"name":"upstream","version":"1.0.0"},"tools":[],"content":[],"contents":[]}}` + "\n\n"
	}

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if strings.Contains(string(body), "notifications/cancelled") {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		if ending.reason == proxy.StreamEndError && !ending.appSide {
			breakStream(t, w, status, first)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, first)
		_ = http.NewResponseController(w).Flush()
		if ending.reason == proxy.StreamEndUpstreamClosed || ending.appSide {
			return
		}
		select {
		case <-r.Context().Done():
		case <-release:
		}
	}))
	t.Cleanup(upstream.Close)

	p := newKillswitchTestProxy(t, upstream.URL, NewToolsCallKillswitchInterceptor(continueCheckpoint(), "organization-id", "server-id", testenv.NewLogger(t)))
	servedConnections(rec, uuid.Nil).install(p)
	p.RemoteMessageInterceptors = []proxy.RemoteMessageInterceptor{relaying}
	p.Metrics = proxy.NewMetrics(sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)).Meter("test"), testenv.NewLogger(t))
	p.StreamingTimeout = time.Hour
	drain := shutdowndrain.New()
	p.Drain = drain
	switch ending.reason {
	case proxy.StreamEndIdleTimeout:
		p.StreamingTimeout = 50 * time.Millisecond
	case proxy.StreamEndShutdown:
		drain.Start(time.Hour)
	case proxy.StreamEndMaxAge:
		p.MaxStreamAge = 100 * time.Millisecond
	case proxy.StreamEndUpstreamClosed, proxy.StreamEndError, proxy.StreamEndRequestCanceled, proxy.StreamEndShutdownInterrupted:
	}

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/mcp/server", strings.NewReader(method.body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	rr := httptest.NewRecorder()
	var w http.ResponseWriter = rr
	if ending.appSide {
		w = failingAppWriter{ResponseRecorder: rr}
	}

	done := make(chan error, 1)
	go func() { done <- p.Post(w, req) }()
	switch ending.reason {
	case proxy.StreamEndRequestCanceled:
		waitRelaying(t, relaying.relaying)
		cancel()
	case proxy.StreamEndShutdownInterrupted:
		waitRelaying(t, relaying.relaying)
		drain.Start(time.Millisecond)
	case proxy.StreamEndUpstreamClosed, proxy.StreamEndIdleTimeout, proxy.StreamEndError, proxy.StreamEndShutdown, proxy.StreamEndMaxAge:
	}
	select {
	case err := <-done:
		if ending.reason != proxy.StreamEndRequestCanceled {
			require.NoError(t, err)
		}
	case <-time.After(10 * time.Second):
		require.FailNow(t, "the proxy did not end the stream")
	}
	return rr
}

func waitRelaying(t *testing.T, relaying <-chan struct{}) {
	t.Helper()
	select {
	case <-relaying:
	case <-time.After(10 * time.Second):
		require.FailNow(t, "the proxy did not start relaying the stream")
	}
}

// relayingSignal closes relaying once the proxy relays the first event.
type relayingSignal struct {
	relaying chan struct{}
	once     sync.Once
}

func (r *relayingSignal) Name() string { return "relaying" }

func (r *relayingSignal) InterceptRemoteMessage(context.Context, *proxy.RemoteMessage) error {
	r.once.Do(func() { close(r.relaying) })
	return nil
}

// breakStream sends status and event in a chunked stream, then drops the connection mid-body.
func breakStream(t *testing.T, w http.ResponseWriter, status int, event string) {
	t.Helper()
	conn, buf, err := http.NewResponseController(w).Hijack()
	require.NoError(t, err)
	defer func() { _ = conn.Close() }()
	writeBroken(buf, status, event)
}

func writeBroken(buf *bufio.ReadWriter, status int, event string) {
	_, _ = fmt.Fprintf(buf, "HTTP/1.1 %d %s\r\nContent-Type: text/event-stream\r\nTransfer-Encoding: chunked\r\n\r\n", status, http.StatusText(status))
	_, _ = fmt.Fprintf(buf, "%x\r\n%s\r\n", len(event), event)
	_ = buf.Flush()
}

// failingAppWriter is an app that stopped reading: headers go out, the body does not.
type failingAppWriter struct {
	*httptest.ResponseRecorder
}

func (w failingAppWriter) Write([]byte) (int, error) { return 0, errors.New("app connection reset") }

func endingMetric(t *testing.T, reader *sdkmetric.ManualReader, name string) metricdata.Metrics {
	t.Helper()
	var rm metricdata.ResourceMetrics
	require.NoError(t, reader.Collect(t.Context(), &rm))
	for _, scope := range rm.ScopeMetrics {
		for _, m := range scope.Metrics {
			if m.Name == name {
				return m
			}
		}
	}
	require.FailNow(t, "metric was not recorded", name)
	return metricdata.Metrics{}
}
