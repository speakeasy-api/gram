package contextvalues

import (
	"context"

	"github.com/google/uuid"
	"github.com/speakeasy-api/gram/server/internal/mcpjsonrpc"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

type contextKey string

// APIKeyAuthorizationMode selects the authorization profile established from
// a loaded API-key row. Credential provenance alone must never select a mode.
type APIKeyAuthorizationMode uint8

// PrincipalCredential describes the immutable authorization state loaded from
// a principal-backed credential. The current owner is resolved separately
// during live admission and is never accepted from the credential.
type PrincipalCredential struct {
	// AuthorizerUserID is the user an agent credential acts for. Workload
	// credentials carry none.
	AuthorizerUserID string

	// DelegatedGrants is the stored delegated policy that bounds the
	// credential. Empty when DerivesPolicyAtAdmission is set.
	DelegatedGrants []byte

	// DelegatedGrantsVersion is the encoding version of DelegatedGrants.
	DelegatedGrantsVersion int32

	// DerivesPolicyAtAdmission marks a credential that stores no delegated
	// policy: admission derives it on every request. Agent credentials derive
	// it from the live policies of the agent, its owner, and the authorizing
	// user; workload credentials derive it from the agent's live policy alone.
	// Only the signed principal credential issuer sets it.
	DerivesPolicyAtAdmission bool
}

const (
	APIKeyAuthorizationModeLegacy APIKeyAuthorizationMode = iota + 1
	APIKeyAuthorizationModePrincipal
)

// ChatSessionProvenance describes the signed issuance provenance of a
// dashboard-derived chat session JWT.
type ChatSessionProvenance uint8

const (
	// ChatSessionProvenanceNone applies to non-dashboard chat JWTs (API-key or
	// anonymous embed tokens) and requests without chat-session auth.
	ChatSessionProvenanceNone ChatSessionProvenance = iota
	// ChatSessionProvenanceOrdinary marks a dashboard-derived chat JWT issued
	// from a validated non-impersonated dashboard session.
	ChatSessionProvenanceOrdinary
	// ChatSessionProvenanceImpersonated marks a dashboard-derived chat JWT
	// issued from a legacy impersonated or support dashboard session.
	ChatSessionProvenanceImpersonated
	// ChatSessionProvenanceUnverified marks a dashboard-derived chat JWT whose
	// issuance provenance is absent or unrecognized.
	ChatSessionProvenanceUnverified
)

type AuthContext struct {
	ActiveOrganizationID  string
	UserID                string
	ExternalUserID        string // Customer-provided user identifier (e.g., from chat session JWTs)
	APIKeyID              string
	APIKeyName            string // Dashboard-visible key name
	OrgWidePluginHooksKey bool   // Authenticated key carries the publish-minted hooks token/name marker
	SessionID             *string
	ProjectID             *uuid.UUID
	OrganizationSlug      string
	Email                 *string
	AccountType           string
	HasActiveSubscription bool
	Whitelisted           bool
	ProjectSlug           *string
	APIKeyScopes          []string
	IsAdmin               bool
	// SupportOrganizationID is set only after session authentication validates
	// a time-bounded platform-admin support session for this organization.
	SupportOrganizationID     string
	actor                     urn.Principal
	apiKeyAuthorizationMode   APIKeyAuthorizationMode
	principalCredential       *PrincipalCredential
	principalCredentialOwner  string
	gramSessionValidated      bool
	chatSessionAuthorized     bool
	chatSessionProvenance     ChatSessionProvenance
	consentBinding            *ConsentBindingAuthorization
	supportSessionValidated   bool
	legacySessionImpersonated bool
	// credentialProject is the project the request credential itself is bound
	// to. Unlike ProjectID it never names a project chosen per request.
	credentialProject uuid.UUID
}

// WithAuthenticatedActor records the canonical actor established by a trusted
// authentication path. Attribution consumers never infer this from public
// provenance fields on AuthContext.
func WithAuthenticatedActor(ctx context.Context, authCtx *AuthContext, actor urn.Principal) context.Context {
	validated := *authCtx
	validated.actor = actor
	return SetAuthContext(ctx, &validated)
}

// WithValidatedGramSession records provenance established by sessions.Authenticate.
// Other authentication paths must not call this function.
func WithValidatedGramSession(ctx context.Context, authCtx *AuthContext, legacyImpersonated bool) context.Context {
	validated := *authCtx
	validated.actor = urn.NewPrincipal(urn.PrincipalTypeUser, authCtx.UserID)
	validated.gramSessionValidated = true
	validated.legacySessionImpersonated = legacyImpersonated
	return SetAuthContext(ctx, &validated)
}

// HasValidatedGramSession reports whether ordinary Speakeasy session authentication
// positively validated the request credential.
func HasValidatedGramSession(ctx context.Context) bool {
	authCtx, ok := GetAuthContext(ctx)
	return ok && authCtx != nil && authCtx.gramSessionValidated
}

// WithChatSessionAuthorization records provenance established by
// chatsessions.Manager.Authorize on the current auth context.
func WithChatSessionAuthorization(ctx context.Context) context.Context {
	authCtx, ok := GetAuthContext(ctx)
	if !ok || authCtx == nil {
		return ctx
	}
	validated := *authCtx
	validated.chatSessionAuthorized = true
	validated.chatSessionProvenance = ChatSessionProvenanceNone
	return SetAuthContext(ctx, &validated)
}

// WithChatSessionProvenance records chat-session authorization together with
// the dashboard-derived JWT's signed issuance provenance.
func WithChatSessionProvenance(ctx context.Context, provenance ChatSessionProvenance) context.Context {
	authCtx, ok := GetAuthContext(ctx)
	if !ok || authCtx == nil {
		return ctx
	}
	cloned := *authCtx
	cloned.chatSessionAuthorized = true
	cloned.chatSessionProvenance = provenance
	return SetAuthContext(ctx, &cloned)
}

// HasChatSessionAuthorization reports whether chat-session JWT authentication
// validated the request credential.
func HasChatSessionAuthorization(ctx context.Context) bool {
	authCtx, ok := GetAuthContext(ctx)
	return ok && authCtx != nil && authCtx.chatSessionAuthorized
}

// ChatSessionProvenanceOf returns the recorded issuance provenance for a
// chat-session JWT, or ChatSessionProvenanceNone when absent.
func ChatSessionProvenanceOf(ctx context.Context) ChatSessionProvenance {
	authCtx, ok := GetAuthContext(ctx)
	if !ok || authCtx == nil || !authCtx.chatSessionAuthorized {
		return ChatSessionProvenanceNone
	}
	return authCtx.chatSessionProvenance
}

// IsImpersonatedChatSession reports whether a chat session JWT carries
// impersonation or support-session provenance from its parent dashboard session.
func IsImpersonatedChatSession(ctx context.Context) bool {
	return ChatSessionProvenanceOf(ctx) == ChatSessionProvenanceImpersonated
}

// IsUnverifiedDashboardChatSession reports whether a dashboard-derived chat
// session JWT lacks verified issuance provenance.
func IsUnverifiedDashboardChatSession(ctx context.Context) bool {
	return ChatSessionProvenanceOf(ctx) == ChatSessionProvenanceUnverified
}

// WithLegacyAPIKeyAuthorization records the legacy authorization profile from
// a loaded API-key row. It keeps the key ID as credential provenance and the
// creating user as the existing canonical actor.
func WithLegacyAPIKeyAuthorization(ctx context.Context, authCtx *AuthContext) context.Context {
	validated := *authCtx
	validated.actor = urn.NewPrincipal(urn.PrincipalTypeUser, authCtx.UserID)
	validated.apiKeyAuthorizationMode = APIKeyAuthorizationModeLegacy
	return SetAuthContext(ctx, &validated)
}

// WithPrincipalAPIKeyAuthorization records a principal-backed profile selected
// from authoritative credential state. Authentication code must pass the
// parsed and validated credential subject as actor.
func WithPrincipalAPIKeyAuthorization(ctx context.Context, authCtx *AuthContext, actor urn.Principal, credential PrincipalCredential) context.Context {
	ctx = WithPrincipalCredentialAuthorization(ctx, authCtx, actor, credential)
	validated, _ := GetAuthContext(ctx)
	cloned := *validated
	cloned.apiKeyAuthorizationMode = APIKeyAuthorizationModePrincipal
	return SetAuthContext(ctx, &cloned)
}

// WithPrincipalCredentialAuthorization records the canonical actor and
// immutable policy loaded by any principal-backed transport. Transport-specific
// wrappers retain their own direct-revocation and credential provenance state.
func WithPrincipalCredentialAuthorization(ctx context.Context, authCtx *AuthContext, actor urn.Principal, credential PrincipalCredential) context.Context {
	validated := *authCtx
	validated.actor = actor
	credential.DelegatedGrants = append([]byte(nil), credential.DelegatedGrants...)
	validated.principalCredential = &credential
	validated.principalCredentialOwner = ""
	return SetAuthContext(ctx, &validated)
}

// PrincipalCredentialAuthorization returns immutable credential policy and
// authorizer provenance established by a trusted authentication path.
func PrincipalCredentialAuthorization(ctx context.Context) (PrincipalCredential, bool) {
	authCtx, ok := GetAuthContext(ctx)
	if !ok || authCtx == nil || authCtx.principalCredential == nil {
		return PrincipalCredential{AuthorizerUserID: "", DelegatedGrants: nil, DelegatedGrantsVersion: 0, DerivesPolicyAtAdmission: false}, false
	}
	credential := *authCtx.principalCredential
	credential.DelegatedGrants = append([]byte(nil), credential.DelegatedGrants...)
	return credential, true
}

// WithPrincipalCredentialOwner records the current owner resolved by live
// admission. It does not change the canonical actor or immutable authorizer.
func WithPrincipalCredentialOwner(ctx context.Context, ownerUserID string) context.Context {
	authCtx, ok := GetAuthContext(ctx)
	if !ok || authCtx == nil || authCtx.principalCredential == nil {
		return ctx
	}
	validated := *authCtx
	validated.principalCredentialOwner = ownerUserID
	return SetAuthContext(ctx, &validated)
}

// PrincipalCredentialProvenance returns trusted immutable-authorizer and
// current-owner attribution after successful live admission.
func PrincipalCredentialProvenance(ctx context.Context) (authorizerUserID, ownerUserID string, ok bool) {
	authCtx, found := GetAuthContext(ctx)
	if !found || authCtx == nil || authCtx.principalCredential == nil || authCtx.principalCredentialOwner == "" {
		return "", "", false
	}
	return authCtx.principalCredential.AuthorizerUserID, authCtx.principalCredentialOwner, true
}

// AuthenticatedActor returns the canonical actor established by a trusted
// authentication path. Public AuthContext fields are never used as fallbacks.
func AuthenticatedActor(ctx context.Context) (urn.Principal, bool) {
	authCtx, ok := GetAuthContext(ctx)
	if !ok || authCtx == nil || authCtx.actor.IsZero() {
		var zero urn.Principal
		return zero, false
	}
	actor, err := urn.ParsePrincipal(authCtx.actor.String())
	return actor, err == nil
}

type workloadAgentKey struct{}

// WithWorkloadAgent records the agent an admitted workload acts for. Only
// workload admission sets it, with the agent whose policy it admitted; the
// workload stays the actor.
func WithWorkloadAgent(ctx context.Context, agent urn.Principal) context.Context {
	return context.WithValue(ctx, workloadAgentKey{}, agent)
}

// EffectiveAgent returns the agent a request acts for: the actor itself when an
// agent authenticated it, or the recorded agent when an admitted workload did.
// Policy audiences, bypass, plugin selection and spend use this agent.
func EffectiveAgent(ctx context.Context) (urn.Principal, bool) {
	actor, ok := AuthenticatedActor(ctx)
	switch {
	case !ok:
	case actor.Type == urn.PrincipalTypeAgent:
		return actor, true
	case actor.Type == urn.PrincipalTypeWorkload:
		if agent, found := ctx.Value(workloadAgentKey{}).(urn.Principal); found && agent.Type == urn.PrincipalTypeAgent {
			return agent, true
		}
	}
	var zero urn.Principal
	return zero, false
}

// EffectiveAgentID is EffectiveAgent as the agents table id, which capture
// paths stamp onto the records an agent produces. It reads the server-set
// actor rather than anything a client reports, because a client that could
// name its own agent could attribute its activity to any agent in the
// organization. An agent principal's id is validated as a canonical UUID when
// the actor is parsed, so a parse failure here means the principal was
// malformed and the record is left unattributed rather than stamped with a
// guess.
func EffectiveAgentID(ctx context.Context) (uuid.UUID, bool) {
	agent, ok := EffectiveAgent(ctx)
	if !ok {
		return uuid.Nil, false
	}
	id, err := uuid.Parse(agent.ID)
	if err != nil {
		return uuid.Nil, false
	}
	return id, true
}

// APIKeyAuthorization returns the profile selected by trusted API-key
// authentication. APIKeyID remains independent credential provenance.
func APIKeyAuthorization(ctx context.Context) (APIKeyAuthorizationMode, bool) {
	authCtx, ok := GetAuthContext(ctx)
	if !ok || authCtx == nil {
		return 0, false
	}
	switch authCtx.apiKeyAuthorizationMode {
	case APIKeyAuthorizationModeLegacy, APIKeyAuthorizationModePrincipal:
		return authCtx.apiKeyAuthorizationMode, true
	default:
		return 0, false
	}
}

// IsLegacyImpersonatedSession reports legacy WorkOS impersonation propagated by
// sessions.Authenticate without exposing the impersonator identity.
func IsLegacyImpersonatedSession(ctx context.Context) bool {
	authCtx, ok := GetAuthContext(ctx)
	return ok && authCtx != nil && authCtx.gramSessionValidated && authCtx.legacySessionImpersonated
}

// WithValidatedSupportSession records the support decision made during session
// authentication. Keeping this immutable for the request ensures grants and
// support safeguards cannot disagree when the session expires mid-request.
func WithValidatedSupportSession(ctx context.Context, authCtx *AuthContext) context.Context {
	validated := *authCtx
	validated.supportSessionValidated = true
	return SetAuthContext(ctx, &validated)
}

// IsSupportSession is the single trusted predicate for support-only behavior.
// Request headers and legacy cookies never satisfy it directly.
func IsSupportSession(ctx context.Context) bool {
	authCtx, ok := GetAuthContext(ctx)
	return ok && authCtx != nil && authCtx.supportSessionValidated && authCtx.IsAdmin &&
		authCtx.SupportOrganizationID != "" &&
		authCtx.SupportOrganizationID == authCtx.ActiveOrganizationID
}

type RequestContext struct {
	ReqID       string
	ReqURL      string
	Host        string
	Method      string
	Referer     string
	RefererHost string
	UserAgent   string
}

// AdminAuthContext carries identity information for an admin member
// authenticated against Google for the admin service. It is intentionally
// separate from AuthContext — admin auth is a fully isolated system and does
// not share session, RBAC, or organization state with Speakeasy IDP auth.
type AdminAuthContext struct {
	SessionID   string
	Email       string
	OIDCSubject string
	Name        string
	HD          string
}

// RPCContext is the mutable holder an MCP/JSON-RPC error wrapper installs
// before invoking its handler, so that state the handler discovers while
// serving the request is visible to the wrapper afterwards. A plain context
// value cannot serve that purpose here: the wrapper reads the request context
// it captured before dispatch, where anything the handler added is absent.
type RPCContext struct {
	// ID is the JSON-RPC id of the request being served, so that an error
	// serialized after the handler returns echoes the id the client sent
	// rather than a null one.
	ID mcpjsonrpc.ID

	// ProtocolVersion is the MCP protocol revision in effect for the request,
	// which selects the revision-conditional wire mappings. It stays empty
	// until the handler resolves it, which cannot happen before the request
	// body is decoded, so errors raised earlier are answered on the legacy
	// mappings.
	//
	// It carries the resolved revision rather than the raw declaration,
	// because whether a declaration is honored depends on the supported set
	// of the surface serving the request, and the wrapper reading this is
	// shared across surfaces with sets of their own.
	ProtocolVersion string
}

const (
	SessionTokenContextKey         contextKey = "sessionTokenKey"
	sessionCookieRefreshContextKey contextKey = "sessionCookieRefreshKey"
	SessionValueContextKey         contextKey = "sessionValueKey"
	RequestContextKey              contextKey = "requestContextKey"
	RBACScopeOverrideContextKey    contextKey = "rbacScopeOverrideKey"
	AssistantPrincipalKey          contextKey = "assistantPrincipalKey"
	AdminSessionTokenContextKey    contextKey = "adminSessionTokenKey"
	AdminAuthContextKey            contextKey = "adminAuthKey"
	RPCContextKey                  contextKey = "rpcContextKey"
	pubsubSubscriberContextKey     contextKey = "pubsubSubscriberKey"
	oauthClientIDContextKey        contextKey = "oauthClientIDKey"
	actingSurfaceContextKey        contextKey = "actingSurfaceKey"
	mcpClientInfoContextKey        contextKey = "mcpClientInfoKey"
)

func SetSessionTokenInContext(ctx context.Context, value string) context.Context {
	return context.WithValue(ctx, SessionTokenContextKey, value)
}

func GetSessionTokenFromContext(ctx context.Context) (string, bool) {
	value, ok := ctx.Value(SessionTokenContextKey).(string)
	return value, ok
}

func WithSessionCookieRefresh(ctx context.Context, refresh func(sessionID string)) context.Context {
	return context.WithValue(ctx, sessionCookieRefreshContextKey, refresh)
}

func RefreshSessionCookie(ctx context.Context, sessionID string) {
	if refresh, ok := ctx.Value(sessionCookieRefreshContextKey).(func(string)); ok && refresh != nil {
		refresh(sessionID)
	}
}

func SetAuthContext(ctx context.Context, value *AuthContext) context.Context {
	return context.WithValue(ctx, SessionValueContextKey, value)
}

func GetAuthContext(ctx context.Context) (*AuthContext, bool) {
	value, ok := ctx.Value(SessionValueContextKey).(*AuthContext)
	return value, ok
}

func SetRequestContext(ctx context.Context, value *RequestContext) context.Context {
	return context.WithValue(ctx, RequestContextKey, value)
}

func GetRequestContext(ctx context.Context) (*RequestContext, bool) {
	value, ok := ctx.Value(RequestContextKey).(*RequestContext)
	return value, ok
}

func SetRPCContext(ctx context.Context, value *RPCContext) context.Context {
	return context.WithValue(ctx, RPCContextKey, value)
}

func GetRPCContext(ctx context.Context) (*RPCContext, bool) {
	value, ok := ctx.Value(RPCContextKey).(*RPCContext)
	return value, ok
}

func SetRBACScopeOverride(ctx context.Context, value string) context.Context {
	return context.WithValue(ctx, RBACScopeOverrideContextKey, value)
}

func GetRBACScopeOverride(ctx context.Context) (string, bool) {
	value, ok := ctx.Value(RBACScopeOverrideContextKey).(string)
	return value, ok && value != ""
}

// AssistantPrincipal marks an auth context that was established via an
// assistant runtime token. It signals to RBAC that grants should be loaded
// and enforced against the assistant's owning user (stamped as UserID on
// the AuthContext) rather than being skipped as they would be for a non-
// session request.
type AssistantPrincipal struct {
	AssistantID uuid.UUID
	ThreadID    uuid.UUID
}

func SetAssistantPrincipal(ctx context.Context, value AssistantPrincipal) context.Context {
	return context.WithValue(ctx, AssistantPrincipalKey, value)
}

func GetAssistantPrincipal(ctx context.Context) (AssistantPrincipal, bool) {
	value, ok := ctx.Value(AssistantPrincipalKey).(AssistantPrincipal)
	return value, ok
}

// SetOAuthClientID records the OAuth client the request's bearer token was
// issued to.
//
// It lives outside AuthContext on purpose: an anonymous session on a public
// MCP server has a real registered OAuth client but deliberately never gets an
// AuthContext, since stamping the endpoint's organization would misrepresent
// an unknown caller as a member of it.
func SetOAuthClientID(ctx context.Context, value string) context.Context {
	return context.WithValue(ctx, oauthClientIDContextKey, value)
}

// GetOAuthClientID returns the OAuth client the request authenticated as. The
// second result is false when the request carried no OAuth client — an
// unauthenticated caller, a non-OAuth credential, or a token minted before the
// `client_id` claim existed.
func GetOAuthClientID(ctx context.Context) (string, bool) {
	value, ok := ctx.Value(oauthClientIDContextKey).(string)
	return value, ok && value != ""
}

// MCPClientInfo is the identity an MCP caller reported for itself at the
// initialize handshake, or in a per-request hint. Untrusted: attribution only,
// never authorization.
type MCPClientInfo struct {
	Name    string
	Version string
}

// SetMCPClientInfo carries the reported MCP client down to emitters that run
// below the handler which resolved it — the gateway resolves the identity, but
// the proxy path writes its tool-call log from an interceptor with no access to
// the gate.
//
// It lives outside AuthContext for the same reason SetOAuthClientID does: an
// anonymous caller on a public server reports a client but never gets an
// AuthContext.
func SetMCPClientInfo(ctx context.Context, value MCPClientInfo) context.Context {
	return context.WithValue(ctx, mcpClientInfoContextKey, value)
}

// GetMCPClientInfo returns the reported MCP client. The second result is false
// when nothing reported one: hook-observed traffic, a pre-handshake session, or
// a client that omitted clientInfo.name.
func GetMCPClientInfo(ctx context.Context) (MCPClientInfo, bool) {
	value, ok := ctx.Value(mcpClientInfoContextKey).(MCPClientInfo)
	return value, ok && value.Name != ""
}

// SetActingSurface marks the surface a request arrives through, for surfaces
// that cannot be told apart from the auth context alone.
//
// Audit derives most surfaces from signals it can already see — a session, an
// API key, an assistant principal. A surface that authenticates its own way,
// such as Platform MCP, has no such signal and says so explicitly here.
//
// The value is a plain string so that packages carrying a surface do not have
// to depend on the audit package. Audit accepts only the values on its own
// allowlist, so an unrecognized one records an unknown surface rather than
// widening what the column can hold.
// ActingSurfacePlatformMCP marks a call arriving through the OAuth-authenticated
// Platform MCP endpoint. It is named here rather than only in that package
// because authorization has to recognize the surface: a Platform MCP call
// carries a real user but no browser session, and the session is what tells
// RBAC to enforce for every other human-driven surface.
const ActingSurfacePlatformMCP = "platform_mcp"

// ActingSurfaceProjectAssistant marks a Platform MCP tool call a project
// assistant makes for the person whose turn it is.
const ActingSurfaceProjectAssistant = "project_assistant"

// ActingSurfaceChannels marks a call arriving through the Channels endpoint.
// Channels shares the Platform MCP authorization server and account but is a
// separate audience with its own permissions, so it carries its own surface.
// It is named here for the same reason Platform MCP is: a Channels call
// carries a real user and no browser session, and RBAC has to know that a
// missing session on this surface means "enforce" rather than "internal path".
const ActingSurfaceChannels = "channels"

func SetActingSurface(ctx context.Context, value string) context.Context {
	return context.WithValue(ctx, actingSurfaceContextKey, value)
}

// GetActingSurface returns the explicitly marked acting surface. The second
// result is false when nothing marked one, which is the ordinary case for
// requests whose surface audit can derive on its own.
func GetActingSurface(ctx context.Context) (string, bool) {
	value, ok := ctx.Value(actingSurfaceContextKey).(string)
	return value, ok && value != ""
}

func SetAdminSessionTokenInContext(ctx context.Context, value string) context.Context {
	return context.WithValue(ctx, AdminSessionTokenContextKey, value)
}

func GetAdminSessionTokenFromContext(ctx context.Context) (string, bool) {
	value, ok := ctx.Value(AdminSessionTokenContextKey).(string)
	return value, ok
}

func SetAdminAuthContext(ctx context.Context, value *AdminAuthContext) context.Context {
	return context.WithValue(ctx, AdminAuthContextKey, value)
}

func GetAdminAuthContext(ctx context.Context) (*AdminAuthContext, bool) {
	value, ok := ctx.Value(AdminAuthContextKey).(*AdminAuthContext)
	return value, ok && value != nil
}

type PubSubSubscriberContext struct {
	TopicProtoName        string
	SubscriptionProtoName string
}

func SetPubSubSubscriberContext(ctx context.Context, value PubSubSubscriberContext) context.Context {
	return context.WithValue(ctx, pubsubSubscriberContextKey, &value)
}

func GetPubSubSubscriberContext(ctx context.Context) (*PubSubSubscriberContext, bool) {
	value, ok := ctx.Value(pubsubSubscriberContextKey).(*PubSubSubscriberContext)
	return value, ok
}
