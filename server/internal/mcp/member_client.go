// Shared outbound MCP client for member dispatch and consent verification.
package mcp

import (
	"bytes"
	"cmp"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/guardian"
	"github.com/speakeasy-api/gram/server/internal/mcp/httpheaders"
	"github.com/speakeasy-api/gram/server/internal/mcp/mcpversions"
	"github.com/speakeasy-api/gram/server/internal/mcp/tunnelrouting"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionattempts"
	"github.com/speakeasy-api/gram/server/internal/remotemcp"
	"github.com/speakeasy-api/gram/server/internal/remotemcp/proxy"
	"github.com/speakeasy-api/gram/server/internal/remotesessions"
	"github.com/speakeasy-api/gram/tunnel/wire"
)

// memberSessionCloseTimeout bounds best-effort legacy session cleanup after a call.
const memberSessionCloseTimeout = 5 * time.Second

// errMemberResponseTooLarge marks a member answer past MaxMemberResponseBytes.
var errMemberResponseTooLarge = errors.New("member response exceeds the meta MCP response cap")

// errMemberUnroutable marks a member the proxy could not build a route to, such
// as a tunnel with no live connection.
var errMemberUnroutable = errors.New("member is not reachable")

// memberAttempt is the routing and outcome of one operation over a member
// connection. A reused session gets a new one per call through the request
// context, so concurrent calls never share a proxy build or a failure.
type memberAttempt struct {
	build memberProxyBuilder
	// tunneled is a route through the tunnel gateway, the only one whose tunnel error header is the gateway's own.
	tunneled bool

	mu              sync.Mutex
	rejected        int
	lastTunnelError string
	lastStatus      int
	// lastForwarded marks a latest exchange whose answer a tunnel client sent, even one that failed after.
	lastForwarded bool
	// lastRetryAfter is the latest recorded exchange's Retry-After header.
	lastRetryAfter string
	// lastErr is the transport failure of the latest recorded exchange, if any.
	lastErr error
	// lastMethod is the JSON-RPC method of the latest recorded exchange.
	lastMethod string
	// lastCut marks a latest exchange the listing's own time ended, decided as it failed.
	lastCut bool
	// refused marks a tools/call the member itself answered with a JSON-RPC error.
	refused bool
	// refusedHeaders marks a refusal with HeaderMismatch: MCP 2026-07-28
	// requires the member to check mirrored headers before it runs the tool.
	refusedHeaders bool
	// relistFailed marks a re-listing of tools after the attempt's tools/call
	// that the SDK could not use: a transport failure, a status other than
	// 2xx, or a body that is neither JSON nor an event stream. The SDK may
	// have failed the connection over it while returning the call's refusal.
	relistFailed bool
	// sentCall marks a tools/call handed to the member's proxy. A call on a
	// session that had already failed never gets that far.
	sentCall bool
	// rejectedAnswer is what the latest 401 or 403 said and was sent with.
	rejectedAnswer memberRejection
}

type memberAttemptKey struct{}

func newMemberAttempt(build memberProxyBuilder, tunneled bool) *memberAttempt {
	return &memberAttempt{build: build, tunneled: tunneled, mu: sync.Mutex{}, rejected: 0, rejectedAnswer: memberRejection{challenges: nil, authorizationSent: false, configuredSent: false}, lastStatus: 0, lastTunnelError: "", lastForwarded: false, lastRetryAfter: "", lastErr: nil, lastMethod: "", lastCut: false, refused: false, refusedHeaders: false, relistFailed: false, sentCall: false}
}

func (a *memberAttempt) memberRefused() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.refused
}

// relistingFailed reports a re-listing after the attempt's tools/call that
// the SDK could not use.
func (a *memberAttempt) relistingFailed() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.relistFailed
}

// memberRefusedHeaders reports a tools/call the member refused with
// HeaderMismatch, which it answers before running the tool.
func (a *memberAttempt) memberRefusedHeaders() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.refusedHeaders
}

// memberRejection is the member's 401 or 403: its challenges, and which credential headers the
// final request carried. A response the proxy wrote itself leaves it empty.
type memberRejection struct {
	challenges        []string
	authorizationSent bool
	configuredSent    bool
}

// memberOutcome is what failure classification reads from an operation.
type memberOutcome interface {
	failure() error
	rejection() (int, bool)
	rejectedBy() memberRejection
	status() int
	tunnelError() string
	forwarded() bool
	retryAfter(now time.Time) time.Duration
	cutByListing() bool
	method() string
}

// memberRoundTripper runs every SDK request through the member's proxy builder,
// so routing, tunnel affinity, configured headers, RBAC and visibility all
// apply, and records any authentication rejection the member answered with.
// Its own attempt covers the handshake and exchanges on the connection's context.
type memberRoundTripper struct {
	*memberAttempt

	// deadline bounds the operation; a legacy DELETE or a cancellation notice after it still gets closeFloor.
	deadline   time.Time
	closeFloor time.Duration

	sessionMu sync.Mutex
	// initialSessionID is captured even when the SDK rejects the response headers or body.
	initialSessionID string

	// deleteAttempted prevents fallback cleanup from repeating an SDK DELETE.
	deleteAttempted bool
}

// closeBudget bounds a session DELETE or a cancellation notice: the usual close
// timeout while the probe has that much left, never less than the floor once it
// has not.
func (rt *memberRoundTripper) closeBudget() time.Duration {
	return min(memberSessionCloseTimeout, max(time.Until(rt.deadline), 0)+rt.closeFloor)
}

func (rt *memberRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	ctx := req.Context()
	if req.Method == http.MethodDelete {
		rt.sessionMu.Lock()
		if req.Header.Get(proxy.McpSessionIDHeader) == rt.initialSessionID {
			rt.deleteAttempted = true
		}
		rt.sessionMu.Unlock()
		// The SDK closes on its own detached context; the DELETE gets its own budget.
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(context.WithoutCancel(ctx), rt.closeBudget())
		defer cancel()
	}
	var requestBody []byte
	if req.Body != nil {
		var err error
		requestBody, err = io.ReadAll(req.Body)
		_ = req.Body.Close()
		if err != nil {
			return nil, fmt.Errorf("read member request: %w", err)
		}
	}
	var rpc struct {
		Method string `json:"method"`
	}
	_ = json.Unmarshal(requestBody, &rpc)
	if rpc.Method == mcpversions.MethodNotificationsCancelled {
		// The SDK notifies on its own detached context after the operation's
		// deadline, so a member that never answers would hold it past the budget.
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, rt.closeBudget())
		defer cancel()
	}
	attempt := rt.memberAttempt
	if perCall, ok := ctx.Value(memberAttemptKey{}).(*memberAttempt); ok {
		attempt = perCall
	}
	// The SDK falls back to initialize after any server/discover failure, and
	// cleanup and a cancellation notice must not overwrite the outcome of the call, so none is recorded.
	// Neither is a tools/list sent after the attempt's tools/call: the SDK
	// re-lists tools after a HeaderMismatch refusal, and the call is classified
	// by the member's answer to it, not by the listing's.
	attempt.mu.Lock()
	relisting := rpc.Method == "tools/list" && attempt.sentCall
	attempt.mu.Unlock()
	record := req.Method != http.MethodDelete && rpc.Method != "server/discover" && rpc.Method != mcpversions.MethodNotificationsCancelled && !relisting

	p, err := attempt.build(ctx)
	if err != nil {
		err = fmt.Errorf("%w: %w", errMemberUnroutable, err)
		// Never sent, so it names no request.
		attempt.recordFailure(record, "", false, listingCutOff(ctx, tokenEndpointAnswered(err)), 0, "", err)
		return nil, err
	}
	// Pin any cold tool-catalog refresh to the member's forwarding transport
	// before attaching this exchange's outcome hooks, so a detached refresh
	// cannot race with or overwrite the outer call's outcome state.
	remotemcp.PinCatalogListingTransport(p)
	if capture, ok := ctx.Value(memberToolResultKey{}).(*memberToolResult); ok {
		p.ToolsCallResponseInterceptors = append(p.ToolsCallResponseInterceptors, capture)
	}
	// The gateway retries a rate-limited member after its Retry-After, so it needs the 429.
	p.KeepRateLimitStatus = true
	if rpc.Method == "tools/call" {
		attempt.mu.Lock()
		attempt.sentCall = true
		attempt.mu.Unlock()
		// A retry is a new exchange: what the member answered an earlier one
		// says nothing about whether this one ran.
		if capture, ok := ctx.Value(memberToolResultKey{}).(*memberToolResult); ok {
			capture.reset()
		}
	}
	out, err := http.NewRequestWithContext(ctx, req.Method, "/", bytes.NewReader(requestBody))
	if err != nil {
		return nil, fmt.Errorf("build member request: %w", err)
	}
	out.Header = req.Header.Clone()
	if rpc.Method == "tools/call" {
		addApprovedParamHeaders(ctx, out.Header)
	}
	rec := newMemberResponseRecorder()
	// Capture the session before the body is buffered: a member can mint one
	// and then fail or hang the body, and the SDK never sees such an answer.
	mintedSession := ""
	tunnelError := ""
	answered := memberRejection{challenges: nil, authorizationSent: false, configuredSent: false}
	answeredStatus := 0
	forwarded := false
	interceptResponse := p.UpstreamResponseInterceptor
	p.UpstreamResponseInterceptor = func(ctx context.Context, resp *http.Response) error {
		// A synchronous verification refusal is the member's answer (including
		// WWW-Authenticate), but a successful listing is not a forwarded call.
		if rpc.Method == mcpversions.MethodToolsCall && resp.StatusCode == http.StatusOK &&
			resp.Request != nil && resp.Request.Header.Get(httpheaders.MethodHeader) == mcpversions.MethodToolsList {
			if interceptResponse != nil {
				return interceptResponse(ctx, resp)
			}
			return nil
		}
		answeredStatus = resp.StatusCode
		mintedSession = resp.Header.Get(proxy.McpSessionIDHeader)
		// Tunnel error headers count only on tunneled routes: the gateway strips them from what a member sends.
		tunnelError = ""
		if attempt.tunneled {
			tunnelError = resp.Header.Get(tunnelrouting.ErrorHeader)
		}
		answered = memberRejection{challenges: nil, authorizationSent: false, configuredSent: false}
		if tunnelError == "" && (resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden) {
			answered.challenges = resp.Header.Values("WWW-Authenticate")
			if resp.Request != nil {
				answered.authorizationSent, answered.configuredSent = remotemcp.CredentialHeadersSent(resp.Request.Header, p.Headers, p.AuthorizationOverride != "")
			}
		}
		// The gateway names the agent session only on a forward, and its own failures carry an error.
		forwarded = tunnelError == "" && resp.Header.Get(wire.HeaderTunnelAgentSession) != ""
		if interceptResponse != nil {
			return interceptResponse(ctx, resp)
		}
		return nil
	}
	// A tunnel gateway refusal whose retry then found no route never reaches the response interceptor.
	retryRefusal := ""
	if retry := p.UpstreamResponseRetryer; retry != nil && attempt.tunneled {
		p.UpstreamResponseRetryer = func(ctx context.Context, resp *http.Response) (*proxy.UpstreamResponseRetry, error) {
			next, err := retry(ctx, resp)
			if err != nil {
				retryRefusal = resp.Header.Get(tunnelrouting.ErrorHeader)
			}
			return next, err
		}
	}
	exchangeErr := serveProxyBackend(rec, out, p)
	if rpc.Method == "initialize" && mintedSession != "" {
		rt.sessionMu.Lock()
		rt.initialSessionID = mintedSession
		rt.sessionMu.Unlock()
	}
	if rec.truncated {
		exchangeErr = errMemberResponseTooLarge
	}
	if relisting && (exchangeErr != nil || rec.status/100 != 2 || !sdkReadableContentType(rec.header.Get("Content-Type"))) {
		attempt.mu.Lock()
		attempt.relistFailed = true
		attempt.mu.Unlock()
	}
	if exchangeErr != nil {
		attempt.recordFailure(record, sentMethod(rpc.Method, cmp.Or(tunnelError, retryRefusal), exchangeErr), forwarded, listingCutOff(ctx, answeredStatus != 0), answeredStatus, tunnelError, exchangeErr)
		// A 401 or 403 whose body then failed is still the member's answer.
		attempt.recordRejection(record, answeredStatus, tunnelError, answered)
		return nil, exchangeErr
	}
	attempt.mu.Lock()
	if record {
		attempt.lastStatus = rec.status
		attempt.lastTunnelError = tunnelError
		attempt.lastForwarded = forwarded
		attempt.lastRetryAfter = rec.header.Get("Retry-After")
		attempt.lastErr = nil
		attempt.lastMethod = sentMethod(rpc.Method, tunnelError, nil)
		attempt.lastCut = false
	}
	attempt.mu.Unlock()
	attempt.recordRejection(record, rec.status, tunnelError, answered)
	return &http.Response{
		Status:           fmt.Sprintf("%d %s", rec.status, http.StatusText(rec.status)),
		StatusCode:       rec.status,
		Proto:            "HTTP/1.1",
		ProtoMajor:       1,
		ProtoMinor:       1,
		Header:           rec.header,
		Body:             io.NopCloser(bytes.NewReader(rec.body.Bytes())),
		ContentLength:    int64(rec.body.Len()),
		TransferEncoding: nil,
		Close:            false,
		Uncompressed:     false,
		Trailer:          nil,
		Request:          req,
		TLS:              nil,
	}, nil
}

// sentMethod is method when the member request left Speakeasy, else empty: the forward was
// refused while it was set up, or the tunnel gateway refused it before a substream opened.
func sentMethod(method, tunnelError string, err error) string {
	if _, setup := errors.AsType[*proxy.ForwardSetupError](err); setup {
		return ""
	}
	if tunnelError != "" && tunnelError != wire.TunnelErrorSubstreamFailed {
		return ""
	}
	return method
}

// recordFailure marks the latest exchange, a request for method, as unanswered, so classification
// does not report the status of an earlier exchange for it. forwarded keeps
// that a tunnel client had started answering it, and cut that the listing's own time ended it.
// The tunnel gateway's own answer keeps its status and error even when its body then failed.
func (a *memberAttempt) recordFailure(record bool, method string, forwarded, cut bool, status int, tunnelError string, err error) {
	if !record {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.lastStatus = 0
	if tunnelError != "" {
		a.lastStatus = status
	}
	a.lastTunnelError = tunnelError
	a.lastForwarded = forwarded
	a.lastRetryAfter = ""
	a.lastErr = err
	a.lastMethod = method
	a.lastCut = cut
}

func (a *memberAttempt) cutByListing() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.lastCut
}

// recordRejection keeps a member's 401 or 403; the tunnel gateway's own refusal never reached the member.
func (a *memberAttempt) recordRejection(record bool, status int, tunnelError string, answer memberRejection) {
	if !record || tunnelError != "" || (status != http.StatusUnauthorized && status != http.StatusForbidden) {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.rejected = status
	a.rejectedAnswer = answer
}

func (a *memberAttempt) failure() error {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.lastErr
}

func (a *memberAttempt) rejection() (int, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.rejected, a.rejected != 0
}

func (a *memberAttempt) rejectedBy() memberRejection {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.rejectedAnswer
}

func (a *memberAttempt) status() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.lastStatus
}

func (a *memberAttempt) tunnelError() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.lastTunnelError
}

func (a *memberAttempt) forwarded() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.lastForwarded
}

func (a *memberAttempt) method() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.lastMethod
}

// retryAfter is the latest exchange's Retry-After delay, as seconds or an HTTP
// date, or 0 when it sent none or an unreadable one. Delays past a whole
// listing's time are capped there, since no retry could wait that long.
func (a *memberAttempt) retryAfter(now time.Time) time.Duration {
	a.mu.Lock()
	value := strings.TrimSpace(a.lastRetryAfter)
	a.mu.Unlock()
	seconds, err := strconv.ParseUint(value, 10, 64)
	switch {
	case errors.Is(err, strconv.ErrRange):
		return maxGatewayListingTime
	case err == nil && seconds > 0:
		return time.Duration(min(seconds, uint64(maxGatewayListingTime/time.Second))) * time.Second
	}
	if at, err := http.ParseTime(value); err == nil && at.After(now) {
		return min(at.Sub(now), maxGatewayListingTime)
	}
	return 0
}

// closeUnobservedMemberSession best-effort terminates a session on a detached context
// bounded by budget alone, so a session minted just as the exchange's own
// deadline expired is still closed.
func closeUnobservedMemberSession(ctx context.Context, logger *slog.Logger, build memberProxyBuilder, sessionID string, budget time.Duration) {
	if sessionID == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), budget)
	defer cancel()
	p, err := build(ctx)
	if err != nil {
		return
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, "/", nil)
	if err != nil {
		return
	}
	req.Header.Set(proxy.McpSessionIDHeader, sessionID)
	if err := serveProxyBackend(httptest.NewRecorder(), req, p); err != nil {
		logger.DebugContext(ctx, "close unobserved member session", attr.SlogError(err))
	}
}

// connectMetaMember opens an SDK connection with its own transport state; only
// a Code Mode execution shares one, across its own operations.
// The SDK owns negotiation and sessions; the proxy retains routing and enforcement.
func (s *Service) connectMetaMember(ctx context.Context, logger *slog.Logger, build memberProxyBuilder, tunneled bool, closeFloor time.Duration) (*mcp.ClientSession, *memberRoundTripper, error) {
	deadline, _ := ctx.Deadline()
	rt := &memberRoundTripper{memberAttempt: newMemberAttempt(build, tunneled), deadline: deadline, closeFloor: closeFloor, sessionMu: sync.Mutex{}, initialSessionID: "", deleteAttempted: false}
	client := mcp.NewClient(&mcp.Implementation{Name: "gram-gateway", Version: "1", Title: "", Description: "", WebsiteURL: "", Icons: nil}, nil)
	// Actual network requests remain inside the member proxy and its policy.
	// No retry layer is added here; the operation context bounds all calls.
	httpClient := s.guardianPolicy.Client()
	httpClient.Transport = rt
	transport := &memberClientTransport{
		StreamableClientTransport: &mcp.StreamableClientTransport{
			Endpoint: "http://member.invalid/", HTTPClient: httpClient, MaxRetries: -1, DisableStandaloneSSE: true, OAuthHandler: nil,
			// The round tripper already caps a member answer at
			// metamcp.MaxMemberResponseBytes and reports errMemberResponseTooLarge,
			// so a negative value keeps the SDK's own SSE event cap from
			// answering first with a less specific error.
			MaxEventSize: -1,
		},
		connection: nil,
	}
	session, err := client.Connect(ctx, transport, nil)
	if err != nil {
		// SDK v1.7.0 does not close every failed Connect (for example an
		// unsupported initialize revision). Close the original connection to
		// release its goroutines and any session it learned about.
		if transport.connection != nil {
			if cerr := transport.connection.Close(); cerr != nil {
				logger.DebugContext(ctx, "close failed member connection", attr.SlogError(cerr))
			}
		}
		// HTTP errors and failed buffered bodies can hide the session from
		// the SDK. Only these unclaimed sessions need a fallback DELETE.
		rt.sessionMu.Lock()
		orphan := rt.initialSessionID
		if rt.deleteAttempted {
			orphan = ""
		}
		rt.deleteAttempted = true
		rt.sessionMu.Unlock()
		closeUnobservedMemberSession(ctx, logger, build, orphan, rt.closeBudget())
		return nil, rt, fmt.Errorf("connect meta MCP member: %w", err)
	}
	return session, rt, nil
}

func upstreamStatusOK(status int) bool {
	return status >= http.StatusOK && status < http.StatusMultipleChoices
}

// memberDiscoveryError is a member failure that leaves its tools unknown: its
// tool source did not answer successfully, or the gateway could not load what
// reaching it needs. Gateway discovery records it, and retries it briefly when
// retryable. Exclusions are not discovery errors and are left out unrecorded:
// visibility, consent, a member that is not servable, and a credential that is
// missing, rejected, misconfigured, or needs a new sign-in, all of which are
// fixed where the member or its sign-in is configured.
type memberDiscoveryError struct {
	*metaMemberError

	// status is the upstream HTTP status, or 0 when the upstream did not answer.
	status int

	// retryable marks a failure a short retry may clear: a transport failure,
	// rate limit, or server error. A timeout already spent the attempt's time.
	retryable bool

	// retryAfter is the delay the upstream asked for before a retry, or 0.
	retryAfter time.Duration

	// method is the JSON-RPC method of the member request that failed, or empty when none was sent.
	method string
}

func (e memberDiscoveryError) Unwrap() error { return e.metaMemberError }

// memberRequestMethod names the member request a failure answered, as a direct server's row does.
// A failure with no request sent names none.
func memberRequestMethod(err error) mcpconnectionattempts.Option {
	method := ""
	if failure, ok := errors.AsType[memberDiscoveryError](err); ok {
		method = failure.method
	} else if failed, ok := errors.AsType[memberRequestError](err); ok {
		method = failed.method
	}
	if method == "" {
		return mcpconnectionattempts.Option{}
	}
	return remotemcp.RequestMethod(method)
}

// memberRequestError is a credential failure of the member request for method: its 401 or 403,
// or a credential that could not be renewed or recovered after it. method is empty for none sent.
type memberRequestError struct {
	error

	method string
}

func (e memberRequestError) Unwrap() error { return e.error }

// memberNoAnswerMessage says why a member call got no answer: its setup stops it, or no reply came.
func memberNoAnswerMessage(slug string, address guardian.AddressFailure) string {
	if address == guardian.AddressFine {
		return fmt.Sprintf("server %q did not answer: it is unreachable or timed out", slug)
	}
	return address.EndUserMessage(fmt.Sprintf("server %q", slug), guardian.OwnAddress)
}

// memberUpstreamFailedError is a member call that reached its upstream at host, which failed it.
type memberUpstreamFailedError struct {
	error

	host string
}

func (e memberUpstreamFailedError) Unwrap() error { return e.error }

// memberUpstreamHost names the upstream a member failure was the upstream's own, else none.
func memberUpstreamHost(err error) string {
	failed, _ := errors.AsType[memberUpstreamFailedError](err)
	return failed.host
}

// memberRefusedCredentialError is a member's 401 or 403 to a request that carried a credential Speakeasy obtained.
type memberRefusedCredentialError struct{ error }

func (e memberRefusedCredentialError) Unwrap() error { return e.error }

// upstreamFailed marks failure as the upstream's own when code says the upstream itself failed.
func (d memberDial) upstreamFailed(failure error, code mcpconnectionattempts.Code) error {
	switch code {
	case mcpconnectionattempts.CodeProviderRejected, mcpconnectionattempts.CodeSharedCredentialRejected, mcpconnectionattempts.CodeStaticKeyRejected,
		mcpconnectionattempts.CodeProviderForbidden, mcpconnectionattempts.CodeInsufficientScope,
		mcpconnectionattempts.CodeProviderRateLimited, mcpconnectionattempts.CodeProviderServerError, mcpconnectionattempts.CodeProviderUnreachable,
		mcpconnectionattempts.CodeAddressNotAllowed, mcpconnectionattempts.CodeAddressNotFound:
		if d.provider != "" {
			return memberUpstreamFailedError{error: failure, host: d.provider}
		}
	}
	return failure
}

// sdkTransportRejected is the text the SDK gives a call it did not get answered, for
// transient HTTP statuses included. The member never said it.
const sdkTransportRejected = "rejected by transport"

// memberDeadlineRanOut reports that the member call's own deadline ended it with nothing on
// our side to blame: no tunnel gateway status and no forwarding setup failure. A tunneled
// member also needs a tunnel client to have answered; a gateway that hangs is ours.
func memberDeadlineRanOut(ctx context.Context, rt memberOutcome, dial memberDial, err, exchangeErr error) bool {
	if !errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return false
	}
	if dial.tunneled && !rt.forwarded() {
		return false
	}
	if _, gateway := tunnelrouting.FailureHappened(rt.tunnelError(), err, exchangeErr); gateway {
		return false
	}
	_, setup := errors.AsType[*proxy.ForwardSetupError](errors.Join(err, exchangeErr))
	return !setup
}

// memberClientFailure keeps transport failures scoped to a member and preserves
// the distinction between an absent credential and a rejected routed credential.
// Failures it cannot attribute to the member are logged, since they may be ours.
func memberClientFailure(ctx context.Context, logger *slog.Logger, rt memberOutcome, dial memberDial, member metaMember, err error) error {
	if rt.cutByListing() {
		return listingCutError{memberDiscoveryError{metaMemberError: &metaMemberError{message: fmt.Sprintf("server %q did not answer within the gateway listing time", member.slug)}, status: 0, retryable: false, retryAfter: 0, method: rt.method()}}
	}
	// The SDK need not wrap a transport error, so consult the recorded
	// exchange before reducing a credential failure to an upstream status.
	exchangeErr := rt.failure()
	if errors.Is(exchangeErr, remotesessions.ErrClientCredentialUnavailable) || errors.Is(exchangeErr, remotesessions.ErrClientCredentialMisconfigured) {
		code := mcpconnectionattempts.CodeCredentialMisconfigured
		if errors.Is(exchangeErr, remotesessions.ErrRemoteSessionUnavailable) {
			code = resolveFailureHappened(exchangeErr)
		}
		failure := metaMemberClientCredentialError(member, exchangeErr)
		// This attempt's own exchange failed to renew the credential, and the
		// next attempt renews it again, so an outage is retryable unless the
		// attempt's time ran out or the token endpoint rate limited the
		// client, which the credential source remembers longer than a
		// listing lasts.
		if outage, ok := errors.AsType[memberUnavailableError](failure); ok {
			tokenEndpoint, answered := errors.AsType[*remotesessions.TokenEndpointError](exchangeErr)
			rateLimited := answered && tokenEndpoint.StatusCode == http.StatusTooManyRequests
			outage.retryable = ctx.Err() == nil && !rateLimited && !errors.Is(exchangeErr, context.DeadlineExceeded) && !errors.Is(exchangeErr, context.Canceled)
			return memberConnectionError{memberRequestError{outage, rt.method()}, code}
		}
		return memberConnectionError{memberRequestError{failure, rt.method()}, code}
	}
	if status, rejected := rt.rejection(); rejected {
		// As on a direct server: only a rejected credential the final request still carried is recorded.
		answer := rt.rejectedBy()
		credentialAnswer, sent := remotemcp.CredentialAnswerOf(status, answer.challenges), dial.sentCredential(answer)
		credentialRejected := credentialAnswer == remotemcp.AnswerRejected
		if status == http.StatusUnauthorized && sent.Attached && !dial.clientCredential && dial.recoverPersonal != nil {
			if recoveryErr, ok := dial.recoverPersonal(ctx); ok {
				if _, memberErr := errors.AsType[*metaMemberError](recoveryErr); memberErr {
					return memberConnectionError{dial.upstreamFailed(memberRequestError{recoveryErr, rt.method()}, mcpconnectionattempts.CodeInvalidRemoteSession), mcpconnectionattempts.CodeInvalidRemoteSession}
				}
				return recoveryErr
			}
		}
		code, ok := remotemcp.UpstreamFailureHappened(status, credentialAnswer, sent, dial.tunneled, rt.tunnelError(), errors.Join(err, exchangeErr))
		switch {
		case !ok && dial.anonymous && !dial.configuredHeaders:
			// Nothing could be sent, so the caller has no connection to it.
			code = mcpconnectionattempts.CodeInvalidRemoteSession
		case ok && credentialRejected && dial.connectsFirst(sent.Configured):
			// The message sends the person to connect first, so the row does too.
			code = mcpconnectionattempts.CodeInvalidRemoteSession
		}
		failure := dial.upstreamFailed(memberRequestError{memberAuthFailure(member, dial, status, sent.Configured, credentialRejected), rt.method()}, code)
		if sent.Attached {
			failure = memberRefusedCredentialError{failure}
		}
		return memberConnectionError{failure, code}
	}
	status := rt.status()
	if upstreamStatusOK(status) {
		status = 0
	}
	// Rate limits and server errors retry whatever JSON-RPC body they carry.
	retryableStatus := status == http.StatusTooManyRequests || status >= http.StatusInternalServerError
	upstreamFailure := func(message string, retryable bool) error {
		return memberDiscoveryError{metaMemberError: &metaMemberError{message: message}, status: status, retryable: retryable, retryAfter: rt.retryAfter(time.Now()), method: rt.method()}
	}
	switch {
	case errors.Is(ctx.Err(), context.Canceled):
		// The caller went away, so this says nothing about the member.
		return upstreamFailure(fmt.Sprintf("server %q did not answer: it is unreachable or timed out", member.slug), false)
	case ctx.Err() != nil || errors.Is(err, context.DeadlineExceeded):
		code, _ := remotemcp.UpstreamFailureHappened(0, remotemcp.AnswerUnknown, dial.upstreamCredential(), dial.tunneled, "", errors.Join(err, exchangeErr))
		if memberDeadlineRanOut(ctx, rt, dial, err, exchangeErr) {
			code = mcpconnectionattempts.CodeProviderUnreachable
		}
		return memberConnectionError{dial.upstreamFailed(upstreamFailure(fmt.Sprintf("server %q did not answer: it is unreachable or timed out", member.slug), false), code), code}
	case errors.Is(err, errMemberResponseTooLarge) || errors.Is(exchangeErr, errMemberResponseTooLarge):
		return upstreamFailure(fmt.Sprintf("server %q returned a response too large for the meta MCP", member.slug), false)
	case errors.Is(err, errMemberUnroutable) || errors.Is(exchangeErr, errMemberUnroutable):
		// A tunnel with no live route is a member outage, not a meta MCP bug.
		code := mcpconnectionattempts.CodeInternalError
		if errors.Is(err, errTunnelNoRoute) || errors.Is(exchangeErr, errTunnelNoRoute) {
			code = mcpconnectionattempts.CodeTunnelUnavailable
		}
		return memberConnectionError{upstreamFailure(fmt.Sprintf("server %q can't be reached right now", member.slug), false), code}
	case rt.tunnelError() != "":
		// The tunnel gateway answered for itself, so the member never saw the request and its credential says nothing.
		code, _ := remotemcp.UpstreamFailureHappened(status, remotemcp.AnswerUnknown, dial.upstreamCredential(), dial.tunneled, rt.tunnelError(), errors.Join(err, exchangeErr))
		failure := upstreamFailure(fmt.Sprintf("server %q call failed with status %d", member.slug, rt.status()), retryableStatus)
		// The tunnel's JSON-RPC message says whether the call may have run or can be retried, so the caller keeps it.
		if rpcErr, ok := errors.AsType[*jsonrpc.Error](err); ok && exchangeErr == nil {
			failure = upstreamFailure(fmt.Sprintf("server %q rejected the call: %s", member.slug, rpcErr.Message), false)
		}
		return memberConnectionError{dial.upstreamFailed(failure, code), code}
	case exchangeErr != nil:
		// A transport failure may clear on a retry, unless it timed out, which
		// already spent the attempt's time, or no retry can change it: egress
		// policy refused the address, or the certificate failed verification.
		netErr, isNetErr := errors.AsType[net.Error](exchangeErr)
		spent := (isNetErr && netErr.Timeout()) || errors.Is(exchangeErr, context.DeadlineExceeded) || errors.Is(exchangeErr, context.Canceled)
		_, untrusted := errors.AsType[*tls.CertificateVerificationError](exchangeErr)
		code, _ := remotemcp.UpstreamFailureHappened(0, remotemcp.AnswerUnknown, dial.upstreamCredential(), dial.tunneled, "", errors.Join(err, exchangeErr))
		refused := untrusted || errors.Is(exchangeErr, guardian.ErrBlockedIP) || errors.Is(exchangeErr, guardian.ErrBadHost) || mcpconnectionattempts.AddressOf(code) != guardian.AddressFine
		failure := upstreamFailure(memberNoAnswerMessage(member.slug, mcpconnectionattempts.AddressOf(code)), !spent && !refused)
		// A refused or missing address the upstream redirected to is not the member's own, so it names no host.
		if mcpconnectionattempts.AddressOf(code) != guardian.AddressFine || (!errors.Is(exchangeErr, guardian.ErrBlockedIP) && !errors.Is(exchangeErr, guardian.ErrBadHost)) {
			failure = dial.upstreamFailed(failure, code)
		}
		return memberConnectionError{failure, code}
	}
	rpcErr, isRPC := errors.AsType[*jsonrpc.Error](err)
	message := fmt.Sprintf("server %q call failed with status %d", member.slug, status)
	if isRPC {
		message = fmt.Sprintf("server %q rejected the call: %s", member.slug, rpcErr.Message)
	}
	switch {
	case retryableStatus:
		code, _ := remotemcp.UpstreamFailureHappened(status, remotemcp.AnswerUnknown, dial.upstreamCredential(), dial.tunneled, rt.tunnelError(), errors.Join(err, exchangeErr))
		return memberConnectionError{dial.upstreamFailed(upstreamFailure(message, true), code), code}
	case isRPC && rpcErr.Message == sdkTransportRejected && rt.status() == 0:
		// The SDK could not send the call, so the member never saw it.
		code, _ := remotemcp.UpstreamFailureHappened(0, remotemcp.AnswerUnknown, dial.upstreamCredential(), dial.tunneled, "", errors.Join(err, exchangeErr))
		return memberConnectionError{dial.upstreamFailed(upstreamFailure(message, false), code), code}
	// An HTTP-successful JSON-RPC error is a tool result, not evidence of a
	// failed connection. Local proxy refusals already recorded their own row.
	case isRPC:
		return upstreamFailure(message, false)
	case status != 0:
		return upstreamFailure(message, false)
	}
	logger.WarnContext(ctx, "unclassified meta MCP member failure", attr.SlogError(err), attr.SlogMcpServerID(member.serverID.String()))
	return upstreamFailure(fmt.Sprintf("server %q returned a response the meta MCP could not read", member.slug), false)
}

// approvedParamHeadersKey carries the Mcp-Param-* headers computed for one
// member tools/call from the tool's approved input schema.
type approvedParamHeadersKey struct{}

// withApprovedParamHeaders computes the Mcp-Param-* headers for a member
// tools/call from the input schema the connection's catalog approved. The MCP
// Go SDK sends these headers only for a tool its session has listed, and the
// gateway calls members on sessions that have not, so a member enforcing MCP
// 2026-07-28 would refuse the first attempt. A schema whose annotations the
// headers cannot be computed from adds none, and the SDK's recovery applies.
func withApprovedParamHeaders(ctx context.Context, logger *slog.Logger, schema, arguments json.RawMessage) context.Context {
	headers, err := httpheaders.ParamHeaders(schema, arguments)
	if err != nil {
		logger.WarnContext(ctx, "compute member tool param headers", attr.SlogError(err))
		return ctx
	}
	if len(headers) == 0 {
		return ctx
	}
	return context.WithValue(ctx, approvedParamHeadersKey{}, headers)
}

// addApprovedParamHeaders adds the approved schema's Mcp-Param-* headers to a
// tools/call on MCP 2026-07-28 or later that carries none. Headers the SDK set
// from a tool listing, including on its retry after a refusal, are kept.
func addApprovedParamHeaders(ctx context.Context, header http.Header) {
	approved, ok := ctx.Value(approvedParamHeadersKey{}).(http.Header)
	if !ok {
		return
	}
	if version := header.Get(mcpversions.HTTPHeader); version == "" || version < mcpversions.Version20260728 {
		return
	}
	for name := range header {
		if httpheaders.IsParamHeader(name) {
			return
		}
	}
	for name, values := range approved {
		header[name] = slices.Clone(values)
	}
}

// sdkReadableContentType reports a response body the MCP Go SDK's streamable
// client reads: JSON or an event stream. It fails the connection over any
// other type.
func sdkReadableContentType(contentType string) bool {
	mediaType, _, err := mime.ParseMediaType(contentType)
	return err == nil && (mediaType == "application/json" || mediaType == "text/event-stream")
}

// memberClientTransport retains the original connection so failed negotiation
// can close it. Returning it unchanged preserves the SDK's private session-state
// notification interface, which a wrapper around Connection would hide.
type memberClientTransport struct {
	*mcp.StreamableClientTransport

	// connection is owned by the SDK session after a successful Connect.
	connection mcp.Connection
}

func (t *memberClientTransport) Connect(ctx context.Context) (mcp.Connection, error) {
	connection, err := t.StreamableClientTransport.Connect(ctx)
	if err != nil {
		return nil, fmt.Errorf("open member transport: %w", err)
	}
	t.connection = connection
	return connection, nil
}

// memberToolResultKey attaches a single call's capture to its HTTP exchanges.
type memberToolResultKey struct{}

// memberToolResult keeps the accepted wire result before SDK decoding converts
// arbitrary JSON numbers to float64. The proxy already handles JSON/SSE framing
// and runs this observer after its other tools/call response interceptors.
type memberToolResult struct {
	mu sync.Mutex

	// raw is the latest successful response matching its exchange's request ID.
	// The SDK's multi round-trip middleware re-sends tools/call on the same
	// context after an input_required answer, and CallTool returns only the
	// last attempt, so later exchanges replace earlier ones.
	raw json.RawMessage
	// refusal is the member's own JSON-RPC error. It runs last, so an error a
	// proxy interceptor synthesized, including a withheld response after the
	// tool ran, never reaches it.
	refusal *jsonrpc.Error
	// refusedBeforeExecution marks a refusal that proves the tool did not
	// run ([proxy.ToolsCallResponse.RefusedBeforeExecution]).
	refusedBeforeExecution bool
}

func (*memberToolResult) Name() string { return "meta_member_result" }

// reset forgets the previous exchange's answer before another is sent.
func (c *memberToolResult) reset() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.raw = nil
	c.refusal = nil
	c.refusedBeforeExecution = false
}

func (c *memberToolResult) InterceptToolsCallResponse(_ context.Context, call *proxy.ToolsCallResponse) error {
	if call.RemoteMessage == nil || call.Request == nil || call.Request.UserRequest == nil || len(call.Request.UserRequest.JSONRPCMessages) != 1 {
		return nil
	}
	response, ok := call.RemoteMessage.Message.(*jsonrpc.Response)
	if !ok {
		return nil
	}
	request, ok := call.Request.UserRequest.JSONRPCMessages[0].(*jsonrpc.Request)
	if !ok || response.ID.Raw() != request.ID.Raw() {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if response.Error != nil {
		c.refusal, _ = errors.AsType[*jsonrpc.Error](response.Error)
		c.refusedBeforeExecution = call.RefusedBeforeExecution()
		return nil
	}
	c.raw = bytes.Clone(response.Result)
	c.refusal = nil
	c.refusedBeforeExecution = false
	return nil
}

// callMemberTool lets the SDK validate the response and correlate the call,
// then returns the accepted raw result without a lossy typed round trip, and whether it is marked isError.
func callMemberTool(ctx context.Context, session *mcp.ClientSession, params *mcp.CallToolParams) (json.RawMessage, bool, error) {
	if invocation, ok := ctx.Value(metaCodeInvocationKey{}).(*metaCodeInvocation); ok {
		invocation.dispatched = true
	}
	capture := &memberToolResult{mu: sync.Mutex{}, raw: nil, refusal: nil, refusedBeforeExecution: false}
	called, err := session.CallTool(context.WithValue(ctx, memberToolResultKey{}, capture), params)
	if err != nil {
		capture.mu.Lock()
		refusal, refusedBeforeExecution := capture.refusal, capture.refusedBeforeExecution
		capture.mu.Unlock()
		if attempt, ok := ctx.Value(memberAttemptKey{}).(*memberAttempt); ok {
			attempt.mu.Lock()
			attempt.refused = refusal != nil
			attempt.refusedHeaders = refusedBeforeExecution
			sent := attempt.sentCall
			attempt.mu.Unlock()
			if invocation, ok := ctx.Value(metaCodeInvocationKey{}).(*metaCodeInvocation); ok && !sent {
				invocation.dispatched = false
			}
		}
		// A member reporting an unknown tool, invalid arguments, or mismatched
		// mirrored headers before running it did not run it.
		if invocation, ok := ctx.Value(metaCodeInvocationKey{}).(*metaCodeInvocation); ok && refusal != nil &&
			(refusal.Code == jsonrpc.CodeInvalidParams || refusal.Code == jsonrpc.CodeMethodNotFound || refusedBeforeExecution) {
			invocation.rejected = true
		}
		return nil, false, fmt.Errorf("call member tool: %w", err)
	}
	capture.mu.Lock()
	defer capture.mu.Unlock()
	if len(capture.raw) == 0 {
		return nil, false, errors.New("member tool response has no captured result")
	}
	return capture.raw, called != nil && called.IsError, nil
}
