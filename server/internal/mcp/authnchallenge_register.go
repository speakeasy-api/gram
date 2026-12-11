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
	"github.com/redis/go-redis/v9"
	"go.opentelemetry.io/otel/metric"

	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/mcp/mcproute"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionattempts"
	"github.com/speakeasy-api/gram/server/internal/oautherr"
	"github.com/speakeasy-api/gram/server/internal/oauthwire"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/ratelimit"
	"github.com/speakeasy-api/gram/server/internal/usersessions"
	"github.com/speakeasy-api/gram/server/internal/usersessions/dcr"
	usersessions_repo "github.com/speakeasy-api/gram/server/internal/usersessions/repo"
	"github.com/speakeasy-api/gram/tunnel/redisswitch"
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

// registrationRate bounds how many clients one caller address can register,
// across every issuer. Each registration stores a row that never expires, and
// the endpoint takes no credentials, so without a bound one caller can fill an
// issuer with clients. A client registers once per install: an hour of
// registrations for a whole issuer is under 20 at the 99th percentile, so 60
// an hour leaves room for an office behind one address. The burst of 30 covers
// a team that connects at the same moment.
var registrationRate = ratelimit.Rate{Tokens: 60, Interval: time.Hour, Burst: 30}

// registrationIssuerRate bounds aggregate work and row creation for one
// issuer, even when callers change addresses or use different route aliases.
// It leaves headroom above the observed issuer p99 of under 20 per hour and
// allows two full caller bursts for simultaneous rollouts.
var registrationIssuerRate = ratelimit.Rate{Tokens: 120, Interval: time.Hour, Burst: 60}

const (
	// Return a retryable response promptly when the Redis switch is unreadable.
	registrationUnreadableTimeout = 2 * time.Second
	// Allow time for a confirmed cutover hold to clear within a 30-second
	// client timeout, leaving time for registration after the budgets pass.
	registrationBudgetTimeout = 25 * time.Second
)

func newRegistrationIssuerLimiter(redisClient *redis.Client, meterProvider metric.MeterProvider) *ratelimit.Limiter {
	if redisClient == nil {
		return nil
	}
	return ratelimit.New(ratelimit.NewRedisStore(redisClient), "dcr_registration_issuer", registrationIssuerRate, ratelimit.WithMetrics(meterProvider))
}

// newRegistrationLimiter returns nil without Redis. The issuer budget is
// required independently of this caller-address budget.
func newRegistrationLimiter(redisClient *redis.Client, meterProvider metric.MeterProvider) *ratelimit.Limiter {
	if redisClient == nil {
		return nil
	}
	return ratelimit.New(ratelimit.NewRedisStore(redisClient), "dcr_registration", registrationRate, ratelimit.WithMetrics(meterProvider))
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
		s.recordRegistrationResolutionFailure(ctx, err, "")
		return err
	}
	return s.ServeRegister(w, r, endpoint)
}

// recordRegistrationResolutionFailure counts a registration request that
// failed before reaching serveRegister. Such a request never meets the
// outcome recorder there, so without this an outage would read as a drop in
// registrations. A caller that went away, by canceling the request or closing
// it, is counted as canceled. Any other failure is Speakeasy's and counted as
// internal, including a backend cancellation under a live request and a
// request that ran out its deadline. A request naming no endpoint or issuer
// Speakeasy serves is not a registration attempt and is not counted. scope is
// the issuer's attachment scope when the issuer was resolved, and empty
// otherwise.
func (s *Service) recordRegistrationResolutionFailure(ctx context.Context, err error, scope dcr.IssuerAttachmentScope) {
	reason := dcr.ReasonInternal
	se, isShareable := errors.AsType[*oops.ShareableError](err)
	switch {
	case errors.Is(ctx.Err(), context.Canceled):
		reason = dcr.ReasonCanceled
	case isShareable && se.HTTPStatus(ctx) == oops.StatusCodes[oops.CodeCanceled]:
		reason = dcr.ReasonCanceled
	case isShareable && se.HTTPStatus(ctx) < http.StatusInternalServerError:
		return
	}
	s.dcrMetrics.Record(ctx, dcr.Registration{Outcome: dcr.OutcomeError, Reason: reason, AuthMethod: "", AttachmentScope: scope})
}

// registrationTarget is where a registration request landed, as serveRegister
// needs it. Per-endpoint and shared authorization servers each build one from
// the issuer they resolved.
type registrationTarget struct {
	// issuerID is the inbound session issuer the client is registered with.
	issuerID uuid.UUID

	// attachmentScope is the owner kind of that issuer.
	attachmentScope dcr.IssuerAttachmentScope

	// allowedRedirectHosts is the issuer's redirect host policy. Empty means
	// any host the redirect URI rules otherwise allow.
	allowedRedirectHosts []string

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
	// what is the connection attempt code, and code is
	// registrationRefusedDisabled, the RFC 7591 error code, or
	// registrationRefusedInternal.
	refused func(ctx context.Context, what mcpconnectionattempts.Code, code string)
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
		issuerID:             endpoint.UserSessionIssuerID,
		attachmentScope:      endpoint.issuerAttachmentScope,
		allowedRedirectHosts: endpoint.allowedRedirectHosts,
		dcrAdmissionModeRaw:  endpoint.dcrAdmissionModeRaw,
		issuerPolicyLoaded:   endpoint.issuerStamped,
		logger:               logger,
		refused: func(ctx context.Context, what mcpconnectionattempts.Code, code string) {
			s.connections.Once(ctx, connectionScope(endpoint, mcpconnectionattempts.AppDCR), mcpconnectionattempts.StepInboundAuthorize, what, mcpconnectionattempts.FromRequest(r), mcpconnectionattempts.Detail(code))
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
	logger := target.logger.With(attr.SlogInboundSessionIssuerAttachmentScope(target.attachmentScope))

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
		refusalLogger := logger.With(
			attr.SlogDCRRegistrationOutcome(outcome),
			attr.SlogHTTPRequestHeaderUserAgent(r.UserAgent()),
		)
		if reason != dcr.ReasonNone {
			refusalLogger = refusalLogger.With(attr.SlogDCRRegistrationReason(reason))
		}
		return refusalLogger
	}
	// recordFailure counts a request that failed after its target resolved:
	// canceled when the caller went away, and internal otherwise.
	recordFailure := func() *slog.Logger {
		reason := dcr.ReasonInternal
		if errors.Is(ctx.Err(), context.Canceled) {
			reason = dcr.ReasonCanceled
		}
		return recordOutcome(dcr.OutcomeError, reason, "")
	}
	// Runs last, after any panic has been recorded as a refusal below.
	defer func() {
		if outcomeRecorded {
			return
		}
		recordFailure()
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
		target.refused(ctx, mcpconnectionattempts.CodeRegistrationDisabled, registrationRefusedDisabled)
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

	budgetCtx, cancelBudget := redisswitch.WithWaitBudget(ctx, registrationUnreadableTimeout, registrationBudgetTimeout)
	defer cancelBudget()
	var callerRetryAfter time.Duration
	// Check the caller budget first so an over-limit caller cannot spend an
	// issuer's tokens. If this check fails quickly, the issuer budget still applies.
	if key, ok := callerAddressLimitKey(ctx); ok && s.registrationLimiter != nil {
		switch res, err := s.registrationLimiter.Allow(budgetCtx, key); {
		case err != nil:
			logger.WarnContext(ctx, "caller registration rate limiter unavailable", attr.SlogError(err))
		case !res.Allowed:
			w.Header().Set("Retry-After", retryAfterSeconds(res.RetryAfter))
			return oops.E(oops.CodeRateLimitExceeded, nil, "too many client registrations from this address").LogWarn(ctx, recordOutcome(dcr.OutcomeRateLimited, dcr.ReasonNone, ""))
		case res.Remaining == 0:
			// A successful charge does not report the time until the next
			// token. One refill interval is a safe upper bound.
			callerRetryAfter = registrationRate.Interval / time.Duration(registrationRate.Tokens)
		}
	}

	// All aliases resolve to the same issuer ID before they get here. Charge
	// the issuer even without a trusted caller address, and before reading
	// metadata, hashing secrets, or persisting a client. If the budget can't
	// be checked, return a retryable error rather than accepting unbounded work.
	if s.registrationIssuerLimiter == nil {
		return oops.E(oops.CodeUnavailable, nil, "client registration is temporarily unavailable").LogError(ctx, recordFailure())
	}
	if err := budgetCtx.Err(); err != nil {
		return oops.E(oops.CodeUnavailable, err, "client registration is temporarily unavailable").LogError(ctx, recordFailure())
	}
	res, limitErr := s.registrationIssuerLimiter.Allow(budgetCtx, target.issuerID.String())
	cancelBudget()
	if limitErr != nil {
		return oops.E(oops.CodeUnavailable, limitErr, "client registration is temporarily unavailable").LogError(ctx, recordFailure())
	}
	if !res.Allowed {
		w.Header().Set("Retry-After", retryAfterSeconds(max(res.RetryAfter, callerRetryAfter)))
		return oops.E(oops.CodeRateLimitExceeded, nil, "too many client registrations for this issuer").LogWarn(ctx, recordOutcome(dcr.OutcomeRateLimited, dcr.ReasonNone, ""))
	}

	if ct := r.Header.Get("Content-Type"); ct != "" {
		mediaType, _, err := mime.ParseMediaType(ct)
		if err != nil || mediaType != "application/json" {
			return malformed(dcr.ReasonContentType, "Content-Type must be application/json")
		}
	}

	r.Body = http.MaxBytesReader(w, r.Body, dcrMaxBodyBytes)
	requestBody := &registrationBody{body: r.Body, failed: nil}

	// Decoded through a pointer so a top-level null, which would otherwise
	// leave a zero request, is told apart from an empty object.
	var decoded *usersessions.RegistrationRequest
	decoder := json.NewDecoder(requestBody)
	decodeErr := decoder.Decode(&decoded)
	if decodeErr == nil {
		// The body must be one client metadata document and nothing more, so
		// it is read to its end before anything is registered. That read also
		// surfaces a size limit or transport failure past the first document.
		switch _, err := decoder.Token(); {
		case err == nil:
			decodeErr = errTrailingRegistrationData
		case !errors.Is(err, io.EOF):
			decodeErr = err
		}
	}
	if _, ok := errors.AsType[*http.MaxBytesError](decodeErr); ok {
		return malformed(dcr.ReasonBodyTooLarge, fmt.Sprintf("request body exceeds %d bytes", dcrMaxBodyBytes))
	}
	if _, ok := errors.AsType[*http.MaxBytesError](requestBody.failed); ok {
		return malformed(dcr.ReasonBodyTooLarge, fmt.Sprintf("request body exceeds %d bytes", dcrMaxBodyBytes))
	}
	// A body whose read failed was not delivered in full, so it is not the
	// client's metadata even when the bytes that did arrive decode. The read
	// error decides, whatever the decoder made of them. A body that ended
	// without a read error once the request was done is classified by the
	// request's own error: the decoder reports a body that ends mid-value as
	// io.ErrUnexpectedEOF, which would pass a deadline off as the caller
	// going away. The decoder's error is kept as the logged cause only.
	if readErr := requestBody.failed; readErr != nil || (decodeErr != nil && ctx.Err() != nil) {
		cause := readErr
		if readErr == nil {
			readErr = ctx.Err()
			cause = errors.Join(readErr, decodeErr)
		}
		if dcr.ClientEndedBodyRead(ctx, readErr) {
			return oops.E(oops.CodeBadRequest, cause, "read registration request body").LogWarn(ctx, recordOutcome(dcr.OutcomeError, dcr.ReasonCanceled, ""))
		}
		return oops.E(oops.CodeUnexpected, cause, "read registration request body").LogError(ctx, recordOutcome(dcr.OutcomeError, dcr.ReasonInternal, ""))
	}
	if decodeErr != nil {
		// The body was delivered in full. The decoder reports one that ends
		// mid-value as io.ErrUnexpectedEOF, the same error a transport gives
		// for a body cut short, which is why the body's own read result is
		// checked first.
		if _, ok := errors.AsType[*json.SyntaxError](decodeErr); ok || errors.Is(decodeErr, io.EOF) || errors.Is(decodeErr, io.ErrUnexpectedEOF) || errors.Is(decodeErr, errTrailingRegistrationData) {
			return malformed(dcr.ReasonInvalidJSON, "request body is not valid JSON")
		}
		if _, ok := errors.AsType[*json.UnmarshalTypeError](decodeErr); ok {
			return malformed(dcr.ReasonInvalidJSON, "request body is not a valid client registration request")
		}
		recordOutcome(dcr.OutcomeError, dcr.ReasonInternal, "")
		return oops.E(oops.CodeUnexpected, decodeErr, "decode registration request body").LogError(ctx, logger)
	}
	if decoded == nil {
		return malformed(dcr.ReasonInvalidJSON, "request body is not a valid client registration request")
	}
	req := *decoded

	refusalRecorded := false
	refuse := func(err *oauthwire.Error) error {
		what := mcpconnectionattempts.CodeRegistrationInvalid
		outcome, reason := dcr.OutcomeInvalid, dcr.InvalidReason(err.Code)
		if err.IsRedirectHostDenied() {
			what = mcpconnectionattempts.CodeRedirectHostDenied
			outcome, reason = dcr.OutcomeDeniedRedirectHost, dcr.ReasonRedirectHost
		}
		target.refused(ctx, what, err.Code)
		refusalRecorded = true
		refusalLogger := recordOutcome(outcome, reason, "")
		if req.ClientName != "" {
			refusalLogger = refusalLogger.With(attr.SlogOAuthClientName(req.ClientName))
		}
		return writeDCRError(ctx, w, refusalLogger, http.StatusBadRequest, err.Code, err.Description)
	}
	defer func() {
		panicked := recover()
		if (retErr != nil || panicked != nil) && !refusalRecorded && !errors.Is(ctx.Err(), context.Canceled) {
			target.refused(ctx, mcpconnectionattempts.CodeInternalError, registrationRefusedInternal)
		}
		if panicked != nil {
			panic(panicked)
		}
	}()
	req.SetDefaults()
	if err := req.Validate(usersessions.RegistrableGrantTypes, usersessions.SupportedAuthMethods); err != nil {
		if oauthErr, ok := errors.AsType[*oauthwire.Error](err); ok {
			return refuse(oauthErr)
		}
		return oops.E(oops.CodeUnexpected, err, "validate DCR request").LogError(ctx, logger)
	}

	if err := oauthwire.ValidateRegistrationRedirectHosts(target.allowedRedirectHosts, req.RedirectURIs); err != nil {
		return refuse(err)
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
		return refuse(&oauthwire.Error{Code: "invalid_client_metadata", Description: fmt.Sprintf("unsupported token_endpoint_auth_method %q", req.TokenEndpointAuthMethod)})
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
		failureLogger := recordFailure()
		if errors.Is(err, pgx.ErrNoRows) {
			return oops.E(oops.CodeNotFound, err, "user_session_issuer not found").LogError(ctx, failureLogger)
		}
		return oops.E(oops.CodeUnexpected, err, "failed to create MCP sign-in client").LogError(ctx, failureLogger)
	}

	// A usable client exists from here on, so the request counts as
	// registered even if writing the response below fails. A log monitor
	// matches this message, so it keeps its wording.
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

// registrationBody is a registration request body that remembers whether
// reading it failed, as opposed to ending with io.EOF.
// errTrailingRegistrationData is a registration body that holds more after
// its client metadata document.
var errTrailingRegistrationData = errors.New("registration request body holds more than one JSON value")

type registrationBody struct {
	// body is the request body being read.
	body io.Reader

	// failed is the first error a read returned other than io.EOF.
	failed error
}

func (b *registrationBody) Read(p []byte) (int, error) {
	n, err := b.body.Read(p)
	if err != nil && err != io.EOF && b.failed == nil {
		b.failed = err
	}
	return n, err //nolint:wrapcheck // io.Reader callers compare the io.EOF sentinel by identity.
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
