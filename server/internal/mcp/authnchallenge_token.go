// OAuth 2.1 token endpoint (RFC 6749 §4.1.3 / §6) for the issuer-gated
// authn-challenge surface. ServeToken dispatches on grant_type to one of the
// grant handlers below, each of which mints and persists an RFC 6749 §5.1
// response through mintSession.

package mcp

import (
	"cmp"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	redisCache "github.com/go-redis/cache/v9"
	"github.com/google/uuid"
	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/speakeasy-api/gram/server/internal/aivendors"
	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/cache"
	"github.com/speakeasy-api/gram/server/internal/constants"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/mcp/mcpmetrics"
	"github.com/speakeasy-api/gram/server/internal/mcp/mcproute"
	"github.com/speakeasy-api/gram/server/internal/mcp/toolfilter"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionattempts"
	"github.com/speakeasy-api/gram/server/internal/networkingress"
	"github.com/speakeasy-api/gram/server/internal/o11y"
	"github.com/speakeasy-api/gram/server/internal/oautherr"
	"github.com/speakeasy-api/gram/server/internal/oauthwire"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/remotesessions"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/identitychaining"
	remotesessions_repo "github.com/speakeasy-api/gram/server/internal/remotesessions/repo"
	"github.com/speakeasy-api/gram/server/internal/sessiontokens"
	"github.com/speakeasy-api/gram/server/internal/signins"
	"github.com/speakeasy-api/gram/server/internal/urn"
	"github.com/speakeasy-api/gram/server/internal/userblock"
	"github.com/speakeasy-api/gram/server/internal/usersessions"
	"github.com/speakeasy-api/gram/server/internal/usersessions/assertion/idjag"
	"github.com/speakeasy-api/gram/server/internal/usersessions/cimd/admission"
	usersessions_repo "github.com/speakeasy-api/gram/server/internal/usersessions/repo"
)

// tokenResponse is the RFC 6749 §5.1 successful token response shape, plus
// `refresh_token` since we issue them on every grant.
//
// `scope` is intentionally absent: RFC 6749 §5.1 says the returned `scope`
// is the scope of the issued access token, and our access-token JWT
// carries no scope claim — no enforcement, no persistence. Emitting a
// `scope` field here would assert token state we don't hold. Restore it
// when /token mints scope-bearing access tokens.
type tokenResponse struct {
	AccessToken            string `json:"access_token"`
	TokenType              string `json:"token_type"`
	ExpiresIn              int64  `json:"expires_in"`
	RefreshToken           string `json:"refresh_token,omitempty"`
	AuthorizationExpiresIn int64  `json:"authorization_expires_in"`
}

const (
	// refreshTokenReplayGracePeriod bounds the rotation lock and cached
	// rotation failures. A successful rotation's replay instead lives until
	// its successor access token expires (refreshTokenReplayTTL), because
	// clients such as Codex run several processes on one stored credential
	// and the losers present the old refresh token long after the winner.
	refreshTokenReplayGracePeriod     = 30 * time.Second
	refreshTokenReplayWait            = 5 * time.Second
	refreshTokenReplayInitialPollWait = 20 * time.Millisecond
	refreshTokenReplayMaxPollWait     = 1 * time.Second
)

// errRefreshTokenClaimConflict means the transaction lost a concurrent update
// before minting a successor. Its caller must wait for the winner's replay,
// never publish a terminal failure over a potentially unpublished outcome.
var errRefreshTokenClaimConflict = errors.New("refresh token claim conflicted with a concurrent update")

// userSessionRefreshReplay is the encrypted result of a recent refresh-token
// rotation. Redis never holds tokens or session identity in plaintext.
type userSessionRefreshReplay struct {
	// Key identifies the issuer and hashed refresh token being replayed.
	Key string `json:"key"`

	// Ciphertext holds the AES-GCM-encrypted replay payload.
	Ciphertext string `json:"ciphertext"`

	// ttl is how long the record is kept; zero means
	// refreshTokenReplayGracePeriod. Not persisted.
	ttl time.Duration
}

// refreshTokenReplayTTL keeps a successful rotation replayable until its
// successor access token expires, and never shorter than the grace period.
// The replay is still refused once the successor is rotated or revoked.
func refreshTokenReplayTTL(accessExpiresAt, now time.Time) time.Duration {
	return max(accessExpiresAt.Sub(now), refreshTokenReplayGracePeriod)
}

type userSessionRefreshReplayPayload struct {
	AccessExpiresAt time.Time `json:"access_expires_at"`
	// AudienceURN is the audience the access token was minted for: the
	// endpoint's issuer audience, or for a resource-bound session its resource.
	AudienceURN            string    `json:"audience_urn"`
	AuthorizationExpiresAt time.Time `json:"authorization_expires_at"`
	ClientID               uuid.UUID `json:"client_id"`
	EndpointIssuer         string    `json:"endpoint_issuer"`
	ErrorDescription       string    `json:"error_description"`
	FailureReason          string    `json:"failure_reason"`
	JTI                    string    `json:"jti"`
	ReplayKey              string    `json:"replay_key"`
	// Resource is the RFC 8707 resource a resource-bound session is bound to,
	// empty for an issuer-scoped one. A replay is served only where the
	// session's own resource is.
	Resource string              `json:"resource,omitempty"`
	Response tokenResponse       `json:"response"`
	Subject  *urn.SessionSubject `json:"subject,omitempty"`
}

type mintSessionParams struct {
	Audience               string
	AuthorizationExpiresAt *time.Time
	// SessionInactivityTimeoutSeconds is the inactivity timeout, in seconds, a
	// rotated session recorded, carried forward. NULL on a new authorization,
	// which takes the issuer's, and on a session that records none.
	SessionInactivityTimeoutSeconds pgtype.Int4
	AuthorizerUserID                pgtype.Text
	BaseURL                         string
	DelegatedGrants                 []byte
	DelegatedGrantsVersion          pgtype.Int4
	DesiredSessionDuration          *time.Duration
	Replayable                      bool
	Policy                          sessionIssuancePolicy
	// SignInID links the session to the sign-in that authorized it.
	SignInID uuid.NullUUID
	// CredentialID continues an existing credential, as refresh rotation does;
	// unset starts a new one.
	CredentialID  uuid.NullUUID
	Subject       urn.SessionSubject
	ToolSelection []byte
	// UpstreamClientPicks is the consent page's outbound client pick per MCP
	// server, recorded as a new credential's choices.
	UpstreamClientPicks map[uuid.UUID]uuid.UUID
	// AuthClientPicks is the typed auth client picked per MCP server, recorded
	// with the registration UpstreamClientPicks names for it.
	AuthClientPicks map[uuid.UUID]uuid.UUID
	// DeferredServerIDs are servers a headless issuance left for the person
	// to connect later: the new credential records no choice for them.
	DeferredServerIDs []uuid.UUID
	// Catalog supplies the exact auth-client bindings approved by browser consent.
	Catalog *connectionCatalog
}

type mintedSession struct {
	ID              uuid.UUID
	AccessExpiresAt time.Time
	// Audience is the audience the access token was minted for.
	Audience               string
	AuthorizationExpiresAt time.Time
	Body                   []byte
	EndpointIssuer         string
	JTI                    string
	Response               tokenResponse
	Subject                urn.SessionSubject
}

type sessionIssuancePolicy string

const (
	sessionIssuancePolicyIssuerScoped   sessionIssuancePolicy = "issuer_scoped"
	sessionIssuancePolicyResourceScoped sessionIssuancePolicy = "resource_scoped"
	// sessionIssuancePolicyResourceBound is a shared authorization server's
	// authorization-code session: refreshable like an issuer-scoped one, but
	// bound to the one MCP server its resource names, through both the access
	// token's audience and the session row, so a refresh mints for that server
	// again.
	sessionIssuancePolicyResourceBound sessionIssuancePolicy = "resource_bound"
)

const idJAGRefreshTokenHashPrefix = "id-jag:"

// tokenFormMaxBytes caps a token request's form body. Token requests carry a
// handful of fields, the largest an assertion of a few KiB; 16 KiB leaves room
// without letting one request hold a large buffer.
const tokenFormMaxBytes = 16 << 10 // 16 KiB

type mintUserSessionAccessTokenParams struct {
	AccessExpiresAt time.Time
	AudienceURN     string
	ClientID        string
	Issuer          string
	JTI             string
	Subject         urn.SessionSubject
}

var _ cache.CacheableObject[userSessionRefreshReplay] = (*userSessionRefreshReplay)(nil)

func (r userSessionRefreshReplay) CacheKey() string { return r.Key }

func (r userSessionRefreshReplay) TTL() time.Duration {
	if r.ttl > 0 {
		return r.ttl
	}
	return refreshTokenReplayGracePeriod
}

// HandleToken implements the OAuth 2.1 token endpoint (RFC 6749 §4.1.3 /
// §6). Mounted at `POST /mcp/{mcpSlug}/token` on the MCP host and, when one is
// configured, on the authentication host (AuthenticationHost). Loads the
// endpoint and hands the request to ServeToken.
func (s *Service) HandleToken(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	mcpSlug := chi.URLParam(r, "mcpSlug")
	if mcpSlug == "" {
		return oops.NewOAuthError(http.StatusBadRequest, oautherr.CodeInvalidRequest, "an mcp slug must be provided", nil)
	}
	logger := s.logger.With(attr.SlogToolsetMCPSlug(mcpSlug))
	endpoint, err := s.LoadResolvedMcpEndpointBySlug(ctx, logger, mcpSlug, mcproute.MCP)
	if err != nil {
		return tokenEndpointResolutionError(err)
	}
	return s.ServeToken(w, r, endpoint)
}

// tokenClientAuth is what a token grant requires of the calling client.
// serveTokenGrant dispatches only the declared values below, so a grant that
// omits its requirement, or names an unknown one, fails closed.
type tokenClientAuth string

const (
	// tokenClientAuthUndeclared declares nothing and is never dispatched.
	tokenClientAuthUndeclared tokenClientAuth = "undeclared"

	// tokenClientAuthRequired runs client resolution, CIMD admission, client
	// authentication and the Shadow AI block check before the grant handler.
	tokenClientAuthRequired tokenClientAuth = "required"

	// tokenClientAuthNone dispatches without resolving or authenticating a
	// client, for a caller that holds no client registration.
	tokenClientAuthNone tokenClientAuth = "none"
)

type tokenGrantAuthenticatedHandler func(
	ctx context.Context,
	w http.ResponseWriter,
	r *http.Request,
	endpoint *ResolvedMcpEndpoint,
	clientCatalog *aivendors.Snapshot,
	clientRow *usersessions_repo.UserSessionClient,
	baseURL string,
	presentedAuthMethod string,
	logger *slog.Logger,
) error

type tokenGrantClientlessHandler func(
	ctx context.Context,
	w http.ResponseWriter,
	r *http.Request,
	endpoint *ResolvedMcpEndpoint,
	creds presentedClientCredentials,
	baseURL string,
	logger *slog.Logger,
) error

// tokenGrant is one grant_type branch of the token endpoint.
type tokenGrant struct {
	// clientAuth states the branch's client-authentication requirement and
	// selects which handler runs.
	clientAuth tokenClientAuth

	// resolveMode is how the presented client_id is resolved when clientAuth
	// is tokenClientAuthRequired.
	resolveMode clientIDResolveMode

	// authenticated handles the grant once the client has authenticated. Set
	// only when clientAuth is tokenClientAuthRequired.
	authenticated tokenGrantAuthenticatedHandler

	// clientless handles the grant without a client. Set only when clientAuth
	// is tokenClientAuthNone.
	clientless tokenGrantClientlessHandler
}

// tokenGrantFor selects the branch for a token request, or reports false for
// a grant_type this endpoint does not support.
//
// The JWT bearer grant has two callers. One presenting any client
// authentication is an ID-JAG exchange and is always fully authenticated, so
// a client_id on that grant never yields a clientless session. One presenting
// none takes the clientless branch.
func (s *Service) tokenGrantFor(r *http.Request, grantType string, creds presentedClientCredentials) (tokenGrant, bool) {
	switch grantType {
	case "client_credentials":
		if s.assistantWorkloadTokens == nil {
			return tokenGrant{clientAuth: tokenClientAuthUndeclared, resolveMode: "", authenticated: nil, clientless: nil}, false
		}
		return tokenGrant{clientAuth: tokenClientAuthRequired, resolveMode: lookupClientOnly, authenticated: s.handleAssistantClientCredentialsGrant, clientless: nil}, true
	// Authorization-code and refresh grants continue an authorization that
	// already passed admission, so they resolve the client from the database
	// only.
	case oauthwire.GrantTypeAuthorizationCode:
		return tokenGrant{clientAuth: tokenClientAuthRequired, resolveMode: lookupClientOnly, authenticated: s.handleTokenAuthorizationCodeGrant, clientless: nil}, true
	case oauthwire.GrantTypeRefreshToken:
		return tokenGrant{clientAuth: tokenClientAuthRequired, resolveMode: lookupClientOnly, authenticated: s.handleTokenRefreshTokenGrant, clientless: nil}, true
	case oauthwire.GrantTypeJWTBearer:
		if !creds.clientless(r) {
			// An assertion grant starts a new authorization at the token
			// endpoint, so it applies current CIMD admission and resolves
			// current client metadata before authenticating the client.
			return tokenGrant{clientAuth: tokenClientAuthRequired, resolveMode: resolveClientCIMD, authenticated: s.handleTokenJWTBearerGrant, clientless: nil}, true
		}
		return tokenGrant{clientAuth: tokenClientAuthNone, resolveMode: "", authenticated: nil, clientless: s.handleWorkloadAssertionGrant}, true
	default:
		return tokenGrant{clientAuth: tokenClientAuthUndeclared, resolveMode: "", authenticated: nil, clientless: nil}, false
	}
}

// ServeToken is the post-resolution entry point for the OAuth 2.1
// token endpoint, called by HandleToken after slug resolution. Parses the form and
// dispatches on grant_type before any client authentication, so each grant
// branch applies its own client-authentication requirement.
func (s *Service) ServeToken(w http.ResponseWriter, r *http.Request, endpoint *ResolvedMcpEndpoint) error {
	ctx := r.Context()

	r.Body = http.MaxBytesReader(w, r.Body, tokenFormMaxBytes)
	if err := r.ParseForm(); err != nil {
		return writeTokenError(ctx, w, s.logger, http.StatusBadRequest, "invalid_request", "failed to parse form")
	}

	credentialError := oauthwire.ClientAuthenticationError(r)
	if credentialError == oautherr.CodeInvalidRequest {
		if grantType := r.PostForm.Get(oauthwire.ParamGrantType); grantType == oauthwire.GrantTypeJWTBearer {
			s.rejectTokenClient(ctx, endpoint.LogWith(s.logger), r, endpoint, grantType, "", "", credentialError, mcpmetrics.IDJAGRejectionClientInvalid)
		} else {
			logOAuthClientCredentialEvent(ctx, endpoint.LogWith(s.logger), r, "oauth token request rejected", "", "", grantType, credentialError)
		}
		return writeTokenError(ctx, w, s.logger, http.StatusBadRequest, credentialError, "invalid client authentication request")
	}

	logger := endpoint.LogWith(s.logger)

	grantType := r.PostForm.Get(oauthwire.ParamGrantType)
	if grantType == "" {
		return writeTokenError(ctx, w, logger, http.StatusBadRequest, oautherr.CodeInvalidRequest, "grant_type is required")
	}
	creds := extractClientCredentials(r)
	grant, ok := s.tokenGrantFor(r, grantType, creds)
	// A workload's assertion signs in a workload, which a gateway that serves
	// people only refuses.
	if ok && grant.clientless != nil && !endpoint.gatewayKind().admitsMachineCallers() {
		// The caller is not authenticated here, so the refusal is a metric and never a row.
		s.metrics.RecordConnectionRefusalWithoutRow(ctx, "token_"+servesPeopleOnlyReason)
		logOAuthClientCredentialEvent(ctx, logger, r, "oauth token request rejected", "", creds.method, grantType, oautherr.CodeUnsupportedGrantType)
		description := servesPeopleOnlyDescription
		if s.workloadGrant == nil {
			// No surface here serves the grant, so there is nowhere else to send it.
			description = servesPeopleOnly
		}
		return writeTokenError(ctx, w, logger, http.StatusBadRequest, oautherr.CodeUnsupportedGrantType, description)
	}
	if !ok {
		clientID, _ := resolvePresentedClientID(creds)
		logOAuthClientCredentialEvent(ctx, logger, r, "oauth token request rejected", clientID, creds.method, grantType, oautherr.CodeUnsupportedGrantType)
		return writeTokenError(ctx, w, logger, http.StatusBadRequest, oautherr.CodeUnsupportedGrantType, "unsupported grant_type")
	}
	if credentialError == oautherr.CodeInvalidClient {
		s.rejectTokenClient(ctx, logger, r, endpoint, grantType, "", "", credentialError, mcpmetrics.IDJAGRejectionClientInvalid)
		return writeInvalidClientError(ctx, w, r, logger, clientAuthFailureDescription)
	}
	return s.serveTokenGrant(ctx, w, r, endpoint, logger, grantType, creds, grant)
}

// serveTokenGrant applies grant's client-authentication requirement and runs
// its handler. A grant that does not declare a requirement, or lacks the
// handler its requirement calls for, is refused without running anything.
func (s *Service) serveTokenGrant(
	ctx context.Context,
	w http.ResponseWriter,
	r *http.Request,
	endpoint *ResolvedMcpEndpoint,
	logger *slog.Logger,
	grantType string,
	creds presentedClientCredentials,
	grant tokenGrant,
) error {
	// Origin of the endpoint's resource, from which the issuer (the AS
	// metadata issuer and the JWT `iss` claim) derives, so the two sides of
	// the contract stay aligned across custom domains. Computed before client
	// authentication because an assertion's aud is checked against URLs
	// derived from it.
	baseURL := s.resourceBaseURL(r, endpoint)

	// One snapshot drives admission and attribution for the whole exchange.
	clientCatalog := s.aiCatalog.SnapshotFor(ctx)

	var grantErr error
	clientID := creds.clientID
	switch {
	case grant.clientAuth == tokenClientAuthRequired && grant.authenticated != nil:
		clientRow, err := s.authenticateTokenClient(ctx, w, r, endpoint, clientCatalog, logger, grantType, creds, grant.resolveMode, baseURL)
		if clientRow == nil {
			return err
		}
		clientID = clientRow.ClientID
		grantErr = grant.authenticated(ctx, w, r, endpoint, clientCatalog, clientRow, baseURL, creds.method, logger)
	case grant.clientAuth == tokenClientAuthNone && grant.clientless != nil:
		grantErr = grant.clientless(ctx, w, r, endpoint, creds, baseURL, logger)
	default:
		err := fmt.Errorf("token grant %q has client authentication %q without a matching handler", grantType, grant.clientAuth)
		return oops.E(oops.CodeUnexpected, err, "dispatch token grant").LogError(ctx, logger)
	}
	if errors.Is(grantErr, errAuthorizationExpired) {
		logOAuthClientCredentialEvent(ctx, logger, r, "oauth token request rejected", clientID, creds.method, grantType, "authorization_expired")
		return writeTokenError(ctx, w, logger, http.StatusBadRequest, oautherr.CodeInvalidGrant, "user authorization has expired")
	}
	return grantErr
}

// refuseClientlessTokenGrant answers a JWT bearer request that presents no
// client authentication with the response a missing client_id produces.
func refuseClientlessTokenGrant(
	ctx context.Context,
	w http.ResponseWriter,
	r *http.Request,
	creds presentedClientCredentials,
	logger *slog.Logger,
) error {
	logOAuthClientCredentialEvent(ctx, logger, r, "oauth token client authentication rejected", creds.clientID, creds.method, r.PostForm.Get("grant_type"), "missing_client_id")
	return writeInvalidClientError(ctx, w, r, logger, "client_id is required")
}

// authenticateTokenClient resolves and authenticates the client a token
// request presents. It returns the authenticated client row, or nil once it
// has written the refusal, in which case the error is the result of writing
// it.
func (s *Service) authenticateTokenClient(
	ctx context.Context,
	w http.ResponseWriter,
	r *http.Request,
	endpoint *ResolvedMcpEndpoint,
	clientCatalog *aivendors.Snapshot,
	logger *slog.Logger,
	grantType string,
	creds presentedClientCredentials,
	resolveMode clientIDResolveMode,
	baseURL string,
) (*usersessions_repo.UserSessionClient, error) {
	presentedAuthMethod := creds.method
	clientID, reason := resolvePresentedClientID(creds)
	if reason != "" {
		s.rejectTokenClient(ctx, logger, r, endpoint, grantType, clientID, presentedAuthMethod, reason, mcpmetrics.IDJAGRejectionClientInvalid)
		return nil, writeInvalidClientError(ctx, w, r, logger, "client_id is required")
	}
	// Only a grant that resolves CIMD would fetch a client_id naming this
	// endpoint. Refused ahead of admission and the fetch, as at /authorize.
	if resolveMode == resolveClientCIMD {
		namesEndpoint, err := s.clientIDNamesEndpoint(endpoint, baseURL, clientID)
		if err != nil {
			return nil, oops.E(oops.CodeUnexpected, err, "check client_id against endpoint URLs").LogError(ctx, logger)
		}
		if namesEndpoint {
			s.rejectTokenClient(ctx, logger, r, endpoint, grantType, clientID, presentedAuthMethod, clientIDNamesEndpointReason, mcpmetrics.IDJAGRejectionClientInvalid)
			return nil, writeInvalidClientError(ctx, w, r, logger, clientIDNamesEndpointDescription)
		}
	}
	clientRow, err := s.resolveUserSessionClient(ctx, logger.With(attr.SlogOAuthClientID(truncateClientIDForLog(clientID))), endpoint, clientCatalog, clientID, resolveMode)
	if err != nil {
		if admissionErr, ok := errors.AsType[*admission.DenialError](err); ok {
			s.rejectTokenClient(ctx, logger, r, endpoint, grantType, clientID, presentedAuthMethod, "cimd_admission_denied", mcpmetrics.IDJAGRejectionClientNotAdmitted)
			return nil, writeInvalidClientError(ctx, w, r, logger, admissionErr.Description())
		}
		if _, ok := errors.AsType[*oauthwire.Error](err); ok {
			s.rejectTokenClient(ctx, logger, r, endpoint, grantType, clientID, presentedAuthMethod, "cimd_metadata_invalid", mcpmetrics.IDJAGRejectionClientInvalid)
			return nil, writeInvalidClientError(ctx, w, r, logger, clientAuthFailureDescription)
		}
		// Fetch failures and invalid documents share one response, as at
		// /authorize: the client is not authenticated yet, so a difference
		// here would tell an anonymous caller whether a host it chose is
		// reachable.
		if errors.Is(err, errCIMDFirstFetchLimited) {
			s.rejectTokenClient(ctx, logger, r, endpoint, grantType, clientID, presentedAuthMethod, cimdFirstFetchLimitedReason, mcpmetrics.IDJAGRejectionClientRateLimited)
			return nil, writeInvalidClientError(ctx, w, r, logger, clientAuthFailureDescription)
		}
		if errors.Is(err, errCIMDDocumentInvalid) {
			s.rejectTokenClient(ctx, logger, r, endpoint, grantType, clientID, presentedAuthMethod, "cimd_metadata_invalid", mcpmetrics.IDJAGRejectionClientInvalid)
			return nil, writeInvalidClientError(ctx, w, r, logger, clientAuthFailureDescription)
		}
		if errors.Is(err, errCIMDFetchFailed) {
			if grantType != oauthwire.GrantTypeJWTBearer {
				logger.InfoContext(ctx, "cimd document fetch failed", attr.SlogError(err))
			}
			s.failTokenClient(ctx, logger, r, endpoint, grantType, clientID, mcpmetrics.IDJAGRejectionClientMetadataUnavailable, err)
			return nil, writeInvalidClientError(ctx, w, r, logger, clientAuthFailureDescription)
		}
		if errors.Is(err, pgx.ErrNoRows) {
			s.rejectTokenClient(ctx, logger, r, endpoint, grantType, clientID, presentedAuthMethod, "unknown_client_id", mcpmetrics.IDJAGRejectionClientInvalid)
			return nil, writeInvalidClientError(ctx, w, r, logger, clientAuthFailureDescription)
		}
		return nil, oops.E(oops.CodeUnexpected, err, "lookup MCP sign-in client").LogError(ctx, logger)
	}
	// The `disabled` admission mode is an off switch, so it applies to the
	// token leg too: an operator who turns CIMD off for an issuer expects
	// outstanding refresh tokens to stop working, not just new authorize
	// flows. It is a whole-class deny needing no catalog or custom-URL
	// consultation, so it costs one in-memory comparison.
	//
	// `presets` deliberately does NOT enforce here. Preset membership is
	// implicit and Speakeasy-mutable — removing a catalog entry de-admits it on
	// every presets-mode issuer at deploy — so enforcing at /token would let
	// a one-line catalog edit terminate live sessions fleet-wide, surfacing
	// as a mid-session failure no client recovers from. Admission for
	// `presets` is a gate on STARTING a flow, never on continuing one.
	//
	// Note this stops the issuance of new tokens; access tokens already
	// minted stay valid until they expire (see AIS-406).
	if clientRow.ClientIDMetadataUri.Valid {
		mode, recognized := admission.ResolveMode(endpoint.CIMDAdmissionModeRaw.String, endpoint.CIMDAdmissionModeRaw.Valid)
		if !recognized {
			// Still fails closed below, but without this the rejection is
			// indistinguishable from an operator deliberately choosing
			// `disabled`, so a corrupt row would never be diagnosed from
			// the token leg.
			logger.ErrorContext(ctx, "unrecognized cimd admission mode stored on issuer, failing closed",
				attr.SlogCIMDAdmissionMode(endpoint.CIMDAdmissionModeRaw.String),
			)
		}
		if mode == admission.ModeDisabled {
			s.rejectTokenClient(ctx, logger, r, endpoint, grantType, clientID, presentedAuthMethod, "cimd_admission_disabled", mcpmetrics.IDJAGRejectionClientNotAdmitted)
			return nil, writeTokenPolicyError(ctx, w, logger, grantType, "this server does not accept client ID metadata documents")
		}
	}
	// Authentication is decided by the method the row persisted, not by
	// whether the row is CIMD-resolved or carries a secret, so one rule
	// serves every registration source. Shared with the revocation endpoint.
	urls, err := s.requestAuthorizationServerURLs(ctx, endpoint, baseURL)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "build authorization server URLs").LogError(ctx, logger)
	}
	reason, err = s.authenticateOAuthClient(ctx, logger, endpoint.UserSessionIssuerID, urls, clientAssertionAtToken, clientRow, creds)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "authenticate token client").LogError(ctx, logger)
	}
	if reason != "" {
		s.rejectTokenClient(ctx, logger, r, endpoint, grantType, clientID, presentedAuthMethod, reason, mcpmetrics.IDJAGRejectionClientInvalid)
		return nil, writeInvalidClientError(ctx, w, r, logger, clientAuthFailureDescription)
	}
	logOAuthClientCredentialEvent(ctx, logger, r, "oauth token client authenticated", clientID, presentedAuthMethod, grantType, "")

	// Shadow AI blocking DOES enforce here, unlike `presets` admission above,
	// and for the opposite reason: it is a decision an administrator of this
	// organization made about this tool, not implicit membership Speakeasy can
	// change under them. An admin who blocks a tool expects its outstanding
	// refresh tokens to stop working rather than to keep it connected until
	// they happen to expire.
	//
	// Access tokens already minted stay valid until they expire, same as the
	// disabled case (AIS-406).
	if err := s.checkAIToolGatewayBlock(ctx, logger, clientCatalog, endpoint.OrganizationID, clientID); err != nil {
		if blockedErr, ok := errors.AsType[*AIToolBlockedError](err); ok {
			s.rejectTokenClient(ctx, logger, r, endpoint, grantType, clientID, presentedAuthMethod, "ai_tool_blocked", mcpmetrics.IDJAGRejectionClientBlocked)
			// This refusal ends an authorization-code exchange before the grant
			// handler that records token-stage failures is reached, so the
			// failure is recorded here. Refresh grants stay excluded, as they
			// are from the handler's own failure accounting.
			if grantType == oauthwire.GrantTypeAuthorizationCode {
				s.metrics.RecordOAuthFlowFailed(ctx, oauthFlowFor(endpoint.UserSessionIssuerID.String(), endpoint.Slug, clientRow.ClientID), mcpmetrics.OAuthFlowStageToken)
			}
			return nil, writeTokenPolicyError(ctx, w, logger, grantType, blockedErr.Description())
		}
		if errors.Is(err, ErrAIToolBlockCheckUnavailable) {
			s.failTokenClient(ctx, logger, r, endpoint, grantType, clientID, mcpmetrics.IDJAGRejectionClientCheckUnavailable, err)
			return nil, writeTokenError(ctx, w, logger, http.StatusServiceUnavailable, "temporarily_unavailable", "cannot determine whether this client is permitted right now")
		}
		return nil, oops.E(oops.CodeUnexpected, err, "check ai tool gateway block").LogError(ctx, logger)
	}

	return clientRow, nil
}

// handleTokenJWTBearerGrant exchanges an authenticated ID-JAG for a
// resource-bound, access-only user session. The assertion is the entire grant:
// validation, subject resolution, replay reservation, and RBAC authorization
// all complete before a session is persisted.
func (s *Service) handleTokenJWTBearerGrant(
	ctx context.Context,
	w http.ResponseWriter,
	r *http.Request,
	endpoint *ResolvedMcpEndpoint,
	clientCatalog *aivendors.Snapshot,
	clientRow *usersessions_repo.UserSessionClient,
	baseURL string,
	presentedAuthMethod string,
	logger *slog.Logger,
) (retErr error) {
	exchange, logger := s.startIDJAGExchange(endpoint, logger)
	defer exchange.record(ctx)
	t := s.connections.Track(connectionScope(endpoint, mcpconnectionattempts.AppOf(clientCatalog, clientRow.ClientID, mcpconnectionattempts.ClientIDAdmitted)), mcpconnectionattempts.StepInboundToken,
		mcpconnectionattempts.FromRequest(r), mcpconnectionattempts.Grant(oauthwire.GrantTypeJWTBearer),
		mcpconnectionattempts.UserSessionClient(clientRow.ID), mcpconnectionattempts.UserSessionIssuer(endpoint.UserSessionIssuerID))
	defer t.Finish(ctx)
	// Only a CIMD client the issuer's admission gate let through may exchange
	// an ID-JAG. Each exchange starts a new authorization, so presets applies
	// here, unlike on refresh: retiring a catalog entry stops its exchanges on
	// every presets-mode issuer, while sessions already minted are unaffected.
	if !clientRow.ClientIDMetadataUri.Valid {
		logOAuthClientCredentialEvent(ctx, logger, r, "oauth ID-JAG token request rejected", clientRow.ClientID, presentedAuthMethod, oauthwire.GrantTypeJWTBearer, string(mcpmetrics.IDJAGRejectionClientNotCIMD), exchange.reject(mcpmetrics.IDJAGRejectionClientNotCIMD, nil)...)
		t.Refuse(ctx, mcpconnectionattempts.CodeClientNotCIMD)
		return writeTokenPolicyError(ctx, w, logger, oauthwire.GrantTypeJWTBearer, "this client is not allowed to use the ID-JAG grant")
	}
	req := usersessions.JWTBearerTokenRequestFromForm(r.PostForm)
	req.SetDefaults()
	if err := req.Validate(); err != nil {
		logOAuthClientCredentialEvent(ctx, logger, r, "oauth ID-JAG token request rejected", clientRow.ClientID, presentedAuthMethod, oauthwire.GrantTypeJWTBearer, "invalid_request", exchange.reject(mcpmetrics.IDJAGRejectionInvalidRequest, nil)...)
		s.refusedWithoutRow(ctx, t, "token_missing_assertion")
		return writeTokenOAuthError(ctx, w, logger, http.StatusBadRequest, err)
	}

	canonicalResource, err := endpoint.RootURL(baseURL)
	if err != nil {
		t.Refuse(ctx, mcpconnectionattempts.CodeInternalError)
		return oops.E(oops.CodeUnexpected, err, "build ID-JAG resource identifier").LogError(ctx, logger)
	}
	if err := oauthwire.ValidateResourceIndicators(req.Resources, canonicalResource); err != nil {
		logOAuthClientCredentialEvent(ctx, logger, r, "oauth ID-JAG token request rejected", clientRow.ClientID, presentedAuthMethod, oauthwire.GrantTypeJWTBearer, "resource_mismatch", exchange.reject(mcpmetrics.IDJAGRejectionResourceMismatch, nil)...)
		s.refusedWithoutRow(ctx, t, "token_resource_mismatch")
		return writeTokenOAuthError(ctx, w, logger, http.StatusBadRequest, err)
	}
	// The assertion is addressed to the issuer the authorization server
	// metadata announces, which differs from the resource once the
	// authorization server is shared or on the authentication host.
	assertionAudience, err := s.issuerURL(endpoint, baseURL)
	if err != nil {
		t.Refuse(ctx, mcpconnectionattempts.CodeInternalError)
		return oops.E(oops.CodeUnexpected, err, "build ID-JAG assertion audience").LogError(ctx, logger)
	}
	result, err := s.idJAGValidator.Validate(ctx, req.Assertion, idjag.Request{
		OrganizationID:      endpoint.OrganizationID,
		UserSessionIssuerID: endpoint.UserSessionIssuerID,
		Audience:            assertionAudience,
		Resource:            canonicalResource,
		ResourceIndicated:   len(req.Resources) > 0,
		ClientID:            clientRow.ClientID,
	})
	if err != nil {
		if code, detail, unrecorded := idJAGAssertionHappened(ctx, err); unrecorded != "" {
			s.refusedWithoutRow(ctx, t, unrecorded)
		} else {
			t.Refuse(ctx, code, detail)
		}
	}
	if idjag.ReasonOf(err) == idjag.ReasonResourceNotIndicated {
		logOAuthClientCredentialEvent(ctx, logger, r, "oauth ID-JAG token request rejected", clientRow.ClientID, presentedAuthMethod, oauthwire.GrantTypeJWTBearer, oautherr.CodeInvalidTarget, exchange.rejectAssertion(err)...)
		return writeTokenError(ctx, w, logger, http.StatusBadRequest, oautherr.CodeInvalidTarget, sharedResourceDescription(sharedResourceMissing))
	}
	if idjag.IsOutage(err) {
		// Not judged and unspent, so the same request can succeed later.
		logOAuthClientCredentialEvent(ctx, logger, r, "oauth ID-JAG token request deferred", clientRow.ClientID, presentedAuthMethod, oauthwire.GrantTypeJWTBearer, oautherr.CodeTemporarilyUnavailable, exchange.rejectAssertion(err)...)
		if idjag.ReasonOf(err) == idjag.ReasonKeyUnresolvable {
			// The customer's identity provider is down, so this doesn't alert on-call.
			w.Header().Set(constants.HeaderProxiedResponse, "1")
			return outageError(w, err, idJAGOutageLogMessage).LogWarn(ctx, logger)
		}
		return outageError(w, err, idJAGOutageLogMessage).LogError(ctx, logger)
	}
	if idjag.IsStoreFault(err) {
		logOAuthClientCredentialEvent(ctx, logger, r, "oauth ID-JAG token request failed", clientRow.ClientID, presentedAuthMethod, oauthwire.GrantTypeJWTBearer, oautherr.CodeServerError, exchange.rejectAssertion(err)...)
		return oops.E(oops.CodeUnexpected, err, "validate ID-JAG assertion").LogError(ctx, logger)
	}
	if err != nil {
		logOAuthClientCredentialEvent(ctx, logger, r, "oauth ID-JAG token request rejected", clientRow.ClientID, presentedAuthMethod, oauthwire.GrantTypeJWTBearer, "invalid_grant", exchange.rejectAssertion(err)...)
		return writeTokenError(ctx, w, logger, http.StatusBadRequest, "invalid_grant", "assertion is invalid")
	}
	// A failure here before commit delivers no token, so it gives the identifier back.
	committed := false
	defer func() {
		if committed || retErr == nil || !idJAGServerFault(retErr) {
			return
		}
		if rerr := s.idJAGValidator.Release(context.WithoutCancel(ctx), result); rerr != nil {
			logger.ErrorContext(ctx, "release ID-JAG assertion after failed exchange", attr.SlogError(rerr))
			s.metrics.RecordIDJAGReleaseFailed(ctx, endpoint.UserSessionIssuerID.String())
		}
	}()

	// The session does not exist yet, but authz treats an AuthContext without a
	// session as an internal call. A namespaced assertion JTI makes this context
	// session-like solely while loading and checking the resolved user's grants.
	t.With(mcpconnectionattempts.Subject(&result.Subject))
	noServers := false
	authorizationCtx, err := s.contextForSessionSubject(ctx, endpoint, result.Subject, "id-jag:"+result.Claims.JTI, clientRow.ClientID)
	if err == nil && endpoint.MetaMcpServerID.Valid {
		var members []metaMember
		authorizationCtx, members, _, err = s.resolveEndpointMemberSnapshot(authorizationCtx, logger, mandatorySurfaceTokenIssuance, endpoint)
		if err == nil && len(members) == 0 {
			noServers = true
			err = oops.E(oops.CodeForbidden, authz.ErrDenied, "subject cannot access any meta MCP members")
		}
	} else if err == nil {
		connect := authz.MCPServer(authz.MCPServerIDOf(endpoint.connectResourceID()), authz.ProjectIDOf(endpoint.ProjectID)).Connect()
		authorizationCtx, err = s.authz.PrepareContext(authorizationCtx)
		if err == nil {
			err = s.authz.Require(authorizationCtx, connect)
		}
		s.newMandatoryShadow(authorizationCtx, endpoint.OrganizationID).shadowRequire(authorizationCtx, mandatorySurfaceTokenIssuance, err, connect)
	}
	if err != nil {
		// A disabled organization's assertion is denied, not a server fault, so
		// it is not given back for a retry that cannot succeed.
		shareable, ok := errors.AsType[*oops.ShareableError](err)
		if errors.Is(err, errOrganizationDisabled) || (ok && (shareable.Code == oops.CodeForbidden || shareable.Code == oops.CodeUnauthorized)) {
			denied := mcpconnectionattempts.CodeNoServerAccess
			if noServers {
				denied = mcpconnectionattempts.CodeResourceNotAvailable
			}
			// The assertion is already spent; without a resource claim the request alone chose this server.
			if result.Claims.Resource == "" {
				logOAuthClientCredentialEvent(ctx, logger, r, "oauth ID-JAG token request rejected", clientRow.ClientID, presentedAuthMethod, oauthwire.GrantTypeJWTBearer, oautherr.CodeInvalidTarget, exchange.reject(mcpmetrics.IDJAGRejectionResourceNotAvailable, nil)...)
				t.Refuse(ctx, denied, mcpconnectionattempts.Detail(string(mcpmetrics.IDJAGRejectionResourceNotAvailable)))
				return writeTokenError(ctx, w, logger, http.StatusBadRequest, oautherr.CodeInvalidTarget, "resource is not available to this user")
			}
			logOAuthClientCredentialEvent(ctx, logger, r, "oauth ID-JAG token request rejected", clientRow.ClientID, presentedAuthMethod, oauthwire.GrantTypeJWTBearer, "subject_not_authorized", exchange.reject(mcpmetrics.IDJAGRejectionSubjectNotAuthorized, nil)...)
			t.Refuse(ctx, denied, mcpconnectionattempts.Detail(string(mcpmetrics.IDJAGRejectionSubjectNotAuthorized)))
			return writeTokenError(ctx, w, logger, http.StatusBadRequest, "invalid_grant", "assertion is invalid")
		}
		t.Refuse(ctx, mcpconnectionattempts.CodeInternalError)
		return oops.E(oops.CodeUnexpected, err, "authorize ID-JAG subject").LogError(ctx, logger)
	}

	// Inbound EMA establishes who the session is for, never which outbound
	// credential it uses: that is decided like any headless caller's.
	requested, err := parseRequestedAuthClients(r.PostForm[tokenParamUpstreamAuthClient])
	if err != nil {
		t.Refuse(ctx, mcpconnectionattempts.CodeInvalidRequest, mcpconnectionattempts.Detail(tokenParamUpstreamAuthClient))
		return err
	}
	upstreamPicks, authClientPicks, deferred, err := s.headlessAuthClientPicks(authorizationCtx, endpoint, result.Subject, headlessCaller{clientID: uuid.NullUUID{UUID: clientRow.ID, Valid: true}, workloadIssuerID: uuid.NullUUID{UUID: uuid.Nil, Valid: false}, workloadSubject: "", connectsLater: true, workloadServers: nil}, requested)
	if err != nil {
		if _, ok := errors.AsType[*oops.OAuthError](err); ok {
			err = withConnectPage(endpoint, canonicalResource, err)
			logOAuthClientCredentialEvent(ctx, logger, r, "oauth ID-JAG token request rejected", clientRow.ClientID, presentedAuthMethod, oauthwire.GrantTypeJWTBearer, "upstream_credential_choice", exchange.reject(mcpmetrics.IDJAGRejectionUpstreamCredentialChoice, err)...)
			code, detail := workloadGrantHappened(err)
			t.Refuse(ctx, code, detail)
			return err
		}
		t.Refuse(ctx, mcpconnectionattempts.CodeInternalError)
		return oops.E(oops.CodeUnexpected, err, "decide credentials").LogError(ctx, logger)
	}

	dbtx, err := s.db.Begin(ctx)
	if err != nil {
		t.Refuse(ctx, mcpconnectionattempts.CodeInternalError)
		return oops.E(oops.CodeUnexpected, err, "begin ID-JAG session transaction").LogError(ctx, logger)
	}
	defer o11y.NoLogDefer(func() error { return dbtx.Rollback(ctx) })

	minted, err := s.mintSession(authorizationCtx, endpoint, clientRow, usersessions_repo.New(dbtx), mintSessionParams{
		Audience:                        canonicalResource,
		AuthorizationExpiresAt:          nil,
		SessionInactivityTimeoutSeconds: pgtype.Int4{Int32: 0, Valid: false},
		AuthorizerUserID:                pgtype.Text{String: "", Valid: false},
		BaseURL:                         baseURL,
		DelegatedGrants:                 nil,
		DelegatedGrantsVersion:          pgtype.Int4{Int32: 0, Valid: false},
		DesiredSessionDuration:          nil,
		Replayable:                      false,
		Policy:                          sessionIssuancePolicyResourceScoped,
		SignInID:                        uuid.NullUUID{UUID: uuid.Nil, Valid: false},
		CredentialID:                    uuid.NullUUID{UUID: uuid.Nil, Valid: false},
		Subject:                         result.Subject,
		ToolSelection:                   nil,
		UpstreamClientPicks:             upstreamPicks,
		AuthClientPicks:                 authClientPicks,
		DeferredServerIDs:               deferred,
		Catalog:                         nil,
	}, logger)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			t.Refuse(ctx, mcpconnectionattempts.CodeConnectionChanged)
		} else {
			t.Refuse(ctx, mcpconnectionattempts.CodeInternalError)
		}
		return err
	}
	if err := dbtx.Commit(ctx); err != nil {
		t.Refuse(ctx, mcpconnectionattempts.CodeInternalError, mcpconnectionattempts.Detail("session_not_committed"))
		return oops.E(oops.CodeUnexpected, err, "commit ID-JAG session exchange").LogError(ctx, logger)
	}
	committed = true
	exchange.accept()
	logOAuthClientCredentialEvent(ctx, logger, r, "oauth ID-JAG token request completed", clientRow.ClientID, presentedAuthMethod, oauthwire.GrantTypeJWTBearer, "", exchange.acceptedAttrs()...)

	if err := writeTokenSuccess(ctx, w, logger, minted.Body); err != nil {
		t.Refuse(ctx, mcpconnectionattempts.CodeInternalError, mcpconnectionattempts.Detail("response_not_written"))
		return err
	}
	t.Succeed(ctx, mcpconnectionattempts.ResultSignedIn, mcpconnectionattempts.UserSession(minted.ID))
	s.recordCIMDCandidate(ctx, logger, endpoint, clientCatalog, clientRow)
	return nil
}

// handleTokenAuthorizationCodeGrant implements RFC 6749 §4.1.3. Reads the
// authorization code from the form, atomically consumes the
// UserSessionGrant from Redis (single-use), validates redirect_uri + the
// S256 PKCE verifier, then mints a new session via mintSession.
//
// No re-check of user_session_consents: possession of a valid grant IS
// proof of consent. The grant was minted by HandleConsent's POST after
// writing the consent row, and we atomically consumed it here.
func (s *Service) handleTokenAuthorizationCodeGrant(
	ctx context.Context,
	w http.ResponseWriter,
	r *http.Request,
	endpoint *ResolvedMcpEndpoint,
	clientCatalog *aivendors.Snapshot,
	clientRow *usersessions_repo.UserSessionClient,
	baseURL string,
	presentedAuthMethod string,
	logger *slog.Logger,
) error {
	// Flow-outcome dimensions. This is the authorization_code grant
	// — the terminal leg of a user-facing OAuth flow — so every rejection
	// below is a flow failure at the token stage, and the success path is the
	// single point that counts a completion. The refresh_token grant handler
	// deliberately records neither: refresh is not part of an initial flow.
	flow := oauthFlowFor(endpoint.UserSessionIssuerID.String(), endpoint.Slug, clientRow.ClientID)
	t := s.connections.Track(connectionScope(endpoint, mcpconnectionattempts.AppOf(clientCatalog, clientRow.ClientID, mcpconnectionattempts.ClientIDAdmitted)), mcpconnectionattempts.StepInboundToken,
		mcpconnectionattempts.FromRequest(r), mcpconnectionattempts.Grant(oauthwire.GrantTypeAuthorizationCode), mcpconnectionattempts.UserSessionClient(clientRow.ID))
	defer t.Finish(ctx)

	req := usersessions.AuthCodeTokenRequestFromForm(r.PostForm)
	req.SetDefaults()
	if err := req.Validate(); err != nil {
		logOAuthClientCredentialEvent(ctx, logger, r, "oauth authorization_code token request rejected", clientRow.ClientID, presentedAuthMethod, "authorization_code", "invalid_request")
		t.Refuse(ctx, mcpconnectionattempts.CodeInvalidRequest)
		s.metrics.RecordOAuthFlowFailed(ctx, flow, mcpmetrics.OAuthFlowStageToken)
		return writeTokenOAuthError(ctx, w, logger, http.StatusBadRequest, err)
	}

	// RFC 8707 §2, token leg. Built from the address this request arrived on,
	// so it matches the identifier the protected-resource metadata advertised
	// to the client that is now redeeming its code.
	canonicalResource, err := endpoint.RootURL(baseURL)
	if err != nil {
		t.Refuse(ctx, mcpconnectionattempts.CodeInternalError)
		return oops.E(oops.CodeUnexpected, err, "build token resource identifier").LogError(ctx, logger)
	}
	if err := oauthwire.ValidateResourceIndicators(req.Resources, canonicalResource); err != nil {
		logOAuthClientCredentialEvent(ctx, logger, r, "oauth authorization_code token request rejected", clientRow.ClientID, presentedAuthMethod, "authorization_code", "resource_mismatch")
		t.Refuse(ctx, mcpconnectionattempts.CodeResourceMismatch)
		s.recordSharedTokenResourceMismatch(ctx, logger, endpoint, req.Resources)
		s.metrics.RecordOAuthFlowFailed(ctx, flow, mcpmetrics.OAuthFlowStageToken)
		return writeTokenOAuthError(ctx, w, logger, http.StatusBadRequest, err)
	}

	// Inspect the endpoint binding before consuming the code so presenting it on
	// another endpoint cannot burn the legitimate client's grant. Once that
	// authority matches, GETDEL atomically elects one redemption winner; client,
	// redirect, and PKCE misuse intentionally burn the single-use code.
	// Separate agent keys keep older binaries from redeeming agent codes as human grants.
	grantKey := userSessionGrantCacheKey(endpoint.UserSessionIssuerID, req.Code, strings.HasPrefix(req.Code, agentAuthorizationCodePrefix))
	grant, err := s.userSessionGrantCache.Get(ctx, grantKey)
	if err != nil {
		logOAuthClientCredentialEvent(ctx, logger, r, "oauth authorization_code token request rejected", clientRow.ClientID, presentedAuthMethod, "authorization_code", "code_not_found_or_expired")
		s.refusedWithoutRow(ctx, t, "token_code_not_found")
		// Deliberately NOT counted as a flow failure: a missing/expired code is
		// ambiguous. An expired code is closer to abandonment than an errant
		// config, and a replayed or retried code would double-count an outcome
		// already recorded on the first redemption. It falls into the
		// started-without-terminal gap instead, keeping `failed` to unambiguous
		// config/code/client errors.
		return writeTokenError(ctx, w, logger, http.StatusBadRequest, "invalid_grant", "code not found or expired")
	}

	// Grant in hand: stamp the flow id so the token leg shares the correlation
	// key minted at /authorize and carried through the grant.
	logger = logger.With(attr.SlogOAuthFlowID(grant.FlowID))

	// Until the client-mismatch check below, the presenting client is not
	// known to own this code, so a failure fails the flow of the client the
	// code was issued to. grantFlow differs from flow only in registration
	// kind: the issuer and slug stay the presenting endpoint's. Credential
	// logs still name the presenting client.
	grantFlow := oauthFlowFor(flow.IssuerID, flow.MCPSlug, grant.ClientID)

	// New grants are bound to the exact endpoint authority consented by the
	// subject. A nil snapshot denotes only a grant minted before this field
	// landed; the authorization-code TTL bounds that compatibility window.
	if grant.Endpoint != nil {
		if err := endpoint.ValidateGrant(ctx, *grant.Endpoint, grant.UserSessionIssuerID, baseURL); err != nil {
			logOAuthClientCredentialEvent(ctx, logger, r, "oauth authorization_code token request rejected", clientRow.ClientID, presentedAuthMethod, "authorization_code", "code_endpoint_mismatch")
			t.Refuse(ctx, mcpconnectionattempts.CodeResourceMismatch, mcpconnectionattempts.Detail("code_endpoint_mismatch"))
			s.metrics.RecordOAuthFlowFailed(ctx, grantFlow, mcpmetrics.OAuthFlowStageToken)
			return writeTokenError(ctx, w, logger, http.StatusBadRequest, "invalid_grant", "code not found or expired")
		}
		authorityStarted := time.Now()
		if err := endpoint.ValidateLiveChallenge(ctx, s.db, *grant.Endpoint); err != nil {
			s.recordPrivateOAuthAuthority(ctx, grant.Endpoint.Authority, authorityStarted, err)
			if errors.Is(err, networkingress.ErrAuthorityUnavailable) {
				s.metrics.RecordOAuthAuthorityUnavailable(ctx, flow.IssuerID, flow.MCPSlug, mcpmetrics.OAuthFlowStageToken)
				t.Attach(grant.Attempt)
				code, detail := remotesessions.AuthorityHappened(err)
				t.Refuse(ctx, code, detail)
				return oops.E(oops.CodeUnavailable, err, "private OAuth authority lookup is unavailable").LogError(ctx, logger)
			}
			code, detail := remotesessions.AuthorityHappened(err)
			t.Refuse(ctx, code, detail)
			s.metrics.RecordOAuthFlowFailed(ctx, grantFlow, mcpmetrics.OAuthFlowStageToken)
			return writeTokenError(ctx, w, logger, http.StatusBadRequest, "invalid_grant", "code not found or expired")
		}
		s.recordPrivateOAuthAuthority(ctx, grant.Endpoint.Authority, authorityStarted, nil)
	}

	errGrantChanged := errors.New("authorization grant changed before consumption")
	consumeGrant := func() error {
		consumed, err := s.userSessionGrantCache.GetAndDelete(ctx, grantKey)
		if err != nil {
			return fmt.Errorf("consume authorization code: %w", err)
		}
		if !reflect.DeepEqual(consumed, grant) {
			return errGrantChanged
		}
		return nil
	}
	// Invalid proofs and definitive admission failures still burn the code.
	// Only operational preflight failures leave it available for retry.
	// The code is good here, so a later refusal belongs to the sign-in it came from.
	t.Attach(grant.Attempt)
	t.With(mcpconnectionattempts.Subject(&grant.Subject))
	recordConsumeFailure := func(err error) {
		if errors.Is(err, redisCache.ErrCacheMiss) || errors.Is(err, errGrantChanged) {
			s.refusedWithoutRow(ctx, t, "token_code_lost_race")
		} else {
			t.Refuse(ctx, mcpconnectionattempts.CodeInternalError)
		}
	}
	rejectGrant := func(what mcpconnectionattempts.Code, description string, opts ...mcpconnectionattempts.Option) error {
		if err := consumeGrant(); err != nil {
			description = "code not found or expired"
			recordConsumeFailure(err)
		} else {
			t.Consumed()
			t.Refuse(ctx, what, opts...)
		}
		return writeTokenError(ctx, w, logger, http.StatusBadRequest, "invalid_grant", description)
	}

	// A public client identifier can outlive the registration that received consent.
	if grant.ClientID != clientRow.ClientID || grant.UserSessionClientID != clientRow.ID {
		logOAuthClientCredentialEvent(ctx, logger, r, "oauth authorization_code token request rejected", clientRow.ClientID, presentedAuthMethod, "authorization_code", "code_client_mismatch")
		s.metrics.RecordOAuthFlowFailed(ctx, grantFlow, mcpmetrics.OAuthFlowStageToken)
		return rejectGrant(mcpconnectionattempts.CodeClientAuthFailed, "code was issued to a different client", mcpconnectionattempts.Detail("code_client_mismatch"))
	}
	if grant.RedirectURI != req.RedirectURI {
		logOAuthClientCredentialEvent(ctx, logger, r, "oauth authorization_code token request rejected", clientRow.ClientID, presentedAuthMethod, "authorization_code", "redirect_uri_mismatch")
		s.metrics.RecordOAuthFlowFailed(ctx, flow, mcpmetrics.OAuthFlowStageToken)
		return rejectGrant(mcpconnectionattempts.CodeRedirectURIMismatch, "redirect_uri does not match the original request")
	}
	if clientRow.ClientID == dashboardInspectClientID && !slices.Contains(s.dashboardInspectRedirectURIs(), req.RedirectURI) {
		const reason = "redirect_uri_no_longer_registered"
		logOAuthClientCredentialEvent(ctx, logger, r, "oauth authorization_code token request rejected", clientRow.ClientID, presentedAuthMethod, "authorization_code", reason)
		s.metrics.RecordOAuthFlowFailed(ctx, flow, mcpmetrics.OAuthFlowStageToken)
		return rejectGrant(mcpconnectionattempts.CodeRedirectURIMismatch, "redirect_uri is no longer registered for this client", mcpconnectionattempts.Detail(reason))
	}
	if !verifyPKCES256(req.CodeVerifier, grant.CodeChallenge) {
		logOAuthClientCredentialEvent(ctx, logger, r, "oauth authorization_code token request rejected", clientRow.ClientID, presentedAuthMethod, "authorization_code", "pkce_mismatch")
		s.metrics.RecordOAuthFlowFailed(ctx, flow, mcpmetrics.OAuthFlowStageToken)
		return rejectGrant(mcpconnectionattempts.CodePKCEMismatch, "code_verifier does not match code_challenge")
	}

	// lockRedirectPolicy reads the issuer's redirect host policy as the first
	// statement of the issuance transaction and holds it through commit. It is
	// the last word for every earlier policy check: a code that reached a host
	// the issuer no longer allows cannot be redeemed. It reports whether it
	// wrote a refusal.
	lockRedirectPolicy := func(q *usersessions_repo.Queries) (bool, error) {
		if grant.RedirectURI == "" {
			return false, nil
		}
		hosts, err := q.LockUserSessionIssuerRedirectHostsForIssuance(ctx, usersessions_repo.LockUserSessionIssuerRedirectHostsForIssuanceParams{
			ID: endpoint.UserSessionIssuerID, ProjectID: endpoint.ProjectID, OrganizationID: endpoint.OrganizationID,
		})
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			t.Refuse(ctx, mcpconnectionattempts.CodeConnectionChanged)
			return true, oops.NewOAuthError(http.StatusBadRequest, oautherr.CodeInvalidGrant, "authorization issuer is no longer available", err)
		case err != nil:
			t.Refuse(ctx, mcpconnectionattempts.CodeInternalError)
			return true, oops.E(oops.CodeUnavailable, err, "read issuer redirect policy").LogError(ctx, logger)
		case !oauthwire.RedirectHostAllowed(hosts, grant.RedirectURI):
			logOAuthClientCredentialEvent(ctx, logger, r, "oauth authorization_code token request rejected", clientRow.ClientID, presentedAuthMethod, "authorization_code", "redirect_host_denied")
			s.metrics.RecordOAuthFlowFailed(ctx, flow, mcpmetrics.OAuthFlowStageToken)
			return true, rejectGrant(mcpconnectionattempts.CodeRedirectHostDenied, oauthwire.RedirectHostDeniedDescription)
		}
		return false, nil
	}

	if grant.AgentAuthorization == nil && grant.Subject.Kind == urn.SessionSubjectKindAgent {
		logOAuthClientCredentialEvent(ctx, logger, r, "oauth authorization_code token request rejected", clientRow.ClientID, presentedAuthMethod, "authorization_code", "agent_handoff_missing")
		s.metrics.RecordOAuthFlowFailed(ctx, flow, mcpmetrics.OAuthFlowStageToken)
		return rejectGrant(mcpconnectionattempts.CodeInternalError, "agent authorization handoff is missing", mcpconnectionattempts.Detail("agent_handoff_missing"))
	}
	subject := grant.Subject
	var admissionTx pgx.Tx
	admissionQueries := usersessions_repo.New(s.db)
	defer func() {
		if admissionTx != nil {
			_ = admissionTx.Rollback(ctx)
		}
	}()
	var authorizerUserID pgtype.Text
	var delegatedGrants []byte
	var delegatedGrantsVersion pgtype.Int4
	if agentAuthorization := grant.AgentAuthorization; agentAuthorization != nil {
		if !agentAuthorization.Target.matches(endpoint) {
			logOAuthClientCredentialEvent(ctx, logger, r, "oauth authorization_code token request rejected", clientRow.ClientID, presentedAuthMethod, "authorization_code", "agent_target_mismatch")
			s.metrics.RecordOAuthFlowFailed(ctx, flow, mcpmetrics.OAuthFlowStageToken)
			return rejectGrant(mcpconnectionattempts.CodeResourceMismatch, "authorization code is bound to a different MCP endpoint")
		}
		credential, cerr := newAgentSessionCredential(agentAuthorization.Target, agentAuthorization.AuthorizerUserID)
		if cerr != nil {
			s.metrics.RecordOAuthFlowFailed(ctx, flow, mcpmetrics.OAuthFlowStageToken)
			return rejectGrant(mcpconnectionattempts.CodeInternalError, "agent authorization is invalid", mcpconnectionattempts.Detail("agent_authorization_invalid"))
		}
		subject = urn.NewAgentSubject(agentAuthorization.AgentID)
		authorizationCtx, cerr := s.contextForSessionSubject(ctx, endpoint, subject, "", clientRow.ClientID)
		if cerr == nil {
			authorizationCtx, cerr = s.admitAgentSession(authorizationCtx, endpoint, subject, credential)
		}
		if cerr != nil {
			if credentialCheckFault(cerr) {
				t.Refuse(ctx, mcpconnectionattempts.CodeInternalError)
				return oops.E(oops.CodeUnexpected, cerr, "admit agent session").LogError(ctx, logger)
			}
			reason := agentAdmissionRejection(cerr)
			logOAuthClientCredentialEvent(ctx, logger, r, "oauth authorization_code token request rejected", clientRow.ClientID, presentedAuthMethod, "authorization_code", reason)
			s.metrics.RecordOAuthFlowFailed(ctx, flow, mcpmetrics.OAuthFlowStageToken)
			return rejectGrant(accessHappened(cerr), agentRefusalDescription(reason), mcpconnectionattempts.Detail(reason))
		}
		admissionTx, err = s.db.Begin(ctx)
		if err != nil {
			t.Refuse(ctx, mcpconnectionattempts.CodeInternalError)
			return oops.E(oops.CodeUnavailable, err, "begin session admission")
		}
		admissionQueries = usersessions_repo.New(admissionTx)
		if refused, err := lockRedirectPolicy(admissionQueries); refused {
			return err
		}
		// Issuer first, before any other row lock, so this transaction and an
		// issuer migration acquire locks in the same order.
		if _, err := admissionQueries.LockLiveUserSessionIssuerForChildWrite(ctx, usersessions_repo.LockLiveUserSessionIssuerForChildWriteParams{
			ID: endpoint.UserSessionIssuerID, ProjectID: endpoint.ProjectID, OrganizationID: endpoint.OrganizationID,
		}); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				t.Refuse(ctx, mcpconnectionattempts.CodeConnectionChanged)
				return oops.NewOAuthError(http.StatusBadRequest, oautherr.CodeInvalidGrant, "authorization issuer is no longer available", err)
			}
			t.Refuse(ctx, mcpconnectionattempts.CodeInternalError)
			return oops.E(oops.CodeUnavailable, err, "lock MCP sign-in for session admission")
		}
		if _, err := remotesessions_repo.New(admissionTx).LockPrincipalRemoteSessionBindings(ctx, remotesessions_repo.LockPrincipalRemoteSessionBindingsParams{
			ProjectID: endpoint.ProjectID, OrganizationID: endpoint.OrganizationID,
			PrincipalID: agentAuthorization.AgentID, UserSessionIssuerID: endpoint.UserSessionIssuerID,
		}); err != nil {
			t.Refuse(ctx, mcpconnectionattempts.CodeInternalError)
			return oops.E(oops.CodeUnavailable, err, "lock agent connections")
		}
		// Attachments may be revoked between consent and code exchange.
		// Recheck before persisting an agent session or issuing its tokens.
		if cerr := s.remoteChallengeMgr.CheckAccessTokens(authorizationCtx, remotesessions.RefreshIn(connectionScope(endpoint, mcpconnectionattempts.AppOf(clientCatalog, grant.ClientID, mcpconnectionattempts.ClientIDAdmitted))).InAttempt(grant.Attempt).FromRequest(r), endpoint.ProjectID, endpoint.OrganizationID, endpoint.UserSessionIssuerID, subject, endpoint.proxiedServerID()); cerr != nil {
			if errors.Is(cerr, remotesessions.ErrRemoteSessionUnavailable) {
				s.refuseRemoteSessionUnavailable(ctx, t, cerr)
				return remoteSessionUnavailableError(w, cerr).LogWarn(ctx, logger)
			}
			if !errors.Is(cerr, remotesessions.ErrNoValidToken) {
				t.Refuse(ctx, mcpconnectionattempts.CodeInternalError)
				return oops.E(oops.CodeUnavailable, cerr, "check agent connections").LogError(ctx, logger)
			}
			s.metrics.RecordOAuthFlowFailed(ctx, flow, mcpmetrics.OAuthFlowStageToken)
			// Redeeming this code again cannot succeed either way, so the grant
			// is spent; the description names who can repair the connection.
			if errors.Is(cerr, remotesessions.ErrRemoteSessionMisconfigured) {
				return rejectGrant(mcpconnectionattempts.CodeCredentialMisconfigured, remoteSessionMisconfiguredDescription)
			}
			return rejectGrant(mcpconnectionattempts.CodeInvalidRemoteSession, "required agent connections are no longer available")
		}
		ctx = authorizationCtx
		authorizerUserID = pgtype.Text{String: credential.AuthorizerUserID, Valid: true}
		delegatedGrants = credential.DelegatedGrants
		delegatedGrantsVersion = pgtype.Int4{Int32: credential.DelegatedGrantsVersion, Valid: true}
	}

	var desiredSessionDuration *time.Duration
	if grant.DesiredSessionDurationHours > 0 {
		d := time.Duration(grant.DesiredSessionDurationHours) * time.Hour
		desiredSessionDuration = &d
	}
	var toolSelection []byte
	toolPolicy := toolfilter.PolicyForSelection(grant.ToolSelection)
	catalogCode := strings.HasPrefix(req.Code, catalogAuthorizationCodePrefix)
	gatewayCode := catalogCode || strings.HasPrefix(req.Code, gatewayAuthorizationCodePrefix)
	if grant.GatewayPolicy != nil {
		if toolPolicy != nil || !gatewayCode || catalogCode != (grant.GatewayPolicy.Catalog != nil) {
			return rejectGrant(mcpconnectionattempts.CodeInternalError, "invalid gateway connection options; reauthorize", mcpconnectionattempts.Detail("gateway_options_invalid"))
		}
		toolPolicy = grant.GatewayPolicy
	} else if gatewayCode {
		return rejectGrant(mcpconnectionattempts.CodeInternalError, "missing gateway connection options; reauthorize", mcpconnectionattempts.Detail("gateway_options_missing"))
	}
	if toolPolicy != nil {
		// Codes are cached issuer-wide, so a sibling endpoint sharing the
		// issuer could otherwise redeem this code and mint a session whose
		// selection is bound to another endpoint's resource — rejected at use
		// time anyway, but failing the redemption is cheaper than a
		// 200-then-401 loop.
		if !endpointAcceptsToolSelectionResource(endpoint, toolPolicy.Resource) {
			logOAuthClientCredentialEvent(ctx, logger, r, "oauth authorization_code token request rejected", clientRow.ClientID, presentedAuthMethod, "authorization_code", "tool_selection_resource_mismatch")
			s.metrics.RecordOAuthFlowFailed(ctx, flow, mcpmetrics.OAuthFlowStageToken)
			return rejectGrant(mcpconnectionattempts.CodeResourceMismatch, "authorization code is bound to a different MCP endpoint")
		}
		encoded, merr := json.Marshal(toolPolicy)
		if merr != nil {
			s.metrics.RecordOAuthFlowFailed(ctx, flow, mcpmetrics.OAuthFlowStageToken)
			t.Refuse(ctx, mcpconnectionattempts.CodeInternalError)
			return oops.E(oops.CodeUnexpected, merr, "encode tool selection").LogError(ctx, logger)
		}
		toolSelection = encoded
	}

	var catalog *connectionCatalog
	if toolPolicy != nil && toolPolicy.Catalog != nil {
		catalog, err = s.loadConnectionCatalog(contextvalues.SetOAuthClientID(ctx, clientRow.ClientID), endpoint, subject, toolPolicy.Catalog, time.Now())
		if errors.Is(err, errConnectionCatalogExpired) {
			return rejectGrant(mcpconnectionattempts.CodeConnectionCatalogExpired, "approved tools expired; give consent again", mcpconnectionattempts.Detail("approved_tools_expired"))
		}
		if err != nil {
			t.Refuse(ctx, mcpconnectionattempts.CodeInternalError, mcpconnectionattempts.Detail("approved_tools_unavailable"))
			return oops.E(oops.CodeUnavailable, err, "could not load approved tools; try again later")
		}
	}

	policy, audience, err := s.authorizationCodeIssuancePolicy(endpoint)
	if err != nil {
		s.metrics.RecordOAuthFlowFailed(ctx, flow, mcpmetrics.OAuthFlowStageToken)
		t.Refuse(ctx, mcpconnectionattempts.CodeInternalError)
		return oops.E(oops.CodeUnexpected, err, "select session issuance policy").LogError(ctx, logger)
	}

	// The session row and its outbound client choices commit together, so a
	// failed choice write never leaves a live credential without them.
	if admissionTx == nil {
		admissionTx, err = s.db.Begin(ctx)
		if err != nil {
			t.Refuse(ctx, mcpconnectionattempts.CodeInternalError)
			return oops.E(oops.CodeUnavailable, err, "begin session issuance")
		}
		admissionQueries = usersessions_repo.New(admissionTx)
		if refused, err := lockRedirectPolicy(admissionQueries); refused {
			return err
		}
	}

	// Consume only after retryable preflight work. Exactly one exchange wins,
	// and the consumed value must be the immutable grant we just validated.
	if err := consumeGrant(); err != nil {
		recordConsumeFailure(err)
		return writeTokenError(ctx, w, logger, http.StatusBadRequest, "invalid_grant", "code not found or expired")
	}
	t.Consumed()

	minted, err := s.mintSession(ctx, endpoint, clientRow, admissionQueries, mintSessionParams{
		Audience:                        audience,
		AuthorizationExpiresAt:          nil,
		SessionInactivityTimeoutSeconds: pgtype.Int4{Int32: 0, Valid: false},
		AuthorizerUserID:                authorizerUserID,
		BaseURL:                         baseURL,
		DelegatedGrants:                 delegatedGrants,
		DelegatedGrantsVersion:          delegatedGrantsVersion,
		DesiredSessionDuration:          desiredSessionDuration,
		Replayable:                      false,
		Policy:                          policy,
		SignInID:                        grantSignInID(grant),
		CredentialID:                    uuid.NullUUID{UUID: uuid.Nil, Valid: false},
		Subject:                         subject,
		ToolSelection:                   toolSelection,
		UpstreamClientPicks:             grant.UpstreamClientPicks,
		AuthClientPicks:                 grant.AuthClientPicks,
		DeferredServerIDs:               nil,
		Catalog:                         catalog,
	}, logger)
	if err != nil {
		// Almost all errors here occur before the 200 is written — issuer
		// lookup, session_duration validation, signing, or persisting the
		// user_sessions row — so no token reached the client and failed is
		// correct. The lone post-commit case is a failure writing the response
		// body after a 200 + persisted session (e.g. the client dropped the
		// connection): we still count failed, because the client received no
		// usable token, so the flow did not complete from its perspective.
		// Conservatively bucketing this rare case as failed (not completed)
		// keeps completed meaning "a token the client could actually use."
		s.metrics.RecordOAuthFlowFailed(ctx, flow, mcpmetrics.OAuthFlowStageToken)
		if errors.Is(err, errSignInRevoked) {
			t.Refuse(ctx, mcpconnectionattempts.CodeSignInRevoked)
			return writeTokenError(ctx, w, logger, http.StatusBadRequest, oautherr.CodeInvalidGrant, "the sign-in that authorized this grant was revoked; sign in again")
		}
		if errors.Is(err, pgx.ErrNoRows) {
			t.Refuse(ctx, mcpconnectionattempts.CodeConnectionChanged)
		} else {
			t.Refuse(ctx, mcpconnectionattempts.CodeInternalError)
		}
		return err
	}
	if err := admissionTx.Commit(ctx); err != nil {
		t.Refuse(ctx, mcpconnectionattempts.CodeInternalError, mcpconnectionattempts.Detail("session_not_committed"))
		return oops.E(oops.CodeUnavailable, err, "commit session issuance")
	}
	if err := writeTokenSuccess(ctx, w, logger, minted.Body); err != nil {
		t.Refuse(ctx, mcpconnectionattempts.CodeInternalError, mcpconnectionattempts.Detail("response_not_written"))
		s.metrics.RecordOAuthFlowFailed(ctx, flow, mcpmetrics.OAuthFlowStageToken)
		return err
	}

	t.Succeed(ctx, mcpconnectionattempts.ResultCodeIssued)
	s.metrics.RecordOAuthFlowCompleted(ctx, flow)
	logger.InfoContext(ctx, "oauth flow completed")
	s.recordCIMDCandidate(ctx, logger, endpoint, clientCatalog, clientRow)
	return nil
}

// handleTokenRefreshTokenGrant implements RFC 6749 §6 (and OAuth 2.1's
// refresh-token rotation guidance). Hashes the supplied refresh token,
// elects one rotation winner, atomically replaces the matching user_sessions
// row with a successor, then pushes the old access token's JTI into the
// revocation cache. Later presentations of the old refresh token receive the
// winner's response until the successor's access token expires, unless the
// successor has since been rotated or revoked. A replay
// through another endpoint surface re-signs only the access token for that
// surface; the refresh grant remains single-use in persistent storage.
//
// Client binding: the soft-deleted row's user_session_client_id MUST match
// the authenticated client. This blocks Client B from refreshing tokens
// issued to Client A even if B somehow obtains the opaque refresh token.
func (s *Service) handleTokenRefreshTokenGrant(
	ctx context.Context,
	w http.ResponseWriter,
	r *http.Request,
	endpoint *ResolvedMcpEndpoint,
	clientCatalog *aivendors.Snapshot,
	clientRow *usersessions_repo.UserSessionClient,
	baseURL string,
	presentedAuthMethod string,
	logger *slog.Logger,
) error {
	req := usersessions.RefreshTokenRequestFromForm(r.PostForm)
	req.SetDefaults()
	tracker := s.connections.Track(connectionScope(endpoint, mcpconnectionattempts.AppOf(clientCatalog, clientRow.ClientID, mcpconnectionattempts.ClientIDAdmitted)), mcpconnectionattempts.StepInboundToken,
		mcpconnectionattempts.Grant(oauthwire.GrantTypeRefreshToken), mcpconnectionattempts.UserSessionClient(clientRow.ID), mcpconnectionattempts.UserSessionIssuer(endpoint.UserSessionIssuerID))
	defer tracker.Finish(ctx)

	if err := req.Validate(); err != nil {
		logOAuthClientCredentialEvent(ctx, logger, r, "oauth refresh_token request rejected", clientRow.ClientID, presentedAuthMethod, "refresh_token", "invalid_request")
		writeErr := writeTokenOAuthError(ctx, w, logger, http.StatusBadRequest, err)
		return refuseInboundRefresh(ctx, tracker, r, writeErr, "invalid_request", "", nil)
	}

	// RFC 8707 §2 applies to the refresh leg too: MCP 2026-07-28 has clients
	// send `resource` on every token request, so a rotation naming another
	// server is the same misconfiguration as it is on the authorization_code
	// grant. No flow-failure metric here — a refresh is not part of an initial
	// flow, and the completion ratio counts only those.
	canonicalResource, err := endpoint.RootURL(baseURL)
	if err != nil {
		return oops.E(oops.CodeUnexpected, err, "build token resource identifier").LogError(ctx, logger)
	}
	if err := oauthwire.ValidateResourceIndicators(req.Resources, canonicalResource); err != nil {
		logOAuthClientCredentialEvent(ctx, logger, r, "oauth refresh_token request rejected", clientRow.ClientID, presentedAuthMethod, "refresh_token", "resource_mismatch")
		s.recordSharedTokenResourceMismatch(ctx, logger, endpoint, req.Resources)
		writeErr := writeTokenOAuthError(ctx, w, logger, http.StatusBadRequest, err)
		return refuseInboundRefresh(ctx, tracker, r, writeErr, "resource_mismatch", "", nil)
	}

	refreshTokenHash := sha256Hex(req.RefreshToken)
	replayKey := refreshTokenReplayKey(endpoint.UserSessionIssuerID, refreshTokenHash)
	lockKey := "lock:" + replayKey
	lockOwner, err := generateOpaqueToken()
	if err != nil {
		return oops.E(oops.CodeUnexpected, err, "generate refresh replay lock owner").LogError(ctx, logger)
	}
	timeout := time.NewTimer(refreshTokenReplayWait)
	defer timeout.Stop()
	pollWait := refreshTokenReplayInitialPollWait
	poll := time.NewTimer(pollWait)
	defer poll.Stop()
	waitForWinner := false

	for {
		// A completed outcome is authoritative and avoids renewing a coordination
		// lock after the original winner has already published.
		if replay, replayErr := s.userSessionRefreshReplayCache.Get(ctx, replayKey); replayErr == nil {
			return s.writeRefreshTokenReplay(ctx, tracker, w, r, endpoint, clientRow, baseURL, presentedAuthMethod, replayKey, refreshTokenHash, replay, logger)
		}

		rotationWinner := !waitForWinner
		ownsLock := false
		if !waitForWinner && s.userSessionRefreshReplayCoordination != nil {
			var coordinationErr error
			if leases, ok := s.userSessionRefreshReplayCoordination.(cache.LeaseCache); ok {
				rotationWinner, coordinationErr = leases.AcquireLease(ctx, lockKey, lockOwner, refreshTokenReplayGracePeriod)
			} else {
				coordinationErr = errors.New("refresh replay cache does not support ownership-aware leases")
			}
			if coordinationErr != nil {
				// The database claim remains authoritative when Redis is
				// unavailable; only the compatibility grace period is lost.
				rotationWinner = true
				logger.WarnContext(ctx, "failed to coordinate refresh token replay grace period", attr.SlogError(coordinationErr))
			} else {
				ownsLock = rotationWinner
			}
		}
		if rotationWinner {
			releaseLease, rotationErr := s.rotateRefreshToken(
				ctx,
				tracker,
				w,
				r,
				endpoint,
				clientRow,
				baseURL,
				presentedAuthMethod,
				refreshTokenHash,
				replayKey,
				ownsLock,
				logger,
			)
			claimConflict := errors.Is(rotationErr, errRefreshTokenClaimConflict)
			if ownsLock && claimConflict {
				// Protect the unpublished winner from a third request claiming the
				// lease and caching invalid_grant. Release when this bounded replay
				// wait ends so a missing outcome does not hold retries for the TTL.
				defer s.releaseRefreshTokenReplayLock(ctx, lockKey, lockOwner, logger)
			} else if ownsLock && releaseLease {
				// Safe rollback paths and published outcomes release immediately.
				// Ambiguous commits and post-commit publication failures retain the
				// lease until its TTL so retries cannot misclassify a consumed token.
				s.releaseRefreshTokenReplayLock(ctx, lockKey, lockOwner, logger)
			}
			if !claimConflict {
				return rotationErr
			}
			// A serialization failure aborts the losing transaction. The winner
			// may have committed without publishing yet, so only poll for replay
			// with a fresh bounded wait rather than claiming again. Time spent
			// blocked in the database must not consume the publication budget.
			waitForWinner = true
			timeout.Reset(refreshTokenReplayWait)
		}

		replay, replayErr := s.userSessionRefreshReplayCache.Get(ctx, replayKey)
		if replayErr == nil {
			return s.writeRefreshTokenReplay(ctx, tracker, w, r, endpoint, clientRow, baseURL, presentedAuthMethod, replayKey, refreshTokenHash, replay, logger)
		}
		if !errors.Is(replayErr, redisCache.ErrCacheMiss) {
			logger.WarnContext(ctx, "failed to read refresh token replay response", attr.SlogError(replayErr))
			logOAuthClientCredentialEvent(ctx, logger, r, "oauth refresh_token replay unavailable", clientRow.ClientID, presentedAuthMethod, "refresh_token", "refresh_token_replay_cache_error")
			tracker.Continue()
			return writeTokenError(ctx, w, logger, http.StatusServiceUnavailable, "temporarily_unavailable", "refresh token rotation is still in progress")
		}

		select {
		case <-ctx.Done():
			logOAuthClientCredentialEvent(ctx, logger, r, "oauth refresh_token replay interrupted", clientRow.ClientID, presentedAuthMethod, "refresh_token", "refresh_token_replay_context_cancelled")
			if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				tracker.Continue()
				return writeTokenError(ctx, w, logger, http.StatusServiceUnavailable, "temporarily_unavailable", "refresh token rotation is still in progress")
			}
			tracker.Continue()
			return oops.E(oops.CodeCanceled, ctx.Err(), "wait for refresh token rotation")
		case <-timeout.C:
			if replay, finalErr := s.userSessionRefreshReplayCache.Get(ctx, replayKey); finalErr == nil {
				return s.writeRefreshTokenReplay(ctx, tracker, w, r, endpoint, clientRow, baseURL, presentedAuthMethod, replayKey, refreshTokenHash, replay, logger)
			} else if !errors.Is(finalErr, redisCache.ErrCacheMiss) {
				logger.WarnContext(ctx, "failed final refresh token replay lookup", attr.SlogError(finalErr))
			}
			logOAuthClientCredentialEvent(ctx, logger, r, "oauth refresh_token replay unavailable", clientRow.ClientID, presentedAuthMethod, "refresh_token", "refresh_token_replay_wait_timeout")
			tracker.Continue()
			return writeTokenError(ctx, w, logger, http.StatusServiceUnavailable, "temporarily_unavailable", "refresh token rotation is still in progress")
		case <-poll.C:
			pollWait = min(pollWait*2, refreshTokenReplayMaxPollWait)
			poll.Reset(pollWait)
		}
	}
}

func (s *Service) rotateRefreshToken(
	ctx context.Context,
	tracker *mcpconnectionattempts.Tracker,
	w http.ResponseWriter,
	r *http.Request,
	endpoint *ResolvedMcpEndpoint,
	clientRow *usersessions_repo.UserSessionClient,
	baseURL string,
	presentedAuthMethod string,
	refreshTokenHash string,
	replayKey string,
	canPublishFailure bool,
	logger *slog.Logger,
) (releaseLease bool, err error) {
	// Resolve rollout and request context before claiming a transaction
	// connection. Live parent and policy admission runs later on the rotation
	// transaction itself, immediately before minting the successor.
	var admittedAgentSessionID uuid.UUID
	admittedAgentContext := ctx
	refreshSession, lookupErr := usersessions_repo.New(s.db).GetUserSessionByRefreshTokenHash(ctx, usersessions_repo.GetUserSessionByRefreshTokenHashParams{
		UserSessionIssuerID: endpoint.UserSessionIssuerID,
		RefreshTokenHash:    refreshTokenHash,
	})
	if lookupErr != nil && !errors.Is(lookupErr, pgx.ErrNoRows) {
		return true, oops.E(oops.CodeUnexpected, lookupErr, "load refresh token session").LogError(ctx, logger)
	}
	if lookupErr == nil && refreshSession.SubjectUrn.Kind == urn.SessionSubjectKindAgent &&
		refreshSession.UserSessionClientID.Valid && refreshSession.UserSessionClientID.UUID == clientRow.ID &&
		refreshSession.RefreshExpiresAt.Valid && refreshSession.RefreshExpiresAt.Time.After(time.Now()) {
		selection, selectionErr := toolfilter.ParseSessionPolicy(refreshSession.ToolSelection)
		selectionMatches := selectionErr == nil && (selection == nil || endpointAcceptsToolSelectionResource(endpoint, selection.Resource))
		if selectionMatches {
			credential, admissionErr := loadAgentSessionCredential(
				endpoint, refreshSession.SubjectUrn, refreshSession.SubjectUrn, refreshSession.OrganizationID,
				refreshSession.AuthorizerUserID, refreshSession.DelegatedGrants, refreshSession.DelegatedGrantsVersion,
			)
			if admissionErr == nil {
				admittedAgentContext, admissionErr = s.contextForSessionSubject(ctx, endpoint, refreshSession.SubjectUrn, "", clientRow.ClientID)
			}
			if admissionErr == nil {
				admittedAgentContext, admissionErr = s.prepareAgentSessionContext(admittedAgentContext, endpoint, refreshSession.SubjectUrn, credential)
			}
			if admissionErr != nil {
				var rolloutErr *oops.ShareableError
				if errors.As(admissionErr, &rolloutErr) && rolloutErr.Code == oops.CodeNotFound {
					tracker.Continue()
					return true, admissionErr
				}
				reason := agentAdmissionRejection(admissionErr)
				if credentialCheckFault(admissionErr) || reason == "agent_admission_unavailable" {
					return true, oops.E(oops.CodeUnexpected, admissionErr, "admit agent session").LogError(ctx, logger)
				}
				logOAuthClientCredentialEvent(ctx, logger, r, "oauth refresh_token request rejected", clientRow.ClientID, presentedAuthMethod, "refresh_token", reason)
				writeErr := writeTokenError(ctx, w, logger, http.StatusBadRequest, "invalid_grant", agentRefusalDescription(reason))
				return true, refuseInboundRefresh(ctx, tracker, r, writeErr, reason, "", &refreshSession.SubjectUrn)
			}
			admittedAgentSessionID = refreshSession.ID
		}
	}
	// A user staff blocked from the platform cannot mint new MCP access tokens,
	// and neither can an agent they authorized. Checked only for the client the
	// token was issued to, so a leaked token reveals nothing to another client.
	if lookupErr == nil && refreshSession.UserSessionClientID.Valid && refreshSession.UserSessionClientID.UUID == clientRow.ID {
		blockedUserID := refreshSession.AuthorizerUserID.String
		if refreshSession.SubjectUrn.Kind == urn.SessionSubjectKindUser {
			blockedUserID = refreshSession.SubjectUrn.ID
		}
		blocked, blockErr := s.sessions.IsUserBlocked(ctx, blockedUserID)
		if blockErr != nil {
			return true, oops.E(oops.CodeUnexpected, blockErr, "check refresh token user").LogError(ctx, logger)
		}
		if blocked {
			userblock.LogRefusal(ctx, logger, "mcp_refresh_token", blockedUserID)
			logOAuthClientCredentialEvent(ctx, logger, r, "oauth refresh_token request rejected", clientRow.ClientID, presentedAuthMethod, "refresh_token", refreshUserDisabled)
			writeErr := writeTokenError(ctx, w, logger, http.StatusBadRequest, oautherr.CodeInvalidGrant, "refresh_token is unknown or already used")
			return true, refuseInboundRefresh(ctx, tracker, r, writeErr, refreshUserDisabled, "", &refreshSession.SubjectUrn)
		}
	}
	upstreamCheck := upstreamRefreshServed
	if lookupErr == nil &&
		refreshSession.UserSessionClientID.Valid && refreshSession.UserSessionClientID.UUID == clientRow.ID &&
		refreshSession.RefreshExpiresAt.Valid && refreshSession.RefreshExpiresAt.Time.After(time.Now()) {
		verdict := s.refreshNeedsUpstreamReconnect(ctx, logger, endpoint, refreshSession.SubjectUrn, refreshSession.Jti)
		upstreamCheck = verdict.check
		if verdict.reconnect() {
			logOAuthClientCredentialEvent(ctx, logger, r, "oauth refresh_token request rejected", clientRow.ClientID, presentedAuthMethod, "refresh_token", string(upstreamCheck), attr.SlogUserSessionSubjectKind(string(refreshSession.SubjectUrn.Kind)))
			writeErr := writeTokenError(ctx, w, logger, http.StatusBadRequest, oautherr.CodeInvalidGrant, remoteSessionReconnectDescription)
			return true, refuseInboundRefresh(ctx, tracker, r, writeErr, string(upstreamCheck), verdict.cause, &refreshSession.SubjectUrn, verdict.connection()...)
		}
	}

	dbtx, err := s.db.BeginTx(ctx, pgx.TxOptions{
		IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadWrite, DeferrableMode: pgx.NotDeferrable, BeginQuery: "", CommitQuery: "",
	})
	if err != nil {
		return true, oops.E(oops.CodeUnexpected, err, "begin refresh token rotation").LogError(ctx, logger)
	}
	defer o11y.NoLogDefer(func() error { return dbtx.Rollback(ctx) })

	txRepo := usersessions_repo.New(dbtx)
	// Issuer first, before the old session row, so rotation and an issuer
	// migration acquire locks in the same order. An issuer retired since the
	// endpoint resolved yields no rows here rather than a successor session
	// stranded on its tombstone. Under REPEATABLE READ a locking read that
	// waited on a commit reports a serialization failure instead of
	// re-evaluating, so a migration that landed during the wait surfaces as a
	// retryable outage: nothing was claimed, and the retry resolves the
	// endpoint against the surviving issuer.
	if _, err := txRepo.LockLiveUserSessionIssuerForChildWrite(ctx, usersessions_repo.LockLiveUserSessionIssuerForChildWriteParams{
		ID: endpoint.UserSessionIssuerID, ProjectID: endpoint.ProjectID, OrganizationID: endpoint.OrganizationID,
	}); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			writeErr := writeTokenError(ctx, w, logger, http.StatusBadRequest, oautherr.CodeInvalidGrant, "authorization issuer is no longer available")
			if lookupErr == nil && writeErr == nil {
				tracker.Refuse(ctx, mcpconnectionattempts.CodeRefreshTokenRevoked, mcpconnectionattempts.Detail("issuer_retired"), mcpconnectionattempts.Subject(&refreshSession.SubjectUrn), mcpconnectionattempts.FromRequest(r))
			} else {
				tracker.Continue()
			}
			return true, writeErr
		}
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == pgerrcode.SerializationFailure {
			logOAuthClientCredentialEvent(ctx, logger, r, "oauth refresh_token request deferred", clientRow.ClientID, presentedAuthMethod, "refresh_token", "issuer_changed_during_rotation")
			tracker.Continue()
			return true, writeTokenError(ctx, w, logger, http.StatusServiceUnavailable, "temporarily_unavailable", "the identity provider changed during rotation; retry")
		}
		return true, oops.E(oops.CodeUnexpected, err, "lock MCP sign-in for refresh token rotation").LogError(ctx, logger)
	}
	// Client revocation locks the registration before sweeping its sessions.
	// Take the same lock order before claiming the old refresh token.
	if _, err := txRepo.LockLiveUserSessionClientForChildWrite(ctx, usersessions_repo.LockLiveUserSessionClientForChildWriteParams{
		UserSessionClientID: clientRow.ID, UserSessionIssuerID: endpoint.UserSessionIssuerID,
		ProjectID: endpoint.ProjectID, OrganizationID: endpoint.OrganizationID,
	}); err != nil {
		var pgErr *pgconn.PgError
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			tracker.Refuse(ctx, mcpconnectionattempts.CodeRefreshTokenRevoked, mcpconnectionattempts.Detail("client_revoked"), mcpconnectionattempts.FromRequest(r))
			return true, writeTokenError(ctx, w, logger, http.StatusBadRequest, oautherr.CodeInvalidGrant, "client registration is no longer available")
		case errors.As(err, &pgErr) && pgErr.Code == pgerrcode.SerializationFailure:
			tracker.Continue()
			return true, writeTokenError(ctx, w, logger, http.StatusServiceUnavailable, "temporarily_unavailable", "client registration changed during rotation; retry")
		default:
			return true, oops.E(oops.CodeUnexpected, err, "lock client registration for refresh token rotation").LogError(ctx, logger)
		}
	}
	// Sign-in before session row, the order revocation locks in, so a
	// revocation either waits for this rotation and then soft-deletes the
	// successor, or commits first and this rotation refuses.
	// A link, once made, is always honoured whatever the flag says: the flag
	// gates making new links and the revocation actions, not their effect.
	if lookupErr == nil && refreshSession.SignInID.Valid {
		signIn, err := txRepo.LockSignInForGrant(ctx, usersessions_repo.LockSignInForGrantParams{
			ID: refreshSession.SignInID.UUID, OrganizationID: endpoint.OrganizationID,
		})
		var pgErr *pgconn.PgError
		switch {
		case errors.As(err, &pgErr) && pgErr.Code == pgerrcode.SerializationFailure:
			logOAuthClientCredentialEvent(ctx, logger, r, "oauth refresh_token request deferred", clientRow.ClientID, presentedAuthMethod, "refresh_token", "sign_in_changed_during_rotation")
			tracker.Continue()
			return true, writeTokenError(ctx, w, logger, http.StatusServiceUnavailable, "temporarily_unavailable", "the sign-in changed during rotation; retry")
		case err != nil && !errors.Is(err, pgx.ErrNoRows):
			return true, oops.E(oops.CodeUnexpected, err, "lock sign-in for refresh token rotation").LogError(ctx, logger)
		case err == nil && (signIn.Fenced || (signIn.RevokedAt.Valid && signIn.RevokeReason.String != string(signins.RevokeReasonSignOut))):
			logOAuthClientCredentialEvent(ctx, logger, r, "oauth refresh_token request rejected", clientRow.ClientID, presentedAuthMethod, "refresh_token", "sign_in_revoked")
			writeErr := writeTokenError(ctx, w, logger, http.StatusBadRequest, oautherr.CodeInvalidGrant, "the sign-in that authorized this grant was revoked; sign in again")
			return true, refuseInboundRefresh(ctx, tracker, r, writeErr, signInRevokedReason(signIn.RevokeReason), "", &refreshSession.SubjectUrn)
		}
	}
	oldSession, err := txRepo.RevokeUserSessionByRefreshTokenHash(ctx, usersessions_repo.RevokeUserSessionByRefreshTokenHashParams{
		UserSessionIssuerID: endpoint.UserSessionIssuerID,
		RefreshTokenHash:    refreshTokenHash,
	})
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == pgerrcode.SerializationFailure {
			// Release the aborted transaction's connection before replay can
			// perform live admission checks through the pool.
			if rollbackErr := dbtx.Rollback(ctx); rollbackErr != nil {
				return true, oops.E(oops.CodeUnexpected, rollbackErr, "rollback conflicted refresh token claim").LogError(ctx, logger)
			}
			return false, errRefreshTokenClaimConflict
		}
		if errors.Is(err, pgx.ErrNoRows) {
			// Replay performs live agent admission through the pool. Release the
			// losing claim's connection before either replay fallback can run.
			if rollbackErr := dbtx.Rollback(ctx); rollbackErr != nil {
				return true, oops.E(oops.CodeUnexpected, rollbackErr, "rollback lost refresh token claim").LogError(ctx, logger)
			}
			// Coordination can degrade independently of the response cache
			// during a Redis reconnect. Adopt a completed winner when possible.
			replay, replayErr := s.userSessionRefreshReplayCache.Get(ctx, replayKey)
			if replayErr == nil {
				return true, s.writeRefreshTokenReplay(ctx, tracker, w, r, endpoint, clientRow, baseURL, presentedAuthMethod, replayKey, refreshTokenHash, replay, logger)
			}
			if !errors.Is(replayErr, redisCache.ErrCacheMiss) {
				logger.WarnContext(ctx, "failed to read refresh token replay after database claim loss", attr.SlogError(replayErr))
				tracker.Continue()
				return true, writeTokenError(ctx, w, logger, http.StatusServiceUnavailable, "temporarily_unavailable", "refresh token rotation outcome is unavailable")
			}

			if !canPublishFailure {
				// Without an owned coordination lease, a missing active row is
				// indistinguishable from another winner's unpublished commit.
				tracker.Continue()
				return true, writeTokenError(ctx, w, logger, http.StatusServiceUnavailable, "temporarily_unavailable", "refresh token rotation outcome is unavailable")
			}

			failureReason, description := refreshTokenAlreadyUsed, refreshTokenAlreadyUsedDescription
			var failureSubject *urn.SessionSubject
			spent, spentErr := usersessions_repo.New(s.db).GetSpentUserSessionByRefreshTokenHash(ctx, usersessions_repo.GetSpentUserSessionByRefreshTokenHashParams{
				UserSessionIssuerID: endpoint.UserSessionIssuerID,
				UserSessionClientID: clientRow.ID,
				RefreshTokenHash:    refreshTokenHash,
			})
			switch {
			case spentErr == nil && spent.Expired:
				// The session was retired by reaching its length limit; that outlives the replay grace.
				failureReason, description = "refresh_token_expired", "refresh_token has expired"
				failureSubject = &spent.SubjectUrn
			case spentErr == nil:
				// Rotated or revoked: only the row names the owner.
				failureSubject = &spent.SubjectUrn
			case !errors.Is(spentErr, pgx.ErrNoRows):
				logger.WarnContext(ctx, "failed to load spent refresh token session", attr.SlogError(spentErr))
			}

			published := s.storeRefreshTokenReplayFailure(ctx, replayKey, clientRow.ID, failureSubject, failureReason, description, logger)
			if !published {
				if existing, existingErr := s.userSessionRefreshReplayCache.Get(ctx, replayKey); existingErr == nil {
					return true, s.writeRefreshTokenReplay(ctx, tracker, w, r, endpoint, clientRow, baseURL, presentedAuthMethod, replayKey, refreshTokenHash, existing, logger)
				}
			}
			logOAuthClientCredentialEvent(ctx, logger, r, "oauth refresh_token request rejected", clientRow.ClientID, presentedAuthMethod, "refresh_token", failureReason)
			writeErr := writeTokenError(ctx, w, logger, http.StatusBadRequest, "invalid_grant", description)
			return true, refuseInboundRefresh(ctx, tracker, r, writeErr, failureReason, "", failureSubject)
		}
		return true, oops.E(oops.CodeUnexpected, err, "revoke old refresh token").LogError(ctx, logger)
	}

	// A session is refreshed only by the authorization server that minted it:
	// a shared one's session at the resource it is bound to, a per-endpoint
	// one's (with no resource) on a per-endpoint route. A per-endpoint route
	// would otherwise mint an issuer-scoped token, usable on every server of
	// the issuer, from a token bound to one. Rolled back rather than burned, so
	// a client that sent its refresh token to the wrong place keeps it.
	sessionResource, err := s.sharedSessionResource(endpoint)
	if err != nil {
		return true, oops.E(oops.CodeUnexpected, err, "build session resource").LogError(ctx, logger)
	}
	if oldSession.Resource.String != sessionResource {
		logOAuthClientCredentialEvent(ctx, logger, r, "oauth refresh_token request rejected", clientRow.ClientID, presentedAuthMethod, "refresh_token", "refresh_token_resource_mismatch")
		writeErr := writeTokenError(ctx, w, logger, http.StatusBadRequest, oautherr.CodeInvalidGrant, "refresh_token was issued for a different resource")
		return true, refuseInboundRefresh(ctx, tracker, r, writeErr, "refresh_token_resource_mismatch", "", &oldSession.SubjectUrn)
	}

	// Client mismatches and expired grants are terminal. Commit their
	// revocation so a leaked or dead token cannot be retried by another leader.
	if !oldSession.UserSessionClientID.Valid || oldSession.UserSessionClientID.UUID != clientRow.ID {
		if err := dbtx.Commit(ctx); err != nil {
			return false, oops.E(oops.CodeUnexpected, err, "commit mismatched refresh token revocation").LogError(ctx, logger)
		}
		postCommitCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if revokeErr := s.chatSessionsManager.RevokeToken(postCommitCtx, oldSession.Jti); revokeErr != nil {
			logger.WarnContext(postCommitCtx, "failed to revoke mismatched refresh token jti", attr.SlogError(revokeErr))
		}
		published := s.storeRefreshTokenReplayFailure(
			postCommitCtx,
			replayKey,
			clientRow.ID,
			&oldSession.SubjectUrn,
			"refresh_token_client_mismatch",
			"refresh_token was issued to a different client",
			logger,
		)
		logOAuthClientCredentialEvent(ctx, logger, r, "oauth refresh_token request rejected", clientRow.ClientID, presentedAuthMethod, "refresh_token", "refresh_token_client_mismatch")
		writeErr := writeTokenError(ctx, w, logger, http.StatusBadRequest, "invalid_grant", "refresh_token was issued to a different client")
		return published, refuseInboundRefresh(ctx, tracker, r, writeErr, "refresh_token_client_mismatch", "", &oldSession.SubjectUrn)
	}

	if !oldSession.RefreshExpiresAt.Valid || !oldSession.RefreshExpiresAt.Time.After(time.Now()) {
		expiredReason, expiredDescription := expiredRefreshRefusal(oldSession, time.Now())
		if err := dbtx.Commit(ctx); err != nil {
			return false, oops.E(oops.CodeUnexpected, err, "commit expired refresh token revocation").LogError(ctx, logger)
		}
		postCommitCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if revokeErr := s.chatSessionsManager.RevokeToken(postCommitCtx, oldSession.Jti); revokeErr != nil {
			logger.WarnContext(postCommitCtx, "failed to revoke expired refresh token jti", attr.SlogError(revokeErr))
		}
		published := s.storeRefreshTokenReplayFailure(
			postCommitCtx,
			replayKey,
			clientRow.ID,
			&oldSession.SubjectUrn,
			expiredReason,
			expiredDescription,
			logger,
		)
		logOAuthClientCredentialEvent(ctx, logger, r, "oauth refresh_token request rejected", clientRow.ClientID, presentedAuthMethod, "refresh_token", expiredReason)
		writeErr := writeTokenError(ctx, w, logger, http.StatusBadRequest, "invalid_grant", expiredDescription)
		return published, refuseInboundRefresh(ctx, tracker, r, writeErr, expiredReason, "", &oldSession.SubjectUrn)
	}

	// Session length is an absolute authorization lifetime. Rotation carries
	// that deadline forward verbatim; it never opens a fresh authorization
	// window merely because the client exchanged its refresh token. Only the
	// refresh deadline slides, within it, by the inactivity timeout.
	authorizationExpiresAt := sessionAbsoluteExpiresAt(oldSession)
	// Tool selection rides refresh slides verbatim; reject malformed or
	// cross-endpoint policies before consuming the refresh transaction.
	oldSelection, perr := toolfilter.ParseSessionPolicy(oldSession.ToolSelection)
	if perr != nil {
		logOAuthClientCredentialEvent(ctx, logger, r, "oauth refresh_token request rejected", clientRow.ClientID, presentedAuthMethod, "refresh_token", "tool_selection_malformed")
		writeErr := writeTokenError(ctx, w, logger, http.StatusBadRequest, "invalid_grant", "session tool selection is malformed; reauthorize")
		return true, refuseInboundRefresh(ctx, tracker, r, writeErr, "tool_selection_malformed", "", &oldSession.SubjectUrn)
	}
	if oldSelection != nil && !endpointAcceptsToolSelectionResource(endpoint, oldSelection.Resource) {
		logOAuthClientCredentialEvent(ctx, logger, r, "oauth refresh_token request rejected", clientRow.ClientID, presentedAuthMethod, "refresh_token", "tool_selection_resource_mismatch")
		writeErr := writeTokenError(ctx, w, logger, http.StatusBadRequest, "invalid_grant", "session tool selection is bound to a different MCP endpoint; reauthorize")
		return true, refuseInboundRefresh(ctx, tracker, r, writeErr, "tool_selection_resource_mismatch", "", &oldSession.SubjectUrn)
	}
	if oldSession.SubjectUrn.Kind == urn.SessionSubjectKindAgent {
		var admissionErr error
		if admittedAgentSessionID == uuid.Nil || admittedAgentSessionID != oldSession.ID {
			admissionErr = agentCredentialRejected()
		} else {
			admittedAgentContext, admissionErr = s.authz.AdmitPrincipalCredentialWithDBTX(admittedAgentContext, dbtx)
			if admissionErr == nil {
				admittedAgentContext, admissionErr = s.requireAgentSessionAuthorization(admittedAgentContext, endpoint)
			}
		}
		if admissionErr != nil {
			reason := agentAdmissionRejection(admissionErr)
			if credentialCheckFault(admissionErr) || reason == "agent_admission_unavailable" {
				return true, oops.E(oops.CodeUnexpected, admissionErr, "admit agent session").LogError(ctx, logger)
			}
			logOAuthClientCredentialEvent(ctx, logger, r, "oauth refresh_token request rejected", clientRow.ClientID, presentedAuthMethod, "refresh_token", reason)
			writeErr := writeTokenError(ctx, w, logger, http.StatusBadRequest, "invalid_grant", agentRefusalDescription(reason))
			return true, refuseInboundRefresh(ctx, tracker, r, writeErr, reason, "", &oldSession.SubjectUrn)
		}
		ctx = admittedAgentContext
	}

	policy, audience, err := s.authorizationCodeIssuancePolicy(endpoint)
	if err != nil {
		return true, oops.E(oops.CodeUnexpected, err, "select session issuance policy").LogError(ctx, logger)
	}
	minted, err := s.mintSession(ctx, endpoint, clientRow, txRepo, mintSessionParams{
		Audience:                        audience,
		AuthorizationExpiresAt:          &authorizationExpiresAt,
		SessionInactivityTimeoutSeconds: oldSession.SessionInactivityTimeoutSeconds,
		AuthorizerUserID:                oldSession.AuthorizerUserID,
		BaseURL:                         baseURL,
		DelegatedGrants:                 oldSession.DelegatedGrants,
		DelegatedGrantsVersion:          oldSession.DelegatedGrantsVersion,
		DesiredSessionDuration:          nil,
		Replayable:                      true,
		Policy:                          policy,
		SignInID:                        oldSession.SignInID,
		CredentialID:                    uuid.NullUUID{UUID: sessionCredentialID(oldSession), Valid: true},
		Subject:                         oldSession.SubjectUrn,
		ToolSelection:                   oldSession.ToolSelection,
		UpstreamClientPicks:             nil,
		AuthClientPicks:                 nil,
		DeferredServerIDs:               nil,
		Catalog:                         nil,
	}, logger)
	if err != nil {
		return true, err
	}
	if err := dbtx.Commit(ctx); err != nil {
		return false, oops.E(oops.CodeUnexpected, err, "commit refresh token rotation").LogError(ctx, logger)
	}

	// The database rotation is durable before either Redis side effect. Publish
	// with a bounded detached context so a client disconnect cannot strand the
	// committed successor before another request can recover it.
	postCommitCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	published := true
	if cacheErr := s.storeRefreshTokenReplay(postCommitCtx, replayKey, userSessionRefreshReplayPayload{
		AccessExpiresAt:        minted.AccessExpiresAt,
		AudienceURN:            minted.Audience,
		AuthorizationExpiresAt: minted.AuthorizationExpiresAt,
		ClientID:               clientRow.ID,
		EndpointIssuer:         minted.EndpointIssuer,
		ErrorDescription:       "",
		FailureReason:          "",
		JTI:                    minted.JTI,
		ReplayKey:              "",
		Resource:               sessionResource,
		Response:               minted.Response,
		Subject:                &minted.Subject,
	}); cacheErr != nil {
		published = false
		logger.WarnContext(postCommitCtx, "failed to cache refresh token replay response", attr.SlogError(cacheErr))
	}
	if revokeErr := s.chatSessionsManager.RevokeToken(postCommitCtx, oldSession.Jti); revokeErr != nil {
		logger.WarnContext(postCommitCtx, "failed to revoke old access token jti on refresh", attr.SlogError(revokeErr))
	}

	if err := writeTokenSuccess(ctx, w, logger, minted.Body); err != nil {
		tracker.Continue()
		return published, err
	}

	switch upstreamCheck {
	case upstreamRefreshUnverified:
		tracker.Refuse(ctx, mcpconnectionattempts.CodeRefreshedUnverified, mcpconnectionattempts.Subject(&minted.Subject), mcpconnectionattempts.FromRequest(r))
	case upstreamRefreshCheckFailed:
		tracker.Succeed(ctx, mcpconnectionattempts.ResultRefreshed, mcpconnectionattempts.Subject(&minted.Subject), mcpconnectionattempts.Detail(string(upstreamRefreshCheckFailed)), mcpconnectionattempts.FromRequest(r))
	case upstreamRefreshServed, upstreamRefreshReconnect, upstreamRefreshMisconfigured, upstreamRefreshEMARefused:
		tracker.Succeed(ctx, mcpconnectionattempts.ResultRefreshed, mcpconnectionattempts.Subject(&minted.Subject), mcpconnectionattempts.FromRequest(r))
	}
	return published, nil
}

// refreshNeedsUpstreamReconnect reports whether a session's refresh should be
// refused because a required upstream outbound session needs reconnecting. A new
// access token would only hit the same invalid_token from the MCP runtime,
// while invalid_grant sends the client through the consent page that
// reconnects the upstream. It fails open (meta MCP endpoints, check errors)
// because many clients treat any failed refresh as a sign-out.
//
// A direct proxied server is served through the credential's choice, so
// refresh judges that choice for every session the runtime holds to its
// choices: a missing or unusable one is refused, as the runtime would refuse
// it, and a no-auth one needs no upstream. For a person, a chosen client needs
// reconnecting only when its own stored grant does; sibling clients on the
// inbound session issuer never decide. Other endpoints keep the person's
// issuer-wide check.
//
// When identity chaining owns the upstream, refresh follows the runtime, which
// then serves the call from the chosen client's token or by chaining through
// that client's binding; the consent page likewise lets a chained card stand
// in for a connection. The reconnect stands only when chaining does not serve
// the upstream, stored state confirms the human must sign in again, or a
// provider just refused chaining for good, which only the consent page's
// separate sign-in works around. Anything chaining cannot confirm, a failed
// read included, fails open, because no reconnect would change it.
func (s *Service) refreshNeedsUpstreamReconnect(ctx context.Context, logger *slog.Logger, endpoint *ResolvedMcpEndpoint, subject urn.SessionSubject, jti string) upstreamRefreshVerdict {
	switch subject.Kind {
	case urn.SessionSubjectKindUser, urn.SessionSubjectKindAgent, urn.SessionSubjectKindWorkload, urn.SessionSubjectKindAnonymous:
	case urn.SessionSubjectKindAPIKey:
		return upstreamRefreshOf(false, "")
	default:
		return upstreamRefreshOf(false, "")
	}
	if endpoint.MetaMcpServerID.Valid {
		return upstreamRefreshOf(false, "")
	}
	if endpoint.ToolsetID.Valid && endpoint.McpServerID.Valid {
		registrationID, err := s.hostedRegistration(ctx, endpoint.OrganizationID, endpoint.ProjectID, endpoint.McpServerID.UUID)
		if errors.Is(err, remotesessions.ErrRemoteSessionMisconfigured) {
			return upstreamRefreshVerdict{check: upstreamRefreshMisconfigured, cause: "hosted_registration_misconfigured", client: uuid.Nil}
		}
		if err != nil {
			logger.WarnContext(ctx, "check hosted upstream assignment before refresh", attr.SlogError(err))
			return upstreamRefreshVerdict{check: upstreamRefreshCheckFailed, cause: "", client: uuid.Nil}
		}
		if registrationID == uuid.Nil || !subjectReauthorizesToReconnect(subject) {
			return upstreamRefreshOf(false, "")
		}
		reconnect, err := s.remoteChallengeMgr.HostedRegistrationNeedsReconnect(ctx, remotesessions.AuthClientTokenRequest{
			ProjectID: endpoint.ProjectID, OrganizationID: endpoint.OrganizationID, UserSessionIssuerID: endpoint.UserSessionIssuerID,
			Subject: subject, RegistrationID: registrationID, SkipUnusable: false, Attribution: remotesessions.RefreshAttribution{},
		})
		if err != nil {
			logger.WarnContext(ctx, "check hosted outbound grant before refresh", attr.SlogError(err))
			return upstreamRefreshVerdict{check: upstreamRefreshCheckFailed, cause: "", client: uuid.Nil}
		}
		return upstreamReconnectOf(reconnect, "hosted_registration_check")
	}
	// Where the auth client resolver serves the organization it decides the
	// refresh: a choice it cannot use sends the session to reconnect rather
	// than refreshing into the same rejection. Only a registration identity
	// chaining may still serve is left to the chaining decision below.
	resolverReconnect, chain, decided, err := s.refreshNeedsAuthClientReconnect(ctx, endpoint, subject, jti)
	if err != nil {
		logger.WarnContext(ctx, "resolve auth client before refresh", attr.SlogError(err))
		return upstreamRefreshVerdict{check: upstreamRefreshCheckFailed, cause: "", client: uuid.Nil}
	}
	if decided && !chain.clientID.Valid {
		return upstreamReconnectOf(resolverReconnect, "auth_client_unusable")
	}
	reauthorizes := subjectReauthorizesToReconnect(subject)
	routing := consentRouting{backend: consentBackendNone, upstream: endpoint.UpstreamResource, members: nil, hostedClients: nil}
	tunneled, proxied, err := s.consentDirectBackend(ctx, endpoint, routing)
	if err != nil {
		return upstreamRefreshVerdict{check: upstreamRefreshCheckFailed, cause: "", client: uuid.Nil}
	}
	if !proxied {
		if decided {
			// Chaining cannot serve it, so the reconnect stands.
			return upstreamReconnectOf(resolverReconnect, "auth_client_unusable")
		}
		if !reauthorizes {
			return upstreamRefreshOf(false, "")
		}
		reconnect, err := s.remoteChallengeMgr.RemoteSessionsNeedReconnect(ctx, endpoint.ProjectID, endpoint.OrganizationID, endpoint.UserSessionIssuerID, subject)
		if err != nil {
			logger.WarnContext(ctx, "check upstream outbound sessions before refresh", attr.SlogError(err))
			return upstreamRefreshVerdict{check: upstreamRefreshCheckFailed, cause: "", client: uuid.Nil}
		}
		return upstreamReconnectOf(reconnect, "grant_unusable")
	}

	// The resolver's registration already needs reconnecting.
	choice, reconnect, cause := chain, resolverReconnect, "auth_client_unusable"
	if !decided {
		choice, err = s.refreshUpstreamChoice(ctx, endpoint, jti)
		switch {
		case errors.Is(err, errUpstreamSelectionMissing):
			return upstreamRefreshOf(true, "selection_missing")
		case errors.Is(err, errUpstreamSelectionUnusable):
			return upstreamRefreshOf(true, "selection_unusable")
		case err != nil:
			logger.WarnContext(ctx, "load outbound client choice before refresh", attr.SlogError(err))
			return upstreamRefreshVerdict{check: upstreamRefreshCheckFailed, cause: "", client: uuid.Nil}
		case choice.noAuth(), !reauthorizes:
			return upstreamRefreshOf(false, "")
		}
		cause = "chosen_grant_unusable"
		reconnect, err = s.remoteChallengeMgr.ClientNeedsReconnect(ctx, endpoint.ProjectID, endpoint.OrganizationID, endpoint.UserSessionIssuerID, subject, choice.clientID.UUID)
		if err != nil {
			logger.WarnContext(ctx, "check chosen upstream outbound session before refresh", attr.SlogError(err))
			return upstreamRefreshVerdict{check: upstreamRefreshCheckFailed, cause: "", client: uuid.Nil}
		}
	}
	routing.backend = consentBackendRemote
	if tunneled {
		routing.backend = consentBackendTunneled
	}
	// Identity chaining vouches for a known user, which an anonymous subject is not.
	if !reconnect.Needed || s.identityChainer == nil || subject.Kind != urn.SessionSubjectKindUser || subject.ID == "" {
		return upstreamReconnectOf(reconnect, cause)
	}
	req, ok, err := s.directChainingRequest(ctx, endpoint, subject.ID, routing, choice)
	switch {
	case err != nil:
		return upstreamRefreshVerdict{check: upstreamRefreshCheckFailed, cause: "", client: uuid.Nil}
	case !ok:
		return upstreamReconnectOf(reconnect, cause)
	}
	req.UserSessionJTI = jti
	verdict := s.identityChainer.RefreshDecision(ctx, req)
	logger.InfoContext(ctx, "identity chaining decided the refresh upstream reconnect",
		attr.SlogOutcome(string(verdict.Decision)),
		attr.SlogReason(string(verdict.Reason)),
		attr.SlogIdentityChainingProvider(string(verdict.Provider)),
		attr.SlogRemoteSessionIssuerID(verdict.RemoteSessionIssuerID.String()),
	)
	switch verdict.Decision {
	case identitychaining.RefreshServed:
		return upstreamRefreshOf(false, "")
	case identitychaining.RefreshUnconfirmed:
		return upstreamRefreshVerdict{check: unconfirmedRefreshCheck(verdict.Reason), cause: "", client: uuid.Nil}
	case identitychaining.RefreshRefused:
		return upstreamRefreshVerdict{check: upstreamRefreshEMARefused, cause: string(verdict.Reason), client: uuid.Nil}
	case identitychaining.RefreshReauthenticate:
		return upstreamRefreshOf(true, cmp.Or(reconnectableCause(verdict.Causes, verdict.Cause), "company_sign_in_required"))
	case identitychaining.RefreshNotChained:
	}
	return upstreamReconnectOf(reconnect, cause)
}

func (s *Service) releaseRefreshTokenReplayLock(ctx context.Context, lockKey, lockOwner string, logger *slog.Logger) {
	if s.userSessionRefreshReplayCoordination == nil {
		return
	}
	releaseCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
	defer cancel()
	leases, ok := s.userSessionRefreshReplayCoordination.(cache.LeaseCache)
	if !ok {
		logger.WarnContext(releaseCtx, "refresh replay cache does not support ownership-aware lease release")
		return
	}
	if _, err := leases.ReleaseLeaseIfOwner(releaseCtx, lockKey, lockOwner); err != nil {
		logger.WarnContext(releaseCtx, "failed to release refresh token replay lock", attr.SlogError(err))
	}
}

func (s *Service) writeRefreshTokenReplay(
	ctx context.Context,
	tracker *mcpconnectionattempts.Tracker,
	w http.ResponseWriter,
	r *http.Request,
	endpoint *ResolvedMcpEndpoint,
	clientRow *usersessions_repo.UserSessionClient,
	baseURL string,
	presentedAuthMethod string,
	replayKey string,
	refreshTokenHash string,
	replay userSessionRefreshReplay,
	logger *slog.Logger,
) error {
	plaintext, err := s.enc.Decrypt(replay.Ciphertext)
	if err != nil {
		logOAuthClientCredentialEvent(ctx, logger, r, "oauth refresh_token replay failed", clientRow.ClientID, presentedAuthMethod, "refresh_token", "refresh_token_replay_decrypt_error")
		return oops.E(oops.CodeUnexpected, err, "decrypt refresh token replay response").LogError(ctx, logger)
	}
	var payload userSessionRefreshReplayPayload
	if err := json.Unmarshal([]byte(plaintext), &payload); err != nil {
		logOAuthClientCredentialEvent(ctx, logger, r, "oauth refresh_token replay failed", clientRow.ClientID, presentedAuthMethod, "refresh_token", "refresh_token_replay_payload_invalid")
		return oops.E(oops.CodeUnexpected, err, "unmarshal refresh token replay response").LogError(ctx, logger)
	}
	if subtle.ConstantTimeCompare([]byte(payload.ReplayKey), []byte(replayKey)) != 1 {
		logOAuthClientCredentialEvent(ctx, logger, r, "oauth refresh_token replay failed", clientRow.ClientID, presentedAuthMethod, "refresh_token", "refresh_token_replay_key_mismatch")
		return oops.E(oops.CodeUnexpected, nil, "refresh token replay response key mismatch").LogError(ctx, logger)
	}
	if payload.ErrorDescription != "" {
		failureReason, description, subject := payload.FailureReason, payload.ErrorDescription, payload.Subject
		if failureReason == "" {
			failureReason = "refresh_token_replay_rejected"
		}
		if payload.ClientID != clientRow.ID {
			// A cached refusal describes the client that drew it, not this one.
			failureReason, description, subject = refreshTokenAlreadyUsed, refreshTokenAlreadyUsedDescription, nil
		}
		logOAuthClientCredentialEvent(ctx, logger, r, "oauth refresh_token replay rejected", clientRow.ClientID, presentedAuthMethod, "refresh_token", failureReason)
		writeErr := writeTokenError(ctx, w, logger, http.StatusBadRequest, "invalid_grant", description)
		return refuseInboundRefresh(ctx, tracker, r, writeErr, failureReason, "", subject)
	}
	if payload.ClientID != clientRow.ID {
		logOAuthClientCredentialEvent(ctx, logger, r, "oauth refresh_token replay rejected", clientRow.ClientID, presentedAuthMethod, "refresh_token", "refresh_token_client_mismatch")
		if err := writeTokenError(ctx, w, logger, http.StatusBadRequest, "invalid_grant", "refresh_token was issued to a different client"); err != nil {
			tracker.Continue()
			return err
		}
		// This path revokes nothing, so the presenting app is the one to fix.
		tracker.Refuse(ctx, mcpconnectionattempts.CodeRefreshTokenClientMismatch, mcpconnectionattempts.Detail("refresh_token_client_mismatch"), mcpconnectionattempts.Subject(payload.Subject), mcpconnectionattempts.FromRequest(r))
		return nil
	}
	// Re-signing below moves an issuer-scoped session between surfaces of the
	// same issuer. A resource-bound session must not move at all, so a replay
	// is served only for the resource the rotation was for.
	sessionResource, err := s.sharedSessionResource(endpoint)
	if err != nil {
		return oops.E(oops.CodeUnexpected, err, "build session resource").LogError(ctx, logger)
	}
	if payload.Resource != sessionResource {
		logOAuthClientCredentialEvent(ctx, logger, r, "oauth refresh_token replay rejected", clientRow.ClientID, presentedAuthMethod, "refresh_token", "refresh_token_resource_mismatch")
		writeErr := writeTokenError(ctx, w, logger, http.StatusBadRequest, oautherr.CodeInvalidGrant, "refresh_token was issued for a different resource")
		return refuseInboundRefresh(ctx, tracker, r, writeErr, "refresh_token_resource_mismatch", "", payload.Subject)
	}
	// The successor's refresh deadline is never earlier than its access
	// token's expiry, because the inactivity timeout is at least the access
	// token lifetime, so a replay refused once the access token expires never
	// hands out a refresh token that has already stopped being accepted.
	if now := time.Now(); !payload.AccessExpiresAt.After(now) || !payload.AuthorizationExpiresAt.After(now) {
		logOAuthClientCredentialEvent(ctx, logger, r, "oauth refresh_token replay rejected", clientRow.ClientID, presentedAuthMethod, "refresh_token", "refresh_token_expired")
		writeErr := writeTokenError(ctx, w, logger, http.StatusBadRequest, "invalid_grant", "refresh_token has expired")
		return refuseInboundRefresh(ctx, tracker, r, writeErr, "refresh_token_expired", "", payload.Subject)
	}
	if payload.Subject == nil {
		logOAuthClientCredentialEvent(ctx, logger, r, "oauth refresh_token replay failed", clientRow.ClientID, presentedAuthMethod, "refresh_token", "refresh_token_replay_payload_invalid")
		return oops.E(oops.CodeUnexpected, nil, "refresh token replay response is missing subject").LogError(ctx, logger)
	}
	if payload.Subject.Kind == urn.SessionSubjectKindUser {
		// A replay must not hand back a successor that a revocation has
		// since soft-deleted or whose sign-in it revoked.
		check := s.humanReplayRevoked
		if s.replayLiveness != nil {
			check = s.replayLiveness
		}
		if reason, ok, checkErr := check(ctx, endpoint, clientRow.ID, refreshTokenHash, payload.JTI); !ok {
			if reason == refreshReplayLookupFailed {
				return writeRefreshReplayLookupOutage(ctx, tracker, w, r, clientRow, presentedAuthMethod, payload.Subject, checkErr, logger)
			}
			description := "refreshed session is no longer active; sign in again"
			if reason == refreshTokenAlreadyUsed {
				description = refreshTokenAlreadyUsedDescription
			}
			logOAuthClientCredentialEvent(ctx, logger, r, "oauth refresh_token replay rejected", clientRow.ClientID, presentedAuthMethod, "refresh_token", reason)
			writeErr := writeTokenError(ctx, w, logger, http.StatusBadRequest, oautherr.CodeInvalidGrant, description)
			return refuseInboundRefresh(ctx, tracker, r, writeErr, reason, "", payload.Subject)
		}
	}
	endpointIssuer, err := s.issuerURL(endpoint, baseURL)
	if err != nil {
		logOAuthClientCredentialEvent(ctx, logger, r, "oauth refresh_token replay failed", clientRow.ClientID, presentedAuthMethod, "refresh_token", "refresh_token_replay_resign_error")
		return oops.E(oops.CodeUnexpected, err, "build replay endpoint issuer URL").LogError(ctx, logger)
	}
	audience := endpoint.AudienceURN
	if sessionResource != "" {
		audience = sessionResource
	}
	// refuseUnadmittedAgent refuses the replay when the agent behind session is no longer admitted.
	refuseUnadmittedAgent := func(session usersessions_repo.UserSession) (bool, error) {
		credential, cerr := loadAgentSessionCredential(
			endpoint, *payload.Subject, session.SubjectUrn, session.OrganizationID,
			session.AuthorizerUserID, session.DelegatedGrants, session.DelegatedGrantsVersion,
		)
		authorizationCtx := ctx
		if cerr == nil {
			authorizationCtx, cerr = s.contextForSessionSubject(ctx, endpoint, *payload.Subject, "", clientRow.ClientID)
		}
		if cerr == nil {
			_, cerr = s.admitAgentSession(authorizationCtx, endpoint, *payload.Subject, credential)
		}
		if cerr == nil {
			return false, nil
		}
		var rolloutErr *oops.ShareableError
		if errors.As(cerr, &rolloutErr) && rolloutErr.Code == oops.CodeNotFound {
			tracker.Continue()
			return true, cerr
		}
		reason := agentAdmissionRejection(cerr)
		if credentialCheckFault(cerr) || reason == "agent_admission_unavailable" {
			return true, oops.E(oops.CodeUnexpected, cerr, "admit agent session").LogError(ctx, logger)
		}
		logOAuthClientCredentialEvent(ctx, logger, r, "oauth refresh_token replay rejected", clientRow.ClientID, presentedAuthMethod, "refresh_token", reason)
		writeErr := writeTokenError(ctx, w, logger, http.StatusBadRequest, "invalid_grant", agentRefusalDescription(reason))
		return true, refuseInboundRefresh(ctx, tracker, r, writeErr, reason, "", payload.Subject)
	}
	if payload.Subject.Kind == urn.SessionSubjectKindAgent || payload.EndpointIssuer != endpointIssuer || payload.AudienceURN != audience {
		replaySession, err := usersessions_repo.New(s.db).GetUserSessionByJTI(ctx, usersessions_repo.GetUserSessionByJTIParams{
			UserSessionIssuerID: endpoint.UserSessionIssuerID,
			Jti:                 payload.JTI,
		})
		if err != nil {
			if !errors.Is(err, pgx.ErrNoRows) {
				return writeRefreshReplayLookupOutage(ctx, tracker, w, r, clientRow, presentedAuthMethod, payload.Subject, err, logger)
			}
			current, reason, lookupErr := spentRefreshTokenSession(ctx, usersessions_repo.New(s.db), endpoint, clientRow.ID, refreshTokenHash)
			if reason == refreshTokenAlreadyUsed && payload.Subject.Kind == urn.SessionSubjectKindAgent {
				// Its current token would fail admission too, so name that instead.
				currentSession, err := usersessions_repo.New(s.db).GetUserSessionByJTI(ctx, usersessions_repo.GetUserSessionByJTIParams{
					UserSessionIssuerID: endpoint.UserSessionIssuerID,
					Jti:                 current.Jti,
				})
				switch {
				case err == nil:
					if refused, err := refuseUnadmittedAgent(currentSession); refused {
						return err
					}
				case !errors.Is(err, pgx.ErrNoRows):
					reason, lookupErr = refreshReplayLookupFailed, fmt.Errorf("load current session of spent refresh token: %w", err)
				}
			}
			if reason == refreshReplayLookupFailed {
				return writeRefreshReplayLookupOutage(ctx, tracker, w, r, clientRow, presentedAuthMethod, payload.Subject, lookupErr, logger)
			}
			description := "refreshed session is no longer active"
			if reason == refreshTokenAlreadyUsed {
				description = refreshTokenAlreadyUsedDescription
			}
			logOAuthClientCredentialEvent(ctx, logger, r, "oauth refresh_token replay rejected", clientRow.ClientID, presentedAuthMethod, "refresh_token", reason)
			writeErr := writeTokenError(ctx, w, logger, http.StatusBadRequest, oautherr.CodeInvalidGrant, description)
			return refuseInboundRefresh(ctx, tracker, r, writeErr, reason, "", payload.Subject)
		}
		if replaySession.UserSessionClientID.Valid && replaySession.UserSessionClientID.UUID == clientRow.ID &&
			replaySession.SubjectUrn.String() == payload.Subject.String() && replaySession.ExpiresAt.Valid && !replaySession.ExpiresAt.Time.After(time.Now()) {
			logOAuthClientCredentialEvent(ctx, logger, r, "oauth refresh_token replay rejected", clientRow.ClientID, presentedAuthMethod, "refresh_token", "refresh_token_expired")
			writeErr := writeTokenError(ctx, w, logger, http.StatusBadRequest, "invalid_grant", "refreshed session is no longer active")
			return refuseInboundRefresh(ctx, tracker, r, writeErr, "refresh_token_expired", "", payload.Subject)
		}
		if !replaySession.UserSessionClientID.Valid || replaySession.UserSessionClientID.UUID != clientRow.ID ||
			replaySession.SubjectUrn.String() != payload.Subject.String() || !replaySession.ExpiresAt.Valid || !replaySession.ExpiresAt.Time.After(time.Now()) {
			logOAuthClientCredentialEvent(ctx, logger, r, "oauth refresh_token replay rejected", clientRow.ClientID, presentedAuthMethod, "refresh_token", "refresh_token_replay_session_mismatch")
			writeErr := writeTokenError(ctx, w, logger, http.StatusBadRequest, "invalid_grant", "refreshed session is no longer active")
			return refuseInboundRefresh(ctx, tracker, r, writeErr, "refresh_token_replay_session_mismatch", "", payload.Subject)
		}
		policy, policyErr := toolfilter.ParseSessionPolicy(replaySession.ToolSelection)
		if policyErr != nil || (policy != nil && !endpointAcceptsToolSelectionResource(endpoint, policy.Resource)) {
			if err := writeTokenError(ctx, w, logger, http.StatusBadRequest, "invalid_grant", "session policy is invalid for this MCP endpoint; reauthorize"); err != nil {
				tracker.Continue()
				return err
			}
			// Named as the first refresh of this session names the same policy.
			reason := "tool_selection_resource_mismatch"
			if policyErr != nil {
				reason = "tool_selection_malformed"
			}
			return refuseInboundRefresh(ctx, tracker, r, nil, reason, "", payload.Subject)
		}
		if payload.Subject.Kind == urn.SessionSubjectKindAgent {
			if refused, err := refuseUnadmittedAgent(replaySession); refused {
				return err
			}
		}

	}

	if payload.EndpointIssuer != endpointIssuer || payload.AudienceURN != audience {
		accessToken, _, mintErr := s.mintUserSessionAccessToken(mintUserSessionAccessTokenParams{
			AccessExpiresAt: payload.AccessExpiresAt,
			AudienceURN:     audience,
			ClientID:        clientRow.ClientID,
			Issuer:          endpointIssuer,
			JTI:             payload.JTI,
			Subject:         *payload.Subject,
		})
		if mintErr != nil {
			logOAuthClientCredentialEvent(ctx, logger, r, "oauth refresh_token replay failed", clientRow.ClientID, presentedAuthMethod, "refresh_token", "refresh_token_replay_resign_error")
			return oops.E(oops.CodeUnexpected, mintErr, "mint refresh token replay jwt").LogError(ctx, logger)
		}
		payload.Response.AccessToken = accessToken
	}

	now := time.Now()
	payload.Response.ExpiresIn = max(0, int64(payload.AccessExpiresAt.Sub(now).Seconds()))
	payload.Response.AuthorizationExpiresIn = max(0, int64(payload.AuthorizationExpiresAt.Sub(now).Seconds()))
	body, err := json.Marshal(payload.Response)
	if err != nil {
		logOAuthClientCredentialEvent(ctx, logger, r, "oauth refresh_token replay failed", clientRow.ClientID, presentedAuthMethod, "refresh_token", "refresh_token_replay_payload_invalid")
		return oops.E(oops.CodeUnexpected, err, "marshal refresh token replay response").LogError(ctx, logger)
	}
	if err := writeTokenSuccess(ctx, w, logger, body); err != nil {
		logOAuthClientCredentialEvent(ctx, logger, r, "oauth refresh_token replay failed", clientRow.ClientID, presentedAuthMethod, "refresh_token", "refresh_token_replay_write_error")
		tracker.Continue()
		return err
	}

	logOAuthClientCredentialEvent(ctx, logger, r, "oauth refresh_token replay served", clientRow.ClientID, presentedAuthMethod, "refresh_token", "")
	tracker.Succeed(ctx, mcpconnectionattempts.ResultRefreshReplayed, mcpconnectionattempts.Subject(payload.Subject), mcpconnectionattempts.FromRequest(r))
	s.metrics.RecordOAuthRefreshTokenReplayServed(ctx, endpoint.UserSessionIssuerID.String(), endpoint.Slug)
	return nil
}

// refreshTokenReplayKey is the replay cache key of the refresh token whose
// hash is refreshTokenHash, scoped to the issuer.
func refreshTokenReplayKey(issuerID uuid.UUID, refreshTokenHash string) string {
	return "userSessionRefreshReplay:" + issuerID.String() + ":" + refreshTokenHash
}

// decodeRefreshTokenReplay decrypts a refresh replay entry and checks it was
// stored under replayKey, for callers that only read it.
func (s *Service) decodeRefreshTokenReplay(replay userSessionRefreshReplay, replayKey string) (userSessionRefreshReplayPayload, error) {
	var payload userSessionRefreshReplayPayload
	plaintext, err := s.enc.Decrypt(replay.Ciphertext)
	if err != nil {
		return payload, fmt.Errorf("decrypt refresh token replay response: %w", err)
	}
	if err := json.Unmarshal([]byte(plaintext), &payload); err != nil {
		return payload, fmt.Errorf("unmarshal refresh token replay response: %w", err)
	}
	if subtle.ConstantTimeCompare([]byte(payload.ReplayKey), []byte(replayKey)) != 1 {
		return payload, errors.New("refresh token replay response key mismatch")
	}
	return payload, nil
}

func (s *Service) storeRefreshTokenReplay(
	ctx context.Context,
	replayKey string,
	payload userSessionRefreshReplayPayload,
) error {
	payload.ReplayKey = replayKey
	plaintext, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("marshal refresh token replay response: %w", err)
	}
	ciphertext, err := s.enc.Encrypt(plaintext)
	if err != nil {
		return fmt.Errorf("encrypt refresh token replay response: %w", err)
	}
	if err := s.userSessionRefreshReplayCache.Store(ctx, userSessionRefreshReplay{
		Key:        replayKey,
		Ciphertext: ciphertext,
		ttl:        refreshTokenReplayTTL(payload.AccessExpiresAt, time.Now()),
	}); err != nil {
		return fmt.Errorf("store refresh token replay response: %w", err)
	}
	return nil
}

func (s *Service) storeRefreshTokenReplayFailure(
	ctx context.Context,
	replayKey string,
	clientID uuid.UUID,
	subject *urn.SessionSubject,
	failureReason string,
	description string,
	logger *slog.Logger,
) bool {
	payload := userSessionRefreshReplayPayload{
		AccessExpiresAt:        time.Time{},
		AudienceURN:            "",
		AuthorizationExpiresAt: time.Time{},
		ClientID:               clientID,
		EndpointIssuer:         "",
		ErrorDescription:       description,
		FailureReason:          failureReason,
		JTI:                    "",
		ReplayKey:              replayKey,
		Resource:               "",
		Response: tokenResponse{
			AccessToken:            "",
			TokenType:              "",
			ExpiresIn:              0,
			RefreshToken:           "",
			AuthorizationExpiresIn: 0,
		},
		Subject: subject,
	}
	plaintext, err := json.Marshal(payload)
	if err != nil {
		logger.WarnContext(ctx, "failed to marshal refresh token replay rejection", attr.SlogError(err))
		return false
	}
	ciphertext, err := s.enc.Encrypt(plaintext)
	if err != nil {
		logger.WarnContext(ctx, "failed to encrypt refresh token replay rejection", attr.SlogError(err))
		return false
	}
	stored, err := s.userSessionRefreshReplayCache.StoreIfAbsent(ctx, userSessionRefreshReplay{
		Key:        replayKey,
		Ciphertext: ciphertext,
		ttl:        refreshTokenReplayGracePeriod,
	})
	if err != nil {
		logger.WarnContext(ctx, "failed to cache refresh token replay rejection", attr.SlogError(err))
		return false
	}
	return stored
}

func (s *Service) mintUserSessionAccessToken(params mintUserSessionAccessTokenParams) (accessToken, jti string, err error) {
	accessToken, jti, err = s.userSessionSigner.Mint(sessiontokens.MintParams{
		Subject:   params.Subject,
		Audience:  params.AudienceURN,
		Issuer:    params.Issuer,
		Lifetime:  0,
		ExpiresAt: &params.AccessExpiresAt,
		ClientID:  params.ClientID,
		JTI:       params.JTI,
	})
	if err != nil {
		return "", "", fmt.Errorf("mint session jwt: %w", err)
	}
	return accessToken, jti, nil
}

// accessTokenLifetime is the wall-clock validity of a minted access-token
// JWT. Hardcoded because OAuth 2.1 best practice is short access tokens
// regardless of session policy. mintSession caps it to the remaining
// authorization lifetime.
const accessTokenLifetime = 1 * time.Hour

// MinimumInactivityTimeout is the shortest inactivity timeout a session is
// held to; shorter configured values are raised to it. Inactivity is enforced
// only through the refresh deadline, and an access token never outlives half
// of the timeout (see mintSession), so a client that refreshes when its access
// token expires always has time left to do so.
const MinimumInactivityTimeout = accessTokenLifetime

// minimumInactivityTimeoutSeconds is MinimumInactivityTimeout in seconds.
const minimumInactivityTimeoutSeconds = int32(MinimumInactivityTimeout / time.Second)

// refreshSessionInactivityExpired is the refusal reason for a refresh whose
// session went unrefreshed longer than its inactivity timeout, before its
// absolute deadline.
const refreshSessionInactivityExpired = "session_inactivity_expired"

// refreshLifetime is the lifetime a refreshable session row records.
type refreshLifetime struct {
	// InactivityTimeoutSeconds is the session's inactivity timeout in seconds,
	// NULL when it has none.
	InactivityTimeoutSeconds pgtype.Int4

	// AbsoluteExpiresAt is the session's absolute deadline, which no refresh
	// extends.
	AbsoluteExpiresAt pgtype.Timestamptz

	// RefreshExpiresAt is when the refresh token stops being accepted.
	RefreshExpiresAt time.Time
}

// newRefreshLifetime returns the lifetime of a refreshable session issued at
// now with the absolute deadline absoluteExpiresAt. That deadline is set at
// sign-in and carried unchanged through every rotation, so a changed
// session_duration, shorter or longer, applies only to new sign-ins.
//
// A new authorization takes the issuer's inactivity timeout. A rotated session
// keeps the timeout it recorded, tightened to the issuer's current one: a
// tighter issuer value applies from the session's next refresh, a looser one
// only to new sign-ins. A rotated session that records no timeout, as one
// signed in before inactivity timeouts existed, never adopts one. The
// refresh deadline is the earlier of now plus the timeout, raised to
// MinimumInactivityTimeout, and the absolute deadline; without a timeout it is
// the absolute deadline.
func newRefreshLifetime(now, absoluteExpiresAt time.Time, rotated bool, recorded, issuer pgtype.Int4) refreshLifetime {
	lifetime := refreshLifetime{
		InactivityTimeoutSeconds: pgtype.Int4{Int32: 0, Valid: false},
		AbsoluteExpiresAt:        pgtype.Timestamptz{Time: absoluteExpiresAt, InfinityModifier: pgtype.Finite, Valid: true},
		RefreshExpiresAt:         absoluteExpiresAt,
	}
	issuerTimeout, issuerOK := positiveSeconds(issuer)
	timeout, ok := issuerTimeout, issuerOK
	if rotated {
		timeout, ok = positiveSeconds(recorded)
		if ok && issuerOK {
			timeout = min(timeout, issuerTimeout)
		}
	}
	if !ok {
		return lifetime
	}
	timeout = max(timeout, minimumInactivityTimeoutSeconds)
	lifetime.InactivityTimeoutSeconds = pgtype.Int4{Int32: timeout, Valid: true}
	if refreshExpiresAt := now.Add(time.Duration(timeout) * time.Second); refreshExpiresAt.Before(absoluteExpiresAt) {
		lifetime.RefreshExpiresAt = refreshExpiresAt
	}
	return lifetime
}

// positiveSeconds returns a set, positive number of seconds.
func positiveSeconds(seconds pgtype.Int4) (int32, bool) {
	return seconds.Int32, seconds.Valid && seconds.Int32 > 0
}

// sessionAbsoluteExpiresAt is the absolute deadline of a session. A session
// that records none, signed in before absolute deadlines were recorded, ends
// at its fixed refresh deadline.
func sessionAbsoluteExpiresAt(session usersessions_repo.UserSession) time.Time {
	if session.SessionAbsoluteExpiresAt.Valid {
		return session.SessionAbsoluteExpiresAt.Time
	}
	return session.RefreshExpiresAt.Time
}

// expiredRefreshRefusal returns the refusal reason and description for a
// session whose refresh deadline has passed by now.
func expiredRefreshRefusal(session usersessions_repo.UserSession, now time.Time) (string, string) {
	if session.SessionInactivityTimeoutSeconds.Valid && sessionAbsoluteExpiresAt(session).After(now) {
		return refreshSessionInactivityExpired, "session has expired due to inactivity"
	}
	return "refresh_token_expired", "refresh_token has expired"
}

// mintSession applies a typed issuance policy, mints a new access-token JWT
// (HS256), and persists a fresh user_sessions row through queries.
// Issuer-scoped sessions also receive an opaque refresh token. Refresh rotation
// supplies a transaction-backed repository so consuming the old refresh token
// and creating its successor commit atomically.
//
// Lifetimes:
//   - authorization: the subject's consent choice, capped by the issuer's
//     session_duration, and fixed for the lifetime of the grant.
//   - refresh token: with an inactivity timeout, until the earlier of now
//     plus that timeout and the end of the authorization, so each refresh
//     slides it; otherwise the remaining authorization lifetime.
//   - access token: min(accessTokenLifetime, half the inactivity timeout,
//     remaining authorization).
//
// `iss` / audience: the JWT issuer claim is built from baseURL (which the
// caller computes from custom-domain context so it matches what the AS
// metadata document advertises). Issuer-scoped sessions retain the endpoint's
// issuer audience and are refreshable. Resource-scoped sessions use the exact
// MCP resource URL and are not refreshable. Resource-bound sessions use the
// exact MCP resource URL, record it on the session, and are refreshable.
// Params.DesiredSessionDuration is used only for an initial authorization: nil
// means "no explicit choice", falling back to the issuer's session_duration.
// Params.AuthorizationExpiresAt is used only for rotation and is carried from
// the prior row. Exactly one is normally non-nil. Params.Replayable requests a
// stable high-entropy JTI that can be reused when re-signing for another origin.
// Params.ToolSelection is the consent-screen policy persisted verbatim; refresh
// rotation carries the prior session's value forward.
func (s *Service) mintSession(
	ctx context.Context,
	endpoint *ResolvedMcpEndpoint,
	clientRow *usersessions_repo.UserSessionClient,
	queries *usersessions_repo.Queries,
	params mintSessionParams,
	logger *slog.Logger,
) (*mintedSession, error) {
	audience := endpoint.AudienceURN
	refreshable := true
	resource := ""
	switch params.Policy {
	case sessionIssuancePolicyIssuerScoped:
		if params.Audience != "" {
			return nil, oops.E(oops.CodeUnexpected, nil, "issuer-scoped session must not override its audience").LogError(ctx, logger)
		}
	case sessionIssuancePolicyResourceBound:
		if params.Audience == "" {
			return nil, oops.E(oops.CodeUnexpected, nil, "resource-bound session requires its resource").LogError(ctx, logger)
		}
		audience = params.Audience
		resource = params.Audience
	case sessionIssuancePolicyResourceScoped:
		if params.Audience == "" || params.AuthorizationExpiresAt != nil || params.SessionInactivityTimeoutSeconds.Valid || params.DesiredSessionDuration != nil || params.Replayable || params.AuthorizerUserID.Valid || params.DelegatedGrants != nil || params.DelegatedGrantsVersion.Valid || params.ToolSelection != nil {
			return nil, oops.E(oops.CodeUnexpected, nil, "invalid resource-scoped session issuance parameters").LogError(ctx, logger)
		}
		audience = params.Audience
		refreshable = false
		emaLifetime := accessTokenLifetime
		params.DesiredSessionDuration = &emaLifetime
	default:
		return nil, oops.E(oops.CodeUnexpected, nil, "unknown session issuance policy").LogError(ctx, logger)
	}

	if clientRow == nil {
		return nil, oops.E(oops.CodeUnexpected, nil, "session issuance requires a client").LogError(ctx, logger)
	}

	switch {
	case params.Subject.Kind == urn.SessionSubjectKindAgent:
		if _, err := loadAgentSessionCredential(
			endpoint, params.Subject, params.Subject, pgtype.Text{String: endpoint.OrganizationID, Valid: true},
			params.AuthorizerUserID, params.DelegatedGrants, params.DelegatedGrantsVersion,
		); err != nil {
			return nil, oops.NewOAuthError(http.StatusBadRequest, oautherr.CodeInvalidGrant, "session authorization is no longer valid", nil)
		}
	case params.AuthorizerUserID.Valid || params.DelegatedGrants != nil || params.DelegatedGrantsVersion.Valid:
		return nil, oops.NewOAuthError(http.StatusBadRequest, oautherr.CodeInvalidGrant, "session authorization is no longer valid", nil)
	}

	issuerURL, err := s.issuerURL(endpoint, params.BaseURL)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "build issuer URL").LogError(ctx, logger)
	}
	return s.issueSession(ctx, clientRow, queries, sessionIssuance{
		UserSessionIssuerID:             endpoint.UserSessionIssuerID,
		ProjectID:                       endpoint.ProjectID,
		OrganizationID:                  endpoint.OrganizationID,
		Issuer:                          issuerURL,
		Audience:                        audience,
		Resource:                        resource,
		Refreshable:                     refreshable,
		StoresRefreshHash:               true,
		Subject:                         params.Subject,
		AuthorizerUserID:                params.AuthorizerUserID,
		DelegatedGrants:                 params.DelegatedGrants,
		DelegatedGrantsVersion:          params.DelegatedGrantsVersion,
		ToolSelection:                   params.ToolSelection,
		SignInID:                        params.SignInID,
		CredentialID:                    params.CredentialID,
		AuthorizationExpiresAt:          params.AuthorizationExpiresAt,
		SessionInactivityTimeoutSeconds: params.SessionInactivityTimeoutSeconds,
		DesiredSessionDuration:          params.DesiredSessionDuration,
		Replayable:                      params.Replayable,
		UpstreamClientPicks:             params.UpstreamClientPicks,
		AuthClientPicks:                 params.AuthClientPicks,
		DeferredServerIDs:               params.DeferredServerIDs,
		Catalog:                         params.Catalog,
	}, logger)
}

// sessionIssuance is what issueSession mints and persists a session for, once
// the caller has validated the request and settled the session's audience and
// refresh behavior.
type sessionIssuance struct {
	// UserSessionIssuerID is the issuer the session row belongs to.
	UserSessionIssuerID uuid.UUID

	// ProjectID scopes the issuer lookup that bounds an initial
	// authorization's lifetime. uuid.Nil matches only an organization issuer.
	ProjectID uuid.UUID

	// OrganizationID scopes the same lookup for an organization issuer.
	OrganizationID string

	// Issuer is the access token's `iss`.
	Issuer string

	// Audience is the access token's audience.
	Audience string

	// Resource is the RFC 8707 resource recorded on a resource-bound session,
	// empty for any other.
	Resource string

	// Refreshable issues a refresh token.
	Refreshable bool

	// StoresRefreshHash records an unusable refresh token hash on a session
	// that issues no refresh token. False records none, as a workload session
	// does.
	StoresRefreshHash bool

	// Subject is the session's subject.
	Subject urn.SessionSubject

	// AuthorizerUserID is the human who authorized an agent session.
	AuthorizerUserID pgtype.Text

	// DelegatedGrants is the immutable policy ceiling of an agent or workload
	// session.
	DelegatedGrants []byte

	// DelegatedGrantsVersion is the version DelegatedGrants is encoded in.
	DelegatedGrantsVersion pgtype.Int4

	// ToolSelection is the consent-screen policy, persisted verbatim.
	ToolSelection []byte

	// SignInID links the session to the sign-in that authorized it.
	SignInID uuid.NullUUID

	// CredentialID is the credential a rotated session continues. Unset
	// starts a new credential, identified by the new row's own id, whose
	// outbound client choices are recorded at issuance.
	CredentialID uuid.NullUUID

	// AuthorizationExpiresAt carries a rotated authorization's absolute
	// deadline forward. Nil starts a new authorization.
	AuthorizationExpiresAt *time.Time

	// SessionInactivityTimeoutSeconds is the inactivity timeout, in seconds, a
	// rotated session recorded. Ignored for a new authorization, which takes
	// the issuer's.
	SessionInactivityTimeoutSeconds pgtype.Int4

	// DesiredSessionDuration bounds a new authorization, itself bounded by the
	// issuer's session_duration. Nil means the issuer's.
	DesiredSessionDuration *time.Duration

	// Replayable requests a stable high-entropy JTI that can be reused when
	// re-signing for another origin.
	Replayable bool

	// UpstreamClientPicks is the consent page's outbound client pick per MCP
	// server, recorded with a new credential's choices.
	UpstreamClientPicks map[uuid.UUID]uuid.UUID
	// AuthClientPicks is the typed auth client picked per MCP server, recorded
	// with the registration UpstreamClientPicks names for it.
	AuthClientPicks map[uuid.UUID]uuid.UUID
	// DeferredServerIDs are servers a headless issuance left for the person
	// to connect later: the new credential records no choice for them.
	DeferredServerIDs []uuid.UUID
	// Catalog supplies the exact auth-client bindings approved by browser consent.
	Catalog *connectionCatalog
}

// issueSession mints the access token of an issuance and persists its session
// row. A nil clientRow mints a clientless session, as a workload's is.
func (s *Service) issueSession(
	ctx context.Context,
	clientRow *usersessions_repo.UserSessionClient,
	queries *usersessions_repo.Queries,
	issuance sessionIssuance,
	logger *slog.Logger,
) (*mintedSession, error) {
	now := time.Now()
	rotated := issuance.AuthorizationExpiresAt != nil
	// A carried deadline that has passed stops issuance before any read.
	if rotated && !issuance.AuthorizationExpiresAt.After(now) {
		return nil, errAuthorizationExpired
	}
	issuerInactivityTimeout := pgtype.Int4{Int32: 0, Valid: false}
	if !rotated || issuance.Refreshable {
		// The issuer's session_duration is the maximum absolute authorization
		// lifetime, and its current inactivity timeout bounds a refreshable
		// session's refresh deadline.
		issuer, err := queries.GetUserSessionIssuerByID(ctx, usersessions_repo.GetUserSessionIssuerByIDParams{
			ID:             issuance.UserSessionIssuerID,
			ProjectID:      issuance.ProjectID,
			OrganizationID: issuance.OrganizationID,
		})
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return nil, oops.NewOAuthError(http.StatusBadRequest, oautherr.CodeInvalidGrant, "authorization issuer is no longer available", err)
			}
			return nil, oops.E(oops.CodeUnexpected, err, "lookup MCP sign-in").LogError(ctx, logger)
		}
		issuerInactivityTimeout = issuer.SessionInactivityTimeoutSeconds
		if !rotated {
			maxLifetime, ok := conv.PGIntervalToDuration(issuer.SessionDuration)
			if !ok {
				return nil, oops.E(oops.CodeUnexpected, nil, "issuer session_duration is unset or carries Months").LogError(ctx, logger)
			}
			if maxLifetime <= 0 {
				return nil, oops.E(oops.CodeUnexpected, nil, "issuer session_duration is non-positive").LogError(ctx, logger)
			}
			authorizationLifetime := maxLifetime
			if issuance.DesiredSessionDuration != nil && *issuance.DesiredSessionDuration > 0 {
				authorizationLifetime = min(*issuance.DesiredSessionDuration, maxLifetime)
			}
			deadline := now.Add(authorizationLifetime)
			issuance.AuthorizationExpiresAt = &deadline
		}
	}
	authorizationLifetime := issuance.AuthorizationExpiresAt.Sub(now)
	if authorizationLifetime <= 0 {
		return nil, errAuthorizationExpired
	}
	lifetime := refreshLifetime{
		InactivityTimeoutSeconds: pgtype.Int4{Int32: 0, Valid: false},
		AbsoluteExpiresAt:        pgtype.Timestamptz{Time: time.Time{}, InfinityModifier: pgtype.Finite, Valid: false},
		RefreshExpiresAt:         *issuance.AuthorizationExpiresAt,
	}
	if issuance.Refreshable {
		lifetime = newRefreshLifetime(now, *issuance.AuthorizationExpiresAt, rotated, issuance.SessionInactivityTimeoutSeconds, issuerInactivityTimeout)
	}
	accessExpiresAt := now.Add(accessTokenLifetime)
	// A session with an inactivity timeout must be refreshed before its
	// refresh deadline, which is at most the timeout away. Keeping the access
	// token to half of it leaves a client that refreshes on expiry at least
	// as long again to do so.
	if seconds, ok := positiveSeconds(lifetime.InactivityTimeoutSeconds); ok {
		if halfTimeout := time.Duration(seconds) * time.Second / 2; now.Add(halfTimeout).Before(accessExpiresAt) {
			accessExpiresAt = now.Add(halfTimeout)
		}
	}
	if issuance.AuthorizationExpiresAt.Before(accessExpiresAt) {
		accessExpiresAt = *issuance.AuthorizationExpiresAt
	}
	accessLifetime := accessExpiresAt.Sub(now)

	jti := ""
	var err error
	if issuance.Replayable {
		jti, err = generateOpaqueToken()
		if err != nil {
			return nil, oops.E(oops.CodeUnexpected, err, "generate replayable session jti").LogError(ctx, logger)
		}
	}
	clientID := ""
	userSessionClientID := uuid.NullUUID{UUID: uuid.Nil, Valid: false}
	if clientRow != nil {
		clientID = clientRow.ClientID
		userSessionClientID = uuid.NullUUID{UUID: clientRow.ID, Valid: true}
	}
	access, jti, err := s.mintUserSessionAccessToken(mintUserSessionAccessTokenParams{
		AccessExpiresAt: accessExpiresAt,
		AudienceURN:     issuance.Audience,
		ClientID:        clientID,
		Issuer:          issuance.Issuer,
		JTI:             jti,
		Subject:         issuance.Subject,
	})
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "mint session access token").LogError(ctx, logger)
	}

	refreshTokenRaw := ""
	refreshTokenHash := conv.ToPGText(idJAGRefreshTokenHashPrefix + sha256Hex(jti+":"+uuid.NewString()))
	switch {
	case issuance.Refreshable:
		refreshTokenRaw, err = generateOpaqueToken()
		if err != nil {
			return nil, oops.E(oops.CodeUnexpected, err, "generate refresh token").LogError(ctx, logger)
		}
		refreshTokenHash = conv.ToPGText(sha256Hex(refreshTokenRaw))
	case !issuance.StoresRefreshHash:
		refreshTokenHash = pgtype.Text{String: "", Valid: false}
	}

	session, err := queries.CreateUserSession(ctx, usersessions_repo.CreateUserSessionParams{
		UserSessionIssuerID:             issuance.UserSessionIssuerID,
		UserSessionClientID:             userSessionClientID,
		SubjectUrn:                      issuance.Subject,
		AuthorizerUserID:                issuance.AuthorizerUserID,
		DelegatedGrants:                 issuance.DelegatedGrants,
		DelegatedGrantsVersion:          issuance.DelegatedGrantsVersion,
		Jti:                             jti,
		RefreshTokenHash:                refreshTokenHash,
		ExpiresAt:                       pgtype.Timestamptz{Time: accessExpiresAt, InfinityModifier: 0, Valid: true},
		RefreshExpiresAt:                pgtype.Timestamptz{Time: lifetime.RefreshExpiresAt, InfinityModifier: 0, Valid: true},
		SessionInactivityTimeoutSeconds: lifetime.InactivityTimeoutSeconds,
		SessionAbsoluteExpiresAt:        lifetime.AbsoluteExpiresAt,
		ToolSelection:                   issuance.ToolSelection,
		Resource:                        conv.ToPGTextEmpty(issuance.Resource),
		SignInID:                        issuance.SignInID,
		SignInUserID:                    signInUserID(issuance),
		CredentialID:                    issuance.CredentialID,
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			if revoked, rerr := signInRevokedForGrant(ctx, queries, issuance); rerr == nil && revoked {
				return nil, oops.NewOAuthError(http.StatusBadRequest, oautherr.CodeInvalidGrant, "the sign-in that authorized this grant was revoked; sign in again", errSignInRevoked)
			}
			// The atomic insert also checks issuer and client liveness; no row
			// does not identify which authorization condition was lost.
			return nil, oops.NewOAuthError(http.StatusBadRequest, oautherr.CodeInvalidGrant, "authorization is no longer available; start authorization again", err)
		}
		return nil, oops.E(oops.CodeUnexpected, err, "persist MCP session").LogError(ctx, logger)
	}
	// A rotated session keeps the choices its credential already has.
	if !issuance.CredentialID.Valid {
		picks := usersessions_repo.RecordIssuedAuthClientChoicesParams{
			UserSessionIssuerID: issuance.UserSessionIssuerID,
			CredentialID:        session.ID,
			ScopeMcpServerIds:   nil,
			ExcludeMcpServerIds: issuance.DeferredServerIDs,
			PickedMcpServerIds:  nil,
			PickedClientIds:     nil,
			PickedAuthClientIds: nil,
			PickedExplicit:      nil,
			AllowSoleOffer:      false,
		}
		if issuance.Catalog != nil {
			picks = issuance.Catalog.upstreamChoices(session.ID)
		} else {
			for serverID, clientID := range issuance.UpstreamClientPicks {
				picks.PickedMcpServerIds = append(picks.PickedMcpServerIds, serverID)
				picks.PickedClientIds = append(picks.PickedClientIds, clientID)
				// The zero id is read as no typed pick.
				picks.PickedAuthClientIds = append(picks.PickedAuthClientIds, issuance.AuthClientPicks[serverID])
				picks.PickedExplicit = append(picks.PickedExplicit, true)
			}
			for serverID, authClientID := range issuance.AuthClientPicks {
				if _, ok := issuance.UpstreamClientPicks[serverID]; ok {
					continue
				}
				// A headers-only client has no registration.
				picks.PickedMcpServerIds = append(picks.PickedMcpServerIds, serverID)
				picks.PickedClientIds = append(picks.PickedClientIds, uuid.Nil)
				picks.PickedAuthClientIds = append(picks.PickedAuthClientIds, authClientID)
				picks.PickedExplicit = append(picks.PickedExplicit, true)
			}
		}
		if _, err := queries.RecordIssuedAuthClientChoices(ctx, picks); err != nil {
			return nil, oops.E(oops.CodeUnexpected, err, "record Client selections").LogError(ctx, logger)
		}
	}

	response := tokenResponse{
		AccessToken:            access,
		TokenType:              "Bearer",
		ExpiresIn:              int64(accessLifetime.Seconds()),
		RefreshToken:           refreshTokenRaw,
		AuthorizationExpiresIn: int64(authorizationLifetime.Seconds()),
	}
	body, err := json.Marshal(response)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "marshal token response").LogError(ctx, logger)
	}

	return &mintedSession{
		ID:                     session.ID,
		AccessExpiresAt:        accessExpiresAt,
		Audience:               issuance.Audience,
		AuthorizationExpiresAt: *issuance.AuthorizationExpiresAt,
		Body:                   body,
		EndpointIssuer:         issuance.Issuer,
		JTI:                    jti,
		Response:               response,
		Subject:                issuance.Subject,
	}, nil
}

func writeTokenSuccess(ctx context.Context, w http.ResponseWriter, logger *slog.Logger, body []byte) error {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Pragma", "no-cache")
	w.WriteHeader(http.StatusOK)
	if _, err := w.Write(body); err != nil {
		return oops.E(oops.CodeUnexpected, err, "write token response").LogError(ctx, logger)
	}
	return nil
}

// writeTokenOAuthError unwraps a *oauthwire.Error to its code +
// description and forwards to writeTokenError. Falls back to a generic
// invalid_request if err is something else (shouldn't happen — Validate
// returns *oauthwire.Error).
func writeTokenOAuthError(ctx context.Context, w http.ResponseWriter, logger *slog.Logger, status int, err error) error {
	if oauthErr, ok := errors.AsType[*oauthwire.Error](err); ok {
		return writeTokenError(ctx, w, logger, status, oauthErr.Code, oauthErr.Description)
	}
	return writeTokenError(ctx, w, logger, status, "invalid_request", err.Error())
}

// writeInvalidClientError applies the token and revocation endpoint response
// policy to a classified client authentication failure.
func writeInvalidClientError(ctx context.Context, w http.ResponseWriter, r *http.Request, logger *slog.Logger, description string) error {
	status, challenge := oauthwire.InvalidClientResponse(r.Header)
	if challenge != "" {
		w.Header().Set("WWW-Authenticate", challenge)
	}
	return writeTokenError(ctx, w, logger, status, oautherr.CodeInvalidClient, description)
}

// writeTokenError emits an RFC 6749 §5.2 token error response: 4xx with a
// JSON body { "error": "<code>", "error_description": "..." } and the
// no-store headers required by RFC 6749 §5.1.
func writeTokenError(ctx context.Context, w http.ResponseWriter, logger *slog.Logger, status int, code, description string) error {
	body, err := json.Marshal(map[string]string{
		"error":             code,
		"error_description": description,
	})
	if err != nil {
		return oops.E(oops.CodeUnexpected, err, "marshal token error").LogError(ctx, logger)
	}

	logger.InfoContext(ctx, "token request rejected",
		attr.SlogOAuthError(code),
		attr.SlogOAuthErrorDescription(description),
	)

	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Pragma", "no-cache")
	w.WriteHeader(status)
	if _, werr := w.Write(body); werr != nil {
		return oops.E(oops.CodeUnexpected, werr, "write token error body").LogError(ctx, logger)
	}
	return nil
}

// verifyPKCES256 reports whether code_verifier matches the stored
// code_challenge under the S256 method (RFC 7636 §4.6):
// BASE64URL-NO-PAD(SHA256(ASCII(code_verifier))) == code_challenge.
func verifyPKCES256(verifier, challenge string) bool {
	sum := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(sum[:]) == challenge
}

// authorizationCodeIssuancePolicy is the issuance policy of the sessions an
// authorization code and its refreshes mint for the endpoint, with the audience
// it requires. A shared authorization server binds them to the endpoint's
// resource; a per-endpoint one keeps them issuer-scoped.
func (s *Service) authorizationCodeIssuancePolicy(endpoint *ResolvedMcpEndpoint) (sessionIssuancePolicy, string, error) {
	resource, err := s.sharedSessionResource(endpoint)
	if err != nil {
		return "", "", err
	}
	if resource == "" {
		return sessionIssuancePolicyIssuerScoped, "", nil
	}
	return sessionIssuancePolicyResourceBound, resource, nil
}

// sessionCredentialID is the credential a session row belongs to. A row
// minted before credential identities were recorded is its own credential.
func sessionCredentialID(session usersessions_repo.UserSession) uuid.UUID {
	if session.CredentialID.Valid {
		return session.CredentialID.UUID
	}
	return session.ID
}

// grantSignInID is the sign-in an authorization code links its session to.
func grantSignInID(grant UserSessionGrant) uuid.NullUUID {
	if grant.SignInID == nil {
		return uuid.NullUUID{UUID: uuid.Nil, Valid: false}
	}
	return uuid.NullUUID{UUID: *grant.SignInID, Valid: true}
}

var errSignInRevoked = errors.New("sign-in revoked")

// errAuthorizationExpired distinguishes an elapsed grant from issuance failures.
var errAuthorizationExpired = errors.New("user authorization has expired")

// signInUserID is the user a linked sign-in must belong to: the session's
// own human subject. Other subjects never keep a link.
func signInUserID(issuance sessionIssuance) pgtype.Text {
	if !issuance.SignInID.Valid || issuance.Subject.Kind != urn.SessionSubjectKindUser {
		return pgtype.Text{String: "", Valid: false}
	}
	return conv.ToPGText(issuance.Subject.ID)
}

// humanReplayRevoked reports whether a human refresh replay may be served:
// its successor session is still live and its sign-in not revoked other than
// by a single sign-out. A lookup failure refuses the replay. A successor
// already rotated is refused as an already-used token when the sign-in lives on.
func (s *Service) humanReplayRevoked(ctx context.Context, endpoint *ResolvedMcpEndpoint, clientID uuid.UUID, refreshTokenHash, jti string) (string, bool, error) {
	q := usersessions_repo.New(s.db)
	subject, signInID, refusal := urn.SessionSubject{Kind: "", ID: ""}, uuid.NullUUID{UUID: uuid.Nil, Valid: false}, ""
	session, err := q.GetUserSessionByJTI(ctx, usersessions_repo.GetUserSessionByJTIParams{UserSessionIssuerID: endpoint.UserSessionIssuerID, Jti: jti})
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		current, reason, err := spentRefreshTokenSession(ctx, q, endpoint, clientID, refreshTokenHash)
		if reason != refreshTokenAlreadyUsed {
			return reason, false, err
		}
		subject, signInID, refusal = current.SubjectUrn, current.SignInID, reason
	case err != nil:
		return refreshReplayLookupFailed, false, fmt.Errorf("load replay successor session: %w", err)
	default:
		subject, signInID = session.SubjectUrn, session.SignInID
	}
	// Nor a successor for a user staff blocked since the rotation.
	if subject.Kind == urn.SessionSubjectKindUser {
		blocked, err := s.sessions.IsUserBlocked(ctx, subject.ID)
		if err != nil {
			return refreshReplayLookupFailed, false, fmt.Errorf("check replay user block: %w", err)
		}
		if blocked {
			userblock.LogRefusal(ctx, endpoint.LogWith(s.logger), "mcp_refresh_token_replay", subject.ID)
			return refreshUserDisabled, false, nil
		}
	}
	if signInID.Valid {
		row, err := q.LockSignInForGrant(ctx, usersessions_repo.LockSignInForGrantParams{ID: signInID.UUID, OrganizationID: endpoint.OrganizationID})
		if err != nil {
			return replayLookupFailureReason(err, "sign_in_revoked"), false, err
		}
		if row.Fenced || (row.RevokedAt.Valid && row.RevokeReason.String != string(signins.RevokeReasonSignOut)) {
			return signInRevokedReason(row.RevokeReason), false, nil
		}
	}
	if refusal != "" {
		return refusal, false, nil
	}
	return "", true, nil
}

const (
	// refreshTokenAlreadyUsed is the refusal reason for an unknown refresh
	// token, or a used one whose sign-in is still live.
	refreshTokenAlreadyUsed = "refresh_token_unknown_or_already_used"

	// refreshTokenAlreadyUsedDescription is its error_description, as for any
	// other used or unknown refresh token.
	refreshTokenAlreadyUsedDescription = "refresh_token is unknown or already used"
)

// spentRefreshTokenSession finds the live session of the credential a spent
// refresh token belonged to, once a replay's successor is gone. The reason is
// refreshTokenAlreadyUsed while that session lives, refresh_token_expired
// once it is past its deadline or was retired at it, and
// refresh_token_revoked when it was retired before its deadline.
func spentRefreshTokenSession(ctx context.Context, q *usersessions_repo.Queries, endpoint *ResolvedMcpEndpoint, clientID uuid.UUID, refreshTokenHash string) (usersessions_repo.GetCurrentSessionOfSpentRefreshTokenRow, string, error) {
	current, err := q.GetCurrentSessionOfSpentRefreshToken(ctx, usersessions_repo.GetCurrentSessionOfSpentRefreshTokenParams{
		UserSessionIssuerID: endpoint.UserSessionIssuerID,
		UserSessionClientID: clientID,
		RefreshTokenHash:    refreshTokenHash,
	})
	switch {
	case err != nil:
		return current, replayLookupFailureReason(err, "refresh_token_revoked"), fmt.Errorf("load current session of spent refresh token: %w", err)
	case current.Expired:
		return current, "refresh_token_expired", nil
	case current.Deleted:
		return current, "refresh_token_revoked", nil
	default:
		return current, refreshTokenAlreadyUsed, nil
	}
}

// replayLookupFailureReason distinguishes a vanished authorization from a failed check.
func replayLookupFailureReason(err error, missing string) string {
	if errors.Is(err, pgx.ErrNoRows) {
		return missing
	}
	return refreshReplayLookupFailed
}

// refreshReplayLookupFailed: the store could not say whether the refreshed session is still live.
const refreshReplayLookupFailed = "refresh_token_replay_lookup_failed"

// writeRefreshReplayLookupOutage answers a failed session lookup with a retryable 503; a client that left records nothing.
func writeRefreshReplayLookupOutage(
	ctx context.Context,
	tracker *mcpconnectionattempts.Tracker,
	w http.ResponseWriter,
	r *http.Request,
	clientRow *usersessions_repo.UserSessionClient,
	presentedAuthMethod string,
	subject *urn.SessionSubject,
	lookupErr error,
	logger *slog.Logger,
) error {
	logger.WarnContext(ctx, "failed to check refreshed session before replay", attr.SlogError(lookupErr))
	logOAuthClientCredentialEvent(ctx, logger, r, "oauth refresh_token replay unavailable", clientRow.ClientID, presentedAuthMethod, "refresh_token", refreshReplayLookupFailed)
	writeErr := writeTokenError(ctx, w, logger, http.StatusServiceUnavailable, "temporarily_unavailable", "could not check the refreshed session; retry shortly")
	if ctx.Err() != nil {
		tracker.Continue()
		return writeErr
	}
	return refuseInboundRefresh(ctx, tracker, r, writeErr, refreshReplayLookupFailed, "", subject)
}

// signInRevokedForGrant reports whether the sign-in a refused issuance linked
// to was revoked other than by a single sign-out.
func signInRevokedForGrant(ctx context.Context, queries *usersessions_repo.Queries, issuance sessionIssuance) (bool, error) {
	if !issuance.SignInID.Valid {
		return false, nil
	}
	row, err := queries.LockSignInForGrant(ctx, usersessions_repo.LockSignInForGrantParams{
		ID:             issuance.SignInID.UUID,
		OrganizationID: issuance.OrganizationID,
	})
	if err != nil {
		return false, fmt.Errorf("read sign-in: %w", err)
	}
	return row.Fenced || (row.RevokedAt.Valid && row.RevokeReason.String != string(signins.RevokeReasonSignOut)), nil
}
