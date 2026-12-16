// OAuth authorization code exchange handlers for MCP clients. Issuer-gated
// servers (mcp_servers.user_session_issuer_id set) flow through the OAuth 2.1
// + RFC 7591 / RFC 9728 handlers in this package; toolsets without an
// issuer fall through to the legacy paths in wellknown.Resolve*.
//
// This file holds the shared types, helpers, and the WWW-Authenticate
// challenge writer. Each handler lives in its own file:
//
//   - authnchallenge_well_known.go — RFC 9728 protected-resource +
//     RFC 8414 authorization-server metadata.
//   - authnchallenge_register.go    — RFC 7591 Dynamic Client Registration.
//   - authnchallenge_authorize.go   — RFC 6749 §4.1.1 authorization endpoint.
//   - authnchallenge_idp_callback.go — Speakeasy IDP callback (private path).
//   - authnchallenge_consent.go     — consent UI + POST.
//   - authnchallenge_token.go       — RFC 6749 §4.1.3 / §6 token endpoint.
//   - authnchallenge_revoke.go      — RFC 7009 token revocation.

package mcp

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	redisCache "github.com/go-redis/cache/v9"
	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/speakeasy-api/gram/server/internal/aivendors"
	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/auth/principalcredential"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/cache"
	"github.com/speakeasy-api/gram/server/internal/constants"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/guardian"
	"github.com/speakeasy-api/gram/server/internal/mcp/mcpmetrics"
	"github.com/speakeasy-api/gram/server/internal/mcp/mcproute"
	"github.com/speakeasy-api/gram/server/internal/mcp/toolfilter"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionattempts"
	"github.com/speakeasy-api/gram/server/internal/mcpservers"
	mcpservers_repo "github.com/speakeasy-api/gram/server/internal/mcpservers/repo"
	"github.com/speakeasy-api/gram/server/internal/mv/orgaccount"
	"github.com/speakeasy-api/gram/server/internal/networkingress"
	"github.com/speakeasy-api/gram/server/internal/oautherr"
	"github.com/speakeasy-api/gram/server/internal/oauthui"
	"github.com/speakeasy-api/gram/server/internal/oauthwire"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/ratelimit"
	"github.com/speakeasy-api/gram/server/internal/remotesessions"
	"github.com/speakeasy-api/gram/server/internal/requestorigin"
	"github.com/speakeasy-api/gram/server/internal/sessiontokens"
	"github.com/speakeasy-api/gram/server/internal/urn"
	"github.com/speakeasy-api/gram/server/internal/userblock"
	"github.com/speakeasy-api/gram/server/internal/usersessions/authserver"
	"github.com/speakeasy-api/gram/server/internal/usersessions/dcr"
	usersessions_repo "github.com/speakeasy-api/gram/server/internal/usersessions/repo"
)

// EndpointRef is the cached-state addressing reference for an
// in-flight Speakeasy-as-AS authn challenge. It captures only what's needed
// to re-resolve the originating endpoint when a handler resumes a
// challenge from Redis (e.g. HandleIDPCallback after the IDP round-trip,
// or HandleConsent on POST). Keeping this as a reference rather than a
// snapshot is deliberate: downstream handlers re-resolve the endpoint
// on each entry so mutations to the underlying row (issuer change,
// visibility flip) take effect inside the 10-min challenge window.
type EndpointRef struct {
	// Set when the endpoint belongs to a custom domain, otherwise null.
	CustomDomainID uuid.NullUUID `json:"custom_domain_id"`

	// Authority pins the provider-neutral request surface, ingress, organization,
	// namespace, and origin used to mint new challenges. Zero value denotes a
	// TTL-bounded state minted before private ingress OAuth existed.
	Authority networkingress.Authority `json:"authority,omitzero"`

	// BaseURL is the externally visible base URL the challenge was minted under,
	// stamped at mint time. For custom-domain challenges this is
	// "https://<custom-domain>"; otherwise it is the server's default
	// URL (s.serverURL.String()). Always populated by new mints so
	// HandleIDPCallback can rebuild the consent redirect from cache
	// alone — the IDP callback is registered at a global URL and loses
	// the request's customdomains.Context. In-flight states minted
	// before this field landed will have BaseURL="" and fall back to
	// the server default origin until the 10-min challenge TTL elapses.
	BaseURL string `json:"base_url,omitempty"`

	// McpServerID, when valid, identifies the mcp_servers row that owns
	// this challenge. Populated when the endpoint resolves through
	// mcp_endpoints → mcp_servers.
	McpServerID uuid.NullUUID `json:"mcp_server_id"`

	// MetaMcpServerID, when valid, identifies the meta_mcp_servers row that
	// owns this challenge. Populated for meta-MCP-backed endpoints; zero
	// everywhere else. In-flight states minted before this field landed
	// simply lack it, which is safe: no meta endpoint could mint a
	// challenge before it existed.
	MetaMcpServerID uuid.NullUUID `json:"meta_mcp_server_id,omitzero"`

	// IsPublic snapshots whether the endpoint admitted an anonymous subject at
	// mint time. New states always set it; nil preserves compatibility only for
	// states minted before this field existed, which expire within the challenge
	// TTL. Re-entry rejects a visibility change before consent or token minting.
	IsPublic *bool `json:"is_public,omitempty"`

	// ToolsetID pins direct-toolset endpoints. Server/meta IDs remain the primary
	// backend identity for their endpoints. Missing alongside both server IDs
	// denotes a pre-field legacy cached state.
	ToolsetID uuid.NullUUID `json:"toolset_id,omitzero"`

	// Path of a toolset-backed endpoint.
	McpSlug string `json:"mcp_slug"`

	// RouteBase is the URL path prefix the challenge was minted under. Read
	// it through Resolve: empty means mcproute.MCP for states minted before
	// the field existed, and an unserved value fails the flow closed.
	RouteBase mcproute.Base `json:"route_base,omitempty"`

	// SharedAuthorizationServer marks a challenge or code minted by the
	// issuer's shared authorization server. BaseURL and Authority then
	// describe where the MCP resource lives rather than the request that
	// minted it, and the flow continues only on that shared authorization
	// server. False for every state minted by a per-endpoint authorization
	// server, including those minted before shared ones existed.
	SharedAuthorizationServer bool `json:"shared_authorization_server,omitempty"`

	// UseAuthenticationHost snapshots the issuer's use_authentication_host at
	// mint time. The setting moves the authorization server, and with it the
	// issuer and the host its consent page and browser binding live on, so a
	// flow continues only while the setting is unchanged. New states always
	// set it; nil preserves compatibility only for states minted before this
	// field existed, which expire within the challenge TTL.
	UseAuthenticationHost *bool `json:"use_authentication_host,omitempty"`
}

// AuthnChallengeState is the in-flight context of a single Speakeasy-as-AS authn
// challenge — the OAuth client's request, the issuer it's against, and the
// subject once it has been resolved. Stored in Redis under
// `authnChallenge:{ID}` for ~10 minutes — long enough for the user to
// round-trip through the IDP and land on /connect, short enough that
// abandoned flows don't pile up.
type AuthnChallengeState struct {
	Browser    *ChallengeBrowserBinding `json:"browser,omitempty"`
	Federation *FederatedChallenge      `json:"federation,omitempty"`
	// Preserve only non-secret login binding and retry budget through consent.
	FederatedBinding    *FederatedConsentBinding `json:"federated_binding,omitempty"`
	DelegationRetryUsed bool                     `json:"delegation_retry_used,omitempty"`
	ID                  string                   `json:"id"`
	// FlowID is the stable correlation identifier for the whole OAuth flow,
	// minted once at /authorize. Unlike ID — which idp_callback rotates to
	// rotate the Redis cache key — FlowID is preserved across the rotation
	// and copied into the UserSessionGrant so /token can log it too. Logged
	// as attr.OAuthFlowID on every handler in the flow. Empty for in-flight
	// states minted before this field landed (rolling deploy); callers treat
	// empty as "unknown" and never depend on its presence.
	FlowID              string    `json:"flow_id,omitempty"`
	UserSessionIssuerID uuid.UUID `json:"user_session_issuer_id"`
	// AuthorizerUserID is stamped only from the successful IDP callback. It is
	// kept separate from the eventual credential subject so selecting an agent
	// never makes the agent appear to have consented for itself.
	AuthorizerUserID string `json:"authorizer_user_id,omitempty"`
	// AuthorizerImpersonated preserves WorkOS support-session provenance across
	// the redirect to consent. A nil value marks legacy or unresolved state and
	// fails agent authorization closed; false is serialized after an ordinary
	// IDP callback. Impersonated humans may authorize themselves but must never
	// authorize an agent.
	AuthorizerImpersonated *bool `json:"authorizer_impersonated,omitempty"`
	// SignInID is the authorizing user's recorded sign-in; nil leaves the grant unlinked.
	SignInID *uuid.UUID `json:"sign_in_id,omitempty"`
	// FreshLoginForced marks a flow already sent back to the identity
	// provider because its sign-in was revoked, so it never loops.
	FreshLoginForced bool `json:"fresh_login_forced,omitempty"`
	// AccountSwitches counts the person's switches to another Speakeasy account; maxAccountSwitches bounds it.
	AccountSwitches int `json:"account_switches,omitempty"`
	// AgentAuthorizationTarget fixes the only policy an agent selection may
	// authorize. Older in-flight states omit it and remain self-only.
	AgentAuthorizationTarget *AgentAuthorizationTarget `json:"agent_authorization_target,omitempty"`
	Endpoint                 EndpointRef               `json:"endpoint"`
	ClientID                 string                    `json:"client_id"`
	RedirectURI              string                    `json:"redirect_uri"`
	State                    string                    `json:"state,omitempty"`
	CodeChallenge            string                    `json:"code_challenge"`
	CodeChallengeMethod      string                    `json:"code_challenge_method"`
	CSRFToken                string                    `json:"csrf_token"`
	// Subject is stamped exactly once before consent is rendered:
	// HandleAuthorize stamps `anonymous:<uuid>` for public toolsets, and
	// HandleIDPCallback stamps `user:<id>` for private toolsets. Pointer so
	// the Redis JSON can round-trip the private pre-IDP state (the URN's
	// MarshalJSON refuses to serialise a zero-value SessionSubject).
	Subject   *urn.SessionSubject `json:"subject,omitempty"`
	CreatedAt time.Time           `json:"created_at"`
	// FirstParty marks a challenge minted by the dashboard for its own user
	// (via ServeFirstPartyConnect) rather than by a DCR-registered MCP client's
	// /authorize. First-party challenges carry no ClientID/RedirectURI: the
	// consent page renders the outbound session cards so the user can link
	// outbound providers, but there is no client to approve or redirect back to
	// — completing the connections is terminal.
	FirstParty bool `json:"first_party,omitempty"`
	// BindingRefreshAttemptID survives challenge ID rotation and links the exact dashboard attachment decision.
	BindingRefreshAttemptID string `json:"binding_refresh_attempt_id,omitempty"`
	// ReauthenticateClientID keeps an explicitly requested fresh login pending until its matching OAuth callback.
	ReauthenticateClientID uuid.UUID `json:"reauthenticate_client_id,omitzero"`
	// WorkloadReconnect binds a workload-started first-party flow to its owner.
	WorkloadReconnect *WorkloadReconnectBinding `json:"workload_reconnect,omitempty"`
	// CodeReconnect binds a code-mode browser sign-in to its requesting user.
	CodeReconnect *CodeReconnectBinding `json:"code_reconnect,omitempty"`
	// AutoConnectDone records that the consent page has already sent this
	// challenge straight to an outbound provider without the user clicking
	// Connect (see maybeAutoConnect). It is a latch, not a success flag: it is
	// set before the redirect and also by an explicit disconnect, so a denied
	// or failed upstream leg — and a deliberate disconnect — return the user to
	// a page they can act on instead of bouncing them out again.
	AutoConnectDone bool `json:"auto_connect_done,omitempty"`
	// FocusServer is the gateway server a first-party connect was opened
	// for, so the consent page lands on that server's connect page. Empty
	// lands on the gateway's own page.
	FocusServer string `json:"focus_server,omitempty"`
	// ConnectPendingSignIn marks a first-party connect opened from a Platform
	// MCP server card (`setup=sign-in`): the consent page first connects the
	// server's sign-in provider when an organization admin opens it and the
	// server has none yet, so the page can offer that provider's sign-in.
	ConnectPendingSignIn bool `json:"connect_pending_sign_in,omitempty"`
}

var _ cache.CacheableObject[AuthnChallengeState] = (*AuthnChallengeState)(nil)

// CacheKey implements cache.CacheableObject.
func (a AuthnChallengeState) CacheKey() string { return "authnChallenge:" + a.ID }

// TTL implements cache.CacheableObject.
func (a AuthnChallengeState) TTL() time.Duration { return 10 * time.Minute }

// mintOriginOr returns the public origin this challenge was minted under: the
// mint-time snapshot when present, the supplied fallback otherwise.
//
// Every URL a resuming handler builds — the consent redirect and the RFC 9207
// `iss` on the authorization response — hangs off this origin rather than off
// the resuming request, because a challenge can be resumed on an origin other
// than the one it was minted under. HandleIDPCallback is mounted at the global
// server URL and carries no customdomains.Context at all, and the upstream
// outbound session login returns the user to the platform origin, so even the
// consent POST — which does carry a custom-domain context — can be serving a
// challenge minted under a different one. A client that recorded
// https://<custom-domain>/mcp/<slug> as the issuer rejects a response carrying
// the platform origin and is forbidden from displaying the error it discarded,
// so a wrong origin here surfaces as nothing at all.
//
// The fallback is per-caller because the right one differs: a handler holding
// the request's custom-domain context falls back to that origin, while
// HandleIDPCallback can only fall back to the server default. It covers states
// carrying no snapshot at all, the one case where the true mint origin is
// unrecoverable.
func (a AuthnChallengeState) mintOriginOr(fallback string) string {
	if a.Endpoint.BaseURL == "" {
		return fallback
	}
	return a.Endpoint.BaseURL
}

// UserSessionGrant is the short-lived OAuth authorization grant minted by
// HandleConsent's POST and consumed by HandleToken's authorization_code
// grant. Human grants are stored in Redis under
// `userSessionGrant:{user_session_issuer_id}:{code}`; agent authorization
// grants use `agentUserSessionGrant:{user_session_issuer_id}:{code}` so older
// binaries cannot redeem them. Both expire after ~10 minutes.
type UserSessionGrant struct {
	Code string `json:"code"`
	// FlowID carries the OAuth flow correlation identifier from the
	// AuthnChallengeState into the grant so /token can stamp it on its logs,
	// completing end-to-end correlation. Empty for grants minted before this
	// field landed (rolling deploy).
	FlowID string `json:"flow_id,omitempty"`
	// Attempt is the connection attempt this grant belongs to. Zero records nothing.
	Attempt             mcpconnectionattempts.Attempt `json:"attempt,omitzero" msgpack:",omitempty"`
	UserSessionIssuerID uuid.UUID                     `json:"user_session_issuer_id"`
	UserSessionClientID uuid.UUID                     `json:"user_session_client_id"`
	ClientID            string                        `json:"client_id"`
	RedirectURI         string                        `json:"redirect_uri"`
	CodeChallenge       string                        `json:"code_challenge"`
	CodeChallengeMethod string                        `json:"code_challenge_method"`
	Subject             urn.SessionSubject            `json:"subject"`
	// Endpoint pins new authorization codes to the exact endpoint authority
	// consented by the subject. Nil is accepted only for grants minted before
	// this field landed; authorization-code TTL bounds that compatibility window.
	Endpoint *EndpointRef `json:"endpoint,omitempty"`
	// AgentAuthorization is the final, human-approved handoff consumed by the
	// existing session lane to mint an agent-subject session.
	AgentAuthorization *AgentAuthorizationResult `json:"agent_authorization,omitempty"`
	// DesiredSessionDurationHours is the subject's consent-screen session
	// length choice. Token minting clamps it to the issuer maximum. Zero means
	// "no explicit choice" and the mint uses that maximum. Keep the JSON key
	// stable so grants survive rolling deploys.
	DesiredSessionDurationHours int `json:"session_duration_hours,omitempty"`
	// ToolSelection is the subject's consent-screen tool policy, already
	// validated against the endpoint's live tool inventory and resource-bound.
	// Nil means all tools.
	ToolSelection *toolfilter.SessionSelection `json:"tool_selection,omitempty"`
	// SignInID carries the authorizing user's sign-in to the session row.
	SignInID *uuid.UUID `json:"sign_in_id,omitempty"`
	// GatewayPolicy is cached only in the versioned gateway grant namespace.
	GatewayPolicy *toolfilter.SessionPolicy `json:"gateway_policy,omitempty"`
	// UpstreamClientPicks is the outbound OAuth client the subject chose on
	// the consent page for each MCP server offering several, keyed by server.
	// The credential this grant mints records it as its choice.
	UpstreamClientPicks map[uuid.UUID]uuid.UUID `json:"upstream_client_picks,omitempty"`
	// AuthClientPicks is the typed auth client the subject picked on the
	// consent page for each MCP server, keyed by server. The credential this
	// grant mints records it as its choice, with the client's registration in
	// UpstreamClientPicks.
	AuthClientPicks map[uuid.UUID]uuid.UUID `json:"auth_client_picks,omitempty"`
	CreatedAt       time.Time               `json:"created_at"`
}

var _ cache.CacheableObject[UserSessionGrant] = (*UserSessionGrant)(nil)

const agentAuthorizationCodePrefix = "agent-v1."

const gatewayAuthorizationCodePrefix = "gateway-v1."

const catalogAuthorizationCodePrefix = "gateway-v2."

// userSessionGrantTTL bounds authorization-code redemption.
const userSessionGrantTTL = 10 * time.Minute

// CacheKey implements cache.CacheableObject. Agent and catalogue grants use
// namespaces that older binaries cannot redeem without their restrictions.
func (g UserSessionGrant) CacheKey() string {
	return userSessionGrantCacheKey(g.UserSessionIssuerID, g.Code, g.AgentAuthorization != nil)
}

func userSessionGrantCacheKey(issuerID uuid.UUID, code string, agentAuthorization bool) string {
	prefix := "userSessionGrant:"
	if strings.HasPrefix(code, gatewayAuthorizationCodePrefix) {
		prefix = "gatewayUserSessionGrant:"
	} else if strings.HasPrefix(code, catalogAuthorizationCodePrefix) {
		prefix = "gatewayCatalogGrant:"
	}
	if agentAuthorization {
		prefix = "agentUserSessionGrant:"
	}
	return prefix + issuerID.String() + ":" + code
}

// TTL implements cache.CacheableObject. 10 minutes is the standard OAuth code
// lifetime — enough for a slow round trip from the MCP client to /token, short
// enough to limit exposure if the code leaks.
func (g UserSessionGrant) TTL() time.Duration { return userSessionGrantTTL }

// errIssuerGateOrgLookup marks the post-validation operational path in
// validateUserSessionToken: the bearer token itself was accepted but the
// endpoint's organization could not be described, so the resulting 401 is
// not a credential rejection.
var (
	errIssuerGateOrgLookup        = errors.New("describe organization for issuer-gated endpoint")
	errAgentSessionCredentialLoad = errors.New("load agent session credential")
)

// errIssuerGateCallerProfile marks an operational lookup failure while preparing
// a caller assertion, after the session subject has already been validated.
var errIssuerGateCallerProfile = errors.New("resolve caller assertion user profile")

// errCredentialRejected marks a rejection the presented credential itself
// earned: a bad signature, the wrong audience, an expired or revoked token, a
// session row that is gone, or a principal whose admission has been withdrawn.
// It is what makes the invalid_token challenge opt-in. A failure on Speakeasy's side
// — an unreachable revocation store, a policy read that never returned —
// leaves it unset, so the client is told to retry rather than to throw a live
// credential away.
var errCredentialRejected = errors.New("credential rejected")

// errUnsupportedSessionSubject marks a session subject kind that parses but
// that this path cannot describe as a caller. It is an error rather than a
// fallback because a context with no actor reads to authz.Engine as an
// authenticated session belonging to nobody.
var errUnsupportedSessionSubject = errors.New("session subject kind cannot be described as a caller")

// The gram.oauth.failure_reason values the issuer gate emits on its rejection
// logs and on the mcp.request.rejected counter, beyond the bearer-token
// classification issuerGateFailureReason produces. Together they are a closed
// set, so the metric dimension stays bounded.
const (
	// issuerGateReasonNoCredentials: no bearer token was presented at all,
	// which is every client's first unauthenticated handshake probe and every
	// scanner hit on a gated endpoint. Delineated from bad-credential
	// rejections because it is by far the largest 401 population and would
	// otherwise swamp the rejected share.
	issuerGateReasonNoCredentials = "no_credentials"

	// issuerGateReasonRevocationUnavailable: the revocation store could not
	// answer, so the request failed closed without judging the credential.
	// Labeled apart from a bad token so an outage does not read as a spike of
	// bad credentials.
	issuerGateReasonRevocationUnavailable = "revocation_check_unavailable"

	// issuerGateReasonInvalidRemoteSession: the bearer token was accepted but
	// a required upstream outbound session for the issuer is missing or
	// unusable, so the runtime challenged the client to reconnect.
	issuerGateReasonInvalidRemoteSession = "invalid_remote_session"

	// issuerGateReasonRemoteSessionUnavailable: the bearer token was accepted
	// but a required outbound token could not be refreshed for a reason that
	// clears on its own, so the runtime answered 503 for the client to retry.
	// Separate from invalid_remote_session so an upstream outage does not read
	// as a wave of users needing to reconnect.
	issuerGateReasonRemoteSessionUnavailable = "remote_session_unavailable"

	// issuerGateReasonRemoteSessionMisconfigured: the bearer token was accepted
	// but a required outbound token could not be refreshed because the issuer
	// or client configuration is broken, which only an administrator repairs.
	issuerGateReasonRemoteSessionMisconfigured = "remote_session_misconfigured"

	// issuerGateReasonClientCredentialMisconfigured: the bearer token was
	// accepted but the outbound credential a self client holds for itself
	// could not be obtained, which only an administrator repairs. Separate
	// from remote_session_misconfigured because no caller connects that
	// credential, so the answer carries no challenge.
	issuerGateReasonClientCredentialMisconfigured = "client_credential_misconfigured"

	// issuerGateReasonRemoteSessionResolveFailed: the bearer token was
	// accepted but resolving the upstream outbound session failed with a 500.
	// Only the connection row carries it; it is not counted as a rejection.
	issuerGateReasonRemoteSessionResolveFailed = "remote_session_resolve_failed"
)

// The texts the issuer gate returns when the bearer token was accepted but a
// required upstream outbound session cannot be used. Each doubles as an RFC 6750
// error_description, so it must stay printable ASCII without '"' or '\'.
const (
	// remoteSessionReconnectDescription tells the user the outbound grant is
	// gone and that authorizing the MCP server again reconnects it.
	remoteSessionReconnectDescription = "The Authorization Server connection for this MCP server is missing or expired. Reauthorize the MCP server to reconnect it."

	// remoteSessionMisconfiguredDescription tells the user that reconnecting
	// cannot help and who can.
	remoteSessionMisconfiguredDescription = "The Authorization Server connection for this MCP server is misconfigured. Contact the MCP server administrator."

	// selfClientMisconfiguredDescription tells the caller that the
	// credential the MCP server presents upstream on everyone's behalf cannot
	// be used, which nothing the caller does repairs.
	selfClientMisconfiguredDescription = "The credential this MCP server uses is misconfigured or was rejected by the resource behind it. Contact the MCP server administrator."

	// remoteSessionUnavailableMessage tells the client the failure is
	// temporary and the request can be retried unchanged.
	remoteSessionUnavailableMessage = "This MCP server can't get the credential it needs right now. Retry shortly. If it keeps happening, ask your administrator."
)

func issuerGateFailureReason(err error) string {
	switch {
	case errors.Is(err, errTokenHostMismatch), errors.Is(err, errSharedTokenIssuerMismatch):
		return issuerGateReasonIssuerMismatch
	case errors.Is(err, errIssuerGateOrgLookup):
		return "org_lookup_failed"
	case errors.Is(err, errIssuerGateIssuerLookup):
		return "issuer_lookup_failed"
	case errors.Is(err, errIssuerGateCallerProfile):
		return "caller_profile_unavailable"
	case errors.Is(err, errToolSelectionResourceMismatch):
		return "tool_selection_resource_mismatch"
	case errors.Is(err, errToolSelectionLoad):
		return "tool_selection_load_failed"
	case errors.Is(err, errSessionLivenessLoad):
		return "session_liveness_load_failed"
	case errors.Is(err, errAgentSessionCredentialLoad):
		return "agent_session_load_failed"
	case errors.Is(err, errWorkloadSessionCredentialLoad):
		return "workload_session_load_failed"
	case errors.Is(err, errWorkloadSessionAdmissionLoad):
		return "workload_admission_load_failed"
	case errors.Is(err, sessiontokens.ErrRevocationUnavailable):
		return issuerGateReasonRevocationUnavailable
	case errors.Is(err, errAgentOwnerCannotConnect):
		return issuerGateReasonAgentOwnerCannotConnect
	case errors.Is(err, errWorkloadSessionOutOfReach):
		return issuerGateReasonWorkloadSessionOutOfReach
	case errors.Is(err, errServesPeopleOnly):
		return servesPeopleOnlyReason
	case errors.Is(err, errOrganizationDisabled):
		return issuerGateReasonOrganizationDisabled
	case credentialCheckFault(err):
		return "credential_check_failed"
	default:
		return issuerGateReasonInvalidBearerToken
	}
}

// AgentOwnerCannotConnectMessage tells an agent's runtime why it was
// refused when the agent's own grants are not what is missing.
const AgentOwnerCannotConnectMessage = "this agent's owner cannot connect to this MCP server; an agent can only use the servers its owner can use"

// issuerGateCheckUnavailableMessage answers a credential check that could not finish.
const issuerGateCheckUnavailableMessage = "Speakeasy can't check your access right now. Retry shortly. If it keeps happening, ask your administrator to contact Speakeasy support."

// issuerGateCheckUnavailable reports a credential never judged; a gone row is an answer, not an outage.
func issuerGateCheckUnavailable(ctx context.Context, err error) bool {
	if errors.Is(err, errCredentialRejected) || errors.Is(err, pgx.ErrNoRows) {
		return false
	}
	// The caller's own deadline is no outage.
	if ctx.Err() == nil && oops.IsInfrastructureFailure(err) {
		return true
	}
	return errors.Is(err, sessiontokens.ErrRevocationUnavailable)
}

// credentialCheckFault reports a credential check that failed on our side without judging it.
func credentialCheckFault(err error) bool {
	if err == nil || errors.Is(err, errCredentialRejected) {
		return false
	}
	if oops.IsStoreFailure(err) || errors.Is(err, errWorkloadSessionAdmissionLoad) {
		return true
	}
	shareable, ok := errors.AsType[*oops.ShareableError](err)
	return ok && shareable.Code == oops.CodeUnexpected
}

// issuerGateReasonWorkloadSessionOutOfReach: a live workload session minted
// for all of its issuer's MCP servers was presented to one it does not reach.
const issuerGateReasonWorkloadSessionOutOfReach = "workload_session_out_of_reach"

// issuerGateReasonAgentOwnerCannotConnect: an agent's credential was refused
// a server because the agent's owner cannot connect to it.
const issuerGateReasonAgentOwnerCannotConnect = "agent_owner_cannot_connect"

// issuerGateReasonInvalidBearerToken: the presented bearer token was judged
// unusable — bad signature, expired, revoked, wrong audience, or its principal
// is no longer admitted.
const issuerGateReasonInvalidBearerToken = "invalid_bearer_token"

// errOrganizationDisabled marks a session refused because staff disabled its
// organization.
var errOrganizationDisabled = errors.New("organization is disabled")

// issuerGateReasonOrganizationDisabled: the token is valid but staff disabled
// its organization.
const issuerGateReasonOrganizationDisabled = "organization_disabled"

// issuerGateReasonOrganizationMismatch: an organization refused a caller
// authenticated to another organization.
const issuerGateReasonOrganizationMismatch = "organization_mismatch"

// userSessionLastUsedCutoff coalesces the last_used_at stamp: a session records
// at most one write per window regardless of request volume. Every other
// request matches no rows and costs one index probe. The window is therefore
// also the resolution of the liveness readout — "used 4m ago" is accurate to
// within this much.
const userSessionLastUsedCutoff = 5 * time.Minute

// touchUserSessionLastUsed records that a validated session just carried a
// request. Best-effort by design: this runs on the per-request MCP auth path,
// where a bookkeeping write must never turn a good credential into a failed
// call, so a failure is logged and swallowed.
func (s *Service) touchUserSessionLastUsed(ctx context.Context, endpoint *ResolvedMcpEndpoint, jti string) {
	// A consent page's id names no stored session, so there is nothing to stamp.
	if jti == "" || strings.HasPrefix(jti, consentSessionIDPrefix) {
		return
	}

	now := time.Now()
	err := usersessions_repo.New(s.db).TouchUserSessionLastUsed(ctx, usersessions_repo.TouchUserSessionLastUsedParams{
		NowTs:               pgtype.Timestamptz{Time: now, Valid: true, InfinityModifier: pgtype.Finite},
		ProjectID:           endpoint.ProjectID,
		OrganizationID:      endpoint.OrganizationID,
		UserSessionIssuerID: endpoint.UserSessionIssuerID,
		Jti:                 jti,
		UsedCutoff:          pgtype.Timestamptz{Time: now.Add(-userSessionLastUsedCutoff), Valid: true, InfinityModifier: pgtype.Finite},
	})
	if err != nil {
		s.logger.WarnContext(ctx, "failed to stamp user session last_used_at", attr.SlogError(err))
	}
}

// validateUserSessionToken delegates the JWT verify + revocation check to
// usersessions.Signer.ValidateBearer, then — for user / API-key subjects —
// stamps a contextvalues.AuthContext scoped to the endpoint's org/project.
// A nil subject means "not authenticated as a user session"; the returned
// error carries the reason (bad signature, expired/notBefore, audience
// mismatch, jti revoked, unparseable subject URN) when a token was presented
// and rejected, and is nil when no token was presented at all — so the caller
// can log a real rejection without logging the no-credentials handshake probe.
// One non-rejection error shares this return: a token that validated fine but
// whose org lookup failed wraps errIssuerGateOrgLookup, letting the caller
// label it as an operational failure rather than a bad credential.
//
// Anonymous subjects deliberately leave the AuthContext unset (non-nil
// subject, no AuthContext). The request belongs to no known principal, so
// stamping the endpoint's org as ActiveOrganizationID would misrepresent
// the caller as a member of that org. Downstream code on the public
// path reads org/project off the resolved endpoint directly, the same
// way it does for unauthenticated public-endpoint traffic. The OAuth client
// id is still stamped for them — an anonymous session is anonymous in its
// principal, not in the client that registered for it.
//
// SessionID is populated for non-anonymous subjects so
// authz.Engine.ShouldEnforce / PrepareContext treat the request as a real
// authenticated session. AccountType is retained as session metadata but does
// not control RBAC enforcement.
//
// The bool reports whether the session came from a refreshable grant, which
// is what lets a client recover from invalid_token through its refresh token
// and, failing that, a new authorization.
func (s *Service) validateUserSessionToken(ctx context.Context, token, baseURL string, endpoint *ResolvedMcpEndpoint) (_ context.Context, _ *urn.SessionSubject, _ *toolfilter.SessionPolicy, _ bool, err error) {
	sessionOfIssuer := false
	defer func() {
		if err != nil && sessionOfIssuer {
			err = sessionOfIssuerError{err}
		}
	}()
	if token == "" {
		return ctx, nil, nil, false, nil
	}
	audiences, err := endpoint.userSessionAudiences(baseURL)
	if err != nil {
		return ctx, nil, nil, false, err
	}
	session, acceptedAudience, err := validateUserSessionBearerAudiences(ctx, s.userSessionSigner, s.chatSessionsManager, token, audiences)
	if err != nil {
		// A revocation store that could not answer judged nothing; everything
		// else here is the token failing on its own merits.
		if errors.Is(err, sessiontokens.ErrRevocationUnavailable) {
			return ctx, nil, nil, false, fmt.Errorf("validate user-session bearer: %w", err)
		}
		return ctx, nil, nil, false, fmt.Errorf("%w: validate user-session bearer: %w", errCredentialRejected, err)
	}
	// The issuer-scoped audiences of a per-endpoint authorization server are
	// shared across hosts, so their tokens are bound to the host that minted
	// them. A token on the exact resource audience is already bound to this
	// host, and one on the audience naming all of the issuer's MCP servers is
	// bound to its shared authorization server; both are checked against that
	// server instead.
	sharedResourceSession := false
	switch acceptedAudience {
	case userSessionAudienceCurrent:
		if err := s.checkPerEndpointTokenHost(ctx, session, endpoint, baseURL); err != nil {
			return ctx, nil, nil, false, fmt.Errorf("%w: %w", errCredentialRejected, err)
		}
	case userSessionAudienceResource:
		sharedResourceSession, err = s.checkSharedResourceSession(ctx, session, endpoint, baseURL)
		if err != nil {
			return ctx, nil, nil, false, err
		}
		// Its issuer names this endpoint's sign-in.
		sessionOfIssuer = sharedResourceSession
	case userSessionAudienceIssuerMCPServers:
		if err := s.checkIssuerMCPServersSession(ctx, session, endpoint); err != nil {
			return ctx, nil, nil, false, err
		}
	}
	// A gateway that serves people only refuses machine callers here, before
	// session state is read.
	if kind := session.Subject().Kind; !endpoint.gatewayKind().admitsMachineCallers() && kind != urn.SessionSubjectKindUser {
		if kind == urn.SessionSubjectKindAgent || kind == urn.SessionSubjectKindWorkload {
			subject := session.Subject()
			return ctx, nil, nil, false, fmt.Errorf("%w: %w", errCredentialRejected, &peopleOnlyError{subject: &subject})
		}
		return ctx, nil, nil, false, fmt.Errorf("%w: the organization gateway accepts user sessions only", errCredentialRejected)
	}
	if endpoint.IsProjectGateway() && session.Subject().Kind == urn.SessionSubjectKindAnonymous {
		return ctx, nil, nil, false, fmt.Errorf("%w: the project gateway does not accept anonymous sessions", errCredentialRejected)
	}

	// The consent-screen tool selection loads for every subject kind —
	// including anonymous, which early-returns below before AuthContext is
	// stamped. Load failures fail closed: a policy-store outage must never
	// widen a restrictive session to all tools.
	policy, err := s.loadSessionPolicy(ctx, endpoint, session.JTI())
	sessionOfIssuer = sessionOfIssuer || policy.found
	if err != nil {
		return ctx, nil, nil, false, fmt.Errorf("%w: %w", errToolSelectionLoad, err)
	}
	if !policy.rowConfirmed {
		if err := s.requireLiveSession(ctx, endpoint, session.JTI()); err != nil {
			if errors.Is(err, errSessionPolicyGone) {
				return ctx, nil, nil, false, fmt.Errorf("%w: %w", errCredentialRejected, err)
			}
			return ctx, nil, nil, false, fmt.Errorf("%w: %w", errSessionLivenessLoad, err)
		}
	}
	toolSelection, sessionRefreshable := policy.selection, policy.refreshable
	if toolSelection != nil && !endpointAcceptsToolSelectionResource(endpoint, toolSelection.Resource) {
		// Issuer-scoped tokens are portable across endpoints sharing the
		// issuer; a selection consented on endpoint A must not authorize
		// same-named tools on endpoint B. Reject into reauth.
		return ctx, nil, nil, false, errToolSelectionResourceMismatch
	}

	subject := session.Subject()
	newCtx, err := s.contextForSessionSubject(ctx, endpoint, subject, session.JTI(), session.ClientID())
	if err != nil {
		return ctx, nil, nil, false, err
	}
	if subject.Kind == urn.SessionSubjectKindAgent {
		row, qerr := usersessions_repo.New(s.db).GetUserSessionPrincipalCredentialByJTI(ctx, usersessions_repo.GetUserSessionPrincipalCredentialByJTIParams{
			UserSessionIssuerID: endpoint.UserSessionIssuerID,
			Jti:                 session.JTI(),
		})
		if qerr != nil {
			if errors.Is(qerr, pgx.ErrNoRows) {
				return ctx, nil, nil, false, oops.C(oops.CodeUnauthorized)
			}
			return ctx, nil, nil, false, fmt.Errorf("%w: %w", errAgentSessionCredentialLoad, qerr)
		}
		credential, cerr := loadAgentSessionCredential(endpoint, subject, row.SubjectUrn, row.OrganizationID, row.AuthorizerUserID, row.DelegatedGrants, row.DelegatedGrantsVersion)
		if cerr != nil {
			return ctx, nil, nil, false, cerr
		}
		newCtx, err = s.admitAgentSession(newCtx, endpoint, subject, credential)
		if err != nil {
			return ctx, nil, nil, false, err
		}
	}
	if subject.Kind == urn.SessionSubjectKindWorkload {
		row, qerr := usersessions_repo.New(s.db).GetUserSessionPrincipalCredentialByJTI(ctx, usersessions_repo.GetUserSessionPrincipalCredentialByJTIParams{
			UserSessionIssuerID: endpoint.UserSessionIssuerID,
			Jti:                 session.JTI(),
		})
		if qerr != nil {
			// The session row is gone: revoked, or never ours.
			if errors.Is(qerr, pgx.ErrNoRows) {
				return ctx, nil, nil, false, fmt.Errorf("%w: %w", errCredentialRejected, oops.C(oops.CodeUnauthorized))
			}
			return ctx, nil, nil, false, fmt.Errorf("%w: %w", errWorkloadSessionCredentialLoad, qerr)
		}
		if row.UserSessionClientID.Valid {
			client, clientErr := usersessions_repo.New(s.db).GetUserSessionClientByID(ctx, usersessions_repo.GetUserSessionClientByIDParams{
				ID: row.UserSessionClientID.UUID, ProjectID: endpoint.ProjectID, OrganizationID: endpoint.OrganizationID,
			})
			if clientErr != nil && !errors.Is(clientErr, pgx.ErrNoRows) {
				return ctx, nil, nil, false, fmt.Errorf("%w: %w", errWorkloadSessionCredentialLoad, clientErr)
			}
			if clientErr != nil || client.UserSessionIssuerID != endpoint.UserSessionIssuerID || obsoleteRuntimeOAuthClient(&client) {
				return ctx, nil, nil, false, fmt.Errorf("%w: workload client registration is no longer eligible", errCredentialRejected)
			}
		}
		reach := workloadSessionReachResource
		var credential workloadSessionCredential
		var cerr error
		if acceptedAudience == userSessionAudienceIssuerMCPServers {
			// checkIssuerMCPServersSession stamped the issuer's shared
			// authorization server.
			reach = workloadSessionReachIssuer
			credential, cerr = loadIssuerWorkloadSessionCredential(endpoint.OrganizationID, endpoint.sharedAuthorizationServer.projectID, subject, row.SubjectUrn, row.OrganizationID, row.DelegatedGrants, row.DelegatedGrantsVersion)
		} else {
			credential, cerr = loadWorkloadSessionCredential(endpoint, subject, row.SubjectUrn, row.OrganizationID, row.DelegatedGrants, row.DelegatedGrantsVersion)
		}
		if cerr != nil {
			return ctx, nil, nil, false, fmt.Errorf("%w: %w", errCredentialRejected, cerr)
		}
		newCtx, err = s.admitWorkloadSession(newCtx, endpoint.OrganizationID, subject, credential)
		if err != nil {
			return ctx, nil, nil, false, err
		}
		newCtx, err = s.requireWorkloadSessionAuthorization(newCtx, endpoint, reach)
		if err != nil {
			return ctx, nil, nil, false, err
		}
		newCtx = withWorkloadSessionReach(newCtx, reach)
	}
	if subject.Kind == urn.SessionSubjectKindWorkload {
		agentID, ok := authz.AdmittedWorkloadAgent(newCtx)
		if !ok {
			return ctx, nil, nil, false, fmt.Errorf("%w: workload admission has no agent principal", errCredentialRejected)
		}
		newCtx = s.identityValidator.StampValidatedWorkloadSession(newCtx, session, agentID)
	} else {
		newCtx = s.identityValidator.StampValidatedSession(newCtx, session)
	}
	// Only the token endpoint's authorization-code grants carry a refresh
	// token: the issuer-scoped sessions of a per-endpoint authorization
	// server, which validate against the issuer audience, and the
	// resource-bound sessions of a shared one. ID-JAG and workload sessions are
	// minted for the exact resource or for all of the issuer's MCP servers,
	// and have none.
	refreshable := false
	switch acceptedAudience {
	case userSessionAudienceCurrent:
		refreshable = true
	case userSessionAudienceResource:
		refreshable = sharedResourceSession && sessionRefreshable
	case userSessionAudienceIssuerMCPServers:
		refreshable = false
	}
	return newCtx, &subject, toolSelection, refreshable, nil
}

// sessionOfIssuerError marks a refusal of a session known to belong to the endpoint's issuer.
type sessionOfIssuerError struct{ error }

func (e sessionOfIssuerError) Unwrap() error { return e.error }

type userSessionBearerAudiences struct {
	// Resource is the endpoint's exact RFC 8707 resource.
	Resource string

	// Current is the endpoint's issuer-scoped audience.
	Current string

	// IssuerMCPServers names every MCP server of the endpoint's issuer, the
	// audience its shared authorization server mints for a grant naming no
	// resource.
	IssuerMCPServers string
}

// userSessionAudiences are the audiences a session minted for this endpoint's sign-in carries.
func (e *ResolvedMcpEndpoint) userSessionAudiences(baseURL string) (userSessionBearerAudiences, error) {
	resource, err := e.RootURL(baseURL)
	if err != nil {
		return userSessionBearerAudiences{}, fmt.Errorf("build user-session resource audience: %w", err)
	}
	return userSessionBearerAudiences{
		Resource:         resource,
		Current:          e.AudienceURN,
		IssuerMCPServers: urn.NewUserSessionIssuerMCPServers(e.UserSessionIssuerID).String(),
	}, nil
}

// accepted is which of these a token's single audience is; validateUserSessionBearerAudiences decides admission.
func (a userSessionBearerAudiences) accepted(audience []string) (userSessionAcceptedAudience, bool) {
	if len(audience) != 1 || audience[0] == "" {
		return 0, false
	}
	switch audience[0] {
	case a.Resource:
		return userSessionAudienceResource, true
	case a.Current:
		return userSessionAudienceCurrent, true
	case a.IssuerMCPServers:
		return userSessionAudienceIssuerMCPServers, true
	}
	return 0, false
}

type userSessionAcceptedAudience uint8

const (
	userSessionAudienceResource userSessionAcceptedAudience = iota
	userSessionAudienceCurrent
	userSessionAudienceIssuerMCPServers
)

// validateUserSessionBearerAudiences applies the audience order: exact
// endpoint resource first, current issuer-scoped audience second, then the
// audience naming all of the issuer's MCP servers. It falls through only on an
// audience mismatch; every other validation failure is final.
func validateUserSessionBearerAudiences(
	ctx context.Context,
	signer *sessiontokens.Signer,
	revocation sessiontokens.RevocationChecker,
	token string,
	audiences userSessionBearerAudiences,
) (sessiontokens.ValidatedSession, userSessionAcceptedAudience, error) {
	session, err := signer.ValidateExactAudienceBearer(ctx, token, audiences.Resource, revocation)
	if err == nil {
		return session, userSessionAudienceResource, nil
	}
	if !errors.Is(err, jwt.ErrTokenInvalidAudience) {
		return sessiontokens.ValidatedSession{}, userSessionAudienceResource, fmt.Errorf("validate resource audience: %w", err)
	}

	session, currentErr := signer.ValidateBearer(ctx, token, audiences.Current, revocation)
	if currentErr == nil {
		return session, userSessionAudienceCurrent, nil
	}
	if !errors.Is(currentErr, jwt.ErrTokenInvalidAudience) {
		return sessiontokens.ValidatedSession{}, userSessionAudienceCurrent, fmt.Errorf("validate current audience: %w", currentErr)
	}

	session, issuerErr := signer.ValidateExactAudienceBearer(ctx, token, audiences.IssuerMCPServers, revocation)
	if issuerErr == nil {
		return session, userSessionAudienceIssuerMCPServers, nil
	}
	if !errors.Is(issuerErr, jwt.ErrTokenInvalidAudience) {
		return sessiontokens.ValidatedSession{}, userSessionAudienceIssuerMCPServers, fmt.Errorf("validate issuer MCP servers audience: %w", issuerErr)
	}
	// The token names none of this endpoint's audiences. Reported as the
	// issuer-scoped mismatch, which is what most such tokens were meant for.
	return sessiontokens.ValidatedSession{}, userSessionAudienceCurrent, fmt.Errorf("validate current audience: %w", currentErr)
}

// sessionAuthContext is the AuthContext a session acts under in an
// organization, before its subject is stamped: the organization's metadata,
// the project when there is one, and the session id when there is one. No
// session acts under a disabled organization: the error then wraps
// errCredentialRejected and errOrganizationDisabled.
func (s *Service) sessionAuthContext(ctx context.Context, organizationID string, projectID *uuid.UUID, sessionID string) (*contextvalues.AuthContext, error) {
	orgMetadata, err := orgaccount.Describe(ctx, s.logger, s.orgsRepo, s.billingRepository, organizationID)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", errIssuerGateOrgLookup, err)
	}
	if orgMetadata.DisabledAt.Valid {
		s.logger.WarnContext(ctx, "refused session for disabled organization",
			attr.SlogEvent("organization_disabled_request_refused"),
			attr.SlogReason("mcp_session"),
			attr.SlogOrganizationID(organizationID),
		)
		return nil, fmt.Errorf("%w: %w", errCredentialRejected, errOrganizationDisabled)
	}
	authCtx := &contextvalues.AuthContext{
		ActiveOrganizationID:  organizationID,
		ProjectID:             projectID,
		UserID:                "",
		ExternalUserID:        "",
		APIKeyID:              "",
		APIKeyName:            "",
		OrgWidePluginHooksKey: false,
		SessionID:             nil,
		OrganizationSlug:      orgMetadata.Slug,
		Email:                 nil,
		AccountType:           orgMetadata.GramAccountType,
		HasActiveSubscription: orgMetadata.HasActiveSubscription,
		Whitelisted:           orgMetadata.Whitelisted,
		ProjectSlug:           nil,
		APIKeyScopes:          nil,
		IsAdmin:               false,
		SupportOrganizationID: "",
	}
	if sessionID != "" {
		authCtx.SessionID = &sessionID
	}
	return authCtx, nil
}

// consentSessionIDPrefix starts the session id consent-time checks pass to
// contextForSessionSubject; no stored session has one.
const consentSessionIDPrefix = "consent:"

// contextForSessionSubject stamps the request context for a resolved session
// subject: the OAuth client id when known, and — for non-anonymous subjects —
// the endpoint-org AuthContext that downstream RBAC and telemetry read.
// Anonymous subjects deliberately get no AuthContext: the request belongs to
// no known principal, so stamping the endpoint's org would misrepresent the
// caller as a member.
//
// sessionID feeds AuthContext.SessionID so authz.Engine.ShouldEnforce /
// PrepareContext treat the request as a real authenticated session; the
// issuer gate passes the JWT's JTI, consent-time enumeration passes a
// challenge-derived pseudo id. An org lookup failure wraps
// errIssuerGateOrgLookup so callers can label it operational rather than a
// bad credential.
func (s *Service) contextForSessionSubject(
	ctx context.Context,
	endpoint *ResolvedMcpEndpoint,
	subject urn.SessionSubject,
	sessionID string,
	oauthClientID string,
) (context.Context, error) {
	if oauthClientID != "" {
		ctx = contextvalues.SetOAuthClientID(ctx, oauthClientID)
	}

	// Stamped for every persisted subject kind, anonymous included: liveness
	// describes the connection. Authorization-code completion passes no session
	// id because no row exists yet.
	if sessionID != "" {
		s.touchUserSessionLastUsed(ctx, endpoint, sessionID)
	}

	if subject.Kind == urn.SessionSubjectKindAnonymous {
		return ctx, nil
	}

	// An organization gateway belongs to no project; its members carry their
	// own into every check.
	var projectID *uuid.UUID
	if id := endpoint.ProjectID; id != uuid.Nil {
		projectID = &id
	}
	authCtx, err := s.sessionAuthContext(ctx, endpoint.OrganizationID, projectID, sessionID)
	if err != nil {
		return nil, err
	}
	switch subject.Kind {
	case urn.SessionSubjectKindUser:
		// A user staff blocked from the platform loses every MCP session and
		// grant at once: access tokens, consent, refresh and ID-JAG all stamp
		// the subject here.
		blocked, err := s.sessions.IsUserBlocked(ctx, subject.ID)
		if err != nil {
			return nil, fmt.Errorf("session subject block state: %w", err)
		}
		if blocked {
			userblock.LogRefusal(ctx, s.logger, "mcp_session", subject.ID)
			return nil, fmt.Errorf("%w: %w", errCredentialRejected, userblock.ErrBlocked)
		}
		authCtx.UserID = subject.ID
		// Resolve the validated Speakeasy subject through the session manager's
		// cached database profile. Request-authentication profile values may
		// belong to a different user.
		needsProfile, err := s.endpointNeedsCallerProfile(ctx, endpoint)
		if err != nil {
			return nil, err
		}
		if needsProfile {
			profile, _, err := s.sessions.GetUserInfo(ctx, subject.ID)
			if err != nil {
				return nil, fmt.Errorf("%w: %w", errIssuerGateCallerProfile, err)
			}
			if profile == nil || profile.UserID != subject.ID {
				return nil, fmt.Errorf("%w: %w: profile does not match session subject", errCredentialRejected, errIssuerGateCallerProfile)
			}
			authCtx.Email = &profile.Email
		}
		return contextvalues.WithAuthenticatedActor(
			ctx, authCtx, urn.NewPrincipal(urn.PrincipalTypeUser, subject.ID),
		), nil
	case urn.SessionSubjectKindAPIKey:
		authCtx.APIKeyID = subject.ID
		return contextvalues.WithLegacyAPIKeyAuthorization(ctx, authCtx), nil
	case urn.SessionSubjectKindAgent:
		return contextvalues.WithAuthenticatedActor(
			ctx, authCtx, urn.NewPrincipal(urn.PrincipalTypeAgent, subject.ID),
		), nil
	case urn.SessionSubjectKindAnonymous:
		// Unreachable: anonymous subjects return ctx untouched above. Listed
		// for exhaustiveness so the linter doesn't flag the switch.
		return ctx, nil
	case urn.SessionSubjectKindWorkload:
		workloadIssuerID, externalSubject, workloadErr := subject.Workload()
		if workloadErr != nil {
			return nil, fmt.Errorf("%w: %w", errUnsupportedSessionSubject, workloadErr)
		}
		// The actor carries the whole identity, as for an agent. What the
		// machine may do comes from the agent assigned to it, resolved during
		// admission rather than here.
		return contextvalues.WithAuthenticatedActor(
			ctx, authCtx, urn.NewWorkloadPrincipal(workloadIssuerID, externalSubject),
		), nil
	}
	return ctx, oops.C(oops.CodeUnauthorized)
}

func (s *Service) endpointNeedsCallerProfile(ctx context.Context, endpoint *ResolvedMcpEndpoint) (bool, error) {
	// Meta dispatch can select a private tunneled member after authentication.
	if endpoint.MetaMcpServerID.Valid {
		return true, nil
	}
	if endpoint.IsPublic || !endpoint.McpServerID.Valid || endpoint.ToolsetID.Valid {
		return false, nil
	}
	server, err := mcpservers_repo.New(s.db).GetMCPServerByIDAndProjectID(ctx, mcpservers_repo.GetMCPServerByIDAndProjectIDParams{
		ID: endpoint.McpServerID.UUID, ProjectID: endpoint.ProjectID,
	})
	if err != nil {
		return false, fmt.Errorf("%w: resolve destination: %w", errIssuerGateCallerProfile, err)
	}
	return server.TunneledMcpServerID.Valid && server.Visibility == mcpservers.VisibilityPrivate, nil
}

// issuerGateScope is the one OAuth scope an MCP Sign-In issuer advertises and
// grants: connecting to the MCP server. It carries the RBAC scope's name
// because that is what the token lets its holder attempt; RBAC still decides
// each request, and the token itself carries no scope.
//
// Advertising it gives clients a scope to request (MCP authorization "Scope
// Selection Strategy") and an enterprise IdP a scope to write ID-JAG policy
// against. The token endpoint accepts and ignores any requested scope, so
// clients that ask for something else still sign in.
const issuerGateScope = string(authz.ScopeMCPConnect)

// issuerGateScopesSupported is the scopes_supported list of the RFC 9728 and
// RFC 8414 documents an MCP Sign-In issuer serves.
var issuerGateScopesSupported = []string{issuerGateScope}

// AuthenticateChallengeHeader builds the WWW-Authenticate value (RFC 9728
// §5.3, RFC 6750 §3): `Bearer resource_metadata="<protectedResourceURL>",
// scope="mcp:connect"`, for the 401s this server raises itself.
func AuthenticateChallengeHeader(protectedResourceURL string) string {
	return resourceMetadataChallengeHeader(protectedResourceURL) + fmt.Sprintf(`, scope="%s"`, issuerGateScope)
}

// resourceMetadataChallengeHeader is the challenge with only the RFC 9728
// resource_metadata attribute. It names no scope, so it fits denials that a
// new MCP Sign-In token cannot resolve: an insufficient_scope 403, and an
// upstream 401/403 the remote-MCP proxy relays. Clients that do re-authorize
// still find mcp:connect in scopes_supported.
func resourceMetadataChallengeHeader(protectedResourceURL string) string {
	return fmt.Sprintf(`Bearer resource_metadata="%s"`, protectedResourceURL)
}

// WriteAuthenticateChallenge sets the WWW-Authenticate header and returns an
// oops.CodeUnauthorized error. The 401 status and response body come from
// the oops error middleware; the helper owns only the header.
//
// Callers build the URL — the canonical RFC 9728 path is
// `<base>/.well-known/oauth-protected-resource/<routeBase>/<slug>`, which is
// exactly what a spec-compliant client constructs from a resource URL of
// `<base>/<routeBase>/<slug>`.
func WriteAuthenticateChallenge(w http.ResponseWriter, protectedResourceURL, message string) error {
	return writeChallenge(w, AuthenticateChallengeHeader(protectedResourceURL), message)
}

// writeInvalidTokenChallenge is WriteAuthenticateChallenge with the RFC 6750
// §3.1 invalid_token error code, telling the client to drop the token it holds
// and obtain a new one rather than retry with it.
func writeInvalidTokenChallenge(w http.ResponseWriter, protectedResourceURL, message string) error {
	return writeChallenge(w, bearerErrorChallengeHeader(protectedResourceURL, oautherr.CodeInvalidToken, ""), message)
}

// writeInsufficientScopeChallenge answers 403 with the RFC 6750 §3.1
// insufficient_scope error: the access token is valid but does not grant
// access to this resource. Unlike invalid_token, it tells the client to keep
// the token, which still works where it does grant access.
func writeInsufficientScopeChallenge(w http.ResponseWriter, protectedResourceURL, message string) error {
	w.Header().Set("WWW-Authenticate", bearerErrorChallengeHeader(protectedResourceURL, oautherr.CodeInsufficientScope, ""))
	return oops.E(oops.CodeForbidden, nil, "%s", message)
}

// bearerErrorChallengeHeader is AuthenticateChallengeHeader with the RFC 6750
// §3 error and error_description attributes, each omitted when empty. RFC 6750
// limits both to printable ASCII without '"' or '\', so callers pass fixed
// strings rather than anything derived from a request or an upstream.
//
// An insufficient_scope challenge carries no scope. MCP clients step up by
// re-authorizing with the challenged scope, and a fresh token for
// issuerGateScope is refused exactly as the current one was, so naming it
// would send the client round a sign-in loop.
func bearerErrorChallengeHeader(protectedResourceURL, errorCode, errorDescription string) string {
	header := AuthenticateChallengeHeader(protectedResourceURL)
	if errorCode == oautherr.CodeInsufficientScope {
		header = resourceMetadataChallengeHeader(protectedResourceURL)
	}
	if errorCode != "" {
		header += fmt.Sprintf(`, error="%s"`, errorCode)
	}
	if errorDescription != "" {
		header += fmt.Sprintf(`, error_description="%s"`, errorDescription)
	}
	return header
}

func writeChallenge(w http.ResponseWriter, header, message string) error {
	w.Header().Set("WWW-Authenticate", header)
	if message == "" {
		return oops.C(oops.CodeUnauthorized)
	}
	return oops.E(oops.CodeUnauthorized, nil, "%s", message)
}

// BaseURLForRequest returns the externally visible origin stamped by request
// middleware. The configured server URL is retained only for direct/internal
// callers that do not pass through the HTTP middleware.
func (s *Service) BaseURLForRequest(r *http.Request) string {
	return requestorigin.BaseURL(r.Context(), s.serverURL.String())
}

type issuerGateAuthentication struct {
	endpoint             *ResolvedMcpEndpoint
	protectedResourceURL string
	mcpURL               string
	surface              mcpmetrics.Surface
	subject              urn.SessionSubject

	// refreshableUserSession reports that the bearer was a Speakeasy-minted
	// user_sessions row, for a user or an anonymous subject, from a refreshable
	// grant, not an assistant-runtime token, an
	// agent API key, or a resource-scoped session. Only such a client can
	// act on invalid_token by refreshing and then reauthorizing.
	refreshableUserSession bool

	// directWorkloadHandoff is enabled only by direct proxy dispatch.
	directWorkloadHandoff bool

	// ownClientsOnly limits a caller with no chosen client to the clients of
	// the proxied server being served, rather than every client the issuer
	// binds, which may belong to other servers sharing it.
	ownClientsOnly bool

	// chosenClient narrows upstream resolution to the one client the
	// credential chose for the endpoint's server; invalid resolves every
	// client the issuer binds unless chosenNoAuth is set.
	chosenClient uuid.NullUUID

	// chosenNoAuth reports that the credential chose no outbound
	// authentication for the endpoint's server, so nothing is resolved.
	chosenNoAuth bool

	// authClient is the typed auth client resolution that governs the
	// endpoint when the resolver is authoritative for the organization; nil
	// keeps the outbound client choice.
	authClient *authClientResolution

	// chainingAuthClient is the typed auth client whose registration the
	// outbound client choice serves because it may chain an identity; the
	// request sends its headers in place of the server's.
	chainingAuthClient *authClientResolution

	// attachedSession is the exact outbound session an attached agent's auth
	// client permit was decided for. It is kept apart from authClient, which
	// selects how the request is served, so a compatibility handback to the
	// outbound client choice still serves only that connection.
	attachedSession uuid.UUID

	// authorizerOwner is the validated authorizer whose own connection an
	// unattached agent key's permit was decided for, typed or handed back.
	authorizerOwner string

	// skippedUpstreams says why partial resolution left a client out; nil off a gateway.
	skippedUpstreams *remotesessions.SkippedClients

	// request is the caller's request, read only if a row is written.
	request *http.Request

	// agentKeyClients, when not nil, are the only clients an agent key
	// without a credential choice is served by on a direct endpoint: the
	// server's own clients, each with the connection its permit was decided
	// for.
	agentKeyClients []agentKeyClient

	// checkedRegistration reports that chosenClient is a registration the
	// typed resolver checked against the endpoint's server for a client it
	// does not serve itself, which authorizes it without a sign-in link.
	checkedRegistration bool

	// serverAssociation is the outbound issuer the proxied server's client
	// associations give, read when its own clients' tokens were resolved.
	// Nil when this request resolved tokens another way.
	serverAssociation *remotesessions.ServerAssociationIssuer
}

// authenticateIssuerGate runs the issuer-gated authentication branch shared by
// the toolset-keyed and mcp_server-keyed MCP runtime
// paths. It validates the bearer token as an inbound session JWT, an admitted
// principal credential, or an admitted agent principal API key scoped to the
// endpoint's tenant. Upstream outbound session credentials are deliberately
// resolved by a separate step so hosted tool calls can evaluate kill switches
// first.
//
// On success it returns the stamped request context, the authenticated subject
// needed for deferred credential resolution, and the caller's tool selection.
// On failure it writes a 401 + WWW-Authenticate and returns the CodeUnauthorized
// error from WriteAuthenticateChallenge. The resource_metadata URL is built
// from baseURL + endpoint.RouteBase +
// endpoint.Slug so the request is pointed at its own surface's
// protected-resource metadata.
func (s *Service) authenticateIssuerGate(
	ctx context.Context,
	w http.ResponseWriter,
	r *http.Request,
	authToken, baseURL string,
	endpoint *ResolvedMcpEndpoint,
) (context.Context, *issuerGateAuthentication, *toolfilter.SessionPolicy, error) {
	protectedResourceURL, err := endpoint.ProtectedResourceURL(baseURL)
	if err != nil {
		return ctx, nil, nil, oops.E(oops.CodeUnexpected, err, "build protected-resource URL").LogError(ctx, s.logger)
	}

	// The gram.mcp.url value for a rejection, rebuilt from the resolved
	// endpoint rather than taken from the request. The post-authentication
	// metrics use the raw request URL, query string included; here the caller
	// is unauthenticated, and a query string any caller can vary freely would
	// let them mint metric series. The two agree for every query-less request.
	host := ""
	if requestContext, _ := contextvalues.GetRequestContext(ctx); requestContext != nil {
		host = requestContext.Host
	}
	mcpURL := host + "/" + endpoint.RouteBase.String() + "/" + endpoint.Slug
	surface := mcpmetrics.SurfaceHosting
	if endpoint.MetaMcpServerID.Valid {
		surface = mcpmetrics.SurfaceMeta
	}

	var (
		newCtx        context.Context
		subject       *urn.SessionSubject
		toolSelection *toolfilter.SessionPolicy
		refreshable   bool
		valErr        error
	)
	// A gateway that serves people only refuses machine credentials. Other
	// endpoints continue through their own admission.
	machineCallers := endpoint.gatewayKind().admitsMachineCallers()
	var direct *directClaims
	var audience string
	if endpoint.gatewayKind() == gatewayKindProject && strings.Count(authToken, ".") == 2 {
		root, err := endpoint.RootURL(baseURL)
		if err != nil {
			return ctx, nil, nil, fmt.Errorf("direct gateway audience: %w", err)
		}
		// The URL alone can follow a deleted project's slug to a new tenant.
		audience = root + "?project_id=" + endpoint.ProjectID.String()
		direct = directWorkloadClaims(authToken, audience)
	}
	switch {
	case direct != nil:
		newCtx, subject, valErr = s.directGateway(ctx, authToken, audience, direct, endpoint)
		if failure, ok := errors.AsType[*workloadGrantError](valErr); ok && failure.outcome != workloadGrantRefused {
			w.Header().Set("Retry-After", ratelimit.RetryAfterSeconds(failure.retryAfter))
			return ctx, nil, nil, valErr
		}
	case principalcredential.IsToken(authToken) && machineCallers:
		newCtx, subject, valErr = s.authenticateIssuerGatePrincipalCredential(ctx, authToken, endpoint)
	case principalcredential.IsToken(authToken):
		valErr = fmt.Errorf("%w: %w", errCredentialRejected, s.principalCredentialPeopleOnlyRefusal(authToken, endpoint.OrganizationID))
	default:
		newCtx, subject, toolSelection, refreshable, valErr = s.validateUserSessionToken(ctx, authToken, baseURL, endpoint)
	}
	refreshableUserSession := subject != nil && refreshable
	if subject == nil && machineCallers && strings.HasPrefix(authToken, "gram_") {
		newCtx, subject, valErr = s.authenticateIssuerGateAgentKey(ctx, authToken, endpoint)
		var denied *oops.ShareableError
		if errors.As(valErr, &denied) && denied.Code == oops.CodeNotFound {
			return ctx, nil, nil, valErr
		}

	}
	if subject == nil {
		// All supported credential paths rejected the token. valErr is nil for
		// the no-credentials handshake probe. It usually carries a credential
		// rejection (audience mismatch / expiry / bad signature / revoked jti),
		// but the errIssuerGateOrgLookup wrap means the token validated and the
		// org lookup failed — an operational error, labeled distinctly so
		// nobody chases a phantom bad token.
		//
		// The no-credentials probe is counted but not logged: it fires on
		// every client's first handshake, so a warning per probe is noise.
		reason := issuerGateReasonNoCredentials
		if valErr != nil {
			reason = issuerGateFailureReason(valErr)
			endpoint.LogWith(s.logger).WarnContext(ctx, "mcp issuer gate rejected bearer token",
				attr.SlogUserSessionIssuerID(endpoint.UserSessionIssuerID.String()),
				attr.SlogToolsetMCPSlug(endpoint.Slug),
				attr.SlogMcpURL(mcpURL),
				attr.SlogOAuthFailureReason(reason),
				attr.SlogError(valErr),
			)
		}
		s.metrics.RecordMCPRequestRejected(ctx, reason, mcpURL, surface)
		s.recordGateRejection(ctx, r, endpoint, authToken, baseURL, reason, valErr)
		if issuerGateCheckUnavailable(ctx, valErr) {
			return ctx, nil, nil, outageError(w, valErr, issuerGateCheckUnavailableMessage)
		}
		if credentialCheckFault(valErr) {
			return ctx, nil, nil, oops.E(oops.CodeUnexpected, valErr, "check credential").LogError(ctx, s.logger)
		}
		if errors.Is(valErr, errServesPeopleOnly) {
			errorCode := ""
			if s.isWorkloadSessionBearer(authToken) {
				errorCode = oautherr.CodeInvalidToken
			}
			w.Header().Set("WWW-Authenticate", bearerErrorChallengeHeader(protectedResourceURL, errorCode, servesPeopleOnlyDescription))
			return ctx, nil, nil, oops.E(oops.CodeUnauthorized, valErr, "%s", servesPeopleOnlyDescription)
		}
		if errors.Is(valErr, errWorkloadSessionOutOfReach) {
			message := "access token does not grant access to this MCP server"
			if errors.Is(valErr, errAgentOwnerCannotConnect) {
				message = AgentOwnerCannotConnectMessage
			}
			return ctx, nil, nil, writeInsufficientScopeChallenge(w, protectedResourceURL, message)
		}
		// The token is still valid and works again once the organization is
		// enabled, so the client is told why rather than to discard it.
		if errors.Is(valErr, errOrganizationDisabled) {
			return ctx, nil, nil, oops.E(oops.CodeForbidden, valErr, "this organization is disabled, please reach out to support@speakeasy.com for more information")
		}
		const message = "expired or invalid access token"
		if errors.Is(valErr, errCredentialRejected) && (direct != nil || s.isWorkloadSessionBearer(authToken)) {
			if errors.Is(valErr, errAgentOwnerCannotConnect) {
				return ctx, nil, nil, writeInvalidTokenChallenge(w, protectedResourceURL, AgentOwnerCannotConnectMessage)
			}
			return ctx, nil, nil, writeInvalidTokenChallenge(w, protectedResourceURL, message)
		}
		if errors.Is(valErr, errAgentOwnerCannotConnect) {
			return ctx, nil, nil, WriteAuthenticateChallenge(w, protectedResourceURL, AgentOwnerCannotConnectMessage)
		}
		return ctx, nil, nil, WriteAuthenticateChallenge(w, protectedResourceURL, message)
	}
	if err := s.refuseForeignCaller(newCtx, endpoint.OrganizationID); err != nil {
		s.metrics.RecordMCPRequestRejected(ctx, issuerGateReasonOrganizationMismatch, mcpURL, surface)
		if shareable, ok := errors.AsType[*oops.ShareableError](err); ok && shareable.Code == oops.CodeForbidden {
			s.recordRequestOutcome(ctx, connectionScope(endpoint, requestApp(newCtx, s.aiCatalog.SnapshotFor(ctx))), mcpconnectionattempts.CodeNoServerAccess, r,
				mcpconnectionattempts.Detail(issuerGateReasonOrganizationMismatch), s.reportedClient(ctx, r, endpoint.clientInfoProjectID(), endpoint.clientInfoScope))
		}
		return ctx, nil, nil, err
	}

	return newCtx, &issuerGateAuthentication{
		endpoint:             endpoint,
		protectedResourceURL: protectedResourceURL,
		mcpURL:               mcpURL,
		surface:              surface,
		subject:              *subject,

		refreshableUserSession: refreshableUserSession,
		directWorkloadHandoff:  false,
		ownClientsOnly:         false,
		chosenClient:           uuid.NullUUID{UUID: uuid.Nil, Valid: false},
		chosenNoAuth:           false,
		authClient:             nil,
		chainingAuthClient:     nil,
		attachedSession:        uuid.Nil,
		authorizerOwner:        "",
		skippedUpstreams:       nil,
		request:                r,
		agentKeyClients:        nil,
		checkedRegistration:    false,
		serverAssociation:      nil,
	}, toolSelection, nil
}

// isWorkloadSessionBearer reports whether a rejected bearer was minted by Speakeasy
// for a workload principal. A workload holds no refresh token, so its only way
// back is a fresh grant, and some clients keep replaying a token until the
// challenge names it invalid_token.
func (s *Service) isWorkloadSessionBearer(token string) bool {
	subject, _, err := s.userSessionSigner.VerifiedSubject(token)
	return err == nil && subject.Kind == urn.SessionSubjectKindWorkload
}

func (s *Service) resolveIssuerGateAccessTokens(ctx context.Context, w http.ResponseWriter, authentication *issuerGateAuthentication) (map[uuid.UUID]remotesessions.UpstreamToken, error) {
	endpoint := authentication.endpoint

	// Meta MCP endpoints resolve partially: their member dispatch routes
	// each credential by its recorded resource, so an unconnected provider
	// degrades that one member while the rest of the session serves. The
	// all-or-nothing ErrNoValidToken challenge below stays for direct
	// endpoints, whose toolset dispatch has no per-upstream routing (AIS-152).
	if endpoint.MetaMcpServerID.Valid {
		if authentication.skippedUpstreams == nil {
			authentication.skippedUpstreams = new(remotesessions.SkippedClients)
		}
		tokens, err := s.resolveAccessTokens(ctx, authentication, true)
		if err != nil {
			return nil, s.remoteSessionResolveFailed(ctx, s.logger, authentication, err)
		}
		return tokens, nil
	}

	// The Speakeasy credential is valid in every rejection below; only the upstream
	// outbound session behind it is not. The specific broken upstream and the
	// answer its token endpoint gave are logged by remotesessions.
	tokens, err := s.resolveAccessTokens(ctx, authentication, false)
	if err != nil {
		return nil, s.rejectRemoteSession(ctx, w, authentication, err)
	}
	return tokens, nil
}

// rejectRemoteSession answers a ResolveAccessTokens failure. The Speakeasy
// credential is valid in every rejection; only an upstream outbound session
// behind it is not.
func (s *Service) rejectRemoteSession(ctx context.Context, w http.ResponseWriter, authentication *issuerGateAuthentication, err error) error {
	switch {
	case errors.Is(err, remotesessions.ErrChosenClientUnbound):
		// The credential's chosen client is no longer bound to its issuer, the
		// same unusable choice the selection read reports.
		if recoveryErr, ok := s.connectionRecoveryError(ctx, authentication, err); ok {
			return recoveryErr
		}
		s.recordRemoteSessionRejection(ctx, authentication, "mcp issuer gate rejected: "+err.Error(), issuerGateReasonUpstreamSelectionUnavailable, mcpconnectionattempts.CodeInvalidRemoteSession, err)
		return s.writeRemoteSessionReconnectChallenge(ctx, w, authentication)
	case errors.Is(err, remotesessions.ErrRemoteSessionUnavailable):
		// The outbound token endpoint failed in a way that clears on its own.
		// A 401 would send the user through reauthorization over an outage, so
		// the client is told to retry the same request instead.
		s.recordRemoteSessionRejection(ctx, authentication, "mcp issuer gate deferred: outbound session temporarily unavailable", issuerGateReasonRemoteSessionUnavailable, resolveFailureHappened(err), err)
		return remoteSessionUnavailableError(w, err)
	case errors.Is(err, remotesessions.ErrClientCredentialMisconfigured):
		// No authorization the caller performs supplies a self client's
		// credential, so a challenge would only loop the client through
		// reauthorization. Name the administrator instead.
		s.recordRemoteSessionRejection(ctx, authentication, "mcp issuer gate rejected: outbound client credential misconfigured", issuerGateReasonClientCredentialMisconfigured, mcpconnectionattempts.CodeCredentialMisconfigured, err)
		return clientCredentialMisconfiguredError(err)
	case errors.Is(err, remotesessions.ErrRemoteSessionMisconfigured):
		// Reauthorizing goes through the same broken issuer or client
		// configuration, so the challenge omits invalid_token and names who
		// can repair it instead.
		s.recordRemoteSessionRejection(ctx, authentication, "mcp issuer gate rejected: outbound session misconfigured", issuerGateReasonRemoteSessionMisconfigured, mcpconnectionattempts.CodeCredentialMisconfigured, err)
		header := bearerErrorChallengeHeader(authentication.protectedResourceURL, "", remoteSessionMisconfiguredDescription)
		return writeChallenge(w, header, remoteSessionMisconfiguredDescription)
	case errors.Is(err, remotesessions.ErrNoValidToken):
		// A turn acting for a person cannot reauthorize on their behalf; the
		// person gets a link to connect their own account instead.
		if recoveryErr, ok := s.connectionRecoveryError(ctx, authentication, err); ok {
			return recoveryErr
		}
		s.recordRemoteSessionRejection(ctx, authentication, "mcp issuer gate rejected: outbound session missing or unusable", issuerGateReasonInvalidRemoteSession, resolveFailureHappened(err), err)
		if authentication.directWorkloadHandoff && authentication.subject.Kind == urn.SessionSubjectKindWorkload {
			return errWorkloadReconnectRequired
		}
		return s.writeRemoteSessionReconnectChallenge(ctx, w, authentication)
	default:
		return s.remoteSessionResolveFailed(ctx, s.logger, authentication, err)
	}
}

// clientCredentialMisconfiguredError is the answer when a self client's
// outbound credential cannot be obtained or the upstream rejects it: a
// precondition failure naming the administrator, never a challenge.
func clientCredentialMisconfiguredError(err error) *oops.ShareableError {
	return oops.E(oops.CodeFailedPrecondition, err, "%s", selfClientMisconfiguredDescription)
}

// remoteSessionUnavailableError returns the 503 for a required token endpoint that failed; only an outage sets its own Retry-After.
// A failure outside Speakeasy is tagged external so it doesn't alert on-call.
func remoteSessionUnavailableError(w http.ResponseWriter, err error) *oops.ShareableError {
	if remotesessions.OutageExternal(err) {
		w.Header().Set(constants.HeaderProxiedResponse, "1")
	}
	if address := remotesessions.OutageAddress(err); address != guardian.AddressFine {
		// Still a 503, but without Retry-After: waiting does not fix an address.
		return oops.E(oops.CodeUnavailable, err, "%s", address.EndUserMessage("This server", guardian.SignInAddress)).Unpaced()
	}
	if wait := remotesessions.RetryAfter(err); wait > oops.OutageRetryAfter {
		outage := outageError(w, err, "This MCP server can't get the credential it needs right now. Retry "+outageWaitWords(wait)+". If it keeps happening, ask your administrator.")
		w.Header().Set("Retry-After", strconv.Itoa(int(wait.Seconds())))
		return outage
	}
	return outageError(w, err, remoteSessionUnavailableMessage)
}

// outageError is a 503 with Retry-After: RFC 6749 and RFC 6750 define no outage code here.
func outageError(w http.ResponseWriter, err error, message string) *oops.ShareableError {
	setOutageRetryAfter(w)
	return oops.E(oops.CodeUnavailable, err, "%s", message)
}

func setOutageRetryAfter(w http.ResponseWriter) {
	w.Header().Set("Retry-After", strconv.Itoa(int(oops.OutageRetryAfter.Seconds())))
}

// recordRemoteSessionRejection logs and counts an issuer-gate rejection whose
// bearer token was accepted but whose upstream outbound session was not. The
// response itself is byte-identical to other rejections of the same status,
// so this line is what tells them apart in production.
func (s *Service) recordRemoteSessionRejection(ctx context.Context, authentication *issuerGateAuthentication, message, reason string, code mcpconnectionattempts.Code, cause error, opts ...mcpconnectionattempts.Option) {
	endpoint := authentication.endpoint
	endpoint.LogWith(s.logger).WarnContext(ctx, message,
		attr.SlogUserSessionIssuerID(endpoint.UserSessionIssuerID.String()),
		attr.SlogToolsetMCPSlug(endpoint.Slug),
		attr.SlogMcpURL(authentication.mcpURL),
		attr.SlogOAuthFailureReason(reason),
		attr.SlogUserSessionSubjectKind(string(authentication.subject.Kind)),
	)
	s.metrics.RecordMCPRequestRejected(ctx, reason, authentication.mcpURL, authentication.surface)
	s.recordRemoteSessionOutcome(ctx, authentication, reason, code, cause, opts...)
}

// remoteSessionResolveFailed records an upstream outbound session the gate
// could not resolve and returns the logged 500.
func (s *Service) remoteSessionResolveFailed(ctx context.Context, logger *slog.Logger, authentication *issuerGateAuthentication, err error) error {
	s.recordRemoteSessionOutcome(ctx, authentication, issuerGateReasonRemoteSessionResolveFailed, resolveFailureHappened(err), err)
	return oops.E(oops.CodeUnexpected, err, "resolve Authorization Server session").LogError(ctx, logger)
}

// recordRemoteSessionOutcome writes the request row for an upstream outbound
// session the gate could not use, unless a refresh already wrote it.
func (s *Service) recordRemoteSessionOutcome(ctx context.Context, authentication *issuerGateAuthentication, reason string, code mcpconnectionattempts.Code, cause error, extra ...mcpconnectionattempts.Option) {
	// Only a fresh, admitted standalone refresh row replaces this gate row.
	if remotesessions.RefreshFailureRecorded(cause) {
		contextvalues.ClaimRefreshConnectionReference(ctx)
		return
	}
	endpoint := authentication.endpoint
	opts := []mcpconnectionattempts.Option{
		mcpconnectionattempts.Detail(reason), mcpconnectionattempts.Subject(&authentication.subject),
		s.reportedClient(ctx, authentication.request, endpoint.clientInfoProjectID(), endpoint.clientInfoScope),
	}
	if id, ok := remotesessions.UnreadableRemoteSessionID(cause); ok {
		opts = append(opts, mcpconnectionattempts.RemoteSession(id))
	}
	opts = append(opts, extra...)
	if mcpconnectionattempts.AddressOf(code) != guardian.AddressFine {
		opts = append(opts, remotesessions.OutageAddressOption(cause))
	}
	s.recordRequestOutcome(ctx, connectionScope(endpoint, requestApp(ctx, s.aiCatalog.SnapshotFor(ctx))), code, authentication.request, opts...)
}

// writeRemoteSessionReconnectChallenge answers a request whose required
// upstream outbound session is missing or its grant is gone, which only the
// person reconnecting it at {routeBase}/{slug}/connect repairs. Without an error
// code, clients tend to replay the token they hold indefinitely; RFC 6750 section
// 3.1 lets invalid_token prompt a refresh, which the token endpoint refuses for
// the same reason, and clients then reauthorize through the consent page that
// reconnects the upstream. Only a refreshable user or anonymous session whose
// subject can reauthorize can follow that path. Every other caller keeps the
// challenge with no error code, since telling it to discard a credential it cannot replace, or an
// agent session whose attached credential belongs to someone else, would
// strand it. This controls the MCP challenge only. An explicit refresh is
// still refused when its chosen outbound grant is unusable, including an
// agent session on a compatibility registration.
// Its connection owner must repair the grant; a new session cannot bypass it.
func (s *Service) writeRemoteSessionReconnectChallenge(ctx context.Context, w http.ResponseWriter, authentication *issuerGateAuthentication) error {
	errorCode := ""
	// Typed serving cannot offer an anonymous caller a personal connection to
	// repair. Hosted endpoints retain their existing reconnect policy.
	reauthorizes := authentication.subject.Kind == urn.SessionSubjectKindUser
	if authentication.refreshableUserSession && authentication.endpoint.ToolsetID.Valid {
		reauthorizes = subjectReauthorizesToReconnect(authentication.subject)
	}
	if authentication.refreshableUserSession && reauthorizes {
		errorCode = oautherr.CodeInvalidToken
	}
	header := bearerErrorChallengeHeader(authentication.protectedResourceURL, errorCode, remoteSessionReconnectDescription)
	return writeChallenge(w, header, remoteSessionReconnectDescription)
}

// subjectReauthorizesToReconnect reports a person at the client who can repair
// a connection on the consent page. Auth clients can offer an anonymous subject
// no personal connection, so the request is not told to reauthorize. The auth
// client resolver still decides its refresh and may refuse it, which sends the
// client to reauthorize anyway.
func subjectReauthorizesToReconnect(subject urn.SessionSubject) bool {
	return subject.Kind == urn.SessionSubjectKindUser
}

// ApplyIssuerGate authenticates and immediately resolves outbound credentials.
// Hosted toolset dispatch uses the split operations so kill-switch evaluation
// can run between authentication and protected credential work.
func (s *Service) ApplyIssuerGate(
	ctx context.Context,
	w http.ResponseWriter,
	r *http.Request,
	authToken, baseURL string,
	endpoint *ResolvedMcpEndpoint,
) (context.Context, map[uuid.UUID]remotesessions.UpstreamToken, *toolfilter.SessionPolicy, error) {
	newCtx, authentication, toolSelection, err := s.authenticateIssuerGate(ctx, w, r, authToken, baseURL, endpoint)
	if err != nil {
		return ctx, nil, nil, err
	}
	tokens, err := s.resolveIssuerGateAccessTokens(newCtx, w, authentication)
	if err != nil {
		return ctx, nil, nil, err
	}
	return newCtx, tokens, toolSelection, nil
}

var errToolsetEndpointMismatch = errors.New("authn challenge endpoint does not match toolset")

func oauthAuthorityError(err error) *oops.ShareableError {
	if errors.Is(err, networkingress.ErrAuthorityUnavailable) {
		return oops.E(oops.CodeUnavailable, err, "private OAuth authority lookup is unavailable")
	}
	return oops.E(oops.CodeBadRequest, err, "authn challenge state does not match this MCP server")
}

// errUserSessionIssuerRetired identifies a resolved endpoint whose issuer is
// no longer live, independently of an unknown endpoint or an unserved host.
var errUserSessionIssuerRetired = errors.New("inbound session issuer is no longer live")

// RequireUserSessionIssuer verifies the endpoint's user_session_issuer_id
// FK still resolves to a live row, and stamps the issuer configuration the
// OAuth handlers need onto the endpoint. Returns CodeNotFound when the
// issuer was deleted out from under the endpoint, CodeUnexpected on lookup
// failure. Callers are responsible for first checking that the endpoint
// is issuer-gated.
//
// This is where issuer config reaches an OAuth-facing
// ResolvedMcpEndpoint, and it already had to load the row for the FK check,
// so carrying config out of it costs no additional query.
//
// It is NOT run by every construction path: the runtime issuer-gate in
// impl.go builds an endpoint without it. Nothing on that path reads the
// config today, but any future consumer must either route through here or
// tolerate an unstamped endpoint, which reads as an unset mode.
//
// Callers run it alongside NewResolvedMcpEndpointFromMcpServer
// construction.
func (s *Service) RequireUserSessionIssuer(ctx context.Context, endpoint *ResolvedMcpEndpoint) error {
	issuer, err := usersessions_repo.New(s.db).GetUserSessionIssuerByID(ctx, usersessions_repo.GetUserSessionIssuerByIDParams{
		ID:             endpoint.UserSessionIssuerID,
		ProjectID:      endpoint.ProjectID,
		OrganizationID: endpoint.OrganizationID,
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return oops.E(oops.CodeNotFound, fmt.Errorf("%w: %w", errUserSessionIssuerRetired, err), "user_session_issuer not found")
		}
		return oops.E(oops.CodeUnexpected, err, "load user_session_issuer").LogError(ctx, s.logger)
	}
	// Carried verbatim, NULL included; admission.ResolveMode is the one
	// place that decides what an absent or unrecognized value means.
	endpoint.CIMDAdmissionModeRaw = issuer.ClientIDMetadataAdmissionMode
	endpoint.allowedRedirectHosts = issuer.AllowedRedirectHosts
	endpoint.idJAGConfigured = issuerIDJAGConfigured(issuer)
	endpoint.issuerAttachmentScope = dcr.IssuerAttachmentScopeOf(issuer.ProjectID, issuer.OrganizationID)
	// Verbatim, NULL included; dcr.ResolveMode decides what it means.
	endpoint.dcrAdmissionModeRaw = issuer.DynamicClientRegistrationAdmissionMode
	endpoint.useAuthenticationHost = issuer.UseAuthenticationHost
	// A shared-mode issuer whose shared authorization server cannot be built
	// keeps its MCP servers on their per-endpoint authorization servers, which
	// serve regardless of mode, rather than taking them offline.
	endpoint.sharedAuthorizationServer = nil
	if authserver.IssuerInSharedMode(issuer) {
		shared, err := s.sharedAuthorizationServerFor(issuer)
		if err != nil {
			s.logger.ErrorContext(ctx, "shared authorization server is misconfigured, serving per-endpoint authorization servers",
				attr.SlogUserSessionIssuerID(issuer.ID.String()),
				attr.SlogError(err),
			)
		} else {
			endpoint.sharedAuthorizationServer = shared
		}
	}
	endpoint.issuerStamped = true
	// The authentication host serves only issuers that opt in to it. To any
	// other issuer it is a host that serves nothing.
	if OnAuthenticationHost(ctx) && !issuer.UseAuthenticationHost {
		return oops.E(oops.CodeNotFound, nil, "mcp server not found")
	}
	return nil
}

func logOAuthClientCredentialEvent(ctx context.Context, logger *slog.Logger, r *http.Request, message, clientID, presentedMethod, grantType, failureReason string, extra ...slog.Attr) {
	args := []any{
		attr.SlogURLOriginal(r.URL.Path),
		attr.SlogHTTPRequestHeaderUserAgent(r.UserAgent()),
	}
	if clientID != "" {
		args = append(args, attr.SlogOAuthClientID(clientID))
	}
	if presentedMethod != "" {
		args = append(args, attr.SlogOAuthPresentedAuthMethod(presentedMethod))
	}
	if grantType != "" {
		args = append(args, attr.SlogOAuthGrant(grantType))
	}
	if failureReason != "" {
		args = append(args, attr.SlogOAuthFailureReason(failureReason))
	}
	for _, a := range extra {
		args = append(args, a)
	}
	logger.InfoContext(ctx, message, args...)
}

// sha256Hex returns the base64url-encoded SHA-256 of the input. (The name
// is historical — the encoding is base64url, not hex.)
func sha256Hex(s string) string {
	sum := sha256.Sum256([]byte(s))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

// generateOpaqueToken produces a cryptographically random 32-byte URL-safe
// token. Used as both the OAuth authorization code (HandleConsent's POST) and
// the refresh token (HandleToken). 32 bytes of entropy from crypto/rand far
// exceeds RFC 6749 §10.10's 128-bit minimum; base64url makes the value safe
// to drop in a URL query string or HTTP header without further encoding.
func generateOpaqueToken() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("read random bytes: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// consentChallengeCacheError distinguishes expired consent state from a
// dependency outage and logs each with its corresponding severity.
func consentChallengeCacheError(ctx context.Context, logger *slog.Logger, err error) error {
	if errors.Is(err, redisCache.ErrCacheMiss) {
		return fmt.Errorf("load consent challenge: %w", oops.WithBrowserReason(oops.E(oops.CodeBadRequest, err, "authn challenge state not found or expired").LogWarn(ctx, logger), oauthui.ReasonExpired))
	}
	return oops.E(oops.CodeUnavailable, err, "authn challenge state is temporarily unavailable").LogError(ctx, logger)
}

// connectionAttempt reads the attempt from FlowID and CreatedAt, which survive rotation.
// A stored field would break CompareAndSwap, which compares bytes, across replica versions.
func (a AuthnChallengeState) connectionAttempt(catalog *aivendors.Snapshot, endpoint *ResolvedMcpEndpoint) mcpconnectionattempts.Attempt {
	id, err := uuid.Parse(a.FlowID)
	if err != nil || a.CreatedAt.IsZero() {
		return mcpconnectionattempts.NoAttempt
	}
	app := mcpconnectionattempts.AppOf(catalog, a.ClientID, mcpconnectionattempts.ClientIDAdmitted)
	switch {
	case a.WorkloadReconnect != nil:
		app = mcpconnectionattempts.AppWorkload
	case a.CodeReconnect != nil:
		app = mcpconnectionattempts.AppCodeMode
	}
	return mcpconnectionattempts.AttemptAt(id, a.CreatedAt, connectionScope(endpoint, app))
}

// gatewayScope files a gateway's rows; an organization gateway has no project.
func gatewayScope(organizationID string, projectID, gatewayID uuid.UUID, app mcpconnectionattempts.App) mcpconnectionattempts.Scope {
	if projectID == uuid.Nil {
		return mcpconnectionattempts.OrganizationGatewayScope(organizationID, gatewayID, app)
	}
	return mcpconnectionattempts.GatewayScope(organizationID, projectID, gatewayID, app)
}

// connectionScope is what stays the same on every step of a connection attempt
// to this endpoint.
func connectionScope(endpoint *ResolvedMcpEndpoint, app mcpconnectionattempts.App) mcpconnectionattempts.Scope {
	switch {
	case endpoint.MetaMcpServerID.Valid, endpoint.IsOrganizationGateway() && endpoint.ProjectID == uuid.Nil:
		return gatewayScope(endpoint.OrganizationID, endpoint.ProjectID, endpoint.MetaMcpServerID.UUID, app)
	case endpoint.McpServerID.Valid:
		return mcpconnectionattempts.ServerScope(endpoint.OrganizationID, endpoint.ProjectID, endpoint.McpServerID.UUID, app)
	default:
		return mcpconnectionattempts.ToolsetScope(endpoint.OrganizationID, endpoint.ProjectID, endpoint.ToolsetID.UUID, app)
	}
}

// currentChallengeRedirectAllowed reads fresh issuer policy at an OAuth response boundary.
func currentChallengeRedirectAllowed(ctx context.Context, q *usersessions_repo.Queries, endpoint *ResolvedMcpEndpoint, state AuthnChallengeState) (bool, error) {
	if state.FirstParty {
		return true, nil
	}
	return currentIssuerRedirectAllowed(ctx, q, endpoint, state.RedirectURI)
}

func currentIssuerRedirectAllowed(ctx context.Context, q *usersessions_repo.Queries, endpoint *ResolvedMcpEndpoint, redirectURI string) (bool, error) {
	issuer, err := q.GetUserSessionIssuerByID(ctx, usersessions_repo.GetUserSessionIssuerByIDParams{
		ID: endpoint.UserSessionIssuerID, ProjectID: endpoint.ProjectID, OrganizationID: endpoint.OrganizationID,
	})
	if err != nil {
		return false, fmt.Errorf("load issuer redirect policy: %w", err)
	}
	return oauthwire.RedirectHostAllowed(issuer.AllowedRedirectHosts, redirectURI), nil
}
