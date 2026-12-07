// HTTP handlers of the shared authorization servers. Each resolves the issuer
// from the route, then either serves an issuer-level operation directly or
// resolves the MCP server the request is for and hands it to the same Serve*
// entry point a per-endpoint authorization server uses.

package mcp

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"

	redisCache "github.com/go-redis/cache/v9"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	goahttp "goa.design/goa/v3/http"

	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/cache"
	"github.com/speakeasy-api/gram/server/internal/mcp/mcpmetrics"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionattempts"
	"github.com/speakeasy-api/gram/server/internal/o11y"
	"github.com/speakeasy-api/gram/server/internal/oauth/wellknown"
	"github.com/speakeasy-api/gram/server/internal/oautherr"
	"github.com/speakeasy-api/gram/server/internal/oauthwire"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/usersessions"
	"github.com/speakeasy-api/gram/server/internal/usersessions/assertion/idjag"
	usersessions_repo "github.com/speakeasy-api/gram/server/internal/usersessions/repo"
)

// errSharedRefreshUnavailable means the refresh resource cannot yet be
// resolved safely: a rotation may have committed without publishing its replay.
var errSharedRefreshUnavailable = errors.New("refresh token rotation outcome is unavailable")

// sharedAuthorizationServerRoute is one route a shared authorization server
// serves.
type sharedAuthorizationServerRoute struct {
	// method is the HTTP method.
	method string

	// path is the chi route pattern, carrying the issuer id parameter.
	path string

	// handler serves the route.
	handler func(http.ResponseWriter, *http.Request) error
}

// sharedAuthorizationServerRoutes is every route a shared authorization server
// serves. RFC 8414 metadata is served at both the path-insertion location
// §3.1 defines and the path-appended location some clients request instead.
// The IdP and remote login callbacks are deployment-global and stay where they
// are. Every route is mounted on both the main mux and the authentication
// host; each answers only on the host its issuer names.
func (s *Service) sharedAuthorizationServerRoutes() []sharedAuthorizationServerRoute {
	return []sharedAuthorizationServerRoute{
		{method: http.MethodGet, path: wellknown.OAuthAuthorizationServerPath + sharedAuthorizationServerPattern, handler: s.HandleSharedAuthorizationServerMetadata},
		{method: http.MethodGet, path: sharedAuthorizationServerPattern + wellknown.OAuthAuthorizationServerPath, handler: s.HandleSharedAuthorizationServerMetadata},
		{method: http.MethodPost, path: sharedAuthorizationServerPattern + "/register", handler: s.HandleSharedRegister},
		{method: http.MethodGet, path: sharedAuthorizationServerPattern + "/authorize", handler: s.HandleSharedAuthorize},
		{method: http.MethodGet, path: sharedAuthorizationServerPattern + "/connect", handler: s.HandleSharedConsent},
		{method: http.MethodPost, path: sharedAuthorizationServerPattern + "/connect", handler: s.HandleSharedConsent},
		{method: http.MethodPost, path: sharedAuthorizationServerPattern + "/connect/remote-session", handler: s.HandleSharedConsentAction},
		{method: http.MethodPost, path: sharedAuthorizationServerPattern + "/connect/mcp", handler: s.HandleSharedConsentMCP},
		{method: http.MethodDelete, path: sharedAuthorizationServerPattern + "/connect/mcp", handler: s.HandleSharedConsentMCP},
		{method: http.MethodPost, path: sharedAuthorizationServerPattern + "/token", handler: s.HandleSharedToken},
		{method: http.MethodPost, path: sharedAuthorizationServerPattern + "/revoke", handler: s.HandleSharedRevoke},
	}
}

// attachSharedAuthorizationServers mounts the shared authorization server
// routes on mux.
func attachSharedAuthorizationServers(mux goahttp.Muxer, service *Service) {
	for _, route := range service.sharedAuthorizationServerRoutes() {
		o11y.AttachHandler(mux, route.method, route.path, oauthRouteHandler(service.logger, route.method, route.path, route.handler).ServeHTTP)
	}
}

// HandleSharedAuthorizationServerMetadata serves a shared authorization
// server's RFC 8414 metadata.
// Grant metadata describes the issuer's capabilities; each resource still
// enforces its own grant admission.
func (s *Service) HandleSharedAuthorizationServerMetadata(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	issuer, err := s.sharedIssuerForRequest(r)
	if err != nil {
		return err
	}
	if err := s.requireOrganizationServed(ctx, issuer.logger, issuer.organizationID); err != nil {
		return err
	}
	urls, err := issuer.authorizationServer.urls()
	if err != nil {
		return oops.E(oops.CodeUnexpected, err, "build OAuth server URLs").LogError(ctx, issuer.logger)
	}
	grantTypes := []string{oauthwire.GrantTypeAuthorizationCode, oauthwire.GrantTypeRefreshToken}
	if s.assistantWorkloadTokens != nil {
		grantTypes = append(grantTypes, "client_credentials")
	}
	var grantProfiles []string
	idJAGAdvertised := false
	if issuer.idJAGConfigured {
		// Fails closed for the same reason as the workload grant below.
		idJAGAdvertised, err = s.idJAGAdvertised(ctx, issuer.logger, issuer.organizationID, issuer.authorizationServer.issuerID, issuer.cimdAdmissionModeRaw)
		if err != nil {
			return oops.E(oops.CodeUnexpected, err, "load shared authorization server capabilities").LogError(ctx, issuer.logger)
		}
	}
	if idJAGAdvertised {
		grantTypes = append(grantTypes, oauthwire.GrantTypeJWTBearer)
		grantProfiles = []string{oauthwire.GrantProfileIDJAG}
	} else if s.workloadGrant != nil {
		available, err := usersessions_repo.New(s.db).HasWorkloadGrantResourceForIssuer(ctx, usersessions_repo.HasWorkloadGrantResourceForIssuerParams{
			UserSessionIssuerID: uuid.NullUUID{UUID: issuer.authorizationServer.issuerID, Valid: true},
			OrganizationID:      issuer.organizationID,
		})
		// Fails closed: metadata is cacheable and clients keep it for their
		// process lifetime, so a document that omits the grant on a transient
		// error would outlive the error. A 500 is retried instead.
		if err != nil {
			return oops.E(oops.CodeUnexpected, err, "load shared authorization server capabilities").LogError(ctx, issuer.logger)
		}
		if available {
			grantTypes = append(grantTypes, oauthwire.GrantTypeJWTBearer)
		}
	}
	clientAdmission := issuerClientAdmission{cimdModeRaw: issuer.cimdAdmissionModeRaw, dcrModeRaw: issuer.dcrAdmissionModeRaw}
	return writeJSONMetadata(ctx, w, r, issuer.logger, s.authorizationServerMetadata(ctx, issuer.logger, urls, clientAdmission, grantTypes, grantProfiles))
}

// HandleSharedRegister serves RFC 7591 dynamic client registration on a
// shared authorization server. Clients belong to the issuer, so a client
// registered here, or at any of the issuer's per-endpoint authorization
// servers, works for all of its MCP servers.
func (s *Service) HandleSharedRegister(w http.ResponseWriter, r *http.Request) error {
	issuer, err := s.sharedIssuerForRequest(r)
	if err != nil {
		s.recordRegistrationResolutionFailure(r.Context(), err, "")
		return err
	}
	if err := s.requireOrganizationServed(r.Context(), issuer.logger, issuer.organizationID); err != nil {
		s.recordRegistrationResolutionFailure(r.Context(), err, issuer.attachmentScope)
		return err
	}
	return s.serveRegister(w, r, registrationTarget{
		issuerID:             issuer.authorizationServer.issuerID,
		attachmentScope:      issuer.attachmentScope,
		allowedRedirectHosts: issuer.allowedRedirectHosts,
		dcrAdmissionModeRaw:  issuer.dcrAdmissionModeRaw,
		// sharedIssuerForRequest always reads the issuer row.
		issuerPolicyLoaded: true,
		logger:             issuer.logger,
		// A shared authorization server names no server, so a refusal has no
		// row to land on. The reason is register_ and the refusal code:
		// disabled for a policy refusal, redirect_host_denied, internal_error,
		// or the RFC 7591 error code.
		refused: func(ctx context.Context, what mcpconnectionattempts.Code, code string) {
			if what == mcpconnectionattempts.CodeRedirectHostDenied {
				code = what.String()
			}
			s.metrics.RecordConnectionRefusalWithoutRow(ctx, "register_"+code)
		},
	})
}

// HandleSharedRevoke serves RFC 7009 token revocation on a shared
// authorization server.
func (s *Service) HandleSharedRevoke(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	issuer, err := s.sharedIssuerForRequest(r)
	if err != nil {
		return tokenEndpointResolutionError(err)
	}
	urls, err := issuer.authorizationServer.urls()
	if err != nil {
		return oops.E(oops.CodeUnexpected, err, "build OAuth server URLs").LogError(ctx, issuer.logger)
	}
	return s.serveRevoke(w, r, issuer.logger, issuer.authorizationServer.issuerID, urls)
}

// HandleSharedAuthorize serves the authorization endpoint of a shared
// authorization server. The client must name the MCP server it wants with
// exactly one RFC 8707 resource indicator; the rest of the request is the
// per-endpoint authorization request, served for that server.
func (s *Service) HandleSharedAuthorize(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	issuer, err := s.sharedIssuerForRequest(r)
	if err != nil {
		return err
	}
	if err := s.requireOrganizationServed(ctx, issuer.logger, issuer.organizationID); err != nil {
		return err
	}
	resources := r.URL.Query()[oauthwire.ParamResource]
	endpoint, rejection, err := s.resolveSharedResourceIndicators(ctx, issuer.logger, issuer.authorizationServer, resources)
	if err != nil {
		return err
	}
	if rejection != sharedResourceAccepted {
		s.recordSharedResourceRejection(ctx, issuer.logger, issuer.authorizationServer.issuerID, mcpmetrics.OAuthFlowStageAuthorize, rejection, resources)
		return s.rejectSharedAuthorizeResource(w, r, issuer, rejection)
	}
	return s.ServeAuthorize(w, r, endpoint)
}

// rejectSharedAuthorizeResource answers an authorization request whose
// resource indicator was refused with invalid_target (RFC 8707 §2). It is
// Eligible callbacks must match the issuer's registrations; automatic redirects
// additionally require a loopback destination before authentication.
func (s *Service) rejectSharedAuthorizeResource(w http.ResponseWriter, r *http.Request, issuer *sharedIssuer, rejection sharedResourceRejection) error {
	ctx := r.Context()
	logger := issuer.logger
	description := sharedResourceDescription(rejection)

	req := usersessions.AuthorizationRequestFromQuery(r.URL.Query())
	req.SetDefaults()
	if err := req.ValidateRedirectableFields(); err != nil {
		return writeAuthorizeOAuthError(ctx, w, logger, http.StatusBadRequest, authorizationErrorPage(nil, req.ClientID, ""), err)
	}
	// A client_id this issuer has not registered, including a CIMD client on
	// first contact, has no redirect_uri that can be trusted yet.
	client, err := usersessions_repo.New(s.db).GetUserSessionClientByClientID(ctx, usersessions_repo.GetUserSessionClientByClientIDParams{
		UserSessionIssuerID: issuer.authorizationServer.issuerID,
		ClientID:            req.ClientID,
	})
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return writeAuthorizeError(ctx, w, logger, http.StatusBadRequest, authorizationErrorPage(nil, req.ClientID, ""), oautherr.CodeInvalidTarget, description)
	case err != nil:
		return oops.E(oops.CodeUnexpected, err, "lookup user session client").LogError(ctx, logger)
	}
	if req.ClientID == dashboardInspectClientID {
		client.RedirectUris = s.dashboardInspectRedirectURIs()
	}
	// A registered callback on a capture host gets no redirect, even one that
	// carries only an error.
	if !redirectURIMatches(&client, req.RedirectURI) || oauthwire.IsCaptureRedirectURI(req.RedirectURI) {
		return writeAuthorizeError(ctx, w, logger, http.StatusBadRequest, authorizationErrorPage(nil, req.ClientID, ""), oautherr.CodeInvalidTarget, description)
	}
	// The issuer snapshot predates the resource and client lookups, so the
	// redirect host policy is read again before the callback URL carries the
	// request's state anywhere. A failed read refuses inline.
	current, err := usersessions_repo.New(s.db).GetSharedUserSessionIssuerByID(ctx, issuer.authorizationServer.issuerID)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return writeAuthorizeError(ctx, w, logger, http.StatusBadRequest, authorizationErrorPage(nil, req.ClientID, ""), oautherr.CodeInvalidTarget, description)
	case err != nil:
		logger.ErrorContext(ctx, "reload issuer redirect policy", attr.SlogError(err))
		return writeAuthorizeError(ctx, w, logger, http.StatusBadRequest, authorizationErrorPage(nil, req.ClientID, ""), oautherr.CodeInvalidTarget, description)
	case !oauthwire.RedirectHostAllowed(current.UserSessionIssuer.AllowedRedirectHosts, req.RedirectURI):
		// The resource rejection is already recorded; this records that the
		// host policy is what kept the callback from being used.
		s.metrics.RecordConnectionRefusalWithoutRow(ctx, "authorize_"+mcpconnectionattempts.CodeRedirectHostDenied.String())
		return writeAuthorizeError(ctx, w, logger, http.StatusBadRequest, authorizationErrorPage(nil, req.ClientID, ""), oautherr.CodeInvalidTarget, description)
	}
	// The rejected resource names no server this issuer will identify, so the
	// page names only the client.
	return writePreAuthenticationAuthorizeError(ctx, w, r, logger, issuer.authorizationServer.issuer, req.RedirectURI, req.State, string(rejection),
		authorizationErrorPage(&client, req.ClientID, ""), &oauthwire.Error{Code: oautherr.CodeInvalidTarget, Description: description})
}

// sharedResourceDescription is the error_description for a refused resource
// indicator. Every reason that concerns which MCP server the resource names
// shares one description, so a client cannot learn which servers exist or
// which issuer they belong to.
func sharedResourceDescription(rejection sharedResourceRejection) string {
	switch rejection {
	case sharedResourceMissing:
		return "resource is required: name the MCP server this authorization is for"
	case sharedResourceMultiple:
		return "exactly one resource is allowed"
	case sharedResourceMismatch:
		return "resource does not match the MCP server this grant is for"
	case sharedResourceAccepted, sharedResourceMalformed, sharedResourceUnknownHost, sharedResourceNotFound, sharedResourceForeignIssuer:
		return "resource does not identify an MCP server of this authorization server"
	}
	return "resource does not identify an MCP server of this authorization server"
}

// HandleSharedConsent serves the consent page of a shared authorization
// server, for the MCP server its challenge was minted for.
func (s *Service) HandleSharedConsent(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	issuer, err := s.sharedIssuerForRequest(r)
	if err != nil {
		return err
	}
	stateID := r.URL.Query().Get("state")
	if r.Method == http.MethodPost {
		if err := parseConsentForm(w, r); err != nil {
			return oops.E(oops.CodeBadRequest, err, "failed to parse form").LogError(ctx, issuer.logger)
		}
		stateID = r.PostForm.Get("state")
	}
	endpoint, err := s.sharedChallengeEndpoint(ctx, issuer, stateID)
	if err != nil {
		return err
	}
	return s.ServeConsent(w, r, endpoint)
}

// HandleSharedConsentAction serves the consent page's remote session card
// actions on a shared authorization server.
func (s *Service) HandleSharedConsentAction(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	issuer, err := s.sharedIssuerForRequest(r)
	if err != nil {
		return err
	}
	if err := parseConsentActionForm(w, r); err != nil {
		return oops.E(oops.CodeBadRequest, err, "failed to parse form").LogError(ctx, issuer.logger)
	}
	endpoint, err := s.sharedChallengeEndpoint(ctx, issuer, r.PostForm.Get("state"))
	if err != nil {
		return err
	}
	return s.ServeConsentAction(w, r, endpoint)
}

// HandleSharedConsentMCP serves the consent page's tool inventory requests on
// a shared authorization server.
func (s *Service) HandleSharedConsentMCP(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	issuer, err := s.sharedIssuerForRequest(r)
	if err != nil {
		return err
	}
	endpoint, err := s.sharedChallengeEndpoint(ctx, issuer, r.Header.Get(consentStateHeader))
	if err != nil {
		return err
	}
	return s.ServeConsentMCP(w, r, endpoint)
}

// sharedChallengeEndpoint resolves the MCP server an in-flight challenge on a
// shared authorization server was minted for. The consent handlers re-read and
// fully validate the challenge themselves; this only finds the endpoint they
// validate it against, and refuses a challenge another authorization server
// minted.
func (s *Service) sharedChallengeEndpoint(ctx context.Context, issuer *sharedIssuer, stateID string) (*ResolvedMcpEndpoint, error) {
	if stateID == "" {
		return nil, oops.E(oops.CodeBadRequest, nil, "state is required").LogError(ctx, issuer.logger)
	}
	challenge, err := s.authnChallengeCache.Get(ctx, "authnChallenge:"+stateID)
	if err != nil {
		if errors.Is(err, redisCache.ErrCacheMiss) && issuer.authorizationServer != nil && s.accountSwitchEnabled(ctx, issuer.organizationID) {
			if switched := s.switchedChallengeError(ctx, issuer.logger, issuer.authorizationServer.issuerID, "", stateID); switched != nil {
				return nil, switched
			}
		}
		return nil, consentChallengeCacheError(ctx, issuer.logger, err)
	}
	if challenge.UserSessionIssuerID != issuer.authorizationServer.issuerID || !challenge.Endpoint.SharedAuthorizationServer {
		return nil, oops.E(oops.CodeBadRequest, nil, "authn challenge state does not match this authorization server").LogWarn(ctx, issuer.logger)
	}
	endpoint, err := s.loadResolvedMcpEndpointByRef(ctx, challenge.Endpoint)
	if errors.Is(err, errToolsetEndpointMismatch) {
		// The MCP endpoint was re-pointed at another backend mid-flow.
		return nil, oauthAuthorityError(err).LogWarn(ctx, issuer.logger)
	}
	return endpoint, err
}

// HandleSharedToken serves the token endpoint of a shared authorization
// server. Code and refresh grants resolve their resource from stored state.
// Assertion grants naming exactly one resource dispatch to that resource's
// client-authenticated ID-JAG or clientless workload handler. A clientless
// workload grant naming no resource is served for all of the issuer's MCP
// servers; an ID-JAG exchange naming none is routed by its resource claim, or
// without one to the organization gateway that signs in through this issuer.
func (s *Service) HandleSharedToken(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	issuer, err := s.sharedIssuerForRequest(r)
	if err != nil {
		return tokenEndpointResolutionError(err)
	}
	logger := issuer.logger

	r.Body = http.MaxBytesReader(w, r.Body, tokenFormMaxBytes)
	if err := r.ParseForm(); err != nil {
		return writeTokenError(ctx, w, logger, http.StatusBadRequest, oautherr.CodeInvalidRequest, "failed to parse form")
	}

	if code := oauthwire.ClientAuthenticationError(r); code == oautherr.CodeInvalidRequest {
		if grantType := r.PostForm.Get(oauthwire.ParamGrantType); grantType == oauthwire.GrantTypeJWTBearer {
			s.recordSharedIDJAGRequestRejection(ctx, logger, r, issuer.authorizationServer.issuerID, code, mcpmetrics.IDJAGRejectionClientInvalid)
		} else {
			logOAuthClientCredentialEvent(ctx, logger, r, "oauth token request rejected", "", "", grantType, code)
		}
		return writeTokenError(ctx, w, logger, http.StatusBadRequest, code, "invalid client authentication request")
	}

	var endpoint *ResolvedMcpEndpoint
	grantType := r.PostForm.Get(oauthwire.ParamGrantType)
	if grantType == "" {
		return writeTokenError(ctx, w, logger, http.StatusBadRequest, oautherr.CodeInvalidRequest, "grant_type is required")
	}
	switch grantType {
	case oauthwire.GrantTypeAuthorizationCode:
		endpoint, err = s.sharedAuthorizationCodeEndpoint(ctx, w, logger, issuer.authorizationServer.issuerID, r.PostForm.Get(oauthwire.ParamCode))
	case oauthwire.GrantTypeRefreshToken:
		endpoint, err = s.sharedRefreshTokenEndpoint(ctx, w, logger, issuer.authorizationServer, r.PostForm.Get(oauthwire.ParamRefreshToken))
	case "client_credentials", oauthwire.GrantTypeJWTBearer:
		resources := r.PostForm[oauthwire.ParamResource]
		if grantType == oauthwire.GrantTypeJWTBearer && len(resources) == 1 && resources[0] == InferenceResource && extractClientCredentials(r).clientless(r) {
			return s.handleInferenceWorkloadGrant(ctx, w, r, issuer)
		}
		if grantType == "client_credentials" && s.assistantWorkloadTokens == nil {
			return writeTokenError(ctx, w, logger, http.StatusBadRequest, oautherr.CodeUnsupportedGrantType, "unsupported grant_type")
		}
		if grantType == oauthwire.GrantTypeJWTBearer && len(resources) == 1 && extractClientCredentials(r).clientless(r) {
			if _, ok := s.platformWorkloadResource(resources[0]); ok {
				return s.handlePlatformWorkloadGrant(ctx, w, r, issuer, resources[0])
			}
		}
		if grantType == oauthwire.GrantTypeJWTBearer && len(resources) == 0 && extractClientCredentials(r).clientless(r) {
			return s.handleIssuerWorkloadAssertionGrant(ctx, w, r, issuer)
		}
		var rejection sharedResourceRejection
		claimed := false
		if grantType == oauthwire.GrantTypeJWTBearer && len(resources) == 0 {
			assertion := r.PostForm.Get(oauthwire.ParamAssertion)
			if assertion == "" {
				s.recordSharedIDJAGRequestRejection(ctx, logger, r, issuer.authorizationServer.issuerID, "missing_assertion", mcpmetrics.IDJAGRejectionInvalidRequest)
				return writeTokenError(ctx, w, logger, http.StatusBadRequest, oautherr.CodeInvalidRequest, "assertion is required")
			}
			// Read unverified only to choose the server; Validate binds it (ID-JAG draft resource claim).
			resource, ok, claimErr := idjag.UnverifiedResource(assertion)
			if idjag.ReasonOf(claimErr) == idjag.ReasonMalformed {
				s.recordSharedIDJAGAssertionRejection(ctx, logger, issuer.authorizationServer.issuerID, claimErr)
				return writeTokenError(ctx, w, logger, http.StatusBadRequest, oautherr.CodeInvalidGrant, "assertion is invalid")
			}
			if ok {
				resources, claimed = []string{resource}, true
				if claimErr != nil {
					rejection = sharedResourceMalformed
				}
			} else {
				// RFC 8707 §2: with no resource, the AS MAY use a pre-defined default resource.
				var gatewayResource string
				endpoint, gatewayResource, err = s.sharedOrganizationGatewayResource(ctx, logger, issuer)
				if err != nil {
					return oops.E(oops.CodeUnexpected, err, "resolve organization gateway for ID-JAG").LogError(ctx, logger)
				}
				if endpoint != nil {
					// Indicated, so the gateway is bound exactly as if the request had named it.
					r.PostForm[oauthwire.ParamResource] = []string{gatewayResource}
				}
			}
		}
		if rejection == sharedResourceAccepted && endpoint == nil {
			endpoint, rejection, err = s.resolveSharedResourceIndicators(ctx, logger, issuer.authorizationServer, resources)
			if err != nil {
				return err
			}
		}
		if rejection != sharedResourceAccepted {
			switch {
			case grantType == oauthwire.GrantTypeJWTBearer && rejection == sharedResourceMissing:
				s.recordSharedIDJAGResourceRejection(ctx, logger, issuer.authorizationServer.issuerID, rejection, resources, mcpmetrics.IDJAGRejectionFromValidator(idjag.ReasonResourceNotIndicated))
			case claimed:
				s.recordSharedIDJAGResourceRejection(ctx, logger, issuer.authorizationServer.issuerID, rejection, resources, mcpmetrics.IDJAGRejectionResourceMismatch)
			default:
				s.recordSharedResourceRejection(ctx, logger, issuer.authorizationServer.issuerID, mcpmetrics.OAuthFlowStageToken, rejection, resources)
				if grantType == oauthwire.GrantTypeJWTBearer {
					s.metrics.RecordConnectionRefusalWithoutRow(ctx, "token_resource_mismatch")
				}
			}
			// A resource claim the request did not name makes the assertion
			// invalid, not the request's target (RFC 7523 §3.1).
			if claimed {
				return writeTokenError(ctx, w, logger, http.StatusBadRequest, oautherr.CodeInvalidGrant, "assertion resource does not identify an MCP server of this authorization server")
			}
			return writeTokenError(ctx, w, logger, http.StatusBadRequest, oautherr.CodeInvalidTarget, sharedResourceDescription(rejection))
		}
	default:
		creds := extractClientCredentials(r)
		clientID, _ := resolvePresentedClientID(creds)
		logOAuthClientCredentialEvent(ctx, logger, r, "oauth token request rejected", clientID, creds.method, grantType, oautherr.CodeUnsupportedGrantType)
		return writeTokenError(ctx, w, logger, http.StatusBadRequest, oautherr.CodeUnsupportedGrantType, "unsupported grant_type")
	}
	if endpoint == nil {
		return err
	}

	return s.ServeToken(w, r, endpoint)
}

// sharedAuthorizationCodeEndpoint resolves the MCP server an authorization
// code was minted for, from the challenge reference the code carries. It
// returns nil once it has written a refusal, with the result of writing it.
// The code is only read here; the grant handler consumes it.
func (s *Service) sharedAuthorizationCodeEndpoint(ctx context.Context, w http.ResponseWriter, logger *slog.Logger, issuerID uuid.UUID, code string) (*ResolvedMcpEndpoint, error) {
	if code == "" {
		return nil, writeTokenError(ctx, w, logger, http.StatusBadRequest, oautherr.CodeInvalidRequest, "code is required")
	}
	grant, err := s.userSessionGrantCache.Get(ctx, userSessionGrantCacheKey(issuerID, code, strings.HasPrefix(code, agentAuthorizationCodePrefix)))
	if err != nil || grant.Endpoint == nil || !grant.Endpoint.SharedAuthorizationServer {
		return nil, writeTokenError(ctx, w, logger, http.StatusBadRequest, oautherr.CodeInvalidGrant, "code not found or expired")
	}
	endpoint, err := s.loadResolvedMcpEndpointByRef(ctx, *grant.Endpoint)
	if err != nil {
		// Gone, or re-pointed at another backend mid-flow: either way the code
		// no longer names a server it can be redeemed for.
		var shareable *oops.ShareableError
		if errors.Is(err, errToolsetEndpointMismatch) || (errors.As(err, &shareable) && shareable.Code == oops.CodeNotFound) {
			return nil, writeTokenError(ctx, w, logger, http.StatusBadRequest, oautherr.CodeInvalidGrant, "code not found or expired")
		}
		return nil, err
	}
	return endpoint, nil
}

// sharedRefreshTokenEndpoint resolves the MCP server a refresh token's session
// is bound to, from the resource recorded on the session. It returns nil once
// it has written a refusal, with the result of writing it. The refresh token
// is only read here; the grant handler rotates it.
func (s *Service) sharedRefreshTokenEndpoint(ctx context.Context, w http.ResponseWriter, logger *slog.Logger, authorizationServer *sharedAuthorizationServer, refreshToken string) (*ResolvedMcpEndpoint, error) {
	if refreshToken == "" {
		return nil, writeTokenError(ctx, w, logger, http.StatusBadRequest, oautherr.CodeInvalidRequest, "refresh_token is required")
	}
	resource, err := s.sharedRefreshTokenResource(ctx, authorizationServer.issuerID, sha256Hex(refreshToken))
	if errors.Is(err, errSharedRefreshUnavailable) {
		logger.WarnContext(ctx, "shared refresh resource lookup unavailable", attr.SlogError(err))
		return nil, writeTokenError(ctx, w, logger, http.StatusServiceUnavailable, oautherr.CodeTemporarilyUnavailable, "refresh token rotation outcome is unavailable; retry")
	}
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "load refresh token resource").LogError(ctx, logger)
	}
	if resource == "" {
		// No session, or one a per-endpoint authorization server minted: it is
		// refreshed there, never here.
		return nil, writeTokenError(ctx, w, logger, http.StatusBadRequest, oautherr.CodeInvalidGrant, "refresh_token is unknown or already used")
	}
	endpoint, rejection, err := s.resolveSharedResource(ctx, logger, authorizationServer, resource)
	if err != nil {
		return nil, err
	}
	if rejection != sharedResourceAccepted {
		s.recordSharedResourceRejection(ctx, logger, authorizationServer.issuerID, mcpmetrics.OAuthFlowStageToken, rejection, []string{resource})
		return nil, writeTokenError(ctx, w, logger, http.StatusBadRequest, oautherr.CodeInvalidGrant, "the MCP server this refresh_token is for is no longer available")
	}
	return endpoint, nil
}

// sharedRefreshTokenResource is the resource the session of a refresh token
// is bound to, or "" when there is none. A live session answers from its row.
// A refresh token rotated moments ago has no live row, and answers from its
// rotation's replay entry instead, so a concurrent refresh still reaches the
// replay the grant handler serves it.
func (s *Service) sharedRefreshTokenResource(ctx context.Context, issuerID uuid.UUID, refreshTokenHash string) (string, error) {
	session, err := usersessions_repo.New(s.db).GetUserSessionByRefreshTokenHash(ctx, usersessions_repo.GetUserSessionByRefreshTokenHashParams{
		UserSessionIssuerID: issuerID,
		RefreshTokenHash:    refreshTokenHash,
	})
	switch {
	case err == nil:
		return session.Resource.String, nil
	case !errors.Is(err, pgx.ErrNoRows):
		return "", fmt.Errorf("load refresh token session: %w", err)
	}

	replayKey := refreshTokenReplayKey(issuerID, refreshTokenHash)
	replay, err := s.userSessionRefreshReplayCache.Get(ctx, replayKey)
	if errors.Is(err, redisCache.ErrCacheMiss) {
		// A rotation deletes the old row before publishing its replay. Only
		// an owned lease plus a second cache miss proves no winner is still
		// publishing; otherwise the caller must retry, not discard its token.
		leases, ok := s.userSessionRefreshReplayCoordination.(cache.LeaseCache)
		if !ok {
			return "", errSharedRefreshUnavailable
		}
		owner, ownerErr := generateOpaqueToken()
		if ownerErr != nil {
			return "", fmt.Errorf("generate shared refresh lookup lease owner: %w", ownerErr)
		}
		lockKey := "lock:" + replayKey
		acquired, leaseErr := leases.AcquireLease(ctx, lockKey, owner, refreshTokenReplayGracePeriod)
		if leaseErr != nil {
			return "", fmt.Errorf("%w: acquire lookup lease: %w", errSharedRefreshUnavailable, leaseErr)
		}
		if acquired {
			defer s.releaseRefreshTokenReplayLock(ctx, lockKey, owner, s.logger)
		}
		// The winner may have published between the first miss and the lease
		// check. Adopt its resource even if it has not released the lease yet.
		replay, err = s.userSessionRefreshReplayCache.Get(ctx, replayKey)
		if errors.Is(err, redisCache.ErrCacheMiss) {
			if acquired {
				return "", nil
			}
			return "", errSharedRefreshUnavailable
		}
	}
	if err != nil {
		return "", fmt.Errorf("%w: read replay: %w", errSharedRefreshUnavailable, err)
	}
	payload, err := s.decodeRefreshTokenReplay(replay, replayKey)
	if err != nil {
		return "", fmt.Errorf("decode refresh token replay: %w", err)
	}
	return payload.Resource, nil
}
