// The workload assertion grant: a workload presents the identity token its
// platform issued and receives a resource-scoped Speakeasy session (RFC 7523 §2.1).
// It holds no client registration and receives no refresh token; when the
// session lapses it presents a fresh platform token.

package mcp

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"strconv"
	"time"

	"github.com/go-jose/go-jose/v4/jwt"
	"github.com/google/uuid"
	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"
	"go.opentelemetry.io/otel/metric"

	"github.com/speakeasy-api/gram/server/internal/agents/runtimepolicy"
	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/audit/securityevent"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/guardian"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionattempts"
	"github.com/speakeasy-api/gram/server/internal/o11y"
	"github.com/speakeasy-api/gram/server/internal/oautherr"
	"github.com/speakeasy-api/gram/server/internal/oauthwire"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/ratelimit"
	"github.com/speakeasy-api/gram/server/internal/urn"
	assertioncore "github.com/speakeasy-api/gram/server/internal/usersessions/assertion"
	"github.com/speakeasy-api/gram/server/internal/usersessions/assertion/workload"
	"github.com/speakeasy-api/gram/server/internal/usersessions/jwks"
	"github.com/speakeasy-api/gram/server/internal/usersessions/replay"
	usersessions_repo "github.com/speakeasy-api/gram/server/internal/usersessions/repo"
	"github.com/speakeasy-api/gram/server/internal/workloadidentity"
	workloadidentity_repo "github.com/speakeasy-api/gram/server/internal/workloadidentity/repo"
	workloadpolicy_repo "github.com/speakeasy-api/gram/server/internal/workloadpolicy/repo"
)

// workloadAssertionMaxLifetime bounds how far ahead an accepted assertion's
// exp may lie. Platform identity tokens are short-lived, and the replay guard
// holds each identifier for this long, so the bound is kept tight.
const workloadAssertionMaxLifetime = time.Hour

// workloadAssertionMaxBytes bounds the assertion read before verification,
// matching the verifier's own limit.
const workloadAssertionMaxBytes = 8 * 1024

// workloadSessionLifetime is how long a workload session stays authorized. It
// sits inside the 300 s to 86,400 s range clients such as Claude Tag cache, and
// bounds how often each workload exchanges.
const workloadSessionLifetime = 15 * time.Minute

// workloadGrantUnavailableRetryAfter is the Retry-After sent when a stage the
// grant depends on is unavailable rather than refusing.
const workloadGrantUnavailableRetryAfter = 5 * time.Second

var (
	// Key refreshes are rare rotations; the fleet-wide budget lets each
	// replica converge while bounding random-kid probes.
	workloadKeyRefreshRate = ratelimit.PerMinute(10)

	// Cold and forced key fetches share one budget per authorization server.
	workloadKeyFetchRate = ratelimit.PerMinute(30)
)

// workloadGrant holds the stages of the workload assertion grant.
type workloadGrant struct {
	issuers    *workloadIssuerAdmission
	identities workloadIdentityLookup
	verifier   *workload.Verifier
	// deviceKeys resolves the key registered for a device subject, for issuers
	// whose assertions verify per device. Nil refuses every such assertion.
	deviceKeys workloadDeviceKeyLookup
}

// workloadDeviceKeyLookup returns the key registered for a device subject under
// an issuer, or workloadidentity.ErrDeviceKeyNotFound.
type workloadDeviceKeyLookup func(ctx context.Context, organizationID string, issuerID uuid.UUID, subject string) (workloadidentity.DeviceKey, error)

// workloadDeviceKeyStoreLookup reads a device's registered key from the store.
func workloadDeviceKeyStoreLookup(db workloadidentity_repo.DBTX) workloadDeviceKeyLookup {
	return func(ctx context.Context, organizationID string, issuerID uuid.UUID, subject string) (workloadidentity.DeviceKey, error) {
		key, err := workloadidentity.DeviceKeySet(ctx, db, workloadidentity.DeviceKeyParams{
			OrganizationID:   organizationID,
			WorkloadIssuerID: issuerID,
			Subject:          subject,
		})
		if err != nil {
			return workloadidentity.DeviceKey{}, fmt.Errorf("resolve workload device key: %w", err)
		}
		return key, nil
	}
}

// newWorkloadGrant assembles the grant over the database and the shared Redis
// client, or returns nil when there is no Redis. The replay guard cannot
// promise single use without a shared store, so a surface built without one
// refuses the grant rather than accepting replays.
func newWorkloadGrant(db *pgxpool.Pool, redisClient *redis.Client, policy *guardian.Policy, meterProvider metric.MeterProvider, logger *slog.Logger) *workloadGrant {
	if redisClient == nil {
		return nil
	}
	store := ratelimit.NewRedisStore(redisClient)
	keys, err := jwks.NewKeyResolver(
		jwks.NewResolver(policy, meterProvider, logger),
		jwks.NewMemoryCache(),
		ratelimit.New(store, "workload_assertion_jwks_refresh", workloadKeyRefreshRate),
		ratelimit.New(store, "workload_assertion_jwks_fetch", workloadKeyFetchRate),
		logger,
	)
	if err != nil {
		logger.ErrorContext(context.Background(), "workload assertion key resolver unavailable, the workload grant will be refused", attr.SlogError(err))
		return nil
	}
	guard, err := replay.NewRedisGuard(redisClient, "workload_assertion_jti", assertioncore.ReplayHoldFor(workloadAssertionMaxLifetime))
	if err != nil {
		logger.ErrorContext(context.Background(), "workload assertion replay guard unavailable, the workload grant will be refused", attr.SlogError(err))
		return nil
	}
	verifier, err := workload.NewVerifier(keys, guard)
	if err != nil {
		logger.ErrorContext(context.Background(), "workload assertion verifier unavailable, the workload grant will be refused", attr.SlogError(err))
		return nil
	}
	return &workloadGrant{
		issuers:    newWorkloadIssuerAdmission(workloadIssuerStoreLookup(db), newWorkloadIssuerLookupBudget(redisClient, meterProvider)),
		identities: workloadIdentityStoreLookup(db),
		verifier:   verifier,
		deviceKeys: budgetedDeviceKeyLookup(workloadDeviceKeyStoreLookup(db), newWorkloadDeviceKeyLookupBudget(redisClient, meterProvider)),
	}
}

// workloadIssuerStoreLookup resolves an assertion's iss to a workload issuer in
// the tenancy's project or the organization above it.
func workloadIssuerStoreLookup(db workloadidentity_repo.DBTX) workloadIssuerLookup {
	return func(ctx context.Context, tenancy workloadTenancy, issuerURL string) (workloadidentity_repo.WorkloadIssuer, bool, error) {
		issuer, err := workloadidentity.ResolveIssuerByURL(ctx, db, workloadidentity.ResolveIssuerParams{
			OrganizationID: tenancy.OrganizationID,
			ProjectID:      uuid.NullUUID{UUID: tenancy.ProjectID, Valid: tenancy.ProjectID != uuid.Nil},
			IssuerURL:      issuerURL,
		})
		switch {
		case errors.Is(err, workloadidentity.ErrIssuerNotFound):
			var notFound workloadidentity_repo.WorkloadIssuer
			return notFound, false, nil
		case err != nil:
			return workloadidentity_repo.WorkloadIssuer{}, false, fmt.Errorf("resolve workload issuer by url: %w", err)
		}
		return issuer, true, nil
	}
}

// workloadIdentityStoreLookup reports whether the tenant admits a workload.
func workloadIdentityStoreLookup(db workloadidentity_repo.DBTX) workloadIdentityLookup {
	return func(ctx context.Context, identity workloadIdentity) (bool, error) {
		admitted, err := workloadidentity.IsAdmitted(ctx, db, workloadidentity.AdmissionParams{
			OrganizationID:   identity.OrganizationID,
			ProjectID:        identity.ProjectID,
			WorkloadIssuerID: identity.WorkloadIssuerID,
			Subject:          identity.ExternalSubject,
		})
		if err != nil {
			return false, fmt.Errorf("check workload admission: %w", err)
		}
		return admitted, nil
	}
}

// workloadGrantOutcome is how a refused grant answers on the wire. A string
// so it can be logged, or carried as a metric dimension, by value.
type workloadGrantOutcome string

const (
	// workloadGrantRefused answers invalid_grant, identically for every
	// issuer and reason.
	workloadGrantRefused workloadGrantOutcome = "refused"
	// workloadGrantUnavailable answers 503: a stage reached no decision.
	workloadGrantUnavailable workloadGrantOutcome = "unavailable"
	// workloadGrantRateLimited answers 429 with the limiter's Retry-After.
	workloadGrantRateLimited workloadGrantOutcome = "rate_limited"
)

// workloadGrantError is a stage's refusal of the grant. The reason is a
// stable diagnostic code for logs; the wire never carries it.
type workloadGrantError struct {
	reason     string
	outcome    workloadGrantOutcome
	retryAfter time.Duration
	err        error
}

func (e *workloadGrantError) Error() string { return fmt.Sprintf("%s: %v", e.reason, e.err) }
func (e *workloadGrantError) Unwrap() error { return e.err }

func refuseWorkloadGrant(reason string, err error) error {
	return &workloadGrantError{reason: reason, outcome: workloadGrantRefused, retryAfter: 0, err: err}
}

func workloadGrantStageUnavailable(reason string, err error) error {
	return &workloadGrantError{reason: reason, outcome: workloadGrantUnavailable, retryAfter: workloadGrantUnavailableRetryAfter, err: err}
}

var errGatewayMachineAccessDisabled = errors.New("gateway machine access is disabled")

// presentedWorkload is what an assertion claims before and after verification:
// the iss and sub it presented, and the issuer row iss resolved to once it
// has. It is what a rejection log line records.
type presentedWorkload struct {
	issuerURL              string
	subject                string
	issuerID               uuid.UUID
	jwksURI                string
	assertionPolicyChecked bool
	allowAssertionReuse    bool

	// signatureVerified reports the assertion's signature verified, so issuer
	// and subject are proven even when a later check refused it.
	signatureVerified bool
}

// admitWorkloadAssertion runs the grant's verification stages in order:
// resolve iss to a workload issuer in the grant's tenancy, verify the
// assertion against that issuer's key set, then check the tenant admits the
// subject. Admission is the security boundary; every earlier stage only
// establishes that the platform minted the token.
//
// iss is read unverified to find the issuer, and sub to seed the expected
// subject; Verify checks both against the signed assertion before admission.
// issuerAdmissionRefusal maps an issuer admission or budget error to the
// grant refusal it answers with.
func issuerAdmissionRefusal(err error) error {
	switch {
	case errors.Is(err, errWorkloadIssuerUntrusted):
		return refuseWorkloadGrant("issuer_untrusted", err)
	case errors.Is(err, errWorkloadIssuerLookupRateLimited):
		refusal := &workloadGrantError{reason: "issuer_lookup_rate_limited", outcome: workloadGrantRateLimited, retryAfter: 0, err: err}
		if limited, ok := errors.AsType[*workloadIssuerRateLimitedError](err); ok {
			refusal.retryAfter = limited.retryAfter
		}
		return refusal
	default:
		return workloadGrantStageUnavailable("issuer_lookup_unavailable", err)
	}
}

// precheckWorkloadClaims refuses what admission refuses before it spends any
// issuer lookup budget, so a caller that charges the budget itself can refuse
// the same assertions the same way first.
func precheckWorkloadClaims(claims jwt.Claims) error {
	switch {
	case len(claims.Audience) != 1:
		// A token naming several audiences is valid at each of them; the
		// grant accepts only one minted for this authorization server alone.
		return refuseWorkloadGrant("assertion_audience_not_single", fmt.Errorf("aud names %d values", len(claims.Audience)))
	case claims.Subject == "" || claims.Subject == claims.Issuer:
		return refuseWorkloadGrant("assertion_subject_invalid", errors.New("sub is empty or equals iss"))
	case claims.Issuer == "":
		// No row can describe an empty iss; admission refuses it unspent too.
		return refuseWorkloadGrant("issuer_untrusted", fmt.Errorf("%w: %w", errWorkloadIssuerUntrusted, workloadidentity.ErrIssuerURLInvalid))
	}
	return nil
}

func admitWorkloadAssertion(
	ctx context.Context,
	grant *workloadGrant,
	tenancy workloadTenancy,
	audiences []string,
	raw string,
) (presentedWorkload, error) {
	presented := presentedWorkload{
		issuerURL: "", subject: "", issuerID: uuid.Nil, jwksURI: "",
		assertionPolicyChecked: false, allowAssertionReuse: false, signatureVerified: false,
	}

	token, err := assertioncore.ParseSigned(raw, workloadAssertionMaxBytes)
	if err != nil {
		return presented, refuseWorkloadGrant(string(workload.ReasonMalformed), err)
	}
	var claims jwt.Claims
	if err := token.UnsafeClaimsWithoutVerification(&claims); err != nil {
		return presented, refuseWorkloadGrant(string(workload.ReasonMalformed), err)
	}
	presented.issuerURL = claims.Issuer
	presented.subject = claims.Subject

	if err := precheckWorkloadClaims(claims); err != nil {
		return presented, err
	}

	issuer, err := grant.issuers.admit(ctx, tenancy, claims.Issuer)
	if err != nil {
		return presented, issuerAdmissionRefusal(err)
	}
	presented.issuerID = issuer.ID
	presented.jwksURI = issuer.JwksUri
	presented.assertionPolicyChecked = true
	presented.allowAssertionReuse = issuer.AllowAssertionReuse.Valid && issuer.AllowAssertionReuse.Bool

	keyID := ""
	if len(token.Headers) == 1 {
		keyID = token.Headers[0].KeyID
	}
	source, err := grant.assertionKeySource(ctx, tenancy, &issuer, claims.Subject, keyID)
	if err != nil {
		return presented, err
	}

	if _, err := grant.verifier.Verify(ctx, raw, workload.Expectation{
		Issuer:              issuer.Issuer,
		Subject:             claims.Subject,
		KeySource:           source,
		ReplayIssuer:        tenancy.UserSessionIssuerID.String(),
		ReplayParty:         issuer.ID.String(),
		Audiences:           audiences,
		MaxLifetime:         workloadAssertionMaxLifetime,
		AllowAssertionReuse: presented.allowAssertionReuse,
	}); err != nil {
		if rejected, ok := errors.AsType[*workload.Error](err); ok && rejected.SignatureVerified {
			presented.signatureVerified = true
			presented.subject = rejected.Subject
		}
		reason := workload.ReasonOf(err)
		switch {
		case errors.Is(err, jwks.ErrRefreshRateLimited), errors.Is(err, jwks.ErrFetchRateLimited):
			// The key set could not be consulted, which decides nothing about
			// the assertion's kid.
			return presented, workloadGrantStageUnavailable("issuer_keys_rate_limited", err)
		}
		switch reason {
		case workload.ReasonKeyUnresolvable, workload.ReasonReplayStoreUnavailable:
			return presented, workloadGrantStageUnavailable(string(reason), err)
		case workload.ReasonVerifierMisconfigured, "":
			return presented, fmt.Errorf("verify workload assertion: %w", err)
		default:
			return presented, refuseWorkloadGrant(string(reason), err)
		}
	}

	presented.signatureVerified = true

	err = admitWorkloadIdentity(ctx, grant.identities, tenancy, issuer.ID, claims.Subject)
	switch {
	case errors.Is(err, errWorkloadNotAdmitted):
		return presented, refuseWorkloadGrant("subject_not_admitted", err)
	case err != nil:
		return presented, workloadGrantStageUnavailable("subject_admission_unavailable", err)
	}

	return presented, nil
}

// assertionKeySource returns the keys an assertion must verify against: the one
// key registered for a device subject, or the issuer's remote key set. The
// unverified sub and kid only select the key; Verify checks the signed sub.
func (grant *workloadGrant) assertionKeySource(ctx context.Context, tenancy workloadTenancy, issuer *workloadidentity_repo.WorkloadIssuer, subject, keyID string) (jwks.Source, error) {
	// Any key_source other than none or device_keys fails closed rather than
	// quietly falling back to the remote key set.
	if issuer.KeySource.Valid && !workloadidentity.IsDeviceKeyIssuer(*issuer) {
		return jwks.Source{}, refuseWorkloadGrant("issuer_key_source_unknown", fmt.Errorf("unknown issuer key source %q", issuer.KeySource.String))
	}
	if !workloadidentity.IsDeviceKeyIssuer(*issuer) {
		source, err := workloadIssuerKeySource(tenancy, issuer)
		if err != nil {
			return jwks.Source{}, refuseWorkloadGrant("issuer_jwks_uri_invalid", err)
		}
		return source, nil
	}

	if grant.deviceKeys == nil {
		return jwks.Source{}, refuseWorkloadGrant("device_key_not_registered", errors.New("no device key store is configured"))
	}
	key, err := grant.deviceKeys(ctx, tenancy.OrganizationID, issuer.ID, subject)
	switch {
	case errors.Is(err, workloadidentity.ErrDeviceKeyNotFound):
		return jwks.Source{}, refuseWorkloadGrant("device_key_not_registered", err)
	case errors.Is(err, errWorkloadDeviceKeyLookupRateLimited):
		refusal := &workloadGrantError{reason: "device_key_lookup_rate_limited", outcome: workloadGrantRateLimited, retryAfter: 0, err: err}
		if limited, ok := errors.AsType[*workloadDeviceKeyRateLimitedError](err); ok {
			refusal.retryAfter = limited.retryAfter
		}
		return jwks.Source{}, refusal
	case err != nil:
		return jwks.Source{}, workloadGrantStageUnavailable("device_key_unavailable", err)
	}
	if keyID == "" || keyID != key.Thumbprint {
		return jwks.Source{}, refuseWorkloadGrant("device_key_id_mismatch", errors.New("assertion kid does not name the device's registered key"))
	}
	source, err := jwks.NewInlineSource(key.KeySet)
	if err != nil {
		return jwks.Source{}, fmt.Errorf("build device key source: %w", err)
	}
	return source, nil
}

// workloadAssertionGrantAdvertised reports whether the endpoint's metadata
// lists the grant: the deployment serves it, and the endpoint can carry the
// agent session policy a workload session is minted with.
//
// Deliberately decided from the resolved endpoint alone. This runs on
// `/.well-known` metadata, which every MCP client hits during discovery
// without authenticating, so it reads no rollout state and makes no lookup of
// its own. The organization's rollout is evaluated at the token endpoint,
// which is where a grant is accepted or refused; metadata is advisory, and
// clients cache it for their whole process lifetime anyway.
func (s *Service) workloadAssertionGrantAdvertised(endpoint *ResolvedMcpEndpoint) bool {
	if s.workloadGrant == nil {
		return false
	}
	if _, ok := agentAuthorizationTarget(endpoint); ok {
		return true
	}
	gateway, err := gatewayTargetFromEndpoint(endpoint)
	if err != nil {
		return false
	}
	_, ok := gateway.authorizationTarget(endpoint.ProjectID)
	return ok
}

// handleWorkloadAssertionGrant exchanges a workload's platform-issued
// identity token for a resource-scoped session. It is the JWT bearer grant's
// clientless branch: a request presenting client authentication is the ID-JAG
// exchange and never reaches it.
//
// The wire never distinguishes an untrusted issuer from an unadmitted subject,
// or either from a failed signature: every refusal is the same invalid_grant,
// because telling them apart would read the tenant's trust policy back to an
// unauthenticated caller. The logs do tell them apart, by reason code.
func (s *Service) handleWorkloadAssertionGrant(
	ctx context.Context,
	w http.ResponseWriter,
	r *http.Request,
	endpoint *ResolvedMcpEndpoint,
	creds presentedClientCredentials,
	baseURL string,
	logger *slog.Logger,
) error {
	if refused, err := s.refuseUnservedWorkloadGrant(ctx, w, r, creds, logger); refused {
		return err
	}

	// Until the assertion's signature verifies, nothing proves a real workload: a refusal is a metric, never a row.
	assertion := r.PostForm.Get(oauthwire.ParamAssertion)
	resources := r.PostForm[oauthwire.ParamResource]
	switch {
	case assertion == "":
		s.metrics.RecordConnectionRefusalWithoutRow(ctx, "token_"+string(workload.ReasonAssertionMissing))
		return writeTokenError(ctx, w, logger, http.StatusBadRequest, oautherr.CodeInvalidRequest, "assertion is required")
	case len(resources) == 0:
		s.metrics.RecordConnectionRefusalWithoutRow(ctx, "token_resource_missing")
		return writeTokenError(ctx, w, logger, http.StatusBadRequest, oautherr.CodeInvalidTarget, "resource is required")
	}
	canonicalResource, err := endpoint.RootURL(baseURL)
	if err != nil {
		return oops.E(oops.CodeUnexpected, err, "build workload grant resource identifier").LogError(ctx, logger)
	}
	if err := oauthwire.ValidateResourceIndicators(resources, canonicalResource); err != nil {
		s.metrics.RecordConnectionRefusalWithoutRow(ctx, "token_resource_mismatch")
		return writeTokenOAuthError(ctx, w, logger, http.StatusBadRequest, err)
	}

	urls, err := s.requestAuthorizationServerURLs(ctx, endpoint, baseURL)
	if err != nil {
		return oops.E(oops.CodeUnexpected, err, "build workload assertion audiences").LogError(ctx, logger)
	}
	presented, err := admitWorkloadAssertion(ctx, s.workloadGrant, endpoint.workloadTenancy(), []string{urls.Issuer, urls.Token}, assertion)
	if err != nil && !presented.signatureVerified {
		return s.refuseUnverifiedWorkloadGrant(ctx, w, logger, presented, err)
	}

	subject := urn.NewWorkloadSubject(presented.issuerID, presented.subject)
	t := s.connections.Track(connectionScope(endpoint, mcpconnectionattempts.AppWorkload), mcpconnectionattempts.StepInboundToken,
		workloadGrantRowOptions(r, endpoint.UserSessionIssuerID, presented, subject)...)
	defer t.Finish(ctx)
	if err != nil {
		refuseWorkloadGrantRow(ctx, t, err)
		return s.writeWorkloadGrantRefusal(ctx, w, logger, presented, err)
	}

	if _, _, err := subject.Workload(); err != nil {
		refusal := refuseWorkloadGrant("assertion_subject_invalid", err)
		refuseWorkloadGrantRow(ctx, t, refusal)
		return s.writeWorkloadGrantRefusal(ctx, w, logger, presented, refusal)
	}
	target, ok := agentAuthorizationTarget(endpoint)
	if gateway, gatewayErr := gatewayTargetFromEndpoint(endpoint); gatewayErr == nil {
		target, ok = gateway.authorizationTarget(endpoint.ProjectID)
		if ok {
			enabled, rolloutErr := s.gatewayMachineAccess(ctx, gateway)
			if rolloutErr != nil {
				refusal := workloadGrantStageUnavailable("gateway_machine_access_rollout_unavailable", rolloutErr)
				refuseWorkloadGrantRow(ctx, t, refusal)
				return s.writeWorkloadGrantRefusal(ctx, w, logger, presented, refusal)
			}
			if !enabled {
				refusal := refuseWorkloadGrant("gateway_machine_access_disabled", errGatewayMachineAccessDisabled)
				refuseWorkloadGrantRow(ctx, t, refusal)
				return s.writeWorkloadGrantRefusal(ctx, w, logger, presented, refusal)
			}
		}
	}
	if !ok {
		refusal := refuseWorkloadGrant("endpoint_not_agent_addressable", errors.New("endpoint cannot carry an agent session policy"))
		refuseWorkloadGrantRow(ctx, t, refusal)
		return s.writeWorkloadGrantRefusal(ctx, w, logger, presented, refusal)
	}
	version := runtimepolicy.IssuedDelegatedPolicyVersion
	delegatedGrants, err := encodeAgentSessionPolicy(*target, version)
	if err != nil {
		t.Refuse(ctx, mcpconnectionattempts.CodeInternalError)
		return oops.E(oops.CodeUnexpected, err, "encode workload session policy").LogError(ctx, logger)
	}
	// The same check the MCP side applies to the stored row, so a session it
	// would refuse is never written.
	credential, err := loadWorkloadSessionCredential(
		endpoint, subject, subject, pgtype.Text{String: endpoint.OrganizationID, Valid: true},
		delegatedGrants, pgtype.Int4{Int32: int32(version), Valid: true},
	)
	if err != nil {
		t.Refuse(ctx, mcpconnectionattempts.CodeInternalError)
		return oops.E(oops.CodeUnexpected, err, "validate workload session policy").LogError(ctx, logger)
	}
	issuerURL, err := s.issuerURL(endpoint, baseURL)
	if err != nil {
		t.Refuse(ctx, mcpconnectionattempts.CodeInternalError)
		return oops.E(oops.CodeUnexpected, err, "build issuer URL").LogError(ctx, logger)
	}

	requested, err := parseRequestedAuthClients(r.PostForm[tokenParamUpstreamAuthClient])
	if err != nil {
		t.Refuse(ctx, mcpconnectionattempts.CodeInvalidRequest, mcpconnectionattempts.Detail(tokenParamUpstreamAuthClient))
		return err
	}
	projectID := endpoint.ProjectID
	return s.issueWorkloadGrantSession(ctx, w, logger, workloadGrantIssuance{
		client: nil, beforeCommit: nil, tracker: t,
		presented:            presented,
		credential:           credential,
		projectID:            &projectID,
		endpoint:             endpoint,
		recordsSignIn:        true,
		choosesUpstream:      true,
		requestedAuthClients: requested,
		session: workloadSessionIssuance(workloadSessionTarget{
			userSessionIssuerID: endpoint.UserSessionIssuerID,
			projectID:           endpoint.ProjectID,
			organizationID:      endpoint.OrganizationID,
			issuer:              issuerURL,
			audience:            canonicalResource,
		}, subject, credential),
	})
}

// refuseUnverifiedWorkloadGrant answers a workload grant refused before its assertion's signature
// verified. Nothing proves a real workload yet, so the refusal is a metric, never a row.
func (s *Service) refuseUnverifiedWorkloadGrant(ctx context.Context, w http.ResponseWriter, logger *slog.Logger, presented presentedWorkload, err error) error {
	reason := "workload_grant_failed"
	if refusal, ok := errors.AsType[*workloadGrantError](err); ok {
		reason = refusal.reason
	}
	s.metrics.RecordConnectionRefusalWithoutRow(ctx, "token_"+reason)
	return s.writeWorkloadGrantRefusal(ctx, w, logger, presented, err)
}

// workloadGrantRowOptions describe a workload grant whose assertion's signature verified. Anyone
// can mint new subjects at a public issuer, so its refusals fold per workload issuer.
func workloadGrantRowOptions(r *http.Request, userSessionIssuerID uuid.UUID, presented presentedWorkload, subject urn.SessionSubject) []mcpconnectionattempts.Option {
	return []mcpconnectionattempts.Option{
		mcpconnectionattempts.FromRequest(r), mcpconnectionattempts.Grant(oauthwire.GrantTypeJWTBearer),
		mcpconnectionattempts.UserSessionIssuer(userSessionIssuerID), mcpconnectionattempts.Subject(&subject),
		mcpconnectionattempts.FoldRefusedSubjects("workload_issuer:" + presented.issuerID.String()),
	}
}

// trackSharedWorkloadGrant follows a verified workload grant at a shared authorization server,
// which serves every MCP server of its issuer, so its row names the issuer and no one server.
func (s *Service) trackSharedWorkloadGrant(r *http.Request, issuer *sharedIssuer, presented presentedWorkload, subject urn.SessionSubject) *mcpconnectionattempts.Tracker {
	shared := issuer.authorizationServer
	scope := mcpconnectionattempts.AuthorizationServerScope(issuer.organizationID, shared.projectID, shared.issuerID, mcpconnectionattempts.AppWorkload)
	return s.connections.Track(scope, mcpconnectionattempts.StepInboundToken, workloadGrantRowOptions(r, shared.issuerID, presented, subject)...)
}

// refuseUnservedWorkloadGrant refuses a workload grant the deployment does
// not serve, and reports whether it did. A deployment without the grant's
// dependencies answers as it did before the grant existed.
func (s *Service) refuseUnservedWorkloadGrant(
	ctx context.Context,
	w http.ResponseWriter,
	r *http.Request,
	creds presentedClientCredentials,
	logger *slog.Logger,
) (bool, error) {
	if s.workloadGrant == nil {
		return true, refuseClientlessTokenGrant(ctx, w, r, creds, logger)
	}
	return false, nil
}

// workloadGrantIssuance is a workload grant whose assertion verified, ready
// for admission and minting.
type workloadGrantIssuance struct {
	client       *usersessions_repo.UserSessionClient
	beforeCommit func(context.Context, pgx.Tx, *mintedSession) error

	// tracker records the grant's connection row, or nil for none.
	tracker *mcpconnectionattempts.Tracker

	// presented is the identity the assertion presented, for logs.
	presented presentedWorkload

	// credential is the ceiling the session is minted with.
	credential workloadSessionCredential

	// projectID is the project admission acts in, or nil for none.
	projectID *uuid.UUID

	// endpoint is the one MCP server a grant naming a resource is minted for;
	// admission also checks the agent may connect to it. Nil for a session
	// minted for all of an issuer's MCP servers, each of which checks on use.
	endpoint *ResolvedMcpEndpoint

	// session is the session issueSession mints.
	session sessionIssuance

	// choosesUpstream decides the session's upstream credential choices for
	// endpoint before minting, from requestedAuthClients and the workload's
	// issuance profile. Assistant workloads bind execution profiles instead.
	choosesUpstream bool

	// requestedAuthClients are the token request's per-server choices.
	requestedAuthClients map[uuid.UUID]headlessChoice

	// recordsSignIn records the grant as a workload sign-in in the security
	// log. Only the grant for one MCP server sets it: a session for all of an
	// issuer's servers, and the platform and inference grants, are also what
	// assistant runtimes exchange on every start, which the security log does
	// not follow.
	recordsSignIn bool
}

// workloadSessionTarget is where a workload session is minted.
type workloadSessionTarget struct {
	// userSessionIssuerID is the issuer the session row belongs to.
	userSessionIssuerID uuid.UUID

	// projectID and organizationID scope the issuer lookup that bounds the
	// session's lifetime; projectID is uuid.Nil for an organization issuer.
	projectID uuid.UUID

	// organizationID is the organization the session acts in.
	organizationID string

	// issuer is the access token's `iss`.
	issuer string

	// audience is the access token's audience.
	audience string
}

// workloadSessionIssuance is the session a workload grant mints at target:
// for subject with credential as its ceiling, clientless, never refreshable,
// and authorized for exactly as long as its access token.
func workloadSessionIssuance(target workloadSessionTarget, subject urn.SessionSubject, credential workloadSessionCredential) sessionIssuance {
	lifetime := workloadSessionLifetime
	return sessionIssuance{
		UserSessionIssuerID:    target.userSessionIssuerID,
		ProjectID:              target.projectID,
		OrganizationID:         target.organizationID,
		Issuer:                 target.issuer,
		Audience:               target.audience,
		Resource:               "",
		Refreshable:            false,
		StoresRefreshHash:      false,
		Subject:                subject,
		AuthorizerUserID:       pgtype.Text{String: "", Valid: false},
		DelegatedGrants:        credential.DelegatedGrants,
		DelegatedGrantsVersion: pgtype.Int4{Int32: credential.DelegatedGrantsVersion, Valid: true},
		ToolSelection:          nil,
		AuthorizationExpiresAt: nil,
		DesiredSessionDuration: &lifetime,
		Replayable:             false,
		SignInID:               uuid.NullUUID{UUID: uuid.Nil, Valid: false},
		CredentialID:           uuid.NullUUID{UUID: uuid.Nil, Valid: false},
		UpstreamClientPicks:    nil,
		AuthClientPicks:        nil,
		DeferredServerIDs:      nil,
		Catalog:                nil,
	}
}

// issueWorkloadGrantSession admits a verified workload grant and mints its
// session.
//
// Admission is the one the MCP side runs on every request with the session,
// so a workload with no live assigned agent is refused here rather than on
// first use, where the client would exchange again and loop. The session does
// not exist yet, but authz treats an AuthContext without a session as an
// internal call, so a namespaced id makes this context session-like.
func (s *Service) issueWorkloadGrantSession(ctx context.Context, w http.ResponseWriter, logger *slog.Logger, grant workloadGrantIssuance) error {
	minted, err := s.mintWorkloadGrantSession(ctx, logger, grant)
	if err != nil {
		refuseWorkloadGrantRow(ctx, grant.tracker, err)
		if _, ok := errors.AsType[*workloadGrantError](err); ok {
			return s.writeWorkloadGrantRefusal(ctx, w, logger, grant.presented, err)
		}
		return err
	}

	if err := writeTokenSuccess(ctx, w, logger, minted.Body); err != nil {
		grant.tracker.Refuse(ctx, mcpconnectionattempts.CodeInternalError, mcpconnectionattempts.Detail("response_not_written"))
		return err
	}
	grant.tracker.Succeed(ctx, mcpconnectionattempts.ResultSignedIn, mcpconnectionattempts.UserSession(minted.ID))
	logger.InfoContext(ctx, "workload session issued",
		attr.SlogOAuthGrant(oauthwire.GrantTypeJWTBearer),
		attr.SlogWorkloadIssuerID(grant.presented.issuerID.String()),
		attr.SlogWorkloadSubject(grant.presented.subject),
		attr.SlogOAuthTokenAudience([]string{minted.Audience}),
		attr.SlogUserSessionID(minted.ID.String()),
	)
	return nil
}

// lockWorkloadAssertionPolicy fences issuer-policy changes through commit.
// The transaction must use REPEATABLE READ: an issuer update while acquiring its
// lock fails closed. Admission and assignment are evaluated in that consistent
// snapshot, not promised to include child-only changes committed during a lock
// wait (those mutations need not update the issuer row).
func lockWorkloadAssertionPolicy(ctx context.Context, dbtx pgx.Tx, organizationID string, projectIDPtr *uuid.UUID, presented presentedWorkload) error {
	if presented.assertionPolicyChecked {
		// Policy and admission writes take this same issuer lock. Hold it through
		// snapshot-based admission and commit; verification's earlier policy read
		// alone cannot authorize an exchange racing a policy disable.
		if _, err := workloadpolicy_repo.New(dbtx).LockWorkloadIssuerForWrite(ctx, workloadpolicy_repo.LockWorkloadIssuerForWriteParams{
			OrganizationID: organizationID, ID: presented.issuerID,
		}); err != nil {
			if pgErr, ok := errors.AsType[*pgconn.PgError](err); ok && pgErr.Code == pgerrcode.SerializationFailure {
				return refuseWorkloadGrant("issuer_policy_changed", err)
			}
			if errors.Is(err, pgx.ErrNoRows) {
				return refuseWorkloadGrant("issuer_untrusted", err)
			}
			return workloadGrantStageUnavailable("issuer_lookup_unavailable", err)
		}
		projectID := uuid.NullUUID{UUID: uuid.Nil, Valid: false}
		if projectIDPtr != nil {
			projectID = uuid.NullUUID{UUID: *projectIDPtr, Valid: true}
		}
		issuer, err := workloadidentity.ResolveIssuerByURL(ctx, dbtx, workloadidentity.ResolveIssuerParams{
			OrganizationID: organizationID,
			ProjectID:      projectID,
			IssuerURL:      presented.issuerURL,
		})
		if errors.Is(err, workloadidentity.ErrIssuerNotFound) {
			return refuseWorkloadGrant("issuer_untrusted", err)
		}
		if err != nil {
			return workloadGrantStageUnavailable("issuer_lookup_unavailable", err)
		}
		if !workloadAssertionPolicyMatches(issuer, presented) {
			return refuseWorkloadGrant("issuer_policy_changed", errors.New("workload issuer policy changed during verification"))
		}
		admitted, err := workloadidentity.IsAdmitted(ctx, dbtx, workloadidentity.AdmissionParams{
			OrganizationID: organizationID, ProjectID: projectID,
			WorkloadIssuerID: issuer.ID, Subject: presented.subject,
		})
		if err != nil {
			return workloadGrantStageUnavailable("subject_admission_unavailable", err)
		}
		if !admitted {
			return refuseWorkloadGrant("subject_not_admitted", errWorkloadNotAdmitted)
		}
	}

	return nil
}

// admitWorkloadGrantInTx revalidates assignment and R/A/O policies without
// acquiring a second pool connection while the issuer row is locked.
func (s *Service) admitWorkloadGrantInTx(ctx context.Context, tx pgx.Tx, organizationID string, subject urn.SessionSubject, credential workloadSessionCredential) (context.Context, error) {
	ctx, err := s.prepareWorkloadSessionContext(ctx, organizationID, subject, credential)
	if err != nil {
		return ctx, err
	}
	admitted, err := s.authz.AdmitWorkloadSessionInTx(ctx, tx)
	if err != nil {
		return ctx, fmt.Errorf("admit workload grant in issuance transaction: %w", err)
	}
	return admitted, nil
}

// mintWorkloadGrantSession shares live workload admission and transactional issuance.
func (s *Service) mintWorkloadGrantSession(ctx context.Context, logger *slog.Logger, grant workloadGrantIssuance) (*mintedSession, error) {
	organizationID := grant.session.OrganizationID
	subject := grant.session.Subject

	authCtx, err := s.sessionAuthContext(ctx, organizationID, grant.projectID, "workload-grant:"+uuid.NewString())
	if err != nil {
		return nil, workloadGrantStageUnavailable("agent_admission_unavailable", err)
	}
	authorizationCtx := contextvalues.WithAuthenticatedActor(ctx, authCtx, urn.NewWorkloadPrincipal(grant.presented.issuerID, grant.presented.subject))
	authorizationCtx, err = s.admitWorkloadSession(authorizationCtx, organizationID, subject, grant.credential)
	if err == nil && grant.endpoint != nil {
		authorizationCtx, err = s.requireWorkloadSessionAuthorization(authorizationCtx, grant.endpoint, workloadSessionReachResource)
	}
	var workloadServers []consentAuthServer
	if err == nil && grant.endpoint != nil {
		authorizationCtx, workloadServers, err = s.requireGatewayWorkloadMember(authorizationCtx, logger, grant.endpoint)
	}
	if err == nil && grant.session.Audience == InferenceResource {
		err = s.authz.Require(authorizationCtx, authz.InferenceExecuteCheck(grant.session.ProjectID.String()))
	}
	if _, ok := errors.AsType[*workloadGrantError](err); ok {
		return nil, err
	}
	switch {
	case errors.Is(err, errCredentialRejected), err != nil && isCredentialDenial(err):
		return nil, refuseWorkloadGrant("agent_admission_denied", err)
	case err != nil:
		return nil, workloadGrantStageUnavailable("agent_admission_unavailable", err)
	}

	if grant.choosesUpstream && grant.endpoint != nil {
		caller := headlessCaller{clientID: uuid.NullUUID{UUID: uuid.Nil, Valid: false}, workloadIssuerID: uuid.NullUUID{UUID: grant.presented.issuerID, Valid: true}, workloadSubject: grant.presented.subject, connectsLater: false, workloadServers: workloadServers}
		// A workload cannot connect later, so nothing is deferred.
		upstreamPicks, authClientPicks, _, err := s.headlessAuthClientPicks(authorizationCtx, grant.endpoint, subject, caller, grant.requestedAuthClients)
		if err != nil {
			if _, ok := errors.AsType[*oops.OAuthError](err); ok {
				// The workload was admitted, so naming why its choice failed
				// tells it nothing about its own identity.
				return nil, err
			}
			return nil, workloadGrantStageUnavailable("upstream_choice_unavailable", err)
		}
		grant.session.UpstreamClientPicks = upstreamPicks
		grant.session.AuthClientPicks = authClientPicks
	}

	// A database that cannot start or commit the transaction is an outage,
	// not a verdict on the assertion: the caller is told to retry rather than
	// handed a permanent failure.
	dbtx, err := s.db.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadWrite, DeferrableMode: pgx.NotDeferrable, BeginQuery: "", CommitQuery: ""})
	if err != nil {
		return nil, workloadGrantStageUnavailable("session_persist_unavailable", err)
	}
	defer o11y.NoLogDefer(func() error { return dbtx.Rollback(ctx) })

	if err := lockWorkloadAssertionPolicy(ctx, dbtx, organizationID, grant.projectID, grant.presented); err != nil {
		return nil, err
	}
	// All database work after the lock uses dbtx, never another pool connection.
	authorizationCtx, err = s.admitWorkloadGrantInTx(authorizationCtx, dbtx, organizationID, subject, grant.credential)
	if err == nil {
		err = s.recheckWorkloadGrantAuthorization(authorizationCtx, grant)
	}
	if err != nil {
		if _, ok := errors.AsType[*workloadGrantError](err); ok {
			return nil, err
		}
		if errors.Is(err, errCredentialRejected) || isCredentialDenial(err) {
			return nil, refuseWorkloadGrant("agent_admission_denied", err)
		}
		return nil, workloadGrantStageUnavailable("agent_admission_unavailable", err)
	}

	minted, err := s.issueSession(authorizationCtx, grant.client, usersessions_repo.New(dbtx), grant.session, logger)
	if err != nil {
		return nil, err
	}
	if grant.recordsSignIn {
		projectID := uuid.NullUUID{UUID: uuid.Nil, Valid: false}
		if grant.projectID != nil {
			projectID = uuid.NullUUID{UUID: *grant.projectID, Valid: true}
		}
		if err := recordWorkloadSignIn(authorizationCtx, dbtx, time.Now(), organizationID, projectID, grant.presented); err != nil {
			return nil, workloadGrantStageUnavailable("sign_in_audit_unavailable", err)
		}
	}
	if grant.beforeCommit != nil {
		if err := grant.beforeCommit(authorizationCtx, dbtx, minted); err != nil {
			return nil, err
		}
	}

	if err := dbtx.Commit(ctx); err != nil {
		return nil, workloadGrantStageUnavailable("session_persist_unavailable", err)
	}

	return minted, nil
}

// recordWorkloadSignIn records an admitted workload's sign-in in the security
// log, attributed to the agent admission found it acts for, in the transaction
// that issues its credential. admitted must be the context workload admission
// returned.
func recordWorkloadSignIn(admitted context.Context, dbtx pgx.Tx, now time.Time, organizationID string, projectID uuid.NullUUID, presented presentedWorkload) error {
	workloadPrincipal := urn.NewWorkloadPrincipal(presented.issuerID, presented.subject)
	// Admission requires a live assigned agent, so the workload stands in only
	// if that contract changes.
	actor, ok := contextvalues.EffectiveAgent(admitted)
	if !ok {
		actor = workloadPrincipal
	}
	_, err := securityevent.LogWorkloadSignIn(admitted, dbtx, now, audit.LogWorkloadSignInEvent{
		OrganizationID:   organizationID,
		ProjectID:        projectID,
		Actor:            actor,
		ActorDisplayName: nil,
		ActorSlug:        nil,
		WorkloadURN:      workloadPrincipal,
		Metadata: audit.WorkloadSignInMetadata{
			Issuer:           presented.issuerURL,
			WorkloadIssuerID: presented.issuerID.String(),
			Subject:          presented.subject,
		},
	})
	if err != nil {
		return fmt.Errorf("record workload sign-in: %w", err)
	}
	return nil
}

// writeWorkloadGrantRefusal logs a refused grant with its reason and the
// presented identity, then answers without either. The assertion itself is
// never logged.
func (s *Service) writeWorkloadGrantRefusal(ctx context.Context, w http.ResponseWriter, logger *slog.Logger, presented presentedWorkload, err error) error {
	refusal, ok := errors.AsType[*workloadGrantError](err)
	if !ok {
		return oops.E(oops.CodeUnexpected, err, "workload assertion grant failed").LogError(ctx, logger)
	}

	issuerID := "unresolved"
	if presented.issuerID != uuid.Nil {
		issuerID = presented.issuerID.String()
	}
	logger.InfoContext(ctx, "workload assertion grant refused",
		attr.SlogOAuthGrant(oauthwire.GrantTypeJWTBearer),
		attr.SlogOAuthFailureReason(refusal.reason),
		attr.SlogWorkloadIssuerID(issuerID),
		attr.SlogWorkloadAssertionIssuer(presented.issuerURL),
		attr.SlogWorkloadSubject(presented.subject),
		attr.SlogError(refusal.err),
	)

	switch refusal.outcome {
	case workloadGrantRefused:
		return writeTokenError(ctx, w, logger, http.StatusBadRequest, oautherr.CodeInvalidGrant, "assertion is invalid")
	case workloadGrantRateLimited:
		w.Header().Set("Retry-After", retryAfterSeconds(refusal.retryAfter))
		return writeTokenError(ctx, w, logger, http.StatusTooManyRequests, oautherr.CodeTemporarilyUnavailable, "too many requests; retry later")
	case workloadGrantUnavailable:
		w.Header().Set("Retry-After", retryAfterSeconds(refusal.retryAfter))
		return writeTokenError(ctx, w, logger, http.StatusServiceUnavailable, oautherr.CodeTemporarilyUnavailable, "the token endpoint is temporarily unavailable")
	default:
		return oops.E(oops.CodeUnexpected, err, "unknown workload grant outcome").LogError(ctx, logger)
	}
}

// A stored-gateway workload session must reach at least one member. Project
// gateways are exempt from the non-empty check so a newly provisioned agent
// with zero project servers (or only built-in toolsets) can still exchange a
// workload token and discover servers as grants are added. Gateway entry and
// member authorization remain separate decisions: the endpoint grant admits
// the gateway, while the normal member snapshot applies visibility and each
// member's own mcp:connect authorization.
func (s *Service) requireGatewayWorkloadMember(ctx context.Context, logger *slog.Logger, endpoint *ResolvedMcpEndpoint) (context.Context, []consentAuthServer, error) {
	gateway, err := gatewayTargetFromEndpoint(endpoint)
	if err != nil {
		return ctx, nil, nil
	}
	if _, ok := gateway.authorizationTarget(endpoint.ProjectID); !ok {
		return ctx, nil, nil
	}

	ctx = authz.WithoutCredentialCeiling(ctx)
	var members []metaMember
	if endpoint.IsProjectGateway() {
		ctx, members, _, err = s.resolveOrganizationMemberSnapshot(ctx, logger, mandatorySurfaceGatewayMember, endpoint.OrganizationID, false, uuid.Nil, endpoint.ProjectID, false)
	} else {
		ctx, members, err = s.resolveEndpointMemberSnapshot(ctx, logger, mandatorySurfaceGatewayMember, endpoint)
	}
	if err != nil {
		return ctx, nil, workloadGrantStageUnavailable("gateway_member_admission_unavailable", err)
	}
	if len(members) == 0 && !endpoint.IsProjectGateway() {
		return ctx, nil, refuseWorkloadGrant("gateway_no_reachable_members", errors.New("workload reaches no gateway member"))
	}
	servers := make([]consentAuthServer, 0, len(members))
	for _, member := range members {
		if member.backend == metaMemberBackendProxied {
			servers = append(servers, consentAuthServer{id: member.serverID, projectID: member.projectID})
		}
	}
	return ctx, servers, nil
}

// retryAfterSeconds renders a Retry-After delay in whole seconds, never less
// than one.
func retryAfterSeconds(d time.Duration) string {
	return strconv.Itoa(max(1, int(math.Ceil(d.Seconds()))))
}

// recheckWorkloadGrantAuthorization evaluates the freshly loaded authority without
// writing challenge logs through the pool while the issuance transaction holds a
// connection and issuer lock. The preflight checks record the normal challenge.
func (s *Service) recheckWorkloadGrantAuthorization(ctx context.Context, grant workloadGrantIssuance) error {
	var checks []authz.Check
	if grant.endpoint != nil {
		if gateway, gatewayErr := gatewayTargetFromEndpoint(grant.endpoint); gatewayErr == nil {
			if _, ok := gateway.authorizationTarget(grant.endpoint.ProjectID); !ok {
				return errCredentialRejected
			}
			enabled, err := s.gatewayMachineAccess(ctx, gateway)
			if err != nil {
				return workloadGrantStageUnavailable("gateway_machine_access_rollout_unavailable", err)
			}
			if !enabled {
				return refuseWorkloadGrant("gateway_machine_access_disabled", errGatewayMachineAccessDisabled)
			}
		} else {
			target, ok := agentAuthorizationTarget(grant.endpoint)
			if !ok {
				return errCredentialRejected
			}
			checks = append(checks, target.connectCheck())
		}
	}
	if grant.session.Audience == InferenceResource {
		checks = append(checks, authz.InferenceExecuteCheck(grant.session.ProjectID.String()))
	}
	if len(checks) == 0 {
		return nil
	}
	decisions, err := s.authz.Decide(authz.WithoutChallenges(ctx), checks...)
	if err != nil {
		return fmt.Errorf("recheck workload grant authority: %w", err)
	}
	if !decisions.AllAllowed {
		return errCredentialRejected
	}
	return nil
}

func workloadAssertionPolicyMatches(issuer workloadidentity_repo.WorkloadIssuer, presented presentedWorkload) bool {
	return issuer.ID == presented.issuerID && issuer.JwksUri == presented.jwksURI &&
		(issuer.AllowAssertionReuse.Valid && issuer.AllowAssertionReuse.Bool) == presented.allowAssertionReuse
}
