// ChallengeManager drives the per-remote OAuth authn-challenge leg of the
// MCP inbound session flow. Two entry points split by direction:
//
//   - BuildAuthorizationUrl is called by the inbound session consent renderer
//     (mcp/authnchallenge_consent.go). Given the in-flight parent challenge
//     and the picked remote_session_client, it mints a RemoteLoginState in
//     Redis (carrying PKCE + parent binding) and returns the authorize URL
//     to redirect the user to.
//   - HandleRemoteLoginCallback is bound to `GET /mcp/remote_login_callback`.
//     Reads ?code+?state, validates state, exchanges code for tokens at the
//     outbound token endpoint, encrypts and persists the remote_sessions
//     row, then redirects back to /mcp/{slug}/connect with the parent
//     challenge id so the consent page re-renders with this remote ✓.
//
// AuthnChallengeState reuse: the parent challenge passed to
// BuildAuthorizationUrl is the same Redis-backed state minted at
// /authorize — its ID is the unambiguous binding back to the right /connect
// render after a user round-trips through the outbound provider. mcp/
// builds a ParentChallenge value from its AuthnChallengeState; this package
// never imports mcp/.

package remotesessions

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	redisCache "github.com/go-redis/cache/v9"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"

	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/cache"
	"github.com/speakeasy-api/gram/server/internal/constants"
	"github.com/speakeasy-api/gram/server/internal/conv"
	customdomainsrepo "github.com/speakeasy-api/gram/server/internal/customdomains/repo"
	"github.com/speakeasy-api/gram/server/internal/encryption"
	"github.com/speakeasy-api/gram/server/internal/feature"
	"github.com/speakeasy-api/gram/server/internal/guardian"
	"github.com/speakeasy-api/gram/server/internal/mcp/mcproute"
	"github.com/speakeasy-api/gram/server/internal/mcp/tunnelrouting"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionattempts"
	mcpserversrepo "github.com/speakeasy-api/gram/server/internal/mcpservers/repo"
	metamcprepo "github.com/speakeasy-api/gram/server/internal/metamcp/repo"
	"github.com/speakeasy-api/gram/server/internal/networkingress"
	"github.com/speakeasy-api/gram/server/internal/o11y"
	"github.com/speakeasy-api/gram/server/internal/oauth/protectedresource"
	"github.com/speakeasy-api/gram/server/internal/oauth/registration"
	"github.com/speakeasy-api/gram/server/internal/oautherr"
	"github.com/speakeasy-api/gram/server/internal/oauthui"
	"github.com/speakeasy-api/gram/server/internal/oops"
	organizationsrepo "github.com/speakeasy-api/gram/server/internal/organizations/repo"
	"github.com/speakeasy-api/gram/server/internal/orgencryption"
	"github.com/speakeasy-api/gram/server/internal/orggateway"
	"github.com/speakeasy-api/gram/server/internal/orgserving"
	remotemcprepo "github.com/speakeasy-api/gram/server/internal/remotemcp/repo"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/clientsecrets"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/interceptors"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/remotesessionmetrics"
	remotesessions_repo "github.com/speakeasy-api/gram/server/internal/remotesessions/repo"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/upstreamtokens"
	"github.com/speakeasy-api/gram/server/internal/requestorigin"
	"github.com/speakeasy-api/gram/server/internal/urn"
	"github.com/speakeasy-api/gram/server/internal/usersessions/jwks"
)

// TypedAuthorization pins the server, typed client, registration, tenant and
// subject whose permission started a remote login. It is stored only in trusted
// login state; callbacks revalidate it before accepting a grant.
type TypedAuthorization struct {
	OrganizationID        string             `json:"organization_id"`
	ProjectID             uuid.UUID          `json:"project_id"`
	ServerID              uuid.UUID          `json:"server_id"`
	AuthClientID          uuid.UUID          `json:"auth_client_id"`
	RemoteSessionClientID uuid.UUID          `json:"remote_session_client_id"`
	Subject               urn.SessionSubject `json:"subject"`
}

// HostedPlacement pins the live association used by a hosted server login.
// Resource is always empty for a hosted toolset: an RFC 8707 target of another
// server that shares this registration must never be borrowed.
type HostedPlacement struct {
	// AssociationID is filled when OAuth state is minted; a later reattach is a new placement.
	AssociationID         uuid.UUID `json:"association_id"`
	OrganizationID        string    `json:"organization_id"`
	ProjectID             uuid.UUID `json:"project_id"`
	ServerID              uuid.UUID `json:"server_id"`
	RemoteSessionClientID uuid.UUID `json:"remote_session_client_id"`
	GatewayProjectID      uuid.UUID `json:"gateway_project_id,omitzero"`
	OAuthClientID         string    `json:"oauth_client_id,omitempty"`
}

// ParentChallenge projects the in-flight inbound session AuthnChallengeState
// into the fields the remote leg needs. mcp/ builds this from its
// AuthnChallengeState; remotesessions/ never imports mcp/.
//
// FinalRedirectURI is set by callers that own their own redirect surface
// (e.g. the dashboard's issuer-connect endpoint, which bypasses the consent
// UI). When non-empty, HandleRemoteLoginCallback redirects there after the
// outbound token exchange instead of bouncing back to
// /<RouteBase>/{slug}/connect.
//
// RouteBase is the surface the parent challenge was minted under. Drives
// the post-callback bounce to /<RouteBase>/{slug}/connect.
type ParentChallenge struct {
	TypedAuthorization *TypedAuthorization
	HostedPlacement    *HostedPlacement
	// ConnectionPopup opts this leg into the dashboard’s explicit reconnect completion.
	ConnectionPopup     bool
	ID                  string
	ProjectID           uuid.UUID
	OrganizationID      string
	UserSessionIssuerID uuid.UUID
	Subject             *urn.SessionSubject
	McpSlug             string
	RouteBase           mcproute.Base
	McpServerID         uuid.NullUUID
	MetaMcpServerID     uuid.NullUUID
	// ResourceMcpServerID is the gateway member whose protected resource
	// decides the login's scopes, as McpServerID does for a server login. Set
	// only once the gateway has qualified the client to that member.
	ResourceMcpServerID uuid.NullUUID
	FinalRedirectURI    string
	// ConsentURL is the consent page the callback returns to when it cannot
	// be rebuilt from RouteBase and McpSlug, as on a shared authorization
	// server. Unlike FinalRedirectURI it changes only where the browser goes:
	// the login keeps its consent parent and that parent's browser binding.
	ConsentURL string
	// ConsentServer is the gateway server whose connect page started the
	// login, so the callback returns to that page rather than to the
	// gateway's own. Empty for every other login.
	ConsentServer string
	// Resource is the RFC 8707 resource indicator sent on the authorize
	// redirect and code exchange. Empty omits the parameter.
	Resource string
	// Authority carries only provider-neutral mint-time request authority. It
	// never contains advisory network identity or provider credentials.
	Authority networkingress.Authority
	// BrowserCookieID and BrowserHash bind the login to a host-only browser
	// cookie on the client's callback host. Set only when that host differs
	// from the host holding the parent challenge's callback cookie.
	BrowserCookieID string
	BrowserHash     string
	// Attempt is the connection attempt this login belongs to. Zero records nothing.
	Attempt mcpconnectionattempts.Attempt
	// ClientRequest is what the request starting this login says about its client.
	ClientRequest mcpconnectionattempts.Option
	// ClientName is the MCP client's self-reported name. Empty omits the parameter.
	ClientName string
}

// RemoteLoginState is the per-remote-leg Redis state, keyed by the opaque
// `state` parameter sent to the outbound provider. ~10 minute TTL — same
// budget as the parent AuthnChallengeState.
type RemoteLoginState struct {
	// TypedAuthorization records the exact typed binding that authorized this login.
	// Hosted logins use their server placement instead of a typed binding.
	TypedAuthorization *TypedAuthorization `json:"typed_authorization,omitempty"`
	HostedPlacement    *HostedPlacement    `json:"hosted_placement,omitempty"`
	// ConnectionPopup preserves the server-owned opt-in through upstream redirects and retries.
	ConnectionPopup   bool      `json:"connection_popup,omitempty"`
	ID                string    `json:"id"`
	ParentChallengeID string    `json:"parent_challenge_id"`
	ProjectID         uuid.UUID `json:"project_id"`
	// OrganizationID scopes the callback's client lookup so an organization-level
	// client (project_id NULL) bound to this project's user_session_issuer
	// resolves on the way back. Empty for in-flight states minted before it.
	OrganizationID        string    `json:"organization_id,omitempty"`
	UserSessionIssuerID   uuid.UUID `json:"user_session_issuer_id"`
	RemoteSessionClientID uuid.UUID `json:"remote_session_client_id"`
	TokenEndpoint         string    `json:"token_endpoint"`
	// AssertionIssuer is the RFC 8414 issuer identifier captured with the
	// authorization request. It is the default private_key_jwt audience. Empty
	// for an in-flight state minted by a server from before AIM-156.
	AssertionIssuer string              `json:"assertion_issuer,omitempty"`
	RedirectURI     string              `json:"redirect_uri"`
	CodeVerifier    string              `json:"code_verifier"`
	Resource        string              `json:"resource,omitempty"`
	Subject         *urn.SessionSubject `json:"subject,omitempty"`
	McpSlug         string              `json:"mcp_slug"`
	// RouteBase drives the post-callback redirect to
	// /<RouteBase>/{slug}/connect. Read it through Resolve: empty means
	// mcproute.MCP, and an unserved value fails the callback closed.
	RouteBase       mcproute.Base `json:"route_base,omitempty"`
	McpServerID     uuid.NullUUID `json:"mcp_server_id,omitzero"`
	MetaMcpServerID uuid.NullUUID `json:"meta_mcp_server_id,omitzero"`
	// FinalRedirectURI overrides the default post-callback redirect to
	// /<RouteBase>/{slug}/connect. Set by dashboard-driven flows that
	// own their own popup-close surface (validated against an allow-list
	// before it lands here).
	FinalRedirectURI string `json:"final_redirect_uri,omitempty"`
	// ConsentURL overrides only the consent page the callback returns to,
	// for a consent parent whose page is not at /<RouteBase>/{slug}/connect.
	// Empty for every other login, including states minted before it existed.
	ConsentURL string `json:"consent_url,omitempty"`
	// ConsentServer is the gateway server page the callback returns to.
	ConsentServer string                   `json:"consent_server,omitempty"`
	Authority     networkingress.Authority `json:"authority,omitzero"`
	// Scopes is the requested set, recorded on the session when the response omits scope (RFC 6749 §5.1).
	Scopes []string `json:"scopes,omitempty"`
	// OmitResource keeps Resource off the wire while still recording it on the session.
	OmitResource bool `json:"omit_resource,omitempty"`
	// ResourceRetried marks the single retry leg the callback mints after an
	// invalid_target answer. A retry leg that is refused again fails the login.
	ResourceRetried bool `json:"resource_retried,omitempty"`
	// ClientName is the cleaned MCP client name this login sent, kept for the retry leg.
	ClientName string `json:"client_name,omitempty"`
	// OmitScope records that the operator chose to send no scope, so the
	// retry leg also strips one baked into the authorization endpoint.
	OmitScope bool `json:"omit_scope,omitempty"`
	// ExpectedIssuer is what the RFC 9207 iss parameter must equal; empty skips the check.
	ExpectedIssuer string `json:"expected_issuer,omitempty"`
	// Nonce is echoed by the ID token; empty for states minted before it existed.
	Nonce string `json:"nonce,omitempty"`
	// BrowserCookieID and BrowserHash replace the parent challenge's callback
	// cookie check when the login lands on a different callback host. Empty
	// for same-host logins and states minted before they existed.
	BrowserCookieID string    `json:"browser_cookie_id,omitempty"`
	BrowserHash     string    `json:"browser_hash,omitempty"`
	CreatedAt       time.Time `json:"created_at"`
	// Attempt joins this login to the connection attempt that led to it. Zero records nothing.
	Attempt mcpconnectionattempts.Attempt `json:"attempt,omitzero" msgpack:",omitempty"`
	// ResourceMcpServerID is the gateway member this login qualified to.
	ResourceMcpServerID uuid.NullUUID `json:"resource_mcp_server_id,omitzero"`
	// ProviderHost is the normalized host of the issuer this login went to.
	ProviderHost string `json:"provider_host,omitempty"`
	// RemoteSessionIssuerID is the issuer this login went to.
	RemoteSessionIssuerID uuid.UUID `json:"remote_session_issuer_id,omitzero"`
}

// parent rebuilds the ParentChallenge this state was minted from, so the
// callback can mint a sibling leg for the same login.
func (s RemoteLoginState) parent() ParentChallenge {
	return ParentChallenge{
		TypedAuthorization:  s.TypedAuthorization,
		HostedPlacement:     s.HostedPlacement,
		ConnectionPopup:     s.ConnectionPopup,
		ID:                  s.ParentChallengeID,
		ProjectID:           s.ProjectID,
		OrganizationID:      s.OrganizationID,
		UserSessionIssuerID: s.UserSessionIssuerID,
		Subject:             s.Subject,
		McpSlug:             s.McpSlug,
		RouteBase:           s.RouteBase,
		FinalRedirectURI:    s.FinalRedirectURI,
		ConsentURL:          s.ConsentURL,
		ConsentServer:       s.ConsentServer,
		Resource:            s.Resource,
		McpServerID:         s.McpServerID,
		MetaMcpServerID:     s.MetaMcpServerID,
		// Carried so the retry leg's row names the member. Its scopes come from the first leg.
		ResourceMcpServerID: s.ResourceMcpServerID,
		Authority:           s.Authority,
		BrowserCookieID:     s.BrowserCookieID,
		BrowserHash:         s.BrowserHash,
		Attempt:             s.Attempt,
		ClientRequest:       mcpconnectionattempts.FromRequest(nil),
		ClientName:          s.ClientName,
	}
}

// ConnectionOptions are the details every row of this login carries.
func (s RemoteLoginState) ConnectionOptions() []mcpconnectionattempts.Option {
	return []mcpconnectionattempts.Option{
		mcpconnectionattempts.Provider(s.ProviderHost),
		mcpconnectionattempts.Member(s.ResourceMcpServerID.UUID),
		mcpconnectionattempts.RemoteSessionIssuer(s.RemoteSessionIssuerID),
		mcpconnectionattempts.UserSessionIssuer(s.UserSessionIssuerID),
		mcpconnectionattempts.RemoteSessionClient(s.RemoteSessionClientID),
		mcpconnectionattempts.Subject(s.Subject),
	}
}

// AuthorityHappened maps a failed check of an endpoint's private authority. An
// outage says nothing about the connection.
func AuthorityHappened(err error) (mcpconnectionattempts.Code, mcpconnectionattempts.Option) {
	if errors.Is(err, networkingress.ErrAuthorityUnavailable) {
		return mcpconnectionattempts.CodeInternalError, mcpconnectionattempts.Detail("endpoint_authority_unavailable")
	}
	return mcpconnectionattempts.CodeConnectionChanged, mcpconnectionattempts.Detail("endpoint_authority")
}

var _ cache.CacheableObject[RemoteLoginState] = (*RemoteLoginState)(nil)

func (s RemoteLoginState) CacheKey() string   { return "remoteLogin:" + s.ID }
func (s RemoteLoginState) TTL() time.Duration { return 10 * time.Minute }

// ChallengeManager drives the per-remote OAuth authn-challenge leg.
type ChallengeManager struct {
	connections *mcpconnectionattempts.Recorder
	logger      *slog.Logger
	db          *pgxpool.Pool
	enc         *encryption.Client
	secrets     *clientsecrets.Secrets
	tokens      *upstreamtokens.Tokens
	policy      *guardian.Policy
	tunnels     *tunnelrouting.HTTPClient
	cache       cache.TypedCacheObject[RemoteLoginState]
	locks       cache.Cache
	refresher   *RefreshService
	serverURL   *url.URL

	// origins pins the redirect_uri and client identity URLs each client was
	// registered with, independent of serverURL.
	origins CallbackOrigins

	// revoker pushes RFC 7009 revocations upstream when the consent screen
	// disconnects an outbound session, so the provider drops the tokens rather
	// than only Speakeasy forgetting them.
	revoker *UpstreamRevoker

	// authorizeInterceptors adapt the outgoing outbound authorize request to
	// per-provider, non-standard requirements (e.g. Google's offline access).
	// Injected here rather than via a package-global registry.
	authorizeInterceptors []interceptors.AuthorizeInterceptor

	// metrics carries the unsampled outbound authorize census that the PKCE
	// enforcement decision (AIS-566) reads.
	metrics *remotesessionmetrics.Authorize

	// scopeMetrics counts which precedence step decided each login's scope request.
	scopeMetrics *remotesessionmetrics.ScopeResolution

	// protectedResources resolves the login's protected resource row, probing
	// it within a short budget; nil skips the resource steps of scope resolution.
	protectedResources *protectedresource.Prober

	registrationTelemetry registration.Recorder

	// privateAuthorityValidator is injected at construction. The callback package
	// owns state mechanics; the caller owns endpoint resolution.
	privateAuthorityValidator   PrivateAuthorityValidator
	typedAuthorizationValidator TypedAuthorizationValidator

	// idTokens verifies the ID token a code exchange or refresh returns.
	idTokens IDTokenVerifier

	// assertions signs outbound private_key_jwt client authentication.
	assertions TokenEndpointAssertionSigner

	// issuerMetadata refreshes an issuer's stored metadata when a flow uses it; nil leaves the stored row as is.
	issuerMetadata *IssuerMetadataRefresher
	// enricher asks the issuer's userinfo and introspection endpoints about a grant.
	enricher *SessionEnricher

	// auditLogger records automatic registration rotations in the affected
	// organization's audit feed, credited to the system principal.
	auditLogger *audit.Logger

	// rotator replaces a client registration the issuer no longer recognizes
	// before the authorize redirect is minted.
	rotator *ClientRotator

	// clientCredentials obtains the outbound credential a self client holds
	// for itself.
	clientCredentials ClientCredentialSource

	// clientCredentialBuilder builds clientCredentials once the manager is
	// constructed; nil leaves self clients unsupported.
	clientCredentialBuilder func(*ChallengeManager) ClientCredentialSource

	// features decides per organization whether a client's MCP servers are
	// the ones it is associated with when its resource is derived; nil keeps
	// its issuer bindings.
	features feature.Provider

	// beforeResolvedRecheck runs, when set by a test, between resolving a
	// user's own grant and rechecking it, so the test can change the row in
	// that window.
	beforeResolvedRecheck func()
}

// RemoteGrant is a grant the remote login callback committed, keyed to the
// consent challenge it belongs to.
type RemoteGrant struct {
	// ConnectionPopup opts the callback into exact dashboard reconnect handling.
	ConnectionPopup bool
	// ParentChallengeID is the consent challenge the login was started from.
	ParentChallengeID string
	// UserSessionIssuerID is the issuer that challenge was minted for.
	UserSessionIssuerID uuid.UUID
	// RemoteSessionClientID is the client the grant was stored against.
	RemoteSessionClientID uuid.UUID
	// Subject is who holds the grant.
	Subject urn.SessionSubject
	// RemoteSessionID and RemoteSessionUpdatedAt identify the exact stored credential committed by the callback.
	RemoteSessionID        uuid.UUID
	RemoteSessionUpdatedAt time.Time
	// GrantGeneration pins the authorization decision even if the same row is reauthorized later.
	GrantGeneration int64
}

// RemoteLoginResult is where the callback sends the browser next.
type RemoteLoginResult struct {
	RedirectURL string
	// Grant is the committed grant, nil on cancellation or an upstream retry.
	Grant *RemoteGrant
}

// PrivateAuthorityValidator revalidates a private endpoint without introducing
// a remotesessions -> mcp dependency.
type PrivateAuthorityValidator func(context.Context, RemoteLoginState) error

type ChallengeManagerOption func(*ChallengeManager)

// WithClientSecrets installs the process's client secret seam, which knows
// the organization encryption configured in the process. Without it the
// manager seals and opens client secrets as a process without organization
// encryption: platform_key works and every other transition state fails
// closed. Production wiring always passes it.
func WithClientSecrets(secrets *clientsecrets.Secrets) ChallengeManagerOption {
	return func(m *ChallengeManager) {
		m.secrets = secrets
	}
}

// WithUpstreamTokens installs the process's outbound token seam, which knows the
// organization encryption configured in the process. Without it the manager
// seals and opens stored outbound tokens as a process without organization
// encryption: platform_key works and every other transition state fails
// closed. Production wiring always passes it.
func WithUpstreamTokens(tokens *upstreamtokens.Tokens) ChallengeManagerOption {
	return func(m *ChallengeManager) {
		m.tokens = tokens
	}
}

// UpstreamTokens is the seam the manager opens and stores outbound tokens
// with, for components built over the same manager.
func (m *ChallengeManager) UpstreamTokens() *upstreamtokens.Tokens {
	return m.tokens
}

func WithPrivateAuthorityValidator(validator PrivateAuthorityValidator) ChallengeManagerOption {
	return func(m *ChallengeManager) {
		m.privateAuthorityValidator = validator
	}
}

// TypedAuthorizationValidator revalidates the recorded typed binding and
// subject permission without a remotesessions -> mcp dependency.
type TypedAuthorizationValidator func(context.Context, RemoteLoginState) error

// WithTypedAuthorizationValidator installs the live typed binding authorizer.
func WithTypedAuthorizationValidator(validator TypedAuthorizationValidator) ChallengeManagerOption {
	return func(m *ChallengeManager) { m.typedAuthorizationValidator = validator }
}

// SetTypedAuthorizationValidator wires the owning MCP service before serving requests.
func (m *ChallengeManager) SetTypedAuthorizationValidator(validator TypedAuthorizationValidator) {
	m.typedAuthorizationValidator = validator
}

// ErrTypedAuthorizationDenied distinguishes a changed binding or permission from an unavailable validator.
var ErrTypedAuthorizationDenied = errors.New("typed connection is not authorized")

// Preserve the denial contract while distinguishing its recording provenance.
var (
	ErrTypedAuthorizationChanged       = fmt.Errorf("%w: connection changed", ErrTypedAuthorizationDenied)
	ErrTypedAuthorizationInvalid       = fmt.Errorf("%w: invalid stored authorization", ErrTypedAuthorizationDenied)
	ErrTypedAuthorizationConfiguration = fmt.Errorf("%w: connection setup is ambiguous", ErrTypedAuthorizationDenied)

	// errOrganizationNotServed is a changed connection whose organization Speakeasy no longer serves.
	errOrganizationNotServed = fmt.Errorf("%w: organization not served", ErrTypedAuthorizationChanged)
)

// TypedAuthorizationHappened classifies a typed authorization refusal.
func TypedAuthorizationHappened(err error) mcpconnectionattempts.Code {
	switch {
	case errors.Is(err, ErrTypedAuthorizationInvalid):
		return mcpconnectionattempts.CodeInternalError
	case errors.Is(err, errOrganizationNotServed):
		return mcpconnectionattempts.CodeOrganizationNotServed
	case errors.Is(err, ErrTypedAuthorizationChanged):
		return mcpconnectionattempts.CodeConnectionChanged
	case errors.Is(err, ErrTypedAuthorizationConfiguration):
		return mcpconnectionattempts.CodeConfigurationRequired
	case errors.Is(err, ErrTypedAuthorizationDenied):
		return mcpconnectionattempts.CodeNoServerAccess
	}
	return mcpconnectionattempts.CodeInternalError
}

// TypedAuthorizationReason explains a typed authorization refusal on the error page as TypedAuthorizationHappened records it.
func TypedAuthorizationReason(err error) oauthui.Reason {
	if !errors.Is(err, ErrTypedAuthorizationDenied) {
		return oauthui.ReasonDefault
	}
	return refusalReason(TypedAuthorizationHappened(err), "", 0)
}

// refusalReason explains a recorded sign-in refusal on the error page. oauthCode and status are the provider's answer; status is 0 at the authorize callback or without an answer.
func refusalReason(code mcpconnectionattempts.Code, oauthCode string, status int) oauthui.Reason {
	// Only a refusal, not a rate limit or an outage, says the setup needs fixing.
	setup := status == 0 || (status/100 == 4 && status != http.StatusTooManyRequests)
	switch oauthCode {
	case oautherr.CodeInvalidRequest, oautherr.CodeUnsupportedGrantType, oautherr.CodeUnsupportedResponseType:
		if setup {
			return oauthui.ReasonSignInSetup
		}
	}
	switch code {
	case mcpconnectionattempts.CodeNoServerAccess:
		return oauthui.ReasonNoServerAccess
	case mcpconnectionattempts.CodeCredentialMisconfigured, mcpconnectionattempts.CodeProviderOAuthInvalidScope:
		if setup {
			return oauthui.ReasonSignInSetup
		}
		return oauthui.ReasonDefault
	case mcpconnectionattempts.CodeInternalError:
		return oauthui.ReasonInternal
	default:
		return oauthui.ReasonDefault
	}
}

func (m *ChallengeManager) validateTypedAuthorization(ctx context.Context, state RemoteLoginState) error {
	if state.TypedAuthorization == nil {
		return nil
	}
	if m.typedAuthorizationValidator == nil {
		return errors.New("typed authorization validator is unavailable")
	}
	return m.typedAuthorizationValidator(ctx, state)
}

// validateHostedPlacementState rejects incomplete or contradictory callback
// state before any lookup. Gateway project scope is independent of the
// member's project, particularly for the organization-wide derived gateway.
func (s RemoteLoginState) validateHostedPlacementState() error {
	a := s.HostedPlacement
	if a == nil || s.TypedAuthorization != nil || s.Subject == nil || s.Subject.IsZero() ||
		a.OrganizationID == "" || a.OrganizationID != s.OrganizationID || a.ProjectID == uuid.Nil || a.ProjectID != s.ProjectID ||
		a.ServerID == uuid.Nil || a.RemoteSessionClientID == uuid.Nil || a.RemoteSessionClientID != s.RemoteSessionClientID ||
		s.UserSessionIssuerID == uuid.Nil || s.RemoteSessionIssuerID == uuid.Nil || s.Resource != "" {
		return ErrTypedAuthorizationInvalid
	}
	switch {
	case s.RouteBase == mcproute.OrganizationGateway:
		expectedGatewayID := orggateway.GatewayID(s.OrganizationID)
		if a.GatewayProjectID != uuid.Nil {
			if a.GatewayProjectID != a.ProjectID {
				return ErrTypedAuthorizationInvalid
			}
			expectedGatewayID = orggateway.ProjectGatewayID(s.OrganizationID, a.GatewayProjectID)
		}
		if s.McpServerID.Valid || !s.MetaMcpServerID.Valid || s.MetaMcpServerID.UUID != expectedGatewayID {
			return ErrTypedAuthorizationInvalid
		}
	case s.MetaMcpServerID.Valid:
		if s.McpServerID.Valid || a.GatewayProjectID != a.ProjectID {
			return ErrTypedAuthorizationInvalid
		}
	default:
		if !s.McpServerID.Valid || s.McpServerID.UUID != a.ServerID || a.GatewayProjectID != uuid.Nil {
			return ErrTypedAuthorizationInvalid
		}
	}
	if !s.ResourceMcpServerID.Valid || s.ResourceMcpServerID.UUID != a.ServerID {
		return ErrTypedAuthorizationInvalid
	}
	return nil
}

// liveHostedPlacement reads the exact placement, including the inbound issuer.
func (s RemoteLoginState) liveHostedPlacement(ctx context.Context, db remotesessions_repo.DBTX) (uuid.UUID, error) {
	a := s.HostedPlacement
	id, err := remotesessions_repo.New(db).GetHostedRemoteLoginPlacement(ctx, remotesessions_repo.GetHostedRemoteLoginPlacementParams{
		McpServerID: a.ServerID, ProjectID: a.ProjectID, OrganizationID: a.OrganizationID, RemoteSessionClientID: a.RemoteSessionClientID,
		UserSessionIssuerID: s.UserSessionIssuerID, DirectServer: s.McpServerID.Valid, RemoteSessionIssuerID: s.RemoteSessionIssuerID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return uuid.Nil, ErrTypedAuthorizationChanged
	}
	if err != nil {
		return uuid.Nil, fmt.Errorf("read hosted login placement: %w", err)
	}
	return id, nil
}

// validateHostedPlacement verifies the same association, not a detach and
// reattach with the same registration. With locked=true the caller already
// holds the project, server, inbound issuer, outbound issuer and client.
// Cleanup paths need not take the server lock, so also lock the association.
func (s RemoteLoginState) validateHostedPlacement(ctx context.Context, db remotesessions_repo.DBTX, locked bool) error {
	id, err := s.liveHostedPlacement(ctx, db)
	if err != nil {
		return err
	}
	if id != s.HostedPlacement.AssociationID {
		return ErrTypedAuthorizationChanged
	}
	if locked {
		if _, err := remotesessions_repo.New(db).LockHostedRemoteLoginPlacement(ctx, id); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrTypedAuthorizationChanged
			}
			return fmt.Errorf("lock hosted login placement: %w", err)
		}
	}
	return nil
}

// errRemoteLoginOrganizationLookup marks a database error while checking the
// organization's serving eligibility, so callers report it as an operational
// failure rather than revoked authorization.
var errRemoteLoginOrganizationLookup = errors.New("load remote login organization")

func remoteLoginAuthorizationError(ctx context.Context, logger *slog.Logger, t *mcpconnectionattempts.Tracker, err error) error {
	if errors.Is(err, errRemoteLoginOrganizationLookup) {
		t.Refuse(ctx, mcpconnectionattempts.CodeInternalError)
		return oops.E(oops.CodeUnexpected, err, "load remote login organization").LogError(ctx, logger)
	}
	t.Refuse(ctx, TypedAuthorizationHappened(err))
	return fmt.Errorf("complete remote login: %w", oops.WithBrowserReason(oops.E(oops.CodeUnauthorized, err, "connection authorization is no longer valid").LogWarn(ctx, logger), TypedAuthorizationReason(err)))
}

func (m *ChallengeManager) validateRemoteLoginAuthorization(ctx context.Context, state RemoteLoginState) error {
	organization, err := organizationsrepo.New(m.db).GetOrganizationMetadata(ctx, state.OrganizationID)
	if errors.Is(err, pgx.ErrNoRows) {
		return errOrganizationNotServed
	}
	if err != nil {
		return fmt.Errorf("%w: %w", errRemoteLoginOrganizationLookup, err)
	}
	if refusal := orgserving.Check(organization); refusal != orgserving.RefusalNone {
		m.logger.InfoContext(ctx, "remote login organization is not served", attr.SlogOrganizationID(organization.ID), attr.SlogReason(string(refusal)))
		return errOrganizationNotServed
	}
	if state.HostedPlacement != nil {
		if err := state.validateHostedPlacementState(); err != nil {
			return err
		}
		if err := state.validateHostedPlacement(ctx, m.db, false); err != nil {
			return err
		}
		if state.MetaMcpServerID.Valid {
			if err := state.validateHostedGateway(ctx, m.db, false); err != nil {
				return err
			}
		}
		if m.typedAuthorizationValidator == nil {
			return errors.New("hosted login subject validator is unavailable")
		}
		return m.typedAuthorizationValidator(ctx, state)
	}
	if state.TypedAuthorization != nil {
		return m.validateTypedAuthorization(ctx, state)
	}
	// A cached gateway callback without exact placement cannot be committed
	// safely. Require a new consent instead of reconstructing it from live
	// inventory that may describe a different placement.
	if state.MetaMcpServerID.Valid || state.RouteBase == mcproute.OrganizationGateway {
		return ErrTypedAuthorizationChanged
	}
	if state.McpServerID.Valid {
		srv, err := mcpserversrepo.New(m.db).GetMCPServerByIDAndOrganizationID(ctx, mcpserversrepo.GetMCPServerByIDAndOrganizationIDParams{ID: state.McpServerID.UUID, OrganizationID: state.OrganizationID})
		if errors.Is(err, pgx.ErrNoRows) || (err == nil && (srv.ToolsetID.Valid || srv.ProjectID != state.ProjectID)) {
			return ErrTypedAuthorizationChanged
		}
		if err != nil {
			return fmt.Errorf("check remote login server kind: %w", err)
		}
	}
	return nil
}

// validateHostedGateway checks the current inbound issuer and, for a
// stored gateway, optionally locks the gateway before the member server.
func (s RemoteLoginState) validateHostedGateway(ctx context.Context, db remotesessions_repo.DBTX, lock bool) error {
	if s.RouteBase == mcproute.OrganizationGateway {
		organization, err := organizationsrepo.New(db).GetOrganizationMetadata(ctx, s.OrganizationID)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrTypedAuthorizationChanged
		}
		if err != nil {
			return fmt.Errorf("load hosted login organization: %w", err)
		}
		issuer, unavailable, err := orggateway.Availability(ctx, db, organization)
		if err != nil {
			return fmt.Errorf("check hosted organization gateway: %w", err)
		}
		if unavailable != orggateway.UnavailabilityNone || issuer != s.UserSessionIssuerID {
			return ErrTypedAuthorizationChanged
		}
		return nil
	}
	meta := metamcprepo.New(db)
	var gateway metamcprepo.MetaMcpServer
	var err error
	if lock {
		gateway, err = meta.LockMetaMCPServer(ctx, metamcprepo.LockMetaMCPServerParams{ID: s.MetaMcpServerID.UUID, OrganizationID: s.OrganizationID, ProjectID: s.ProjectID})
	} else {
		gateway, err = meta.GetMetaMCPServerByIDAndProjectID(ctx, metamcprepo.GetMetaMCPServerByIDAndProjectIDParams{ID: s.MetaMcpServerID.UUID, ProjectID: s.ProjectID})
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrTypedAuthorizationChanged
	}
	if err != nil {
		return fmt.Errorf("read hosted login gateway: %w", err)
	}
	if gateway.OrganizationID != s.OrganizationID || !gateway.UserSessionIssuerID.Valid || gateway.UserSessionIssuerID.UUID != s.UserSessionIssuerID {
		return ErrTypedAuthorizationChanged
	}
	return nil
}

// lockHostedGatewayMember keeps the exact stored membership stable through
// commit. Take it after the server lock, since server deletions can remove
// membership rows while holding their server row.
func (s RemoteLoginState) lockHostedGatewayMember(ctx context.Context, db remotesessions_repo.DBTX) error {
	meta := metamcprepo.New(db)
	members, err := meta.ListMetaMCPMembers(ctx, metamcprepo.ListMetaMCPMembersParams{MetaMcpServerID: s.MetaMcpServerID.UUID, ProjectID: s.ProjectID})
	if err != nil {
		return fmt.Errorf("list hosted login gateway members: %w", err)
	}
	for _, member := range members {
		if member.McpServerID == s.HostedPlacement.ServerID {
			got, err := meta.LockMetaMCPMember(ctx, metamcprepo.LockMetaMCPMemberParams{ID: member.ID, ProjectID: s.ProjectID})
			if errors.Is(err, pgx.ErrNoRows) || (err == nil && (got.McpServerID != member.McpServerID || got.MetaMcpServerID != s.MetaMcpServerID.UUID)) {
				return ErrTypedAuthorizationChanged
			}
			if err != nil {
				return fmt.Errorf("lock hosted login gateway member: %w", err)
			}
			return nil
		}
	}
	return ErrTypedAuthorizationChanged
}

// WithRegistrationAuditLogger records automatic client registration rotations
// in the organization's audit feed, credited to the system principal.
func WithRegistrationAuditLogger(auditLogger *audit.Logger) ChallengeManagerOption {
	return func(m *ChallengeManager) { m.auditLogger = auditLogger }
}

// WithIDTokenVerifier enables identity capture from ID tokens on the exchange and the manager's refreshes.
func WithIDTokenVerifier(verifier IDTokenVerifier) ChallengeManagerOption {
	return func(m *ChallengeManager) { m.idTokens = verifier }
}

// WithIssuerMetadataRefresher refreshes issuer metadata on use from the consent render and the manager's refreshes.
func WithIssuerMetadataRefresher(refresher *IssuerMetadataRefresher) ChallengeManagerOption {
	return func(m *ChallengeManager) { m.issuerMetadata = refresher }
}

// WithSessionEnricher replaces the default enricher, which is unpaced and
// cannot verify signed introspection responses.
func WithSessionEnricher(enricher *SessionEnricher) ChallengeManagerOption {
	return func(m *ChallengeManager) { m.enricher = enricher }
}

func WithTokenEndpointAssertionSigner(signer TokenEndpointAssertionSigner) ChallengeManagerOption {
	return func(m *ChallengeManager) { m.assertions = signer }
}

// WithCallbackOrigins replaces the default origins, which pin every client to
// the server URL.
func WithCallbackOrigins(origins CallbackOrigins) ChallengeManagerOption {
	return func(m *ChallengeManager) { m.origins = origins }
}

// WithConnectionRecorder records provider sign-in steps. Without it nothing is recorded.
func WithConnectionRecorder(recorder *mcpconnectionattempts.Recorder) ChallengeManagerOption {
	return func(m *ChallengeManager) { m.connections = recorder }
}

// WithProtectedResourceProber lets logins read, and when the organization is
// enrolled probe, the protected resource row of the MCP server they are for.
// It is the same prober the proxy refreshes rows with, so one replica has one
// writer. Without it the login never consults a resource row.
func WithProtectedResourceProber(prober *protectedresource.Prober) ChallengeManagerOption {
	return func(m *ChallengeManager) { m.protectedResources = prober }
}

// WithFeatureFlags evaluates the per-organization rollout flags that decide
// which MCP servers a client is attached to when its resource is derived.
func WithFeatureFlags(flags feature.Provider) ChallengeManagerOption {
	return func(m *ChallengeManager) { m.features = flags }
}

func NewChallengeManager(
	logger *slog.Logger,
	tracerProvider trace.TracerProvider,
	meterProvider metric.MeterProvider,
	db *pgxpool.Pool,
	enc *encryption.Client,
	policy *guardian.Policy,
	tunnels *tunnelrouting.HTTPClient,
	cacheImpl cache.Cache,
	serverURL *url.URL,
	options ...ChallengeManagerOption,
) *ChallengeManager {
	logger = logger.With(attr.SlogComponent("remotesessions_challenge"))
	manager := &ChallengeManager{
		logger:  logger,
		db:      db,
		enc:     enc,
		secrets: nil,
		tokens:  nil,
		policy:  policy,
		tunnels: tunnels,
		cache: cache.NewTypedObjectCache[RemoteLoginState](
			logger.With(attr.SlogCacheNamespace("remote_login")),
			cacheImpl,
			cache.SuffixNone,
		),
		locks:          cacheImpl,
		connections:    nil,
		refresher:      nil,
		issuerMetadata: nil,
		serverURL:      serverURL,
		origins:        DefaultCallbackOrigins(serverURL),
		revoker:        NewUpstreamRevoker(logger, tracerProvider, meterProvider, db, enc, nil, nil, policy, tunnels),
		authorizeInterceptors: []interceptors.AuthorizeInterceptor{
			interceptors.NewGoogle(logger),
		},
		metrics:                     remotesessionmetrics.NewAuthorize(logger, meterProvider),
		scopeMetrics:                remotesessionmetrics.NewScopeResolution(logger, meterProvider),
		protectedResources:          nil,
		registrationTelemetry:       registration.NewMetrics(logger, meterProvider),
		privateAuthorityValidator:   nil,
		typedAuthorizationValidator: nil,
		idTokens:                    NoIDTokenVerifier(),
		enricher:                    nil,
		auditLogger:                 audit.NewLogger(),
		rotator:                     nil,
		assertions:                  unavailableTokenEndpointAssertionSigner{},
		clientCredentials:           unconfiguredClientCredentialSource{},
		clientCredentialBuilder:     nil,
		features:                    nil,
		beforeResolvedRecheck:       nil,
	}
	for _, option := range options {
		option(manager)
	}
	if manager.secrets == nil {
		manager.secrets = clientsecrets.WithoutOrganizationEncryption(logger, db, enc)
	}
	if manager.tokens == nil {
		manager.tokens = upstreamtokens.WithoutOrganizationEncryption(logger, db, enc)
	}
	manager.revoker.assertions = manager.assertions
	manager.revoker.secrets = manager.secrets
	manager.revoker.tokens = manager.tokens
	if manager.enricher == nil {
		manager.enricher = NewSessionEnricher(logger, enc, policy, nil, nil, tunnels, manager.issuerMetadata)
	}
	// The manager's own refreshes restate identity with the same verifier.
	manager.refresher = NewRefreshService(logger, meterProvider, db, enc, policy, tunnels, cacheImpl, WithRefreshClientSecrets(manager.secrets), WithRefreshUpstreamTokens(manager.tokens), WithRefreshIDTokenVerifier(manager.idTokens), WithRefreshIssuerMetadataRefresher(manager.issuerMetadata), WithRefreshSessionEnricher(manager.enricher), WithRefreshTokenEndpointAssertionSigner(manager.assertions), WithRefreshConnectionRecorder(manager.connections), WithRefreshFeatureFlags(manager.features))
	manager.rotator = NewClientRotator(logger, db, enc, manager.secrets, policy, tunnels, cacheImpl, serverURL, manager.revoker, manager.auditLogger, manager.registrationTelemetry)
	manager.rotator.origins = manager.origins
	if manager.clientCredentialBuilder != nil {
		manager.clientCredentials = manager.clientCredentialBuilder(manager)
	}
	return manager
}

// Client is the joined view of a remote_session_client + its
// remote_session_issuer used by BuildAuthorizationUrl and the consent
// renderer. Kept as a package value type so mcp/ can pass it back to us
// without re-querying.
type Client struct {
	ID uuid.UUID

	// ProjectID is the project that owns the client, invalid for an
	// organization-level or catalog client.
	ProjectID uuid.NullUUID

	RemoteSessionIssuerID uuid.UUID
	ExternalClientID      string
	IssuerSlug            string

	// IssuerName is the issuer's operator-set display name, nil when unset.
	// WithCatalogBranding may fill it and IssuerLogoAssetID from the catalog.
	IssuerName *string

	// IssuerLogoAssetID references the issuer's logo image in the assets
	// store, invalid when the issuer has no logo.
	IssuerLogoAssetID uuid.NullUUID

	// IssuerDocumentationURL is the issuer's stored service_documentation
	// link, empty when unset.
	IssuerDocumentationURL string

	// IssuerPolicyURL is the issuer's stored op_policy_uri link, empty when
	// unset.
	IssuerPolicyURL string

	// IssuerTosURL is the issuer's stored op_tos_uri link, empty when unset.
	IssuerTosURL string

	// ResourceIdentifier is the RFC 9728 resource the fields below were read for; empty when never captured.
	ResourceIdentifier string

	// ResourceName is the resource's own display name (RFC 9728 resource_name); empty when unset.
	ResourceName string

	// ResourceDocumentationURL, ResourcePolicyURL, and ResourceTosURL are the resource's own links; empty when unset.
	ResourceDocumentationURL string
	ResourcePolicyURL        string
	ResourceTosURL           string

	IssuerURL string

	// IssuerIdentifier is the stored issuer verbatim; what iss must equal.
	IssuerIdentifier string
	// ClientAssertionIssuer preserves the exact RFC 8414 issuer identifier for
	// private_key_jwt aud claims, including a significant trailing slash.
	ClientAssertionIssuer string

	AuthorizationEndpoint string
	TokenEndpoint         string
	// ClientScope is the client's stored scope (PRM scopes_supported at
	// registration, or an operator's); the base of the request when non-empty.
	ClientScope           []string
	IssuerScopesSupported []string

	// IssuerScopeOverride is the operator-pinned scope request on the issuer.
	// Empty when unset; set, it is requested verbatim.
	IssuerScopeOverride []string

	// IssuerOmitScopeFallback sends no scope where the catalogue would be the last resort.
	IssuerOmitScopeFallback bool

	// IssuerResourceIndicatorSupported is an operator's answer to whether the
	// issuer accepts the RFC 8707 resource parameter. Nil sends it.
	IssuerResourceIndicatorSupported *bool

	// IssuerAuthorizationResponseIssParameterSupported makes the callback require and validate iss.
	IssuerAuthorizationResponseIssParameterSupported bool

	// IssuerCodeChallengeMethodsSupported carries the issuer's stored
	// code_challenge_methods_supported for flow-time PKCE telemetry. Nil means
	// the column is NULL (never captured) — distinct from an empty slice
	// (captured; the issuer advertises no methods), so it must not be run
	// through nil-collapsing copy idioms.
	IssuerCodeChallengeMethodsSupported []string

	Audience    string
	Passthrough bool
	// ForwardClientName opts this provider into receiving the MCP client's name.
	ForwardClientName bool

	// LegacyCallbackUrl flips BuildAuthorizationUrl onto the
	// /oauth/callback redirect_uri (with a JSON state carrying
	// remote_sessions=true) so a client registered against the old
	// oauth_proxy_servers URL keeps working without re-registration.
	LegacyCallbackUrl bool

	// CallbackBaseURL is the origin the client registered its redirect_uri
	// on. Invalid (NULL) resolves to the pinned outbound callback origin.
	CallbackBaseURL pgtype.Text

	// IssuerRegistrationEndpoint is the RFC 7591 registration endpoint the
	// client's issuer publishes, as discovery last refreshed it; empty when
	// the issuer publishes none. A client whose issuer publishes no endpoint
	// is never re-registered automatically, since Speakeasy has nowhere to do it.
	IssuerRegistrationEndpoint string

	// ClientSecretExpiresAt is when the issuer said the client secret expires,
	// nil when it reported no expiry or the value was never recorded.
	ClientSecretExpiresAt *time.Time

	// UpstreamRejectedAt is when the issuer's token endpoint last answered
	// invalid_client for this client_id, nil while the registration is in good
	// standing.
	UpstreamRejectedAt *time.Time

	// CredentialOwner is who the client's outbound credential belongs to. A
	// CredentialOwnerSelf client is never connected by a subject: it has no
	// consent card, connect step or authorize redirect.
	CredentialOwner CredentialOwner
}

// CanStartSignIn reports whether the client's authorization server can start a browser sign-in.
func (c Client) CanStartSignIn() bool { return c.AuthorizationEndpoint != "" }

// needsRegistrationRotation reports whether the client's outbound registration
// should be replaced before sending a user to the authorize endpoint: the
// issuer has rejected the client_id, or the secret it issued has expired. A
// client whose issuer publishes no registration endpoint is never rotated
// here, since Speakeasy has nowhere to re-register it. Neither is a self
// client, which an administrator provisioned and nobody sends to the
// authorize endpoint.
func (c Client) needsRegistrationRotation(now time.Time) (RotationTrigger, bool) {
	if c.IssuerRegistrationEndpoint == "" || c.CredentialOwner == CredentialOwnerSelf {
		return "", false
	}
	switch {
	case c.UpstreamRejectedAt != nil:
		return RotationTriggerUpstreamRejected, true
	case c.ClientSecretExpiresAt != nil && !c.ClientSecretExpiresAt.After(now):
		return RotationTriggerSecretExpired, true
	default:
		return "", false
	}
}

// standardScopes are added to a challenge when the resource advertises them:
// openid, email, profile for identity; offline_access for a refresh token.
var standardScopes = []string{"openid", "email", "profile", "offline_access"}

// ResourceScopes is what the protected resource a login is for says about
// scopes. The zero value is a login with no resource row.
type ResourceScopes struct {
	// Pin is the operator's scope_override on the resource; nil when unset.
	Pin []string

	// ChallengeScopes is the scope param of the resource's last
	// WWW-Authenticate challenge; nil when none was seen.
	ChallengeScopes []string

	// ScopesSupported is the resource's advertised list: nil when unknown,
	// empty when the document names none.
	ScopesSupported []string

	// Live reports that ScopesSupported was read during this login rather than from the cached row.
	Live bool

	// UseDiscovered applies ChallengeScopes, Pin, and ScopesSupported as
	// request bases; off, the resolution is the issuer-only one.
	UseDiscovered bool
}

// ScopeResolution is the authorize scope set and how it was decided.
type ScopeResolution struct {
	// Scopes is the scope parameter to send; empty sends none.
	Scopes []string

	// Widened lists the standard scopes appended to a challenge base.
	Widened []string

	// Source is the precedence step that supplied the base.
	Source remotesessionmetrics.ScopeSource

	// Unadvertised lists pinned scopes the resource's advertised list lacks,
	// when it advertises one. They are sent regardless.
	Unadvertised []string
}

// RequestedScopes resolves the authorize scope set, in order: the client's
// scope, the resource's challenge scopes, the resource pin, the resource's
// scopes_supported, the issuer's override, the issuer's scopes_supported.
// Operator-set scopes (client scope, pin, override) are sent exactly as set.
// A challenge gains the standard scopes the resource itself advertises; the
// advertised lists already carry whichever their own server offers. Without
// resource discovery (no prober) the issuer's override still beats the
// client's scope.
func (c Client) RequestedScopes(resource ResourceScopes) ScopeResolution {
	asSet := func(scopes []string, source remotesessionmetrics.ScopeSource) ScopeResolution {
		return ScopeResolution{Scopes: slices.Clone(scopes), Widened: nil, Source: source, Unadvertised: nil}
	}
	switch {
	case !resource.UseDiscovered && len(c.IssuerScopeOverride) > 0:
		return asSet(c.IssuerScopeOverride, remotesessionmetrics.ScopeSourceIssuerOverride)
	case len(c.ClientScope) > 0:
		return asSet(c.ClientScope, remotesessionmetrics.ScopeSourceClientScope)
	case resource.UseDiscovered && len(resource.ChallengeScopes) > 0:
		scopes, widened := withStandardScopes(resource.ChallengeScopes, resource.ScopesSupported)
		return ScopeResolution{Scopes: scopes, Widened: widened, Source: remotesessionmetrics.ScopeSourceChallengeScope, Unadvertised: nil}
	case resource.UseDiscovered && len(resource.Pin) > 0:
		out := asSet(resource.Pin, remotesessionmetrics.ScopeSourceResourcePin)
		if resource.ScopesSupported != nil {
			for _, scope := range resource.Pin {
				if !slices.Contains(resource.ScopesSupported, scope) {
					out.Unadvertised = append(out.Unadvertised, scope)
				}
			}
		}
		return out
	case resource.UseDiscovered && len(resource.ScopesSupported) > 0:
		if resource.Live {
			return asSet(resource.ScopesSupported, remotesessionmetrics.ScopeSourceLiveResource)
		}
		return asSet(resource.ScopesSupported, remotesessionmetrics.ScopeSourceCachedResource)
	case len(c.IssuerScopeOverride) > 0:
		return asSet(c.IssuerScopeOverride, remotesessionmetrics.ScopeSourceIssuerOverride)
	default:
		return c.issuerCatalogueScopes()
	}
}

// issuerCatalogueScopes is the last resort: the issuer's whole
// scopes_supported, or nothing when it advertises none or is set to omit.
func (c Client) issuerCatalogueScopes() ScopeResolution {
	if c.IssuerOmitScopeFallback {
		return ScopeResolution{Scopes: nil, Widened: nil, Source: remotesessionmetrics.ScopeSourceIssuerOmitted, Unadvertised: nil}
	}
	if len(c.IssuerScopesSupported) == 0 {
		return ScopeResolution{Scopes: nil, Widened: nil, Source: remotesessionmetrics.ScopeSourceNone, Unadvertised: nil}
	}
	return ScopeResolution{Scopes: slices.Clone(c.IssuerScopesSupported), Widened: nil, Source: remotesessionmetrics.ScopeSourceIssuerCatalogue, Unadvertised: nil}
}

// withStandardScopes copies base and appends each standard scope in offered
// that base lacks, returning what was appended.
func withStandardScopes(base, offered []string) (scopes []string, widened []string) {
	scopes = slices.Clone(base)
	for _, scope := range standardScopes {
		if slices.Contains(scopes, scope) || !slices.Contains(offered, scope) {
			continue
		}
		scopes = append(scopes, scope)
		widened = append(widened, scope)
	}
	return scopes, widened
}

// ResourceScopeDiscoveryEnabled reports whether logins consult the protected
// resource row (its challenge scopes, pin, and advertised list) when deciding
// their scope request. Only a manager without a prober reads as off, so the
// consent card and the login always agree.
func (m *ChallengeManager) ResourceScopeDiscoveryEnabled() bool {
	return m.protectedResources != nil
}

// CachedResourceScopesForServer is the protected resource row of a
// remote-backed MCP server as it stands, keyed the way a login for that
// server resolves it, for callers that must not probe. resourceURL is the
// server's upstream URL the row is keyed by. ok is false when the server is
// not remote-backed or its resource has no row.
func (m *ChallengeManager) CachedResourceScopesForServer(ctx context.Context, projectID uuid.UUID, mcpServerID uuid.NullUUID, useDiscovered bool) (scopes ResourceScopes, resourceURL string, ok bool) {
	none := ResourceScopes{Pin: nil, ChallengeScopes: nil, ScopesSupported: nil, Live: false, UseDiscovered: useDiscovered}
	if !mcpServerID.Valid {
		return none, "", false
	}
	resourceURL, err := remotesessions_repo.New(m.db).GetRemoteURLForMcpServer(ctx, remotesessions_repo.GetRemoteURLForMcpServerParams{McpServerID: mcpServerID.UUID, ProjectID: projectID})
	if err != nil {
		if !errors.Is(err, pgx.ErrNoRows) {
			m.logger.ErrorContext(ctx, "get remote url for mcp server", attr.SlogError(err), attr.SlogProjectID(projectID.String()))
		}
		return none, "", false
	}
	scopes, found, err := CachedResourceScopes(ctx, m.db, projectID, resourceURL, useDiscovered)
	if err != nil {
		m.logger.ErrorContext(ctx, "get remote protected resource for mcp server", attr.SlogError(err), attr.SlogProjectID(projectID.String()))
		return none, resourceURL, false
	}
	return scopes, resourceURL, found
}

// CachedResourceScopes is the protected resource row at resourceURL as it
// stands, never probed. found is false when the resource has no row.
func CachedResourceScopes(ctx context.Context, db remotemcprepo.DBTX, projectID uuid.UUID, resourceURL string, useDiscovered bool) (scopes ResourceScopes, found bool, err error) {
	row, err := remotemcprepo.New(db).GetRemoteProtectedResource(ctx, remotemcprepo.GetRemoteProtectedResourceParams{ProjectID: projectID, ResourceIdentifier: resourceURL})
	if errors.Is(err, pgx.ErrNoRows) {
		return ResourceScopesFromRow(nil, useDiscovered), false, nil
	}
	if err != nil {
		return ResourceScopesFromRow(nil, useDiscovered), false, fmt.Errorf("get remote protected resource: %w", err)
	}
	return ResourceScopesFromRow(&row, useDiscovered), true, nil
}

// ResourceScopesFromRow is what a login reads from a protected resource row
// without probing; a nil row is a resource never read.
func ResourceScopesFromRow(row *remotemcprepo.RemoteProtectedResource, useDiscovered bool) ResourceScopes {
	if row == nil {
		return ResourceScopes{Pin: nil, ChallengeScopes: nil, ScopesSupported: nil, Live: false, UseDiscovered: useDiscovered}
	}
	return ResourceScopes{
		Pin:             row.ScopeOverride,
		ChallengeScopes: row.ChallengeScopes,
		ScopesSupported: protectedresource.LastGoodScopes(row, time.Now()),
		Live:            false,
		UseDiscovered:   useDiscovered,
	}
}

// ResourceAppliesToClient reports whether the protected resource at
// resourceURL (an endpoint's upstream) is the one a login for clientID
// qualifies its grant to, judged among the clients bound to the same
// endpoint (siblingIDs): the client derives it from its own servers, or is
// the one bound client that may claim it. A client whose grant goes
// elsewhere, or unqualified because an owning sibling holds the resource,
// is decided by its own authorization server, not this resource's row.
func (m *ChallengeManager) ResourceAppliesToClient(ctx context.Context, organizationID string, clientID uuid.UUID, siblingIDs []uuid.UUID, resourceURL string) (bool, error) {
	resource, err := m.ResourceForClientAtUpstream(ctx, organizationID, clientID, siblingIDs, resourceURL)
	if err != nil {
		return false, err
	}
	return resource != "" && sameUpstream(resource, resourceURL), nil
}

// ResourceAppliesToClients is ResourceAppliesToClient for every client bound
// to one endpoint, judged among each other from a single load, so a consent
// page with many cards decides them all in one round trip.
func (m *ChallengeManager) ResourceAppliesToClients(ctx context.Context, organizationID string, clientIDs []uuid.UUID, resourceURL string) (map[uuid.UUID]bool, error) {
	resources, err := m.refresher.ResourcesForClientsAtUpstream(ctx, organizationID, clientIDs, resourceURL)
	if err != nil {
		return nil, err
	}
	applies := make(map[uuid.UUID]bool, len(resources))
	for id, resource := range resources {
		applies[id] = resource != "" && sameUpstream(resource, resourceURL)
	}
	return applies, nil
}

// loginResourceScopes resolves the protected resource row of the MCP server
// the login is for, probing it within the login budget, and returns the
// resource URL it consulted. A gateway login reads the member it qualified the
// client to. A manager without a prober (discover false), a client whose own
// scope decides, a login with no remote-backed server or member, or a
// server whose resource the selected client's grant is not qualified to has
// no row.
func (m *ChallengeManager) loginResourceScopes(ctx context.Context, parent ParentChallenge, client Client, discover bool) (ResourceScopes, protectedresource.LoginResolution, string) {
	// UseDiscovered carries discover alone, so a login that skips the
	// resource still ranks the client's scope above the issuer override.
	none := ResourceScopes{Pin: nil, ChallengeScopes: nil, ScopesSupported: nil, Live: false, UseDiscovered: discover}
	skipped := protectedresource.LoginResolution{Row: nil, ScopesSupported: nil, Live: false, Outcome: protectedresource.ProbeOutcomeNotApplicable, ProbeDuration: 0}
	switch {
	case !discover:
		skipped.Outcome = protectedresource.ProbeOutcomeDisabled
		return none, skipped, ""
	case len(client.ClientScope) > 0:
		skipped.Outcome = protectedresource.ProbeOutcomeSkippedClientScope
		return none, skipped, ""
	}
	serverID, viaMember := parent.McpServerID, false
	if !serverID.Valid && parent.ResourceMcpServerID.Valid {
		serverID, viaMember = parent.ResourceMcpServerID, true
	}
	if !serverID.Valid {
		return none, skipped, ""
	}
	q := remotesessions_repo.New(m.db)
	resourceURL, err := q.GetRemoteURLForMcpServer(ctx, remotesessions_repo.GetRemoteURLForMcpServerParams{McpServerID: serverID.UUID, ProjectID: parent.ProjectID})
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return none, skipped, ""
	case err != nil:
		m.logger.ErrorContext(ctx, "get remote url for login mcp server", attr.SlogError(err), attr.SlogProjectID(parent.ProjectID.String()))
		skipped.Outcome = protectedresource.ProbeOutcomeDBError
		return none, skipped, ""
	}
	// The consent handler validated the exact typed offer before building
	// this login. Its selected server may offer multiple alternative
	// registrations, so legacy sibling ownership must not discard its scopes.
	typedTarget := parent.TypedAuthorization != nil &&
		parent.TypedAuthorization.ServerID == serverID.UUID &&
		parent.TypedAuthorization.RemoteSessionClientID == client.ID &&
		parent.TypedAuthorization.ProjectID == parent.ProjectID &&
		parent.TypedAuthorization.OrganizationID == parent.OrganizationID &&
		sameUpstream(resourceURL, parent.Resource)
	// The gateway qualified the client to its member before the login, so
	// only the member's URL must still be the resource the grant names.
	applies := typedTarget || (viaMember && sameUpstream(resourceURL, parent.Resource))
	if !viaMember && !typedTarget {
		siblingIDs, err := q.ListRemoteSessionClientIDsForUserSessionIssuer(ctx, remotesessions_repo.ListRemoteSessionClientIDsForUserSessionIssuerParams{
			UserSessionIssuerID: parent.UserSessionIssuerID,
			ProjectID:           parent.ProjectID,
			OrganizationID:      parent.OrganizationID,
		})
		if err != nil {
			m.logger.ErrorContext(ctx, "list sibling clients for login mcp server", attr.SlogError(err), attr.SlogProjectID(parent.ProjectID.String()))
			skipped.Outcome = protectedresource.ProbeOutcomeDBError
			return none, skipped, resourceURL
		}
		applies, err = m.ResourceAppliesToClient(ctx, parent.OrganizationID, client.ID, siblingIDs, resourceURL)
		if err != nil {
			m.logger.ErrorContext(ctx, "decide resource ownership for login mcp server", attr.SlogError(err), attr.SlogProjectID(parent.ProjectID.String()), attr.SlogRemoteSessionClientID(client.ID.String()))
			skipped.Outcome = protectedresource.ProbeOutcomeDBError
			return none, skipped, resourceURL
		}
	}
	if !applies {
		skipped.Outcome = protectedresource.ProbeOutcomeNotOwned
		return none, skipped, resourceURL
	}
	resolved := m.protectedResources.ResolveForLogin(ctx, m.logger, parent.ProjectID, parent.OrganizationID, resourceURL)
	out := ResourceScopes{Pin: nil, ChallengeScopes: nil, ScopesSupported: resolved.ScopesSupported, Live: resolved.Live, UseDiscovered: true}
	if resolved.Row != nil {
		out.Pin = resolved.Row.ScopeOverride
		out.ChallengeScopes = resolved.Row.ChallengeScopes
	}
	return out, resolved, resourceURL
}

// issuerIdentifier preserves the configured identity verbatim. Retained legacy
// metadata must never override the stored issuer, even for a slash-only difference.
func issuerIdentifier(_ []byte, issuerURL string) string {
	return issuerURL
}

// clientAssertionIssuer is the configured issuer identifier used as the default
// private_key_jwt audience. It is not normalized or replaced by legacy metadata.
func clientAssertionIssuer(_ []byte, issuerURL string) string {
	return issuerURL
}

// ListClients returns the joined client + issuer rows linked to a user
// session issuer. Used by the consent renderer to materialise the
// per-remote cards.
func (m *ChallengeManager) ListClients(
	ctx context.Context,
	projectID uuid.UUID,
	organizationID string,
	userSessionIssuerID uuid.UUID,
) ([]Client, error) {
	return m.listClients(ctx, projectID, organizationID, userSessionIssuerID, false)
}

// ListOrganizationClients is ListClients for a caller that belongs to no
// project, the organization gateway: it returns the clients of every live
// project in the organization, plus organization-level and catalog clients,
// that are linked to the organization-level userSessionIssuerID. Each
// client's ProjectID names the project whose tenancy operations on it run
// under.
//
// Unlike a single project's, this set may hold two clients for one remote
// session issuer, one per project, so it must not be keyed by remote issuer.
func (m *ChallengeManager) ListOrganizationClients(
	ctx context.Context,
	organizationID string,
	userSessionIssuerID uuid.UUID,
) ([]Client, error) {
	return m.listClients(ctx, uuid.Nil, organizationID, userSessionIssuerID, true)
}

func (m *ChallengeManager) listClients(
	ctx context.Context,
	projectID uuid.UUID,
	organizationID string,
	userSessionIssuerID uuid.UUID,
	organizationWide bool,
) ([]Client, error) {
	rows, err := m.listRemoteSessionClientRowsForUserSessionIssuer(ctx, projectID, organizationID, userSessionIssuerID, organizationWide)
	if err != nil {
		return nil, fmt.Errorf("list outbound session clients: %w", err)
	}
	out := make([]Client, 0, len(rows))
	noted := make(map[uuid.UUID]bool, len(rows))
	for _, r := range rows {
		if !noted[r.RemoteSessionIssuerID] {
			noted[r.RemoteSessionIssuerID] = true
			m.issuerMetadata.NoteUse(ctx, issuerUseFromClientListRow(r))
		}
		out = append(out, clientFromRow(r))
	}
	return out, nil
}

func clientFromRow(r remotesessions_repo.ListRemoteSessionClientsForUserSessionIssuerRow) Client {
	return Client{
		ID:                               r.ClientID,
		ProjectID:                        r.ClientProjectID,
		RemoteSessionIssuerID:            r.RemoteSessionIssuerID,
		ExternalClientID:                 r.ExternalClientID,
		IssuerSlug:                       r.IssuerSlug,
		IssuerName:                       conv.FromPGText[string](r.IssuerName),
		IssuerLogoAssetID:                r.IssuerLogoAssetID,
		IssuerDocumentationURL:           conv.FromPGTextOrEmpty[string](r.IssuerServiceDocumentation),
		IssuerPolicyURL:                  conv.FromPGTextOrEmpty[string](r.IssuerOpPolicyUri),
		IssuerTosURL:                     conv.FromPGTextOrEmpty[string](r.IssuerOpTosUri),
		ResourceIdentifier:               conv.FromPGTextOrEmpty[string](r.ResourceIdentifier),
		ResourceName:                     conv.FromPGTextOrEmpty[string](r.ResourceName),
		ResourceDocumentationURL:         conv.FromPGTextOrEmpty[string](r.ResourceDocumentation),
		ResourcePolicyURL:                conv.FromPGTextOrEmpty[string](r.ResourcePolicyUri),
		ResourceTosURL:                   conv.FromPGTextOrEmpty[string](r.ResourceTosUri),
		IssuerURL:                        r.IssuerUrl,
		IssuerIdentifier:                 issuerIdentifier(r.IssuerMetadata, r.IssuerUrl),
		ClientAssertionIssuer:            clientAssertionIssuer(r.IssuerMetadata, r.IssuerUrl),
		AuthorizationEndpoint:            conv.PtrValOr(conv.FromPGText[string](r.AuthorizationEndpoint), ""),
		TokenEndpoint:                    conv.PtrValOr(conv.FromPGText[string](r.TokenEndpoint), ""),
		ClientScope:                      r.ClientScope,
		IssuerScopesSupported:            r.ScopesSupported,
		IssuerScopeOverride:              r.ScopeOverride,
		IssuerOmitScopeFallback:          r.OmitScopeFallback.Valid && r.OmitScopeFallback.Bool,
		IssuerResourceIndicatorSupported: conv.FromPGBool[bool](r.ResourceIndicatorSupported),
		IssuerAuthorizationResponseIssParameterSupported: r.AuthorizationResponseIssParameterSupported.Valid && r.AuthorizationResponseIssParameterSupported.Bool,
		IssuerCodeChallengeMethodsSupported:              r.CodeChallengeMethodsSupported,
		Audience:                                         conv.FromPGTextOrEmpty[string](r.ClientAudience),
		ForwardClientName:                                r.ForwardClientName,
		Passthrough:                                      r.Passthrough,
		LegacyCallbackUrl:                                r.LegacyCallbackUrl,
		CallbackBaseURL:                                  r.CallbackBaseUrl,
		IssuerRegistrationEndpoint:                       conv.FromPGTextOrEmpty[string](r.IssuerRegistrationEndpoint),
		ClientSecretExpiresAt:                            timestampPtr(r.ClientSecretExpiresAt),
		UpstreamRejectedAt:                               timestampPtr(r.UpstreamRejectedAt),
		CredentialOwner:                                  CredentialOwner(r.CredentialOwner),
	}
}

// RemoteSessionStatus is the usability of a subject's stored remote_session
// for a single client, as surfaced to the consent renderer. A client with no
// non-deleted remote_session is absent from the map entirely (disconnected);
// only present rows carry a status.
type RemoteSessionStatus string

const (
	// RemoteSessionActive: the access token is unexpired, or a refresh token
	// exists to renew it — the runtime gate will accept it.
	RemoteSessionActive RemoteSessionStatus = "active"
	// RemoteSessionExpired: the row exists but nothing stored can serve or
	// renew it (an expired or missing access token with no usable refresh
	// token, or tokens that can't be decrypted), so the runtime gate rejects it
	// (ErrNoValidToken). The user must re-link to recover.
	RemoteSessionExpired RemoteSessionStatus = "expired"
)

const (
	// callbackIssuerAbsent: the provider advertises RFC 9207 iss but its redirect carried none.
	callbackIssuerAbsent = "issuer_absent"

	// callbackIssuerMismatch: the redirect's iss differs from the issuer the login went to.
	callbackIssuerMismatch = "issuer_mismatch"
)

// RemoteSessionState is the consent renderer's per-client view of a stored
// remote_session.
type RemoteSessionState struct {
	Status RemoteSessionStatus
	// AccessExpiresAt is the upstream-reported deadline for the current access
	// token. RefreshExpiresAt is the refresh token's own deadline — an idle
	// timeout that using the session postpones. AuthorizationExpiresAt is the
	// absolute end of the grant, which renewing does not move. The two are kept
	// apart rather than reduced to the earliest, because auto refresh defeats
	// the first and is powerless against the second, and a caller that cannot
	// tell them apart cannot say which applies. Any is nil when the provider
	// omitted that lifetime, which is common.
	AccessExpiresAt        *time.Time
	RefreshExpiresAt       *time.Time
	AuthorizationExpiresAt *time.Time
	CanRefresh             bool
	// Resource is the RFC 8707 resource recorded on the grant, if any.
	Resource string
	// Scopes is the scope set the grant carries, as the provider reported it
	// at exchange time or, when it reported none, as it was requested.
	Scopes []string
	// ConnectedAs is the account identity: the upstream display name and email; empty when unknown.
	ConnectedAs string
	// AccountChips is the provider context beside it (workspace, team, login); empty when none.
	AccountChips []string
	// IdentityCaveat qualifies ConnectedAs when it was read from a stored interface answer rather than the recorded identity.
	IdentityCaveat string
	// IdentitySource names the interface ConnectedAs came from.
	IdentitySource string
	// Token is the introspection interface's last answer about the access token; nil when never asked or unanswered.
	Token *IntrospectedToken
	// ID is the remote_sessions row a verdict is written against.
	ID uuid.UUID
	// UpdatedAt is the row's CAS token; a verdict only lands while it still holds.
	UpdatedAt time.Time
	// LastValidatedAt is when a probe last presented the credential; nil when never.
	LastValidatedAt *time.Time
	// ValidationStatus is that probe's verdict, empty when never validated.
	ValidationStatus ValidationOutcome
	// ValidationReason is the Speakeasy-authored explanation of a non-valid verdict.
	ValidationReason string

	// SignInUnreadable marks a stored sign-in no token of which can be read; only a new sign-in replaces it.
	SignInUnreadable bool

	// HasRefreshToken reports a stored refresh token, readable or not.
	HasRefreshToken bool
	// EndedReason and EndedAt are why and when the grant stopped renewing, recorded since its latest
	// authorization; empty and nil when none was, or when the record predates that authorization.
	EndedReason EndedReason
	EndedAt     *time.Time
	// IdleEndsAt and IdleLimit are the client's inactivity limit for this grant; nil and zero without one.
	IdleEndsAt *time.Time
	IdleLimit  time.Duration
	// MaxEndsAt and MaxDuration are the client's maximum duration for this grant; nil and zero without one.
	MaxEndsAt   *time.Time
	MaxDuration time.Duration

	// ExpiredBecause is why an expired row can't be used; empty for an active one.
	ExpiredBecause ExpiryCause

	// CanReregister says the provider's refusal of this registration is repaired by connecting again.
	CanReregister bool
}

// EndedConnection is a subject's newest removed grant on a client.
type EndedConnection struct {
	// At is when it was removed. A recorded end may predate that (a renewal
	// refused days before a disconnect), so it is never used here.
	At time.Time
}

// LatestEndedConnections returns, for each of clientIDs, subject's newest
// removed grant in the organization, for clients with no live grant. It reads
// no token and calls nothing upstream. organizationWide widens the client's
// project tier as RemoteSessionStatuses does.
func (m *ChallengeManager) LatestEndedConnections(ctx context.Context, subject urn.SessionSubject, projectID uuid.UUID, organizationID string, organizationWide bool, clientIDs []uuid.UUID) (map[uuid.UUID]EndedConnection, error) {
	if subject.IsZero() || len(clientIDs) == 0 {
		return map[uuid.UUID]EndedConnection{}, nil
	}
	rows, err := remotesessions_repo.New(m.db).ListLatestEndedRemoteSessionsForSubject(ctx, remotesessions_repo.ListLatestEndedRemoteSessionsForSubjectParams{
		SubjectUrn:             subject,
		RemoteSessionClientIds: clientIDs,
		OrganizationID:         organizationID,
		ProjectID:              projectID,
		OrganizationWide:       organizationWide,
	})
	if err != nil {
		return nil, fmt.Errorf("list ended outbound sessions: %w", err)
	}
	ended := make(map[uuid.UUID]EndedConnection, len(rows))
	for _, row := range rows {
		if row.DeletedAt.Valid {
			ended[row.RemoteSessionClientID] = EndedConnection{At: row.DeletedAt.Time}
		}
	}
	return ended, nil
}

// currentEnded is the row's recorded end, unless an authorization since replaced the grant it describes.
func currentEnded(row remotesessions_repo.ListRemoteSessionStatusesForSubjectRow) (EndedReason, *time.Time) {
	if !row.EndedReason.Valid || !row.EndedAt.Valid {
		return "", nil
	}
	authorized := row.CreatedAt.Time
	if row.AuthorizedAt.Valid {
		authorized = row.AuthorizedAt.Time
	}
	if row.EndedAt.Time.Before(authorized) {
		return "", nil
	}
	at := row.EndedAt.Time
	return EndedReason(row.EndedReason.String), &at
}

// sessionLimits are the client's inactivity and maximum-duration deadlines for
// the row, by the expressions the status query applies.
func sessionLimits(row remotesessions_repo.ListRemoteSessionStatusesForSubjectRow) (idleEndsAt *time.Time, idle time.Duration, maxEndsAt *time.Time, maxDuration time.Duration) {
	authorized := row.CreatedAt.Time
	if row.AuthorizedAt.Valid {
		authorized = row.AuthorizedAt.Time
	}
	if row.SessionInactivityTimeoutSeconds.Valid {
		idle = time.Duration(max(row.SessionInactivityTimeoutSeconds.Int32, 3600)) * time.Second
		lastUsed := authorized
		if row.LastUsedAt.Valid {
			lastUsed = row.LastUsedAt.Time
		}
		ends := lastUsed.Add(idle)
		idleEndsAt = &ends
	}
	if row.SessionMaximumDurationSeconds.Valid {
		maxDuration = time.Duration(row.SessionMaximumDurationSeconds.Int32) * time.Second
		ends := authorized.Add(maxDuration)
		maxEndsAt = &ends
	}
	return idleEndsAt, idle, maxEndsAt, maxDuration
}

// ConnectionOutage reads the outage on record for subject's grant on clientID, and
// the tunnel its provider sits behind. It calls nothing upstream, for pages to render from.
func (m *ChallengeManager) ConnectionOutage(ctx context.Context, subject urn.SessionSubject, clientID uuid.UUID) (RefreshOutageKind, uuid.NullUUID, bool) {
	none := uuid.NullUUID{UUID: uuid.Nil, Valid: false}
	queries := remotesessions_repo.New(m.db)
	sess, err := queries.GetActiveRemoteSession(ctx, remotesessions_repo.GetActiveRemoteSessionParams{SubjectUrn: subject, RemoteSessionClientID: clientID})
	if err != nil {
		return RefreshOutageNone, none, false
	}
	kind, known := m.refresher.RecordedOutage(ctx, sess)
	client, err := queries.GetRemoteSessionClientWithIssuerByID(ctx, clientID)
	if err != nil {
		return kind, none, false
	}
	return kind, client.TunneledMcpServerID, known
}

// RemoteSessionStatuses returns, per remote_session_client_id, the state of
// `subject`'s remote_session on every client bound to the requesting
// `userSessionIssuerID`. Clients with no non-deleted session are omitted
// (disconnected). Single round-trip; the caller (consent renderer) then does
// O(1) lookups per card. Returns an empty map for zero subjects so
// anonymous-pre-stamp renders are no-ops. The stored user_session_issuer_id
// is provenance from INSERT, not a lookup key, so a grant minted by a
// different issuer — including one since soft-deleted — is still returned.
func (m *ChallengeManager) RemoteSessionStatuses(
	ctx context.Context,
	subject urn.SessionSubject,
	projectID uuid.UUID,
	organizationID string,
	userSessionIssuerID uuid.UUID,
) (map[uuid.UUID]RemoteSessionState, error) {
	return m.remoteSessionStatuses(ctx, subject, projectID, organizationID, userSessionIssuerID, false)
}

// OrganizationRemoteSessionStatuses is RemoteSessionStatuses over the clients
// ListOrganizationClients returns.
func (m *ChallengeManager) OrganizationRemoteSessionStatuses(
	ctx context.Context,
	subject urn.SessionSubject,
	organizationID string,
	userSessionIssuerID uuid.UUID,
) (map[uuid.UUID]RemoteSessionState, error) {
	return m.remoteSessionStatuses(ctx, subject, uuid.Nil, organizationID, userSessionIssuerID, true)
}

func (m *ChallengeManager) remoteSessionStatuses(
	ctx context.Context,
	subject urn.SessionSubject,
	projectID uuid.UUID,
	organizationID string,
	userSessionIssuerID uuid.UUID,
	organizationWide bool,
) (map[uuid.UUID]RemoteSessionState, error) {
	if subject.IsZero() {
		return map[uuid.UUID]RemoteSessionState{}, nil
	}
	rows, err := remotesessions_repo.New(m.db).ListRemoteSessionStatusesForSubject(ctx, remotesessions_repo.ListRemoteSessionStatusesForSubjectParams{
		SubjectUrn:          subject,
		UserSessionIssuerID: userSessionIssuerID,
		ProjectID:           projectID,
		OrganizationID:      organizationID,
		OrganizationWide:    organizationWide,
	})
	if err != nil {
		return nil, fmt.Errorf("list outbound session statuses: %w", err)
	}
	return m.remoteSessionStates(ctx, rows), nil
}

// remoteSessionStates keys each status row by its client. A row with nothing
// resolution can use reports expired, so connecting again rewrites it. A row
// whose organization key cannot open its tokens right now keeps its status,
// since a sign-in would not help, but offers no refresh.
func (m *ChallengeManager) remoteSessionStates(ctx context.Context, rows []remotesessions_repo.ListRemoteSessionStatusesForSubjectRow) map[uuid.UUID]RemoteSessionState {
	statuses := make(map[uuid.UUID]RemoteSessionState, len(rows))
	now := time.Now()
	for _, row := range rows {
		status, canRefresh := RemoteSessionStatus(row.Status), row.CanRefresh
		stored := storedTokenRow(row)
		read := readStoredTokens(ctx, m.tokens, stored, now)
		if status == RemoteSessionActive && read.needsSignIn() {
			status, canRefresh = RemoteSessionExpired, false
		}
		// A refresh token the keys can't read can't be sent, so Refresh is not offered.
		if canRefresh {
			refreshErr := read.refreshErr
			if read.keyErr != nil {
				refreshErr = read.keyErr
			} else if !read.refreshRead {
				_, refreshErr = openRefreshToken(ctx, m.tokens, stored)
			}
			canRefresh = refreshErr == nil
		}
		var accessExpiresAt *time.Time
		if row.AccessExpiresAt.Valid {
			expires := row.AccessExpiresAt.Time
			accessExpiresAt = &expires
		}
		var refreshExpiresAt *time.Time
		if row.RefreshExpiresAt.Valid {
			expires := row.RefreshExpiresAt.Time
			refreshExpiresAt = &expires
		}
		var authorizationExpiresAt *time.Time
		if row.AuthorizationExpiresAt.Valid {
			expires := row.AuthorizationExpiresAt.Time
			authorizationExpiresAt = &expires
		}
		var lastValidatedAt *time.Time
		if row.LastValidatedAt.Valid {
			validated := row.LastValidatedAt.Time
			lastValidatedAt = &validated
		}
		var token *IntrospectedToken
		if introspected, ok := IntrospectedTokenFromEnrichment(row.Enrichment); ok {
			token = &introspected
		}
		label := RemoteSessionAccountLabel(row.UpstreamEmail.String, row.UpstreamDisplayName.String, row.UpstreamSubject.String, row.IdentitySource.String, row.Enrichment)
		endedReason, endedAt := currentEnded(row)
		idleEndsAt, idleLimit, maxEndsAt, maxDuration := sessionLimits(row)
		statuses[row.RemoteSessionClientID] = RemoteSessionState{
			HasRefreshToken:        hasRefreshToken(stored),
			EndedReason:            endedReason,
			EndedAt:                endedAt,
			IdleEndsAt:             idleEndsAt,
			IdleLimit:              idleLimit,
			MaxEndsAt:              maxEndsAt,
			MaxDuration:            maxDuration,
			Status:                 status,
			AccessExpiresAt:        accessExpiresAt,
			RefreshExpiresAt:       refreshExpiresAt,
			AuthorizationExpiresAt: authorizationExpiresAt,
			CanRefresh:             canRefresh,
			Resource:               row.Resource.String,
			Scopes:                 row.Scopes,
			ConnectedAs:            label.Identity(),
			AccountChips:           label.Context(),
			IdentityCaveat:         label.Caveat,
			IdentitySource:         row.IdentitySource.String,
			Token:                  token,
			ID:                     row.ID,
			UpdatedAt:              row.UpdatedAt.Time,
			LastValidatedAt:        lastValidatedAt,
			ValidationStatus:       ValidationOutcome(row.ValidationStatus.String),
			ValidationReason:       row.ValidationReason.String,
			SignInUnreadable:       read.unreadable,
			ExpiredBecause:         ExpiryNone,
			CanReregister:          !row.EmaBound && row.IssuerRegistrationEndpoint.String != "" && canReregister(row.ClientIDMetadataUri, row.IdentityProviderConnectionID, row.TokenEndpointAuthMethod, row.CredentialOwner),
		}
		if status == RemoteSessionExpired {
			state := statuses[row.RemoteSessionClientID]
			state.ExpiredBecause = expiryCauseOf(row, read.unreadable, now)
			statuses[row.RemoteSessionClientID] = state
		}
	}
	return statuses
}

var ErrRemoteSessionNotRefreshable = errors.New("outbound session has no usable refresh token")

// RefreshRemoteSession performs an explicit consent-screen refresh through the
// same best-effort single-flight path as lazy and scheduled refreshes.
//
// The credential is shared by every user_session_issuer bound to its client;
// its stored user_session_issuer_id is provenance only. Authorization is
// therefore the requesting issuer's tenant-scoped client binding, not a match
// against the surface that happened to mint the row — any bound surface may
// refresh, and an unbound one fails closed with ErrRemoteSessionNotRefreshable.
func (m *ChallengeManager) RefreshRemoteSession(
	ctx context.Context,
	attribution RefreshAttribution,
	subject urn.SessionSubject,
	projectID uuid.UUID,
	organizationID string,
	userSessionIssuerID uuid.UUID,
	clientID uuid.UUID,
) (RefreshResult, error) {
	var zero RefreshResult

	bound, err := remotesessions_repo.New(m.db).CheckRemoteSessionClientBindingForUserSessionIssuer(ctx, remotesessions_repo.CheckRemoteSessionClientBindingForUserSessionIssuerParams{
		RemoteSessionClientID: clientID,
		UserSessionIssuerID:   userSessionIssuerID,
		ProjectID:             projectID,
		OrganizationID:        organizationID,
	})
	if err != nil {
		return zero, fmt.Errorf("check outbound session client binding: %w", err)
	}
	if !bound {
		return zero, ErrRemoteSessionNotRefreshable
	}

	session, err := remotesessions_repo.New(m.db).GetActiveRemoteSession(ctx, remotesessions_repo.GetActiveRemoteSessionParams{
		SubjectUrn:            subject,
		RemoteSessionClientID: clientID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return zero, ErrRemoteSessionNotRefreshable
	}
	if err != nil {
		return zero, fmt.Errorf("get consent outbound session: %w", err)
	}
	if !hasRefreshToken(session) {
		return zero, ErrRemoteSessionNotRefreshable
	}

	return m.refresher.RefreshNow(ctx, session, "", remotesessionmetrics.RefreshTriggerManual, attribution)
}

// DrainRefreshes waits for request-path refreshes that outlived their callers.
func (m *ChallengeManager) DrainRefreshes(ctx context.Context) error {
	return m.refresher.DrainRefreshes(ctx)
}

// FallbackResourceForClient derives one client's RFC 8707 resource from its
// attached MCP servers; ambiguous or absent upstreams derive "".
func (m *ChallengeManager) FallbackResourceForClient(ctx context.Context, organizationID string, clientID uuid.UUID) (string, error) {
	return m.refresher.FallbackResourceForClient(ctx, organizationID, clientID)
}

// ResourceForClientAtUpstream derives one client's RFC 8707 resource for a
// connect made through upstream; see RefreshService.ResourceForClientAtUpstream.
func (m *ChallengeManager) ResourceForClientAtUpstream(ctx context.Context, organizationID string, clientID uuid.UUID, siblingIDs []uuid.UUID, upstream string) (string, error) {
	return m.refresher.ResourceForClientAtUpstream(ctx, organizationID, clientID, siblingIDs, upstream)
}

// DisconnectRemoteSession soft-deletes the subject's remote_session for one
// client — the consent screen's per-card "Disconnect" — and then asks the
// outbound authorization server to drop the tokens it still holds.
//
// The user asked to disconnect a provider, so leaving a live refresh token at
// that provider would defeat the action; the outbound revocation is what makes
// the disconnect mean something outside Speakeasy. It is best-effort in exactly the
// way the other revoke paths are: the soft delete has already committed by the
// time it runs, and a provider that is unreachable or refuses is recorded
// rather than surfaced, because the local disconnect succeeded either way.
//
// Returns the number of rows affected; zero means there was nothing to
// disconnect and nothing is sent upstream.
func (m *ChallengeManager) DisconnectRemoteSession(ctx context.Context, subject urn.SessionSubject, projectID uuid.UUID, organizationID string, userSessionIssuerID uuid.UUID, clientID uuid.UUID) (int64, error) {
	disconnected, err := remotesessions_repo.New(m.db).SoftDeleteRemoteSessionBySubjectAndClient(ctx, remotesessions_repo.SoftDeleteRemoteSessionBySubjectAndClientParams{
		EndedReason:           EndedReasonDisconnected.stored(),
		SubjectUrn:            subject,
		RemoteSessionClientID: clientID,
		UserSessionIssuerID:   userSessionIssuerID,
		ProjectID:             projectID,
		OrganizationID:        organizationID,
	})
	if err != nil {
		return 0, fmt.Errorf("disconnect outbound session: %w", err)
	}

	for _, row := range disconnected {
		m.revoker.RevokeDetached(ctx, RevokedCredentials{
			RemoteSessionID:       row.ID,
			RemoteSessionClientID: row.RemoteSessionClientID,
			OrganizationID:        row.OrganizationID,
			AccessToken:           upstreamtokens.Stored(row.AccessTokenEncrypted, row.AccessTokenOrgEncrypted),
			RefreshToken:          upstreamtokens.Stored(row.RefreshTokenEncrypted, row.RefreshTokenOrgEncrypted),
		})
	}

	return int64(len(disconnected)), nil
}

// BuildAuthorizationUrl mints a RemoteLoginState (with PKCE S256) for the
// (parent, client) pair, stores it in Redis, and returns the outbound
// authorize URL with bound `state` + `code_challenge` query params. The
// caller is the consent-screen connect action; this is called once per
// connect click.
func (m *ChallengeManager) BuildAuthorizationUrl(
	ctx context.Context,
	parent ParentChallenge,
	client Client,
) (string, error) {
	if client.CredentialOwner == CredentialOwnerSelf {
		return "", ErrSelfCredentialClient
	}
	// Evaluated once per login; the retry leg reuses the scopes it chose.
	discover := m.ResourceScopeDiscoveryEnabled()
	return m.mintAuthorization(ctx, parent, client, nil, discover)
}

// mintAuthorization is BuildAuthorizationUrl; retryOf is the state of the
// first leg when this is the single resource-less leg minted after
// invalid_target, and discover reports whether the login consults the
// protected resource row.
func (m *ChallengeManager) mintAuthorization(
	ctx context.Context,
	parent ParentChallenge,
	client Client,
	retryOf *RemoteLoginState,
	discover bool,
) (string, error) {
	retry := retryOf != nil
	// Counted at entry, before any validation or the Redis write, so a flow
	// that dies on an unrelated error here still lands in the census. A retry
	// leg is the same login and is not counted again.
	if !retry {
		m.metrics.Record(ctx, client.IssuerURL, remotesessionmetrics.ClassifyPKCESupport(client.IssuerCodeChallengeMethodsSupported))
	}

	if !client.CanStartSignIn() {
		return "", fmt.Errorf("remote_session_issuer %s: %w", client.IssuerSlug, ErrIssuerNoAuthorizationEndpoint)
	}
	if client.TokenEndpoint == "" {
		return "", fmt.Errorf("remote_session_issuer %s missing token_endpoint", client.IssuerSlug)
	}

	var (
		scopes      []string
		omitScope   bool
		resolution  ScopeResolution
		resource    ResourceScopes
		resolved    protectedresource.LoginResolution
		resourceURL string
	)
	if retry {
		// The retry leg is the same login: it asks for what the first leg did.
		scopes = slices.Clone(retryOf.Scopes)
		omitScope = retryOf.OmitScope
	} else {
		resource, resolved, resourceURL = m.loginResourceScopes(ctx, parent, client, discover)
		resolution = client.RequestedScopes(resource)
		scopes = resolution.Scopes
		omitScope = resolution.Source == remotesessionmetrics.ScopeSourceIssuerOmitted
		trace.SpanFromContext(ctx).SetAttributes(attr.OAuthScopeSource(resolution.Source), attr.OAuthResourceProbeOutcome(resolved.Outcome))
		m.scopeMetrics.Record(ctx, resolution.Source, resolved.Outcome)
		if resolved.ProbeDuration > 0 {
			m.scopeMetrics.RecordProbe(ctx, resolved.Outcome, resolved.ProbeDuration)
		}
		logAttrs := []any{
			attr.SlogProjectID(parent.ProjectID.String()),
			attr.SlogOrganizationID(parent.OrganizationID),
			attr.SlogOAuthIssuer(client.IssuerURL),
			attr.SlogRemoteSessionClientID(client.ID.String()),
			attr.SlogOAuthResource(resourceURL),
			attr.SlogOAuthScopeSource(resolution.Source),
			attr.SlogOAuthResourceProbeOutcome(resolved.Outcome),
			attr.SlogOAuthScope(strings.Join(scopes, " ")),
			attr.SlogOAuthResourceProbeDuration(resolved.ProbeDuration),
		}
		if parent.MetaMcpServerID.Valid {
			logAttrs = append(logAttrs, attr.SlogMetaMcpServerID(parent.MetaMcpServerID.UUID.String()))
		}
		m.logger.InfoContext(ctx, "resolved login scope", logAttrs...)
	}
	if len(resolution.Unadvertised) > 0 {
		m.logger.InfoContext(ctx, "resource scope pin requests scopes the resource does not advertise",
			attr.SlogProjectID(parent.ProjectID.String()),
			attr.SlogOrganizationID(parent.OrganizationID),
			attr.SlogOAuthIssuer(client.IssuerURL),
			attr.SlogRemoteSessionClientID(client.ID.String()),
			attr.SlogOAuthScope(strings.Join(scopes, " ")),
			attr.SlogOAuthScopeUnadvertised(resolution.Unadvertised),
			attr.SlogOAuthResourceScopesSupported(resource.ScopesSupported),
			attr.SlogOAuthResourceProbeOutcome(resolved.Outcome),
		)
	}
	if len(resolution.Widened) > 0 {
		m.logger.DebugContext(ctx, "requested scope widens the chosen scope base",
			attr.SlogProjectID(parent.ProjectID.String()),
			attr.SlogOrganizationID(parent.OrganizationID),
			attr.SlogOAuthIssuer(client.IssuerURL),
			attr.SlogRemoteSessionClientID(client.ID.String()),
			attr.SlogOAuthScopeSource(resolution.Source),
			attr.SlogOAuthScope(strings.Join(scopes, " ")),
			attr.SlogOAuthScopeAdded(strings.Join(resolution.Widened, " ")),
		)
	}

	// A registration the issuer has stopped recognizing would send the user to
	// an authorize page that errors without ever redirecting back. Replace it
	// first, so the login proceeds under a client_id the issuer knows.
	client = m.rotateRejectedRegistration(ctx, parent.OrganizationID, client, scopes)

	stateID, err := randomToken(32)
	if err != nil {
		return "", fmt.Errorf("generate state: %w", err)
	}
	verifier, err := randomToken(32)
	if err != nil {
		return "", fmt.Errorf("generate code verifier: %w", err)
	}
	nonce, err := randomToken(16)
	if err != nil {
		return "", fmt.Errorf("generate nonce: %w", err)
	}
	codeChallenge := s256Challenge(verifier)
	origin := m.origins.ForClient(client.CallbackBaseURL)
	redirectURI := RemoteLoginCallbackURL(origin)
	stateParam := stateID
	if client.LegacyCallbackUrl {
		// Upstream was registered against the legacy oauth_proxy_servers
		// callback, so keep that exact redirect_uri — the upstream's
		// strict-match check still requires it. /oauth/callback forwards the
		// response into the canonical remote-login callback. The state is the
		// bare stateID, same as the non-legacy path: with the proxy gone,
		// /oauth/callback serves only these forwards, so there is nothing to
		// tell them apart from and no envelope is needed.
		redirectURI = LegacyProxyCallbackURL(origin)
	}

	// Parse the outbound authorize URL before the cache write so a malformed
	// endpoint can't leave an orphaned RemoteLoginState in Redis (its key is
	// keyed on the random stateID — nothing else can reach it to clean up,
	// it just expires after TTL).
	u, err := url.Parse(client.AuthorizationEndpoint)
	if err != nil {
		return "", fmt.Errorf("parse authorization_endpoint: %w", err)
	}

	// The resource stays on the session: a grant without one is unroutable.
	omitResource := parent.Resource != "" && client.IssuerResourceIndicatorSupported != nil && !*client.IssuerResourceIndicatorSupported
	expectedIssuer := ""
	if client.IssuerAuthorizationResponseIssParameterSupported {
		expectedIssuer = client.IssuerIdentifier
	}

	forwardedClientName := ""
	if client.ForwardClientName {
		forwardedClientName = sanitizeForwardedClientName(parent.ClientName)
	}

	state := RemoteLoginState{
		ConnectionPopup:       parent.ConnectionPopup,
		ID:                    stateID,
		TypedAuthorization:    parent.TypedAuthorization,
		HostedPlacement:       parent.HostedPlacement,
		ParentChallengeID:     parent.ID,
		ProjectID:             parent.ProjectID,
		OrganizationID:        parent.OrganizationID,
		UserSessionIssuerID:   parent.UserSessionIssuerID,
		RemoteSessionClientID: client.ID,
		TokenEndpoint:         client.TokenEndpoint,
		AssertionIssuer:       client.ClientAssertionIssuer,
		RedirectURI:           redirectURI,
		CodeVerifier:          verifier,
		Resource:              parent.Resource,
		Subject:               parent.Subject,
		McpSlug:               parent.McpSlug,
		RouteBase:             parent.RouteBase,
		McpServerID:           parent.McpServerID,
		MetaMcpServerID:       parent.MetaMcpServerID,
		FinalRedirectURI:      parent.FinalRedirectURI,
		ConsentURL:            parent.ConsentURL,
		ConsentServer:         parent.ConsentServer,
		Authority:             parent.Authority,
		Scopes:                scopes,
		OmitResource:          omitResource,
		ResourceRetried:       retry,
		ClientName:            forwardedClientName,
		OmitScope:             omitScope,
		ExpectedIssuer:        expectedIssuer,
		Nonce:                 nonce,
		BrowserCookieID:       parent.BrowserCookieID,
		BrowserHash:           parent.BrowserHash,
		CreatedAt:             time.Now(),
		Attempt:               parent.Attempt,
		ResourceMcpServerID:   parent.ResourceMcpServerID,
		ProviderHost:          mcpconnectionattempts.NormalizeProviderHost(client.IssuerURL),
		RemoteSessionIssuerID: client.RemoteSessionIssuerID,
	}
	if state.HostedPlacement != nil {
		if err := state.validateHostedPlacementState(); err != nil {
			return "", err
		}
		placementID, err := state.liveHostedPlacement(ctx, m.db)
		if err != nil {
			return "", err
		}
		placement := *state.HostedPlacement
		if placement.AssociationID != uuid.Nil && placement.AssociationID != placementID {
			return "", ErrTypedAuthorizationChanged
		}
		placement.AssociationID = placementID
		state.HostedPlacement = &placement
		// Strip a baked-in resource before deriving the assertion audience and
		// sending the exchange request. Hosted toolsets have no upstream MCP URL.
		endpoint, err := url.Parse(state.TokenEndpoint)
		if err != nil {
			return "", fmt.Errorf("parse hosted token endpoint: %w", err)
		}
		query := endpoint.Query()
		if query.Has("resource") {
			query.Del("resource")
			endpoint.RawQuery = query.Encode()
			state.TokenEndpoint = endpoint.String()
		}
	}
	if err := m.cache.Store(ctx, state); err != nil {
		return "", fmt.Errorf("store remote login state: %w", err)
	}
	m.connections.Step(ctx, parent.Attempt, mcpconnectionattempts.StepProviderSignIn, mcpconnectionattempts.ResultAccepted, append(state.ConnectionOptions(), parent.ClientRequest)...)

	q := u.Query()
	q.Set("response_type", "code")
	q.Set("client_id", client.ExternalClientID)
	q.Set("redirect_uri", redirectURI)
	q.Set("state", stateParam)
	q.Set("code_challenge", codeChallenge)
	q.Set("code_challenge_method", "S256")
	// Harmless to a plain OAuth server and required for an OpenID one to
	// bind the ID token to this request.
	q.Set("nonce", nonce)
	switch {
	case len(scopes) > 0:
		q.Set("scope", strings.Join(scopes, " "))
	case omitScope:
		// The operator chose to send no scope; one baked into the
		// authorization endpoint's query would defeat that.
		q.Del("scope")
	}
	if client.Audience != "" {
		q.Set("audience", client.Audience)
	}
	if parent.Resource != "" && !omitResource {
		q.Set("resource", parent.Resource)
	}
	if forwardedClientName != "" {
		q.Set(forwardedClientNameParam, forwardedClientName)
	}
	for _, ic := range m.authorizeInterceptors {
		if ic.Match(client.IssuerURL) {
			ic.ModifyAuthorize(ctx, q)
		}
	}
	if parent.HostedPlacement != nil {
		// The authorization endpoint itself may have a baked-in resource.
		q.Del("resource")
	}
	u.RawQuery = q.Encode()
	return u.String(), nil
}

// errRemoteLoginWithoutOrganization rejects a login state minted before it
// carried an organization; without one the write could overwrite another
// organization's grant.
var errRemoteLoginWithoutOrganization = errors.New("remote login state has no organization")

// storeRemoteSessionGrant records a consent for (subject, client) and stores
// its tokens. A live grant consented through another organization's sign-in is
// tombstoned first, so the new row records the organization the consent was
// made in; otherwise the grant is updated in place. dbtx must be the caller's
// transaction, holding the sign-in and client locks.
func storeRemoteSessionGrant(ctx context.Context, dbtx remotesessions_repo.DBTX, tokens *upstreamtokens.Tokens, organizationID string, params remotesessions_repo.UpsertRemoteSessionGrantParams, issued upstreamtokens.RemoteSessionTokens) (remotesessions_repo.RemoteSession, error) {
	if organizationID == "" {
		return remotesessions_repo.RemoteSession{}, errRemoteLoginWithoutOrganization
	}
	q := remotesessions_repo.New(dbtx)
	if _, err := q.SoftDeleteRemoteSessionConsentedInOtherOrganization(ctx, remotesessions_repo.SoftDeleteRemoteSessionConsentedInOtherOrganizationParams{
		SubjectUrn:            params.SubjectUrn,
		RemoteSessionClientID: params.RemoteSessionClientID,
		OrganizationID:        organizationID,
	}); err != nil {
		return remotesessions_repo.RemoteSession{}, fmt.Errorf("tombstone grant from another organization: %w", err)
	}
	sess, err := q.UpsertRemoteSessionGrant(ctx, params)
	if err != nil {
		return sess, fmt.Errorf("upsert outbound session: %w", err)
	}
	sess, err = tokens.SetRemoteSession(ctx, dbtx, sess.ID, sess.OrganizationID, issued)
	if err != nil {
		return sess, fmt.Errorf("store outbound session tokens: %w", err)
	}
	return sess, nil
}

// HandleRemoteLoginCallback is the GET handler for
// /mcp/remote_login_callback. Bound by mcp/ at route-mount time. The legacy
// /mcp/{mcpSlug}/remote_login_callback route is still accepted, but the MCP
// slug is resolved from the stored RemoteLoginState.
// Completes the login through CompleteRemoteLogin and redirects the browser.
func (m *ChallengeManager) HandleRemoteLoginCallback(w http.ResponseWriter, r *http.Request) error {
	result, err := m.CompleteRemoteLogin(r)
	if err != nil {
		TagExternalOutage(w, err)
		return err
	}
	http.Redirect(w, r, result.RedirectURL, http.StatusSeeOther)
	return nil
}

// CompleteRemoteLogin exchanges the upstream code, persists the result in
// remote_sessions, and returns where the browser goes next: the consent page
// /{route}/{slug}/connect?state={parent_challenge_id}, or the outbound
// authorize URL again when the login is retried without a resource. It writes
// nothing itself.
func (m *ChallengeManager) CompleteRemoteLogin(r *http.Request) (_ RemoteLoginResult, retErr error) {
	var none RemoteLoginResult
	ctx := r.Context()
	routeMcpSlug := chi.URLParam(r, "mcpSlug")
	logger := m.logger

	q := r.URL.Query()
	errCode := q.Get("error")
	code := q.Get("code")
	stateID := q.Get("state")
	if stateID == "" {
		if errCode != "" {
			return none, denied(ctx, logger, q)
		}
		return none, oops.E(oops.CodeBadRequest, nil, "state is required").LogError(ctx, logger)
	}
	// Checked before the state is consumed so a bare ?state= prefetch does not
	// burn a pending login.
	if code == "" && errCode == "" {
		return none, oops.E(oops.CodeBadRequest, nil, "code is required").LogError(ctx, logger)
	}

	// Single-use state: GETDEL so a duplicate callback can't double-exchange
	// the code. The upstream code itself is also single-use, but defense in
	// depth keeps the failure mode obvious. A denial is read after the state
	// is consumed, so the issuer that answered it is known.
	state, err := m.cache.GetAndDelete(ctx, "remoteLogin:"+stateID)
	if err != nil {
		if errors.Is(err, redisCache.ErrCacheMiss) {
			return none, fmt.Errorf("complete remote login: %w", oops.WithBrowserReason(oops.E(oops.CodeUnauthorized, err, "remote login state not found or expired").LogWarn(ctx, logger), oauthui.ReasonExpired))
		}
		return none, fmt.Errorf("complete remote login: %w", oops.WithBrowserReason(oops.E(oops.CodeUnavailable, err, "remote login state is temporarily unavailable").LogError(ctx, logger), oauthui.ReasonUnavailable))
	}
	if state.ConnectionPopup {
		defer func() {
			if retErr != nil {
				retErr = &connectionPopupError{err: retErr}
			}
		}()
	}
	// A login with its own destination ends here. One from consent goes back to it, so the person can retry.
	var t *mcpconnectionattempts.Tracker
	if !state.Attempt.IsZero() {
		t = m.connections.Track(mcpconnectionattempts.ProviderSessionScope(state.OrganizationID, state.ProjectID, mcpconnectionattempts.AppUnverified), mcpconnectionattempts.StepProviderSignIn, append(state.ConnectionOptions(), mcpconnectionattempts.FromRequest(r))...)
		t.Attach(state.Attempt)
		if state.FinalRedirectURI != "" {
			t.Consumed()
		}
		defer t.Finish(ctx)
	}
	mcpSlug := state.McpSlug
	if mcpSlug == "" {
		mcpSlug = routeMcpSlug
	}
	if mcpSlug == "" {
		t.Refuse(ctx, mcpconnectionattempts.CodeInternalError)
		return none, oops.E(oops.CodeBadRequest, nil, "mcp slug is missing from remote login state").LogError(ctx, logger)
	}
	if routeMcpSlug != "" && routeMcpSlug != mcpSlug {
		t.Refuse(ctx, mcpconnectionattempts.CodeConnectionChanged, mcpconnectionattempts.Cause("server_mismatch"))
		return none, oops.E(oops.CodeUnauthorized, nil, "remote login state does not match this MCP server").LogError(ctx, logger)
	}
	if state.McpSlug != "" && state.McpSlug != mcpSlug {
		t.Refuse(ctx, mcpconnectionattempts.CodeConnectionChanged, mcpconnectionattempts.Cause("server_mismatch"))
		return none, oops.E(oops.CodeUnauthorized, nil, "remote login state does not match this MCP server").LogError(ctx, logger)
	}

	logger = logger.With(
		attr.SlogToolsetMCPSlug(mcpSlug),
		attr.SlogProjectID(state.ProjectID.String()),
	)
	if state.Resource != "" {
		logger = logger.With(attr.SlogOAuthResource(state.Resource))
	}
	if state.ClientName != "" {
		logger = logger.With(attr.SlogOAuthForwardedClientName(true), attr.SlogRemoteSessionClientID(state.RemoteSessionClientID.String()))
	}

	// RFC 9207 §2.4: iss must be present and match before anything in the
	// response is trusted, denial included.
	responseIssuer := q.Get("iss")
	if state.ExpectedIssuer != "" && responseIssuer != state.ExpectedIssuer {
		reason := callbackIssuerMismatch
		if !q.Has("iss") {
			reason = callbackIssuerAbsent
		}
		t.Refuse(ctx, mcpconnectionattempts.CodeIssuerMismatch)
		return none, oops.E(oops.CodeUnauthorized, nil, "remote login callback did not identify the expected issuer").LogWarn(ctx, logger,
			attr.SlogOAuthIssuer(state.ExpectedIssuer),
			attr.SlogRemoteSessionIssuerID(state.RemoteSessionIssuerID.String()),
			attr.SlogOAuthResponseIssuer(truncateForMessage(responseIssuer)),
			attr.SlogOAuthFailureReason(reason),
		)
	}
	// A provider that does not advertise iss has nothing to compare against yet.
	// Recording what it sends shows whether comparing it would break that provider.
	if state.ExpectedIssuer == "" && q.Has("iss") {
		logger.InfoContext(ctx, "remote login callback carried an issuer the provider does not advertise",
			attr.SlogRemoteSessionIssuerID(state.RemoteSessionIssuerID.String()),
			attr.SlogOAuthResponseIssuer(truncateForMessage(responseIssuer)),
		)
	}

	if errCode != "" {
		if errCode == oautherr.CodeAccessDenied {
			t.Refuse(ctx, mcpconnectionattempts.CodeProviderDenied)
			// Final destinations acknowledge a completed connection, so a canceled
			// flow must stay on the callback page instead of claiming success.
			if state.FinalRedirectURI != "" {
				return none, fmt.Errorf("complete remote login: %w", oops.WithBrowserReason(oops.E(oops.CodeForbidden, nil, "sign-in was canceled"), oauthui.ReasonCanceled))
			}
			redirect, err := m.remoteLoginDestination(ctx, state, mcpSlug)
			if err != nil {
				t.Refuse(ctx, mcpconnectionattempts.CodeInternalError)
				return none, err
			}
			return RemoteLoginResult{RedirectURL: redirect, Grant: nil}, nil
		}
		if errCode == oautherr.CodeInvalidTarget {
			cause := oautherr.RFC6749Error{
				Code:        errCode,
				Description: truncateForMessage(q.Get("error_description")),
				URI:         truncateForMessage(q.Get("error_uri")),
			}
			return m.retryWithoutResource(r, t, logger, state, cause)
		}
		happened := providerErrorHappened(errCode)
		t.Refuse(ctx, happened, mcpconnectionattempts.Detail(oautherr.RegisteredCodeLabel(errCode)))
		m.recordCIMDAuthorizationFailure(ctx, state, errCode, q.Get("error_description"))
		// RFC 6749 §4.1.2.1: the provider's own codes for an outage at authorize.
		if errCode == oautherr.CodeTemporarilyUnavailable || errCode == oautherr.CodeServerError {
			return none, providerOutageError(oops.E(oops.CodeUnavailable, nil, "The sign-in provider returned an error: %s", errCode).LogWarn(ctx, logger, attr.SlogOAuthError(errCode)), m.providerLabel(ctx, state))
		}
		return none, fmt.Errorf("complete remote login: %w", oops.WithBrowserReason(denied(ctx, logger, q), refusalReason(happened, errCode, 0)))
	}

	// Only the default consent bounce is built from the route base; one no
	// longer served fails before the code is exchanged.
	if state.ConsentURL == "" && state.FinalRedirectURI == "" {
		_, ok := state.RouteBase.Resolve()
		if !ok {
			t.Refuse(ctx, mcpconnectionattempts.CodeExpired)
			return none, fmt.Errorf("complete remote login: %w", oops.WithBrowserReason(oops.E(oops.CodeUnauthorized, nil, "remote login state not found or expired").LogWarn(ctx, logger), oauthui.ReasonExpired))
		}
	}

	// Hoisted above the DB lookup + upstream code exchange so a state with a
	// missing/zero Subject fails fast — otherwise we burn the single-use
	// upstream authorization code on a request that can't produce a
	// remote_sessions row anyway.
	if state.Subject == nil || state.Subject.IsZero() {
		t.Refuse(ctx, mcpconnectionattempts.CodeInternalError)
		return none, fmt.Errorf("complete remote login: %w", oops.WithBrowserReason(oops.E(oops.CodeUnauthorized, nil, "remote login requires a stamped subject on the parent challenge").LogError(ctx, logger), oauthui.ReasonInternal))
	}
	if err := state.Authority.ValidateLive(ctx, m.db); err != nil {
		code, detail := AuthorityHappened(err)
		t.Refuse(ctx, code, detail)
		return none, oops.E(oops.CodeUnauthorized, err, "private OAuth authority is no longer valid").LogError(ctx, logger)
	}
	if state.Authority.IsPrivate() {
		if m.privateAuthorityValidator == nil {
			t.Refuse(ctx, mcpconnectionattempts.CodeInternalError)
			return none, fmt.Errorf("complete remote login: %w", oops.WithBrowserReason(oops.E(oops.CodeUnauthorized, nil, "private MCP endpoint authority validator is unavailable").LogError(ctx, logger), oauthui.ReasonInternal))
		}
		if err := m.privateAuthorityValidator(ctx, state); err != nil {
			code, detail := AuthorityHappened(err)
			t.Refuse(ctx, code, detail)
			return none, oops.E(oops.CodeUnauthorized, err, "private MCP endpoint authority is no longer valid").LogError(ctx, logger)
		}
	}

	if err := m.validateRemoteLoginAuthorization(ctx, state); err != nil {
		return none, remoteLoginAuthorizationError(ctx, logger, t, err)
	}

	queries := remotesessions_repo.New(m.db)
	clientRow, err := queries.GetRemoteSessionClientByID(ctx, remotesessions_repo.GetRemoteSessionClientByIDParams{
		ID:             state.RemoteSessionClientID,
		ProjectID:      state.ProjectID,
		OrganizationID: state.OrganizationID,
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			t.Refuse(ctx, mcpconnectionattempts.CodeConnectionChanged, mcpconnectionattempts.Cause("registration_gone"))
		}
		t.Refuse(ctx, mcpconnectionattempts.CodeInternalError)
		return none, oops.E(oops.CodeUnexpected, err, "load Client").LogError(ctx, logger)
	}
	client := clientRow.RemoteSessionClient
	if state.HostedPlacement != nil && client.RemoteSessionIssuerID != state.RemoteSessionIssuerID {
		t.Refuse(ctx, mcpconnectionattempts.CodeConnectionChanged, mcpconnectionattempts.Cause("hosted_issuer_changed"))
		return none, oops.E(oops.CodeUnauthorized, ErrTypedAuthorizationChanged, "hosted Authorization Server changed").LogWarn(ctx, logger)
	}
	// Retain provider metadata before the exchange. An administrative change
	// while the token endpoint responds must not reinterpret its granted scopes.
	exchangeIssuer, err := queries.GetRemoteSessionClientWithIssuerByID(ctx, client.ID)
	if err != nil {
		return none, oops.E(oops.CodeUnexpected, err, "load token exchange issuer").LogError(ctx, logger)
	}

	var clientSecret string
	if stored := clientsecrets.Stored(client.ClientSecretEncrypted, client.ClientSecretOrgEncrypted); clientsecrets.Has(stored) && client.TokenEndpointAuthMethod.String != string(TokenEndpointAuthMethodPrivateKeyJWT) {
		decoded, derr := m.secrets.Open(ctx, nil, clientOwner(client), stored)
		switch {
		case orgencryption.IsUnreadable(derr):
			t.Refuse(ctx, mcpconnectionattempts.CodeInternalError)
			return none, oops.E(oops.CodeUnexpected, derr, "decrypt client secret").LogError(ctx, logger)
		case derr != nil:
			t.Refuse(ctx, mcpconnectionattempts.CodeInternalError)
			return none, oops.E(oops.CodeUnavailable, derr, "the client secret could not be opened right now; try signing in again shortly").LogError(ctx, logger)
		}
		clientSecret = decoded
	}

	authMethod, err := ResolveTokenEndpointAuthMethod(client.TokenEndpointAuthMethod.String, clientSecret)
	if err != nil {
		t.Refuse(ctx, mcpconnectionattempts.CodeCredentialMisconfigured)
		return none, fmt.Errorf("complete remote login: %w", oops.WithBrowserReason(oops.E(oops.CodeUnauthorized, err, "the Client is misconfigured").LogError(ctx, logger), oauthui.ReasonSignInSetup))
	}

	// The exchange rides the issuer's binding as it stands now, like every other
	// back-channel call. Nothing snapshots the transport at redirect time: only
	// a platform admin can move a binding, so a change landing mid-flow is an
	// operator repointing the issuer, and the route this exchange takes is
	// whichever one they chose.
	doer, err := upstreamHTTPDoer(noRedirectClient(m.policy.PooledClient()), m.tunnels, clientRow.TunneledMcpServerID)
	if err != nil {
		t.Refuse(ctx, mcpconnectionattempts.CodeInternalError)
		return none, fmt.Errorf("complete remote login: %w", oops.WithBrowserReason(oops.E(oops.CodeUnauthorized, err, "the identity provider's tunnel transport is unavailable").LogError(ctx, logger), oauthui.ReasonInternal))
	}
	audience := conv.FromPGTextOrEmpty[string](client.Audience)
	assertionIssuer := state.AssertionIssuer
	if authMethod == TokenEndpointAuthMethodPrivateKeyJWT && assertionIssuer == "" {
		// Rolling-deploy compatibility: the prior binary could mint a login state
		// without AssertionIssuer. Use the pre-exchange issuer metadata.
		assertionIssuer = clientAssertionIssuer(exchangeIssuer.IssuerMetadata, exchangeIssuer.IssuerUrl)
	}
	assertionAudience, err := ResolveTokenEndpointAuthAudience(client.TokenEndpointAuthAudienceFormat.String, assertionIssuer, state.TokenEndpoint)
	if err != nil && authMethod == TokenEndpointAuthMethodPrivateKeyJWT {
		t.Refuse(ctx, mcpconnectionattempts.CodeCredentialMisconfigured)
		return none, fmt.Errorf("complete remote login: %w", oops.WithBrowserReason(oops.E(oops.CodeUnauthorized, err, "the Client's assertion audience is misconfigured").LogError(ctx, logger), oauthui.ReasonSignInSetup))
	}
	// The pair the exchange returns has to be stored, and the code cannot be
	// redeemed twice, so the organization's key must be able to seal it first:
	// the organization the session will be stored with, resolved as the grant
	// upsert resolves it.
	sessionOrganization, err := remotesessions_repo.New(m.db).GetRemoteSessionClientSessionOrganization(ctx, client.ID)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		t.Refuse(ctx, mcpconnectionattempts.CodeInternalError)
		return none, oops.E(oops.CodeUnexpected, err, "resolve the session's organization").LogError(ctx, logger)
	}
	if err := m.tokens.RequireUsable(ctx, nil, conv.ToPGTextEmpty(sessionOrganization)); err != nil {
		t.Refuse(ctx, mcpconnectionattempts.CodeTransientFailure)
		return none, oops.E(oops.CodeUnavailable, err, "the session's tokens cannot be stored right now; try signing in again shortly").LogError(ctx, logger)
	}
	tok, err := m.exchangeCode(ctx, doer, state, TokenEndpointClientAuth{
		Method:                authMethod,
		RemoteSessionClientID: client.ID,
		OrganizationID:        client.OrganizationID.String,
		JSONWebKeySetID:       client.JsonWebKeySetID.UUID,
		ClientID:              client.ClientID,
		ClientSecret:          clientSecret,
		AssertionAudience:     assertionAudience,
		AssertionSigner:       m.assertions,
	}, audience, code)
	if err != nil {
		if oauthErr, ok := errors.AsType[oautherr.RFC6749Error](err); ok && oauthErr.Code == oautherr.CodeInvalidTarget {
			return m.retryWithoutResource(r, t, logger, state, err)
		}
		t.At(mcpconnectionattempts.StepProviderToken)
		happened := exchangeHappened(err, clientRow.TunneledMcpServerID.Valid)
		t.Refuse(ctx, happened)
		m.noteExchangeTokenEndpointMissing(ctx, logger, client.ID, err)
		return none, exchangeFailureAnswer(ctx, logger, err, happened, clientRow.TunneledMcpServerID.Valid, func() string { return m.providerLabel(ctx, state) })
	}
	// The pair is live upstream from this line on, and every path out of here
	// that does not store it strands it: unreachable through Speakeasy, and outside
	// the reach of every revoke path since no row points at it. So arm the
	// revocation on the exchange rather than on the first thing done with the
	// result — sealing it can fail too — and disarm it once the row is
	// committed.
	t.At(mcpconnectionattempts.StepProviderToken)
	stranded := true
	defer func() {
		if !stranded {
			return
		}
		m.revoker.RevokeUnstoredDetached(ctx, state.RemoteSessionClientID, tok.AccessToken, tok.RefreshToken)
	}()

	identity, interfaces, jwtAccess := m.identityFromExchange(ctx, logger, tok, client.ID, client.ClientID, state.Resource, state.Nonce, state.OrganizationID)
	identityCols := identity.columns()
	enrichment, err := buildEnrichment(tok, identity, interfaces, jwtAccess.retained())
	if err != nil {
		logIdentityFailure(ctx, logger, "enrichment document dropped; session stored without it", err, attr.SlogRemoteSessionClientID(client.ID.String()))
		// The interface records survive the overflow: the id token rejection marker must outlive it.
		var noTokenResponse tokenResponse
		if enrichment, err = buildEnrichment(noTokenResponse, nil, interfaces, nil); err != nil {
			logIdentityFailure(ctx, logger, "enrichment interfaces dropped; session stored without them", err, attr.SlogRemoteSessionClientID(client.ID.String()))
		}
	}

	// A token with no reported expiry — neither expires_in nor a JWT exp —
	// is stored with NULL access_expires_at, "no known expiry", rather than a
	// deadline the provider never asserted. validateAndRefresh serves that
	// token as-is; a refresh token does not imply that the access token
	// expires.
	now := time.Now()
	accessExpires := tok.AccessExpiresAt(now)

	// A deadline the provider asserts is persisted even when it has already
	// passed: with a refresh grant the first resolution refreshes, and the
	// session recovers on its own. With no refresh grant there is nothing to
	// recover with — the row would report the session as connected while
	// every resolution answered with a reconnect prompt, and a provider that
	// pins exp to its own session rather than to this grant would mint the
	// same dead row again on reconnect. exp is upstream wall-clock time, so a
	// host clock running ahead of the provider reaches this too. The margin
	// is the one the request path refreshes at, and the armed revocation
	// above returns the pair to the provider.
	if tok.RefreshToken == "" && accessExpires != nil && !accessExpires.After(now.Add(AccessTokenExpirySkew)) {
		t.Refuse(ctx, mcpconnectionattempts.CodeUnrenewableToken)
		return none, oops.E(oops.CodeUnauthorized, nil, "the identity provider issued an access token that is expired or about to expire, and no refresh token to renew it").LogWarn(ctx, logger,
			attr.SlogRemoteSessionAccessExpiresAt(*accessExpires),
		)
	}

	refreshTimeout, refreshTimeoutReported := tok.RefreshTokenTimeoutSeconds()
	refreshExpires := expirationDeadline(now, refreshTimeout, refreshTimeoutReported)
	authorizationLifetime, authorizationLifetimeReported := tok.AuthorizationLifetimeSeconds()
	authorizationExpires := expirationDeadline(now, authorizationLifetime, authorizationLifetimeReported)

	// RFC 6749 §5.1: a response that omits scope granted exactly what was
	// requested, so the requested set is what the session records.
	scopes := tok.scopesForIssuer(exchangeIssuer.IssuerUrl)
	if !tok.ScopeReported() {
		if jwtAccess.ok() && jwtAccess.scopePresent {
			scopes = jwtAccess.scopes
		} else {
			scopes = state.Scopes
		}
	}
	if scopes == nil {
		scopes = []string{}
	}
	// Recheck subject permission after the exchange, before taking database
	// locks. The exact typed binding or hosted placement is then locked through
	// grant commit below.
	if err := m.validateRemoteLoginAuthorization(ctx, state); err != nil {
		return none, remoteLoginAuthorizationError(ctx, logger, t, err)
	}
	dbtx, err := m.db.Begin(ctx)
	if err != nil {
		t.Refuse(ctx, mcpconnectionattempts.CodeInternalError)
		return none, oops.E(oops.CodeUnexpected, err, "begin Authorization Server session transaction").LogError(ctx, logger)
	}
	defer o11y.NoLogDefer(func() error { return dbtx.Rollback(ctx) })
	txQueries := remotesessions_repo.New(dbtx)

	if state.HostedPlacement != nil && state.MetaMcpServerID.Valid && state.RouteBase != mcproute.OrganizationGateway {
		if err := state.validateHostedGateway(ctx, dbtx, true); err != nil {
			if errors.Is(err, ErrTypedAuthorizationDenied) {
				t.Refuse(ctx, TypedAuthorizationHappened(err))
				return none, fmt.Errorf("complete remote login: %w", oops.WithBrowserReason(oops.E(oops.CodeUnauthorized, err, "hosted gateway is no longer valid").LogWarn(ctx, logger), TypedAuthorizationReason(err)))
			}
			t.Refuse(ctx, mcpconnectionattempts.CodeInternalError)
			return none, oops.E(oops.CodeUnexpected, err, "lock hosted gateway").LogError(ctx, logger)
		}
	}

	// Typed writers lock the server before the issuer and registration. Keep
	// legacy callbacks unchanged, but follow that order for typed logins too.
	var serverID uuid.UUID
	if a := state.TypedAuthorization; a != nil {
		serverID = a.ServerID
	} else if a := state.HostedPlacement; a != nil {
		serverID = a.ServerID
	}
	if serverID != uuid.Nil {
		if _, err := txQueries.LockTypedRemoteLoginServer(ctx, remotesessions_repo.LockTypedRemoteLoginServerParams{McpServerID: serverID, ProjectID: state.ProjectID, OrganizationID: state.OrganizationID}); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return none, oops.E(oops.CodeUnauthorized, err, "connection server is no longer valid").LogWarn(ctx, logger)
			}
			return none, oops.E(oops.CodeUnexpected, err, "lock connection server").LogError(ctx, logger)
		}
	}

	if state.HostedPlacement != nil && state.MetaMcpServerID.Valid && state.RouteBase != mcproute.OrganizationGateway {
		if err := state.lockHostedGatewayMember(ctx, dbtx); err != nil {
			if errors.Is(err, ErrTypedAuthorizationChanged) {
				t.Refuse(ctx, mcpconnectionattempts.CodeConnectionChanged, mcpconnectionattempts.Cause("gateway_member_changed"))
				return none, oops.E(oops.CodeUnauthorized, err, "hosted gateway membership is no longer valid").LogWarn(ctx, logger)
			}
			t.Refuse(ctx, mcpconnectionattempts.CodeInternalError)
			return none, oops.E(oops.CodeUnexpected, err, "lock hosted gateway membership").LogError(ctx, logger)
		}
	}

	// Issuer first, before the client row, so this transaction and an issuer
	// migration acquire locks in the same order. A login whose issuer was
	// retired in the meantime is rejected here rather than stored against the
	// tombstone.
	if _, err := txQueries.LockLiveUserSessionIssuerForRemoteSessionWrite(ctx, remotesessions_repo.LockLiveUserSessionIssuerForRemoteSessionWriteParams{
		ID: state.UserSessionIssuerID, ProjectID: state.ProjectID, OrganizationID: state.OrganizationID,
	}); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			t.Refuse(ctx, mcpconnectionattempts.CodeConnectionChanged, mcpconnectionattempts.Cause("sign_in_issuer_gone"))
			return none, oops.E(oops.CodeUnauthorized, nil, "the identity provider this login was started from no longer exists").LogWarn(ctx, logger)
		}
		t.Refuse(ctx, mcpconnectionattempts.CodeInternalError)
		return none, oops.E(oops.CodeUnexpected, err, "lock MCP sign-in for Authorization Server session write").LogError(ctx, logger)
	}

	if state.HostedPlacement != nil {
		_, err := txQueries.LockHostedRemoteLoginUpstreamIssuer(ctx, state.RemoteSessionIssuerID)
		if errors.Is(err, pgx.ErrNoRows) {
			t.Refuse(ctx, mcpconnectionattempts.CodeConnectionChanged, mcpconnectionattempts.Cause("hosted_issuer_gone"))
			return none, oops.E(oops.CodeUnauthorized, err, "hosted Authorization Server is no longer valid").LogWarn(ctx, logger)
		}
		if err != nil {
			t.Refuse(ctx, mcpconnectionattempts.CodeInternalError)
			return none, oops.E(oops.CodeUnexpected, err, "lock hosted Authorization Server").LogError(ctx, logger)
		}
	}

	// The client lock serializes publication with registration deletion and
	// issuer retirement. If the client is already gone, the binding check
	// below rejects the exchange and leaves its upstream revoke armed.
	if _, err := txQueries.LockRemoteSessionClientForSessionWrite(ctx, state.RemoteSessionClientID); err != nil && !errors.Is(err, pgx.ErrNoRows) {
		t.Refuse(ctx, mcpconnectionattempts.CodeInternalError)
		return none, oops.E(oops.CodeUnexpected, err, "lock Client").LogError(ctx, logger)
	}

	if state.HostedPlacement != nil {
		if err := state.validateHostedPlacement(ctx, dbtx, true); err != nil {
			t.Refuse(ctx, TypedAuthorizationHappened(err))
			return none, fmt.Errorf("complete remote login: %w", oops.WithBrowserReason(oops.E(oops.CodeUnauthorized, err, "hosted connection placement is no longer valid").LogWarn(ctx, logger), TypedAuthorizationReason(err)))
		}
	} else if state.TypedAuthorization != nil {
		a := state.TypedAuthorization

		if _, err := txQueries.LockTypedRemoteLoginAuthorization(ctx, remotesessions_repo.LockTypedRemoteLoginAuthorizationParams{
			AuthClientID: a.AuthClientID, OrganizationID: state.OrganizationID, ProjectID: state.ProjectID,
			RemoteSessionClientID: state.RemoteSessionClientID, McpServerID: a.ServerID,
		}); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				t.Refuse(ctx, mcpconnectionattempts.CodeConnectionChanged, mcpconnectionattempts.Cause("auth_client_binding_gone"))
				return none, oops.E(oops.CodeUnauthorized, err, "typed connection binding is no longer valid").LogWarn(ctx, logger)
			}
			t.Refuse(ctx, mcpconnectionattempts.CodeInternalError)
			return none, oops.E(oops.CodeUnexpected, err, "lock typed connection binding").LogError(ctx, logger)
		}
	} else {
		// Deliberately the issuer this login started from, not "any live binding
		// on the client": the consent that produced this code was given on that
		// issuer's surface, so its deletion ends the login rather than quietly
		// re-homing the grant onto a sibling the user was never shown. The user
		// re-authorizes through the surviving surface instead.
		bound, err := txQueries.CheckRemoteSessionClientBindingForUserSessionIssuer(ctx, remotesessions_repo.CheckRemoteSessionClientBindingForUserSessionIssuerParams{
			RemoteSessionClientID: state.RemoteSessionClientID,
			UserSessionIssuerID:   state.UserSessionIssuerID,
			ProjectID:             state.ProjectID,
			OrganizationID:        state.OrganizationID,
		})
		if err != nil {
			t.Refuse(ctx, mcpconnectionattempts.CodeInternalError)
			return none, oops.E(oops.CodeUnexpected, err, "recheck Client binding").LogError(ctx, logger)
		}
		if !bound {
			t.Refuse(ctx, mcpconnectionattempts.CodeConnectionChanged, mcpconnectionattempts.Cause("registration_unbound"))
			return none, oops.E(oops.CodeUnauthorized, nil, "the connection this login was started from no longer exists").LogWarn(ctx, logger)
		}
	}

	if state.HostedPlacement != nil && state.RouteBase == mcproute.OrganizationGateway {
		// A derived gateway has no persisted parent to lock. Recheck its issuer
		// inventory and availability immediately before writing, after waiting
		// for the issuer, registration and placement locks.
		if err := state.validateHostedGateway(ctx, dbtx, false); err != nil {
			if errors.Is(err, ErrTypedAuthorizationChanged) {
				t.Refuse(ctx, mcpconnectionattempts.CodeConnectionChanged, mcpconnectionattempts.Cause("gateway_changed"))
				return none, oops.E(oops.CodeUnauthorized, err, "hosted gateway is no longer valid").LogWarn(ctx, logger)
			}
			t.Refuse(ctx, mcpconnectionattempts.CodeInternalError)
			return none, oops.E(oops.CodeUnexpected, err, "recheck hosted gateway issuer").LogError(ctx, logger)
		}
	}

	// Lock the organization row through commit so serving-state updates
	// serialize with grant publication.
	lockedOrg, err := txQueries.LockOrganizationForRemoteSessionWrite(ctx, state.OrganizationID)
	if errors.Is(err, pgx.ErrNoRows) {
		t.Refuse(ctx, mcpconnectionattempts.CodeOrganizationNotServed, mcpconnectionattempts.Cause("organization_missing"))
		return none, oops.E(oops.CodeUnauthorized, ErrTypedAuthorizationChanged, "connection authorization is no longer valid").LogWarn(ctx, logger)
	}
	if err != nil {
		t.Refuse(ctx, mcpconnectionattempts.CodeInternalError)
		return none, oops.E(oops.CodeUnexpected, err, "lock remote login organization").LogError(ctx, logger)
	}
	var servingOrg organizationsrepo.OrganizationMetadatum
	servingOrg.ID = lockedOrg.ID
	servingOrg.Whitelisted = lockedOrg.Whitelisted
	servingOrg.DisabledAt = lockedOrg.DisabledAt
	if refusal := orgserving.Check(servingOrg); refusal != orgserving.RefusalNone {
		logger.InfoContext(ctx, "remote login organization is not served", attr.SlogOrganizationID(servingOrg.ID), attr.SlogReason(string(refusal)))
		t.Refuse(ctx, mcpconnectionattempts.CodeOrganizationNotServed, mcpconnectionattempts.Cause(string(refusal)))
		return none, oops.E(oops.CodeUnauthorized, ErrTypedAuthorizationChanged, "connection authorization is no longer valid").LogWarn(ctx, logger)
	}

	storedSession, err := storeRemoteSessionGrant(ctx, dbtx, m.tokens, state.OrganizationID, remotesessions_repo.UpsertRemoteSessionGrantParams{
		SubjectUrn:            *state.Subject,
		UserSessionIssuerID:   state.UserSessionIssuerID,
		RemoteSessionClientID: state.RemoteSessionClientID,
		AccessExpiresAt:       conv.PtrToPGTimestamptz(accessExpires),
		AuthorizationExpiresAt: conv.PtrToPGTimestamptz(
			authorizationExpires,
		),
		RefreshExpiresAt:    conv.PtrToPGTimestamptz(refreshExpires),
		Scopes:              scopes,
		Resource:            conv.ToPGTextEmpty(state.Resource),
		UpstreamSubject:     identityCols.Subject,
		UpstreamEmail:       identityCols.Email,
		UpstreamDisplayName: identityCols.DisplayName,
		IdentitySource:      identityCols.Source,
		Enrichment:          enrichment,
	}, upstreamtokens.RemoteSessionTokens{AccessToken: tok.AccessToken, RefreshToken: tok.RefreshToken, KeepRefreshToken: false})
	if err != nil {
		if errors.Is(err, errRemoteLoginWithoutOrganization) {
			t.Refuse(ctx, mcpconnectionattempts.CodeExpired)
			return none, fmt.Errorf("complete remote login: %w", oops.WithBrowserReason(oops.E(oops.CodeUnauthorized, err, "this login expired, start it again").LogWarn(ctx, logger), oauthui.ReasonExpired))
		}
		if orgencryption.IsKeyProblem(err) {
			t.Refuse(ctx, mcpconnectionattempts.CodeTransientFailure)
			return none, oops.E(oops.CodeUnavailable, err, "the session's tokens cannot be stored right now; try signing in again shortly").LogError(ctx, logger)
		}
		t.Refuse(ctx, mcpconnectionattempts.CodeInternalError)
		return none, oops.E(oops.CodeUnexpected, err, "store Authorization Server session").LogError(ctx, logger)
	}

	if err := dbtx.Commit(ctx); err != nil {
		t.Refuse(ctx, mcpconnectionattempts.CodeInternalError)
		return none, oops.E(oops.CodeUnexpected, err, "commit Authorization Server session").LogError(ctx, logger)
	}
	stranded = false
	t.With(mcpconnectionattempts.RemoteSession(storedSession.ID))
	t.At(mcpconnectionattempts.StepProviderSignIn)
	t.Succeed(ctx, mcpconnectionattempts.ResultSignedIn)

	redirect, err := m.remoteLoginDestination(ctx, state, mcpSlug)
	if err != nil {
		t.Refuse(ctx, mcpconnectionattempts.CodeInternalError)
		return none, err
	}
	return RemoteLoginResult{
		RedirectURL: redirect,
		Grant: &RemoteGrant{
			ConnectionPopup:        state.ConnectionPopup,
			GrantGeneration:        storedSession.GrantGeneration,
			ParentChallengeID:      state.ParentChallengeID,
			UserSessionIssuerID:    state.UserSessionIssuerID,
			RemoteSessionClientID:  client.ID,
			Subject:                *state.Subject,
			RemoteSessionID:        storedSession.ID,
			RemoteSessionUpdatedAt: storedSession.UpdatedAt.Time,
		},
	}, nil
}

// remoteLoginDestination uses only the server-owned destination stored when the
// flow started. Consent revalidates the parent challenge when the browser returns.
func (m *ChallengeManager) remoteLoginDestination(ctx context.Context, state RemoteLoginState, mcpSlug string) (string, error) {
	if state.FinalRedirectURI != "" {
		return state.FinalRedirectURI, nil
	}
	if state.ConsentURL != "" {
		redirect := state.ConsentURL
		if state.ConsentServer != "" {
			redirect += "&server=" + url.QueryEscape(state.ConsentServer)
		}
		return redirect, nil
	}
	routeBase, ok := state.RouteBase.Resolve()
	if !ok {
		return "", fmt.Errorf("complete remote login: %w", oops.WithBrowserReason(oops.E(oops.CodeUnauthorized, nil, "remote login state not found or expired"), oauthui.ReasonExpired))
	}
	redirectBaseURL := m.serverURL.String()
	if state.Authority.IsPrivate() {
		redirectBaseURL = state.Authority.BaseURL
	} else if state.Authority.Surface == requestorigin.SurfacePlatform && state.Authority.BaseURL != "" {
		// A platform authority's origin is the server URL or an extra platform
		// host (GRAM_PLATFORM_HOSTS), stamped by request middleware at mint.
		// Consent revalidates it on arrival, so return to the host the flow
		// started on rather than the configured server URL.
		redirectBaseURL = state.Authority.BaseURL
	} else if state.Authority.Surface == requestorigin.SurfaceCustomDomain && state.Authority.CustomDomainID.Valid {
		domain, derr := customdomainsrepo.New(m.db).GetCustomDomainByIDAndOrganization(ctx, customdomainsrepo.GetCustomDomainByIDAndOrganizationParams{
			ID: state.Authority.CustomDomainID.UUID, OrganizationID: state.Authority.OrganizationID,
		})
		if derr == nil && domain.Verified && domain.Activated && !domain.Deleted && "https://"+strings.ToLower(domain.Domain) == state.Authority.BaseURL {
			redirectBaseURL = state.Authority.BaseURL
		}
	}
	redirect := fmt.Sprintf("%s/%s/%s/connect?state=%s", strings.TrimRight(redirectBaseURL, "/"), routeBase, mcpSlug, url.QueryEscape(state.ParentChallengeID))
	if state.ConsentServer != "" {
		redirect += "&server=" + url.QueryEscape(state.ConsentServer)
	}
	return redirect, nil
}

func (m *ChallengeManager) recordCIMDAuthorizationFailure(ctx context.Context, state RemoteLoginState, code, description string) {
	if m.registrationTelemetry == nil {
		return
	}

	// Classify first: access_denied is the ordinary user cancellation and is
	// not recorded, so the lookup that only decides whether this was a CIMD
	// client is wasted on the most common denial there is.
	failure, record := registration.ClassifyCIMDAuthorizationError(code, description)
	if !record {
		return
	}

	clientRow, err := remotesessions_repo.New(m.db).GetRemoteSessionClientByID(ctx, remotesessions_repo.GetRemoteSessionClientByIDParams{
		ID:             state.RemoteSessionClientID,
		ProjectID:      state.ProjectID,
		OrganizationID: state.OrganizationID,
	})
	if err != nil || !clientRow.RemoteSessionClient.ClientIDMetadataUri.Valid {
		return
	}

	m.registrationTelemetry.RecordFailure(ctx, registration.MethodCIMD, failure)
}

// providerErrorHappened maps an authorization error the provider sent back.
func providerErrorHappened(code string) mcpconnectionattempts.Code {
	switch code {
	case oautherr.CodeInvalidScope, oautherr.CodeUnauthorizedClient:
		return mcpconnectionattempts.CodeProviderOAuthInvalidScope
	case oautherr.CodeInvalidClient:
		return mcpconnectionattempts.CodeProviderOAuthInvalidClient
	case oautherr.CodeTemporarilyUnavailable:
		return mcpconnectionattempts.CodeProviderUnavailable
	case oautherr.CodeServerError:
		return mcpconnectionattempts.CodeProviderServerError
	default:
		return mcpconnectionattempts.CodeSignInProviderError
	}
}

// exchangeHappened maps a failed code exchange, by the same reading exchangeFailure makes.
func exchangeHappened(err error, tunneled bool) mcpconnectionattempts.Code {
	if errors.Is(err, tunnelrouting.ErrRouteStoreUnavailable) {
		return mcpconnectionattempts.CodeInternalError
	}
	if _, ok := errors.AsType[*tokenEndpointSigningError](err); ok {
		return mcpconnectionattempts.CodeInternalError
	}
	if _, ok := errors.AsType[*tokenExchangeRequestError](err); ok {
		return mcpconnectionattempts.CodeCredentialMisconfigured
	}
	if _, ok := errors.AsType[*tokenExchangeUnavailableError](err); ok {
		if errors.Is(err, tunnelrouting.ErrNoTunnelRoute) {
			return mcpconnectionattempts.CodeTunnelUnavailable
		}
		if code, ok := mcpconnectionattempts.AddressHappened(err, tunneled); ok {
			return code
		}
		return mcpconnectionattempts.CodeProviderUnreachable
	}
	endpointErr, ok := errors.AsType[*tokenEndpointError](err)
	if !ok {
		return mcpconnectionattempts.CodeProviderServerError
	}
	if tunneled && endpointErr.tunnelError != "" {
		return mcpconnectionattempts.CodeTunnelUnavailable
	}
	code := ""
	if oauthErr, ok := errors.AsType[oautherr.RFC6749Error](err); ok {
		code = tokenEndpointErrorCode(oauthErr.Code)
	}
	switch {
	case code == oautherr.CodeTemporarilyUnavailable:
		return mcpconnectionattempts.CodeProviderUnavailable
	case code == oautherr.CodeServerError:
		return mcpconnectionattempts.CodeProviderServerError
	case code == oautherr.CodeAccessDenied:
		return mcpconnectionattempts.CodeProviderDenied
	case code == oautherr.CodeInvalidClient, code == "" && endpointErr.statusCode == http.StatusUnauthorized:
		return mcpconnectionattempts.CodeProviderOAuthInvalidClient
	case code == oautherr.CodeInvalidScope, code == oautherr.CodeUnauthorizedClient:
		return mcpconnectionattempts.CodeProviderOAuthInvalidScope
	case code == oautherr.CodeInvalidGrant:
		return mcpconnectionattempts.CodeProviderOAuthInvalidGrant
	case exchangeRefusalCodes[code]:
		return mcpconnectionattempts.CodeSignInProviderError
	case endpointErr.statusCode == http.StatusTooManyRequests:
		return mcpconnectionattempts.CodeProviderRateLimited
	case endpointErr.statusCode == http.StatusServiceUnavailable:
		return mcpconnectionattempts.CodeProviderUnavailable
	case endpointErr.statusCode/100 == 4:
		return mcpconnectionattempts.CodeSignInProviderError
	default:
		return mcpconnectionattempts.CodeProviderServerError
	}
}

// denied rejects the callback; the public message echoes only IETF-registered error codes.
func denied(ctx context.Context, logger *slog.Logger, q url.Values) error {
	errCode := q.Get("error")
	message := "remote authn challenge denied"
	if oautherr.IsIETFRegisteredCode(errCode) {
		message += ": " + errCode
	}
	return oops.E(oops.CodeUnauthorized, nil, "%s", message).LogWarn(ctx, logger,
		attr.SlogOAuthError(truncateForMessage(errCode)),
		attr.SlogOAuthErrorDescription(truncateForMessage(q.Get("error_description"))),
	)
}

// connectionPopupError marks a failed callback for a reconnect the dashboard started.
type connectionPopupError struct{ err error }

func (e *connectionPopupError) Error() string { return e.err.Error() }
func (e *connectionPopupError) Unwrap() error { return e.err }

// IsConnectionPopupFailure reports a failed callback for a reconnect the dashboard started, not an MCP client.
func IsConnectionPopupFailure(err error) bool {
	_, ok := errors.AsType[*connectionPopupError](err)
	return ok
}

// ErrProviderOutageExternal marks a provider-caused 5xx at sign-in that shouldn't alert on-call.
var ErrProviderOutageExternal = errors.New("sign-in provider outage")

// TagExternalOutage marks the response to err as caused outside Speakeasy.
func TagExternalOutage(w http.ResponseWriter, err error) {
	if errors.Is(err, ErrProviderOutageExternal) {
		w.Header().Set(constants.HeaderProxiedResponse, "1")
	}
}

// providerOutageError presents a provider outage as one to try again shortly.
func providerOutageError(err *oops.ShareableError, provider string) error {
	presented := oops.WithBrowserProvider(oops.WithBrowserReason(err, oauthui.ReasonProviderUnavailable), provider)
	return fmt.Errorf("complete remote login: %w: %w", ErrProviderOutageExternal, presented)
}

// providerLabel is the issuer's host; a tunneled provider's host stays off the page.
func (m *ChallengeManager) providerLabel(ctx context.Context, state RemoteLoginState) string {
	row, err := remotesessions_repo.New(m.db).GetRemoteSessionClientWithIssuerByID(ctx, state.RemoteSessionClientID)
	if err != nil || row.TunneledMcpServerID.Valid {
		return ""
	}
	parsed, err := url.Parse(row.IssuerUrl)
	if err != nil {
		return ""
	}
	return parsed.Hostname()
}

// exchangeFailureAnswer is what a failed code exchange shows: an address an admin fixes, a provider outage, or the failure.
func exchangeFailureAnswer(ctx context.Context, logger *slog.Logger, err error, happened mcpconnectionattempts.Code, tunneled bool, provider func() string) error {
	failure := exchangeFailure(ctx, logger, err, tunneled)
	_, transport := errors.AsType[*tokenExchangeUnavailableError](err)
	if address := guardian.AddressFailureOf(err, tunneled); transport && address != guardian.AddressFine {
		// Still tagged as caused outside Speakeasy, so the response headers stay as they were.
		return fmt.Errorf("complete remote login: %w: %w", ErrProviderOutageExternal, oops.WithBrowserAdminDetail(oops.WithBrowserReason(failure, SignInAddressReason(address)), SignInAddressDetail(address)))
	}
	if !exchangeFailureIsProviderOutage(failure, err) {
		if failure.Code == oops.CodeUnauthorized {
			oauthCode, status := "", 0
			if endpointErr, ok := errors.AsType[*tokenEndpointError](err); ok {
				status = endpointErr.statusCode
				if oauthErr, ok := errors.AsType[oautherr.RFC6749Error](err); ok {
					oauthCode = tokenEndpointErrorCode(oauthErr.Code)
				}
			}
			return fmt.Errorf("complete remote login: %w", oops.WithBrowserReason(failure, refusalReason(happened, oauthCode, status)))
		}
		return failure
	}
	return providerOutageError(failure, provider())
}

// exchangeFailureIsProviderOutage excludes failures Speakeasy's own signing caused.
func exchangeFailureIsProviderOutage(failure *oops.ShareableError, err error) bool {
	if errors.Is(err, tunnelrouting.ErrRouteStoreUnavailable) {
		return false
	}
	if _, signing := errors.AsType[*tokenEndpointSigningError](err); signing {
		return false
	}
	return failure.Code == oops.CodeUnavailable || failure.Code == oops.CodeGatewayError
}

// retryWithoutResource mints one resource-less leg of the same login after
// invalid_target. Refused when the leg already omitted the resource or is the
// retry itself, so an issuer cannot loop the user. Persists nothing: the
// rejection may be of this resource alone, so it stays scoped to this login.
func (m *ChallengeManager) retryWithoutResource(r *http.Request, t *mcpconnectionattempts.Tracker, logger *slog.Logger, state RemoteLoginState, cause error) (RemoteLoginResult, error) {
	ctx := r.Context()
	var none RemoteLoginResult
	logger = logger.With(attr.SlogOAuthError(oautherr.CodeInvalidTarget))
	if state.Resource == "" || state.OmitResource || state.ResourceRetried {
		var attrs []slog.Attr
		status := 0
		if endpointErr, ok := errors.AsType[*tokenEndpointError](cause); ok {
			status = endpointErr.statusCode
			attrs = append(attrs, attr.SlogHTTPResponseStatusCode(endpointErr.statusCode))
		}
		t.Refuse(ctx, mcpconnectionattempts.CodeProviderOAuthInvalidScope, mcpconnectionattempts.Detail(oautherr.CodeInvalidTarget))
		return none, fmt.Errorf("complete remote login: %w", oops.WithBrowserReason(oops.E(oops.CodeUnauthorized, cause, "the identity provider rejected the requested resource").LogWarn(ctx, logger, attrs...), refusalReason(mcpconnectionattempts.CodeProviderOAuthInvalidScope, oautherr.CodeInvalidTarget, status)))
	}

	if err := m.validateRemoteLoginAuthorization(ctx, state); err != nil {
		return none, remoteLoginAuthorizationError(ctx, logger, t, err)
	}
	var clients []Client
	var err error
	if state.TypedAuthorization != nil || state.HostedPlacement != nil {
		clients, err = m.ListAuthClientRegistrations(ctx, state.ProjectID, state.OrganizationID, []uuid.UUID{state.RemoteSessionClientID})
	} else {
		clients, err = m.ListClients(ctx, state.ProjectID, state.OrganizationID, state.UserSessionIssuerID)
	}
	if err != nil {
		t.Refuse(ctx, mcpconnectionattempts.CodeInternalError)
		return none, oops.E(oops.CodeUnexpected, err, "load Client for retry").LogError(ctx, logger)
	}
	idx := slices.IndexFunc(clients, func(c Client) bool { return c.ID == state.RemoteSessionClientID })
	if idx < 0 {
		t.Refuse(ctx, mcpconnectionattempts.CodeConnectionChanged, mcpconnectionattempts.Cause("registration_not_available_for_issuer"))
		return none, oops.E(oops.CodeUnauthorized, cause, "the connection this login was started from no longer exists").LogWarn(ctx, logger)
	}
	client := clients[idx]

	logger.WarnContext(ctx, "identity provider rejected the RFC 8707 resource parameter; retrying the login without it",
		attr.SlogOAuthIssuer(client.IssuerURL),
		attr.SlogRemoteSessionIssuerID(client.RemoteSessionIssuerID.String()),
		attr.SlogError(cause),
	)

	unsupported := false
	client.IssuerResourceIndicatorSupported = &unsupported
	parent := state.parent()
	parent.ClientRequest = mcpconnectionattempts.FromRequest(r)
	authURL, err := m.mintAuthorization(ctx, parent, client, &state, false)
	if err != nil {
		t.Refuse(ctx, mcpconnectionattempts.CodeInternalError)
		return none, oops.E(oops.CodeUnexpected, err, "build authorization url for retry").LogError(ctx, logger)
	}
	t.Continue()
	return RemoteLoginResult{RedirectURL: authURL, Grant: nil}, nil
}

// canonicalCallbackRouteBase is the route base the outbound remote-login
// redirect_uri uses. remote_login_callback is mounted slug-less under /mcp and
// recovers the originating slug from the cached login state. A single stable redirect_uri also
// matches the lone redirect_uri a CIMD client publishes in its metadata
// document; the originating surface lives in the login state's RouteBase for
// the post-callback bounce.
const canonicalCallbackRouteBase = mcproute.MCP

// HandleLegacyProxyCallback is the shim behind `GET /oauth/callback`, the
// oauth_proxy_servers-era redirect_uri that clients flagged LegacyCallbackUrl
// still send upstream. The proxy that once shared this path is gone, so every
// response here is an outbound session callback: forward the query string (state,
// code, error) unchanged to the canonical /mcp/remote_login_callback, where the
// outbound session flow finishes the exchange.
func (m *ChallengeManager) HandleLegacyProxyCallback(w http.ResponseWriter, r *http.Request) error {
	// The query carries no client, so forward to the pinned origin. Every
	// platform host serves the remote-login callback.
	target := RemoteLoginCallbackURL(m.origins.Outbound)
	if raw := r.URL.RawQuery; raw != "" {
		target += "?" + raw
	}
	http.Redirect(w, r, target, http.StatusFound)
	return nil
}

func (m *ChallengeManager) exchangeCode(
	ctx context.Context,
	doer httpDoer,
	state RemoteLoginState,
	clientAuth TokenEndpointClientAuth,
	audience string,
	code string,
) (tokenResponse, error) {
	form := url.Values{}
	form.Set("grant_type", "authorization_code")
	form.Set("code", code)
	form.Set("redirect_uri", state.RedirectURI)
	form.Set("code_verifier", state.CodeVerifier)
	if audience != "" {
		form.Set("audience", audience)
	}
	if state.Resource != "" && !state.OmitResource {
		form.Set("resource", state.Resource)
	}

	req, err := NewTokenEndpointRequest(ctx, state.TokenEndpoint, form, clientAuth)
	if err != nil {
		return tokenResponse{}, &tokenExchangeRequestError{err: fmt.Errorf("new token request: %w", err)}
	}

	resp, err := doer.Do(req)
	if err != nil {
		return tokenResponse{}, &tokenExchangeUnavailableError{err: fmt.Errorf("post token: %w", err)}
	}
	defer o11y.NoLogDefer(func() error { return resp.Body.Close() })

	body, err := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if err != nil {
		return tokenResponse{}, &tokenExchangeUnavailableError{err: fmt.Errorf("read token response body: %w", err)}
	}
	if resp.StatusCode/100 != 2 {
		endpointErr := newTokenEndpointError(resp.StatusCode, resp.Status, body)
		endpointErr.tunnelError = resp.Header.Get(tunnelrouting.ErrorHeader)
		return tokenResponse{}, endpointErr
	}
	var tok tokenResponse
	decodeErr := json.Unmarshal(body, &tok)
	if decodeErr != nil || tok.AccessToken == "" {
		// An OAuth error body under 2xx is checked first: it may not decode as a token response at all.
		if _, ok := oautherr.ParseTokenError(body); ok {
			return tokenResponse{}, newTokenEndpointError(resp.StatusCode, resp.Status, body)
		}
		if decodeErr != nil {
			return tokenResponse{}, &tokenEndpointError{statusCode: resp.StatusCode, tunnelError: "", err: fmt.Errorf("decode token response: %w", decodeErr)}
		}
		return tokenResponse{}, &tokenEndpointError{statusCode: resp.StatusCode, tunnelError: "", err: errors.New("token endpoint returned no access_token")}
	}
	tok.raw = body
	return tok, nil
}

// tokenEndpointError is a code exchange the token endpoint answered without a usable token; the status is kept for the reactive metadata refresh, the text is unchanged.
type tokenEndpointError struct {
	statusCode int

	// tunnelError is the tunnel gateway's error status when the gateway, not the provider, produced the response.
	tunnelError string

	err error
}

func (e *tokenEndpointError) Error() string { return e.err.Error() }

func (e *tokenEndpointError) Unwrap() error { return e.err }

// newTokenEndpointError wraps a parsed OAuth error body, or the raw body when none is recognisable.
func newTokenEndpointError(statusCode int, status string, body []byte) *tokenEndpointError {
	if parsed, ok := oautherr.ParseTokenError(body); ok {
		parsed.Description = truncateForMessage(parsed.Description)
		parsed.URI = truncateForMessage(parsed.URI)
		return &tokenEndpointError{statusCode: statusCode, tunnelError: "", err: fmt.Errorf("token endpoint %s: %w", status, parsed)}
	}
	return &tokenEndpointError{statusCode: statusCode, tunnelError: "", err: fmt.Errorf("token endpoint %s: %s", status, truncateForMessage(string(body)))}
}

// exchangeFailure names why the code exchange failed with fixed text only: an
// IETF-registered OAuth error code, the token endpoint's non-2xx status, or a
// fixed reason for transport, tunnel and signing failures. The provider's
// description and vendor codes reach logs only. invalid_grant stays at error
// level: a PKCE verifier or redirect_uri regression on our side answers it too.
func exchangeFailure(ctx context.Context, logger *slog.Logger, err error, tunneled bool) *oops.ShareableError {
	const message = "token exchange with the identity provider failed"
	if _, ok := errors.AsType[*tokenEndpointSigningError](err); ok {
		code := oops.CodeUnexpected
		if errors.Is(err, errTokenEndpointSigningUnavailable) {
			code = oops.CodeUnavailable
		}
		return oops.E(code, err, "%s: the client assertion could not be signed", message).LogError(ctx, logger)
	}
	if _, ok := errors.AsType[*tokenExchangeUnavailableError](err); ok {
		if address := guardian.AddressFailureOf(err, tunneled); address != guardian.AddressFine {
			return oops.E(oops.CodeGatewayError, err, "token exchange failed: %s. Ask your administrator to check the sign-in provider's address", address.Problem("the sign-in provider")).LogWarn(ctx, logger)
		}
		reason := "the identity provider could not be reached"
		if errors.Is(err, tunnelrouting.ErrNoTunnelRoute) {
			reason = "the MCP tunnel is not connected"
		}
		if errors.Is(err, tunnelrouting.ErrRouteStoreUnavailable) {
			reason = "Speakeasy could not read the MCP tunnel's routes"
		}
		return oops.E(oops.CodeGatewayError, err, "%s: %s", message, reason).LogError(ctx, logger)
	}
	endpointErr, ok := errors.AsType[*tokenEndpointError](err)
	if !ok {
		return oops.E(oops.CodeUnauthorized, err, message).LogError(ctx, logger)
	}

	attrs := []slog.Attr{attr.SlogHTTPResponseStatusCode(endpointErr.statusCode)}
	// A gateway that refused the forward token answered 403, which callers keep seeing as an exchange failure.
	if tunneled && endpointErr.tunnelError != "" && endpointErr.statusCode == http.StatusBadGateway {
		return oops.E(oops.CodeGatewayError, err, "%s: the MCP tunnel could not reach the identity provider", message).LogError(ctx, logger, attrs...)
	}
	code := ""
	if oauthErr, ok := errors.AsType[oautherr.RFC6749Error](err); ok {
		code = tokenEndpointErrorCode(oauthErr.Code)
		if code != "" {
			attrs = append(attrs, attr.SlogOAuthError(code))
		}
		attrs = append(attrs, attr.SlogOAuthErrorDescription(ProviderErrorDescription(oauthErr.Description)))
	}
	status := exchangeFailureCode(endpointErr.statusCode, code)
	switch {
	case oautherr.IsIETFRegisteredCode(code):
		return oops.E(status, err, "%s: %s", message, code).LogError(ctx, logger, attrs...)
	case endpointErr.statusCode/100 == 2:
		return oops.E(status, err, message).LogError(ctx, logger, attrs...)
	case tunneled && endpointErr.statusCode == http.StatusBadGateway:
		// The tunnel agent answers a bare 502 when it cannot reach the provider, indistinguishable from the provider's own.
		return oops.E(status, err, "%s: HTTP 502 from the identity provider or the MCP tunnel agent", message).LogError(ctx, logger, attrs...)
	default:
		return oops.E(status, err, "%s: HTTP %d", message, endpointErr.statusCode).LogError(ctx, logger, attrs...)
	}
}

// exchangeRefusalCodes judge the request, so they stay a refusal under any status; other codes leave it to the status.
var exchangeRefusalCodes = map[string]bool{
	oautherr.CodeAccessDenied:         true,
	oautherr.CodeInvalidClient:        true,
	oautherr.CodeInvalidGrant:         true,
	oautherr.CodeInvalidRequest:       true,
	oautherr.CodeInvalidScope:         true,
	oautherr.CodeInvalidTarget:        true,
	oautherr.CodeUnauthorizedClient:   true,
	oautherr.CodeUnsupportedGrantType: true,
}

// exchangeFailureCode answers a provider outage with 503 or 502 rather than blaming the user's credentials with 401.
func exchangeFailureCode(status int, oauthCode string) oops.Code {
	switch {
	case oauthCode == oautherr.CodeTemporarilyUnavailable:
		return oops.CodeUnavailable
	case oauthCode == oautherr.CodeServerError:
		return oops.CodeGatewayError
	case exchangeRefusalCodes[oauthCode]:
		return oops.CodeUnauthorized
	case status == http.StatusServiceUnavailable, status == http.StatusTooManyRequests:
		return oops.CodeUnavailable
	case status >= http.StatusInternalServerError:
		return oops.CodeGatewayError
	default:
		return oops.CodeUnauthorized
	}
}

// exchangeIssuerReadBudget bounds the detached issuer read a withdrawn token endpoint triggers.
const exchangeIssuerReadBudget = 2 * time.Second

// noteExchangeTokenEndpointMissing requests a reactive metadata refresh when the code exchange hit a withdrawn token endpoint; the issuer row is read off the request path, only on that path.
func (m *ChallengeManager) noteExchangeTokenEndpointMissing(ctx context.Context, logger *slog.Logger, clientRowID uuid.UUID, err error) {
	var endpointErr *tokenEndpointError
	var oauthErr oautherr.RFC6749Error
	if m.issuerMetadata == nil || !errors.As(err, &endpointErr) || !upstreamEndpointMissing(endpointErr.statusCode, errors.As(err, &oauthErr)) {
		return
	}
	statusCode := endpointErr.statusCode
	m.issuerMetadata.detach(ctx, exchangeIssuerReadBudget, func(ctx context.Context) {
		issuer, lerr := remotesessions_repo.New(m.db).GetRemoteSessionClientWithIssuerByID(ctx, clientRowID)
		if lerr != nil {
			logger.WarnContext(ctx, "load issuer for reactive metadata refresh", attr.SlogRemoteSessionClientID(clientRowID.String()), attr.SlogError(lerr))
			return
		}
		noteTokenEndpointMissing(ctx, m.issuerMetadata, issuer, statusCode, false)
	})
}

// identityFromExchange decides who the exchanged grant belongs to: the ID
// token when the exchange returned one, else the issuer's userinfo endpoint.
// An ID token the issuer gives no key set to verify falls back to userinfo,
// which the access token itself authenticates; a rejected one yields no
// identity at all, since its nonce is the one signal of token substitution,
// and a disabled verifier captures none. The returned records name the
// enrichment interfaces that were asked.
func (m *ChallengeManager) identityFromExchange(ctx context.Context, logger *slog.Logger, tok tokenResponse, clientRowID uuid.UUID, externalClientID, resource, nonce, organizationID string) (*UpstreamIdentity, map[string]interfaceRecord, jwtAccessTokenResult) {
	var noAccess jwtAccessTokenResult
	issuer, err := remotesessions_repo.New(m.db).GetRemoteSessionClientWithIssuerByID(ctx, clientRowID)
	if err != nil {
		logIdentityFailure(ctx, logger, "session stored without identity", fmt.Errorf("load issuer for identity capture: %w", err), attr.SlogRemoteSessionClientID(clientRowID.String()))
		return nil, nil, noAccess
	}
	var selected *UpstreamIdentity
	// An issuer with no published key set cannot have its tokens verified;
	// that is a configuration state, not an event worth a warning per grant.
	if tok.IDToken != "" && issuer.JwksUri.Valid && issuer.JwksUri.String != "" {
		// A bound issuer publishes its key set inside the customer network, so
		// without that transport the token cannot be verified at all. Falling
		// back to direct egress would read a key set from whatever answers on
		// the public internet at the same URL, so this stores no identity
		// rather than trusting one the tunnel never vouched for.
		transport, terr := issuerTunnelTransport(m.tunnels, issuer.TunneledMcpServerID)
		if terr != nil {
			logIdentityFailure(ctx, logger, "id token not verified; key set transport unavailable", terr, attr.SlogRemoteSessionClientID(clientRowID.String()))
			return nil, nil, noAccess
		}
		identity, err := m.idTokens.Verify(ctx, tok.IDToken, IDTokenExpectation{
			issuer:              issuer.IssuerUrl,
			clientID:            externalClientID,
			jwksURI:             issuer.JwksUri.String,
			issuerID:            issuer.RemoteSessionIssuerID,
			tunneledMcpServerID: issuer.TunneledMcpServerID,
			transport:           transport,
			signingAlgs:         issuer.IDTokenSigningAlgValuesSupported,
			nonce:               nonce,
			subject:             "",
		})
		switch {
		case err == nil:
			selected = &identity
		case errors.Is(err, errIDTokenVerificationDisabled):
			return nil, nil, noAccess
		case errors.Is(err, jwks.ErrKeyResolverFault):
			// Speakeasy's own fault: store no identity and record no verdict on the token.
			logger.ErrorContext(ctx, "id token not verified; key set lookup failed inside Speakeasy", attr.SlogOAuthIssuer(issuer.IssuerUrl), attr.SlogRemoteSessionClientID(clientRowID.String()), attr.SlogError(err))
			return nil, nil, noAccess
		default:
			logIdentityFailure(ctx, logger, "outbound ID token rejected; session stored without identity", err, attr.SlogOAuthIssuer(issuer.IssuerUrl), attr.SlogRemoteSessionClientID(clientRowID.String()))
			noteUnknownSigningKey(ctx, m.issuerMetadata, issuer, err)
			// The marker keeps a later verify from taking a weaker identity for this grant.
			return nil, map[string]interfaceRecord{IdentitySourceIDToken: {Status: interfaceStatusRejected, At: time.Now(), HTTPStatus: 0, Reason: "rejected at exchange"}}, noAccess
		}
	}
	target := enrichmentTargetFromClient(issuer, organizationID, m.secrets)
	target.resource = resource
	interfaces := map[string]interfaceRecord{}
	if selected == nil {
		userinfo := m.enricher.userinfo(ctx, target, tok.AccessToken)
		if userinfo.ran {
			interfaces[IdentitySourceUserinfo] = userinfo.interfaceRecord
			selected = userinfo.identity
		}
	}
	needsIdentity := selected == nil
	needsScope := !tok.ScopeReported()
	if !needsIdentity && !needsScope {
		return selected, interfaces, noAccess
	}
	access := m.enricher.jwtAccessToken(ctx, target, tok.AccessToken)
	if access.ran {
		interfaces[IdentitySourceJWTAccessToken] = access.interfaceRecord
	}
	if needsIdentity {
		selected = access.identity
	} else {
		m.enricher.rejectJWTForOtherSubject(ctx, target, &access, selected.Subject)
		if access.ran {
			interfaces[IdentitySourceJWTAccessToken] = access.interfaceRecord
		}
		// A stronger identity won; this verification supplies current-token metadata only.
		access.identity = nil
	}
	if len(interfaces) == 0 {
		return selected, nil, access
	}
	return selected, interfaces, access
}

func randomToken(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("read random bytes: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

func s256Challenge(verifier string) string {
	sum := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

// tokenExchangeRequestError means no provider request was sent: local settings
// could not form a request. A nested signing error keeps its operational meaning.
type tokenExchangeRequestError struct{ err error }

func (e *tokenExchangeRequestError) Error() string { return e.err.Error() }
func (e *tokenExchangeRequestError) Unwrap() error { return e.err }

// tokenExchangeUnavailableError preserves the shared exchange error contract.
type tokenExchangeUnavailableError struct{ err error }

func (e *tokenExchangeUnavailableError) Error() string { return e.err.Error() }
func (e *tokenExchangeUnavailableError) Unwrap() error { return e.err }

// storedTokenRow is the part of a status row readStoredTokens judges.
func storedTokenRow(row remotesessions_repo.ListRemoteSessionStatusesForSubjectRow) remotesessions_repo.RemoteSession {
	var sess remotesessions_repo.RemoteSession
	sess.OrganizationID = row.OrganizationID
	sess.AccessTokenEncrypted = row.AccessTokenEncrypted
	sess.AccessTokenOrgEncrypted = row.AccessTokenOrgEncrypted
	sess.RefreshTokenEncrypted = row.RefreshTokenEncrypted
	sess.RefreshTokenOrgEncrypted = row.RefreshTokenOrgEncrypted
	sess.AccessExpiresAt = row.AccessExpiresAt
	sess.RefreshExpiresAt = row.RefreshExpiresAt
	sess.AuthorizationExpiresAt = row.AuthorizationExpiresAt
	return sess
}
