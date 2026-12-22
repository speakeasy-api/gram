// Well-known metadata handlers for the issuer-gated OAuth surface:
// RFC 9728 protected-resource metadata and RFC 8414 authorization-server
// metadata. Both routes resolve mcp_endpoints → mcp_servers first and
// dispatch on mcp_servers.user_session_issuer_id — issuer-gated servers get
// the new metadata shape keyed on the endpoint the request arrived at.
// A slug no endpoint holds is not found.

package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"slices"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/httpcache"
	"github.com/speakeasy-api/gram/server/internal/mcp/mcproute"
	"github.com/speakeasy-api/gram/server/internal/mcpendpoints"
	mcpendpoints_repo "github.com/speakeasy-api/gram/server/internal/mcpendpoints/repo"
	mcpservers_repo "github.com/speakeasy-api/gram/server/internal/mcpservers/repo"
	metamcp_repo "github.com/speakeasy-api/gram/server/internal/metamcp/repo"
	"github.com/speakeasy-api/gram/server/internal/oauth/wellknown"
	"github.com/speakeasy-api/gram/server/internal/oauthwire"
	"github.com/speakeasy-api/gram/server/internal/oops"
	toolsets_repo "github.com/speakeasy-api/gram/server/internal/toolsets/repo"
	"github.com/speakeasy-api/gram/server/internal/usersessions"
	"github.com/speakeasy-api/gram/server/internal/usersessions/cimd/admission"
	"github.com/speakeasy-api/gram/server/internal/usersessions/dcr"
)

// metadataCacheMaxAgeSeconds is the Cache-Control max-age for public well-known
// OAuth-metadata responses. Deliberately short: the documents change rarely but
// an issuer's config can, so a 60s TTL caps how long a stale document lingers
// while still absorbing bursts.
const metadataCacheMaxAgeSeconds = 60

// supportedBearerMethods advertises how a client may send its access token to
// the MCP resource-server surface (RFC 6750 §2 methods: only the
// Authorization request header). The AS-level
// supported sets (grant types, response types, auth methods, code-challenge
// methods) live in the usersessions package — referenced from the AS
// metadata document below.
var supportedBearerMethods = []string{"header"}

// oauthProtectedResourceMetadata mirrors RFC 9728 §2 fields. Distinct from the
// legacy package's wellknown.OAuthProtectedResourceMetadata so the two paths
// stay independently editable; the new path may grow fields the legacy path
// can't.
type oauthProtectedResourceMetadata struct {
	Resource               string   `json:"resource"`
	AuthorizationServers   []string `json:"authorization_servers"`
	ScopesSupported        []string `json:"scopes_supported,omitempty"`
	BearerMethodsSupported []string `json:"bearer_methods_supported,omitempty"`
}

// oauthAuthorizationServerMetadata carries RFC 8414 §2 fields plus later
// extensions (RFC 9207 `iss`, CIMD, authorization grant profiles). Distinct
// from the legacy package's wellknown.OAuthServerMetadata for the same reason as
// above.
type oauthAuthorizationServerMetadata struct {
	Issuer                              string   `json:"issuer"`
	AuthorizationEndpoint               string   `json:"authorization_endpoint,omitempty"`
	TokenEndpoint                       string   `json:"token_endpoint"`
	RegistrationEndpoint                string   `json:"registration_endpoint,omitempty"`
	RevocationEndpoint                  string   `json:"revocation_endpoint"`
	ScopesSupported                     []string `json:"scopes_supported,omitempty"`
	ResponseTypesSupported              []string `json:"response_types_supported"`
	GrantTypesSupported                 []string `json:"grant_types_supported"`
	AuthorizationGrantProfilesSupported []string `json:"authorization_grant_profiles_supported,omitempty"`
	TokenEndpointAuthMethodsSupported   []string `json:"token_endpoint_auth_methods_supported"`
	// TokenEndpointAuthSigningAlgValuesSupported is RFC 8414 §2's list of the
	// JWS algorithms accepted on a private_key_jwt client assertion. It is the
	// one part of assertion negotiation a client can discover: which of the
	// two audience forms the server prefers has no metadata field, but the
	// algorithm does. A document that advertises no assertion-based client
	// authentication omits it.
	TokenEndpointAuthSigningAlgValuesSupported []string `json:"token_endpoint_auth_signing_alg_values_supported,omitempty"`
	CodeChallengeMethodsSupported              []string `json:"code_challenge_methods_supported,omitempty"`
	RefreshTokenExpirationTypesSupported       []string `json:"refresh_token_expiration_types_supported,omitempty"`

	// AuthorizationResponseIssParameterSupported advertises RFC 9207 §3. True
	// wherever an authorization endpoint is served: every authorization
	// response on this surface carries `iss` (RFC 9207 §2), and an omitted
	// field means false to a client, so the value tracks a property of the
	// surface rather than any configuration. A document with no authorization
	// endpoint omits it.
	//
	// The coupling with emission is asymmetric. A client seeing `iss` without
	// the flag compares it anyway, which is what lets this document lag behind
	// the responses it describes by up to the cache TTL below. A client seeing
	// the flag without `iss` rejects the response outright, which is what
	// makes turning this off — or serving it from a build whose response paths
	// omit `iss` — a client-visible break.
	AuthorizationResponseIssParameterSupported bool `json:"authorization_response_iss_parameter_supported,omitempty"`

	// ClientIDMetadataDocumentSupported advertises inbound CIMD support
	// (draft-ietf-oauth-client-id-metadata-document-02 §6). Emitted as true
	// unless the issuer's admission mode is `disabled`; omitted otherwise.
	ClientIDMetadataDocumentSupported *bool `json:"client_id_metadata_document_supported,omitempty"`
}

// HandleGetProtectedResource serves RFC 9728 protected-resource metadata at
// the canonical RFC path `/.well-known/oauth-protected-resource/mcp/{mcpSlug}`
// — the only path a spec-compliant client constructs from a resource URL of
// `<base>/mcp/{slug}`.
//
// Resolution mirrors ServePublic: mcp_endpoints → mcp_servers, delegating to
// the shared per-backend dispatch (ServeWellKnownProtectedResourceForServer).
func (s *Service) HandleGetProtectedResource(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	mcpSlug := chi.URLParam(r, "mcpSlug")
	if mcpSlug == "" {
		return oops.E(oops.CodeBadRequest, nil, "an mcp slug must be provided").LogError(ctx, s.logger)
	}

	logger := s.logger.With(attr.SlogToolsetMCPSlug(mcpSlug))

	resolved, err := s.ResolveMCPEndpointAndServer(ctx, logger, mcpSlug)
	mcpEndpoint, mcpServer, metaServer := resolved.Endpoint, resolved.Server, resolved.MetaServer
	switch {
	case err == nil:
		if metaServer != nil {
			return s.ServeWellKnownProtectedResourceForMetaServer(ctx, w, r, logger, mcpEndpoint, metaServer, mcproute.MCP)
		}
		return s.ServeWellKnownProtectedResourceForServer(w, r, logger, mcpEndpoint, mcpServer, mcproute.MCP)
	case mcpendpoints.IsAddressMiss(err), mcpendpoints.IsPolicyDenied(err):
		// A denial must answer exactly as a miss, or it reveals the endpoint.
		return oops.E(oops.CodeNotFound, err, publicMCPNotFoundMessage)
	default:
		return err
	}
}

// HandleGetAuthorizationServer serves RFC 8414 authorization-server metadata
// at the canonical RFC path
// `/.well-known/oauth-authorization-server/mcp/{mcpSlug}` — the only path a
// spec-compliant client constructs from an issuer URL of `<base>/mcp/{slug}`.
// Same resolution model as HandleGetProtectedResource.
func (s *Service) HandleGetAuthorizationServer(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	mcpSlug := chi.URLParam(r, "mcpSlug")
	if mcpSlug == "" {
		return oops.E(oops.CodeBadRequest, nil, "an mcp slug must be provided").LogError(ctx, s.logger)
	}

	logger := s.logger.With(attr.SlogToolsetMCPSlug(mcpSlug))

	resolved, err := s.ResolveMCPEndpointAndServer(ctx, logger, mcpSlug)
	mcpEndpoint, mcpServer, metaServer := resolved.Endpoint, resolved.Server, resolved.MetaServer
	switch {
	case err == nil:
		if metaServer != nil {
			return s.ServeWellKnownAuthorizationServerForMetaServer(ctx, w, r, logger, mcpEndpoint, metaServer, mcproute.MCP)
		}
		return s.ServeWellKnownAuthorizationServerForServer(w, r, logger, mcpEndpoint, mcpServer, mcproute.MCP)
	case mcpendpoints.IsAddressMiss(err), mcpendpoints.IsPolicyDenied(err):
		// A denial must answer exactly as a miss, or it reveals the endpoint.
		return oops.E(oops.CodeNotFound, err, publicMCPNotFoundMessage)
	default:
		return err
	}
}

// ServeWellKnownProtectedResourceForServer serves RFC 9728 protected-resource
// metadata for an already-resolved (mcp_endpoint, mcp_server) pair. It is the
// single per-backend dispatch for the /mcp well-known surface:
//
//   - Issuer-gated (any backend): emit the Speakeasy-hosted metadata shape rooted
//     at the resolved endpoint's URL on routeBase's surface.
//   - Remote-backed, not issuer-gated: 404 — the upstream remote MCP server
//     publishes its own .well-known and Speakeasy is not its authorization server.
//   - Toolset-backed, not issuer-gated: reuse the legacy wellknown resolver
//     (external_oauth_server_id).
func (s *Service) ServeWellKnownProtectedResourceForServer(
	w http.ResponseWriter,
	r *http.Request,
	logger *slog.Logger,
	mcpEndpoint *mcpendpoints_repo.McpEndpoint,
	mcpServer *mcpservers_repo.McpServer,
	routeBase mcproute.Base,
) error {
	ctx := r.Context()

	// Public tunneled servers are anonymous: no OAuth metadata exists for
	// them despite the populated issuer column.
	if isTunneledPublic(mcpServer) {
		return oops.E(oops.CodeNotFound, nil, "no OAuth configuration found")
	}

	if mcpServer.UserSessionIssuerID.Valid {
		endpoint, err := s.BuildResolvedMcpEndpointForServer(ctx, logger, mcpEndpoint, mcpServer, routeBase)
		if err != nil {
			return fmt.Errorf("build resolved mcp endpoint: %w", err)
		}
		return s.ServeGetProtectedResource(w, r, endpoint)
	}

	switch {
	case mcpServer.RemoteMcpServerID.Valid:
		return oops.E(oops.CodeNotFound, nil, "no OAuth configuration found")
	case mcpServer.TunneledMcpServerID.Valid:
		return oops.E(oops.CodeNotFound, nil, "no OAuth configuration found")
	case mcpServer.ToolsetID.Valid:
		toolset, err := s.loadToolsetForServer(ctx, logger, mcpServer.ToolsetID.UUID, mcpEndpoint.ProjectID)
		if err != nil {
			return err
		}
		resourceURL, err := url.JoinPath(s.BaseURLForRequest(r), routeBase.String(), mcpEndpoint.Slug)
		if err != nil {
			return oops.E(oops.CodeUnexpected, err, "build resource URL").LogError(ctx, logger)
		}
		return s.serveLegacyToolsetProtectedResource(ctx, w, r, logger, toolset, resourceURL)
	default:
		return oops.E(oops.CodeUnexpected, nil, "mcp server has no backend configured").LogError(ctx, logger)
	}
}

// ServeWellKnownAuthorizationServerForServer serves RFC 8414
// authorization-server metadata for an already-resolved (mcp_endpoint,
// mcp_server) pair. Shared per-backend dispatch with the same backend
// semantics as [Service.ServeWellKnownProtectedResourceForServer].
func (s *Service) ServeWellKnownAuthorizationServerForServer(
	w http.ResponseWriter,
	r *http.Request,
	logger *slog.Logger,
	mcpEndpoint *mcpendpoints_repo.McpEndpoint,
	mcpServer *mcpservers_repo.McpServer,
	routeBase mcproute.Base,
) error {
	ctx := r.Context()

	if isTunneledPublic(mcpServer) {
		return oops.E(oops.CodeNotFound, nil, "no OAuth configuration found")
	}

	if mcpServer.UserSessionIssuerID.Valid {
		endpoint, err := s.BuildResolvedMcpEndpointForServer(ctx, logger, mcpEndpoint, mcpServer, routeBase)
		if err != nil {
			return fmt.Errorf("build resolved mcp endpoint: %w", err)
		}
		return s.ServeGetAuthorizationServer(w, r, endpoint)
	}

	switch {
	case mcpServer.RemoteMcpServerID.Valid:
		return oops.E(oops.CodeNotFound, nil, "no OAuth configuration found")
	case mcpServer.TunneledMcpServerID.Valid:
		return oops.E(oops.CodeNotFound, nil, "no OAuth configuration found")
	case mcpServer.ToolsetID.Valid:
		toolset, err := s.loadToolsetForServer(ctx, logger, mcpServer.ToolsetID.UUID, mcpEndpoint.ProjectID)
		if err != nil {
			return err
		}
		// The OAuth slug and the resource URL are both keyed on the endpoint
		// the request arrived at, so a hosted server can carry several
		// endpoints. The
		// resource URL mirrors ServeWellKnownProtectedResourceForServer so the
		// served issuer matches the protected-resource metadata's
		// authorization_servers entry.
		oauthSlug := mcpEndpoint.Slug
		resourceURL, err := url.JoinPath(s.BaseURLForRequest(r), routeBase.String(), mcpEndpoint.Slug)
		if err != nil {
			return oops.E(oops.CodeUnexpected, err, "build resource URL").LogError(ctx, logger)
		}
		return s.serveLegacyToolsetAuthorizationServer(ctx, w, r, logger, toolset, oauthSlug, resourceURL)
	default:
		return oops.E(oops.CodeUnexpected, nil, "mcp server has no backend configured").LogError(ctx, logger)
	}
}

// loadToolsetForServer loads the toolset a toolset-backed mcp_server points
// at, mapping a missing row to 404. Shared by the toolset-backed branch of
// both well-known dispatchers.
func (s *Service) loadToolsetForServer(ctx context.Context, logger *slog.Logger, toolsetID, projectID uuid.UUID) (*toolsets_repo.Toolset, error) {
	toolset, err := toolsets_repo.New(s.db).GetToolsetByIDAndProject(ctx, toolsets_repo.GetToolsetByIDAndProjectParams{
		ID:        toolsetID,
		ProjectID: projectID,
	})
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return nil, oops.E(oops.CodeNotFound, err, "toolset not found")
	case err != nil:
		return nil, oops.E(oops.CodeUnexpected, err, "load toolset").LogError(ctx, logger)
	}
	return &toolset, nil
}

// serveLegacyToolsetProtectedResource resolves and writes RFC 9728
// protected-resource metadata for a toolset via the legacy wellknown
// resolver. A nil result means the toolset carries no OAuth configuration —
// 404. resourceURL is emitted verbatim as `resource`; metadata-based
// configurations also use it in `authorization_servers`, while issuer-based
// configurations advertise their stored provider issuer.
func (s *Service) serveLegacyToolsetProtectedResource(ctx context.Context, w http.ResponseWriter, r *http.Request, logger *slog.Logger, toolset *toolsets_repo.Toolset, resourceURL string) error {
	metadata, err := wellknown.ResolveOAuthProtectedResourceFromToolset(ctx, logger, s.db, &s.toolsetCache, toolset, resourceURL)
	if err != nil {
		return oops.E(oops.CodeUnexpected, err, "failed to resolve OAuth protected resource metadata").LogError(ctx, logger)
	}
	if metadata == nil {
		return oops.E(oops.CodeNotFound, nil, "no OAuth configuration found")
	}
	return writeOAuthProtectedResourceMetadataResponse(ctx, logger, w, r, metadata)
}

// serveLegacyToolsetAuthorizationServer resolves and writes RFC 8414
// authorization-server metadata for a toolset via the legacy wellknown
// resolver, dispatching the proxy variant through a reverse proxy. A nil
// result means the toolset carries no OAuth configuration — 404. oauthSlug
// keys the emitted issuer / endpoint URLs onto the legacy /oauth/{slug}
// surface.
func (s *Service) serveLegacyToolsetAuthorizationServer(ctx context.Context, w http.ResponseWriter, r *http.Request, logger *slog.Logger, toolset *toolsets_repo.Toolset, oauthSlug, resourceURL string) error {
	// Only a toolset with no inbound session issuer reaches this path. Its
	// metadata describes the legacy OAuth configuration (an external
	// authorization server), and it has no issuer to set
	// use_authentication_host on, so the authentication host never serves it.
	// A toolset gated by an inbound session issuer is served through
	// ServeGetAuthorizationServer like every other backend.
	if OnAuthenticationHost(ctx) {
		return oops.E(oops.CodeNotFound, nil, "no OAuth configuration found")
	}
	result, err := wellknown.ResolveOAuthServerMetadataFromToolset(ctx, logger, s.db, s.oauthRepo, &s.toolsetCache, toolset, s.BaseURLForRequest(r), oauthSlug, resourceURL)
	if err != nil {
		return oops.E(oops.CodeUnexpected, err, "failed to resolve OAuth server metadata").LogError(ctx, logger)
	}
	if result == nil {
		return oops.E(oops.CodeNotFound, nil, "no OAuth configuration found")
	}

	return writeOAuthServerMetadataResponse(ctx, logger, w, r, result)
}

// ServeGetProtectedResource is the post-resolution entry point for the
// RFC 9728 protected-resource metadata response, called by
// HandleGetProtectedResource after slug resolution. Emits the issuer-gated metadata shape.
func (s *Service) ServeGetProtectedResource(w http.ResponseWriter, r *http.Request, endpoint *ResolvedMcpEndpoint) error {
	ctx := r.Context()
	baseURL := s.BaseURLForRequest(r)
	resource, err := endpoint.RootURL(baseURL)
	if err != nil {
		return oops.E(oops.CodeUnexpected, err, "build resource URL").LogError(ctx, s.logger)
	}
	issuer, err := s.protectedResourceAuthorizationServer(ctx, endpoint, baseURL)
	if err != nil {
		return oops.E(oops.CodeUnexpected, err, "build authorization server issuer").LogError(ctx, s.logger)
	}
	return writeJSONMetadata(ctx, w, r, s.logger, oauthProtectedResourceMetadata{
		Resource:               resource,
		AuthorizationServers:   []string{issuer},
		ScopesSupported:        issuerGateScopesSupported,
		BearerMethodsSupported: supportedBearerMethods,
	})
}

// ServeGetAuthorizationServer is the post-resolution entry point for the
// RFC 8414 authorization-server metadata response, called by
// HandleGetAuthorizationServer after slug resolution. Emits the issuer-gated
// metadata shape.
func (s *Service) ServeGetAuthorizationServer(w http.ResponseWriter, r *http.Request, endpoint *ResolvedMcpEndpoint) error {
	ctx := r.Context()
	// The document's registration_endpoint depends on the issuer's stored
	// DCR mode, which an unstamped endpoint reads as NULL and so as enabled.
	// Refusing is safer than advertising: metadata is cacheable, a 500 is
	// retried.
	if !endpoint.issuerStamped {
		return oops.E(oops.CodeUnexpected, nil, "authorization server metadata requested for an endpoint without its issuer policy").LogError(ctx, endpoint.LogWith(s.logger))
	}
	baseURL := s.BaseURLForRequest(r)
	if s.servesMCPHostIssuer(ctx, endpoint, baseURL) {
		return s.serveMCPHostIssuerMetadata(w, r, endpoint, baseURL)
	}
	if !s.arrivedAtAuthorizationServer(ctx, endpoint, baseURL) {
		return oops.E(oops.CodeNotFound, nil, "authorization server metadata is served on the issuer's host")
	}
	urls, err := endpoint.AuthorizationServerURLs(s.authorizationServerBaseURL(endpoint, baseURL))
	if err != nil {
		return oops.E(oops.CodeUnexpected, err, "build OAuth server URLs").LogError(ctx, s.logger)
	}
	grantTypes := []string{
		oauthwire.GrantTypeAuthorizationCode,
		oauthwire.GrantTypeRefreshToken,
	}
	if s.assistantWorkloadTokens != nil && !endpoint.gatewayKind().derived() {
		grantTypes = append(grantTypes, "client_credentials")
	}
	var grantProfiles []string
	idJAGAdvertised := false
	if endpoint.idJAGConfigured {
		// Fails closed: clients cache metadata, so omitting the grant on a transient error would outlive it.
		idJAGAdvertised, err = s.idJAGAdvertised(ctx, endpoint.LogWith(s.logger), endpoint.OrganizationID, endpoint.UserSessionIssuerID, endpoint.CIMDAdmissionModeRaw)
		if err != nil {
			return oops.E(oops.CodeUnexpected, err, "load authorization server capabilities").LogError(ctx, s.logger)
		}
	}
	if idJAGAdvertised {
		grantTypes = append(grantTypes, oauthwire.GrantTypeJWTBearer)
		grantProfiles = []string{oauthwire.GrantProfileIDJAG}
	}
	if !slices.Contains(grantTypes, oauthwire.GrantTypeJWTBearer) && s.workloadAssertionGrantAdvertised(endpoint) {
		grantTypes = append(grantTypes, oauthwire.GrantTypeJWTBearer)
	}
	return writeJSONMetadata(ctx, w, r, s.logger, s.authorizationServerMetadata(ctx, endpoint.LogWith(s.logger), urls, endpoint.clientAdmission(), grantTypes, grantProfiles))
}

// serveMCPHostIssuerMetadata serves, on the MCP host, the RFC 8414 document of
// an endpoint whose issuer announces the authentication host, under the issuer
// the MCP host announced before the issuer opted in: the endpoint's root on the
// MCP host. Clients that signed in before then recorded that issuer, and
// rediscover it to refresh, so without this document they cannot refresh or
// tell that they must sign in again. RFC 8414 §3.3 requires the document's
// issuer to match the URL it was retrieved from, so it is the MCP host root.
// Its token and revocation endpoints are on the MCP host because only there
// do client assertions signed for that issuer authenticate. Registration is
// served there too, and authorization moves the browser to the authentication
// host.
//
// It advertises only the authorization code and refresh token grants. The
// assertion grants (JWT bearer, ID-JAG and client credentials) check their
// audience against the authentication host issuer, so a client signing for
// this document's issuer would be refused.
//
// An authorization a client starts from this document finishes on the
// authentication host, whose authorization response carries the authentication
// host issuer. A client enforcing RFC 9207 refuses that response as a mix-up,
// so such a client can refresh through this document but cannot sign in again
// through it. The authorization endpoint is still advertised because common
// MCP clients refuse a document without one, which would leave them unable to
// refresh at all.
//
// Every issuer that turns on use_authentication_host, and every MCP server
// moved onto one, leaves clients holding the MCP host issuer, so this document
// is needed for as long as issuers can still turn it on. Once every issuer has
// it on and request logs show clients no longer use the MCP host issuer for
// these servers (fetching this document, refreshing or revoking at the MCP
// host token and revocation endpoints, or signing assertions for the issuer
// alias), it and the alias can be removed. Clients can cache this document,
// so its fetches alone do not show that.
func (s *Service) serveMCPHostIssuerMetadata(w http.ResponseWriter, r *http.Request, endpoint *ResolvedMcpEndpoint, baseURL string) error {
	ctx := r.Context()
	urls, err := endpoint.AuthorizationServerURLs(baseURL)
	if err != nil {
		return oops.E(oops.CodeUnexpected, err, "build OAuth server URLs").LogError(ctx, s.logger)
	}
	grantTypes := []string{
		oauthwire.GrantTypeAuthorizationCode,
		oauthwire.GrantTypeRefreshToken,
	}
	return writeJSONMetadata(ctx, w, r, s.logger, s.authorizationServerMetadata(ctx, endpoint.LogWith(s.logger), urls, endpoint.clientAdmission(), grantTypes, nil))
}

// issuerClientAdmission is an issuer's stored client admission modes, carried
// verbatim so that admission.ResolveMode and dcr.ResolveMode decide what each
// means. Named fields keep the two nullable texts from being swapped where an
// RFC 8414 document is built.
type issuerClientAdmission struct {
	// cimdModeRaw is client_id_metadata_admission_mode.
	cimdModeRaw pgtype.Text

	// dcrModeRaw is dynamic_client_registration_admission_mode.
	dcrModeRaw pgtype.Text
}

// clientAdmission is the stamped issuer's stored client admission modes.
func (e *ResolvedMcpEndpoint) clientAdmission() issuerClientAdmission {
	return issuerClientAdmission{cimdModeRaw: e.CIMDAdmissionModeRaw, dcrModeRaw: e.dcrAdmissionModeRaw}
}

// authorizationServerMetadata builds an RFC 8414 metadata document for an
// authorization server at urls, whose issuer has the stored client admission
// modes clientAdmission and which supports grantTypes. logger carries the
// issuer, for the line an unrecognized stored mode writes.
func (s *Service) authorizationServerMetadata(ctx context.Context, logger *slog.Logger, urls AuthorizationServerURLs, clientAdmission issuerClientAdmission, grantTypes, grantProfiles []string) oauthAuthorizationServerMetadata {
	cimdAdmissionModeRaw := clientAdmission.cimdModeRaw
	// Advertised only when the issuer admits at least some CIMD client. A
	// `disabled` issuer omits the field: claiming support while admitting
	// nothing would steer spec-compliant clients into a guaranteed-failure
	// flow instead of letting them fall back to dynamic client registration
	// where the issuer still allows it.
	//
	// This is advisory, not a control. The response carries cache headers
	// (writeJSONMetadata), and clients typically cache authorization-server
	// metadata for their whole process lifetime, so a mode flip reaches them
	// well after the fact — some will keep attempting CIMD regardless.
	// /authorize enforcement is the actual gate.
	var cimdSupported *bool
	mode, recognized := admission.ResolveMode(cimdAdmissionModeRaw.String, cimdAdmissionModeRaw.Valid)
	if !recognized {
		logger.ErrorContext(ctx, "unrecognized cimd admission mode stored on issuer, failing closed",
			attr.SlogCIMDAdmissionMode(cimdAdmissionModeRaw.String),
		)
	}
	if mode != admission.ModeDisabled {
		cimdSupported = conv.PtrEmpty(true)
	}

	// Omitted when the issuer refuses registration. MCP clients choose how to
	// register once, at discovery, and do not fall back after a refusal: a
	// client that never sees the endpoint fails coherently or chooses CIMD,
	// while one that sees it and gets a 403 has no defined recovery. Like the
	// CIMD field, this is advisory and can lag behind cached copies; /register
	// enforcement is the gate.
	registrationEndpoint := urls.Register
	dcrMode, dcrRecognized := dcr.ResolveMode(clientAdmission.dcrModeRaw.String, clientAdmission.dcrModeRaw.Valid)
	if !dcrRecognized {
		logger.ErrorContext(ctx, "unrecognized dcr admission mode stored on issuer, failing open",
			attr.SlogDCRAdmissionMode(clientAdmission.dcrModeRaw.String),
		)
	}
	if dcrMode == dcr.ModeDisabled {
		registrationEndpoint = ""
	}
	return oauthAuthorizationServerMetadata{
		AuthorizationEndpoint:                      urls.Authorize,
		AuthorizationGrantProfilesSupported:        grantProfiles,
		AuthorizationResponseIssParameterSupported: true,
		ClientIDMetadataDocumentSupported:          cimdSupported,
		CodeChallengeMethodsSupported:              usersessions.SupportedCodeChallengeMethods,
		GrantTypesSupported:                        grantTypes,
		Issuer:                                     urls.Issuer,
		RefreshTokenExpirationTypesSupported: []string{
			"authorization",
		},
		RegistrationEndpoint:                       registrationEndpoint,
		ResponseTypesSupported:                     usersessions.SupportedResponseTypes,
		RevocationEndpoint:                         urls.Revoke,
		ScopesSupported:                            issuerGateScopesSupported,
		TokenEndpoint:                              urls.Token,
		TokenEndpointAuthMethodsSupported:          usersessions.SupportedAuthMethods,
		TokenEndpointAuthSigningAlgValuesSupported: clientAssertionSigningAlgorithms(),
	}
}

// writeJSONMetadata is the shared write path for issuer-gated metadata
// responses. Marshals the value, then commits a public, cacheable 200 (or a 304
// when the caller's If-None-Match matches).
func writeJSONMetadata(ctx context.Context, w http.ResponseWriter, r *http.Request, logger *slog.Logger, v any) error {
	body, err := json.Marshal(v)
	if err != nil {
		return oops.E(oops.CodeUnexpected, err, "marshal metadata").LogError(ctx, logger)
	}
	return httpcache.WriteCacheableJSON(ctx, w, r, logger, "application/json", metadataCacheMaxAgeSeconds, body)
}

// ServeWellKnownProtectedResourceForMetaServer serves RFC 9728
// protected-resource metadata for a meta-MCP-backed endpoint. Issuer-gated
// meta servers get Speakeasy-hosted metadata; a meta server without an issuer has
// no OAuth surface, matching the remote/tunneled arms of the generic
// dispatcher.
func (s *Service) ServeWellKnownProtectedResourceForMetaServer(
	ctx context.Context,
	w http.ResponseWriter,
	r *http.Request,
	logger *slog.Logger,
	mcpEndpoint *mcpendpoints_repo.McpEndpoint,
	metaServer *metamcp_repo.MetaMcpServer,
	routeBase mcproute.Base,
) error {
	if !metaServer.UserSessionIssuerID.Valid {
		return oops.E(oops.CodeNotFound, nil, "no OAuth configuration found for this MCP server")
	}
	endpoint, err := s.BuildResolvedMcpEndpointForMetaServer(ctx, logger, mcpEndpoint, metaServer, routeBase)
	if err != nil {
		return err
	}
	return s.ServeGetProtectedResource(w, r, endpoint)
}

// ServeWellKnownAuthorizationServerForMetaServer serves RFC 8414
// authorization-server metadata for a meta-MCP-backed endpoint, mirroring
// ServeWellKnownProtectedResourceForMetaServer's issuer semantics.
func (s *Service) ServeWellKnownAuthorizationServerForMetaServer(
	ctx context.Context,
	w http.ResponseWriter,
	r *http.Request,
	logger *slog.Logger,
	mcpEndpoint *mcpendpoints_repo.McpEndpoint,
	metaServer *metamcp_repo.MetaMcpServer,
	routeBase mcproute.Base,
) error {
	if !metaServer.UserSessionIssuerID.Valid {
		return oops.E(oops.CodeNotFound, nil, "no OAuth configuration found for this MCP server")
	}
	endpoint, err := s.BuildResolvedMcpEndpointForMetaServer(ctx, logger, mcpEndpoint, metaServer, routeBase)
	if err != nil {
		return err
	}
	return s.ServeGetAuthorizationServer(w, r, endpoint)
}
