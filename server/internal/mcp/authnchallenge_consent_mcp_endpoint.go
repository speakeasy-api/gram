// Consent-scoped MCP transport. The consent island is an ordinary MCP client
// (official TS SDK) speaking Streamable HTTP against
// `POST|DELETE /{routeBase}/{slug}/connect/mcp`, authorized pre-mint by the
// opaque challenge state plus consent CSRF token in headers — never by the
// issuer gate, which stays untouched. The method surface is a hard
// allowlist; every tools/list page the transport relays is captured into the
// attempt's inventory snapshot before relay, so approval binds to exactly
// what the island displayed.

package mcp

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/mcp/mcpmetrics"
	"github.com/speakeasy-api/gram/server/internal/mcp/mcproute"
	"github.com/speakeasy-api/gram/server/internal/mcp/mcpversions"
	"github.com/speakeasy-api/gram/server/internal/mcp/toolfilter"
	"github.com/speakeasy-api/gram/server/internal/mcp/tunnelrouting"
	"github.com/speakeasy-api/gram/server/internal/mcpaccess"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionattempts"
	"github.com/speakeasy-api/gram/server/internal/mcpidentity"
	"github.com/speakeasy-api/gram/server/internal/mcpservers"
	mcpservers_repo "github.com/speakeasy-api/gram/server/internal/mcpservers/repo"
	"github.com/speakeasy-api/gram/server/internal/networkingress"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/remotemcp"
	"github.com/speakeasy-api/gram/server/internal/remotemcp/proxy"
	remotemcp_repo "github.com/speakeasy-api/gram/server/internal/remotemcp/repo"
	"github.com/speakeasy-api/gram/server/internal/remotesessions"
	toolsets_repo "github.com/speakeasy-api/gram/server/internal/toolsets/repo"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

// Consent transport request headers. Header-borne so request bodies stay
// pure MCP messages. The attempt id is non-secret; state + CSRF are the
// credential.
const (
	consentStateHeader      = "Gram-Consent-State"
	consentCSRFHeader       = "Gram-Consent-Csrf"
	consentAttemptHeader    = "Gram-Consent-Inventory-Attempt"
	consentAuthClientHeader = "Gram-Consent-Auth-Client"

	// consentConnectionFailedHeader names, on a failed response, the
	// connection whose card no longer reads as connected, so the page can ask
	// the person to reload. Only this server sets it.
	consentConnectionFailedHeader = "Gram-Consent-Connection-Failed"

	// consentAccessDeniedHeader says, on a refused preview, what the person
	// lacks access to: consentAccessDeniedServer or consentAccessDeniedConnection.
	// Only this server sets it.
	consentAccessDeniedHeader = "Gram-Consent-Access-Denied"

	// consentCardRefreshHeader marks the tools island's background read of the
	// consent page, which updates a failed card in place and must not redirect
	// to a provider's sign-in.
	consentCardRefreshHeader = "Gram-Consent-Card-Refresh"
)

// consentAccessDeniedHeader's values.
const (
	// consentAccessDeniedServer: the person lacks access to the server.
	consentAccessDeniedServer = "server"

	// consentAccessDeniedConnection: the person lacks access to the connection the server uses.
	consentAccessDeniedConnection = "connection"
)

// consentFailedConnectionCardsTimeout bounds reading the cards after a
// credential failure. The read is database and cache only, well under a
// second, so it stays short beside the upstream budget it may follow.
const consentFailedConnectionCardsTimeout = 2 * time.Second

// consentMCPBodyLimit bounds inbound consent transport bodies.
const consentMCPBodyLimit = 64 << 10

// consentUpstreamTimeout bounds one proxied consent request end to end.
const consentUpstreamTimeout = 20 * time.Second

// consentAllowedMethods is the whole consent-credential method surface.
// Everything else is rejected before any backend dispatch, on both backend
// families. Extend deliberately; every addition widens what a pre-mint
// credential can reach.
var consentAllowedMethods = map[string]bool{
	mcpversions.MethodServerDiscover:           true,
	mcpversions.MethodInitialize:               true,
	mcpversions.MethodNotificationsInitialized: true,
	mcpversions.MethodPing:                     true,
	mcpversions.MethodToolsList:                true,
}

// HandleConsentMCP serves `POST|DELETE /mcp/{mcpSlug}/connect/mcp`.
func (s *Service) HandleConsentMCP(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	mcpSlug := chi.URLParam(r, "mcpSlug")
	if mcpSlug == "" {
		return oops.E(oops.CodeBadRequest, nil, "an mcp slug must be provided").LogError(ctx, s.logger)
	}
	logger := s.logger.With(attr.SlogToolsetMCPSlug(mcpSlug))
	endpoint, err := s.LoadResolvedMcpEndpointBySlug(ctx, logger, mcpSlug, mcproute.MCP)
	if err != nil {
		return err
	}
	return s.ServeConsentMCP(w, r, endpoint)
}

// ServeConsentMCP is the post-resolution handler.
func (s *Service) ServeConsentMCP(w http.ResponseWriter, r *http.Request, endpoint *ResolvedMcpEndpoint) error {
	ctx := r.Context()
	logger := endpoint.LogWith(s.logger)

	// The consent page fetches with credentials, so no response may set or
	// clear browser state or make the browser prompt for a password.
	state := &consentBrowserStateWriter{ResponseWriter: w, failedConnection: "", accessDenied: ""}
	w = state
	defer state.stripHeaders()

	if r.Method != http.MethodPost && r.Method != http.MethodDelete {
		return oops.E(oops.CodeMethodNotAllowed, nil, "method not allowed").LogWarn(ctx, logger)
	}
	r.Body = http.MaxBytesReader(w, r.Body, consentMCPBodyLimit)

	// The consent transport enumerates live tool inventories, so it follows
	// the runtime MCP dispatch's custom-domain lockdown. The consent HTML page
	// stays reachable like the install page, but hides its picker island on a
	// locked-down platform origin; on the custom domain the island's same-host
	// relative fetch has already passed the ingress allowlist.
	lockedDown, err := s.endpointCustomDomainLockdown(ctx, logger, endpoint)
	if err != nil {
		return err
	}
	if lockedDown {
		return oops.E(oops.CodeForbidden, nil, "this MCP server is only accessible via its custom domain")
	}

	// 404 matches how the island's absence hides the surface entirely.
	if !consentToolPickerEligible(endpoint) {
		return oops.E(oops.CodeNotFound, nil, "not found").LogWarn(ctx, logger)
	}
	// Mixed credentials are a confusion smell: the consent transport never
	// authenticates with Speakeasy bearer tokens.
	if r.Header.Get("Authorization") != "" {
		return oops.E(oops.CodeBadRequest, nil, "consent requests must not carry an Authorization header").LogWarn(ctx, logger)
	}

	stateID := r.Header.Get(consentStateHeader)
	csrfToken := r.Header.Get(consentCSRFHeader)
	rawAttempt := r.Header.Get(consentAttemptHeader)
	if stateID == "" || csrfToken == "" || rawAttempt == "" {
		return oops.E(oops.CodeBadRequest, nil, "consent state, csrf, and inventory attempt headers are required").LogWarn(ctx, logger)
	}
	attempt, err := consentAttemptID(rawAttempt)
	if err != nil {
		return oops.E(oops.CodeBadRequest, err, "invalid consent inventory attempt id").LogWarn(ctx, logger)
	}

	// Plain Get: consent transport calls are idempotent within the challenge
	// TTL and must not consume the state the approve POST needs.
	challengeState, err := s.authnChallengeCache.Get(ctx, "authnChallenge:"+stateID)
	if err != nil {
		return consentChallengeCacheError(ctx, logger, err)
	}
	if err := validateChallengeBrowser(r, challengeState, false); err != nil {
		return oops.E(oops.CodeBadRequest, err, "invalid consent browser binding")
	}
	logger = logger.With(attr.SlogOAuthFlowID(challengeState.FlowID))
	if err := endpoint.ValidateChallenge(ctx, challengeState.Endpoint, challengeState.UserSessionIssuerID); err != nil {
		if errors.Is(err, networkingress.ErrAuthorityUnavailable) {
			s.metrics.RecordOAuthAuthorityUnavailable(ctx, endpoint.UserSessionIssuerID.String(), endpoint.Slug, mcpmetrics.OAuthFlowStageConsent)
		}
		return oauthAuthorityError(err).LogWarn(ctx, logger)
	}
	if challengeState.CSRFToken == "" || subtle.ConstantTimeCompare([]byte(csrfToken), []byte(challengeState.CSRFToken)) != 1 {
		return oops.E(oops.CodeBadRequest, nil, "invalid consent csrf token").LogWarn(ctx, logger)
	}
	if challengeState.Subject == nil || challengeState.Subject.IsZero() {
		return oops.E(oops.CodeBadRequest, nil, "authn challenge subject is not resolved").LogWarn(ctx, logger)
	}
	if challengeState.FirstParty {
		return oops.E(oops.CodeBadRequest, nil, "first-party connect challenges have no tool picker").LogWarn(ctx, logger)
	}
	if _, err := s.resolveUserSessionClient(ctx, logger, endpoint, s.aiCatalog.SnapshotFor(ctx), challengeState.ClientID, lookupClientOnly); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return oops.E(oops.CodeBadRequest, err, "MCP sign-in client revoked").LogWarn(ctx, logger)
		}
		return oops.E(oops.CodeUnexpected, err, "lookup MCP sign-in client").LogError(ctx, logger)
	}

	var serverRow *mcpservers_repo.McpServer
	if endpoint.McpServerID.Valid {
		row, rerr := mcpservers_repo.New(s.db).GetMCPServerByIDAndProjectID(ctx, mcpservers_repo.GetMCPServerByIDAndProjectIDParams{
			ID:        endpoint.McpServerID.UUID,
			ProjectID: endpoint.ProjectID,
		})
		if rerr != nil {
			return oops.E(oops.CodeUnexpected, rerr, "load mcp server for consent transport").LogError(ctx, logger)
		}
		// The approvals server, the only server with a first-party backend, is
		// no longer served; see serveResolvedMCPEndpoint.
		if row.BuiltinBackend.Valid {
			return oops.E(oops.CodeNotFound, nil, "mcp server not found")
		}
		serverRow = &row
	}

	if endpoint.MetaMcpServerID.Valid {
		return oops.E(oops.CodeBadRequest, nil, "gateway tools are captured when the consent page loads").LogWarn(ctx, logger)
	}

	draft, err := s.loadConsentInventoryDraft(ctx, endpoint, stateID, attempt, reconsentConsenter(challengeState))
	if err != nil {
		if errors.Is(err, errConsentConfigurationChanged) {
			return oops.E(oops.CodeFailedPrecondition, err, "server configuration changed; reload this page to review access").LogWarn(ctx, logger)
		}
		return oops.E(oops.CodeUnavailable, err, "service temporarily unavailable").LogError(ctx, logger)
	}

	postedAuthClient := r.Header.Get(consentAuthClientHeader)
	r.Header.Del(consentAuthClientHeader)

	// The consent credential must never travel upstream.
	r.Header.Del(consentStateHeader)
	r.Header.Del(consentCSRFHeader)
	r.Header.Del(consentAttemptHeader)
	r.Header.Del("Cookie")

	switch {
	case endpoint.ToolsetID.Valid:
		err = s.serveConsentToolsetMCP(w, r, endpoint, challengeState, draft)
	case serverRow != nil:
		err = s.serveConsentProxiedMCP(state, r, endpoint, challengeState, draft, serverRow, postedAuthClient)
	default:
		return oops.E(oops.CodeUnexpected, nil, "mcp endpoint has neither toolset nor mcp server backend").LogError(ctx, logger)
	}
	s.recordConsentPreviewDenied(state, r, logger, endpoint, challengeState, err)
	return err
}

// recordConsentPreviewDenied records a tool preview refused because the person
// lacks access to the server or to the connection it uses, as Verify records
// both, once per preview: the cleanup DELETE that follows records nothing.
func (s *Service) recordConsentPreviewDenied(w *consentBrowserStateWriter, r *http.Request, logger *slog.Logger, endpoint *ResolvedMcpEndpoint, challengeState AuthnChallengeState, err error) {
	if r.Method == http.MethodDelete {
		return
	}
	ctx := r.Context()
	switch {
	case errors.Is(err, errAuthClientNoAccess):
		w.accessDenied = consentAccessDeniedConnection
		logger.WarnContext(ctx, "consent tool preview refused: no access to this connection", attr.SlogError(err))
	case mcpaccess.IsServerPermissionDenied(err):
		w.accessDenied = consentAccessDeniedServer
		logger.WarnContext(ctx, "consent tool preview refused: no access to this server", attr.SlogError(err))
	default:
		return
	}
	w.stripHeaders()
	s.connections.Step(ctx, challengeState.connectionAttempt(s.aiCatalog.SnapshotFor(ctx), endpoint), mcpconnectionattempts.StepInboundConsent, mcpconnectionattempts.CodeNoServerAccess, mcpconnectionattempts.FromRequest(r), mcpconnectionattempts.Subject(challengeState.Subject))
}

// serveConsentToolsetMCP answers the consent method surface locally for
// toolset-backed endpoints: Speakeasy is the MCP server, so there is no upstream
// handshake and the whole inventory is one page, snapshotted before the
// response is written.
func (s *Service) serveConsentToolsetMCP(w http.ResponseWriter, r *http.Request, endpoint *ResolvedMcpEndpoint, challengeState AuthnChallengeState, draft consentToolInventory) error {
	return s.serveConsentLocalMCP(w, r, endpoint, draft, func(ctx context.Context) ([]consentInventoryTool, []string, error) {
		return s.authorizedToolsetConsentInventory(ctx, endpoint, challengeState)
	})
}

// serveConsentLocalMCP answers the consent method surface for an endpoint
// Speakeasy serves itself. listTools returns the whole inventory as one page,
// with the names of tools the subject's roles hide; its errors are returned
// as they are.
func (s *Service) serveConsentLocalMCP(w http.ResponseWriter, r *http.Request, endpoint *ResolvedMcpEndpoint, draft consentToolInventory, listTools func(ctx context.Context) ([]consentInventoryTool, []string, error)) error {
	ctx := r.Context()
	logger := endpoint.LogWith(s.logger)

	if r.Method == http.MethodDelete {
		w.WriteHeader(http.StatusOK)
		return nil
	}

	req, err := decodeConsentJSONRPCRequest(w, r)
	if err != nil {
		return oops.E(oops.CodeBadRequest, err, "invalid jsonrpc request").LogWarn(ctx, logger)
	}
	if !consentAllowedMethods[req.Method] {
		return writeConsentJSONRPCError(w, req.ID, proxy.RejectCodeMethodNotFound, "method is not available on the consent transport")
	}

	switch req.Method {
	case mcpversions.MethodInitialize:
		protocolVersion, ok := consentProtocolVersion(req.Params)
		if !ok {
			return writeConsentJSONRPCError(w, req.ID, proxy.RejectCodeMethodNotFound, "method is not available on the consent transport")
		}
		sessionID := uuid.NewString()
		draft.McpSessionID = sessionID
		if err := s.consentToolInventoryCache.Store(ctx, draft); err != nil {
			return oops.E(oops.CodeUnavailable, err, "service temporarily unavailable").LogError(ctx, logger)
		}
		w.Header().Set(proxy.McpSessionIDHeader, sessionID)
		return writeConsentJSONRPCResult(w, req.ID, map[string]any{
			"protocolVersion": protocolVersion,
			"capabilities":    map[string]any{"tools": map[string]any{"listChanged": false}},
			"serverInfo":      serverInfoHostedToolset,
		}, nil)
	case mcpversions.MethodNotificationsInitialized:
		w.WriteHeader(http.StatusAccepted)
		return nil
	case mcpversions.MethodPing:
		return writeConsentJSONRPCResult(w, req.ID, map[string]any{}, nil)
	case mcpversions.MethodToolsList:
		tools, roleHidden, err := listTools(ctx)
		if err != nil {
			return err
		}
		if _, aerr := s.appendConsentInventoryPage(ctx, draft, consentRequestCursor(req.Params), tools, ""); aerr != nil {
			if errors.Is(aerr, errConsentInventoryUnavailable) {
				return oops.E(oops.CodeUnavailable, aerr, "service temporarily unavailable").LogError(ctx, logger)
			}
			return oops.E(oops.CodeInvalid, aerr, "the tool inventory could not be captured").LogWarn(ctx, logger)
		}
		result := map[string]any{
			"tools": consentWireTools(tools),
		}
		if len(roleHidden) > 0 {
			result["_meta"] = map[string]any{"gram.dev/roleHiddenTools": consentRoleHiddenMeta(roleHidden)}
		}
		return writeConsentJSONRPCResult(w, req.ID, result, cacheHintsCallerVarying)
	default:
		return writeConsentJSONRPCError(w, req.ID, proxy.RejectCodeMethodNotFound, "method is not available on the consent transport")
	}
}

// authorizedToolsetConsentInventory applies the same subject and RBAC gates
// during discovery and the final saved-approval check.
func (s *Service) authorizedToolsetConsentInventory(ctx context.Context, endpoint *ResolvedMcpEndpoint, challengeState AuthnChallengeState) ([]consentInventoryTool, []string, error) {
	logger := endpoint.LogWith(s.logger)
	toolset, terr := toolsets_repo.New(s.db).GetToolsetByIDAndProject(ctx, toolsets_repo.GetToolsetByIDAndProjectParams{
		ID:        endpoint.ToolsetID.UUID,
		ProjectID: endpoint.ProjectID,
	})
	if terr != nil {
		return nil, nil, oops.E(oops.CodeUnexpected, terr, "load toolset for consent authorization").LogError(ctx, logger)
	}
	// Publicness comes from the resolved endpoint: wrapper visibility, re-read on every resume.
	private := !endpoint.IsPublic
	if private && challengeState.Subject.Kind == urn.SessionSubjectKindAnonymous {
		return nil, nil, oops.E(oops.CodeBadRequest, nil, "anonymous subject cannot enumerate a private MCP server").LogWarn(ctx, logger)
	}
	// The RBAC gate keys off the consent subject, exactly like the
	// runtime request the minted session will make.
	authzCtx, cerr := s.contextForSessionSubject(ctx, endpoint, *challengeState.Subject, "consent:"+challengeState.ID, challengeState.ClientID)
	if cerr != nil {
		return nil, nil, oops.E(oops.CodeUnexpected, cerr, "stamp consent subject context").LogError(ctx, logger)
	}
	if private {
		if _, ok := contextvalues.GetAuthContext(authzCtx); !ok {
			return nil, nil, oops.E(oops.CodeBadRequest, nil, "consent subject has no authenticated context").LogWarn(ctx, logger)
		}
	}
	connectResourceID := endpoint.connectResourceID()
	connect := authz.MCPServer(authz.MCPServerIDOf(connectResourceID), authz.ProjectIDOf(endpoint.ProjectID)).Connect()
	if s.authz != nil && !private {
		s.newMandatoryShadow(authzCtx, endpoint.OrganizationID).recordServer(authzCtx, mandatorySurfaceConsent, true, authz.MandatoryServerPublic, connect)
	}
	if s.authz != nil && private {
		if authzCtx, cerr = s.authz.PrepareContext(authzCtx); cerr != nil {
			return nil, nil, oops.E(oops.CodeUnexpected, cerr, "load access grants for consent inventory").LogError(ctx, logger)
		}
		cerr = s.authz.Require(authzCtx, connect)
		s.newMandatoryShadow(authzCtx, endpoint.OrganizationID).shadowRequireServer(authzCtx, mandatorySurfaceConsent, cerr, authz.MandatoryServerPrivate, connect)
		if cerr != nil {
			return nil, nil, fmt.Errorf("authorize consent inventory access: %w", mcpaccess.ServerPermissionDenied(cerr, s.requestAccessURL(authzCtx, connectResourceID.String(), toolset.Name)))
		}
	}
	tools, roleHidden, terr := s.enumerateToolsetConsentInventory(authzCtx, endpoint)
	if terr != nil {
		return nil, nil, oops.E(oops.CodeUnexpected, terr, "resolve toolset for consent inventory").LogError(ctx, logger)
	}
	return tools, roleHidden, nil
}

// serveConsentProxiedMCP relays the consent method surface through the same
// proxy stack the runtime uses for remote/tunneled backends: guardian
// policy, configured headers, tunnel routing/retry, and RBAC list filtering
// all apply, with a nil session selection so consent sees the full
// RBAC-allowed inventory. tools/list pages are captured post-RBAC, before
// relay.
func (s *Service) serveConsentProxiedMCP(
	w *consentBrowserStateWriter,
	r *http.Request,
	endpoint *ResolvedMcpEndpoint,
	challengeState AuthnChallengeState,
	draft consentToolInventory,
	serverRow *mcpservers_repo.McpServer,
	postedAuthClient string,
) error {
	requestCtx := r.Context()
	ctx, cancel := context.WithTimeout(requestCtx, consentUpstreamTimeout)
	defer cancel()
	r = r.WithContext(ctx)
	logger := endpoint.LogWith(s.logger)

	if !serverRow.RemoteMcpServerID.Valid && !serverRow.TunneledMcpServerID.Valid {
		return oops.E(oops.CodeUnexpected, nil, "mcp server backend is not proxied").LogError(ctx, logger)
	}

	// DELETE terminates the upstream session the attempt's handshake
	// established — and only that session.
	if r.Method == http.MethodDelete {
		if draft.McpSessionID == "" || r.Header.Get(proxy.McpSessionIDHeader) != draft.McpSessionID {
			return oops.E(oops.CodeBadRequest, nil, "unknown consent transport session").LogWarn(ctx, logger)
		}
	}

	subject := *challengeState.Subject
	if serverRow.Visibility == mcpservers.VisibilityPrivate && subject.Kind == urn.SessionSubjectKindAnonymous {
		return oops.E(oops.CodeBadRequest, nil, "anonymous subject cannot enumerate a private MCP server").LogWarn(ctx, logger)
	}
	auth, err := s.consentDirectPreviewAuth(ctx, endpoint, challengeState, postedAuthClient)
	if err != nil {
		if errors.Is(err, errConsentPreviewNothingConnected) {
			// Nothing is connected yet: the panel asks for a connection, not a reload.
			return oops.E(oops.CodeConflict, err, "Connect a credential before previewing tools.").LogWarn(ctx, logger)
		}
		if errors.Is(err, errConsentNoUsableConnection) {
			return oops.E(oops.CodeFailedPrecondition, err, "Connect a credential before previewing tools.").LogWarn(ctx, logger)
		}
		if errors.Is(err, errAuthClientNoAccess) {
			// Recorded and logged once per preview by recordConsentPreviewDenied.
			return oops.E(oops.CodeForbidden, err, "You don't have access to the connection this server uses. Ask your IT administrators for access.")
		}
		if errors.Is(err, errConsentConfigurationChanged) {
			return oops.E(oops.CodeFailedPrecondition, err, "The credential you chose can no longer be used. Reload this page to choose again.").LogWarn(ctx, logger)
		}
		return oops.E(oops.CodeUnavailable, err, "resolve consent transport credential").LogError(ctx, logger)
	}
	if err := bindDirectConsentInventory(&draft, auth); err != nil {
		return oops.E(oops.CodeFailedPrecondition, err, "The credential changed; reload the tool preview.").LogWarn(ctx, logger)
	}
	if err := s.consentToolInventoryCache.Store(ctx, draft); err != nil {
		return oops.E(oops.CodeUnavailable, err, "store consent credential binding").LogError(ctx, logger)
	}
	var tokens map[uuid.UUID]remotesessions.UpstreamToken
	var backendIssuerID uuid.NullUUID
	var chosenClient uuid.UUID
	switch {
	case auth.outcome == authClientNoAuth || auth.headersOnly() || (auth.outcome == authClientLegacy && auth.choice.noAuth()):
		// No issuer-derived bearer is needed for this credential.
	case auth.choice.clientID.Valid:
		backendIssuerID = auth.choice.remoteSessionIssuerID
		chosenClient = auth.choice.clientID.UUID
		tokens, err = s.remoteChallengeMgr.ResolveAuthClientAccessTokens(ctx, remotesessions.AuthClientTokenRequest{
			Attribution: consentRefreshAttribution(s.aiCatalog.SnapshotFor(ctx), r, endpoint, challengeState),
			ProjectID:   endpoint.ProjectID, OrganizationID: endpoint.OrganizationID,
			UserSessionIssuerID: endpoint.UserSessionIssuerID, Subject: subject,
			RegistrationID: auth.choice.clientID.UUID, SkipUnusable: false,
		})
	default:
		err = errConsentConfigurationChanged
	}
	// As at runtime, a typed auth client that resolved serves its own material, never a chained identity.
	// Chaining waits until access is authorized below.
	// Refined failures also match ErrNoValidToken but must preserve their retry/configuration responses.
	chain := errors.Is(err, remotesessions.ErrNoValidToken) &&
		!errors.Is(err, remotesessions.ErrRemoteSessionUnavailable) &&
		!errors.Is(err, remotesessions.ErrRemoteSessionMisconfigured) &&
		auth.outcome == authClientLegacy &&
		s.identityChainer != nil && s.identityChainer.Configured(ctx, endpoint.OrganizationID, endpoint.ProjectID, endpoint.UserSessionIssuerID)
	noToken := err
	if chain {
		err = nil
	}
	if err != nil {
		s.flagFailedConsentConnection(requestCtx, logger, w, endpoint, challengeState, chosenClient)
		if errors.Is(err, remotesessions.ErrRemoteSessionUnavailable) {
			return remoteSessionUnavailableError(w, err).LogWarn(ctx, logger)
		}
		if errors.Is(err, remotesessions.ErrClientCredentialMisconfigured) {
			return clientCredentialMisconfiguredError(err).LogWarn(ctx, logger)
		}
		if errors.Is(err, remotesessions.ErrRemoteSessionMisconfigured) {
			return oops.E(oops.CodeFailedPrecondition, err, "%s", remoteSessionMisconfiguredDescription).LogWarn(ctx, logger)
		}
		if errors.Is(err, remotesessions.ErrNoValidToken) {
			return s.consentNoUpstreamTokenError(ctx, logger, endpoint, challengeState, err)
		}
		return oops.E(oops.CodeUnexpected, err, "resolve Authorization Server tokens for consent transport").LogError(ctx, logger)
	}
	var upstreamToken remotesessions.UpstreamToken
	if !chain {
		upstreamToken, err = routeUpstreamToken(ctx, logger, tokens, endpoint.UpstreamResource, serverRow.TunneledMcpServerID.Valid, backendIssuerID)
		var routeErr *upstreamRoutingError
		switch {
		case errors.As(err, &routeErr):
			// routeUpstreamToken already logged the structured detail.
			return oops.E(oops.CodeFailedPrecondition, err, "this MCP server's credentials are not configured unambiguously")
		case err != nil:
			return oops.E(oops.CodeUnexpected, err, "resolve Authorization Server token for consent transport").LogError(ctx, logger)
		}
	}

	ctx, err = s.contextForSessionSubject(ctx, endpoint, subject, "consent:"+challengeState.ID, challengeState.ClientID)
	if err != nil {
		return oops.E(oops.CodeUnexpected, err, "stamp consent subject context").LogError(ctx, logger)
	}
	if serverRow.Visibility == mcpservers.VisibilityPrivate {
		if _, ok := contextvalues.GetAuthContext(ctx); !ok {
			return oops.E(oops.CodeBadRequest, nil, "consent subject has no authenticated context").LogWarn(ctx, logger)
		}
	}
	ctx = s.consentDiscoveryContext(ctx, challengeState)
	authorized, err := s.authorizeProxyBackendAccess(ctx, logger, mandatorySurfaceConsent, endpoint.OrganizationID, endpoint.ProjectID, serverRow)
	switch {
	case err != nil && chain:
		// Unauthorized subjects keep the pre-chaining answer and never reach the exchange.
		s.recordConsentPreviewDenied(w, r, logger, endpoint, challengeState, err)
		s.flagFailedConsentConnection(requestCtx, logger, w, endpoint, challengeState, chosenClient)
		return s.consentNoUpstreamTokenError(ctx, logger, endpoint, challengeState, noToken)
	case err != nil:
		return fmt.Errorf("authorize consent transport access: %w", err)
	}
	ctx = authorized
	if chain {
		chained := s.consentChainedUpstreamToken(ctx, logger, endpoint, challengeState, chosenClient)
		if chained == nil {
			s.flagFailedConsentConnection(requestCtx, logger, w, endpoint, challengeState, chosenClient)
			return s.consentNoUpstreamTokenError(ctx, logger, endpoint, challengeState, noToken)
		}
		upstreamToken = *chained
	}
	r = r.WithContext(ctx)

	var p *proxy.Proxy
	if serverRow.RemoteMcpServerID.Valid {
		if s.remoteProxyManager == nil {
			return oops.E(oops.CodeUnexpected, nil, "remote MCP proxy manager is unavailable").LogError(ctx, logger)
		}
		remoteServer, rerr := remotemcp_repo.New(s.db).GetServerByID(ctx, remotemcp_repo.GetServerByIDParams{
			ID:        serverRow.RemoteMcpServerID.UUID,
			ProjectID: endpoint.ProjectID,
		})
		if rerr != nil {
			return oops.E(oops.CodeUnexpected, rerr, "load remote mcp server for consent transport").LogError(ctx, logger)
		}
		headers, herr := remotemcp.NewHeaders(s.logger, s.db, s.enc).ListHeaders(ctx, remoteServer.ID, false)
		if herr != nil {
			return oops.E(oops.CodeUnexpected, herr, "load remote mcp server headers for consent transport").LogError(ctx, logger)
		}
		var options []remotemcp.BuildOption
		if auth.outcome != authClientLegacy || auth.sendsClientHeaders() {
			options = append(options, remotemcp.WithAuthClientHeaders(auth.headers))
		}
		options = append(options, remotemcp.WithOwnerSlugs(ctx, endpoint.OrganizationID, endpoint.ProjectID, "", serverRow.Slug.String))
		p = s.remoteProxyManager.Build(logger, &remoteServer, serverRow.ID.String(), headers, serverRow.Visibility, endpoint.OrganizationID, endpoint.ProjectID.String(), upstreamToken.Token, "", nil, options...)
		// The preview answers to the same policy as serving: an anonymous
		// caller must not reach the upstream with stored credentials while the
		// organization blocks it.
		if serverRow.Visibility == mcpservers.VisibilityPublic && !callerInOrganization(ctx, endpoint.OrganizationID) {
			if err := refuseAnonymousRemoteCredentials(ctx, logger, s.db, endpoint.OrganizationID, serverRow.ID, p.Headers, p.AuthorizationOverride != ""); err != nil {
				return err
			}
		}
		// The consent page cannot send headers the person's own client is set
		// up to send, so their absence does not stop the preview: the server
		// decides what it lists without them.
		for i := range p.Headers {
			if p.Headers[i].ValueFromRequestHeader != "" {
				p.Headers[i].IsRequired = false
			}
		}
	} else {
		// One state-derived affinity key pins the whole consent session
		// (initialize, list pages, DELETE) to a single gateway.
		affinity := tunnelrouting.HashedClientAffinityKey("consent", challengeState.ID)
		p, err = s.tunnelManager.buildProxy(ctx, logger, buildProxyParams{
			ClientAffinityKey:  affinity,
			ProjectID:          endpoint.ProjectID,
			OrganizationID:     endpoint.OrganizationID,
			MCPServer:          serverRow,
			ResourceIdentifier: endpoint.UpstreamResource,
			UpstreamAuth:       upstreamToken.Token,
			WWWAuthenticate:    "",
			Selection:          nil,
			Request:            nil,
		})
		if err != nil {
			tagTunnelOutage(w, err)
			return err
		}
	}
	renewal := s.renewClientCredentialOnRejection(p, logger, upstreamToken)
	rejectSurvivingClientCredentialRejection(w, p, logger, upstreamToken, renewal)

	p.UserRequestInterceptors = append([]proxy.UserRequestInterceptor{consentMethodAllowlistInterceptor{}}, p.UserRequestInterceptors...)
	p.ToolsListResponseInterceptors = append(p.ToolsListResponseInterceptors, &consentInventoryCaptureInterceptor{service: s, draft: &draft})

	// The build above passes a nil selection (consent must see the full
	// RBAC-allowed inventory), which leaves StrictToolSelection off. Turn it
	// on explicitly: the allowlist authorizes from the decoded message while
	// the proxy forwards the original bytes, so this transport needs the
	// strict path's single-unambiguous-message guarantee, and a tools/list
	// page the capture interceptor cannot decode must fail closed rather
	// than relay.
	p.StrictToolSelection = true

	sessionWriter := &consentSessionCaptureWriter{ResponseWriter: w, sessionID: ""}
	if err := serveProxyBackend(sessionWriter, r, p); err != nil {
		return err
	}

	// Record the handshake's session id once. The island sends its next
	// request only after this response completes, so the DELETE check above
	// reads a stored value.
	if len(sessionWriter.sessionID) > consentInventoryMaxSessionIDBytes {
		sessionWriter.sessionID = ""
	}
	if sessionWriter.sessionID != "" && draft.McpSessionID == "" {
		// An SSE response can be flushed to the island before this handler
		// returns, allowing its next tools/list request to capture a page in
		// parallel. Re-read before storing the session id so a stale initialize
		// draft cannot overwrite that newer capture.
		freshDraft, ferr := s.loadConsentInventoryDraft(ctx, endpoint, challengeState.ID, draft.Attempt, reconsentConsenter(challengeState))
		if ferr != nil {
			s.logger.WarnContext(ctx, "reload consent inventory before recording session id", attr.SlogError(ferr))
		} else if freshDraft.McpSessionID == "" {
			freshDraft.McpSessionID = sessionWriter.sessionID
			if serr := s.consentToolInventoryCache.Store(ctx, freshDraft); serr != nil {
				s.logger.WarnContext(ctx, "record consent transport session id", attr.SlogError(serr))
			}
		}
	}
	return nil
}

// consentInventoryDeferred is the page's rule for loading tools only after
// approval: every service is reachable only by identity chaining, which has
// no outbound token before the grant exists, and no chain check has been
// refused yet. A stored restrictive selection keeps blocking instead, since
// deferring would replace it with all tools.
func consentInventoryDeferred(cards []remoteSessionCard, hasPrefill bool) bool {
	if len(cards) == 0 || hasPrefill {
		return false
	}
	for _, c := range cards {
		if !c.Chained || c.Connected || c.ChainCheck == chainCheckRejected {
			return false
		}
	}
	return true
}

// consentTransportDeferred re-evaluates consentInventoryDeferred for the
// transport's "not connected" answer, so only the conflict the page treats
// as deferred is logged as expected. Any lookup fault reads as not deferred.
func (s *Service) consentTransportDeferred(ctx context.Context, logger *slog.Logger, endpoint *ResolvedMcpEndpoint, challengeState AuthnChallengeState) bool {
	cards, err := s.buildRemoteSessionCards(ctx, endpoint, challengeState, false, nil)
	if err != nil {
		logger.WarnContext(ctx, "build consent cards for inventory deferral", attr.SlogError(err))
		return false
	}
	client, err := s.resolveUserSessionClient(ctx, logger, endpoint, s.aiCatalog.SnapshotFor(ctx), challengeState.ClientID, lookupClientOnly)
	if err != nil {
		return false
	}
	prefill := s.consentToolSelectionPrefill(ctx, endpoint, *challengeState.Subject, client.ID)
	return consentInventoryDeferred(cards, prefill != nil)
}

// consentMethodAllowlistInterceptor rejects every JSON-RPC message outside
// the consent method surface before it reaches upstream.
type consentMethodAllowlistInterceptor struct{}

var _ proxy.UserRequestInterceptor = consentMethodAllowlistInterceptor{}

// Name implements proxy.UserRequestInterceptor.
func (consentMethodAllowlistInterceptor) Name() string { return "consent-method-allowlist" }

// InterceptUserRequest implements proxy.UserRequestInterceptor. Client-to-
// server responses are rejected too: nothing on the consent surface issues
// server-initiated requests.
func (consentMethodAllowlistInterceptor) InterceptUserRequest(_ context.Context, req *proxy.UserRequest) error {
	if req == nil {
		return fmt.Errorf("consent transport received no parsed request")
	}
	for _, msg := range req.JSONRPCMessages {
		rpcReq, ok := msg.(*jsonrpc.Request)
		if !ok || !consentAllowedMethods[rpcReq.Method] {
			return &proxy.RejectError{
				Code:    proxy.RejectCodeMethodNotFound,
				Message: "method is not available on the consent transport",
				Data:    nil,
			}
		}
	}
	return nil
}

// consentInventoryCaptureInterceptor snapshots every relayed tools/list page
// into the attempt draft before the proxy relays it, keeping the displayed
// and approval-bound inventories identical. Upstream JSON-RPC errors pass
// through uncaptured; a capture failure fails the relay closed.
type consentInventoryCaptureInterceptor struct {
	service *Service
	draft   *consentToolInventory
}

var _ proxy.ToolsListResponseInterceptor = (*consentInventoryCaptureInterceptor)(nil)

// Name implements proxy.ToolsListResponseInterceptor.
func (i *consentInventoryCaptureInterceptor) Name() string { return "consent-inventory-capture" }

// InterceptToolsListResponse implements proxy.ToolsListResponseInterceptor.
func (i *consentInventoryCaptureInterceptor) InterceptToolsListResponse(ctx context.Context, list *proxy.ToolsListResponse) error {
	if list == nil || list.Error != nil {
		return nil
	}
	if list.Result == nil {
		return fmt.Errorf("consent capture: tools/list response carries neither result nor error")
	}
	requestCursor := ""
	if list.Request != nil && list.Request.Params != nil {
		requestCursor = list.Request.Params.Cursor
	}
	pageTools := make([]consentInventoryTool, 0, len(list.Result.Tools))
	for _, tool := range list.Result.Tools {
		if tool == nil {
			continue
		}
		pageTools = append(pageTools, consentInventoryTool{
			Name:           tool.Name,
			Definition:     nil,
			DefinitionHash: consentEvidenceHash(tool),
			Annotations:    consentAnnotationsFromSDK(tool.Annotations),
			Source:         "",
		})
	}
	updated, err := i.service.appendConsentInventoryPage(ctx, *i.draft, requestCursor, pageTools, list.Result.NextCursor)
	if err != nil {
		return fmt.Errorf("capture consent tool inventory page: %w", err)
	}
	*i.draft = updated

	var sanitized []*mcp.Tool
	for idx, tool := range list.Result.Tools {
		if tool == nil || tool.OutputSchema == nil {
			continue
		}
		if sanitized == nil {
			sanitized = append([]*mcp.Tool(nil), list.Result.Tools...)
		}
		clone := *tool
		clone.OutputSchema = nil
		sanitized[idx] = &clone
	}
	if sanitized != nil {
		// The browser SDK eagerly compiles output schemas with eval, which the
		// consent page's CSP intentionally forbids.
		if err := list.SetTools(sanitized); err != nil {
			return fmt.Errorf("strip output schemas from consent tool inventory: %w", err)
		}
	}
	return nil
}

// consentSessionCaptureWriter tees the Mcp-Session-Id response header the
// upstream handshake assigns.
type consentSessionCaptureWriter struct {
	http.ResponseWriter
	sessionID string
}

var _ http.Flusher = (*consentSessionCaptureWriter)(nil)

func (w *consentSessionCaptureWriter) WriteHeader(status int) {
	if w.sessionID == "" {
		w.sessionID = w.Header().Get(proxy.McpSessionIDHeader)
	}
	w.ResponseWriter.WriteHeader(status)
}

// Flush implements http.Flusher so the proxy's SSE relay path detects
// flushing support through the wrapper.
func (w *consentSessionCaptureWriter) Flush() {
	if flusher, ok := w.ResponseWriter.(http.Flusher); ok {
		flusher.Flush()
	}
}

// stripHeaders removes headers a credentialed consent fetch must never
// receive: browser state changes and HTTP authentication challenges, which
// would make the browser prompt on the consent origin. It also replaces any
// consentConnectionFailedHeader, which only this server may name.
func (w *consentBrowserStateWriter) stripHeaders() {
	h := w.Header()
	stripBrowserStateHeaders(h)
	h.Del("WWW-Authenticate")
	h.Del("Proxy-Authenticate")
	h.Del(consentConnectionFailedHeader)
	if w.failedConnection != "" {
		h.Set(consentConnectionFailedHeader, w.failedConnection)
	}
	h.Del(consentAccessDeniedHeader)
	if w.accessDenied != "" {
		h.Set(consentAccessDeniedHeader, w.accessDenied)
	}
}

// consentBrowserStateWriter drops browser-state and authentication challenge headers before the status line is sent.
type consentBrowserStateWriter struct {
	http.ResponseWriter

	// failedConnection is the connection consentConnectionFailedHeader names, empty for none.
	failedConnection string

	// accessDenied is the consentAccessDeniedHeader value, empty for none.
	accessDenied string
}

var _ http.Flusher = (*consentBrowserStateWriter)(nil)

func (w *consentBrowserStateWriter) WriteHeader(status int) {
	w.stripHeaders()
	w.ResponseWriter.WriteHeader(status)
}

func (w *consentBrowserStateWriter) Write(b []byte) (int, error) {
	w.stripHeaders()
	n, err := w.ResponseWriter.Write(b)
	if err != nil {
		return n, fmt.Errorf("write consent response: %w", err)
	}
	return n, nil
}

func (w *consentBrowserStateWriter) Flush() {
	w.stripHeaders()
	if flusher, ok := w.ResponseWriter.(http.Flusher); ok {
		flusher.Flush()
	}
}

func (w *consentBrowserStateWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// consentJSONRPCRequest is the locally served JSON-RPC request shape.
type consentJSONRPCRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

func decodeConsentJSONRPCRequest(w http.ResponseWriter, r *http.Request) (*consentJSONRPCRequest, error) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		return nil, fmt.Errorf("read jsonrpc request body: %w", err)
	}
	if err := proxy.ValidateStrictJSONRPCBody(body); err != nil {
		return nil, fmt.Errorf("validate jsonrpc request: %w", err)
	}
	var req consentJSONRPCRequest
	if err := json.Unmarshal(body, &req); err != nil {
		return nil, fmt.Errorf("decode jsonrpc request: %w", err)
	}
	if req.JSONRPC != "2.0" {
		return nil, fmt.Errorf(`jsonrpc version must be "2.0"`)
	}
	if req.Method == "" {
		return nil, fmt.Errorf("jsonrpc method is required")
	}
	return &req, nil
}

// consentProtocolVersion negotiates the local toolset server's revision with
// the consent island. Remote and tunneled backends bypass this function so the
// island and upstream server negotiate directly. It reports false when the
// consent surface supports no revision that defines initialize.
func consentProtocolVersion(params json.RawMessage) (string, bool) {
	var decoded struct {
		ProtocolVersion string `json:"protocolVersion"`
	}
	if len(params) > 0 {
		_ = json.Unmarshal(params, &decoded)
	}
	return mcpversions.Negotiate(decoded.ProtocolVersion, mcpversions.SupportedConsentToolset())
}

// consentRequestCursor extracts params.cursor from a locally served
// tools/list request.
func consentRequestCursor(params json.RawMessage) string {
	var decoded struct {
		Cursor string `json:"cursor"`
	}
	if len(params) > 0 {
		if err := json.Unmarshal(params, &decoded); err == nil {
			return decoded.Cursor
		}
	}
	return ""
}

// consentRoleHiddenNamesCap bounds how many RBAC-hidden tool names ride the
// _meta payload; the count always reflects the full total.
const consentRoleHiddenNamesCap = 100

// consentRoleHiddenMeta shapes the RBAC-hidden disclosure for the island:
// the full count plus at most consentRoleHiddenNamesCap names, so a huge
// narrowed toolset cannot bloat the listing response.
func consentRoleHiddenMeta(hidden []string) map[string]any {
	names := hidden
	if len(names) > consentRoleHiddenNamesCap {
		names = names[:consentRoleHiddenNamesCap]
	}
	return map[string]any{"count": len(hidden), "names": names}
}

// consentWireTools maps captured tools to the standard MCP wire shape:
// names plus explicitly-true annotation hints. Consent renders nothing
// else, so descriptions and input schemas are deliberately replaced by a
// permissive placeholder schema.
func consentWireTools(tools []consentInventoryTool) []map[string]any {
	wire := make([]map[string]any, 0, len(tools))
	for _, tool := range tools {
		entry := map[string]any{
			"name":        tool.Name,
			"inputSchema": map[string]any{"type": "object"},
		}
		if hints := consentHintsFromAnnotations(tool.Annotations); hints != nil {
			entry["annotations"] = hints
		}
		wire = append(wire, entry)
	}
	return wire
}

// consentHintsFromAnnotations converts vocabulary values back to raw MCP
// hint booleans. Nil when no hint is explicitly true, so the wire omits the
// annotations object exactly like an unannotated upstream tool.
func consentHintsFromAnnotations(values []string) map[string]bool {
	if len(values) == 0 {
		return nil
	}
	hints := map[string]bool{}
	for _, value := range values {
		switch value {
		case toolfilter.AnnotationReadOnly:
			hints["readOnlyHint"] = true
		case toolfilter.AnnotationDestructive:
			hints["destructiveHint"] = true
		case toolfilter.AnnotationIdempotent:
			hints["idempotentHint"] = true
		case toolfilter.AnnotationOpenWorld:
			hints["openWorldHint"] = true
		}
	}
	return hints
}

// consentAnnotationsFromSDK maps SDK annotation hints to the consent
// vocabulary, keeping only hints that are explicitly true — the same
// fail-closed axis toolfilter applies. The SDK models readOnly/idempotent
// as plain bools and destructive/openWorld as *bool (their spec defaults
// are true); a nil pointer is not an explicit true.
func consentAnnotationsFromSDK(annotations *mcp.ToolAnnotations) []string {
	if annotations == nil {
		return nil
	}
	var values []string
	if annotations.ReadOnlyHint {
		values = append(values, toolfilter.AnnotationReadOnly)
	}
	if annotations.DestructiveHint != nil && *annotations.DestructiveHint {
		values = append(values, toolfilter.AnnotationDestructive)
	}
	if annotations.IdempotentHint {
		values = append(values, toolfilter.AnnotationIdempotent)
	}
	if annotations.OpenWorldHint != nil && *annotations.OpenWorldHint {
		values = append(values, toolfilter.AnnotationOpenWorld)
	}
	return values
}

func writeConsentJSONRPCResult(w http.ResponseWriter, id json.RawMessage, value any, hints *cacheHints) error {
	resultBytes, err := json.Marshal(value)
	if err != nil {
		return fmt.Errorf("marshal consent jsonrpc result: %w", err)
	}
	result, err := spliceResultProtocolFields(resultBytes, serverInfoHostedToolset, hints)
	if err != nil {
		return fmt.Errorf("add consent jsonrpc result fields: %w", err)
	}

	return writeConsentJSONRPCEnvelope(w, map[string]any{
		"jsonrpc": "2.0",
		"id":      consentJSONRPCID(id),
		"result":  result,
	})
}

func writeConsentJSONRPCError(w http.ResponseWriter, id json.RawMessage, code int, message string) error {
	return writeConsentJSONRPCEnvelope(w, map[string]any{
		"jsonrpc": "2.0",
		"id":      consentJSONRPCID(id),
		"error":   map[string]any{"code": code, "message": message},
	})
}

func writeConsentJSONRPCEnvelope(w http.ResponseWriter, envelope map[string]any) error {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	if err := json.NewEncoder(w).Encode(envelope); err != nil {
		return fmt.Errorf("encode consent jsonrpc envelope: %w", err)
	}
	return nil
}

func consentJSONRPCID(id json.RawMessage) json.RawMessage {
	if len(id) == 0 {
		return json.RawMessage("null")
	}
	return id
}

// consentNoUpstreamTokenError is the conflict a consent transport answers when no outbound credential is available yet.
func (s *Service) consentNoUpstreamTokenError(ctx context.Context, logger *slog.Logger, endpoint *ResolvedMcpEndpoint, challengeState AuthnChallengeState, err error) error {
	conflict := oops.E(oops.CodeConflict, err, "connect the resource behind this MCP server before choosing tools")
	if s.consentTransportDeferred(ctx, logger, endpoint, challengeState) {
		// Expected before approval: chaining mints the token afterwards.
		logger.InfoContext(ctx, "consent tool inventory waits for identity chaining", attr.SlogConsentInventoryDeferred(true))
		return conflict
	}
	return conflict.LogWarn(ctx, logger)
}

// flagFailedConsentConnection sets consentConnectionFailedHeader when the
// chosen connection's card, read from stored state, no longer says it is connected.
func (s *Service) flagFailedConsentConnection(ctx context.Context, logger *slog.Logger, w *consentBrowserStateWriter, endpoint *ResolvedMcpEndpoint, challengeState AuthnChallengeState, clientID uuid.UUID) {
	if clientID == uuid.Nil {
		return
	}
	// A refresh that waited out the upstream budget must not leave the cards unread.
	ctx, cancel := context.WithTimeout(ctx, consentFailedConnectionCardsTimeout)
	defer cancel()
	cards, err := s.buildRemoteSessionCards(ctx, endpoint, challengeState, false, nil)
	if err != nil {
		logger.WarnContext(ctx, "build consent cards for a failed connection", attr.SlogError(err))
		return
	}
	for _, c := range cards {
		if c.ClientID == clientID.String() && !c.ShowsConnected() {
			w.failedConnection = c.ClientID
			w.stripHeaders()
		}
	}
}

// consentDiscoveryContext binds discovery to the challenge's human authorizer.
func (s *Service) consentDiscoveryContext(ctx context.Context, state AuthnChallengeState) context.Context {
	ctx = mcpidentity.WithoutIdentity(ctx)
	subject := state.Subject
	if subject != nil && subject.Kind == urn.SessionSubjectKindUser &&
		state.AuthorizerImpersonated != nil && !*state.AuthorizerImpersonated &&
		state.AuthorizerUserID != "" && subject.ID == state.AuthorizerUserID &&
		state.Federation == nil && !state.CreatedAt.IsZero() && !state.CreatedAt.After(time.Now().Add(time.Minute)) {
		return s.identityValidator.StampConsentDiscovery(ctx, subject.ID, state.CreatedAt.Add(state.TTL()))
	}
	return ctx
}
