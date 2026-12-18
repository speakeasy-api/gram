// Proxy handling for the outbound credential a self outbound session client
// holds for itself: one retry with a replacement when the upstream rejects
// it, and an answer naming the administrator when the rejection survives.

package mcp

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/guardian"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionattempts"
	"github.com/speakeasy-api/gram/server/internal/remotemcp/proxy"
	"github.com/speakeasy-api/gram/server/internal/remotesessions"
)

// clientCredentialRenewal records, for one proxied request, why replacing a
// rejected self client credential failed, so the final answer names that
// remedy.
type clientCredentialRenewal struct {
	mu sync.Mutex
	// err is the classified replacement failure; nil when none was attempted
	// or it succeeded.
	err         error
	replacement string
}

func (r *clientCredentialRenewal) setErr(err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.err = err
}

func (r *clientCredentialRenewal) loadErr() error {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.err
}

// A cold catalog lookup retries on an isolated forwarding copy. Only the
// outer call may update its own proxy, after the lookup has completed; a
// detached lookup can outlive the caller.
type applyClientCredentialRenewal struct {
	proxy   *proxy.Proxy
	renewal *clientCredentialRenewal
}

func (applyClientCredentialRenewal) Name() string { return "apply-client-credential-renewal" }

func (a applyClientCredentialRenewal) InterceptToolsCallRequest(context.Context, *proxy.ToolsCallRequest) error {
	a.renewal.mu.Lock()
	defer a.renewal.mu.Unlock()
	if a.renewal.replacement != "" {
		a.proxy.AuthorizationOverride = a.renewal.replacement
	}
	return nil
}

// preserveFailure carries a failed renewal through the member transport. A
// surviving 401 alone cannot distinguish a token endpoint outage from a
// credential that an administrator must repair.
func (r *clientCredentialRenewal) preserveFailure(p *proxy.Proxy) {
	if r == nil {
		return
	}

	intercept := p.UpstreamResponseInterceptor
	p.UpstreamResponseInterceptor = func(ctx context.Context, resp *http.Response) error {
		if intercept != nil {
			if err := intercept(ctx, resp); err != nil {
				return err
			}
		}
		if err := r.loadErr(); err != nil && (resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden) {
			return fmt.Errorf("renew member client credential: %w", err)
		}
		return nil
	}
}

// renewClientCredentialOnRejection lets p, which presents upstream as its
// bearer, resend a request once with a replacement credential when the
// upstream answers 401. The upstream refused the request before acting on
// it, so a replay is safe for every method. It runs after any retryer p
// already has, such as a tunnel's route retry, and does nothing for a
// subject's credential, returning nil.
func (s *Service) renewClientCredentialOnRejection(p *proxy.Proxy, logger *slog.Logger, upstream remotesessions.UpstreamToken) *clientCredentialRenewal {
	if upstream.CredentialOwner != remotesessions.CredentialOwnerSelf || upstream.Token == "" {
		return nil
	}

	renewal := &clientCredentialRenewal{mu: sync.Mutex{}, err: nil, replacement: ""}
	p.ToolsCallRequestInterceptors = append(p.ToolsCallRequestInterceptors, applyClientCredentialRenewal{proxy: p, renewal: renewal})

	renew := func(ctx context.Context, resp *http.Response) (*proxy.UpstreamResponseRetry, error) {
		if resp.StatusCode != http.StatusUnauthorized {
			return nil, nil
		}

		renewed, ok, err := s.remoteChallengeMgr.RenewClientCredential(ctx, upstream)
		switch {
		case err != nil:
			// The rejection stands, answered with the replacement's remedy.
			renewal.setErr(err)
			logger.WarnContext(ctx, "replace outbound client credential after rejection",
				attr.SlogRemoteSessionClientID(upstream.RemoteSessionClientID.String()),
				attr.SlogError(err),
			)
			return nil, nil
		case !ok:
			return nil, nil
		}

		logger.InfoContext(ctx, "upstream rejected the client credential; retrying once with a replacement",
			attr.SlogRemoteSessionClientID(upstream.RemoteSessionClientID.String()),
		)

		renewal.mu.Lock()
		renewal.replacement = renewed.Token
		renewal.mu.Unlock()

		return &proxy.UpstreamResponseRetry{RemoteURL: "", Headers: nil, AuthorizationOverride: renewed.Token}, nil
	}

	p.UpstreamResponseRetryer = proxy.ChainUpstreamResponseRetryers(p.UpstreamResponseRetryer, renew)

	return renewal
}

// rejectSurvivingClientCredentialRejection answers an upstream 401 or 403 to
// p's self client credential, after any replacement, instead of relaying it.
// A relayed rejection would carry a challenge for the caller to reauthorize,
// and nothing the caller authorizes repairs a credential the MCP server holds
// for itself. The answer names the administrator, or asks for a retry when
// renewal shows the replacement failed for a reason that clears on its own.
// It does nothing for a subject's credential.
func rejectSurvivingClientCredentialRejection(w http.ResponseWriter, p *proxy.Proxy, logger *slog.Logger, upstream remotesessions.UpstreamToken, renewal *clientCredentialRenewal) {
	if upstream.CredentialOwner != remotesessions.CredentialOwnerSelf || upstream.Token == "" {
		return
	}

	intercept := p.UpstreamResponseInterceptor
	p.UpstreamResponseInterceptor = func(ctx context.Context, resp *http.Response) error {
		if intercept != nil {
			if err := intercept(ctx, resp); err != nil {
				return err
			}
		}

		if resp.StatusCode != http.StatusUnauthorized && resp.StatusCode != http.StatusForbidden {
			return nil
		}

		logger.WarnContext(ctx, "upstream rejected the MCP server's client credential",
			attr.SlogRemoteSessionClientID(upstream.RemoteSessionClientID.String()),
			attr.SlogHTTPResponseStatusCode(resp.StatusCode),
		)

		if err := renewal.loadErr(); err != nil {
			return clientCredentialRoutingError(w, err)
		}
		return clientCredentialMisconfiguredError(fmt.Errorf("upstream rejected the client credential with status %d", resp.StatusCode))
	}
}

// clientCredentialRoutingError answers routing that selected a self client
// whose credential could not be obtained, with the remedy its classification
// names: retry an outage, or contact the administrator.
func clientCredentialRoutingError(w http.ResponseWriter, err error) error {
	if errors.Is(err, remotesessions.ErrRemoteSessionUnavailable) {
		return remoteSessionUnavailableError(w, err)
	}

	return clientCredentialMisconfiguredError(err)
}

// memberAddressOutage is a member stopped by its sign-in provider's address.
func memberAddressOutage(message string, session error, address guardian.AddressFailure) memberUnavailableError {
	outage := newMemberUnavailableError(message, session)
	outage.address = address
	return outage
}

// metaMemberClientCredentialError is the member-scoped answer for a gateway
// member whose credential could not be obtained. An outage is a discovery
// failure that is not retryable: a request resolves its token map once, so an
// outage read from that map is the same on every describe attempt. Only an
// outage recorded by an exchange the attempt itself made can clear on a retry,
// and the caller that observed that exchange marks it retryable.
func metaMemberClientCredentialError(member metaMember, err error) error {
	if errors.Is(err, remotesessions.ErrStoredSignInUnreadable) {
		return newMemberSignInUnreadableError(member, reconnectAskWhoeverConnected, err)
	}
	if errors.Is(err, remotesessions.ErrRemoteSessionUnavailable) {
		if _, session := errors.AsType[*remotesessions.SessionOutageError](err); session {
			return linkedMemberOutage(member, err, "")
		}
		if address := remotesessions.OutageAddress(err); address != guardian.AddressFine {
			return memberAddressOutage(address.EndUserMessage(fmt.Sprintf("server %q", member.slug), guardian.SignInAddress), nil, address)
		}
		if remotesessions.TokenEndpointCausedOutage(err) {
			return newMemberUnavailableError(fmt.Sprintf("server %q can't get its credential because its provider isn't available right now. Retry shortly. If it keeps happening, ask your administrator", member.slug), nil)
		}
		return newMemberUnavailableError(fmt.Sprintf("server %q can't get its credential right now. Retry shortly. If it keeps happening, ask your administrator to check its sign-in provider, then contact Speakeasy support", member.slug), nil)
	}

	return &metaMemberError{message: fmt.Sprintf("server %q has a credential that is misconfigured or was rejected. Ask an admin of the server's project to fix the server's credential, then retry", member.slug)}
}

// memberSignInUnreadableError is a member whose saved sign-in can't be read; cause names the outbound session.
type memberSignInUnreadableError struct {
	memberConnectionError

	// cause is the resolution failure, which carries the outbound session.
	cause error
}

func (e memberSignInUnreadableError) Unwrap() []error {
	return []error{e.memberConnectionError, e.cause}
}

// reconnectAskWhoeverConnected asks for a reconnect when no page to do it on is known.
const reconnectAskWhoeverConnected = "Ask whoever connected it to reconnect it, then retry"

// reconnectAskUser asks the user to reconnect a member on its connect page.
func reconnectAskUser(connectURL string) string {
	return fmt.Sprintf("Ask the user to open %s to reconnect it, then retry", connectURL)
}

// memberReconnectAsk is who reconnects member and where, in the gateway's own terms.
func (g metaGateContext) memberReconnectAsk(member metaMember) string {
	if fix := g.memberFix(member); fix.agent && fix.url != "" {
		return fix.askEditorToReconnect()
	}
	if url := g.memberCallerURL(member); url != "" {
		return reconnectAskUser(url)
	}
	return reconnectAskWhoeverConnected
}

// newMemberSignInUnreadableError asks for a new sign-in: nothing stored for the member can be read.
func newMemberSignInUnreadableError(member metaMember, ask string, cause error) error {
	message := fmt.Sprintf("server %q can't use its saved sign-in anymore. %s", member.slug, ask)
	return memberSignInUnreadableError{memberConnectionError: memberConnectionError{memberCredentialError{&metaMemberError{message: message}}, mcpconnectionattempts.CodeStoredSignInUnreadable}, cause: cause}
}

// outageWaitWords is when to retry, in words: a provider can ask for minutes.
func outageWaitWords(wait time.Duration) string {
	switch {
	case wait >= 90*time.Second:
		return fmt.Sprintf("in about %d minutes", int(wait.Round(time.Minute).Minutes()))
	case wait.Round(time.Second) >= 2*time.Second:
		return fmt.Sprintf("in about %d seconds", int(wait.Round(time.Second).Seconds()))
	}
	return "shortly"
}

// linkedMemberOutage offers reconnecting only when the connect page has a Reconnect button for it.
func linkedMemberOutage(member metaMember, err error, connectURL string) error {
	if address := remotesessions.OutageAddress(err); address != guardian.AddressFine {
		return memberAddressOutage(address.EndUserMessage(fmt.Sprintf("server %q", member.slug), guardian.SignInAddress), err, address)
	}
	retry := "Retry " + outageWaitWords(remotesessions.RetryAfter(err)) + "."
	switch remotesessions.OutageKindOf(err) {
	case remotesessions.RefreshOutageTunnel:
		return newMemberUnavailableError(fmt.Sprintf("server %q can't renew its sign-in right now. %s If it keeps happening, ask your administrator to check that the server and its sign-in provider are running", member.slug, retry), err)
	case remotesessions.RefreshOutageProvider:
		fallback := "If it keeps happening, ask your administrator"
		if connectURL != "" {
			fallback = "If it keeps happening, reconnect at " + connectURL
		}
		return newMemberUnavailableError(fmt.Sprintf("server %q can't renew its sign-in because its provider isn't available right now. %s %s", member.slug, retry, fallback), err)
	case remotesessions.RefreshOutageNone:
	}
	return newMemberUnavailableError(fmt.Sprintf("server %q can't renew its sign-in right now. %s If it keeps happening, ask your administrator to contact Speakeasy support", member.slug, retry), err)
}

// withMemberConnectLink adds the member's connect page to an unreadable sign-in
// or connection outage. It cannot recover a missing gateway choice.
func withMemberConnectLink(err error, member metaMember, connectURL string) error {
	if unreadable, ok := errors.AsType[memberSignInUnreadableError](err); ok && connectURL != "" {
		return newMemberSignInUnreadableError(member, reconnectAskUser(connectURL), unreadable.cause)
	}
	if outage, ok := errors.AsType[memberUnavailableError](err); ok && outage.session != nil && connectURL != "" {
		return linkedMemberOutage(member, outage.session, connectURL)
	}
	return err
}

// memberChoiceGapError is a member the credential records no choice for, such
// as one left out of a session issued before it was connected.
type memberChoiceGapError struct{ memberCredentialError }

func (e memberChoiceGapError) Unwrap() error { return e.memberCredentialError }

const memberChoiceReauthorize = "Reconnect this gateway in your AI app to reauthorize it and choose a connection for this server."
const memberChoiceProviderInstructions = "If the connection you want is not signed in, sign in to that connection first. This does not update the current session. Then reconnect the gateway in your AI app to start a fresh sign-in before retrying."

const memberChoiceNeedsSetup = "If the connection you want is not set up, ask your administrator to finish setting up sign-in. Then reconnect the gateway in your AI app to start a fresh sign-in."

func (s *Service) memberChoiceFailureMessage(ctx context.Context, gate *metaGateContext, member metaMember, err error) string {
	if _, missing := errors.AsType[memberChoiceGapError](err); missing && gate.caller.kind == gatewayCallerPerson {
		// Code Mode hands this credential error to tools.connect rather than
		// including an unused one-time link in the dispatch failure.
		if _, code := ctx.Value(metaCodeInvocationKey{}).(*metaCodeInvocation); !code {
			if link := s.memberChoiceRecoveryURL(ctx, gate, member); link != "" {
				return fmt.Sprintf("server %q has no connection chosen for this session. Ask the user to open %s to connect and approve it, then retry.", member.slug, link)
			}
			if link, needsSetup := s.memberChoiceInitialSignIn(ctx, gate, member); link != "" {
				detail := memberChoiceProviderInstructions
				if needsSetup {
					detail += " " + memberChoiceNeedsSetup
				}
				return fmt.Sprintf("server %q has no connection chosen for this session. %s Open %s to sign in to its Authorization Server.", member.slug, detail, link)
			} else if needsSetup {
				return fmt.Sprintf("server %q has no connection chosen for this session. %s", member.slug, memberChoiceNeedsSetup)
			}
		}
		return fmt.Sprintf("server %q has no connection chosen for this session. %s", member.slug, memberChoiceReauthorize)
	}
	return memberErrorMessage(err)
}

// subjectConnectedClients returns the clients that do not hold their outbound
// credential for themselves, leaving clients untouched. The consent and
// connect flows show, connect, verify and refresh a subject's own
// connections, and nobody connects a self client: its credential is presented
// for every caller without one. A self client still claims its upstream, so
// resource derivation weighs every bound client.
func subjectConnectedClients(clients []remotesessions.Client) []remotesessions.Client {
	return slices.DeleteFunc(slices.Clone(clients), func(c remotesessions.Client) bool {
		return c.CredentialOwner == remotesessions.CredentialOwnerSelf
	})
}
