// Package proxy forwards MCP client requests to an upstream Remote MCP
// Server and relays its responses back to the client. It implements the
// minimum surface required by the Model Context Protocol's Streamable HTTP
// transport (DELETE, GET, and POST on a single endpoint path) while exposing
// extension points for request/response inspection via interceptors.
//
// The proxy is intentionally transport-focused: callers are responsible for
// authenticating the client, loading the RemoteMcpServer configuration, and
// decrypting any secret header values before handing the resolved data to the
// proxy.
package proxy

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"sync/atomic"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"

	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/constants"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/guardian"
	"github.com/speakeasy-api/gram/server/internal/mcp/mcpversions"
	"github.com/speakeasy-api/gram/server/internal/o11y"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/shutdowndrain"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

const (
	// DefaultNonStreamingTimeout bounds the connect+headers phase for every
	// upstream request, plus the body read for non-streaming responses. The
	// MCP spec only mandates that implementations establish timeouts; it
	// does not prescribe a value, so this matches the 60s default used by
	// common MCP SDK implementations.
	//
	// For streaming responses (text/event-stream), this only bounds the
	// connect+headers phase — once headers are received, per-event idle
	// bounds via [DefaultStreamingTimeout] take over and the stream runs
	// until upstream ends it, it goes idle, or it reaches the proxy's
	// MaxStreamAge.
	DefaultNonStreamingTimeout = 60 * time.Second

	// DefaultStreamingTimeout is the per-event idle bound applied to
	// streaming response bodies. The clock resets on every successful Read
	// from the upstream body, so a stream that's actively producing events
	// stays alive indefinitely; only inactivity longer than this duration
	// terminates the stream. Activity here is byte-level, so SSE keepalive
	// comments (`: keepalive\n`) reset the clock too — operators can keep
	// streams alive across long tool-call wait periods by sending
	// keepalives.
	DefaultStreamingTimeout = 60 * time.Second

	// DefaultMaxBufferedBodyBytes bounds the size of a JSON body that is
	// fully read into memory before parsing (via [io.ReadAll]) on both the
	// inbound user request and the upstream response. It exists to prevent
	// a misbehaving peer from sending arbitrarily large JSON bodies that
	// would exhaust server memory during parse.
	//
	// Streamed responses (Content-Type: text/event-stream) are not subject
	// to this cap — their bytes flow through bounded read/write buffers and
	// never materialize in a single allocation. Stream duration is bounded
	// by the request context deadline, not by this value.
	//
	// Set generously — large tool results (long-form text, base64-encoded
	// payloads) legitimately exceed a few MB — but bounded to keep parse
	// allocations predictable. Overridden per-proxy via
	// [Proxy.MaxBufferedBodyBytes].
	DefaultMaxBufferedBodyBytes int64 = 50 * 1024 * 1024
)

// ServerIdentity bundles the correlation ids the proxy stamps onto its
// telemetry. RemoteMCPServerID is populated for remote_mcp_servers-backed
// proxies, TunneledMCPServerID is populated for tunneled_mcp_servers-backed
// proxies, and McpServerID is the fronting mcp_servers row id users manage.
// Keeping these distinct prevents tunneled IDs from being recorded as remote
// MCP server IDs, while still threading the fronting server id alongside either
// backend id.
type ServerIdentity struct {
	RemoteMCPServerID   string
	TunneledMCPServerID string
	McpServerID         string
	// MetaMCPServerID is set when the proxy call was dispatched through a
	// gateway (meta MCP server). Attribution only.
	MetaMCPServerID string
}

func (i ServerIdentity) SourceID() string {
	if i.RemoteMCPServerID != "" {
		return i.RemoteMCPServerID
	}
	return i.TunneledMCPServerID
}

func (i ServerIdentity) ToolURNKind() string {
	// Remote MCP servers share the canonical externalmcp URN kind; only a
	// tunnel-only identity maps to the tunneledmcp kind.
	if i.TunneledMCPServerID != "" && i.RemoteMCPServerID == "" {
		return string(urn.ToolKindTunneledMCP)
	}
	return string(urn.ToolKindExternalMCP)
}

func (i ServerIdentity) SlogAttrs() []slog.Attr {
	attrs := make([]slog.Attr, 0, 4)
	if i.RemoteMCPServerID != "" {
		attrs = append(attrs, attr.SlogRemoteMCPServerID(i.RemoteMCPServerID))
	}
	if i.TunneledMCPServerID != "" {
		attrs = append(attrs, attr.SlogTunneledMCPServerID(i.TunneledMCPServerID))
	}
	if i.McpServerID != "" {
		attrs = append(attrs, attr.SlogMcpServerID(i.McpServerID))
	}
	if i.MetaMCPServerID != "" {
		attrs = append(attrs, attr.SlogMetaMcpServerID(i.MetaMCPServerID))
	}
	return attrs
}

// AppendAttributes deliberately omits MetaMCPServerID: it labels OTEL metric
// instruments, and a per-gateway dimension there is a cardinality cost the
// counters must not pay. Per-gateway analytics live in ClickHouse.
func (i ServerIdentity) AppendAttributes(attrs []attribute.KeyValue) []attribute.KeyValue {
	if i.RemoteMCPServerID != "" {
		attrs = append(attrs, attr.RemoteMCPServerID(i.RemoteMCPServerID))
	}
	if i.TunneledMCPServerID != "" {
		attrs = append(attrs, attr.TunneledMCPServerID(i.TunneledMCPServerID))
	}
	if i.McpServerID != "" {
		attrs = append(attrs, attr.McpServerID(i.McpServerID))
	}
	return attrs
}

// ServerOwner is the server's slug and the organization and project that own it.
// A slug left empty is logged as its id.
type ServerOwner struct {
	OrganizationID   string
	OrganizationSlug string
	ProjectID        string
	ProjectSlug      string
	McpServerSlug    string
}

// UpstreamResponseRetry is how a retried upstream request differs from the
// first. A zero field leaves that part of the request unchanged.
type UpstreamResponseRetry struct {
	// RemoteURL replaces the upstream URL; empty keeps it.
	RemoteURL string

	// Headers replaces the configured headers; nil keeps them.
	Headers []ConfiguredHeader

	// AuthorizationOverride replaces the bearer token presented upstream;
	// empty keeps it.
	AuthorizationOverride string
}

// UpstreamResponseRetryer inspects the first upstream response, before any of
// it is relayed, and returns how to send the request once more, or nil to
// keep the response.
type UpstreamResponseRetryer func(ctx context.Context, resp *http.Response) (*UpstreamResponseRetry, error)

// ChainUpstreamResponseRetryers tries each retryer in order and returns the
// first retry one asks for, or its error. The proxy retries once, so later
// retryers only see responses earlier ones keep. Nil retryers are skipped.
func ChainUpstreamResponseRetryers(retryers ...UpstreamResponseRetryer) UpstreamResponseRetryer {
	return func(ctx context.Context, resp *http.Response) (*UpstreamResponseRetry, error) {
		for _, retryer := range retryers {
			if retryer == nil {
				continue
			}

			retry, err := retryer(ctx, resp)
			if err != nil || retry != nil {
				return retry, err
			}
		}

		return nil, nil
	}
}

// Proxy is a one-request handler that forwards inbound MCP client requests
// to a configured Remote MCP Server. A fresh value is expected per inbound
// request so the SessionID and interceptor state stay tied to a single
// client exchange.
type Proxy struct {
	RequestObserver RequestObserver
	// SessionClients, when set, attributes observed requests to the client
	// their session reported at initialize. Nil attributes them by User-Agent.
	SessionClients SessionClients
	// GuardianPolicy is used to build a fresh, non-pooled HTTP client per
	// upstream request. Pooling is inappropriate here because each Proxy
	// instance handles a single upstream host and discards the connection
	// when the request finishes; a pooled transport would accumulate idle
	// connections across distinct Remote MCP Servers without ever reusing
	// them.
	GuardianPolicy *guardian.Policy

	// GuardianClientOptions are applied to every HTTP client built from
	// GuardianPolicy for this target. Remote MCP targets leave this nil;
	// the proxy opts into the configured, destination-scoped catalog rule.
	// Tunnel-backed targets use guardian.WithAllowedCIDRBlocks to permit
	// dialing the tunnel gateway's cluster-internal (RFC1918) advertise
	// address — those addresses come from the trusted route store, not from
	// user input.
	GuardianClientOptions []guardian.ClientOption

	Logger *slog.Logger
	Tracer trace.Tracer

	// NonStreamingTimeout bounds the connect+headers phase for every
	// upstream request, plus the body read for non-streaming responses.
	// For streaming (text/event-stream) responses this only bounds the
	// connect+headers phase; per-event idle bounds via StreamingTimeout
	// take over once headers are received. Callers must set an explicit
	// value; use [DefaultNonStreamingTimeout] for the package default.
	NonStreamingTimeout time.Duration

	// Drain ends streams that only carry server-initiated messages when the
	// server starts shutting down: the standalone GET stream and the
	// 2026-07-28 subscriptions/listen stream. POST streams end as soon as
	// their response has been relayed. A request still waiting on the remote
	// MCP server at the interrupt deadline is answered with a JSON-RPC error,
	// unless it is a subscriptions/listen request (never interrupted) or a
	// notification (answered with HTTP 503). Nil leaves streams open until
	// they end on their own.
	Drain *shutdowndrain.Drain

	// StreamingTimeout is the per-event idle bound applied to streaming
	// response bodies. The clock resets on every successful Read from
	// upstream, so an actively producing stream stays alive indefinitely
	// — only inactivity longer than this duration terminates the stream.
	// Callers must set an explicit value; use [DefaultStreamingTimeout]
	// for the package default.
	StreamingTimeout time.Duration

	// MaxStreamAge bounds how long a relayed stream stays open, measured from
	// the proxy's receipt of the request, so it ends before the load
	// balancer's response deadline cuts it. At this age a standalone GET
	// stream closes with an SSE retry field for the client to reopen it, a
	// subscriptions/listen stream closes after its completion result, and any
	// other POST stream whose response was already relayed simply ends. A POST
	// stream still waiting on its response is left open: closing it would
	// cancel the request. Zero or negative leaves streams open until they end
	// on their own.
	MaxStreamAge time.Duration

	// Metrics records per-request counters and histograms. Nil is safe and
	// disables metrics recording; tests that do not care about metrics pass
	// nil here.
	Metrics *Metrics

	// MaxBufferedBodyBytes bounds the size of any JSON body that is fully
	// read into memory before parsing — applied to both the inbound user
	// request and the upstream response. Streamed responses are not subject
	// to this cap; see [DefaultMaxBufferedBodyBytes] for the rationale.
	// Callers must set an explicit value; use [DefaultMaxBufferedBodyBytes]
	// for the package default.
	MaxBufferedBodyBytes int64

	// Identity carries the two correlation ids attached to every span, log
	// line, and metric the proxy emits: the remote_mcp_servers row id and
	// the fronting mcp_servers row id. Both are optional and omitted when
	// empty rather than emitted as empty-string labels.
	Identity ServerIdentity

	// Owner names the server and the organization and project that own it on
	// log lines people read. Metrics never carry it.
	Owner ServerOwner

	// RemoteURL is the upstream endpoint all requests are forwarded to.
	RemoteURL string

	// Headers are applied on top of any forwarded client headers when
	// constructing the upstream request and checked against HeaderPolicy.
	Headers []ConfiguredHeader

	// HeaderPolicy selects how configured and copied client headers are
	// filtered. The zero value is [HeaderPolicyRemote].
	HeaderPolicy HeaderPolicy

	// AuthorizationOverride is the Bearer token to set on the outgoing
	// Authorization header. The caller's incoming Authorization is
	// always dropped (Speakeasy-issued credentials — API keys, OAuth tokens,
	// chat-session JWTs — are not meaningful upstream); when this field
	// is non-empty the proxy emits "Authorization: Bearer <override>"
	// instead. Use it for two flows:
	//
	//   - External OAuth: forward the caller's Bearer verbatim by
	//     setting this to the caller's own token (the upstream MCP
	//     server is the AS).
	//   - OAuth-proxy token swap: set this to a stored outbound
	//     credential resolved from the caller's Speakeasy-issued OAuth
	//     token.
	//
	// Leave empty (default) to send no Authorization upstream.
	AuthorizationOverride string

	// CallerAssertion signs the caller's identity for each forwarded request,
	// after headers are set. Proxies with an issuer never follow redirects.
	CallerAssertion func(context.Context) (string, error)

	// UpstreamResponseRetryer may replace the upstream target once after
	// response headers arrive but before any response is relayed to the user.
	// It is used by tunneled MCP to fail over stale gateway owners.
	UpstreamResponseRetryer UpstreamResponseRetryer

	// UpstreamResponseInterceptor, when set, runs once against the final
	// upstream response — after any retry, before any header or body byte is
	// relayed to the user. It may mutate resp.Header (headers are copied to
	// the client afterwards). On POST, a [RejectError] is converted into a
	// correlated JSON-RPC error response; any other non-nil error aborts the
	// relay entirely so the caller's error path owns the client response.
	UpstreamResponseInterceptor func(ctx context.Context, resp *http.Response) error

	// DisableRedirects stops the upstream HTTP client from following redirect
	// responses; the 3xx relays to the caller as-is. Following a redirect
	// would replay Speakeasy's internal forward headers (including the tunnel
	// forward token) against an upstream-controlled URL.
	DisableRedirects bool

	// StrictToolSelection hardens typed tools handling for sessions carrying
	// a restrictive tool selection, where the default relay-verbatim
	// treatment of undecodable traffic would bypass the selection
	// interceptors: a tools/call whose params fail to decode is rejected
	// before forwarding, and a 2xx terminal tools/list response that cannot
	// be decoded into a typed view fails closed with a sanitized JSON-RPC
	// error instead of relaying unfiltered bytes. Non-2xx responses still
	// relay verbatim — they signal errors and carry no usable inventory, and
	// converting them would break WWW-Authenticate challenge relay.
	StrictToolSelection bool

	// AnonymousCaller reports that the caller reached a public server without
	// a Speakeasy credential, which lets cacheable results keep the upstream's own
	// cache hints when nothing else Speakeasy forwards varies by caller. The zero
	// value labels them private, so a handler that does not establish
	// anonymity fails safe.
	AnonymousCaller bool

	// WWWAuthenticate is the challenge relayed to the client when the
	// upstream rejects a request (401/403), replacing the upstream's own
	// WWW-Authenticate — the upstream challenge names the upstream's
	// protected-resource metadata, which misdirects a client that
	// authenticated with this server. Empty when the endpoint has no
	// authorization server of its own (nothing to substitute); the
	// upstream challenge then relays verbatim.
	WWWAuthenticate string

	// UserRequestObservationInterceptors run before method-level policy. They
	// must be observation-only so every recognized tools/call can reach its
	// pre-forward enforcement checkpoint before a rejecting policy runs.
	UserRequestObservationInterceptors []UserRequestInterceptor

	// UserRequestInterceptors run after tools/call pre-forward enforcement and
	// may reject or mutate the request before downstream typed handling.
	UserRequestInterceptors []UserRequestInterceptor

	// InitializeRequestInterceptors run for inbound "initialize" JSON-RPC
	// requests only, after the generic UserRequestInterceptors chain has
	// completed. Non-initialize requests skip this loop entirely.
	InitializeRequestInterceptors []InitializeRequestInterceptor

	// RemoteMessageInterceptors run for each JSON-RPC message arriving
	// from the remote MCP server: once per application/json POST response,
	// and once per parseable SSE event in a streamed response. Returning
	// a non-nil error blocks the message from being relayed to the user;
	// see [RemoteMessageInterceptor] for transport-specific rejection
	// semantics.
	RemoteMessageInterceptors []RemoteMessageInterceptor

	// ToolsCallPreForwardInterceptors run for every inbound "tools/call"
	// after the generic request census and before params decode failures or
	// downstream typed interceptors can permit protected work. Interceptors in
	// this phase must tolerate a ToolsCallRequest with nil Params.
	ToolsCallPreForwardInterceptors []ToolsCallRequestInterceptor

	// ToolsCallRequestInterceptors run for inbound "tools/call" JSON-RPC
	// requests whose params decoded successfully, after method-level preflight.
	// Non-tools/call and malformed tools/call requests skip this loop entirely.
	ToolsCallRequestInterceptors []ToolsCallRequestInterceptor

	// ToolsCallResponseInterceptors run for "tools/call" JSON-RPC responses
	// only, after the generic RemoteMessageInterceptors chain has
	// completed. Dispatches from either the JSON response path or — for
	// SSE responses — when a terminal response event matching the
	// originating request ID is seen. Responses to non-tools/call requests
	// skip this loop entirely.
	ToolsCallResponseInterceptors []ToolsCallResponseInterceptor

	// ToolsCallFailureInterceptors run once for a forwarded "tools/call"
	// whose reply never reached ToolsCallResponseInterceptors. See
	// [ToolsCallFailureInterceptor].
	ToolsCallFailureInterceptors []ToolsCallFailureInterceptor

	// ToolsCallRefusalInterceptors run once for a "tools/call" a request or
	// response interceptor refused. See [ToolsCallRefusalInterceptor].
	ToolsCallRefusalInterceptors []ToolsCallRefusalInterceptor

	// JudgeListingAnswers refuses a tool listing's 429, 5xx or non-MCP answer with an [UpstreamAnswerError].
	JudgeListingAnswers bool

	// KeepRateLimitStatus answers a rate-limited request with the server's 429 instead of
	// [rateLimitedAnswerStatus], for an in-process caller that backs off on the status itself.
	KeepRateLimitStatus bool

	// RequestFailureInterceptors run once for a forwarded request other than
	// "tools/call" that the remote MCP server answered with a non-2xx status.
	// See [RequestFailureInterceptor].
	RequestFailureInterceptors []RequestFailureInterceptor

	// RequestServedInterceptors run once for a forwarded POST the remote MCP
	// server answered without an error. See [RequestServedInterceptor].
	RequestServedInterceptors []RequestServedInterceptor

	// ToolsListRequestInterceptors run for inbound "tools/list" JSON-RPC
	// requests only, after the generic UserRequestInterceptors chain has
	// completed. Non-tools/list requests skip this loop entirely.
	ToolsListRequestInterceptors []ToolsListRequestInterceptor

	// ToolsListResponseInterceptors run for "tools/list" JSON-RPC responses
	// only, after the generic RemoteMessageInterceptors chain has
	// completed. Dispatches from either the JSON response path or — for
	// SSE responses — when a terminal response event matching the
	// originating request ID is seen. Responses to non-tools/list requests
	// skip this loop entirely.
	ToolsListResponseInterceptors []ToolsListResponseInterceptor

	// ResourcesReadRequestInterceptors run for inbound "resources/read"
	// JSON-RPC requests only, after the generic UserRequestInterceptors
	// chain has completed. Non-resources/read requests skip this loop
	// entirely.
	ResourcesReadRequestInterceptors []ResourcesReadRequestInterceptor

	// ResourcesReadResponseInterceptors run for "resources/read" JSON-RPC
	// responses only, after the generic RemoteMessageInterceptors chain has
	// completed. Dispatches from either the JSON response path or — for
	// SSE responses — when a terminal response event matching the
	// originating request ID is seen. Responses to non-resources/read
	// requests skip this loop entirely.
	ResourcesReadResponseInterceptors []ResourcesReadResponseInterceptor

	// ResourcesListRequestInterceptors run for inbound "resources/list"
	// JSON-RPC requests only, after the generic UserRequestInterceptors
	// chain has completed. Non-resources/list requests skip this loop
	// entirely.
	ResourcesListRequestInterceptors []ResourcesListRequestInterceptor

	// ResourcesListResponseInterceptors run for "resources/list" JSON-RPC
	// responses only, after the generic RemoteMessageInterceptors chain has
	// completed. Dispatches from either the JSON response path or — for
	// SSE responses — when a terminal response event matching the
	// originating request ID is seen. Responses to non-resources/list
	// requests skip this loop entirely.
	ResourcesListResponseInterceptors []ResourcesListResponseInterceptor

	// LocalAnswerers may answer a single-message request in place of the
	// remote MCP server, after every request interceptor and policy check has
	// passed. A request none of them answers is forwarded.
	LocalAnswerers []LocalAnswerer

	// ResponseEditors may replace the result of the remote MCP server's
	// response to the user's request, on the JSON path and on the matching
	// response event of an SSE stream, after the typed response interceptors.
	ResponseEditors []ResponseEditor
}

// Delete forwards an inbound DELETE to the remote MCP server. In MCP's
// Streamable HTTP transport, DELETE is used by clients to explicitly
// terminate a session identified by Mcp-Session-Id (see spec § Session
// Management).
func (p *Proxy) Delete(w http.ResponseWriter, r *http.Request) (err error) {
	start := time.Now()
	ctx, span := p.Tracer.Start(r.Context(), "remotemcp.proxy.Delete", trace.WithAttributes(p.requestSpanAttributes(r, http.MethodDelete)...))
	defer span.End()
	defer func() {
		if err != nil {
			span.SetStatus(codes.Error, err.Error())
			span.RecordError(err, trace.WithStackTrace(true))
		}
	}()

	var (
		upstreamStatus int
		responseBytes  int64
	)
	defer func() {
		p.Metrics.Record(ctx, p.Identity, http.MethodDelete, upstreamStatus, responseBytes, time.Since(start))
	}()

	//nolint:bodyclose // Body is closed via the defer below; linter can't trace the close across the forwardRequest helper.
	_, upstreamResp, err := p.forwardRequestWithRetry(ctx, r, "", func() io.Reader { return http.NoBody }, nil)
	if err != nil {
		return err
	}
	defer o11y.NoLogDefer(upstreamResp.Body.Close)

	upstreamStatus = upstreamResp.StatusCode
	span.SetAttributes(attr.RemoteMCPProxyRemoteStatusCode(upstreamStatus))

	if p.UpstreamResponseInterceptor != nil {
		if err := p.UpstreamResponseInterceptor(ctx, upstreamResp); err != nil {
			return fmt.Errorf("upstream response interceptor: %w", err)
		}
	}

	n, err := writeResponse(w, upstreamResp, upstreamResp.Body, p.WWWAuthenticate)
	responseBytes = n
	if err != nil {
		return err
	}
	return nil
}

// Get forwards an inbound GET to the remote MCP server. In MCP's Streamable
// HTTP transport, GET is used by clients to open a Server-Sent Events stream
// so the server can push requests and notifications unprompted (see spec
// § Listening for Messages from the Server). The response body is streamed
// through with a flush after each chunk so SSE events reach the client without
// being buffered to EOF.
//
// Per the spec, upstream MUST respond with either Content-Type:
// text/event-stream or HTTP 405 Method Not Allowed. The text/event-stream
// path goes through [Proxy.relaySSEStream] for per-event interceptor
// dispatch; any other response (the spec'd 405, or non-conformant upstream
// behavior) is relayed verbatim via [writeResponse] so the user's MCP
// runtime sees what upstream actually said.
func (p *Proxy) Get(w http.ResponseWriter, r *http.Request) (err error) {
	start := time.Now()
	ctx, span := p.Tracer.Start(r.Context(), "remotemcp.proxy.Get", trace.WithAttributes(p.requestSpanAttributes(r, http.MethodGet)...))
	defer span.End()
	defer func() {
		if err != nil {
			span.SetStatus(codes.Error, err.Error())
			span.RecordError(err, trace.WithStackTrace(true))
		}
	}()

	var (
		upstreamStatus int
		responseBytes  int64
	)
	defer func() {
		p.Metrics.Record(ctx, p.Identity, http.MethodGet, upstreamStatus, responseBytes, time.Since(start))
	}()

	upstreamReq, upstreamResp, err := p.forwardRequestWithRetry(ctx, r, "", func() io.Reader { return http.NoBody }, nil)
	if err != nil {
		return err
	}
	defer o11y.NoLogDefer(upstreamResp.Body.Close)

	upstreamStatus = upstreamResp.StatusCode
	span.SetAttributes(attr.RemoteMCPProxyRemoteStatusCode(upstreamStatus))

	if p.UpstreamResponseInterceptor != nil {
		if err := p.UpstreamResponseInterceptor(ctx, upstreamResp); err != nil {
			return fmt.Errorf("upstream response interceptor: %w", err)
		}
	}

	// Per MCP spec § Listening for Messages from the Server, upstream MUST
	// return either Content-Type: text/event-stream or HTTP 405. Route SSE
	// responses through the per-event relay so RemoteMessageInterceptors
	// fire for server-initiated requests and notifications; relay any
	// non-SSE response (spec'd 405, or non-conformant body) verbatim so
	// the user's MCP runtime sees upstream's actual response instead of
	// silently misparsing it as an SSE stream.
	if isEventStream(upstreamResp.Header) {
		// A resumed stream can replay a reply to a cacheable request, and
		// nothing on it says which request a reply answers, so assume any
		// attached filter shaped it.
		label := p.resolveCacheLabel(r, len(p.ToolsListResponseInterceptors) > 0 || len(p.ResourcesListResponseInterceptors) > 0)
		stopDrain := p.Drain.AfterStart(func() { drainStream(upstreamResp.Body) })
		defer stopDrain()
		age := p.streamAge(start)
		stopAge := age.afterDeadline(func() { rotateStream(upstreamResp.Body) })
		defer stopAge()

		streamStart := time.Now()
		relay := &sseRelay{bytes: 0, responseRelayed: atomic.Bool{}, resumable: false, method: "", served: false, age: age, waitingSince: time.Time{}}
		streamErr := p.relaySSEStream(ctx, w, r, upstreamReq, upstreamResp, jsonrpc.ID{}, relay, nil, nil, nil, nil, nil, nil, label)
		responseBytes = relay.bytes
		reason := streamEndReason(r, upstreamResp.Body, streamErr)
		defer func() {
			p.Metrics.RecordStreamEnd(ctx, p.Identity, StreamEnd{
				HTTPMethod:      http.MethodGet,
				JSONRPCMethod:   "",
				Reason:          reason,
				ResponseRelayed: false,
				Resumable:       relay.resumable,
				ResumeRequested: r.Header.Get(lastEventIDHeader) != "",
				Duration:        time.Since(streamStart),
			})
			p.Metrics.RecordHTTPStreamEnd(ctx, r, reason, start, time.Now())
		}()

		switch reason {
		case StreamEndShutdown, StreamEndMaxAge:
			// The server MAY close this stream at any time; the retry field
			// asks the client to reconnect, which reaches a replica that is
			// still serving, or opens a fresh stream whose deadline is further
			// away.
			n, writeErr := writeSSERetry(w)
			responseBytes += n
			if writeErr != nil {
				p.Logger.DebugContext(ctx, "write retry to closed remote mcp listen stream",
					attr.SlogComponent("remotemcp.proxy"), attr.SlogRemoteMCPProxyStreamEndReason(string(reason)), attr.SlogError(writeErr))
			}
			return nil
		case StreamEndIdleTimeout:
			// The standalone GET stream is idle by nature — most upstreams
			// never send unsolicited server-initiated messages, so the
			// per-event idle bound firing is the stream's expected end, not
			// a fault. End the response cleanly; the client re-opens the
			// stream per spec § Listening for Messages from the Server.
			p.Logger.DebugContext(ctx, "closing idle remote mcp listen stream",
				attr.SlogComponent("remotemcp.proxy"))
			return nil
		case StreamEndUpstreamClosed, StreamEndShutdownInterrupted:
			// A GET stream is never interrupted: it closes when the drain
			// starts.
			return nil
		case StreamEndError:
			if _, read := errors.AsType[*upstreamReadError](streamErr); read && p.Identity.TunneledMCPServerID == "" {
				// The remote MCP server, or a proxy in front of it, broke off
				// the listen stream mid-read, such as with an HTTP/2 stream
				// reset. Like an upstream close, the client re-opens the
				// stream, so this is not a fault of the proxy. A tunneled
				// server's immediate upstream is our own tunnel gateway, so a
				// break there stays an error.
				p.Logger.WarnContext(ctx, "remote mcp server broke off listen stream",
					attr.SlogComponent("remotemcp.proxy"), attr.SlogError(streamErr))
				return nil
			}
			return oops.E(oops.CodeUnexpected, streamErr, "relay mcp listen stream").LogError(ctx, p.Logger)
		case StreamEndRequestCanceled:
			return oops.E(oops.CodeUnexpected, streamErr, "relay mcp listen stream").LogError(ctx, p.Logger)
		}
		return nil
	}

	n, err := writeResponse(w, upstreamResp, upstreamResp.Body, p.WWWAuthenticate)
	responseBytes = n
	if err != nil {
		return err
	}
	return nil
}

// Post forwards an inbound POST to the remote MCP server, running any
// configured interceptors before the forward and after the response returns.
// POST is the primary MCP method — every JSON-RPC message sent by the client
// is a POST to the MCP endpoint (see spec § Sending Messages to the Server).
func (p *Proxy) Post(w http.ResponseWriter, r *http.Request) (err error) {
	start := time.Now()
	// A row from earlier in the request is about something else, not this forward's failure.
	outer := r.Context()
	r = r.WithContext(contextvalues.WithConnectionReferenceSlot(outer))
	// The caller writes the returned error, so it gets this forward's reference.
	defer func() {
		if err != nil {
			contextvalues.ReplaceConnectionReference(outer, contextvalues.ConnectionReference(r.Context()))
		}
	}()
	ctx, span := p.Tracer.Start(r.Context(), "remotemcp.proxy.Post", trace.WithAttributes(p.requestSpanAttributes(r, http.MethodPost)...))
	defer span.End()
	defer func() {
		if err != nil {
			span.SetStatus(codes.Error, err.Error())
			span.RecordError(err, trace.WithStackTrace(true))
		}
	}()

	var (
		upstreamStatus int
		upstreamHeader http.Header
		upstreamSent   http.Header
		responseBytes  int64
	)
	defer func() {
		p.Metrics.Record(ctx, p.Identity, http.MethodPost, upstreamStatus, responseBytes, time.Since(start))
	}()

	userReq := &UserRequest{UserHTTPRequest: r, JSONRPCMessages: nil, body: nil, dirty: false}
	if parseErr := userReq.ParseJSONRPCMessages(p.MaxBufferedBodyBytes); parseErr != nil {
		// Batch (array) bodies are rejected ahead of the decoder so the
		// user sees a spec-shaped JSON-RPC error envelope instead of a
		// generic decode error. No id can be extracted from a batch
		// body, so writeRejection takes the invalid-id branch (HTTP 400
		// + envelope without the "id" field) per MCP Streamable HTTP.
		if errors.Is(parseErr, ErrBatchRequest) {
			responseBytes = p.writeRejection(ctx, w, span, jsonrpc.ID{}, &RejectError{
				Code:    RejectCodeInvalidRequest,
				Message: ErrBatchRequest.Error(),
				Data:    nil,
			})
			return nil
		}
		return oops.E(oops.CodeBadRequest, parseErr, "invalid jsonrpc request").LogError(ctx, p.Logger)
	}

	// Decoded before the generic chain so the requested version is recorded
	// even when an interceptor rejects the request. A rejected handshake is
	// still a handshake worth attributing to a protocol revision.
	initializeReq, _ := initializeRequestFromUserRequest(userReq)
	recordRequestedProtocolVersion(span, initializeReq)

	ctx, observation := beginObservation(ctx, p.RequestObserver, p.SessionClients, userReq, initializeReq)
	defer func() {
		if observation == nil {
			return
		}
		outcome := "incomplete"
		if r.Context().Err() != nil {
			outcome = "canceled"
		} else if err != nil {
			outcome = "error"
		}
		observation.finish(outcome)
	}()

	// Extract the originating request id once. Used as the correlation id
	// on any rejection envelope written back to the user — invalid id
	// (notification) leads writeRejection to omit the field and use HTTP
	// 4xx per MCP spec.
	//
	// NOTE: the length-1 guard reflects MCP 2025-06-18 Streamable HTTP
	// transport, which carries exactly one JSON-RPC message per POST. If
	// batched requests ever return to the spec, this needs to extract
	// per-message ids and writeRejection needs a batch-aware overload.
	var userReqID jsonrpc.ID
	if len(userReq.JSONRPCMessages) == 1 {
		if rpcReq, ok := userReq.JSONRPCMessages[0].(*jsonrpc.Request); ok {
			userReqID = rpcReq.ID
		}
	}

	if err := p.runUserRequestInterceptors(ctx, userReq, p.UserRequestObservationInterceptors); err != nil {
		return p.dispatchInterceptorError(ctx, w, span, userReqID, err, &responseBytes)
	}

	toolsCallReq, toolsCallDecodeErr := toolsCallRequestFromUserRequest(userReq)
	toolsCallPreflightReq := toolsCallReq
	if toolsCallPreflightReq == nil && len(p.ToolsCallPreForwardInterceptors) > 0 && hasTopLevelJSONRPCMethod(userReq.body, methodToolsCall) {
		toolsCallPreflightReq = &ToolsCallRequest{Params: nil, UserRequest: userReq, responded: false, refused: false}
		// The decoded method differs from an earlier tools/call member. Keep the
		// synthetic request recognized after preflight so private proxies reject
		// the ambiguous bytes instead of forwarding them past typed policy.
		toolsCallReq = toolsCallPreflightReq
		toolsCallDecodeErr = errors.New("ambiguous tools/call request")
	}
	if toolsCallPreflightReq != nil && len(p.ToolsCallPreForwardInterceptors) > 0 {
		if err := p.runToolsCallPreForwardInterceptors(ctx, toolsCallPreflightReq); err != nil {
			return p.dispatchInterceptorError(ctx, w, span, userReqID, err, &responseBytes)
		}
	}

	if err := p.runUserRequestInterceptors(ctx, userReq, p.UserRequestInterceptors); err != nil {
		return p.dispatchInterceptorError(ctx, w, span, userReqID, err, &responseBytes)
	}

	// Strict sessions authorize from the decoded message but forward the
	// original bytes, so the two must be unambiguously the same: exactly one
	// parsed message per POST (an empty body would pass every per-message
	// check vacuously yet still be forwarded authenticated) and no JSON that
	// a first-wins parser would read differently than Go's last-wins decoder.
	// Run tools/call method preflight first so ambiguous calls cannot bypass
	// transport-level policy evaluation.
	if p.StrictToolSelection {
		if len(userReq.JSONRPCMessages) != 1 {
			responseBytes = p.writeRejection(ctx, w, span, userReqID, &RejectError{
				Code:    RejectCodeInvalidRequest,
				Message: "exactly one JSON-RPC message is required",
				Data:    nil,
			})
			return nil
		}
		if verr := ValidateStrictJSONRPCBody(userReq.body); verr != nil {
			responseBytes = p.writeRejection(ctx, w, span, userReqID, &RejectError{
				Code:    RejectCodeInvalidRequest,
				Message: "ambiguous JSON-RPC message: " + verr.Error(),
				Data:    nil,
			})
			return nil
		}
	}

	// A request Speakeasy answers itself never reaches the remote server, so
	// the typed per-RPC chain, which meters and limits what is forwarded
	// (resources/read usage caps among it), does not apply to it.
	userRPC := singleUserRPC(userReq)
	if response, answered, err := p.answerLocally(ctx, userRPC); err != nil {
		return p.dispatchInterceptorError(ctx, w, span, userReqID, err, &responseBytes)
	} else if answered {
		n, writeErr := writeLocalAnswer(w, response)
		responseBytes = n
		if decoded, decodeErr := jsonrpc.DecodeMessage(response); decodeErr == nil {
			observeReply(ctx, decoded, userReqID, userRPC.Method, false)
		}
		return writeErr
	}

	// Typed per-RPC dispatch runs after the generic chain, method preflight,
	// and strict validation. The decoded views are nil for any request whose
	// method does not match — the corresponding typed loop is skipped in that
	// case. At most one of the three is non-nil for a given request.
	if initializeReq != nil {
		if err := p.runInitializeRequestInterceptors(ctx, initializeReq); err != nil {
			return p.dispatchInterceptorError(ctx, w, span, userReqID, err, &responseBytes)
		}
	}
	if toolsCallReq != nil && toolsCallDecodeErr != nil {
		if len(p.ToolsCallPreForwardInterceptors) > 0 || p.StrictToolSelection {
			// Private proxies and strict tool selections fail closed after their
			// method-level preflight rather than forwarding a call that downstream
			// typed interceptors could not inspect.
			responseBytes = p.writeRejection(ctx, w, span, userReqID, &RejectError{
				Code:    RejectCodeInvalidParams,
				Message: "malformed tools/call request",
				Data:    nil,
			})
			return nil
		}

		// Public non-strict proxies preserve their legacy relay behavior, but
		// the malformed request must not enter typed response dispatch.
		toolsCallReq = nil
	}
	if toolsCallReq != nil {
		// Attach the tool name to the parent Post span so the existing
		// `tool_name` materialized column on ClickHouse `telemetry_logs`
		// populates for proxied traffic without any further plumbing —
		// matching how /mcp aggregations already work.
		span.SetAttributes(attr.ToolName(toolsCallReq.Params.Name))
		if err := p.runToolsCallRequestInterceptors(ctx, toolsCallReq); err != nil {
			return p.dispatchInterceptorError(ctx, w, span, userReqID, err, &responseBytes)
		}
	}

	toolsListReq, _ := toolsListRequestFromUserRequest(userReq)
	if toolsListReq != nil {
		if err := p.runToolsListRequestInterceptors(ctx, toolsListReq); err != nil {
			return p.dispatchInterceptorError(ctx, w, span, userReqID, err, &responseBytes)
		}
	} else if p.StrictToolSelection && userRequestMethod(userReq) == methodToolsList {
		// A tools/list whose params fail to decode would forward without a
		// typed view, skipping both the response interceptors and the
		// fail-closed response guard — a lenient upstream could relay the
		// full unfiltered inventory. Reject it here instead.
		responseBytes = p.writeRejection(ctx, w, span, userReqID, &RejectError{
			Code:    RejectCodeInvalidParams,
			Message: "malformed tools/list request",
			Data:    nil,
		})
		return nil
	}

	resourcesReadReq, _ := resourcesReadRequestFromUserRequest(userReq)
	if resourcesReadReq != nil {
		// Attach the resource URI to the parent Post span so the
		// `gram.resource.uri` attribute on traces populates for proxied
		// resource reads, mirroring how tools/call sets `tool_name`.
		span.SetAttributes(attr.ResourceURI(resourcesReadReq.Params.URI))
		if err := p.runResourcesReadRequestInterceptors(ctx, resourcesReadReq); err != nil {
			return p.dispatchInterceptorError(ctx, w, span, userReqID, err, &responseBytes)
		}
	}

	resourcesListReq, _ := resourcesListRequestFromUserRequest(userReq)
	if resourcesListReq != nil {
		if err := p.runResourcesListRequestInterceptors(ctx, resourcesListReq); err != nil {
			return p.dispatchInterceptorError(ctx, w, span, userReqID, err, &responseBytes)
		}
	}

	label := p.requestCacheLabel(r, userReq)

	// Materialize any typed-setter mutations (e.g. ToolsCallRequest.SetArguments)
	// into the cached body bytes so the forwarder sends the mutated payload
	// upstream. A no-op when no interceptor mutated the request.
	if mutated, err := userReq.refreshBody(); err != nil {
		return oops.E(oops.CodeUnexpected, err, "refresh mutated request body").LogError(ctx, p.Logger)
	} else if mutated {
		p.logWithIdentity(ctx, slog.LevelInfo, "forwarding mutated request body upstream",
			attr.SlogComponent("remotemcp.proxy"))
	}

	// A forwarded tools/call whose reply never reaches the typed response
	// chain below still failed: the remote server was unreachable, answered
	// with something other than a tools/call reply, or ended its stream
	// first. A notification is owed no reply, and a call the user canceled
	// did not fail. failure, when set, is the cause recorded instead of err,
	// for endings answered without returning an error.
	var failure error
	// fault, when set, is why a 2xx answer failed before its reply reached the app.
	var fault error
	// appGone reports that writing the answer to the app failed, which is not the server's fault.
	appGone := false
	toolsCallForwarded := toolsCallReq != nil && userReqID.IsValid()
	defer func() {
		if !toolsCallForwarded || r.Context().Err() != nil {
			return
		}
		if toolsCallReq.responded {
			// A JSON-RPC error relayed with a failing status still failed; served needs a 2xx.
			if !toolsCallReq.refused && upstreamStatus != 0 && (upstreamStatus < 200 || upstreamStatus >= 300) {
				p.runRequestFailureInterceptors(contextvalues.WithoutConnectionReference(ctx), &RequestFailure{Method: mcpversions.MethodToolsCall, StatusCode: upstreamStatus, Header: upstreamHeader, SentHeader: upstreamSent, Err: err})
			}
			return
		}
		cause := err
		if failure != nil {
			cause = failure
		}
		failCtx := ctx
		if fault != nil {
			cause = joinFault(fault, cause)
			failCtx = contextvalues.WithoutConnectionReference(ctx)
		}
		p.runToolsCallFailureInterceptors(failCtx, &ToolsCallFailure{Request: toolsCallReq, StatusCode: upstreamStatus, Header: upstreamHeader, SentHeader: upstreamSent, Err: cause})
	}()

	jsonrpcMethod := userRequestMethod(userReq)
	listen := jsonrpcMethod == mcpversions.MethodSubscriptionsListen && userReqID.IsValid()

	// The upstream call runs under forwardCtx so the shutdown interrupt can
	// abandon it, with shutdowndrain.ErrInterrupted as the cause, while ctx stays live
	// for answering the client and running interceptors. A subscriptions/listen
	// stream is not interrupted: it already ends when the drain starts.
	relay := &sseRelay{bytes: 0, responseRelayed: atomic.Bool{}, resumable: false, method: jsonrpcMethod, served: false, age: p.streamAge(start), waitingSince: time.Time{}}
	forwardCtx, cancelForward := context.WithCancelCause(ctx)
	defer cancelForward(nil)
	if !listen {
		stopInterrupt := p.Drain.AfterInterrupt(func() {
			if !relay.responseRelayed.Load() {
				cancelForward(shutdowndrain.ErrInterrupted)
			}
		})
		defer stopInterrupt()
	}
	// answerInterrupted ends a request the drain interrupted before any
	// response header was written.
	answerInterrupted := func(upstreamResp *http.Response) error {
		failure = oops.E(oops.CodeUnavailable, shutdowndrain.ErrInterrupted, "interrupted by server shutdown")
		observation.finish("incomplete")
		p.logInterrupted(ctx, jsonrpcMethod, false)
		responseBytes = p.writeInterruptedResponse(ctx, w, span, userReqID, jsonrpcMethod)
		p.cancelUpstreamRequest(ctx, r, userReqID, answeredBy(upstreamResp))
		return nil
	}

	validateUpstreamRequest := func(upstreamReq *http.Request) error {
		if rejection := validateMirroredHeaders(upstreamReq, userReq); rejection != nil {
			return rejection
		}
		return nil
	}
	upstreamReq, upstreamResp, err := p.forwardRequestWithRetry(forwardCtx, r, jsonrpcMethod, userReq.BodyReader, validateUpstreamRequest)
	if err != nil {
		if rejection, ok := errors.AsType[*RejectError](err); ok {
			// Refused before it was sent, like a request interceptor
			// rejection: the remote server never saw the call.
			toolsCallForwarded = false
			responseBytes = p.writeRejection(ctx, w, span, userReqID, rejection)
			return nil
		}
		if shutdowndrain.Interrupted(forwardCtx) {
			return answerInterrupted(nil)
		}
		// As on a tool call, a message owed no reply is not recorded. A refused redirect was answered.
		if !toolsCallForwarded && userReqID.IsValid() && r.Context().Err() == nil && !errors.Is(err, ErrRemoteMCPRedirectRefused) {
			p.runRequestFailureInterceptors(ctx, &RequestFailure{Method: jsonrpcMethod, StatusCode: 0, Header: http.Header{}, SentHeader: http.Header{}, Err: err})
		}
		return err
	}
	defer o11y.NoLogDefer(upstreamResp.Body.Close)

	upstreamStatus = upstreamResp.StatusCode
	upstreamHeader = upstreamResp.Header
	if upstreamResp.Request != nil {
		upstreamSent = upstreamResp.Request.Header
	}
	// A request owed a reply whose answer is not MCP is recorded before the app is
	// answered, so the app gets the row's reference. The app falls back from a
	// server/discover that fails, so that answer is not judged.
	judgeAnswer := userReqID.IsValid() && !listen && jsonrpcMethod != mcpversions.MethodServerDiscover
	answerRecorded := false
	recordAnswer := func(cause error) {
		answerRecorded = true
		if toolsCallForwarded {
			toolsCallForwarded = false
			p.runToolsCallFailureInterceptors(ctx, &ToolsCallFailure{Request: toolsCallReq, StatusCode: upstreamStatus, Header: upstreamHeader, SentHeader: upstreamSent, Err: cause})
			return
		}
		p.runRequestFailureInterceptors(ctx, &RequestFailure{Method: jsonrpcMethod, StatusCode: upstreamStatus, Header: upstreamHeader, SentHeader: upstreamSent, Err: cause})
	}
	if upstreamStatus < 200 || upstreamStatus >= 300 {
		observation.finish("error")
		if !toolsCallForwarded {
			defer func() {
				if !answerRecorded {
					p.runRequestFailureInterceptors(ctx, &RequestFailure{Method: jsonrpcMethod, StatusCode: upstreamStatus, Header: upstreamHeader, SentHeader: upstreamSent, Err: err})
				}
			}()
		}
	} else {
		// A 2xx answer that failed before its reply reached the app, recorded without a reference.
		// Deferred after the tool call's defer, so it runs first and sets the fault that one reads.
		defer func() {
			if fault == nil && err != nil && !appGone {
				fault = answerFault(err)
			}
			if fault == nil || answerRecorded || r.Context().Err() != nil {
				return
			}
			if toolsCallForwarded {
				// The tool call's own deferred report carries fault.
				return
			}
			if judgeAnswer {
				p.runRequestFailureInterceptors(contextvalues.WithoutConnectionReference(ctx), &RequestFailure{Method: jsonrpcMethod, StatusCode: upstreamStatus, Header: upstreamHeader, SentHeader: upstreamSent, Err: joinFault(fault, err)})
			}
		}()
	}
	span.SetAttributes(attr.RemoteMCPProxyRemoteStatusCode(upstreamStatus))

	if p.UpstreamResponseInterceptor != nil {
		if err := p.UpstreamResponseInterceptor(ctx, upstreamResp); err != nil {
			if rejection, ok := errors.AsType[*RejectError](err); ok {
				responseBytes = p.writeRejection(ctx, w, span, userReqID, rejection)
				return nil
			}
			return fmt.Errorf("upstream response interceptor: %w", err)
		}
	}

	// Recorded after the response interceptor so the session id is the one
	// the client is answered with, and before the relay so a follow-up request
	// on another replica finds it.
	if initializeReq != nil && p.SessionClients != nil && upstreamStatus >= 200 && upstreamStatus < 300 {
		if sessionID := upstreamResp.Header.Get(McpSessionIDHeader); sessionID != "" {
			p.SessionClients.RecordInitialize(ctx, sessionID, initializeReq.Params)
		}
	}

	// When upstream returns Content-Type: text/event-stream (per MCP spec
	// § Sending Messages to the Server, step 5), dispatch through the
	// SSE-aware relay where RemoteMessageInterceptors fire per parseable
	// event and typed tools/call response interceptors fire on the
	// terminal response event. The buffered JSON-path interceptor chain
	// below is bypassed entirely for SSE responses because the body is
	// not a single message to hand off — it's a stream of them.
	if isEventStream(upstreamResp.Header) {
		// A listen stream ends as soon as the drain starts; any other stream
		// ends then only if its response was already relayed.
		stopDrain := p.Drain.AfterStart(func() {
			if listen || relay.responseRelayed.Load() {
				drainStream(upstreamResp.Body)
			}
		})
		defer stopDrain()
		// A listen stream is rotated at its maximum age; any other stream is
		// rotated then only if its response was already relayed, because
		// closing a POST stream cancels a request still in flight.
		stopAge := relay.age.afterDeadline(func() {
			if listen || relay.responseRelayed.Load() {
				rotateStream(upstreamResp.Body)
			}
		})
		defer stopAge()

		streamStart := time.Now()
		streamErr := p.relaySSEStream(ctx, w, r, upstreamReq, upstreamResp, userReqID, relay, userRPC, initializeReq, toolsCallReq, toolsListReq, resourcesReadReq, resourcesListReq, label)
		responseBytes = relay.bytes
		responseRelayed := relay.responseRelayed.Load()
		reason := streamEndReason(r, upstreamResp.Body, streamErr)
		if shutdowndrain.Interrupted(forwardCtx) {
			// The interrupt only fires before the response is relayed, but the
			// response may still have been relayed while it was firing; the
			// client has its answer then, so the stream simply closed.
			reason = StreamEndShutdownInterrupted
			if responseRelayed {
				reason = StreamEndShutdown
			}
		}
		if upstreamStatus >= 200 && upstreamStatus < 300 {
			fault = StreamEndFault(reason, StreamEnding{Owed: judgeAnswer, Relayed: responseRelayed, Resumable: relay.resumable, SlowApp: reason == StreamEndIdleTimeout && !relay.waitedOnUpstream(time.Now(), p.StreamingTimeout), Err: streamErr})
		}
		defer func() {
			p.Metrics.RecordStreamEnd(ctx, p.Identity, StreamEnd{
				HTTPMethod:      http.MethodPost,
				JSONRPCMethod:   jsonrpcMethod,
				Reason:          reason,
				ResponseRelayed: responseRelayed,
				Resumable:       relay.resumable,
				ResumeRequested: false,
				Duration:        time.Since(streamStart),
			})
			p.Metrics.RecordHTTPStreamEnd(ctx, r, reason, start, time.Now())
		}()

		// Headers are already on the wire, so every ending that still owes
		// the client a response writes it as an SSE event and returns nil:
		// an error returned from here would reach the client as a bare line
		// SSE parsers drop.
		switch reason {
		case StreamEndShutdown, StreamEndMaxAge:
			// Ending the subscription with its completion result, rather than
			// dropping the stream, tells the client the server ended it on
			// purpose. Any other drained or rotated stream already relayed its
			// response.
			if listen && !responseRelayed {
				n, writeErr := p.writeListenCompletion(w, userReqID)
				responseBytes += n
				if writeErr != nil {
					p.Logger.DebugContext(ctx, "write completion to closed subscriptions/listen stream",
						attr.SlogComponent("remotemcp.proxy"), attr.SlogRemoteMCPProxyStreamEndReason(string(reason)), attr.SlogError(writeErr))
				}
			}
			return nil
		case StreamEndShutdownInterrupted:
			failure = oops.E(oops.CodeUnavailable, shutdowndrain.ErrInterrupted, "interrupted by server shutdown")
			observation.finish("incomplete")
			p.logInterrupted(ctx, jsonrpcMethod, relay.resumable)
			n, writeErr := writeInterruptedEvent(w, userReqID, jsonrpcMethod)
			responseBytes += n
			if writeErr != nil {
				p.Logger.DebugContext(ctx, "write shutdown error to remote mcp response stream",
					attr.SlogComponent("remotemcp.proxy"), attr.SlogError(writeErr))
			}
			p.cancelUpstreamRequest(ctx, r, userReqID, answeredBy(upstreamResp))
			return nil
		case StreamEndUpstreamClosed:
			// An upstream that closes a request's stream without responding
			// leaves the client waiting out its own timeout, so answer for
			// it. Two clean closes are left alone: a stream that carried
			// event ids may be closed on purpose for the client to resume
			// with Last-Event-ID (MCP 2025-11-25 polling), and a
			// subscriptions/listen stream that drops is the client's signal
			// to reconnect, which an error response would turn into a
			// failed subscription.
			if !responseRelayed && userReqID.IsValid() && !relay.resumable && !listen {
				observation.finish("incomplete")
				failure = oops.E(oops.CodeGatewayError, nil, "remote MCP server closed its response stream before responding").
					LogWarn(ctx, p.Logger)
				if fault != nil {
					recordAnswer(fault)
				}
				responseBytes += p.writeStreamFailure(ctx, w, userReqID, "The MCP server closed its response stream before responding.")
			}
			return nil
		case StreamEndIdleTimeout:
			// Unlike the standalone GET stream, a POST response stream going
			// idle means the upstream stalled mid-reply — the client is still
			// owed a terminal response event. Surface it as an upstream fault
			// with the idle bound named, not a bare context error.
			observation.finish("incomplete")
			failure = oops.E(oops.CodeGatewayError, streamErr,
				"remote MCP server went idle mid-response (no data for %s)", p.StreamingTimeout,
			).LogWarn(ctx, p.Logger, attr.SlogRemoteMCPProxyStreamResponseRelayed(responseRelayed))
			if !responseRelayed {
				responseBytes += p.writeStreamFailure(ctx, w, userReqID, fmt.Sprintf("The MCP server sent nothing for %s before responding.", p.StreamingTimeout))
			}
			return nil
		case StreamEndRequestCanceled:
			// The client is gone; there is no one to answer.
			return oops.E(oops.CodeUnexpected, streamErr, "relay mcp response stream").
				LogError(ctx, p.Logger, attr.SlogRemoteMCPProxyStreamResponseRelayed(responseRelayed))
		case StreamEndError:
			failure = oops.E(oops.CodeUnexpected, streamErr, "relay mcp response stream").
				LogError(ctx, p.Logger, attr.SlogRemoteMCPProxyStreamResponseRelayed(responseRelayed))
			if !responseRelayed {
				responseBytes += p.writeStreamFailure(ctx, w, userReqID, "Relaying the MCP server's response failed.")
			}
			return nil
		}
		return nil
	}

	bodyBytes, msg, err := readJSONRPCBody(upstreamResp.Body, p.MaxBufferedBodyBytes)
	if err != nil && shutdowndrain.Interrupted(forwardCtx) {
		return answerInterrupted(upstreamResp)
	}
	// A rate limiter in front of the server often answers in plain text, which the app can
	// neither read nor tie to its request.
	if judgeAnswer && rateLimitedAnswer(upstreamStatus, bodyBytes, msg, err) {
		answer := newRateLimitedAnswer(upstreamResp, bodyBytes)
		if toolsCallForwarded && r.Context().Err() != nil {
			// A call the user canceled did not fail, as in the tool call's deferred report.
			toolsCallForwarded = false
		} else {
			recordAnswer(answer)
		}
		responseBytes = p.writeRateLimitedAnswer(ctx, w, span, userReqID, answer)
		return nil
	}
	if judgeAnswer && notMCPAnswer(upstreamStatus, upstreamSent, bodyBytes, msg, err) {
		p.Logger.WarnContext(ctx, "remote mcp server answered a request with something other than an MCP response",
			attr.SlogComponent("remotemcp.proxy"),
			attr.SlogHTTPResponseStatusCode(upstreamStatus))
		answer := newUpstreamAnswerError(upstreamResp, bodyBytes, &NotMCPResponseError{StatusCode: upstreamStatus})
		recordAnswer(answer.Cause)
		responseBytes = p.writeUpstreamAnswer(ctx, w, span, userReqID, answer, notMCPAnswerStatus(upstreamStatus))
		return nil
	}
	switch {
	case errors.Is(err, ErrUndecodableJSONRPCBody):
		// The remote returned a non-SSE body that isn't a single JSON-RPC
		// message. A request owed a reply was judged above, so only
		// server/discover and a JSON-RPC error with no id, relayed under
		// the app's id, reach the first sub-case. Two sub-cases, split by whether the client's request
		// expects a reply:
		//
		//   - The client sent a request (valid id) and upstream answered 2xx
		//     with a non-JSON-RPC body. Observed with upstreams that reply to
		//     an authenticated request with their backing API's raw envelope
		//     (e.g. {"Output":…,"Version":…}) instead of a JSON-RPC result
		//     (AIS-267). Relaying that verbatim hands the client a payload its
		//     JSON-RPC layer can neither parse nor correlate to its outstanding
		//     call, so the connection fails opaquely. Synthesize a JSON-RPC
		//     error carrying the originating id so the client surfaces a clean,
		//     correlatable failure with the upstream's actual body for
		//     debugging.
		//
		//   - Everything else (no id — a notification with no reply slot; or a
		//     non-2xx status, except a plain 429 owed a reply, answered above) keeps the verbatim
		//     relay, mirroring the SSE relay path's treatment of undecodable
		//     events. This preserves the bare-heartbeat-scalar behavior. msg is
		//     nil, so interceptors are skipped and bodyBytes is written through
		//     below.
		if userReqID.IsValid() && upstreamStatus >= 200 && upstreamStatus < 300 {
			if upstreamErr, ok := uncorrelatedJSONRPCError(bodyBytes); ok {
				responseBytes = p.writeRejection(ctx, w, span, userReqID, &RejectError{Code: int(upstreamErr.Code), Message: upstreamErr.Message, Data: upstreamErr.Data})
				return nil
			}
			p.Logger.WarnContext(ctx, "remote mcp server returned non-json-rpc 2xx body; synthesizing json-rpc error for client",
				attr.SlogError(err),
				attr.SlogComponent("remotemcp.proxy"),
				attr.SlogHTTPResponseStatusCode(upstreamStatus))
			responseBytes = p.writeRejection(ctx, w, span, userReqID, &RejectError{
				Code:    RejectCodeInternalError,
				Message: notMCPAnswerMessage,
				Data:    nonJSONRPCUpstreamData(upstreamResp, bodyBytes),
			})
			return nil
		}
		p.Logger.WarnContext(ctx, "relaying undecodable remote mcp response to client verbatim", attr.SlogError(err))
	case err != nil:
		return oops.E(oops.CodeUnexpected, err, "invalid jsonrpc response from remote mcp server").LogError(ctx, p.Logger)
	}

	// Empty bodies skip interceptor invocation but still relay through to
	// the client (preserves status-only responses).
	toolsListTypedHandled := false
	if msg != nil {
		remoteMsg := &RemoteMessage{
			UserHTTPRequest:    r,
			RemoteHTTPRequest:  upstreamReq,
			RemoteHTTPResponse: upstreamResp,
			Message:            msg,
			dirty:              false,
			recovered:          false,
		}

		if err := p.runRemoteMessageInterceptors(ctx, remoteMsg); err != nil {
			return p.dispatchInterceptorError(ctx, w, span, userReqID, err, &responseBytes)
		}

		// The response id is matched against the request's even though this
		// path carries exactly one message each way, so the check is symmetric
		// with the SSE path and an upstream answering with an id it was never
		// asked about is not attributed as this session's negotiation.
		if initializeReq != nil {
			if resp, ok := msg.(*jsonrpc.Response); ok && jsonrpcIDsEqual(resp.ID, userReqID) {
				recordNegotiatedProtocolVersion(span, remoteMsg)
			}
		}

		// Typed response dispatch runs after the generic chain, symmetric
		// with the request side. Only runs when the originating request
		// was a typed method (tools/call or tools/list) AND the upstream
		// response decoded into a typed view.
		if toolsCallReq != nil {
			if toolsCallResp, ok := toolsCallResponseFromRemoteMessage(toolsCallReq, remoteMsg); ok {
				if err := p.runToolsCallResponseInterceptors(ctx, toolsCallResp); err != nil {
					return p.dispatchInterceptorError(ctx, w, span, userReqID, err, &responseBytes)
				}
			}
		}

		if toolsListReq != nil {
			if toolsListResp, ok := toolsListResponseFromRemoteMessage(toolsListReq, remoteMsg); ok {
				toolsListTypedHandled = true
				if err := p.runToolsListResponseInterceptors(ctx, toolsListResp); err != nil {
					return p.dispatchInterceptorError(ctx, w, span, userReqID, err, &responseBytes)
				}
			}
		}

		if resourcesReadReq != nil {
			if resourcesReadResp, ok := resourcesReadResponseFromRemoteMessage(resourcesReadReq, remoteMsg); ok {
				if err := p.runResourcesReadResponseInterceptors(ctx, resourcesReadResp); err != nil {
					return p.dispatchInterceptorError(ctx, w, span, userReqID, err, &responseBytes)
				}
			}
		}

		if resourcesListReq != nil {
			if resourcesListResp, ok := resourcesListResponseFromRemoteMessage(resourcesListReq, remoteMsg); ok {
				if err := p.runResourcesListResponseInterceptors(ctx, resourcesListResp); err != nil {
					return p.dispatchInterceptorError(ctx, w, span, userReqID, err, &responseBytes)
				}
			}
		}

		// Label the result after every interceptor has run, covering
		// results that never decoded into a typed view. A strict proxy
		// still rejects an undecodable tools/list result below; labelling
		// it first wastes a splice but never relays it.
		if err := p.runResponseEditors(ctx, userRPC, remoteMsg); err != nil {
			return p.dispatchInterceptorError(ctx, w, span, userReqID, err, &responseBytes)
		}
		if remoteMsg.recovered && (upstreamResp.StatusCode < 200 || upstreamResp.StatusCode >= 300) {
			upstreamResp.StatusCode = http.StatusOK
			upstreamResp.Status = "200 OK"
		}

		interceptorMutated := remoteMsg.dirty
		if err := applyCacheLabel(remoteMsg, label); err != nil {
			return p.dispatchInterceptorError(ctx, w, span, userReqID, err, &responseBytes)
		}

		// Materialize any typed-setter mutations (e.g.
		// ToolsListResponse.SetTools) and the cache label into fresh wire
		// bytes that replace the upstream's original payload. A no-op when
		// nothing mutated the response.
		if mutated, ok, err := remoteMsg.materializedBytes(); err != nil {
			return oops.E(oops.CodeUnexpected, err, "encode mutated response body").LogError(ctx, p.Logger)
		} else if ok {
			bodyBytes = mutated
			p.logWithIdentity(ctx, mutatedRelayLogLevel(interceptorMutated), "relaying mutated response body to client",
				attr.SlogComponent("remotemcp.proxy"))
		}
	}

	// A 2xx tools/list reply that never produced a typed view (empty body,
	// undecodable message, or a non-list payload) would relay unfiltered
	// bytes past the selection interceptors. The undecodable valid-id 2xx
	// case has already returned a synthesized error above; this closes the
	// remaining shapes.
	if p.StrictToolSelection && toolsListReq != nil && !toolsListTypedHandled &&
		upstreamStatus >= 200 && upstreamStatus < 300 {
		p.Logger.WarnContext(ctx, "failing closed on unreadable tools/list response under strict tool selection",
			attr.SlogComponent("remotemcp.proxy"),
			attr.SlogHTTPResponseStatusCode(upstreamStatus))
		responseBytes = p.writeRejection(ctx, w, span, userReqID, &RejectError{
			Code:    RejectCodeInternalError,
			Message: "remote MCP server returned an unreadable tools/list response",
			Data:    nil,
		})
		return nil
	}

	n, err := writeResponse(w, upstreamResp, bytes.NewReader(bodyBytes), p.WWWAuthenticate)
	responseBytes = n
	if err != nil {
		appGone = true
		return err
	}
	// An acknowledgement with no reply serves a notification only when it is empty, not an error page.
	if observeReply(ctx, msg, userReqID, jsonrpcMethod, p.wantsServed(upstreamStatus) && (msg != nil || len(bodyBytes) == 0)) {
		p.runRequestServedInterceptors(ctx)
	}
	return nil
}

// forwardRequest builds and sends the upstream HTTP request, applying a
// two-phase timeout policy:
//
//   - Phase 1 (connect + headers): bounded by [Proxy.NonStreamingTimeout]
//     via a [time.AfterFunc] that cancels the request's context if the
//     headers don't arrive in time. Tracked via a timer rather than
//     [context.WithTimeout] so that, once headers arrive and we know
//     whether the response is streaming, we can stop the timer without
//     cancelling the body.
//
//   - Phase 2 (body): for non-streaming responses the timer is reset to
//     bound the body read; for streaming responses the timer is stopped
//     and a [streamReader] enforces a per-event idle bound via
//     [Proxy.StreamingTimeout] instead, leaving the stream's total
//     duration unbounded so legitimate long-running tool calls aren't
//     cut off mid-stream.
//
// Body close (via [cancellingBody] for non-streaming or [streamReader]
// for streaming) calls the request-context cancel and stops the phase
// timer, releasing all resources.
//
// The returned [*http.Request] is the outbound request as built by the proxy
// — populated with the configured remote URL, the headers we applied via
// [Proxy.applyRequestHeaders], and the request body. It is returned alongside
// the response so callers can hand it to interceptors as
// [RemoteMessage.RemoteHTTPRequest]. See the field doc for why this is
// preferable to relying on [http.Response.Request].
// forwardRequest sends r upstream once and counts an answer of 429 against jsonrpcMethod, the
// request's JSON-RPC method or empty for none, as soon as the client returns it.
func (p *Proxy) forwardRequest(
	ctx context.Context,
	r *http.Request,
	jsonrpcMethod string,
	body io.Reader,
	validate func(*http.Request) error,
) (*http.Request, *http.Response, error) {
	forwardCtx, forwardCancel := context.WithCancel(ctx)
	phaseTimer := time.AfterFunc(p.NonStreamingTimeout, forwardCancel)

	upstreamReq, err := http.NewRequestWithContext(forwardCtx, r.Method, p.RemoteURL, body)
	if err != nil {
		phaseTimer.Stop()
		forwardCancel()
		return nil, nil, &ForwardSetupError{Err: oops.E(oops.CodeUnexpected, err, "build MCP server request").LogError(ctx, p.Logger), Kind: ForwardSetupInternal}
	}
	if p.Identity.RemoteMCPServerID != "" {
		if _, err := validateRemoteMCPTransportURL(upstreamReq.URL.String()); err != nil {
			phaseTimer.Stop()
			forwardCancel()
			return nil, nil, &ForwardSetupError{Err: p.classifyForwardError(ctx, fmt.Errorf("validate remote MCP target: %w", err), false), Kind: ForwardSetupConfiguration}
		}
	}

	if err := p.applyRequestHeaders(ctx, r, upstreamReq); err != nil {
		phaseTimer.Stop()
		forwardCancel()
		return nil, nil, err
	}
	if validate != nil {
		if err := validate(upstreamReq); err != nil {
			phaseTimer.Stop()
			forwardCancel()
			return upstreamReq, nil, err
		}
	}

	options := append([]guardian.ClientOption{guardian.WithInternalCatalog()}, p.GuardianClientOptions...)
	client := p.GuardianPolicy.Client(options...)
	if p.DisableRedirects || p.CallerAssertion != nil {
		client.CheckRedirect = func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		}
	} else if p.Identity.RemoteMCPServerID != "" {
		configuredOrigin := upstreamReq.URL
		client.CheckRedirect = func(req *http.Request, via []*http.Request) error {
			// Setting CheckRedirect replaces net/http's default policy, hop
			// limit included, so the limit has to be restored here. Without
			// it an upstream redirect loop runs until the phase timeout
			// instead of stopping after a bounded number of hops.
			if len(via) > maxRemoteMCPRedirects {
				return fmt.Errorf("stopped after %d redirects: %w", maxRemoteMCPRedirects, ErrRemoteMCPRedirectRefused)
			}
			if _, err := validateRemoteMCPTransportURL(req.URL.String()); err != nil {
				return fmt.Errorf("validate remote MCP redirect: %w: %w", ErrRemoteMCPRedirectRefused, err)
			}
			// A 307 or 308 off-origin would hand the JSON-RPC request — tool
			// arguments included — to a host the upstream chose. Stripping
			// credentials does not cover that, so refuse.
			if CrossOriginBodyReplay(configuredOrigin, req) {
				return fmt.Errorf("remote MCP redirect to %s: %w: %w", req.URL.Host, ErrRemoteMCPRedirectRefused, ErrCrossOriginRemoteMCPRedirect)
			}
			// Other redirects are still followed, but a hop off the
			// configured origin travels without the project's credentials
			// or the call's arguments mirrored into headers.
			if !sameRemoteMCPOrigin(configuredOrigin, req.URL) {
				p.stripConfiguredCredentials(req.Header)
				stripMirroredArguments(req.Header)
			}
			return nil
		}
	}
	resp, err := client.Do(upstreamReq)
	if err != nil {
		// timer.Stop() returns false if the timer has already fired;
		// that's how we distinguish a phase-1 timeout from a parent
		// cancellation when both surface as the same context error
		// inside the http.Client error chain.
		timedOut := !phaseTimer.Stop()
		forwardCancel()
		return nil, nil, p.classifyForwardError(ctx, err, timedOut)
	}
	// A proxy without metrics serves a synthetic probe, not user traffic, so its 429 is neither counted nor logged.
	rateLimited := resp.StatusCode == http.StatusTooManyRequests && p.Metrics != nil
	if rateLimited {
		// A redirect that turned the request into a GET carried no JSON-RPC message.
		if resp.Request != nil && resp.Request.Method != upstreamReq.Method {
			jsonrpcMethod = ""
		}
		p.Metrics.RecordRateLimited(ctx, p.Identity, jsonrpcMethod)
	}

	// Atomically transition out of the headers-phase window. Stop returning
	// false means the AfterFunc has already started — forwardCancel was
	// (or is being) called, and any body Read on resp would race with the
	// cancellation and surface as an opaque context error. Close the body,
	// release the context, and return a clean phase-1 timeout instead.
	headersInTime := phaseTimer.Stop()
	// Logged once the timer is stopped, so writing the line cannot time the answer out.
	if rateLimited {
		p.logRateLimited(ctx, resp, jsonrpcMethod)
	}
	if !headersInTime {
		_ = resp.Body.Close()
		forwardCancel()
		return nil, nil, p.classifyForwardError(ctx, context.DeadlineExceeded, true)
	}

	if isEventStream(resp.Header) {
		// Streaming response: hand body lifetime over to streamReader's
		// per-event idle bound. The headers-phase timer is already stopped.
		resp.Body = newStreamReader(resp.Body, p.StreamingTimeout, forwardCancel)
	} else {
		// Non-streaming response: re-arm the timer to bound body read with
		// a fresh NonStreamingTimeout window; cancellingBody stops the
		// timer and the request context when the body is closed.
		phaseTimer.Reset(p.NonStreamingTimeout)
		resp.Body = &cancellingBody{ReadCloser: resp.Body, cancel: forwardCancel, timer: phaseTimer}
	}

	// Outbound auth rejections are the primary diagnostic when a stored or
	// forwarded token is refused (e.g. audience mismatch, upstream-side
	// revocation). The upstream's RFC 6750 challenge carries the
	// machine-readable reason and — for issuer-gated endpoints — is
	// replaced before relay, so this log line is its only surface.
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		p.Logger.WarnContext(ctx, "remote mcp server rejected outbound credentials",
			attr.SlogComponent("remotemcp.proxy"),
			attr.SlogHTTPResponseStatusCode(resp.StatusCode),
			attr.SlogHTTPResponseHeaderWWWAuthenticate(resp.Header.Get("WWW-Authenticate")),
			attr.SlogRemoteMCPServerID(p.Identity.RemoteMCPServerID),
			attr.SlogMcpServerID(p.Identity.McpServerID))
	}

	return upstreamReq, resp, nil
}

// forwardRequestWithRetry forwards r, retrying once when the retryer asks. jsonrpcMethod is the
// request's JSON-RPC method, or empty for none.
func (p *Proxy) forwardRequestWithRetry(
	ctx context.Context,
	r *http.Request,
	jsonrpcMethod string,
	body func() io.Reader,
	validate func(*http.Request) error,
) (*http.Request, *http.Response, error) {
	upstreamReq, upstreamResp, err := p.forwardRequest(ctx, r, jsonrpcMethod, body(), validate)
	if err != nil || p.UpstreamResponseRetryer == nil {
		return upstreamReq, upstreamResp, err
	}

	retry, err := p.UpstreamResponseRetryer(ctx, upstreamResp)
	if err != nil {
		// Callers bail on err before they register their Body.Close defer,
		// so an open response returned alongside an error is leaked — it
		// would pin the upstream connection until the phase timer fires.
		// Close it here and return no response.
		o11y.NoLogDefer(upstreamResp.Body.Close)
		return upstreamReq, nil, err
	}
	if retry == nil {
		return upstreamReq, upstreamResp, nil
	}
	o11y.NoLogDefer(upstreamResp.Body.Close)

	if retry.RemoteURL != "" {
		p.RemoteURL = retry.RemoteURL
	}
	if retry.Headers != nil {
		p.Headers = retry.Headers
	}
	if retry.AuthorizationOverride != "" {
		p.AuthorizationOverride = retry.AuthorizationOverride
	}
	return p.forwardRequest(ctx, r, jsonrpcMethod, body(), validate)
}

// relaySSEStream parses Server-Sent Events from the upstream body, relays
// each event to the user with a per-event flush, and fires per-event
// interceptors (generic plus typed dispatch when applicable). Use this for
// GET responses and for POST responses where upstream returned
// text/event-stream.
//
// Interceptors run after each event is flushed so real-time streaming to
// the client is preserved. Their errors are logged and span-marked but do
// not abort the stream — headers are already sent by the time the first
// event is emitted, and an inconsistent mid-stream close would deliver a
// truncated stream to the client.
//
// Events whose data fails to decode as a JSON-RPC message are still
// relayed verbatim but are skipped for interceptor invocation — the
// inspection layer operates on protocol-level messages, not raw SSE.
//
// Per-event size is capped by MaxBufferedBodyBytes; an oversized event
// trips [ErrBodyTooLarge]. Stream duration is bounded by the request
// context deadline.
//
// responseID is the id of the request that opened a POST stream; result
// records whether its response was relayed. GET streams pass an invalid id.
// Once the drain has started, a POST stream ends right after its response is
// relayed instead of waiting for the upstream to close it, as MCP asks of a
// server once the response has been sent.
func (p *Proxy) relaySSEStream(
	ctx context.Context,
	w http.ResponseWriter,
	userReq *http.Request,
	remoteReq *http.Request,
	upstreamResp *http.Response,
	responseID jsonrpc.ID,
	result *sseRelay,
	userRPC *jsonrpc.Request,
	initializeReq *InitializeRequest,
	toolsCallReq *ToolsCallRequest,
	toolsListReq *ToolsListRequest,
	resourcesReadReq *ResourcesReadRequest,
	resourcesListReq *ResourcesListRequest,
	label cacheLabel,
) error {
	applyResponseHeaders(w, upstreamResp, p.WWWAuthenticate)
	w.WriteHeader(upstreamResp.StatusCode)

	if upstreamResp.Body == nil {
		return nil
	}

	flusher, _ := w.(http.Flusher)
	if flusher != nil {
		// Flush headers immediately so the client can start parsing the SSE
		// stream before any event body arrives.
		flusher.Flush()
	}

	// Extract the request ID of the originating typed request once, so we
	// can match it against response events to detect the terminal event.
	// At most one of the typed request views is non-nil for a given
	// inbound POST.
	var terminalID jsonrpc.ID
	var haveTerminalID bool
	switch {
	case initializeReq != nil && len(initializeReq.UserRequest.JSONRPCMessages) == 1:
		if rpcReq, ok := initializeReq.UserRequest.JSONRPCMessages[0].(*jsonrpc.Request); ok {
			terminalID = rpcReq.ID
			haveTerminalID = true
		}
	case toolsCallReq != nil && len(toolsCallReq.UserRequest.JSONRPCMessages) == 1:
		if rpcReq, ok := toolsCallReq.UserRequest.JSONRPCMessages[0].(*jsonrpc.Request); ok {
			terminalID = rpcReq.ID
			haveTerminalID = true
		}
	case toolsListReq != nil && len(toolsListReq.UserRequest.JSONRPCMessages) == 1:
		if rpcReq, ok := toolsListReq.UserRequest.JSONRPCMessages[0].(*jsonrpc.Request); ok {
			terminalID = rpcReq.ID
			haveTerminalID = true
		}
	case resourcesReadReq != nil && len(resourcesReadReq.UserRequest.JSONRPCMessages) == 1:
		if rpcReq, ok := resourcesReadReq.UserRequest.JSONRPCMessages[0].(*jsonrpc.Request); ok {
			terminalID = rpcReq.ID
			haveTerminalID = true
		}
	case resourcesListReq != nil && len(resourcesListReq.UserRequest.JSONRPCMessages) == 1:
		if rpcReq, ok := resourcesListReq.UserRequest.JSONRPCMessages[0].(*jsonrpc.Request); ok {
			terminalID = rpcReq.ID
			haveTerminalID = true
		}
	}

	parseErr := forEachSSEEvent(upstreamResp.Body, p.MaxBufferedBodyBytes, func(rawEvent []byte, data []byte, nonData []byte) error {
		if sseEventHasID(nonData) {
			result.resumable = true
		}

		// 1. Try to decode the event's payload as a JSON-RPC message.
		//    Events whose data is empty or doesn't decode (comments,
		//    keepalives, non-JSON data) skip interception entirely and
		//    are relayed verbatim.
		var msg jsonrpc.Message
		if len(data) > 0 {
			if decoded, err := jsonrpc.DecodeMessage(data); err == nil {
				msg = decoded
			}
		}

		// Undecodable data events on a successful strict tools/list stream
		// are dropped rather than relayed: one of them may be the terminal
		// response, and relaying it verbatim would hand the client unfiltered
		// inventory the selection interceptors never saw. Only 2xx responses
		// can carry that inventory — non-2xx bodies are auth challenges and
		// upstream errors, relayed intact. Comments and keepalives carry no
		// data and still relay below.
		if msg == nil && len(data) > 0 && p.StrictToolSelection && toolsListReq != nil &&
			upstreamResp.StatusCode >= 200 && upstreamResp.StatusCode < 300 {
			p.Logger.WarnContext(ctx, "dropping undecodable SSE event on tools/list under strict tool selection",
				attr.SlogComponent("remotemcp.proxy"))
			return nil
		}

		// 2. If we have a parseable JSON-RPC message, run interceptors
		//    BEFORE relaying to the client. Interceptors that return an
		//    error reject the message — its bytes are not written to the
		//    client and the proxy substitutes a spec-aligned JSON-RPC
		//    error event in its place (see substituteRejectedSSEEvent).
		//    A successful typed interceptor may also mutate the payload
		//    via SetX setters; we materialize the swap below.
		var (
			rejectionErr       error
			remoteMsg          *RemoteMessage
			interceptorMutated bool
		)
		if msg != nil {
			remoteMsg = &RemoteMessage{
				UserHTTPRequest:    userReq,
				RemoteHTTPRequest:  remoteReq,
				RemoteHTTPResponse: upstreamResp,
				Message:            msg,
				dirty:              false,
				recovered:          false,
			}

			if err := p.runRemoteMessageInterceptors(ctx, remoteMsg); err != nil {
				rejectionErr = err
			}

			// Typed dispatch on terminal response events. Same rejection
			// semantics as the generic chain — a typed rejection
			// substitutes the same way. At most one of the typed
			// dispatchers fires per event because at most one of the
			// typed request views is non-nil.
			if rejectionErr == nil && haveTerminalID {
				if resp, ok := msg.(*jsonrpc.Response); ok && jsonrpcIDsEqual(resp.ID, terminalID) {
					switch {
					case initializeReq != nil:
						// ctx still carries the span opened for the inbound
						// POST, so the version lands on the same span as the
						// buffered path rather than on a stream-local one.
						recordNegotiatedProtocolVersion(trace.SpanFromContext(ctx), remoteMsg)
					case toolsCallReq != nil:
						if typedResp, typedOK := toolsCallResponseFromRemoteMessage(toolsCallReq, remoteMsg); typedOK {
							if err := p.runToolsCallResponseInterceptors(ctx, typedResp); err != nil {
								rejectionErr = err
							}
						}
					case toolsListReq != nil:
						if typedResp, typedOK := toolsListResponseFromRemoteMessage(toolsListReq, remoteMsg); typedOK {
							if err := p.runToolsListResponseInterceptors(ctx, typedResp); err != nil {
								rejectionErr = err
							}
						} else if p.StrictToolSelection {
							// The terminal event failed to decode as a list
							// result or error: substituting a correlated
							// JSON-RPC error beats relaying inventory the
							// selection interceptor never saw.
							rejectionErr = &RejectError{
								Code:    RejectCodeInternalError,
								Message: "remote MCP server returned an unreadable tools/list response",
								Data:    nil,
							}
						}
					case resourcesReadReq != nil:
						if typedResp, typedOK := resourcesReadResponseFromRemoteMessage(resourcesReadReq, remoteMsg); typedOK {
							if err := p.runResourcesReadResponseInterceptors(ctx, typedResp); err != nil {
								rejectionErr = err
							}
						}
					case resourcesListReq != nil:
						if typedResp, typedOK := resourcesListResponseFromRemoteMessage(resourcesListReq, remoteMsg); typedOK {
							if err := p.runResourcesListResponseInterceptors(ctx, typedResp); err != nil {
								rejectionErr = err
							}
						}
					}
				}
			}

			// Label every response event, not only the terminal one: a request
			// is owed one response, and neither undecodable requests nor GET
			// streams have a terminal id to match. Rejection wins.
			if rejectionErr == nil {
				rejectionErr = p.runResponseEditors(ctx, userRPC, remoteMsg)
			}
			if rejectionErr == nil {
				interceptorMutated = remoteMsg.dirty
				if err := applyCacheLabel(remoteMsg, label); err != nil {
					rejectionErr = err
				}
			}
		}

		// 3. If the message was rejected, write a substitute event in its
		//    place so the user's MCP runtime can correlate (response/
		//    server-request shapes) or surface the rejection (notification
		//    shapes) rather than silently missing the message. Any prior
		//    mutation in the chain is discarded — rejection wins.
		if rejectionErr != nil {
			rejectErr := RejectErrorFromCause(rejectionErr)
			substitute, buildErr := substituteRejectedSSEEvent(msg, rejectErr)
			if buildErr != nil {
				p.Logger.WarnContext(ctx, "failed to build substitute SSE event for rejected message; dropping silently",
					attr.SlogError(buildErr),
					attr.SlogComponent("remotemcp.proxy"))
				return nil
			}
			p.Logger.InfoContext(ctx, "interceptor rejected SSE event; substituting JSON-RPC error event",
				attr.SlogError(rejectionErr),
				attr.SlogComponent("remotemcp.proxy"))
			if _, writeErr := w.Write(substitute); writeErr != nil {
				return fmt.Errorf("write substitute sse event: %w", &appWriteError{err: writeErr})
			}
			result.bytes += int64(len(substitute))
			if isResponseTo(msg, responseID) {
				result.markResponseRelayed(p.Drain, upstreamResp.Body)
			}
			observeRejection(ctx)
			if flusher != nil {
				flusher.Flush()
			}
			result.waitingSince = time.Now()
			return nil
		}

		// 4. Otherwise relay to the client. If a typed setter mutated
		//    the message, re-emit the event with the mutated payload
		//    spliced into the original non-data fields (event:, id:,
		//    retry:, comments). Otherwise relay the raw event bytes
		//    verbatim. Flush in both cases so the next event reaches
		//    the client as soon as it's read.
		emit := rawEvent
		if remoteMsg != nil {
			if mutated, ok, err := remoteMsg.materializedBytes(); err != nil {
				return fmt.Errorf("encode mutated sse event: %w", err)
			} else if ok {
				emit = formatSSEEventWithData(nonData, mutated)
				p.logWithIdentity(ctx, mutatedRelayLogLevel(interceptorMutated), "relaying mutated SSE event to client",
					attr.SlogComponent("remotemcp.proxy"))
			}
		}
		if _, writeErr := w.Write(emit); writeErr != nil {
			return fmt.Errorf("stream sse event: %w", &appWriteError{err: writeErr})
		}
		result.bytes += int64(len(emit))
		replied := isResponseTo(msg, responseID)
		if replied {
			result.markResponseRelayed(p.Drain, upstreamResp.Body)
		}
		// Recorded as the reply reaches the client, not when the stream ends.
		if observeReply(ctx, msg, responseID, result.method, replied && p.wantsServed(upstreamResp.StatusCode)) && !result.served {
			result.served = true
			p.runRequestServedInterceptors(ctx)
		}
		if flusher != nil {
			flusher.Flush()
		}
		result.waitingSince = time.Now()

		return nil
	})

	if parseErr != nil {
		return parseErr
	}
	return nil
}

// writeStreamFailure answers a request whose SSE response stream failed
// before its response was relayed, with a JSON-RPC internal error carrying
// message. A notification is owed no response. Write failures are logged at
// debug level: the client is usually gone by then.
func (p *Proxy) writeStreamFailure(ctx context.Context, w http.ResponseWriter, id jsonrpc.ID, message string) int64 {
	if !id.IsValid() {
		return 0
	}
	payload, err := marshalErrorResponse(id, withConnectionReference(ctx, &RejectError{Code: RejectCodeInternalError, Message: message, Data: nil}))
	if err == nil {
		var n int64
		n, err = writeSSEBytes(w, formatSSEDataEvent(payload))
		if err == nil {
			return n
		}
	}
	p.Logger.DebugContext(ctx, "write failure to remote mcp response stream",
		attr.SlogComponent("remotemcp.proxy"), attr.SlogError(err))
	return 0
}

// writeListenCompletion ends a subscriptions/listen stream with its
// completion result.
func (p *Proxy) writeListenCompletion(w http.ResponseWriter, id jsonrpc.ID) (int64, error) {
	event, err := listenCompletionEvent(id)
	if err != nil {
		return 0, err
	}
	return writeSSEBytes(w, event)
}

// streamEndReason classifies how a relayed SSE stream ended. A stream that
// reached a clean EOF ended on its own even if the drain, the maximum age or
// the idle bound fired as it did: each ends a stream by cancelling its read,
// which fails rather than returning EOF.
func streamEndReason(r *http.Request, body io.ReadCloser, streamErr error) StreamEndReason {
	switch {
	case streamErr == nil:
		return StreamEndUpstreamClosed
	case streamDrained(body):
		return StreamEndShutdown
	case streamRotated(body):
		return StreamEndMaxAge
	case streamIdledOut(body):
		return StreamEndIdleTimeout
	case r.Context().Err() != nil:
		return StreamEndRequestCanceled
	default:
		return StreamEndError
	}
}

// sseRelay records a relayed SSE stream. Only the relaying goroutine writes
// bytes and resumable; responseRelayed is also read by drain callbacks.
type sseRelay struct {
	// bytes is the number of bytes written to the client.
	bytes int64

	// responseRelayed reports whether the response to the request that opened
	// the stream was written to the client.
	responseRelayed atomic.Bool

	// resumable reports whether any upstream event carried an SSE id.
	resumable bool

	// method is the JSON-RPC method of the request that opened the stream.
	method string

	// served reports that the served interceptors ran for the response relayed to that request.
	served bool

	// age is the stream's maximum age.
	age streamAge

	// waitingSince is when the relay last went back to waiting on the upstream after writing to the app.
	waitingSince time.Time
}

// waitedOnUpstream reports that, at now, the relay had been waiting on the upstream for the idle bound.
func (r *sseRelay) waitedOnUpstream(now time.Time, idle time.Duration) bool {
	if r.waitingSince.IsZero() {
		return true
	}
	return now.Sub(r.waitingSince) >= idle-min(idle/10, 100*time.Millisecond)
}

// markResponseRelayed records that the response was written to the client
// and, once the drain has started or the stream has passed its maximum age,
// ends the upstream stream: the request is complete, so there is nothing
// left to wait for.
func (r *sseRelay) markResponseRelayed(drain *shutdowndrain.Drain, body io.ReadCloser) {
	r.responseRelayed.Store(true)
	if drain.Started() {
		drainStream(body)
		return
	}
	if r.age.reached(time.Now()) {
		rotateStream(body)
	}
}

// isResponseTo reports whether msg is the JSON-RPC response, result or error,
// to the request identified by id.
func isResponseTo(msg jsonrpc.Message, id jsonrpc.ID) bool {
	resp, ok := msg.(*jsonrpc.Response)
	return ok && id.IsValid() && jsonrpcIDsEqual(resp.ID, id)
}

// requestSpanAttributes returns the attribute set applied to every span the proxy
// emits for an inbound request. Both correlation ids are optional on Proxy and
// are omitted when empty rather than emitted as empty-string labels, as is the
// protocol version when the request does not name one.
func (p *Proxy) requestSpanAttributes(r *http.Request, method string) []attribute.KeyValue {
	attrs := []attribute.KeyValue{
		attr.HTTPRequestMethod(method),
		attr.RemoteMCPServerURL(p.RemoteURL),
	}
	attrs = appendNegotiatedProtocolVersion(attrs, r)
	return p.Identity.AppendAttributes(attrs)
}

func (p *Proxy) logWithIdentity(ctx context.Context, level slog.Level, msg string, attrs ...slog.Attr) {
	attrs = append(attrs, p.Identity.SlogAttrs()...)
	p.Logger.LogAttrs(ctx, level, msg, attrs...)
}

// mutatedRelayLogLevel logs interceptor mutations at info and a message
// changed only by the cache label, which changes every labelled result, at
// debug.
func mutatedRelayLogLevel(interceptorMutated bool) slog.Level {
	if interceptorMutated {
		return slog.LevelInfo
	}
	return slog.LevelDebug
}

// interceptorRejectionLogLevel logs a rejection that blames the caller's
// message at warn and every other rejection at error. A caller that keeps
// sending a malformed request or naming a tool the server does not have is
// not a fault in the proxy, so it must not raise the error rate that alerts
// watch.
func interceptorRejectionLogLevel(err error) slog.Level {
	reject, ok := errors.AsType[*RejectError](err)
	if !ok {
		return slog.LevelError
	}

	switch reject.Code {
	case RejectCodeParseError,
		RejectCodeInvalidRequest,
		RejectCodeMethodNotFound,
		RejectCodeInvalidParams,
		RejectCodeHeaderMismatch:
		return slog.LevelWarn
	default:
		return slog.LevelError
	}
}

// wrapInterceptorRejection logs the rejection at the level
// [interceptorRejectionLogLevel] picks and returns an error that wraps the
// interceptor's err with [fmt.Errorf]. The wrap
// deliberately uses fmt.Errorf rather than oops.E so a typed inner error
// (e.g. a [*RejectError] or an [*oops.ShareableError] with a domain code
// like CodeForbidden) is the first match when [RejectErrorFromCause] walks
// the error chain — wrapping with oops.E would prepend an outer
// *oops.ShareableError with CodeUnexpected, masking the interceptor's
// intended JSON-RPC code.
//
// Span error attribution lives at the call site so the spancheck linter can
// statically verify each rejection path marks its span.
func (p *Proxy) wrapInterceptorRejection(ctx context.Context, kind string, name string, err error) error {
	p.Logger.LogAttrs(ctx, interceptorRejectionLogLevel(err), "remote mcp proxy interceptor rejected",
		attr.SlogComponent("remotemcp.proxy"),
		attr.SlogRemoteMCPProxyInterceptor(name),
		attr.SlogError(err))
	return fmt.Errorf("%s interceptor %s rejected: %w", kind, name, err)
}

// runRemoteMessageInterceptors invokes each configured
// RemoteMessageInterceptor in order, returning the first wrapped rejection
// error or nil if all interceptors accept the message.
func (p *Proxy) runRemoteMessageInterceptors(ctx context.Context, msg *RemoteMessage) error {
	for _, interceptor := range p.RemoteMessageInterceptors {
		iterCtx, span := p.Tracer.Start(ctx, "remotemcp.proxy.RemoteMessageInterceptor",
			trace.WithAttributes(attr.RemoteMCPProxyInterceptor(interceptor.Name())))
		if err := interceptor.InterceptRemoteMessage(iterCtx, msg); err != nil {
			span.SetStatus(codes.Error, err.Error())
			span.RecordError(err, trace.WithStackTrace(true))
			span.End()
			return p.wrapInterceptorRejection(iterCtx, "remote message", interceptor.Name(), err)
		}
		span.End()
	}
	return nil
}

// runInitializeRequestInterceptors invokes each configured
// InitializeRequestInterceptor in order, returning the first wrapped
// rejection error or nil if all interceptors accept the request.
func (p *Proxy) runInitializeRequestInterceptors(ctx context.Context, init *InitializeRequest) error {
	for _, interceptor := range p.InitializeRequestInterceptors {
		iterCtx, span := p.Tracer.Start(ctx, "remotemcp.proxy.InitializeRequestInterceptor",
			trace.WithAttributes(attr.RemoteMCPProxyInterceptor(interceptor.Name())))
		if err := interceptor.InterceptInitializeRequest(iterCtx, init); err != nil {
			span.SetStatus(codes.Error, err.Error())
			span.RecordError(err, trace.WithStackTrace(true))
			span.End()
			return p.wrapInterceptorRejection(iterCtx, "initialize request", interceptor.Name(), err)
		}
		span.End()
	}
	return nil
}

// runToolsCallPreForwardInterceptors invokes method-level preflight in order.
func (p *Proxy) runToolsCallPreForwardInterceptors(ctx context.Context, call *ToolsCallRequest) error {
	return p.runToolsCallRequestInterceptorChain(ctx, call, p.ToolsCallPreForwardInterceptors)
}

// runToolsCallRequestInterceptors invokes each configured downstream typed
// interceptor in order.
func (p *Proxy) runToolsCallRequestInterceptors(ctx context.Context, call *ToolsCallRequest) error {
	return p.runToolsCallRequestInterceptorChain(ctx, call, p.ToolsCallRequestInterceptors)
}

func (p *Proxy) runToolsCallRequestInterceptorChain(ctx context.Context, call *ToolsCallRequest, interceptors []ToolsCallRequestInterceptor) error {
	for _, interceptor := range interceptors {
		iterCtx, span := p.Tracer.Start(ctx, "remotemcp.proxy.ToolsCallRequestInterceptor",
			trace.WithAttributes(attr.RemoteMCPProxyInterceptor(interceptor.Name())))
		if err := interceptor.InterceptToolsCallRequest(iterCtx, call); err != nil {
			span.SetStatus(codes.Error, err.Error())
			span.RecordError(err, trace.WithStackTrace(true))
			span.End()
			p.runToolsCallRefusalInterceptors(ctx, err)
			return p.wrapInterceptorRejection(iterCtx, "tools/call request", interceptor.Name(), err)
		}
		span.End()
	}
	return nil
}

// runToolsCallResponseInterceptors invokes each configured
// ToolsCallResponseInterceptor in order, returning the first wrapped
// rejection error or nil if all interceptors accept the response.
func (p *Proxy) runToolsCallResponseInterceptors(ctx context.Context, call *ToolsCallResponse) error {
	call.Request.responded = true
	for _, interceptor := range p.ToolsCallResponseInterceptors {
		iterCtx, span := p.Tracer.Start(ctx, "remotemcp.proxy.ToolsCallResponseInterceptor",
			trace.WithAttributes(attr.RemoteMCPProxyInterceptor(interceptor.Name())))
		if err := interceptor.InterceptToolsCallResponse(iterCtx, call); err != nil {
			span.SetStatus(codes.Error, err.Error())
			span.RecordError(err, trace.WithStackTrace(true))
			span.End()
			call.Request.refused = true
			p.runToolsCallRefusalInterceptors(ctx, err)
			return p.wrapInterceptorRejection(iterCtx, "tools/call response", interceptor.Name(), err)
		}
		span.End()
	}
	return nil
}

// runToolsCallRefusalInterceptors invokes each configured
// ToolsCallRefusalInterceptor in order. They observe only.
func (p *Proxy) runToolsCallRefusalInterceptors(ctx context.Context, refusal error) {
	for _, interceptor := range p.ToolsCallRefusalInterceptors {
		iterCtx, span := p.Tracer.Start(ctx, "remotemcp.proxy.ToolsCallRefusalInterceptor",
			trace.WithAttributes(attr.RemoteMCPProxyInterceptor(interceptor.Name())))
		interceptor.InterceptToolsCallRefusal(iterCtx, refusal)
		span.End()
	}
}

// runToolsCallFailureInterceptors invokes each configured
// ToolsCallFailureInterceptor in order. They observe only, so there is
// nothing to return.
func (p *Proxy) runToolsCallFailureInterceptors(ctx context.Context, failure *ToolsCallFailure) {
	for _, interceptor := range p.ToolsCallFailureInterceptors {
		iterCtx, span := p.Tracer.Start(ctx, "remotemcp.proxy.ToolsCallFailureInterceptor",
			trace.WithAttributes(attr.RemoteMCPProxyInterceptor(interceptor.Name())))
		interceptor.InterceptToolsCallFailure(iterCtx, failure)
		span.End()
	}
}

// runRequestFailureInterceptors invokes each configured
// RequestFailureInterceptor in order. They observe only.
func (p *Proxy) runRequestFailureInterceptors(ctx context.Context, failure *RequestFailure) {
	for _, interceptor := range p.RequestFailureInterceptors {
		iterCtx, span := p.Tracer.Start(ctx, "remotemcp.proxy.RequestFailureInterceptor",
			trace.WithAttributes(attr.RemoteMCPProxyInterceptor(interceptor.Name())))
		interceptor.InterceptRequestFailure(iterCtx, failure)
		span.End()
	}
}

// wantsServed reports whether an upstream answer with status could be recorded as served.
func (p *Proxy) wantsServed(status int) bool {
	return len(p.RequestServedInterceptors) > 0 && status >= 200 && status < 300
}

// runRequestServedInterceptors invokes each configured
// RequestServedInterceptor in order, unless the caller went away first. It runs
// once per served request, so it opens no span.
func (p *Proxy) runRequestServedInterceptors(ctx context.Context) {
	if ctx.Err() != nil {
		return
	}
	for _, interceptor := range p.RequestServedInterceptors {
		interceptor.InterceptRequestServed(ctx)
	}
}

// runToolsListRequestInterceptors invokes each configured
// ToolsListRequestInterceptor in order, returning the first wrapped
// rejection error or nil if all interceptors accept the request.
func (p *Proxy) runToolsListRequestInterceptors(ctx context.Context, list *ToolsListRequest) error {
	for _, interceptor := range p.ToolsListRequestInterceptors {
		iterCtx, span := p.Tracer.Start(ctx, "remotemcp.proxy.ToolsListRequestInterceptor",
			trace.WithAttributes(attr.RemoteMCPProxyInterceptor(interceptor.Name())))
		if err := interceptor.InterceptToolsListRequest(iterCtx, list); err != nil {
			span.SetStatus(codes.Error, err.Error())
			span.RecordError(err, trace.WithStackTrace(true))
			span.End()
			return p.wrapInterceptorRejection(iterCtx, "tools/list request", interceptor.Name(), err)
		}
		span.End()
	}
	return nil
}

// runToolsListResponseInterceptors invokes each configured
// ToolsListResponseInterceptor in order, returning the first wrapped
// rejection error or nil if all interceptors accept the response.
func (p *Proxy) runToolsListResponseInterceptors(ctx context.Context, list *ToolsListResponse) error {
	for _, interceptor := range p.ToolsListResponseInterceptors {
		iterCtx, span := p.Tracer.Start(ctx, "remotemcp.proxy.ToolsListResponseInterceptor",
			trace.WithAttributes(attr.RemoteMCPProxyInterceptor(interceptor.Name())))
		if err := interceptor.InterceptToolsListResponse(iterCtx, list); err != nil {
			span.SetStatus(codes.Error, err.Error())
			span.RecordError(err, trace.WithStackTrace(true))
			span.End()
			return p.wrapInterceptorRejection(iterCtx, "tools/list response", interceptor.Name(), err)
		}
		span.End()
	}
	return nil
}

// runResourcesReadRequestInterceptors invokes each configured
// ResourcesReadRequestInterceptor in order, returning the first wrapped
// rejection error or nil if all interceptors accept the request.
func (p *Proxy) runResourcesReadRequestInterceptors(ctx context.Context, read *ResourcesReadRequest) error {
	for _, interceptor := range p.ResourcesReadRequestInterceptors {
		iterCtx, span := p.Tracer.Start(ctx, "remotemcp.proxy.ResourcesReadRequestInterceptor",
			trace.WithAttributes(attr.RemoteMCPProxyInterceptor(interceptor.Name())))
		if err := interceptor.InterceptResourcesReadRequest(iterCtx, read); err != nil {
			span.SetStatus(codes.Error, err.Error())
			span.RecordError(err, trace.WithStackTrace(true))
			span.End()
			return p.wrapInterceptorRejection(iterCtx, "resources/read request", interceptor.Name(), err)
		}
		span.End()
	}
	return nil
}

// runResourcesReadResponseInterceptors invokes each configured
// ResourcesReadResponseInterceptor in order, returning the first wrapped
// rejection error or nil if all interceptors accept the response.
func (p *Proxy) runResourcesReadResponseInterceptors(ctx context.Context, read *ResourcesReadResponse) error {
	for _, interceptor := range p.ResourcesReadResponseInterceptors {
		iterCtx, span := p.Tracer.Start(ctx, "remotemcp.proxy.ResourcesReadResponseInterceptor",
			trace.WithAttributes(attr.RemoteMCPProxyInterceptor(interceptor.Name())))
		if err := interceptor.InterceptResourcesReadResponse(iterCtx, read); err != nil {
			span.SetStatus(codes.Error, err.Error())
			span.RecordError(err, trace.WithStackTrace(true))
			span.End()
			return p.wrapInterceptorRejection(iterCtx, "resources/read response", interceptor.Name(), err)
		}
		span.End()
	}
	return nil
}

// runResourcesListRequestInterceptors invokes each configured
// ResourcesListRequestInterceptor in order, returning the first wrapped
// rejection error or nil if all interceptors accept the request.
func (p *Proxy) runResourcesListRequestInterceptors(ctx context.Context, list *ResourcesListRequest) error {
	for _, interceptor := range p.ResourcesListRequestInterceptors {
		iterCtx, span := p.Tracer.Start(ctx, "remotemcp.proxy.ResourcesListRequestInterceptor",
			trace.WithAttributes(attr.RemoteMCPProxyInterceptor(interceptor.Name())))
		if err := interceptor.InterceptResourcesListRequest(iterCtx, list); err != nil {
			span.SetStatus(codes.Error, err.Error())
			span.RecordError(err, trace.WithStackTrace(true))
			span.End()
			return p.wrapInterceptorRejection(iterCtx, "resources/list request", interceptor.Name(), err)
		}
		span.End()
	}
	return nil
}

// runResourcesListResponseInterceptors invokes each configured
// ResourcesListResponseInterceptor in order, returning the first wrapped
// rejection error or nil if all interceptors accept the response.
func (p *Proxy) runResourcesListResponseInterceptors(ctx context.Context, list *ResourcesListResponse) error {
	for _, interceptor := range p.ResourcesListResponseInterceptors {
		iterCtx, span := p.Tracer.Start(ctx, "remotemcp.proxy.ResourcesListResponseInterceptor",
			trace.WithAttributes(attr.RemoteMCPProxyInterceptor(interceptor.Name())))
		if err := interceptor.InterceptResourcesListResponse(iterCtx, list); err != nil {
			span.SetStatus(codes.Error, err.Error())
			span.RecordError(err, trace.WithStackTrace(true))
			span.End()
			return p.wrapInterceptorRejection(iterCtx, "resources/list response", interceptor.Name(), err)
		}
		span.End()
	}
	return nil
}

// runUserRequestInterceptors invokes each configured UserRequestInterceptor
// in order, returning the first wrapped rejection error or nil if all
// interceptors accept the request. Each invocation gets its own span so
// per-interceptor timing and the rejecting interceptor's name are visible
// in traces.
func (p *Proxy) runUserRequestInterceptors(ctx context.Context, req *UserRequest, interceptors []UserRequestInterceptor) error {
	for _, interceptor := range interceptors {
		iterCtx, span := p.Tracer.Start(ctx, "remotemcp.proxy.UserRequestInterceptor",
			trace.WithAttributes(attr.RemoteMCPProxyInterceptor(interceptor.Name())))
		if err := interceptor.InterceptUserRequest(iterCtx, req); err != nil {
			span.SetStatus(codes.Error, err.Error())
			span.RecordError(err, trace.WithStackTrace(true))
			span.End()
			return p.wrapInterceptorRejection(iterCtx, "user request", interceptor.Name(), err)
		}
		span.End()
	}
	return nil
}

// writeRejection writes a spec-aligned JSON-RPC error envelope to w in
// response to an interceptor rejection on the JSON path. id is the
// originating user request's id and is used as the correlation id on the
// envelope; an invalid id (notification rejection) leads to omitting the
// "id" field and using HTTP 400 per MCP § Streamable HTTP transport.
// Otherwise the envelope is written with HTTP 200 — the JSON-RPC error is
// the response.
//
// Always marks the span as failed with the original cause: a successful
// rejection write is still a non-success outcome from the user's
// perspective, and span status drives error rates in dashboards. Returns
// the number of bytes written so the caller's metrics defer captures it.
//
// Upstream response headers are deliberately NOT relayed alongside the
// rejection envelope. Substitution replaces upstream's body with our own,
// so we serve our own Content-Type and skip propagating upstream's
// metadata (headers may carry tracing IDs, custom fields, or — in failure
// modes — sensitive material).
//
// Never returns an error: a write failure here means the client connection
// is already broken, so we log and move on; returning an error would
// cause [oops.ErrHandle] to attempt a second WriteHeader on top of the
// one this helper already issued.
func (p *Proxy) writeRejection(ctx context.Context, w http.ResponseWriter, span trace.Span, id jsonrpc.ID, cause error) int64 {
	statusCode := http.StatusOK
	if !id.IsValid() {
		// Per MCP § Streamable HTTP: rejected notifications get HTTP 4xx.
		statusCode = http.StatusBadRequest
	}
	return p.writeRejectionStatus(ctx, w, span, id, cause, statusCode)
}

// writeRejectionStatus is [Proxy.writeRejection] with the HTTP status given.
func (p *Proxy) writeRejectionStatus(ctx context.Context, w http.ResponseWriter, span trace.Span, id jsonrpc.ID, cause error, statusCode int) int64 {
	observeRejection(ctx)
	if toolResult, ok := errors.AsType[*ToolResultError](cause); ok && id.IsValid() {
		return p.writeToolResultError(ctx, w, id, toolResult)
	}
	rejectErr := withConnectionReference(ctx, RejectErrorFromCause(cause))
	payload, err := marshalErrorResponse(id, rejectErr)
	if err != nil {
		p.Logger.WarnContext(ctx, "failed to marshal jsonrpc rejection envelope; client will see no body",
			attr.SlogError(err),
			attr.SlogComponent("remotemcp.proxy"))
		span.SetStatus(codes.Error, cause.Error())
		span.RecordError(cause, trace.WithStackTrace(true))
		return 0
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(statusCode)
	n, writeErr := w.Write(payload)
	if writeErr != nil {
		p.Logger.WarnContext(ctx, "failed to write jsonrpc rejection envelope to client",
			attr.SlogError(writeErr),
			attr.SlogComponent("remotemcp.proxy"))
	}
	span.SetStatus(codes.Error, cause.Error())
	span.RecordError(cause, trace.WithStackTrace(true))
	return int64(n)
}

// writeToolResultError answers a tools/call with a result marked isError. The
// call did not fail at the protocol level, so the request span stays
// unmarked. The interceptor's own span still records the error.
func (p *Proxy) writeToolResultError(ctx context.Context, w http.ResponseWriter, id jsonrpc.ID, result *ToolResultError) int64 {
	payload, err := marshalToolResultError(id, contextvalues.AppendConnectionReference(ctx, result.Message))
	if err != nil {
		p.Logger.WarnContext(ctx, "failed to marshal tool error result; client will see no body",
			attr.SlogError(err),
			attr.SlogComponent("remotemcp.proxy"))
		return 0
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	n, writeErr := w.Write(payload)
	if writeErr != nil {
		p.Logger.WarnContext(ctx, "failed to write tool error result to client",
			attr.SlogError(writeErr),
			attr.SlogComponent("remotemcp.proxy"))
	}
	return int64(n)
}

// dispatchInterceptorError routes an interceptor error to the right handler.
// A [*MutationError] anywhere in the error chain indicates the setter ran
// into an internal anomaly (typically a marshal failure on a spec-defined
// type) rather than a deliberate policy rejection — the proxy surfaces it
// as an HTTP 5xx via [oops.E] with [oops.CodeUnexpected] so well-behaved
// clients see a server-error signal rather than a JSON-RPC InternalError
// envelope, matching the treatment of failures in [UserRequest.refreshBody]
// and [RemoteMessage.materializedBytes]. Any other error is treated as a
// normal rejection and routed through [Proxy.writeRejection], with the
// byte count stored through responseBytes for metric attribution.
//
// Returns a non-nil error only when the proxy method should propagate
// (5xx path); rejection writes always return nil because the response has
// already been committed to the wire.
func (p *Proxy) dispatchInterceptorError(
	ctx context.Context,
	w http.ResponseWriter,
	span trace.Span,
	id jsonrpc.ID,
	err error,
	responseBytes *int64,
) error {
	if _, ok := errors.AsType[*MutationError](err); ok {
		return oops.E(oops.CodeUnexpected, err, "proxy interceptor mutation failure").LogError(ctx, p.Logger)
	}
	if refusal, ok := errors.AsType[*UpstreamListingRefusalError](err); ok {
		return p.answerUpstreamListingRefusal(ctx, w, span, id, refusal, responseBytes)
	}
	*responseBytes = p.writeRejection(ctx, w, span, id, err)
	return nil
}

// answerUpstreamListingRefusal answers the way the POST path answers the same
// failure on a forwarded request: a [RejectError] as a JSON-RPC error, any other
// cause returned for the caller's error path, and an upstream refusal relayed
// with its status and challenge.
func (p *Proxy) answerUpstreamListingRefusal(
	ctx context.Context,
	w http.ResponseWriter,
	span trace.Span,
	id jsonrpc.ID,
	refusal *UpstreamListingRefusalError,
	responseBytes *int64,
) error {
	if refusal.Cause != nil {
		if answer, ok := errors.AsType[*UpstreamAnswerError](refusal.Cause); ok {
			if delay := answer.Header.Get("Retry-After"); p.KeepRateLimitStatus && delay != "" {
				w.Header().Set("Retry-After", delay)
			}
			*responseBytes = p.writeUpstreamAnswer(ctx, w, span, id, answer, listingAnswerStatus(answer.StatusCode, id))
			return nil
		}
		if rejection, ok := errors.AsType[*RejectError](refusal.Cause); ok {
			*responseBytes = p.writeRejection(ctx, w, span, id, rejection)
			return nil
		}
		return fmt.Errorf("upstream listing: %w", refusal.Cause)
	}

	written, err := writeResponse(w, refusal.Response, http.NoBody, p.WWWAuthenticate)
	*responseBytes = written
	if err != nil {
		return fmt.Errorf("relay upstream listing refusal: %w", err)
	}
	return nil
}

// maxNonJSONRPCEchoBytes bounds how much of a non-JSON-RPC upstream body is
// echoed back in the synthesized error's "data" field. Enough to show the
// upstream's actual response shape for debugging without relaying an
// unbounded payload into a JSON-RPC error envelope.
// maxRemoteMCPRedirects bounds redirect hops for hosted Remote MCP requests.
// It matches the limit net/http applies by default, which this proxy's own
// CheckRedirect would otherwise remove.
const maxRemoteMCPRedirects = 10

const maxNonJSONRPCEchoBytes = 2048

// nonJSONRPCUpstreamData builds the JSON-RPC error "data" payload for a
// synthesized rejection when the upstream answered a client request with a
// non-JSON-RPC body. It echoes the upstream status, content type, and a
// bounded snippet of the raw body — the same bytes the client would have
// received verbatim before this synthesis, so nothing new is exposed — so
// operators and clients can diagnose the non-conformant upstream.
func nonJSONRPCUpstreamData(resp *http.Response, body []byte) map[string]any {
	snippet := body
	truncated := false
	if len(snippet) > maxNonJSONRPCEchoBytes {
		snippet = snippet[:maxNonJSONRPCEchoBytes]
		truncated = true
	}

	data := map[string]any{
		"upstream_status": resp.StatusCode,
		"upstream_body":   string(snippet),
	}
	if ct := resp.Header.Get("Content-Type"); ct != "" {
		data["upstream_content_type"] = ct
	}
	if truncated {
		data["upstream_body_truncated"] = true
	}
	return data
}

// newUpstreamAnswerError is resp's answer that failed the request, with body's excerpt; cause is nil for a 429 or 5xx.
func newUpstreamAnswerError(resp *http.Response, body []byte, cause error) *UpstreamAnswerError {
	return &UpstreamAnswerError{StatusCode: resp.StatusCode, Header: resp.Header.Clone(), Data: nonJSONRPCUpstreamData(resp, body), Cause: cause}
}

// writeUpstreamAnswer answers the app with a JSON-RPC error carrying the row's reference, at status.
func (p *Proxy) writeUpstreamAnswer(ctx context.Context, w http.ResponseWriter, span trace.Span, id jsonrpc.ID, answer *UpstreamAnswerError, status int) int64 {
	w.Header().Set(constants.HeaderProxiedResponse, "1")
	if allow := answer.Header.Get("Allow"); allow != "" && status == http.StatusMethodNotAllowed {
		w.Header().Set("Allow", allow)
	}
	message := notMCPAnswerMessage
	if !errors.Is(answer, ErrNotMCPResponse) {
		message = fmt.Sprintf("The MCP server answered with HTTP %d.", answer.StatusCode)
	}
	return p.writeRejectionStatus(ctx, w, span, id, &RejectError{Code: RejectCodeInternalError, Message: message, Data: answer.Data}, status)
}

// listingAnswerStatus keeps a listing's 429 or 5xx; its 404 or 405 was about another request, so a call gets 200.
func listingAnswerStatus(status int, id jsonrpc.ID) int {
	switch {
	case status == http.StatusTooManyRequests || status >= http.StatusInternalServerError:
		return status
	case !id.IsValid():
		return http.StatusBadRequest
	default:
		return http.StatusOK
	}
}

// writeResponse relays status, headers, and body from the upstream response
// back to the user. body may differ from upstreamResp.Body (POST replaces it
// with a buffered reader after parsing JSON-RPC). Returns the number of bytes
// written to the client.
//
// No size cap is applied here: peak server memory during [io.Copy] is
// bounded by its internal buffer, and the body coming from a parsed POST
// flow was already capped during [readJSONRPCBody] (upstream response) or
// [UserRequest.ParseJSONRPCMessages] (inbound user request).
func writeResponse(w http.ResponseWriter, upstreamResp *http.Response, body io.Reader, wwwAuthenticate string) (int64, error) {
	applyResponseHeaders(w, upstreamResp, wwwAuthenticate)
	w.WriteHeader(upstreamResp.StatusCode)

	if body == nil {
		return 0, nil
	}

	n, err := io.Copy(w, body)
	if err != nil {
		return n, fmt.Errorf("relay response body: %w", err)
	}
	return n, nil
}
