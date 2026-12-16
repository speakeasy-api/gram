package proxy

import (
	"context"
	"log/slog"
	"net/http"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"

	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/httpstream"
	"github.com/speakeasy-api/gram/server/internal/mcp/mcprequests"
)

const (
	MeterRequests        = "gram.remote_mcp.proxy.requests"
	MeterRequestDuration = "gram.remote_mcp.proxy.request.duration"
	MeterResponseBytes   = "gram.remote_mcp.proxy.response.bytes"
	MeterStreams         = "gram.remote_mcp.proxy.streams"
	MeterStreamDuration  = "gram.remote_mcp.proxy.stream.duration"
	MeterUnrecorded      = "gram.remote_mcp.proxy.unrecorded_failures"
	MeterRateLimited     = "gram.remote_mcp.proxy.rate_limited"
)

// UnrecordedReason names why a failed request owed a reply wrote no connection row.
type UnrecordedReason string

const (
	// UnrecordedSignInChallenge is a 401 or 403 to a request carrying no credential.
	UnrecordedSignInChallenge UnrecordedReason = "sign_in_challenge"

	// UnrecordedNotJudged is an answer left unrecorded by design, such as a 404.
	UnrecordedNotJudged UnrecordedReason = "not_judged"

	// UnrecordedUnclassified is a failure no reason covers: a gap to close.
	UnrecordedUnclassified UnrecordedReason = "unclassified"
)

// StreamEndReason names why a relayed SSE stream ended.
type StreamEndReason string

const (
	// StreamEndUpstreamClosed means the remote MCP server ended the stream.
	StreamEndUpstreamClosed StreamEndReason = "upstream_closed"

	// StreamEndIdleTimeout means the remote MCP server sent nothing for the
	// proxy's streaming idle bound.
	StreamEndIdleTimeout StreamEndReason = "idle_timeout"

	// StreamEndRequestCanceled means the inbound request's context ended:
	// the client went away, or the server cancelled in-flight requests
	// after its shutdown deadline.
	StreamEndRequestCanceled StreamEndReason = "request_canceled"

	// StreamEndShutdown means the proxy closed the stream because the
	// server started shutting down: a listen stream, or a POST stream whose
	// response had already been relayed.
	StreamEndShutdown StreamEndReason = "shutdown"

	// StreamEndShutdownInterrupted means the server's shutdown interrupted a
	// POST stream still waiting on its response, and the proxy answered the
	// request with a JSON-RPC error instead.
	StreamEndShutdownInterrupted StreamEndReason = "shutdown_interrupted"

	// StreamEndMaxAge means the proxy closed the stream because it reached
	// the maximum stream age, before the load balancer's response deadline
	// would cut it: a listen stream, or a POST stream whose response had
	// already been relayed.
	StreamEndMaxAge StreamEndReason = "max_age"

	// StreamEndError means relaying failed for any other reason, such as a
	// write to the client failing or an oversized event.
	StreamEndError StreamEndReason = "error"
)

// streamDurationBuckets spans the life of a relayed stream: POST responses
// usually finish in seconds to minutes, while listen streams that receive
// keepalives stay open for hours.
var streamDurationBuckets = []float64{1, 10, 30, 60, 120, 300, 600, 1800, 3600, 7200, 14400, 28800}

// StreamEnd describes one relayed SSE stream when it ends.
type StreamEnd struct {
	// HTTPMethod is the inbound request's method: GET for a standalone stream,
	// POST for a response or subscriptions/listen stream.
	HTTPMethod string

	// JSONRPCMethod is the method of the request that opened a POST stream.
	// It is client-supplied and is clamped before it becomes a dimension.
	JSONRPCMethod string

	// Reason is why the stream ended.
	Reason StreamEndReason

	// ResponseRelayed reports whether the JSON-RPC response to the request
	// that opened a POST stream had been relayed when the stream ended.
	ResponseRelayed bool

	// Resumable reports whether the upstream sent SSE event ids.
	Resumable bool

	// ResumeRequested reports whether the client sent Last-Event-ID.
	ResumeRequested bool

	// Duration is how long the stream was relayed.
	Duration time.Duration
}

// Metrics owns the counters and histograms recorded for each proxied request.
// A nil *Metrics is valid — Record becomes a no-op — so tests and callers
// that do not care about metrics can pass nil.
type Metrics struct {
	requests        metric.Int64Counter
	requestDuration metric.Float64Histogram
	responseBytes   metric.Int64Histogram
	streams         metric.Int64Counter
	streamDuration  metric.Float64Histogram
	unrecorded      metric.Int64Counter
	rateLimited     metric.Int64Counter

	// httpStreams records every relayed stream on the histogram shared by all
	// long-lived responses, so the proxy's streams are compared with the
	// others by route and end reason.
	httpStreams *httpstream.Metrics
}

// NewMetrics constructs the counter and histograms served by the proxy. Errors
// from the meter are logged and individual instruments are left nil; Record
// handles nil instruments so partial construction still produces usable
// metrics.
func NewMetrics(meter metric.Meter, logger *slog.Logger) *Metrics {
	ctx := context.Background()

	requests, err := meter.Int64Counter(
		MeterRequests,
		metric.WithDescription("Number of requests forwarded to a remote MCP server"),
		metric.WithUnit("{request}"),
	)
	if err != nil {
		logger.ErrorContext(ctx, "failed to create metric", attr.SlogMetricName(MeterRequests), attr.SlogError(err))
	}

	requestDuration, err := meter.Float64Histogram(
		MeterRequestDuration,
		metric.WithDescription("Duration of a request forwarded to a remote MCP server, in seconds"),
		metric.WithUnit("s"),
		metric.WithExplicitBucketBoundaries(0.01, 0.05, 0.1, 0.25, 0.5, 1, 2, 5, 10, 30, 60, 120),
	)
	if err != nil {
		logger.ErrorContext(ctx, "failed to create metric", attr.SlogMetricName(MeterRequestDuration), attr.SlogError(err))
	}

	responseBytes, err := meter.Int64Histogram(
		MeterResponseBytes,
		metric.WithDescription("Bytes relayed from a remote MCP server back to the client"),
		metric.WithUnit("By"),
		metric.WithExplicitBucketBoundaries(
			1024,
			10*1024,
			100*1024,
			1024*1024,
			10*1024*1024,
			50*1024*1024,
		),
	)
	if err != nil {
		logger.ErrorContext(ctx, "failed to create metric", attr.SlogMetricName(MeterResponseBytes), attr.SlogError(err))
	}

	streams, err := meter.Int64Counter(
		MeterStreams,
		metric.WithDescription("Number of SSE streams relayed from a remote MCP server, counted when each ends"),
		metric.WithUnit("{stream}"),
	)
	if err != nil {
		logger.ErrorContext(ctx, "failed to create metric", attr.SlogMetricName(MeterStreams), attr.SlogError(err))
	}

	streamDuration, err := meter.Float64Histogram(
		MeterStreamDuration,
		metric.WithDescription("How long an SSE stream from a remote MCP server was relayed, in seconds"),
		metric.WithUnit("s"),
		metric.WithExplicitBucketBoundaries(streamDurationBuckets...),
	)
	if err != nil {
		logger.ErrorContext(ctx, "failed to create metric", attr.SlogMetricName(MeterStreamDuration), attr.SlogError(err))
	}

	unrecorded, err := meter.Int64Counter(
		MeterUnrecorded,
		metric.WithDescription("Number of failed requests owed a reply that the proxy left unclassified, writing no connection row"),
		metric.WithUnit("{request}"),
	)
	if err != nil {
		logger.ErrorContext(ctx, "failed to create metric", attr.SlogMetricName(MeterUnrecorded), attr.SlogError(err))
	}

	rateLimited, err := meter.Int64Counter(
		MeterRateLimited,
		metric.WithDescription("Number of requests a remote MCP server answered with HTTP 429"),
		metric.WithUnit("{request}"),
	)
	if err != nil {
		logger.ErrorContext(ctx, "failed to create metric", attr.SlogMetricName(MeterRateLimited), attr.SlogError(err))
	}

	return &Metrics{
		requests:        requests,
		requestDuration: requestDuration,
		responseBytes:   responseBytes,
		streams:         streams,
		streamDuration:  streamDuration,
		unrecorded:      unrecorded,
		rateLimited:     rateLimited,
		httpStreams:     httpstream.NewMetrics(meter, logger),
	}
}

// Record emits one sample per instrument for the proxied request. upstreamStatus
// is 0 when the upstream HTTP call never produced a status (timeout, DNS,
// blocked IP, etc.); the status class label collapses these into "error" so
// dashboards can alert on them without per-error-kind cardinality.
//
// Convention: the status_class label reflects the upstream's HTTP status,
// not the user-facing outcome. When a response-side interceptor rejects an
// upstream 200 (e.g. the upstream returned data but we substituted a
// JSON-RPC error envelope for the user), this metric still reports "2xx"
// because the metric measures upstream health. User-facing outcomes are
// available via span status (set to error on rejection) and the
// gram.remote_mcp.proxy.requests counter dimensioned by error class.
func (m *Metrics) Record(ctx context.Context, identity ServerIdentity, method string, upstreamStatus int, responseBytes int64, duration time.Duration) {
	if m == nil {
		return
	}

	labels := []attribute.KeyValue{
		attr.HTTPRequestMethod(method),
		attr.RemoteMCPProxyRemoteStatusClass(statusClass(upstreamStatus)),
	}
	labels = identity.AppendAttributes(labels)

	attrsOpt := metric.WithAttributes(labels...)

	if m.requests != nil {
		m.requests.Add(ctx, 1, attrsOpt)
	}
	if m.requestDuration != nil {
		m.requestDuration.Record(ctx, duration.Seconds(), attrsOpt)
	}
	if m.responseBytes != nil {
		m.responseBytes.Record(ctx, responseBytes, attrsOpt)
	}
}

// RecordStreamEnd emits one sample per instrument for a relayed SSE stream
// that ended. The duration histogram omits the server ids the counter
// carries, so its hour-scale buckets are not multiplied per server.
func (m *Metrics) RecordStreamEnd(ctx context.Context, identity ServerIdentity, end StreamEnd) {
	if m == nil {
		return
	}

	labels := []attribute.KeyValue{
		attr.HTTPRequestMethod(end.HTTPMethod),
		attr.RemoteMCPProxyStreamEndReason(string(end.Reason)),
	}
	if m.streamDuration != nil {
		m.streamDuration.Record(ctx, end.Duration.Seconds(), metric.WithAttributes(labels...))
	}

	if m.streams != nil {
		labels = append(labels,
			attr.McpMethod(mcprequests.ClampMethod(end.JSONRPCMethod)),
			attr.RemoteMCPProxyStreamResponseRelayed(end.ResponseRelayed),
			attr.RemoteMCPProxyStreamResumable(end.Resumable),
			attr.RemoteMCPProxyStreamResumeRequested(end.ResumeRequested),
		)
		m.streams.Add(ctx, 1, metric.WithAttributes(identity.AppendAttributes(labels)...))
	}
}

// RecordUnrecorded counts a failed request owed a reply that wrote no connection row.
func (m *Metrics) RecordUnrecorded(ctx context.Context, identity ServerIdentity, jsonrpcMethod string, upstreamStatus int, reason UnrecordedReason) {
	if m == nil || m.unrecorded == nil {
		return
	}
	labels := []attribute.KeyValue{
		attr.McpMethod(mcprequests.ClampMethod(jsonrpcMethod)),
		attr.RemoteMCPProxyRemoteStatusClass(statusClass(upstreamStatus)),
		attr.RemoteMCPProxyUnrecordedReason(string(reason)),
	}
	m.unrecorded.Add(ctx, 1, metric.WithAttributes(identity.AppendAttributes(labels)...))
}

// RecordRateLimited counts a request the server answered with 429, by the server, the request's
// JSON-RPC method and whether a gateway sent it. The gateway itself is left out, as on every counter here.
func (m *Metrics) RecordRateLimited(ctx context.Context, identity ServerIdentity, jsonrpcMethod string) {
	if m == nil || m.rateLimited == nil {
		return
	}
	labels := []attribute.KeyValue{
		attr.McpMethod(mcprequests.ClampMethod(jsonrpcMethod)),
		attr.RemoteMCPProxyViaGateway(identity.MetaMCPServerID != ""),
	}
	m.rateLimited.Add(ctx, 1, metric.WithAttributes(identity.AppendAttributes(labels)...))
}

// RecordHTTPStreamEnd records a relayed SSE stream that ended on the histogram
// shared by every long-lived response. started is when the proxy received
// the request, so the recorded age is the one the load balancer's deadline
// measures. A cancelled request is told apart here, from its context's
// cause, as a client that went away or the server's shutdown deadline; the
// proxy's own counter reports both as request_canceled.
func (m *Metrics) RecordHTTPStreamEnd(ctx context.Context, r *http.Request, reason StreamEndReason, started time.Time, now time.Time) {
	if m == nil {
		return
	}
	end := reason.httpEndReason()
	if reason == StreamEndRequestCanceled {
		end = httpstream.CanceledReason(r.Context())
	}
	m.httpStreams.RecordEnd(ctx, r, end, started, now)
}

// httpEndReason maps a proxy stream end onto the reasons shared by every
// long-lived response. Both shutdown reasons map to the server shutting down;
// the proxy's own counter keeps them apart.
func (r StreamEndReason) httpEndReason() httpstream.EndReason {
	switch r {
	case StreamEndUpstreamClosed:
		return httpstream.EndUpstreamClosed
	case StreamEndIdleTimeout:
		return httpstream.EndIdleTimeout
	case StreamEndRequestCanceled:
		return httpstream.EndClientClosed
	case StreamEndShutdown, StreamEndShutdownInterrupted:
		return httpstream.EndServerShutdown
	case StreamEndMaxAge:
		return httpstream.EndMaxAge
	case StreamEndError:
		return httpstream.EndError
	default:
		return httpstream.EndError
	}
}

// statusClass buckets an upstream HTTP status code into a low-cardinality
// label. Zero — meaning no response was received — maps to "error" so
// operationally-interesting error cases share a label with upstream errors
// that never produced a status.
func statusClass(code int) string {
	switch {
	case code == 0:
		return "error"
	case code >= 200 && code < 300:
		return "2xx"
	case code >= 300 && code < 400:
		return "3xx"
	case code >= 400 && code < 500:
		return "4xx"
	case code >= 500 && code < 600:
		return "5xx"
	default:
		return "other"
	}
}
