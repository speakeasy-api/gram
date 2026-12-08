package gram

import (
	"bufio"
	"bytes"
	"context"
	"flag"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/klauspost/compress/gzip"
	"github.com/stretchr/testify/require"
	"github.com/urfave/cli/v2"
	goahttp "goa.design/goa/v3/http"

	meteringv1 "github.com/speakeasy-api/gram/infra/gen/gram/metering/v1"
	"github.com/speakeasy-api/gram/infra/pkg/gcp"
	"github.com/speakeasy-api/gram/server/internal/aivendors/aivendorstest"
	"github.com/speakeasy-api/gram/server/internal/background"
	"github.com/speakeasy-api/gram/server/internal/constants"
	"github.com/speakeasy-api/gram/server/internal/mcp"
	"github.com/speakeasy-api/gram/server/internal/metering"
	"github.com/speakeasy-api/gram/server/internal/testenv"
)

// capturingMeterPublisher records meter readings so a test can read billed bytes.
type capturingMeterPublisher struct {
	mu       sync.Mutex
	messages []*meteringv1.MeterReading
}

func (p *capturingMeterPublisher) Publish(_ context.Context, message *meteringv1.MeterReading, _ ...gcp.PublishOption) gcp.PublishResult {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.messages = append(p.messages, message)
	return publishedResult{}
}

func (p *capturingMeterPublisher) Stop(context.Context) error { return nil }

func (p *capturingMeterPublisher) published() []*meteringv1.MeterReading {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]*meteringv1.MeterReading(nil), p.messages...)
}

// publishedResult reports an immediately successful publish.
type publishedResult struct{}

func (publishedResult) Ready() <-chan struct{} {
	ready := make(chan struct{})
	close(ready)
	return ready
}

func (publishedResult) Get(context.Context) (string, error) { return "id", nil }

// newResponseHandlingTestMux builds the real MCP listener chain.
func newResponseHandlingTestMux(t *testing.T, publisher *capturingMeterPublisher) goahttp.Muxer {
	t.Helper()

	infra, cleanup, err := testenv.Launch(t.Context(), testenv.LaunchOptions{Postgres: true})
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, cleanup()) })
	pool, err := infra.CloneTestDatabase(t, "mcp_response_handling")
	require.NoError(t, err)

	flags := flag.NewFlagSet("mcp-response-handling", flag.ContinueOnError)
	flags.String("server-url", "https://app.example.com", "")
	flags.String("site-url", "https://app.example.com", "")
	flags.String("environment", "prod", "")
	origin, err := url.Parse("https://app.example.com")
	require.NoError(t, err)
	host, err := mcp.NewAuthenticationHost("https://auth.example.com", origin, "prod")
	require.NoError(t, err)

	mux, err := newMCPServerMux(cli.NewContext(nil, flags, nil), testenv.NewLogger(t), pool, origin, aivendorstest.NewStore(), host, nil, nil, &background.Publishers{MeterReadings: publisher})
	require.NoError(t, err)
	return mux
}

// The order of the mux.Use calls is the contract: compression outside the meter
// keeps billed egress at the uncompressed size, and swapping them would silently
// shrink every customer's metered bytes.
func TestMCPMuxMetersEgressBeforeCompression(t *testing.T) {
	t.Parallel()

	publisher := &capturingMeterPublisher{}
	mux := newResponseHandlingTestMux(t, publisher)

	body := `{"jsonrpc":"2.0","result":{"tools":[` + strings.Repeat(`{"name":"widget","description":"A widget tool."},`, 100) + `{}]}}`
	mux.Handle(http.MethodPost, "/mcp/response-handling", func(w http.ResponseWriter, r *http.Request) {
		metering.AttributeMCPBandwidth(r.Context(), "org-test", uuid.New())
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, body)
	})

	request := httptest.NewRequest(http.MethodPost, "https://app.example.com/mcp/response-handling", nil)
	request.Header.Set("Accept-Encoding", "gzip")
	request.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, request)

	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Equal(t, "gzip", rec.Header().Get(constants.HeaderContentEncoding))
	require.Less(t, rec.Body.Len(), len(body), "the wire body must actually be compressed")

	reader, err := gzip.NewReader(bytes.NewReader(rec.Body.Bytes()))
	require.NoError(t, err)
	decoded, err := io.ReadAll(reader)
	require.NoError(t, err)
	require.JSONEq(t, body, string(decoded))

	var egress []int64
	for _, message := range publisher.published() {
		if message.GetMeterId() == string(metering.MeterMCPBandwidthEgress) {
			egress = append(egress, message.GetValue())
		}
	}
	require.Equal(t, []int64{int64(len(body))}, egress)
}

func TestMCPMuxRejectsOversizedChunkedUpload(t *testing.T) {
	t.Parallel()

	mux := newResponseHandlingTestMux(t, &capturingMeterPublisher{})

	var readErr error
	mux.Handle(http.MethodPost, "/mcp/response-handling", func(w http.ResponseWriter, r *http.Request) {
		_, readErr = io.ReadAll(r.Body)
		w.WriteHeader(http.StatusBadRequest)
	})

	upload := io.MultiReader(bytes.NewReader(make([]byte, 16*constants.MiB)))
	request := httptest.NewRequest(http.MethodPost, "https://app.example.com/mcp/response-handling", upload)
	request.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, request)

	require.Error(t, readErr)
	require.Equal(t, http.StatusRequestEntityTooLarge, rec.Code, rec.Body.String())
	require.Contains(t, rec.Body.String(), `"name":"request_too_large"`)
}

// htmlLookingBody is markup, long enough to reach the compressor, that
// net/http's sniffer would label text/html.
var htmlLookingBody = "<!doctype html><html><body><script>fetch('/rpc/keys.list')</script>" + strings.Repeat("<p>padding</p>", 40) + "</body></html>"

func TestMCPMuxLabelsUnlabelledBodyAsDownload(t *testing.T) {
	t.Parallel()

	mux := newResponseHandlingTestMux(t, &capturingMeterPublisher{})
	mux.Handle(http.MethodGet, "/safe-headers/unlabelled", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, htmlLookingBody)
	})

	request := httptest.NewRequest(http.MethodGet, "https://app.example.com/safe-headers/unlabelled", nil)
	request.Header.Set("Accept-Encoding", "gzip")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, request)

	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Equal(t, "application/octet-stream", rec.Header().Get("Content-Type"))
	require.Equal(t, "nosniff", rec.Header().Get("X-Content-Type-Options"))
	require.Equal(t, constants.SandboxContentSecurityPolicy, rec.Header().Get(constants.HeaderContentSecurityPolicy))
	require.Empty(t, rec.Header().Get(constants.HeaderContentEncoding))
	require.Equal(t, htmlLookingBody, rec.Body.String())
}

func TestMCPMuxKeepsLabelledJSONType(t *testing.T) {
	t.Parallel()

	mux := newResponseHandlingTestMux(t, &capturingMeterPublisher{})
	body := `{"items":[` + strings.Repeat(`{"name":"widget"},`, 40) + `{}]}`
	mux.Handle(http.MethodGet, "/safe-headers/json", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, body)
	})

	request := httptest.NewRequest(http.MethodGet, "https://app.example.com/safe-headers/json", nil)
	request.Header.Set("Accept-Encoding", "gzip")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, request)

	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Equal(t, "application/json", rec.Header().Get("Content-Type"))
	require.Equal(t, "nosniff", rec.Header().Get("X-Content-Type-Options"))
	require.Equal(t, constants.SandboxContentSecurityPolicy, rec.Header().Get(constants.HeaderContentSecurityPolicy))
	require.Equal(t, "gzip", rec.Header().Get(constants.HeaderContentEncoding))

	reader, err := gzip.NewReader(bytes.NewReader(rec.Body.Bytes()))
	require.NoError(t, err)
	decoded, err := io.ReadAll(reader)
	require.NoError(t, err)
	require.JSONEq(t, body, string(decoded))
}

func TestMCPMuxKeepsIntendedHTMLPage(t *testing.T) {
	t.Parallel()

	const pagePolicy = "default-src 'none'; style-src 'unsafe-inline'; frame-ancestors 'none'"
	mux := newResponseHandlingTestMux(t, &capturingMeterPublisher{})
	mux.Handle(http.MethodGet, "/safe-headers/page", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set(constants.HeaderContentSecurityPolicy, pagePolicy)
		_, _ = io.WriteString(w, htmlLookingBody)
	})
	mux.Handle(http.MethodGet, "/safe-headers/page-without-policy", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = io.WriteString(w, htmlLookingBody)
	})

	request := httptest.NewRequest(http.MethodGet, "https://app.example.com/safe-headers/page", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, request)

	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Equal(t, "text/html; charset=utf-8", rec.Header().Get("Content-Type"))
	require.Equal(t, "nosniff", rec.Header().Get("X-Content-Type-Options"))
	require.Equal(t, []string{pagePolicy}, rec.Header().Values(constants.HeaderContentSecurityPolicy))
	require.Equal(t, htmlLookingBody, rec.Body.String())

	request = httptest.NewRequest(http.MethodGet, "https://app.example.com/safe-headers/page-without-policy", nil)
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, request)

	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Equal(t, "text/html", rec.Header().Get("Content-Type"))
	require.Empty(t, rec.Header().Values(constants.HeaderContentSecurityPolicy))
	require.Equal(t, htmlLookingBody, rec.Body.String())
}

// An MCP Streamable HTTP response must reach the client event by event, so a
// flushed event arrives while the handler is still running.
func TestMCPMuxStreamsFlushedEvents(t *testing.T) {
	t.Parallel()

	mux := newResponseHandlingTestMux(t, &capturingMeterPublisher{})
	release := make(chan struct{})
	mux.Handle(http.MethodPost, "/mcp/response-handling", func(w http.ResponseWriter, r *http.Request) {
		metering.AttributeMCPBandwidth(r.Context(), "org-test", uuid.New())
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "event: message\ndata: {\"jsonrpc\":\"2.0\",\"id\":1,\"result\":{}}\n\n")
		// The client reads the event before release closes, so it can only
		// arrive through this flush.
		_ = http.NewResponseController(w).Flush()
		<-release
	})

	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	t.Cleanup(func() { close(release) })

	// The deadline covers the headers and the first event, so a lost flush
	// fails the test instead of blocking it until release closes.
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	t.Cleanup(cancel)
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, server.URL+"/mcp/response-handling", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"ping"}`))
	require.NoError(t, err)
	request.Host = "app.example.com"
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Accept", "application/json, text/event-stream")
	request.Header.Set("Accept-Encoding", "gzip")

	response, err := server.Client().Do(request)
	require.NoError(t, err)
	t.Cleanup(func() { _ = response.Body.Close() })

	require.Equal(t, http.StatusOK, response.StatusCode)
	require.Equal(t, "text/event-stream", response.Header.Get("Content-Type"))
	require.Equal(t, "nosniff", response.Header.Get("X-Content-Type-Options"))
	require.Empty(t, response.Header.Get(constants.HeaderContentEncoding))

	line, err := bufio.NewReader(response.Body).ReadString('\n')
	require.NoError(t, err)
	require.Equal(t, "event: message\n", line)
}
