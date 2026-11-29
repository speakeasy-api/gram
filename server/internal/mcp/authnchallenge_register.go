// RFC 7591 Dynamic Client Registration handler for the issuer-gated OAuth
// surface. Validation + defaults of the request live in the usersessions
// package as RegistrationRequest; this file owns the HTTP plumbing.

package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/mcp/mcproute"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionattempts"
	"github.com/speakeasy-api/gram/server/internal/oautherr"
	"github.com/speakeasy-api/gram/server/internal/oauthwire"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/usersessions"
	"github.com/speakeasy-api/gram/server/internal/usersessions/dcr"
	usersessions_repo "github.com/speakeasy-api/gram/server/internal/usersessions/repo"
)

// dcrMaxBodyBytes caps the RFC 7591 §3.1 client metadata document size on
// HandleRegister. The spec doesn't mandate a limit; 64 KiB is well past any
// real document and defends against memory-exhaustion (gosec G120).
const dcrMaxBodyBytes int64 = 64 * 1024

// dcrRegistrationResponse is the RFC 7591 §3.2.1 successful registration
// response. `client_secret` is included exactly once, on this response. Both
// `client_secret` and `client_secret_expires_at` are omitted entirely for
// public (`token_endpoint_auth_method=none`) clients per RFC 7591 §3.2.1
// — emitting an empty string for `client_secret` confuses some MCP SDKs into
// preferring `client_secret_basic` for the token call.
//
// `scope` is intentionally absent (see RegistrationRequest comment).
type dcrRegistrationResponse struct {
	ClientID                string          `json:"client_id"`
	ClientSecret            string          `json:"client_secret,omitempty"`
	ClientIDIssuedAt        int64           `json:"client_id_issued_at"`
	ClientSecretExpiresAt   *int64          `json:"client_secret_expires_at,omitempty"`
	ClientName              string          `json:"client_name"`
	RedirectURIs            []string        `json:"redirect_uris"`
	GrantTypes              []string        `json:"grant_types"`
	ResponseTypes           []string        `json:"response_types"`
	TokenEndpointAuthMethod string          `json:"token_endpoint_auth_method"`
	JWKS                    json.RawMessage `json:"jwks,omitempty"`
	JWKSURI                 string          `json:"jwks_uri,omitempty"`
}

// HandleRegister is the chi handler at `POST /mcp/{mcpSlug}/register`.
// Resolves the slug to an issuer-gated ResolvedMcpEndpoint and dispatches
// to ServeRegister.
func (s *Service) HandleRegister(w http.ResponseWriter, r *http.Request) error {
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
	return s.ServeRegister(w, r, endpoint)
}

// registrationTarget is where a registration request landed, as serveRegister
// needs it. Per-endpoint and shared authorization servers each build one from
// the issuer they resolved.
type registrationTarget struct {
	// issuerID is the user session issuer the client is registered with.
	issuerID uuid.UUID

	// attachmentScope is the owner kind of that issuer.
	attachmentScope dcr.IssuerAttachmentScope

	// dcrAdmissionModeRaw is the issuer's stored dynamic client registration
	// admission mode, verbatim for dcr.ResolveMode.
	dcrAdmissionModeRaw pgtype.Text

	// issuerPolicyLoaded reports that dcrAdmissionModeRaw was read from the
	// issuer row. A target built from an endpoint that skipped
	// RequireUserSessionIssuer would carry NULL, which resolves to enabled, so
	// serveRegister refuses such a target rather than registering through it.
	issuerPolicyLoaded bool

	// logger attributes the request. It must carry the issuer id, and the
	// organization id when the issuer has one, so every registration log line
	// can be grouped by them.
	logger *slog.Logger

	// refused records a registration refused by issuer policy, registration
	// metadata that parsed but was rejected, or a registration that failed on
	// Speakeasy's side, wherever the authorization server can attribute it.
	// code is registrationRefusedDisabled, an RFC 7591 error code, or
	// registrationRefusedInternal; registrationConnectionCode maps it.
	refused func(ctx context.Context, code string)
}

const (
	// registrationRefusedDisabled is the refusal code of a registration the
	// issuer's admission policy refused. It is not an RFC 7591 error code: the
	// response carries access_denied, and this names why.
	registrationRefusedDisabled = "disabled"

	// registrationRefusedInternal is the refusal code of a registration that
	// failed on Speakeasy's side.
	registrationRefusedInternal = "internal_error"
)

// registrationConnectionCode is the connection attempt code a registration
// refusal records. Only a policy refusal is the operator's to fix; any other
// RFC 7591 code is a problem with the app's request.
func registrationConnectionCode(code string) mcpconnectionattempts.Code {
	switch code {
	case registrationRefusedDisabled:
		return mcpconnectionattempts.CodeRegistrationDisabled
	case registrationRefusedInternal:
		return mcpconnectionattempts.CodeInternalError
	default:
		return mcpconnectionattempts.CodeRegistrationInvalid
	}
}

// ServeRegister implements RFC 7591 Dynamic Client Registration for
// issuer-gated MCP servers. Post-resolution entry point shared by
// HandleRegister after slug resolution. Public endpoint (no caller auth); the issuer's
// metadata document advertises this URL via `registration_endpoint`.
//
// Generated client_secret is returned plaintext exactly once; only its
// bcrypt hash is persisted in user_session_clients.client_secret_hash.
func (s *Service) ServeRegister(w http.ResponseWriter, r *http.Request, endpoint *ResolvedMcpEndpoint) error {
	logger := endpoint.LogWith(s.logger).With(
		attr.SlogToolsetMCPSlug(endpoint.Slug),
		attr.SlogUserSessionIssuerID(endpoint.UserSessionIssuerID.String()),
	)
	if endpoint.OrganizationID != "" {
		logger = logger.With(attr.SlogOrganizationID(endpoint.OrganizationID))
	}
	return s.serveRegister(w, r, registrationTarget{
		issuerID:            endpoint.UserSessionIssuerID,
		attachmentScope:     endpoint.issuerAttachmentScope,
		dcrAdmissionModeRaw: endpoint.dcrAdmissionModeRaw,
		issuerPolicyLoaded:  endpoint.issuerStamped,
		logger:              logger,
		refused: func(ctx context.Context, code string) {
			s.connections.Once(ctx, connectionScope(endpoint, mcpconnectionattempts.AppDCR), mcpconnectionattempts.StepInboundAuthorize, registrationConnectionCode(code), mcpconnectionattempts.FromRequest(r), mcpconnectionattempts.Detail(code))
		},
	})
}

// serveRegister registers a client with the issuer. Clients belong to the
// issuer, not to an MCP server, so per-endpoint and shared authorization
// servers share it.
//
// Every request records exactly one outcome on dcr.registrations, through
// recordOutcome; a request that ends without one is counted as an error.
func (s *Service) serveRegister(w http.ResponseWriter, r *http.Request, target registrationTarget) (retErr error) {
	ctx := r.Context()
	logger := target.logger.With(attr.SlogUserSessionIssuerAttachmentScope(target.attachmentScope))

	outcomeRecorded := false
	// recordOutcome counts the request's outcome and returns the logger its
	// log line is written with. A refusal's line also names the user agent,
	// which the success line already carries.
	recordOutcome := func(outcome dcr.Outcome, reason dcr.Reason, authMethod string) *slog.Logger {
		outcomeRecorded = true
		s.dcrMetrics.Record(ctx, dcr.Registration{Outcome: outcome, Reason: reason, AuthMethod: authMethod, AttachmentScope: target.attachmentScope})
		if outcome == dcr.OutcomeRegistered {
			return logger.With(attr.SlogDCRRegistrationOutcome(outcome))
		}
		return logger.With(
			attr.SlogDCRRegistrationOutcome(outcome),
			attr.SlogDCRRegistrationReason(reason),
			attr.SlogHTTPRequestHeaderUserAgent(r.UserAgent()),
		)
	}
	// Runs last, after any panic has been recorded as a refusal below.
	defer func() {
		if outcomeRecorded {
			return
		}
		reason := dcr.ReasonInternal
		if errors.Is(ctx.Err(), context.Canceled) {
			reason = dcr.ReasonCanceled
		}
		recordOutcome(dcr.OutcomeError, reason, "")
	}()

	// The issuer's policy is checked before anything is read from the
	// request, so a refused registration costs no parsing. Without the policy
	// loaded, NULL would resolve to enabled, so the request is refused as an
	// internal error instead.
	if !target.issuerPolicyLoaded {
		return oops.E(oops.CodeUnexpected, nil, "registration target carries no issuer admission policy").LogError(ctx, logger)
	}
	dcrMode, recognized := dcr.ResolveMode(target.dcrAdmissionModeRaw.String, target.dcrAdmissionModeRaw.Valid)
	if !recognized {
		logger.ErrorContext(ctx, "unrecognized dcr admission mode stored on issuer, failing open",
			attr.SlogDCRAdmissionMode(target.dcrAdmissionModeRaw.String),
		)
	}
	if dcrMode == dcr.ModeDisabled {
		target.refused(ctx, registrationRefusedDisabled)
		// RFC 7591 §3.2.2 defines no code for a closed registration endpoint.
		// access_denied with an explicit description says what happened: the
		// mode is customer policy, not something to hide from the client.
		return writeDCRError(ctx, w, recordOutcome(dcr.OutcomeDeniedDisabled, dcr.ReasonDisabled, ""), http.StatusForbidden, oautherr.CodeAccessDenied, "this server does not accept dynamic client registration; its operator must register the client")
	}

	// A request that does not parse proves no client behind it, so it is
	// counted without writing a connection attempt row.
	malformed := func(reason dcr.Reason, description string) error {
		s.metrics.RecordConnectionRefusalWithoutRow(ctx, "register_malformed")
		return writeDCRError(ctx, w, recordOutcome(dcr.OutcomeMalformed, reason, ""), http.StatusBadRequest, "invalid_client_metadata", description)
	}

	if ct := r.Header.Get("Content-Type"); ct != "" {
		mediaType, _, err := mime.ParseMediaType(ct)
		if err != nil || mediaType != "application/json" {
			return malformed(dcr.ReasonContentType, "Content-Type must be application/json")
		}
	}

	r.Body = http.MaxBytesReader(w, r.Body, dcrMaxBodyBytes)

	var req usersessions.RegistrationRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
			return malformed(dcr.ReasonBodyTooLarge, fmt.Sprintf("request body exceeds %d bytes", dcrMaxBodyBytes))
		}
		if ctx.Err() == nil && isJSONMalformation(err) {
			return malformed(dcr.ReasonInvalidJSON, "request body is not valid JSON")
		}
		// The body could not be read at all, which says nothing about the
		// client's metadata; the deferred fallback counts it as an error.
		return oops.E(oops.CodeBadRequest, err, "read registration request body").LogWarn(ctx, logger)
	}

	refusalRecorded := false
	refuse := func(code, description string) error {
		target.refused(ctx, code)
		refusalRecorded = true
		refusalLogger := recordOutcome(dcr.OutcomeInvalid, dcr.InvalidReason(code), "")
		if req.ClientName != "" {
			refusalLogger = refusalLogger.With(attr.SlogOAuthClientName(req.ClientName))
		}
		return writeDCRError(ctx, w, refusalLogger, http.StatusBadRequest, code, description)
	}
	defer func() {
		panicked := recover()
		if (retErr != nil || panicked != nil) && !refusalRecorded && !errors.Is(ctx.Err(), context.Canceled) {
			target.refused(ctx, registrationRefusedInternal)
		}
		if panicked != nil {
			panic(panicked)
		}
	}()
	req.SetDefaults()
	if err := req.Validate(usersessions.RegistrableGrantTypes, usersessions.SupportedAuthMethods); err != nil {
		if oauthErr, ok := errors.AsType[*oauthwire.Error](err); ok {
			return refuse(oauthErr.Code, oauthErr.Description)
		}
		return oops.E(oops.CodeUnexpected, err, "validate DCR request").LogError(ctx, logger)
	}

	clientID := "client_" + uuid.NewString()

	// What credential the client gets is decided by an explicit list of the
	// methods that carry a secret, not by "anything but none": an asymmetric
	// client must not be handed a secret it never asked for, since a stored
	// hash would make the token endpoint demand it on every request. The
	// default arm is unreachable after Validate, and refuses rather than
	// mints if a method is ever added to the accepted set without being
	// classified here.
	var clientSecret string
	var clientSecretHash pgtype.Text
	switch req.TokenEndpointAuthMethod {
	case oauthwire.AuthMethodClientSecretBasic, oauthwire.AuthMethodClientSecretPost:
		secret, hashed, err := usersessions.MintClientSecret()
		if err != nil {
			return oops.E(oops.CodeUnexpected, err, "failed to mint client secret").LogError(ctx, logger)
		}
		clientSecret = secret
		clientSecretHash = pgtype.Text{String: hashed, Valid: true}
	case oauthwire.AuthMethodNone, oauthwire.AuthMethodPrivateKeyJWT:
		// Public clients prove PKCE possession; asymmetric clients prove
		// possession of a key the server never holds. Neither gets a secret.
	default:
		return refuse("invalid_client_metadata", fmt.Sprintf("unsupported token_endpoint_auth_method %q", req.TokenEndpointAuthMethod))
	}

	row, err := usersessions_repo.New(s.db).CreateUserSessionClient(ctx, usersessions_repo.CreateUserSessionClientParams{
		UserSessionIssuerID: target.issuerID,
		ClientID:            clientID,
		ClientSecretHash:    clientSecretHash,
		ClientName:          req.ClientName,
		RedirectUris:        req.RedirectURIs,
		// RFC 7591 §3.2.1 expires_at=0 = non-expiring; we leave the Postgres column NULL.
		ClientSecretExpiresAt:   pgtype.Timestamptz{Time: time.Time{}, InfinityModifier: 0, Valid: false},
		TokenEndpointAuthMethod: req.TokenEndpointAuthMethod,
		ClientJwks:              req.JWKS,
		ClientJwksUri:           conv.ToPGTextEmpty(req.JWKSURI),
	})
	if err != nil {
		// The insert re-reads the issuer under lock, so a registration that
		// resolved the endpoint before a migration or delete retired its
		// issuer lands here instead of on a tombstone.
		if errors.Is(err, pgx.ErrNoRows) {
			return oops.E(oops.CodeNotFound, err, "user_session_issuer not found").LogError(ctx, logger)
		}
		return oops.E(oops.CodeUnexpected, err, "failed to create user session client").LogError(ctx, logger)
	}

	// A usable client exists from here on, so the request counts as
	// registered even if writing the response below fails.
	recordOutcome(dcr.OutcomeRegistered, dcr.ReasonNone, req.TokenEndpointAuthMethod).InfoContext(ctx, "user session client registered",
		attr.SlogOAuthClientID(clientID),
		attr.SlogOAuthClientName(req.ClientName),
		attr.SlogOAuthRegisteredAuthMethod(req.TokenEndpointAuthMethod),
		attr.SlogOAuthClientSecretGenerated(clientSecretHash.Valid),
		attr.SlogOAuthRedirectURICount(len(req.RedirectURIs)),
		attr.SlogURLOriginal(r.URL.Path),
		attr.SlogHTTPRequestHeaderUserAgent(r.UserAgent()),
	)

	// Clients that were minted a secret get client_secret plus
	// client_secret_expires_at=0 (non-expiring per RFC 7591 §3.2.1). Every
	// other client gets neither field: emitting them would suggest a secret
	// exists. The key source is echoed as registered, per §3.2.1's rule that
	// the response reflects the metadata actually stored.
	var clientSecretExpiresAt *int64
	if clientSecretHash.Valid {
		zero := int64(0)
		clientSecretExpiresAt = &zero
	}

	resp := dcrRegistrationResponse{
		ClientID:                clientID,
		ClientSecret:            clientSecret,
		ClientIDIssuedAt:        row.ClientIDIssuedAt.Time.Unix(),
		ClientSecretExpiresAt:   clientSecretExpiresAt,
		ClientName:              req.ClientName,
		RedirectURIs:            req.RedirectURIs,
		GrantTypes:              req.GrantTypes,
		ResponseTypes:           req.ResponseTypes,
		TokenEndpointAuthMethod: req.TokenEndpointAuthMethod,
		JWKS:                    req.JWKS,
		JWKSURI:                 req.JWKSURI,
	}

	body, err := json.Marshal(resp)
	if err != nil {
		return oops.E(oops.CodeUnexpected, err, "failed to marshal registration response").LogError(ctx, logger)
	}

	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Pragma", "no-cache")
	w.WriteHeader(http.StatusCreated)
	if _, err := w.Write(body); err != nil {
		return oops.E(oops.CodeUnexpected, err, "failed to write response body").LogError(ctx, logger)
	}
	return nil
}

// isJSONMalformation reports whether a decode error means the body is not a
// JSON client metadata document: a syntax or type error, or a body that is
// empty or ends mid-value.
func isJSONMalformation(err error) bool {
	if _, ok := errors.AsType[*json.SyntaxError](err); ok {
		return true
	}
	if _, ok := errors.AsType[*json.UnmarshalTypeError](err); ok {
		return true
	}
	return errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF)
}

// writeDCRError emits an RFC 7591 §3.2.2 client registration error response:
// status with a JSON body { "error": "<code>", "error_description": "..." }.
// RFC 7591 uses 400 for every error it defines; a refusal by issuer policy
// uses 403.
func writeDCRError(ctx context.Context, w http.ResponseWriter, logger *slog.Logger, status int, code, description string) error {
	body, err := json.Marshal(map[string]string{
		"error":             code,
		"error_description": description,
	})
	if err != nil {
		return oops.E(oops.CodeUnexpected, err, "failed to marshal DCR error").LogError(ctx, logger)
	}

	logger.InfoContext(ctx, "DCR registration rejected",
		attr.SlogOAuthError(code),
		attr.SlogOAuthErrorDescription(description),
	)

	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Pragma", "no-cache")
	w.WriteHeader(status)
	if _, werr := w.Write(body); werr != nil {
		return oops.E(oops.CodeUnexpected, werr, "failed to write DCR error body").LogError(ctx, logger)
	}
	return nil
}
