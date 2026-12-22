//nolint:exhaustruct_v5 // Dynamic registration responses intentionally omit optional expiration values.
package remotesessions

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/constants"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/guardian"
	"github.com/speakeasy-api/gram/server/internal/mcp/tunnelrouting"
	"github.com/speakeasy-api/gram/server/internal/o11y"
	"github.com/speakeasy-api/gram/server/internal/oauth/registration"
	"github.com/speakeasy-api/gram/server/internal/oauthwire"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/clientsecrets"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/repo"
	"github.com/speakeasy-api/gram/server/internal/urls"
	"goa.design/goa/v3/security"
)

// proxyRegisterMaxBodyBytes caps both the inbound request body and the upstream
// DCR response read at 10 MiB.
const proxyRegisterMaxBodyBytes int64 = 10 * 1024 * 1024

var ErrInvalidDynamicClientRegistrationEndpoint = errors.New("invalid dynamic client registration endpoint")

type ProxyRegisterRequest struct {
	// The dashboard may select a saved project issuer. Its headers are only
	// available to a registration at that issuer's stored endpoint.
	RemoteSessionIssuerID *string `json:"remote_session_issuer_id,omitempty"`

	RegistrationEndpoint    string  `json:"registration_endpoint"`
	Scope                   *string `json:"scope,omitempty"`
	TokenEndpointAuthMethod *string `json:"token_endpoint_auth_method,omitempty"`

	// TunneledMcpServerID routes the registration POST through an MCP tunnel
	// instead of dialing the registration endpoint from cloud egress, for
	// authorization servers inside a customer network. Platform admins only;
	// the handler rejects it for everyone else. Callers use the tunnel bound to
	// the outbound session issuer they are registering.
	TunneledMcpServerID *string `json:"tunneled_mcp_server_id,omitempty"`
}

// ProxyRegisterResponse is what a dynamic registration produced. The wire form
// carries the issuer's issuance and expiry stamps as RFC 3339 strings so the
// dashboard can hand them back on the create call; the timestamp fields are
// the same values for server-side callers that persist the client directly.
type ProxyRegisterResponse struct {
	ClientID                string             `json:"client_id"`
	ClientSecret            string             `json:"client_secret,omitempty"`
	ClientIDIssuedAt        pgtype.Timestamptz `json:"-"`
	ClientSecretExpiresAt   pgtype.Timestamptz `json:"-"`
	TokenEndpointAuthMethod string             `json:"token_endpoint_auth_method,omitempty"`
	// ClientIDIssuedAtRFC3339 and ClientSecretExpiresAtRFC3339 are the wire
	// renderings of the timestamp fields; empty when the issuer reported none.
	ClientIDIssuedAtRFC3339      string `json:"client_id_issued_at,omitempty"`
	ClientSecretExpiresAtRFC3339 string `json:"client_secret_expires_at,omitempty"`
}

// DynamicClientRegistrationError is retained as the remotesessions-facing name
// for the shared automatic registration HTTP error.
type DynamicClientRegistrationError = registration.HTTPError

// DCRRequest is the RFC 7591 Dynamic Client Registration request Speakeasy sends to
// an outbound provider on the caller's behalf.
type DCRRequest struct {
	RedirectURIs            []string `json:"redirect_uris"`
	TokenEndpointAuthMethod string   `json:"token_endpoint_auth_method,omitempty"`
	GrantTypes              []string `json:"grant_types"`
	ResponseTypes           []string `json:"response_types"`
	ClientName              string   `json:"client_name"`
	ClientURI               string   `json:"client_uri,omitempty"`
	Scope                   string   `json:"scope,omitempty"`
}

// DCRResponse is the subset of the RFC 7591 registration response Speakeasy reads.
type DCRResponse struct {
	ClientID                string   `json:"client_id"`
	ClientSecret            string   `json:"client_secret,omitempty"`
	ClientIDIssuedAt        int64    `json:"client_id_issued_at,omitempty"`
	ClientSecretExpiresAt   int64    `json:"client_secret_expires_at,omitempty"`
	RedirectURIs            []string `json:"redirect_uris,omitempty"`
	TokenEndpointAuthMethod string   `json:"token_endpoint_auth_method,omitempty"`
	GrantTypes              []string `json:"grant_types,omitempty"`
	ResponseTypes           []string `json:"response_types,omitempty"`
	ClientName              string   `json:"client_name,omitempty"`
}

// parseDynamicClientRegistrationEndpoint returns the registration endpoint,
// or ErrInvalidDynamicClientRegistrationEndpoint unless it is an absolute
// HTTPS URL with a host, or a loopback URL.
func parseDynamicClientRegistrationEndpoint(raw string) (*url.URL, error) {
	if !urls.IsAbsoluteHTTPSOrLoopback(raw) {
		return nil, ErrInvalidDynamicClientRegistrationEndpoint
	}
	endpoint, err := url.Parse(raw)
	if err != nil || endpoint.Host == "" {
		return nil, ErrInvalidDynamicClientRegistrationEndpoint
	}

	return endpoint, nil
}

// RegisterDynamicClient performs Dynamic Client Registration against an
// outbound provider. Trusted server-side callers use it when the provider and
// registration endpoint were discovered from a persisted resource, never from
// an MCP or browser input. The returned secret is transient and callers must
// encrypt it before persistence without returning or logging it.
//
// When request carries a TunneledMcpServerID the POST rides that MCP tunnel
// (tunnels must be non-nil); authorization of the parameter is the caller's
// responsibility. Callers that never set it may pass a nil tunnels.
//
// callbackOrigin is the origin of the redirect_uri registered for the client.
// The client row that stores the result must resolve to the same origin.
func RegisterDynamicClient(ctx context.Context, policy *guardian.Policy, tunnels *tunnelrouting.HTTPClient, callbackOrigin *url.URL, request ProxyRegisterRequest, telemetry registration.Recorder) (ProxyRegisterResponse, error) {
	var none issuerHeaders
	return registerDynamicClient(ctx, policy, tunnels, callbackOrigin, request, telemetry, none)
}

func registerDynamicClient(ctx context.Context, policy *guardian.Policy, tunnels *tunnelrouting.HTTPClient, callbackOrigin *url.URL, request ProxyRegisterRequest, telemetry registration.Recorder, headers issuerHeaders) (ProxyRegisterResponse, error) {
	if policy == nil || callbackOrigin == nil {
		return ProxyRegisterResponse{}, fmt.Errorf("dynamic client registration is not configured")
	}

	// The response carries a client secret, so the endpoint must be HTTPS,
	// with the RFC 8252 loopback exception for local development and tests
	// (guardian's egress policy blocks loopback in production regardless).
	// This is the one choke point for both the dashboard's proxy registration
	// and the rotator's re-registration, which posts under the system
	// principal to whatever endpoint the issuer row carries.
	endpoint, err := parseDynamicClientRegistrationEndpoint(request.RegistrationEndpoint)
	if err != nil {
		return ProxyRegisterResponse{}, err
	}
	recordFailure := func(err error) {
		// ctx is the caller's; upstreamCtx below carries our own 30s budget. A
		// live ctx means the deadline that expired was ours, which is an
		// upstream timeout worth recording. An expired ctx is the caller
		// giving up, which is not.
		if telemetry != nil && ctx.Err() == nil && !errors.Is(err, context.Canceled) {
			telemetry.RecordFailure(ctx, registration.MethodDCR, registration.ClassifyDCR(err))
		}
	}

	origin := callbackOrigin.String()
	// Register only the callback used by new clients. Successful rotation
	// clears legacy_callback_url before authorizing with the replacement.
	redirectURIs := []string{RemoteLoginCallbackURL(callbackOrigin)}

	dcrReq := DCRRequest{
		RedirectURIs:            redirectURIs,
		TokenEndpointAuthMethod: conv.PtrValOr(request.TokenEndpointAuthMethod, ""),
		GrantTypes:              []string{"authorization_code", "refresh_token"},
		ResponseTypes:           []string{"code"},
		ClientName:              "Speakeasy",
		ClientURI:               origin,
		Scope:                   conv.PtrValOr(request.Scope, ""),
	}

	body, err := json.Marshal(dcrReq)
	if err != nil {
		return ProxyRegisterResponse{}, fmt.Errorf("marshal DCR request: %w", err)
	}

	upstreamCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()

	httpReq, err := http.NewRequestWithContext(upstreamCtx, http.MethodPost, endpoint.String(), bytes.NewReader(body))
	if err != nil {
		return ProxyRegisterResponse{}, fmt.Errorf("create DCR request: %w", err)
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Accept", "application/json")

	// Dynamic registration may return a client secret. Never follow a redirect:
	// a provider-controlled redirect could resend the registration request to a
	// different origin or downgrade transport security before the secret can be
	// encrypted by the caller. (The tunnel transport below refuses redirects
	// the same way.)
	httpClient := policy.Client()
	httpClient.CheckRedirect = func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}
	var tunnel uuid.NullUUID
	if tunnelID := conv.PtrValOr(request.TunneledMcpServerID, ""); tunnelID != "" {
		parsed, perr := uuid.Parse(tunnelID)
		if perr != nil {
			return ProxyRegisterResponse{}, fmt.Errorf("parse tunneled_mcp_server_id: %w", perr)
		}
		tunnel = uuid.NullUUID{UUID: parsed, Valid: true}
	}
	doer, err := upstreamHTTPDoer(httpClient, tunnels, tunnel, headers)
	if err != nil {
		return ProxyRegisterResponse{}, fmt.Errorf("select tunnel transport for registration: %w", err)
	}
	resp, err := doer.Do(httpReq)
	if err != nil {
		reachErr := fmt.Errorf("reach registration endpoint: %w", err)
		recordFailure(reachErr)
		return ProxyRegisterResponse{}, reachErr
	}
	defer o11y.NoLogDefer(func() error { return resp.Body.Close() })

	respBody, err := io.ReadAll(io.LimitReader(resp.Body, proxyRegisterMaxBodyBytes))
	if err != nil {
		readErr := fmt.Errorf("read DCR response: %w", err)
		recordFailure(readErr)
		return ProxyRegisterResponse{}, readErr
	}
	if resp.StatusCode >= http.StatusOK && resp.StatusCode < http.StatusMultipleChoices && resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusCreated {
		invalidErr := &registration.InvalidSuccessResponseError{Err: fmt.Errorf("unsupported DCR success status %d", resp.StatusCode), StatusCode: resp.StatusCode}
		recordFailure(invalidErr)
		return ProxyRegisterResponse{}, invalidErr
	}
	if resp.StatusCode >= http.StatusMultipleChoices && resp.StatusCode < http.StatusBadRequest {
		httpErr := &registration.HTTPError{StatusCode: resp.StatusCode, ProviderMessage: registration.SanitizeProviderMessage(dcrErrorDetail(respBody))}
		recordFailure(httpErr)
		return ProxyRegisterResponse{}, httpErr
	}
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusCreated {
		httpErr := &registration.HTTPError{StatusCode: resp.StatusCode, ProviderMessage: registration.SanitizeProviderMessage(dcrErrorDetail(respBody))}
		recordFailure(httpErr)
		return ProxyRegisterResponse{}, httpErr
	}

	var dcrResp DCRResponse
	if err := json.Unmarshal(respBody, &dcrResp); err != nil {
		invalidErr := &registration.InvalidSuccessResponseError{Err: fmt.Errorf("decode DCR response: %w", err), StatusCode: resp.StatusCode}
		recordFailure(invalidErr)
		return ProxyRegisterResponse{}, invalidErr
	}
	if dcrResp.ClientID == "" {
		invalidErr := &registration.InvalidSuccessResponseError{Err: errors.New("DCR response missing client_id"), StatusCode: resp.StatusCode}
		recordFailure(invalidErr)
		return ProxyRegisterResponse{}, invalidErr
	}
	// RFC 7591 §3.2.1: client_secret_expires_at of 0 means the secret does not
	// expire, and an absent client_id_issued_at means the issuer did not say.
	clientSecretExpiresAt := pgtype.Timestamptz{}
	clientSecretExpiresAtRFC3339 := ""
	if dcrResp.ClientSecretExpiresAt > 0 {
		expiresAt := time.Unix(dcrResp.ClientSecretExpiresAt, 0).UTC()
		clientSecretExpiresAt = conv.ToPGTimestamptz(expiresAt)
		clientSecretExpiresAtRFC3339 = expiresAt.Format(time.RFC3339)
	}
	clientIDIssuedAt := pgtype.Timestamptz{}
	clientIDIssuedAtRFC3339 := ""
	if dcrResp.ClientIDIssuedAt > 0 {
		issuedAt := time.Unix(dcrResp.ClientIDIssuedAt, 0).UTC()
		clientIDIssuedAt = conv.ToPGTimestamptz(issuedAt)
		clientIDIssuedAtRFC3339 = issuedAt.Format(time.RFC3339)
	}
	return ProxyRegisterResponse{
		ClientID:                     dcrResp.ClientID,
		ClientSecret:                 dcrResp.ClientSecret,
		ClientIDIssuedAt:             clientIDIssuedAt,
		ClientSecretExpiresAt:        clientSecretExpiresAt,
		TokenEndpointAuthMethod:      dcrResp.TokenEndpointAuthMethod,
		ClientIDIssuedAtRFC3339:      clientIDIssuedAtRFC3339,
		ClientSecretExpiresAtRFC3339: clientSecretExpiresAtRFC3339,
	}, nil
}

// The proxy accepts a caller-supplied endpoint. An origin match alone is not
// enough to authorize a POST with a saved issuer's credentials.
func (s *Service) proxyRegistrationHeaders(ctx context.Context, authCtx *contextvalues.AuthContext, rawID, endpoint string) (issuerHeaders, error) {
	var none issuerHeaders
	id, err := uuid.Parse(rawID)
	if err != nil || id == uuid.Nil {
		return none, oops.E(oops.CodeBadRequest, err, "Invalid Authorization Server ID.").LogWarn(ctx, s.logger)
	}
	// Organization issuers are shared by every project in the organization, so
	// a project may register against one with its saved headers.
	issuer, err := repo.New(s.db).GetRemoteSessionIssuerByID(ctx, repo.GetRemoteSessionIssuerByIDParams{
		ID:                    id,
		ProjectID:             conv.ToNullUUID(*authCtx.ProjectID),
		IncludeOrganizational: true,
		OrganizationID:        conv.ToPGText(authCtx.ActiveOrganizationID),
		IncludeGlobal:         false,
	})
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && issuer.OrganizationID.Valid && issuer.OrganizationID.String != authCtx.ActiveOrganizationID) {
		return none, oops.E(oops.CodeNotFound, nil, "Authorization Server not found.").LogWarn(ctx, s.logger)
	}
	if err != nil {
		return none, oops.E(oops.CodeUnexpected, err, "Could not load the Authorization Server.").LogError(ctx, s.logger)
	}
	if issuer.TunneledMcpServerID.Valid {
		return none, oops.E(oops.CodeBadRequest, nil, "This Authorization Server requires an MCP tunnel.").LogWarn(ctx, s.logger)
	}
	if !issuer.RegistrationEndpoint.Valid || issuer.RegistrationEndpoint.String != endpoint {
		return none, oops.E(oops.CodeBadRequest, nil, "Use the registration endpoint saved on the Authorization Server.").LogWarn(ctx, s.logger)
	}
	headers, err := loadIssuerHeaders(ctx, s.db, s.secrets, issuer.ID)
	if err != nil {
		return none, issuerHeadersError(ctx, s.logger, err, "Could not load Authorization Server headers.")
	}
	return headers, nil
}

// handleProxyRegister performs Dynamic Client Registration against an outbound
// authorization server on behalf of the dashboard user so the dashboard can wire up
// remote_session_clients without hitting the upstream's registration_endpoint
// from the browser (CORS). SSRF is gated by the guardian policy's HTTP client.
func (s *Service) handleProxyRegister(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()

	// The session cookie is SameSite=Lax so it does not flow on cross-origin
	// fetch from the dashboard in dev (where the dashboard and API run on
	// different origins). Goa-generated endpoints accept the Gram-Session
	// header, so this raw handler falls back to the header when context has
	// no token, keeping the dashboard surfaces that hit /oauth/proxy-register
	// functional in dev.
	sessionToken, _ := contextvalues.GetSessionTokenFromContext(ctx)
	if sessionToken == "" {
		sessionToken = r.Header.Get(constants.SessionHeader)
	}
	authedCtx, err := s.sessions.Authenticate(ctx, sessionToken)
	if err != nil {
		return oops.E(oops.CodeUnauthorized, err, "authentication required").LogError(ctx, s.logger)
	}

	projectScheme := security.APIKeyScheme{
		Name:           constants.ProjectSlugSecuritySchema,
		Scopes:         []string{},
		RequiredScopes: []string{},
	}
	authedCtx, err = s.auth.Authorize(authedCtx, r.Header.Get(constants.ProjectHeader), &projectScheme)
	if err != nil {
		// Project authorization resolves the requested project before enforcing
		// project:read. Organization administrators may legitimately lack that
		// project grant, so admit them only when resolution succeeded inside their
		// active organization; the Require below still gates the mutation itself.
		resolved, ok := contextvalues.GetAuthContext(authedCtx)
		if !ok || resolved == nil || resolved.ProjectID == nil || s.authz.Require(authedCtx, authz.Org(authz.OrgIDFrom(resolved.ActiveOrganizationID)).Admin()) != nil {
			return oops.E(oops.CodeUnauthorized, err, "unauthorized access").LogError(authedCtx, s.logger)
		}
	}
	ctx = authedCtx
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil || authCtx.ProjectID == nil {
		return oops.C(oops.CodeUnauthorized)
	}
	if err := s.authz.Require(ctx, authz.Either(
		authz.Project(authz.ProjectIDOf(*authCtx.ProjectID)).Write(),
		authz.Org(authz.OrgIDFrom(authCtx.ActiveOrganizationID)).Admin(),
	)); err != nil {
		return err
	}
	// Registration creates a client at the upstream provider and returns its
	// secret, which outlives a support or impersonated session.
	if err := authz.RefuseImpersonatedSession(ctx, "remote sign-in client changes"); err != nil {
		return err
	}

	if s.policy == nil {
		return oops.E(oops.CodeUnexpected, nil, "proxy register handler is not configured").LogError(ctx, s.logger)
	}

	r.Body = http.MaxBytesReader(w, r.Body, proxyRegisterMaxBodyBytes)
	var req ProxyRegisterRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		return oops.E(oops.CodeBadRequest, err, "invalid JSON in request body").LogError(ctx, s.logger)
	}

	if req.RemoteSessionIssuerID != nil && req.TunneledMcpServerID != nil {
		return oops.E(oops.CodeBadRequest, nil, "Choose an Authorization Server or an MCP tunnel, not both.").LogWarn(ctx, s.logger)
	}

	// Registration through a tunnel sends a request into customer
	// infrastructure before any client row exists to hang authorization off,
	// so it stays white-glove: platform admins only and scoped to the active
	// project and organization.
	if req.TunneledMcpServerID != nil {
		if strings.TrimSpace(*req.TunneledMcpServerID) == "" {
			return oops.E(oops.CodeBadRequest, nil, "tunneled_mcp_server_id cannot be empty").LogError(ctx, s.logger)
		}
		if !authCtx.IsAdmin {
			return oops.E(oops.CodeForbidden, nil, "registering a client through an MCP tunnel requires a platform admin").LogError(ctx, s.logger)
		}
		tunnelID, terr := uuid.Parse(*req.TunneledMcpServerID)
		if terr != nil {
			return oops.E(oops.CodeBadRequest, terr, "invalid tunneled_mcp_server_id").LogError(ctx, s.logger)
		}
		_, terr = repo.New(s.db).GetTunneledMcpServerBinding(ctx, repo.GetTunneledMcpServerBindingParams{
			ID:             tunnelID,
			ProjectID:      *authCtx.ProjectID,
			OrganizationID: authCtx.ActiveOrganizationID,
		})
		if terr != nil {
			if errors.Is(terr, pgx.ErrNoRows) {
				return oops.E(oops.CodeNotFound, terr, "active tunneled MCP server not found in the current project and organization").LogError(ctx, s.logger)
			}
			return oops.E(oops.CodeUnexpected, terr, "get tunneled mcp server").LogError(ctx, s.logger)
		}
	}

	// Reject an endpoint the registration would refuse before checking secret
	// storage, which can record the organization's first transition.
	if _, err := parseDynamicClientRegistrationEndpoint(req.RegistrationEndpoint); err != nil {
		return proxyRegistrationError(err).LogWarn(ctx, s.logger)
	}

	var headers issuerHeaders
	if req.RemoteSessionIssuerID != nil {
		headers, err = s.proxyRegistrationHeaders(ctx, authCtx, *req.RemoteSessionIssuerID, req.RegistrationEndpoint)
		if err != nil {
			return err
		}
	}

	// A registration cannot be undone and the dashboard stores its secret in a
	// separate request, so confirm the secret can be stored first. For an
	// organization's first client secret this records its transition and
	// provisions its key before the provider registers anything. A public
	// client registers without a secret, so it needs no storage.
	if conv.PtrValOr(req.TokenEndpointAuthMethod, "") != oauthwire.AuthMethodNone {
		if err := s.secrets.RequireUsable(ctx, nil, clientsecrets.OwnerOf(conv.ToPGText(authCtx.ActiveOrganizationID), conv.ToNullUUID(*authCtx.ProjectID))); err != nil {
			return clientSecretWriteError(ctx, s.logger, err)
		}
	}

	// The dashboard stores the result through a project client create, which
	// records the registration origin, so register the same one here.
	callbackBaseURL, err := s.newClientCallbackBaseURL(ctx, authCtx.ActiveOrganizationID, CredentialOwnerSubject)
	if err != nil {
		return err
	}
	registered, err := registerDynamicClient(ctx, s.policy, s.tunnels, s.origins.ForClient(callbackBaseURL), req, s.registrationTelemetry, headers)
	if err != nil {
		mapped := proxyRegistrationError(err)
		if mapped.Code == oops.CodeBadRequest {
			return mapped.LogWarn(ctx, s.logger)
		}
		return mapped.LogError(ctx, s.logger)
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	if err := json.NewEncoder(w).Encode(registered); err != nil {
		s.logger.ErrorContext(ctx, "failed to encode proxyRegister response", attr.SlogError(err))
	}
	return nil
}

func proxyRegistrationError(err error) *oops.ShareableError {
	if errors.Is(err, ErrInvalidDynamicClientRegistrationEndpoint) {
		return oops.E(oops.CodeBadRequest, err, "invalid Authorization Server registration endpoint")
	}
	if registrationErr, ok := errors.AsType[*DynamicClientRegistrationError](err); ok && registrationErr.StatusCode >= http.StatusBadRequest && registrationErr.StatusCode < http.StatusInternalServerError && registration.ClassifyDCR(err).Outcome == registration.OutcomeRefused {
		if registrationErr.ProviderMessage != "" {
			return oops.E(oops.CodeBadRequest, err, "the Authorization Server rejected the client registration: %s", registrationErr.ProviderMessage)
		}
		return oops.E(oops.CodeBadRequest, err, "the Authorization Server rejected the client registration")
	}
	// A provider that answers 2xx with a body we cannot use has refused just as
	// finally as one that answered 4xx: retrying returns the same response. A
	// gateway error would tell the caller to try again.
	if _, ok := errors.AsType[*registration.InvalidSuccessResponseError](err); ok {
		return oops.E(oops.CodeBadRequest, err, "the Authorization Server returned an unusable registration response")
	}
	return oops.E(oops.CodeGatewayError, err, "failed to register the client with the Authorization Server")
}

// dcrErrorDetail extracts a human-readable reason from an RFC 7591 error
// response body, preferring the machine-readable error/error_description fields.
// An unstructured body is not surfaced as a provider message.
func dcrErrorDetail(body []byte) string {
	var e struct {
		Error            string `json:"error"`
		ErrorDescription string `json:"error_description"`
	}
	if err := json.Unmarshal(body, &e); err == nil {
		switch {
		case e.Error != "" && e.ErrorDescription != "":
			return fmt.Sprintf("%s: %s", e.Error, e.ErrorDescription)
		case e.ErrorDescription != "":
			return e.ErrorDescription
		case e.Error != "":
			return e.Error
		}
	}
	return ""
}
