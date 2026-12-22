package remotemcp

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"

	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/guardian"
	"github.com/speakeasy-api/gram/server/internal/mcp/mcpversions"
	"github.com/speakeasy-api/gram/server/internal/mcp/tunnelrouting"
	"github.com/speakeasy-api/gram/server/internal/mcpaccess"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionattempts"
	"github.com/speakeasy-api/gram/server/internal/remotemcp/proxy"
	"github.com/speakeasy-api/gram/server/internal/remotesessions"
	"github.com/speakeasy-api/gram/server/internal/shutdowndrain"
)

// ConnectionAttribution files a proxy's refused, failed and served requests.
type ConnectionAttribution struct {
	// Scope is what the rows are filed under.
	Scope mcpconnectionattempts.Scope

	// Details are added to every row.
	Details []mcpconnectionattempts.Option

	// Sent are added only to rows about a request forwarded upstream, such as the provider of the bearer it carried.
	Sent []mcpconnectionattempts.Option

	// UpstreamOutcomes also records what the upstream did with a forwarded
	// request: calls it failed and requests it served. A gateway leaves this off
	// and records both from its own classification, which covers the handshake.
	UpstreamOutcomes bool

	// SelfCredential marks a credential the server holds for itself, which the
	// person connected did not supply and cannot replace.
	SelfCredential bool

	// Request is the caller's request, read only if a row is written.
	Request *http.Request
}

// requestConnections records refused and failed tool calls, and failed requests otherwise; nil adds no interceptor.
type requestConnections struct {
	ConnectionAttribution

	recorder *mcpconnectionattempts.Recorder

	// metrics counts failures that wrote no row, for identity.
	metrics  *proxy.Metrics
	identity proxy.ServerIdentity

	// tunneled marks an upstream reached through a tunnel.
	tunneled bool

	// upstreamAuth reports that Speakeasy attached a credential.
	upstreamAuth bool

	// credentialHeaders names the admin-set credential headers.
	credentialHeaders []string

	// forwardedHeaders names the headers set from the caller's own request.
	forwardedHeaders []string

	// provider is the upstream URL, empty for a tunnel's internal gateway address.
	provider string
}

// newRequestConnections is nil when the proxy has no attribution.
func newRequestConnections(attribution *ConnectionAttribution, recorder *mcpconnectionattempts.Recorder, metrics *proxy.Metrics, identity proxy.ServerIdentity, upstreamURL, upstreamAuth string, headers []proxy.ConfiguredHeader) *requestConnections {
	if attribution == nil {
		return nil
	}
	connections := &requestConnections{ConnectionAttribution: *attribution, recorder: recorder, metrics: metrics, identity: identity, tunneled: identity.TunneledMCPServerID != "", upstreamAuth: upstreamAuth != "", credentialHeaders: configuredCredentialNames(headers, upstreamAuth != ""), forwardedHeaders: forwardedHeaderNames(headers), provider: ""}
	if !connections.tunneled {
		connections.provider = upstreamURL
	}
	return connections
}

func (c *requestConnections) record(ctx context.Context, code mcpconnectionattempts.Code, extra ...mcpconnectionattempts.Option) {
	// A caller that went away says nothing about the server.
	if errors.Is(ctx.Err(), context.Canceled) {
		return
	}
	c.recorder.Once(ctx, c.Scope, mcpconnectionattempts.StepMCPRequest, code, c.options(extra...)...)
}

// options are what every row of this connection carries, then extra.
func (c *requestConnections) options(extra ...mcpconnectionattempts.Option) []mcpconnectionattempts.Option {
	opts := append([]mcpconnectionattempts.Option{mcpconnectionattempts.Provider(c.provider), mcpconnectionattempts.FromRequest(c.Request)}, c.Details...)
	return append(opts, extra...)
}

func (c *requestConnections) refusals() []proxy.ToolsCallRefusalInterceptor {
	if c == nil {
		return nil
	}
	return []proxy.ToolsCallRefusalInterceptor{c}
}

func (c *requestConnections) withFailures(interceptors []proxy.ToolsCallFailureInterceptor) []proxy.ToolsCallFailureInterceptor {
	if c == nil || !c.UpstreamOutcomes {
		return interceptors
	}
	return append(interceptors, c)
}

// judgesListings reports that a cold tool catalog's listing is read as a forwarded request is.
func (c *requestConnections) judgesListings() bool {
	return c != nil && c.UpstreamOutcomes
}

// requestFailures records failed requests other than tools/call.
func (c *requestConnections) requestFailures() []proxy.RequestFailureInterceptor {
	if c == nil || !c.UpstreamOutcomes {
		return nil
	}
	return []proxy.RequestFailureInterceptor{c}
}

// requestsServed records the requests the upstream served.
func (c *requestConnections) requestsServed() []proxy.RequestServedInterceptor {
	if c == nil || !c.UpstreamOutcomes {
		return nil
	}
	return []proxy.RequestServedInterceptor{c}
}

// Name implements the interceptor interfaces.
func (c *requestConnections) Name() string {
	return "request-connection-attempts"
}

// InterceptToolsCallRefusal implements [proxy.ToolsCallRefusalInterceptor].
func (c *requestConnections) InterceptToolsCallRefusal(ctx context.Context, err error) {
	if code, ok := refusalHappened(err, c.tunneled); ok {
		// A listing the server answered was forwarded with the call's credential.
		if _, answered := errors.AsType[*proxy.UpstreamAnswerError](err); answered {
			c.record(ctx, code, c.Sent...)
			return
		}
		c.record(ctx, code)
	}
}

// InterceptToolsCallFailure implements [proxy.ToolsCallFailureInterceptor].
func (c *requestConnections) InterceptToolsCallFailure(ctx context.Context, failure *proxy.ToolsCallFailure) {
	if errors.Is(failure.Err, shutdowndrain.ErrInterrupted) {
		return
	}
	if code, ok := c.upstreamFailureHappened(failure.StatusCode, failure.SentHeader, failure.Header, failure.Err); ok {
		c.record(c.referenceFor(ctx, failure.StatusCode, failure.SentHeader), code, append(outageAddressOptions(code, failure.Err), c.Sent...)...)
		return
	}
	c.unrecorded(ctx, mcpversions.MethodToolsCall, failure.StatusCode, failure.SentHeader, failure.Header)
}

// InterceptRequestFailure implements [proxy.RequestFailureInterceptor]. A
// request owed a reply is read as a tool call is: no answer, a rejected
// credential, an answer that is not MCP, or on initialize and tools/list a 429
// or 5xx. On anything else, a notification, a reply from the app or a
// server/discover probe the app falls back from, only no answer or a 401 or 403
// is recorded. The row names the method.
func (c *requestConnections) InterceptRequestFailure(ctx context.Context, failure *proxy.RequestFailure) {
	replyOwed := failure.Method != "" && !strings.HasPrefix(failure.Method, "notifications/") && failure.Method != mcpversions.MethodServerDiscover
	switch {
	case failure.StatusCode == 0, failure.StatusCode == http.StatusUnauthorized, failure.StatusCode == http.StatusForbidden:
	case !replyOwed:
		return
	case failure.StatusCode == http.StatusTooManyRequests || failure.StatusCode >= http.StatusInternalServerError:
		// Some servers send every JSON-RPC error as a 5xx, so only the connection's own requests count.
		if failure.Method != mcpversions.MethodInitialize && failure.Method != mcpversions.MethodToolsList {
			c.unrecorded(ctx, failure.Method, failure.StatusCode, failure.SentHeader, failure.Header)
			return
		}
	}
	if errors.Is(failure.Err, shutdowndrain.ErrInterrupted) {
		return
	}
	if code, ok := c.upstreamFailureHappened(failure.StatusCode, failure.SentHeader, failure.Header, failure.Err); ok {
		opts := append(outageAddressOptions(code, failure.Err), RequestMethod(failure.Method))
		c.record(c.referenceFor(ctx, failure.StatusCode, failure.SentHeader), code, append(opts, c.Sent...)...)
		return
	}
	if replyOwed {
		c.unrecorded(ctx, failure.Method, failure.StatusCode, failure.SentHeader, failure.Header)
	}
}

// referenceFor keeps the app's answer as it was for a 401 or 403 to a credential only the app sent, which wrote no row before.
func (c *requestConnections) referenceFor(ctx context.Context, status int, sent http.Header) context.Context {
	if status != http.StatusUnauthorized && status != http.StatusForbidden {
		return ctx
	}
	if credential := c.sentCredential(sent); credential.Forwarded && !credential.Attached && !credential.Configured {
		return contextvalues.WithoutConnectionReference(ctx)
	}
	return ctx
}

// unrecorded counts a failed request owed a reply that wrote no row, by why.
func (c *requestConnections) unrecorded(ctx context.Context, method string, status int, sent, response http.Header) {
	reason := proxy.UnrecordedNotJudged
	switch {
	case errors.Is(ctx.Err(), context.Canceled), status >= 200 && status < 300:
		return
	case status == 0:
		reason = proxy.UnrecordedUnclassified
	case status == http.StatusUnauthorized || (status == http.StatusForbidden && response.Get("WWW-Authenticate") != ""):
		reason = proxy.UnrecordedSignInChallenge
		if c.sentCredential(sent).Forwarded {
			reason = proxy.UnrecordedUnclassified
		}
	}
	c.metrics.RecordUnrecorded(ctx, c.identity, method, status, reason)
}

// InterceptRequestServed implements [proxy.RequestServedInterceptor]. Every
// request here was forwarded, so the server itself answered.
func (c *requestConnections) InterceptRequestServed(ctx context.Context) {
	c.recorder.Served(ctx, c.Scope, true, c.options()...)
}

// outageAddressOptions name the sign-in provider when its address, not the server's, stopped the call.
func outageAddressOptions(code mcpconnectionattempts.Code, cause error) []mcpconnectionattempts.Option {
	if mcpconnectionattempts.AddressOf(code) == guardian.AddressFine || !errors.Is(cause, remotesessions.ErrRemoteSessionUnavailable) {
		return nil
	}
	return []mcpconnectionattempts.Option{remotesessions.OutageAddressOption(cause)}
}

// upstreamFailureHappened classifies by what the final request carried: a redirect off
// the server's origin or a suppressed header sends no credential to reject. A
// credential renewal that failed for an outage is that outage, not a rejection.
func (c *requestConnections) upstreamFailureHappened(status int, sent, response http.Header, cause error) (mcpconnectionattempts.Code, bool) {
	if errors.Is(cause, remotesessions.ErrRemoteSessionUnavailable) {
		code := remotesessions.ConnectionOutageHappened(cause)
		return code, code != (mcpconnectionattempts.Code{})
	}
	return UpstreamFailureHappened(status, CredentialAnswerOf(status, response.Values("WWW-Authenticate")), c.sentCredential(sent), c.tunneled, response.Get(tunnelrouting.ErrorHeader), cause)
}

// sentCredential is what the request that reached the server carried.
func (c *requestConnections) sentCredential(sent http.Header) UpstreamCredentialSent {
	authorization, configured := credentialHeadersSent(sent, c.credentialHeaders)
	credential := SentCredential(authorization, configured, c.upstreamAuth, c.SelfCredential)
	credential.Forwarded = slices.ContainsFunc(c.forwardedHeaders, func(name string) bool { return sent.Get(name) != "" })
	return credential
}

// CredentialHeadersSent reports whether a request that reached the server still carried an
// Authorization header, and any admin-set credential in headers. bearerAttached reports a bearer
// Speakeasy attached, which is sent in place of a configured Authorization.
func CredentialHeadersSent(sent http.Header, headers []proxy.ConfiguredHeader, bearerAttached bool) (authorization, configured bool) {
	return credentialHeadersSent(sent, configuredCredentialNames(headers, bearerAttached))
}

func credentialHeadersSent(sent http.Header, credentialHeaders []string) (authorization, configured bool) {
	return sent.Get("Authorization") != "", slices.ContainsFunc(credentialHeaders, func(name string) bool { return sent.Get(name) != "" })
}

// SentCredential is what a request that reached the server still carried, from
// [CredentialHeadersSent]: the bearer Speakeasy attached, which self marks as the server's own,
// and any admin-set credential.
func SentCredential(authorization, configured, bearerAttached, self bool) UpstreamCredentialSent {
	attached := bearerAttached && authorization
	return UpstreamCredentialSent{Attached: attached, Self: attached && self, Configured: configured, Forwarded: false}
}

// CredentialRejected reports whether a provider's answer rejected the credential: a 401, or a 403
// whose Bearer or DPoP challenge says error="invalid_token" (RFC 6750 §3.1, RFC 9449 §7.1). A 403
// for insufficient_scope, or with no such challenge, is a permission answer from a working credential.
func CredentialRejected(status int, wwwAuthenticate []string) bool {
	return CredentialAnswerOf(status, wwwAuthenticate) == AnswerRejected
}

// CredentialAnswer is what a 401 or 403 said about the credential a request carried.
type CredentialAnswer int

const (
	// AnswerUnknown is any other answer, or one nobody read.
	AnswerUnknown CredentialAnswer = iota
	// AnswerRejected is a 401, or a 403 with error="invalid_token": the credential itself failed.
	AnswerRejected
	// AnswerForbidden is a 403 to a working credential whose account may not do this.
	AnswerForbidden
	// AnswerInsufficientScope is a 403 with error="insufficient_scope": the credential lacks a permission.
	AnswerInsufficientScope
)

// CredentialAnswerOf reads a 401 or 403 and its Bearer or DPoP challenge.
func CredentialAnswerOf(status int, wwwAuthenticate []string) CredentialAnswer {
	challengeError := func(value string) bool {
		return slices.ContainsFunc(authParams(wwwAuthenticate), func(p authParam) bool {
			return (strings.EqualFold(p.scheme, "Bearer") || strings.EqualFold(p.scheme, "DPoP")) &&
				strings.EqualFold(p.name, "error") && strings.EqualFold(p.value, value)
		})
	}
	switch {
	case status == http.StatusUnauthorized:
		return AnswerRejected
	case status != http.StatusForbidden:
		return AnswerUnknown
	case challengeError("invalid_token"):
		return AnswerRejected
	case challengeError("insufficient_scope"):
		return AnswerInsufficientScope
	default:
		return AnswerForbidden
	}
}

// RequestMethod names the request a row is about, from a fixed set of labels. A tool call's rows
// carry no method, however its failure was reported.
func RequestMethod(method string) mcpconnectionattempts.Option {
	if method == mcpversions.MethodToolsCall {
		return mcpconnectionattempts.Option{}
	}
	return mcpconnectionattempts.RequestMethod(requestMethodDetail(method))
}

// requestMethodDetail bounds a client-supplied method to a known label.
func requestMethodDetail(method string) string {
	if strings.HasPrefix(method, "notifications/") {
		return "notification"
	}
	if mcpversions.KnownMethod(method) {
		return strings.ReplaceAll(method, "/", "_")
	}
	return "other"
}

// UpstreamCredentialSent is what the failed call sent upstream.
type UpstreamCredentialSent struct {
	// Attached reports that Speakeasy sent a credential.
	Attached bool

	// Self marks a credential the server holds for itself.
	Self bool

	// Configured reports that an admin-set header was sent.
	Configured bool

	// Forwarded reports that a header set from the caller's own request was sent.
	Forwarded bool
}

// isConfiguredCredential reports an admin-set static credential. A header forwarded from the caller is the caller's.
func isConfiguredCredential(header proxy.ConfiguredHeader) bool {
	return header.StaticValue != "" && header.ValueFromRequestHeader == "" &&
		proxy.IsCredentialHeader(header.Name, header.IsSecret, false)
}

// forwardedHeaderNames lists the headers set from the caller's request whose names carry a credential.
func forwardedHeaderNames(headers []proxy.ConfiguredHeader) []string {
	var names []string
	for _, header := range headers {
		if header.ValueFromRequestHeader != "" && (credentialName(header.Name) || credentialName(header.ValueFromRequestHeader)) {
			names = append(names, header.Name)
		}
	}
	return names
}

// credentialName reports whether a header's name says it carries a credential.
func credentialName(name string) bool {
	words := strings.FieldsFunc(strings.ToLower(name), func(r rune) bool { return r == '-' || r == '_' || r == ' ' })
	return slices.ContainsFunc(words, func(word string) bool {
		switch word {
		case "authorization", "auth", "token", "apikey", "secret", "cookie", "bearer", "password", "credential", "credentials", "jwt":
			return true
		}
		return false
	}) || keyOf(words)
}

// accessKeyQualifiers name a key that grants access, as in X-Api-Key or Azure's X-Functions-Key.
var accessKeyQualifiers = []string{"api", "access", "secret", "subscription", "auth", "private", "client", "service", "functions", "master", "app", "application", "developer", "admin", "account", "consumer", "license"}

// keyOf reports a "key" named for access, such as X-Api-Key, unlike Idempotency-Key.
func keyOf(words []string) bool {
	for i := 1; i < len(words); i++ {
		if words[i] == "key" && slices.Contains(accessKeyQualifiers, words[i-1]) {
			return true
		}
	}
	return false
}

// configuredCredentialNames lists the admin-set credential headers a request sends. An attached
// bearer replaces a configured Authorization, so that one is left out.
func configuredCredentialNames(headers []proxy.ConfiguredHeader, bearerAttached bool) []string {
	var names []string
	for _, header := range headers {
		if bearerAttached && proxy.IsCredentialHeader(header.Name, false, false) {
			continue
		}
		if isConfiguredCredential(header) {
			names = append(names, header.Name)
		}
	}
	return names
}

// UpstreamFailureHappened classifies a failed upstream call for direct servers and gateway members.
// answer is what a 401 or 403 said about the credential sent, as [CredentialAnswerOf] reads it.
// tunnelError is the tunnel gateway's own error status, when it answered instead of the server.
func UpstreamFailureHappened(status int, answer CredentialAnswer, credential UpstreamCredentialSent, tunneled bool, tunnelError string, causes ...error) (mcpconnectionattempts.Code, bool) {
	var none mcpconnectionattempts.Code
	if status == 0 {
		for _, cause := range causes {
			if setup, ok := errors.AsType[*proxy.ForwardSetupError](cause); ok {
				switch setup.Kind {
				case proxy.ForwardSetupCaller:
					return mcpconnectionattempts.CodeInvalidRequest, true
				case proxy.ForwardSetupConfiguration:
					return mcpconnectionattempts.CodeCredentialMisconfigured, true
				default:
					return mcpconnectionattempts.CodeInternalError, true
				}
			}
		}
	}
	// The gateway strips this header from what the server sends, so it is the gateway's own.
	if tunneled && (status == http.StatusBadGateway || status == 0 || tunnelError != "") {
		if code, ok := tunnelrouting.FailureHappened(tunnelError, causes...); ok {
			return code, true
		}
	}
	timedOut := slices.ContainsFunc(causes, func(cause error) bool { return errors.Is(cause, proxy.ErrUpstreamTimedOut) })
	if status == 0 && !timedOut {
		if code, ok := mcpconnectionattempts.AddressHappened(errors.Join(causes...), tunneled); ok {
			return code, true
		}
	}
	switch {
	case status == 0 && timedOut:
		// A slow server looks the same through a tunnel as it does directly.
		return mcpconnectionattempts.CodeProviderUnreachable, true
	case tunneled && status == 0:
		// Our own tunnel gateway did not answer, so the tunnel's owner can't fix it.
		return mcpconnectionattempts.CodeInternalError, true
	case status == 0:
		return mcpconnectionattempts.CodeProviderUnreachable, true
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		// The answer decides before the credential's owner: only a rejected credential needs replacing.
		reached := credential.Attached || credential.Configured || credential.Forwarded
		switch answer {
		case AnswerInsufficientScope:
			if reached {
				return mcpconnectionattempts.CodeInsufficientScope, true
			}
			return none, false
		case AnswerForbidden:
			if reached {
				return mcpconnectionattempts.CodeProviderForbidden, true
			}
			return none, false
		case AnswerUnknown:
			return none, false
		case AnswerRejected:
		}
		switch {
		case credential.Self:
			return mcpconnectionattempts.CodeSharedCredentialRejected, true
		case credential.Attached:
			return mcpconnectionattempts.CodeProviderRejected, true
		case credential.Configured:
			return mcpconnectionattempts.CodeStaticKeyRejected, true
		case credential.Forwarded:
			return mcpconnectionattempts.CodeCallerCredentialRejected, true
		}
		// Nothing was sent: the provider's sign-in challenge, as to an app's first request.
		return none, false
	case slices.ContainsFunc(causes, func(cause error) bool { return errors.Is(cause, proxy.ErrNotMCPResponse) }):
		return mcpconnectionattempts.CodeNotMCPResponse, true
	case slices.ContainsFunc(causes, func(cause error) bool {
		return errors.Is(cause, proxy.ErrUpstreamStreamClosed) || errors.Is(cause, proxy.ErrUpstreamAnswerBroken)
	}):
		return mcpconnectionattempts.CodeProviderServerError, true
	case slices.ContainsFunc(causes, func(cause error) bool { return errors.Is(cause, proxy.ErrUpstreamStreamIdle) }):
		return mcpconnectionattempts.CodeProviderUnreachable, true
	case slices.ContainsFunc(causes, func(cause error) bool { return errors.Is(cause, proxy.ErrRelayFailed) }):
		return mcpconnectionattempts.CodeInternalError, true
	case status == http.StatusTooManyRequests:
		return mcpconnectionattempts.CodeProviderRateLimited, true
	case status >= http.StatusInternalServerError:
		return mcpconnectionattempts.CodeProviderServerError, true
	}
	return none, false
}

// refusalHappened classifies a refusal; an unknown error is ours and a held call is not an end state.
// tunneled says the server is reached through a tunnel, whose dials are never an address problem.
func refusalHappened(err error, tunneled bool) (mcpconnectionattempts.Code, bool) {
	// A tool the catalog doesn't have is not a connection outcome.
	if _, held := errors.AsType[*proxy.ToolResultError](err); held || errors.Is(err, errToolNotOnUpstream) {
		var none mcpconnectionattempts.Code
		return none, false
	}
	if _, unavailable := errors.AsType[killswitchCheckError](err); unavailable {
		return mcpconnectionattempts.CodeKillswitchCheckUnavailable, true
	}
	if errors.Is(err, ErrToolUsageLimitReached) {
		return mcpconnectionattempts.CodeUsageLimitReached, true
	}
	if mcpaccess.IsToolPermissionDenied(err) {
		return mcpconnectionattempts.CodeToolPermissionDenied, true
	}
	if reject, ok := errors.AsType[*proxy.RejectError](err); ok {
		if _, paused := reject.Data.(proxy.KillswitchRejectionData); paused {
			return mcpconnectionattempts.CodeMCPToolCallsPaused, true
		}
		if reject.Message == ToolNotApprovedMessage {
			return mcpconnectionattempts.CodeToolNotApproved, true
		}
		if reject.Code == proxy.RejectCodeForbidden {
			return mcpconnectionattempts.CodePolicyBlocked, true
		}
	}
	// A cold tool catalog lists the server first, so its answer or silence can stop the call.
	if answer, ok := errors.AsType[*proxy.UpstreamAnswerError](err); ok {
		return UpstreamFailureHappened(answer.StatusCode, AnswerUnknown, UpstreamCredentialSent{Attached: false, Self: false, Configured: false, Forwarded: false}, tunneled, answer.Header.Get(tunnelrouting.ErrorHeader), answer)
	}
	if listing, ok := errors.AsType[*proxy.UpstreamListingRefusalError](err); ok && !listing.Answered && listing.Cause != nil {
		_, rejected := errors.AsType[*proxy.RejectError](listing.Cause)
		// The proxy's own timeout also reads as canceled; only a caller that left is not the server's.
		left := errors.Is(listing.Cause, context.Canceled) && !errors.Is(listing.Cause, proxy.ErrUpstreamTimedOut)
		if !rejected && !left {
			return UpstreamFailureHappened(0, AnswerUnknown, UpstreamCredentialSent{Attached: false, Self: false, Configured: false, Forwarded: false}, tunneled, "", listing.Cause)
		}
	}
	if code, ok := mcpconnectionattempts.AddressHappened(err, tunneled); ok {
		return code, true
	}
	return mcpconnectionattempts.CodeInternalError, true
}
