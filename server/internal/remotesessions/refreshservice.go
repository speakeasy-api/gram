// refreshservice.go is the single concurrency-safe entry point for refreshing
// an outbound session's outbound tokens. Four callers share it: the lazy MCP
// resolution path (tokenservice.go), the consent page and the org-admin manual
// refresh handler (challenge.go, organizationsessionhandlers.go), and the
// scheduled pre-emptive refresh activity (background worker). Sharing matters
// because refresh tokens rotate: two callers presenting the same refresh token
// to a provider with reuse detection (OAuth 2.0 Security BCP, RFC 9700 section 4.14.2) can
// revoke the whole token family.

package remotesessions

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"runtime/debug"
	"strconv"
	"sync"
	"time"

	redisCache "github.com/go-redis/cache/v9"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.opentelemetry.io/otel/metric"

	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/cache"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/encryption"
	"github.com/speakeasy-api/gram/server/internal/feature"
	"github.com/speakeasy-api/gram/server/internal/guardian"
	"github.com/speakeasy-api/gram/server/internal/mcp/tunnelrouting"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionattempts"
	"github.com/speakeasy-api/gram/server/internal/o11y"
	"github.com/speakeasy-api/gram/server/internal/oautherr"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/orgencryption"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/clientsecrets"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/remotesessionmetrics"
	remotesessions_repo "github.com/speakeasy-api/gram/server/internal/remotesessions/repo"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/upstreamtokens"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

// RefreshResult is RefreshNow's success shape. Session and AccessToken are
// zero/empty when Outcome is remotesessionmetrics.RefreshOutcomeSessionInactive.
type RefreshResult struct {
	Session     remotesessions_repo.RemoteSession
	AccessToken string

	// SourceUpdatedAt is the session snapshot this caller actually refreshed.
	// Adopted concurrent winners identify their final snapshot instead.
	SourceUpdatedAt time.Time

	// Outcome is the same closed set the outbound refresh metric records, so
	// a caller's log line and the metric series always agree.
	Outcome remotesessionmetrics.RefreshOutcome

	// IssuerURL is the outbound identity provider's issuer URL, the same value
	// the outbound refresh metric carries as its gram.oauth.issuer dimension.
	IssuerURL string
}

// RefreshError is the error RefreshNow returns for every failed attempt. It
// carries the issuer URL and outcome the outbound refresh metric recorded for
// the attempt, so a failure log can name the provider and be joined to its
// metric series, and it wraps the underlying cause: errors.Is on
// ErrNoValidToken and errors.As on *TokenRefreshError see through it. errors.Is
// also matches ErrRemoteSessionUnavailable or ErrRemoteSessionMisconfigured
// when the failure calls for that remedy rather than a re-link.
type RefreshError struct {
	// IssuerURL is the outbound identity provider's issuer URL; empty when the
	// attempt died before the session's client and issuer rows could be
	// loaded.
	IssuerURL string

	// Outcome is the classification the outbound refresh metric recorded for
	// this attempt.
	Outcome remotesessionmetrics.RefreshOutcome

	// retryAfter is how long the outage behind this failure is paced for.
	retryAfter time.Duration

	// visibleOutage is the outage the connect page shows: set only once its record is stored or read back.
	visibleOutage RefreshOutageKind

	// outageCause is the path this failure's outage is on, even when Redis lost its record; it names history rows.
	outageCause RefreshOutageKind

	// failureRecorded is set only for this fresh error after its standalone failed row is accepted.
	failureRecorded bool

	// stepRecorded is set only for this fresh error after its failed step on a carried attempt is accepted.
	stepRecorded bool

	err error
}

func (e *RefreshError) Error() string { return e.err.Error() }

func (e *RefreshError) Unwrap() error { return e.err }

// errRefreshFailureRecorded marks a collapsed refresh error whose row was already written.
var errRefreshFailureRecorded = errors.New("refresh failure recorded")

// RefreshFailureRecorded reports whether this fresh refresh error already submitted
// a standalone failed provider_refresh row, including when the token service collapsed
// it to an error carrying errRefreshFailureRecorded. Cached/deferred errors and
// carried steps do not qualify. Acceptance is into the recorder queue, not a persistence guarantee.
func RefreshFailureRecorded(err error) bool {
	if errors.Is(err, errRefreshFailureRecorded) {
		return true
	}
	failure, ok := errors.AsType[*RefreshError](err)
	return ok && failure != nil && failure.failureRecorded
}

// errRefreshStepRecorded marks a collapsed refresh error whose step on a carried attempt was already written.
var errRefreshStepRecorded = errors.New("refresh failure step recorded")

// RefreshStepRecorded reports whether this fresh refresh error already wrote a
// failed provider_refresh step on its carried attempt, including when the token
// service collapsed it to an error carrying errRefreshStepRecorded. Cached/deferred errors do not qualify.
func RefreshStepRecorded(err error) bool {
	if errors.Is(err, errRefreshStepRecorded) {
		return true
	}
	failure, ok := errors.AsType[*RefreshError](err)
	return ok && failure != nil && failure.stepRecorded
}

// RefreshFoundDeadGrant reports a refresh refused with invalid_grant.
func RefreshFoundDeadGrant(err error) bool {
	failure, ok := errors.AsType[*RefreshError](err)
	return ok && failure != nil && failure.Outcome == remotesessionmetrics.RefreshOutcomeInvalidGrant
}

// Is matches ErrRemoteSessionUnavailable when retrying the same request is
// expected to succeed and ErrRemoteSessionMisconfigured when only an
// administrator can repair the issuer or client. A failure matching neither
// leaves the grant itself unusable, and only re-linking replaces it.
func (e *RefreshError) Is(target error) bool {
	switch e.Outcome {
	case remotesessionmetrics.RefreshOutcomeUpstreamError,
		remotesessionmetrics.RefreshOutcomeRateLimited,
		remotesessionmetrics.RefreshOutcomeUnreachable,
		remotesessionmetrics.RefreshOutcomeDeferred:
		return target == ErrRemoteSessionUnavailable
	case remotesessionmetrics.RefreshOutcomeCanceled:
		// The caller went away: the POST may have rotated the token, and nothing here is an outage.
		return false
	case remotesessionmetrics.RefreshOutcomeRejected,
		remotesessionmetrics.RefreshOutcomeRejectedUnparsed:
		// The upstream refused the client's request rather than the grant, so
		// the grant stays stored and re-linking would send the same request
		// again. Only a configuration change repairs it.
		return target == ErrRemoteSessionMisconfigured
	case remotesessionmetrics.RefreshOutcomeInternalError:
		// Internal errors split on whether Speakeasy raised a classified
		// TokenRefreshError before or after the POST. A plain error is a
		// database, cache, or response-decoding failure that clears on retry.
		tokenErr, ok := errors.AsType[*TokenRefreshError](e.err)
		if !ok {
			return target == ErrRemoteSessionUnavailable && (!oops.IsStoreFailure(e.err) || oops.IsInfrastructureFailure(e.err))
		}
		switch tokenErr.remedy {
		case refreshRemedyRetry:
			return target == ErrRemoteSessionUnavailable
		case refreshRemedyAdministrator:
			return target == ErrRemoteSessionMisconfigured
		case refreshRemedyReconnect, refreshRemedyUnset:
			return false
		}
		return false
	case remotesessionmetrics.RefreshOutcomeInvalidGrant,
		// invalid_client marks the client for re-registration at the next
		// login before clearing the grant, so re-linking repairs it.
		remotesessionmetrics.RefreshOutcomeInvalidClient,
		remotesessionmetrics.RefreshOutcomeNoGrant,
		remotesessionmetrics.RefreshOutcomeSessionInactive,
		remotesessionmetrics.RefreshOutcomeRefreshed,
		remotesessionmetrics.RefreshOutcomeAdoptedConcurrentWinner:
		return false
	}
	return false
}

// RefreshService owns the single-flighted refresh of an outbound session. It is
// deliberately constructible without any HTTP-serving context so the
// background worker can hold one alongside the request-path callers.
type RefreshService struct {
	logger *slog.Logger
	db     *pgxpool.Pool
	enc    *encryption.Client

	// secrets opens the client secret a refresh authenticates with.
	secrets *clientsecrets.Secrets

	// tokens opens and stores the session's outbound tokens.
	tokens *upstreamtokens.Tokens

	policy  *guardian.Policy
	tunnels *tunnelrouting.HTTPClient
	locks   cache.Cache
	metrics *remotesessionmetrics.Refresh

	// idTokens verifies an ID token a refresh returns so the session's
	// identity is restated.
	idTokens IDTokenVerifier
	enricher *SessionEnricher

	// issuerMetadata refreshes the issuer's stored metadata when a session is refreshed; nil leaves the row as is.
	issuerMetadata *IssuerMetadataRefresher

	assertions TokenEndpointAssertionSigner

	// restatements tracks identity restatements detached from request-path refreshes.
	restatements sync.WaitGroup

	// connections records each refresh's outcome; nil records nothing.
	connections *mcpconnectionattempts.Recorder
	// refreshes tracks request-path refreshes, which can outlive their caller.
	refreshes sync.WaitGroup

	// features decides per organization whether a client's MCP servers are
	// the ones it is associated with; nil keeps its issuer bindings.
	features feature.Provider
}

// identityRestatement carries a refresh response out of the lease so identity is written after release.
type identityRestatement struct {
	client          remotesessions_repo.GetRemoteSessionClientWithIssuerByIDRow
	tok             tokenResponse
	previousSubject string
}

// RefreshOption configures optional RefreshService behaviour.
type RefreshOption func(*RefreshService)

// WithRefreshClientSecrets installs the process's client secret seam, which
// knows the organization encryption configured in the process. Without it the
// service opens client secrets as a process without organization encryption:
// platform_key works and every other transition state fails closed.
// Production wiring always passes it.
func WithRefreshClientSecrets(secrets *clientsecrets.Secrets) RefreshOption {
	return func(s *RefreshService) {
		s.secrets = secrets
	}
}

// WithRefreshUpstreamTokens installs the process's outbound token seam, which
// knows the organization encryption configured in the process. Without it the
// service opens and stores session tokens as a process without organization
// encryption: platform_key works and every other transition state fails
// closed. Production wiring always passes it.
func WithRefreshUpstreamTokens(tokens *upstreamtokens.Tokens) RefreshOption {
	return func(s *RefreshService) {
		s.tokens = tokens
	}
}

// WithRefreshIDTokenVerifier restates a session's outbound identity from the
// ID token a refresh grant returns.
func WithRefreshIDTokenVerifier(verifier IDTokenVerifier) RefreshOption {
	return func(s *RefreshService) { s.idTokens = verifier }
}

// WithRefreshIssuerMetadataRefresher refreshes the issuer's metadata on use when a session is refreshed.
func WithRefreshIssuerMetadataRefresher(refresher *IssuerMetadataRefresher) RefreshOption {
	return func(s *RefreshService) { s.issuerMetadata = refresher }
}

// WithRefreshSessionEnricher uses the same issuer-key verifier as exchange and
// Verify. A nil enricher keeps the default.
func WithRefreshSessionEnricher(enricher *SessionEnricher) RefreshOption {
	return func(s *RefreshService) {
		if enricher != nil {
			s.enricher = enricher
		}
	}
}

// WithRefreshTokenEndpointAssertionSigner signs private_key_jwt assertions for
// refresh grants.
func WithRefreshTokenEndpointAssertionSigner(signer TokenEndpointAssertionSigner) RefreshOption {
	return func(s *RefreshService) { s.assertions = signer }
}

// WithRefreshFeatureFlags evaluates the per-organization rollout flags that
// decide which MCP servers a client is attached to.
func WithRefreshFeatureFlags(flags feature.Provider) RefreshOption {
	return func(s *RefreshService) { s.features = flags }
}

// WithRefreshConnectionRecorder records each refresh's outcome.
func WithRefreshConnectionRecorder(recorder *mcpconnectionattempts.Recorder) RefreshOption {
	return func(s *RefreshService) { s.connections = recorder }
}

// NewRefreshService builds the service; without a guardian policy no enricher
// is wired and a refresh restates nothing from the access token.
func NewRefreshService(logger *slog.Logger, meterProvider metric.MeterProvider, db *pgxpool.Pool, enc *encryption.Client, policy *guardian.Policy, tunnels *tunnelrouting.HTTPClient, locks cache.Cache, opts ...RefreshOption) *RefreshService {
	s := &RefreshService{
		logger:         logger.With(attr.SlogComponent("remotesessions_refresh")),
		db:             db,
		enc:            enc,
		secrets:        nil,
		tokens:         nil,
		policy:         policy,
		tunnels:        tunnels,
		locks:          locks,
		metrics:        remotesessionmetrics.NewRefresh(logger, meterProvider),
		idTokens:       NoIDTokenVerifier(),
		issuerMetadata: nil,
		enricher:       nil,
		assertions:     unavailableTokenEndpointAssertionSigner{},
		restatements:   sync.WaitGroup{},
		connections:    nil,
		refreshes:      sync.WaitGroup{},
		features:       nil,
	}
	for _, opt := range opts {
		opt(s)
	}
	if s.secrets == nil {
		s.secrets = clientsecrets.WithoutOrganizationEncryption(logger, db, enc)
	}
	if s.tokens == nil {
		s.tokens = upstreamtokens.WithoutOrganizationEncryption(logger, db, enc)
	}
	if s.enricher == nil && policy != nil {
		s.enricher = NewSessionEnricher(logger, enc, policy, nil, nil, tunnels, s.issuerMetadata)
	}
	return s
}

// FallbackResourceForClient derives the RFC 8707 resource for a client from
// its attached MCP servers. RefreshNow applies it to rows that carry no
// persisted resource. organizationID is the client's organization; it selects
// where the attachments come from and, for associations, scopes them.
func (s *RefreshService) FallbackResourceForClient(ctx context.Context, organizationID string, clientID uuid.UUID) (string, error) {
	if organizationID == "" {
		return "", nil
	}
	attachments, err := attachmentsForClients(ctx, s.db, organizationID, []uuid.UUID{clientID}, true)
	if err != nil {
		return "", err
	}
	return clientUpstreamResource(attachments[clientID]), nil
}

// fallbackResourceForGrant derives the resource for a grant stored with none.
// The grant's sign-in tenant fences both typed offers and direct placements.
// Only a global sign-in may fall back to the registration's own tenant.
func (s *RefreshService) fallbackResourceForGrant(ctx context.Context, sess remotesessions_repo.RemoteSession) (string, error) {
	q := remotesessions_repo.New(s.db)
	organizationID, err := q.GetUserSessionIssuerOrganizationID(ctx, sess.UserSessionIssuerID)
	if err != nil {
		return "", fmt.Errorf("get grant organization: %w", err)
	}
	if organizationID == "" {
		organizationID, err = q.GetRemoteSessionClientTenantOrganizationID(ctx, sess.RemoteSessionClientID)
		if err != nil {
			return "", fmt.Errorf("read client organization for fallback resource: %w", err)
		}
	}
	if organizationID == "" {
		// Neither side establishes a tenant. Do not infer a resource from
		// some other tenant's placement of a platform-global registration.
		return "", nil
	}
	return s.FallbackResourceForClient(ctx, organizationID, sess.RemoteSessionClientID)
}

// ResourceForClientAtUpstream derives the RFC 8707 resource for a client
// connected through upstream, weighed against the other clients bound to the
// same endpoint; see claimableUpstream. Siblings are only consulted when the
// client's own attachments leave the claim open.
func (s *RefreshService) ResourceForClientAtUpstream(ctx context.Context, organizationID string, clientID uuid.UUID, siblingIDs []uuid.UUID, upstream string) (string, error) {
	attachments, err := attachmentsForClients(ctx, s.db, organizationID, append([]uuid.UUID{clientID}, siblingIDs...), s.attachmentsFromAssociations(ctx, organizationID))
	if err != nil {
		return "", err
	}
	return resourceAmongSiblings(attachments, clientID, upstream), nil
}

// ResourcesForClientsAtUpstream is ResourceForClientAtUpstream for every
// client bound to one endpoint, each weighed against the others, from a
// single load of their attachments.
func (s *RefreshService) ResourcesForClientsAtUpstream(ctx context.Context, organizationID string, clientIDs []uuid.UUID, upstream string) (map[uuid.UUID]string, error) {
	attachments, err := attachmentsForClients(ctx, s.db, organizationID, clientIDs, s.attachmentsFromAssociations(ctx, organizationID))
	if err != nil {
		return nil, err
	}
	resources := make(map[uuid.UUID]string, len(clientIDs))
	for _, id := range clientIDs {
		resources[id] = resourceAmongSiblings(attachments, id, upstream)
	}
	return resources, nil
}

// attachmentsFromAssociations reports whether the organization's clients are
// attached to the servers they are associated with rather than to every server
// on the inbound session issuers they are bound to.
func (s *RefreshService) attachmentsFromAssociations(ctx context.Context, organizationID string) bool {
	return feature.UpstreamIssuerFromAssociations(ctx, s.features, organizationID)
}

// attachmentsForClients loads the resources of the MCP servers attached to
// each client within organizationID. A client with no attachments has no entry.
//
// Where the organization enforces typed auth clients, the servers that offer a
// client through one replace the servers behind its inbound session issuer links:
// a client with an offer has its resource decided by the servers configured to
// use it, linked to their sign-in or not. A client with no offer keeps the
// servers behind its links, or its associated servers when fromAssociations
// is enabled.
func attachmentsForClients(ctx context.Context, db remotesessions_repo.DBTX, organizationID string, clientIDs []uuid.UUID, fromAssociations bool) (map[uuid.UUID][]string, error) {
	attachments, offered, err := loadClientAttachments(ctx, db, organizationID, clientIDs)
	if err != nil || !fromAssociations {
		return attachments, err
	}
	rows, err := remotesessions_repo.New(db).ListOrganizationMcpServersAssociatedWithClients(ctx, remotesessions_repo.ListOrganizationMcpServersAssociatedWithClientsParams{
		RemoteSessionClientIds: clientIDs,
		OrganizationID:         organizationID,
	})
	if err != nil {
		return nil, fmt.Errorf("list mcp servers associated with clients: %w", err)
	}
	for _, clientID := range clientIDs {
		if !offered[clientID] {
			delete(attachments, clientID)
		}
	}
	for _, row := range rows {
		if !offered[row.ClientID] {
			attachments[row.ClientID] = append(attachments[row.ClientID], row.Url)
		}
	}
	return attachments, nil
}

// loadClientAttachments also reports which registrations have typed offers,
// so attachmentsForClients only falls back to direct associations for others.
func loadClientAttachments(ctx context.Context, db remotesessions_repo.DBTX, organizationID string, clientIDs []uuid.UUID) (map[uuid.UUID][]string, map[uuid.UUID]bool, error) {
	rows, err := remotesessions_repo.New(db).ListOrganizationMcpServersForClients(ctx, remotesessions_repo.ListOrganizationMcpServersForClientsParams{
		RemoteSessionClientIds: clientIDs,
		OrganizationID:         organizationID,
	})
	if err != nil {
		return nil, nil, fmt.Errorf("list mcp servers for bound clients: %w", err)
	}
	attachments := make(map[uuid.UUID][]string, len(clientIDs))
	// Offered rows sort first for each client.
	offered := make(map[uuid.UUID]bool, len(clientIDs))
	for _, row := range rows {
		if row.Offered {
			offered[row.ClientID] = true
		} else if offered[row.ClientID] {
			continue
		}
		attachments[row.ClientID] = append(attachments[row.ClientID], row.Resource)
	}
	return attachments, offered, nil
}

// resourceAmongSiblings decides clientID's resource at upstream from the
// loaded attachments of every client bound to the endpoint: its own
// derivation when it has one, otherwise a claim on upstream that stands only
// while no sibling serves it.
func resourceAmongSiblings(attachments map[uuid.UUID][]string, clientID uuid.UUID, upstream string) string {
	resource, claimable := claimableUpstream(attachments[clientID], upstream)
	if !claimable {
		return resource
	}
	for id, resources := range attachments {
		if id != clientID && resourcesServeUpstream(resources, resource) {
			return ""
		}
	}
	return resource
}

var errRefreshNotApplied = errors.New("remotesessions: refreshed tokens matched no active session")

// errScheduledGrantIneligible marks a scheduled refresh whose grant lost its
// authority, such as by passing a local lifetime deadline, before its POST.
var errScheduledGrantIneligible = errors.New("remotesessions: scheduled grant no longer eligible before refresh")

// errRefreshLeaseLost marks a holder whose lease expired before its POST.
var errRefreshLeaseLost = errors.New("remotesessions: refresh lease lost")

// errRefreshOutcomeNotStored marks a provider answer that could not be written.
var errRefreshOutcomeNotStored = errors.New("remotesessions: refresh outcome not stored")

// Ordering is the invariant, guarded by TestRefreshTimingInvariant. Invert it
// and a waiter gives up while the holder is still mid-POST, then presents the
// same refresh token upstream.
//
//	refreshUpstreamTimeout < refreshLockTTL <= refreshWaitBudget
//
// The wait budget covers the POST but not a slow store: a holder extends its
// lease to refreshRotationTimeout, so a waiter can give up while it is held.
const (
	// Nothing else bounds the POST: the pooled client sets no Timeout (its 30s
	// is dial-only) and the MCP mux sets no WriteTimeout.
	refreshUpstreamTimeout = 10 * time.Second

	refreshLockTTL        = 12 * time.Second
	refreshWaitBudget     = 12 * time.Second
	refreshWaitPoll       = 200 * time.Millisecond
	refreshReleaseTimeout = 5 * time.Second

	// Bounds the POST and storing its outcome, and the lease is held for it: a
	// second caller presenting the old token could revoke the new one at the provider.
	refreshRotationTimeout = refreshUpstreamTimeout + 30*time.Second

	// refreshLeaseMargin keeps a POST and its write inside the lease, so the next holder never presents a token in flight.
	refreshLeaseMargin = time.Second

	// refreshOutageCooldown paces retries after an outage: callers are told to retry.
	refreshOutageCooldown = oops.OutageRetryAfter

	// refreshOutageCooldownMax caps a provider's Retry-After against an odd header.
	refreshOutageCooldownMax = 5 * time.Minute
)

// refreshPostDeadline bounds the POST by the lease as well as its own timeout: setup time comes out of the lease.
func refreshPostDeadline(lockAcquiredAt, now time.Time) time.Time {
	leaseEnd := lockAcquiredAt.Add(refreshLockTTL - refreshLeaseMargin)
	if timeout := now.Add(refreshUpstreamTimeout); timeout.Before(leaseEnd) {
		return timeout
	}
	return leaseEnd
}

// RefreshLockKey single-flights refreshes of one subject's grant on a client.
func RefreshLockKey(subject urn.SessionSubject, clientID uuid.UUID) string {
	return "remotesession:refresh:" + subject.String() + ":" + clientID.String()
}

// RefreshCooldownKey paces one grant after an outage, so a replacement grant starts fresh.
func RefreshCooldownKey(sess remotesessions_repo.RemoteSession) string {
	return "remotesession:refresh-cooldown:" + sess.ID.String() + ":" + strconv.FormatInt(sess.GrantGeneration, 10)
}

// refreshOutageTTL is how long a failed refresh is remembered for the connect page:
// a person lands there right after a call failed, and a later refresh replaces it.
const refreshOutageTTL = 15 * time.Minute

// RefreshOutageKind names what stopped a grant's refresh.
type RefreshOutageKind string

const (
	// RefreshOutageNone: no outage is on record, or the cache couldn't say.
	RefreshOutageNone RefreshOutageKind = ""

	// RefreshOutageProvider: the provider didn't answer usefully; reconnecting may help.
	RefreshOutageProvider RefreshOutageKind = "provider"

	// RefreshOutageTunnel: the provider sits behind a tunnel, which reconnecting also goes through.
	RefreshOutageTunnel RefreshOutageKind = "tunnel"
)

// RefreshOutageKey records one grant's outage, so a replacement grant starts clean.
func RefreshOutageKey(sess remotesessions_repo.RemoteSession) string {
	return "remotesession:refresh-outage:" + sess.ID.String() + ":" + strconv.FormatInt(sess.GrantGeneration, 10)
}

// RefreshAddressKey records the configured address one grant's last paced refresh could not dial.
func RefreshAddressKey(sess remotesessions_repo.RemoteSession) string {
	return "remotesession:refresh-address:" + sess.ID.String() + ":" + strconv.FormatInt(sess.GrantGeneration, 10)
}

// recordedAddress reads the address that last stopped sess's refresh, AddressFine when none or unreadable.
func (s *RefreshService) recordedAddress(ctx context.Context, sess remotesessions_repo.RemoteSession) guardian.AddressFailure {
	var address guardian.AddressFailure
	if err := s.locks.Get(ctx, RefreshAddressKey(sess), &address); err != nil {
		if !errors.Is(err, redisCache.ErrCacheMiss) {
			s.logger.WarnContext(ctx, "outbound session refresh address unreadable", attr.SlogError(err))
		}
		return guardian.AddressFine
	}
	switch address {
	case guardian.AddressNotAllowed, guardian.AddressNotFound:
	case guardian.AddressFine:
		return guardian.AddressFine
	default:
		return guardian.AddressFine
	}
	// An outage record beside it means an older pod wrote a later cause; neither is known to be newer, so say neither.
	if kind, known := s.RecordedOutage(ctx, sess); !known || kind != RefreshOutageNone {
		return guardian.AddressFine
	}
	return address
}

// clearRefreshAddress forgets the address cause once a later refresh attempt ended some other way.
func (s *RefreshService) clearRefreshAddress(ctx context.Context, sess remotesessions_repo.RemoteSession) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), refreshReleaseTimeout)
	defer cancel()
	if err := s.locks.Delete(ctx, RefreshAddressKey(sess)); err != nil {
		s.logger.WarnContext(ctx, "outbound session refresh address not cleared", attr.SlogError(err))
	}
}

// RecordedAddress is the address that last stopped sess's refresh, for pages to render from.
func (m *ChallengeManager) RecordedAddress(ctx context.Context, subject urn.SessionSubject, clientID uuid.UUID) guardian.AddressFailure {
	sess, err := remotesessions_repo.New(m.db).GetActiveRemoteSession(ctx, remotesessions_repo.GetActiveRemoteSessionParams{SubjectUrn: subject, RemoteSessionClientID: clientID})
	if err != nil {
		return guardian.AddressFine
	}
	return m.refresher.recordedAddress(ctx, sess)
}

// RecordedOutage reads what last stopped sess's refresh; known is false when the record couldn't be read.
func (s *RefreshService) RecordedOutage(ctx context.Context, sess remotesessions_repo.RemoteSession) (kind RefreshOutageKind, known bool) {
	if err := s.locks.Get(ctx, RefreshOutageKey(sess), &kind); err != nil {
		if errors.Is(err, redisCache.ErrCacheMiss) {
			return RefreshOutageNone, true
		}
		s.logger.WarnContext(ctx, "outbound session refresh outage unreadable", attr.SlogError(err))
		return RefreshOutageNone, false
	}
	return kind, true
}

// errRefreshTunnelTransport marks a refresh that couldn't reach the tunnel's transport at all.
var errRefreshTunnelTransport = errors.New("refresh tunnel transport unavailable")

// errRefreshUnusableAnswer marks a provider reply cut off or unreadable: its fault, not ours.
var errRefreshUnusableAnswer = errors.New("refresh answer unusable")

// refreshOutagePaced reports a failure that clears on its own and isn't helped by asking again now.
func refreshOutagePaced(outcome remotesessionmetrics.RefreshOutcome, err error) bool {
	switch outcome {
	case remotesessionmetrics.RefreshOutcomeUpstreamError, remotesessionmetrics.RefreshOutcomeRateLimited, remotesessionmetrics.RefreshOutcomeUnreachable:
		return true
	default:
		// Recording a malformed answer must not change a configuration challenge into a cooldown.
		if tokenErr, ok := errors.AsType[*TokenRefreshError](err); ok && tokenErr.remedy == refreshRemedyAdministrator {
			return false
		}
		// Preserve established missing-transport pacing; history classifies local setup separately.
		return errors.Is(err, errRefreshTunnelTransport) || errors.Is(err, tunnelrouting.ErrTransportConfiguration) || errors.Is(err, errRefreshUnusableAnswer)
	}
}

// refreshDeferral says why a refresh made no upstream call.
type refreshDeferral string

const (
	// refreshDeferralCooldown: an outage on this grant is still being paced.
	refreshDeferralCooldown refreshDeferral = "cooldown"

	// refreshDeferralLockHeld: another request holds the refresh lock; its own row covers it.
	refreshDeferralLockHeld refreshDeferral = "lock_held"

	// refreshDeferralSetupSlow: this request's own setup used up the lock or lease before the POST.
	refreshDeferralSetupSlow refreshDeferral = "setup_slow"
)

// refreshDeferredError is a refresh that made no upstream call; retry after wait.
type refreshDeferredError struct {
	wait time.Duration

	// why says whether an outage, another request, or our own setup stopped the call.
	why refreshDeferral

	// address is the configured address a paced refresh last could not dial.
	address guardian.AddressFailure
}

func (e *refreshDeferredError) Error() string {
	return fmt.Sprintf("refresh deferred, retry after %s", e.wait)
}

// ErrRefreshLockHeld marks a refresh deferred because another request holds the lock.
var ErrRefreshLockHeld = errors.New("another request holds the refresh lock")

func (e *refreshDeferredError) Is(target error) bool {
	return target == ErrRefreshLockHeld && e.why == refreshDeferralLockHeld
}

// parseRetryAfter reads RFC 9110 §10.2.3 seconds or an HTTP date, zero when absent or past.
func parseRetryAfter(value string, now time.Time) time.Duration {
	if seconds, err := strconv.Atoi(value); err == nil {
		if seconds > int(refreshOutageCooldownMax/time.Second) {
			return refreshOutageCooldownMax
		}
		return max(time.Duration(seconds)*time.Second, 0)
	}
	if at, err := http.ParseTime(value); err == nil {
		return max(at.Sub(now), 0)
	}
	return 0
}

// refreshCooldownRemaining is how long an outage still paces this binding; fails open.
func (s *RefreshService) refreshCooldownRemaining(ctx context.Context, sess remotesessions_repo.RemoteSession) time.Duration {
	var until time.Time
	err := s.locks.Get(ctx, RefreshCooldownKey(sess), &until)
	if err != nil {
		if !errors.Is(err, redisCache.ErrCacheMiss) {
			s.logger.WarnContext(ctx, "outbound session refresh cooldown unavailable; refreshing", attr.SlogError(err))
		}
		return 0
	}
	return max(time.Until(until), 0)
}

// startRefreshCooldown paces the binding and records the outage, or an undialed address in its place, returning the wait and whether an outage shows.
func (s *RefreshService) startRefreshCooldown(ctx context.Context, sess remotesessions_repo.RemoteSession, kind RefreshOutageKind, address guardian.AddressFailure, cause error) (time.Duration, bool) {
	wait := refreshOutageCooldown
	if tokenErr, ok := errors.AsType[*TokenRefreshError](cause); ok {
		wait = min(max(wait, tokenErr.retryAfter), refreshOutageCooldownMax)
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), refreshReleaseTimeout)
	defer cancel()
	recorded := true
	recordKey, recordValue, staleKey := RefreshOutageKey(sess), any(kind), RefreshAddressKey(sess)
	if address != guardian.AddressFine {
		recorded = false
		recordKey, recordValue, staleKey = RefreshAddressKey(sess), any(address), RefreshOutageKey(sess)
	}
	if err := s.locks.Set(ctx, recordKey, recordValue, refreshOutageTTL); err != nil {
		recorded = false
		s.logger.WarnContext(ctx, "outbound session refresh outage not recorded", attr.SlogError(err))
	}
	if err := s.locks.Delete(ctx, staleKey); err != nil {
		s.logger.WarnContext(ctx, "outbound session refresh outage not cleared", attr.SlogError(err))
	}
	if err := s.locks.Set(ctx, RefreshCooldownKey(sess), time.Now().Add(wait), wait); err != nil {
		s.logger.WarnContext(ctx, "outbound session refresh cooldown not stored", attr.SlogError(err))
		return 0, recorded
	}
	return wait, recorded
}

// clearRefreshOutage ends the pacing and the record once a refresh has worked.
func (s *RefreshService) clearRefreshOutage(ctx context.Context, sess remotesessions_repo.RemoteSession) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), refreshReleaseTimeout)
	defer cancel()
	for _, key := range []string{RefreshCooldownKey(sess), RefreshOutageKey(sess), RefreshAddressKey(sess)} {
		if err := s.locks.Delete(ctx, key); err != nil {
			s.logger.WarnContext(ctx, "outbound session refresh outage not cleared", attr.SlogError(err))
		}
	}
}

// RefreshNow refreshes the outbound access token for sess, single-flighted per
// (subject, client) binding so concurrent callers do not all present the same
// refresh token to a provider that rotates them. Losers wait for the winner's
// write instead. The re-reads either side of the refresh cover what the lock
// cannot: Redis down, the lease expiring, a holder that never writes, or one
// that finished while this caller was still acquiring.
//
// The refresh_token grant replays the session's persisted RFC 8707 resource
// binding when one was captured at code exchange. Rows minted before the
// resource column existed fall back to callerResource, and then to the
// client's own derivation — one derivation rule for every refresh path.
// trigger names the caller on the outbound refresh metric; attribution says
// where its connection row goes.
//
// Every call records exactly one outbound refresh metric sample. A non-nil
// error is always a *RefreshError wrapping either an operator-actionable
// *TokenRefreshError, ErrNoValidToken, or an internal infrastructure failure.
// A definitive invalid_grant clears only the refresh grant: the existing
// access token remains usable until its own known expiry. This keeps
// proactive refresh failure from forcing a reconnect.
//
// A request-path caller stops waiting when ctx ends, but a POST already started
// runs on and stores its result; other triggers wait for it.
func (s *RefreshService) RefreshNow(ctx context.Context, sess remotesessions_repo.RemoteSession, callerResource string, trigger remotesessionmetrics.RefreshTrigger, attribution RefreshAttribution) (RefreshResult, error) {
	var zero RefreshResult
	q := remotesessions_repo.New(s.db)

	// Loaded ahead of the lock so the returns that never reach the POST, the
	// concurrent-loser and inactive early exits below, still carry an issuer
	// URL. The POST path re-reads the row after the lock and reports the
	// issuer it actually spoke to, which wins over this label. An active
	// session whose client or issuer row was soft-deleted fails here and
	// records internal_error; the refresh would fail on the same lookup
	// either way.
	client, err := q.GetRemoteSessionClientWithIssuerByID(ctx, sess.RemoteSessionClientID)
	if err != nil {
		err = refreshClientLoadError(err)
		outcome := refreshOutcomeForError(ctx, err)
		s.metrics.Record(ctx, "", trigger, outcome)
		failureRecorded, stepRecorded := s.recordRefresh(ctx, attribution, sess, client, trigger, outcome, err)
		return zero, &RefreshError{IssuerURL: "", Outcome: outcome, retryAfter: 0, visibleOutage: RefreshOutageNone, outageCause: RefreshOutageNone, failureRecorded: failureRecorded, stepRecorded: stepRecorded, err: err}
	}
	s.issuerMetadata.NoteUse(ctx, issuerUseFromClientRow(client))

	if trigger != remotesessionmetrics.RefreshTriggerRequest {
		return s.refreshNowSafely(ctx, q, client, sess, callerResource, trigger, attribution)
	}

	type refreshed struct {
		result RefreshResult
		err    error
	}
	done := make(chan refreshed, 1)
	s.refreshes.Go(func() {
		result, err := s.refreshNowSafely(ctx, q, client, sess, callerResource, trigger, attribution)
		var refreshErr *RefreshError
		if ctx.Err() != nil && errors.As(err, &refreshErr) && refreshErr.Outcome != remotesessionmetrics.RefreshOutcomeCanceled {
			// The caller that would have logged this has gone. A cancel before the POST is routine.
			s.logger.WarnContext(ctx, "outbound session refresh failed after its caller stopped waiting", refreshFailureAttrs(sess, err)...)
		}
		done <- refreshed{result: result, err: err}
	})

	select {
	case out := <-done:
		return out.result, out.err
	case <-ctx.Done():
		return zero, &RefreshError{IssuerURL: client.IssuerUrl, Outcome: remotesessionmetrics.RefreshOutcomeCanceled, retryAfter: 0, visibleOutage: RefreshOutageNone, outageCause: RefreshOutageNone, failureRecorded: false, stepRecorded: false, err: ctx.Err()}
	}
}

// DrainRefreshes waits for refreshes that outlived their callers, and the
// identity restatements they started, until ctx ends. Call it once handlers
// have drained and before the datastores close.
func (s *RefreshService) DrainRefreshes(ctx context.Context) error {
	done := make(chan struct{})
	go func() {
		s.refreshes.Wait()
		s.restatements.Wait()
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return fmt.Errorf("wait for refreshes: %w", ctx.Err())
	}
}

// refreshNowSafely applies the same recovery boundary to every trigger.
func (s *RefreshService) refreshNowSafely(ctx context.Context, q *remotesessions_repo.Queries, client remotesessions_repo.GetRemoteSessionClientWithIssuerByIDRow, sess remotesessions_repo.RemoteSession, callerResource string, trigger remotesessionmetrics.RefreshTrigger, attribution RefreshAttribution) (result RefreshResult, err error) {
	defer func() {
		if recovered := recover(); recovered != nil {
			cause := fmt.Errorf("outbound session refresh panicked: %v", recovered)
			s.logger.ErrorContext(ctx, "outbound session refresh panicked", attr.SlogError(cause), attr.SlogErrorStack(string(debug.Stack())))
			s.metrics.Record(ctx, client.IssuerUrl, trigger, remotesessionmetrics.RefreshOutcomeInternalError)
			failureRecorded, stepRecorded := s.recordRefresh(ctx, attribution, sess, client, trigger, remotesessionmetrics.RefreshOutcomeInternalError, cause)
			err = &RefreshError{IssuerURL: client.IssuerUrl, Outcome: remotesessionmetrics.RefreshOutcomeInternalError, retryAfter: 0, visibleOutage: RefreshOutageNone, outageCause: RefreshOutageNone, failureRecorded: failureRecorded, stepRecorded: stepRecorded, err: cause}
		}
	}()
	return s.refreshNow(ctx, q, client, sess, callerResource, trigger, attribution)
}

// refreshNow is RefreshNow's body, on whichever goroutine the trigger requires.
func (s *RefreshService) refreshNow(ctx context.Context, q *remotesessions_repo.Queries, client remotesessions_repo.GetRemoteSessionClientWithIssuerByIDRow, sess remotesessions_repo.RemoteSession, callerResource string, trigger remotesessionmetrics.RefreshTrigger, attribution RefreshAttribution) (RefreshResult, error) {
	var zero RefreshResult

	kind := RefreshOutageProvider
	if client.TunneledMcpServerID.Valid {
		kind = RefreshOutageTunnel
	}
	// A person asking for a refresh gets one; everything else waits out an outage.
	if trigger != remotesessionmetrics.RefreshTriggerManual {
		if wait := s.refreshCooldownRemaining(ctx, sess); wait > 0 {
			s.metrics.Record(ctx, client.IssuerUrl, trigger, remotesessionmetrics.RefreshOutcomeDeferred)
			recorded, _ := s.RecordedOutage(ctx, sess)
			return zero, &RefreshError{IssuerURL: client.IssuerUrl, Outcome: remotesessionmetrics.RefreshOutcomeDeferred, retryAfter: wait, visibleOutage: recorded, outageCause: kind, failureRecorded: false, stepRecorded: false, err: &refreshDeferredError{wait: wait, why: refreshDeferralCooldown, address: s.recordedAddress(ctx, sess)}}
		}
	}

	// The grant the POST actually presented, which a concurrent reconnect can move past sess.
	attempted := sess
	result, postLockClient, restatement, err := s.refresh(ctx, q, sess, callerResource, &attempted, attribution)
	if attribution.scheduledEligibility != nil && result.Outcome == remotesessionmetrics.RefreshOutcomeAdoptedConcurrentWinner {
		// A scheduled worker does not need the winner's token. Its old claim
		// cannot authorize material from a grant already refreshed elsewhere.
		result = RefreshResult{Outcome: remotesessionmetrics.RefreshOutcomeSessionInactive} //nolint:exhaustruct_v5 // no grant is published
	}
	if postLockClient != nil {
		client = *postLockClient
	}
	if err != nil {
		outcome := refreshOutcomeForError(ctx, err)
		s.metrics.Record(ctx, client.IssuerUrl, trigger, outcome)
		failureRecorded, stepRecorded := s.recordRefresh(ctx, attribution, sess, client, trigger, outcome, err)
		var tokenErr *TokenRefreshError
		if postLockClient != nil && errors.As(err, &tokenErr) {
			noteTokenEndpointMissing(ctx, s.issuerMetadata, client, tokenErr.statusCode, tokenErr.code != "")
		}
		var retryAfter time.Duration
		visibleOutage, outageCause := RefreshOutageNone, RefreshOutageNone
		switch {
		case refreshOutagePaced(outcome, err):
			outageCause = kind
			var recorded bool
			retryAfter, recorded = s.startRefreshCooldown(ctx, attempted, kind, guardian.AddressFailureOf(err, client.TunneledMcpServerID.Valid), err)
			if recorded {
				visibleOutage = kind
			}
		case errors.Is(err, tunnelrouting.ErrRouteStoreUnavailable):
			// Ours and retryable, with no outage of the provider or tunnel to record.
			retryAfter = refreshOutageCooldown
		case outcome == remotesessionmetrics.RefreshOutcomeDeferred:
			if deferred, ok := errors.AsType[*refreshDeferredError](err); ok {
				retryAfter = deferred.wait
				if deferred.why == refreshDeferralCooldown {
					outageCause = kind
					visibleOutage, _ = s.RecordedOutage(ctx, attempted)
				}
			}
		case outcome != remotesessionmetrics.RefreshOutcomeCanceled:
			// This attempt ended some other way, so an earlier address cause no longer describes it.
			s.clearRefreshAddress(ctx, attempted)
		}
		return zero, &RefreshError{IssuerURL: client.IssuerUrl, Outcome: outcome, retryAfter: retryAfter, visibleOutage: visibleOutage, outageCause: outageCause, failureRecorded: failureRecorded, stepRecorded: stepRecorded, err: err}
	}
	if result.Outcome == remotesessionmetrics.RefreshOutcomeRefreshed {
		s.clearRefreshOutage(ctx, attempted)
	}
	if restatement != nil {
		// Outside the single-flight lease: verifying an ID token may wait on
		// the issuer's key set, and the lease is sized for the token POST.
		if trigger == remotesessionmetrics.RefreshTriggerRequest {
			// Detached so a cold key-set fetch never holds the tool call; the write is CAS-protected.
			s.restatements.Go(func() {
				s.restateIdentity(ctx, q, restatement.client, result.Session, restatement.tok, restatement.previousSubject)
			})
		} else {
			result.Session = s.restateIdentity(ctx, q, restatement.client, result.Session, restatement.tok, restatement.previousSubject)
		}
	}
	result.IssuerURL = client.IssuerUrl
	s.metrics.Record(ctx, client.IssuerUrl, trigger, result.Outcome)
	_, _ = s.recordRefresh(ctx, attribution, sess, client, trigger, result.Outcome, nil)
	return result, nil
}

// refreshClientLoadError wraps a failed load of the client and issuer a
// refresh must use. A missing row means the client or its issuer was deleted
// while a session still depends on it, which only an administrator repairs;
// any other failure is the database answering and may clear on retry.
func refreshClientLoadError(err error) error {
	if errors.Is(err, pgx.ErrNoRows) {
		return newTokenRefreshError("the session's client or identity provider no longer exists; check the issuer's configuration", err, refreshRemedyAdministrator)
	}
	return fmt.Errorf("load remote_session_client for refresh: %w", err)
}

// refreshOutcomeForError maps a failed refresh onto the metric outcome set.
//
// The POST and the store run detached from the caller, so their markers are
// checked first: a deadline on either is never the caller's, even if ctx has
// since ended. Any other deadline is the caller's own only when ctx has expired.
//
// invalid_grant and invalid_client are checked before the status-based
// buckets because refresh clears the grant on either regardless of status,
// and the metric describes what Speakeasy did: a 429 or 5xx that also carried one
// of them left the session without a refresh grant.
func refreshOutcomeForError(ctx context.Context, err error) remotesessionmetrics.RefreshOutcome {
	var tokenErr *TokenRefreshError
	switch {
	case errors.As(err, new(*refreshDeferredError)):
		return remotesessionmetrics.RefreshOutcomeDeferred
	case errors.Is(err, ErrNoValidToken):
		return remotesessionmetrics.RefreshOutcomeNoGrant
	case errors.Is(err, errRefreshUpstreamUnreachable):
		return remotesessionmetrics.RefreshOutcomeUnreachable
	case errors.Is(err, errRefreshOutcomeNotStored):
		return remotesessionmetrics.RefreshOutcomeInternalError
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded) && ctx.Err() != nil:
		return remotesessionmetrics.RefreshOutcomeCanceled
	case !errors.As(err, &tokenErr) || tokenErr.statusCode == 0:
		// Plain infrastructure errors, and TokenRefreshErrors raised before or
		// after the POST (no token endpoint, unreadable stored values, an empty
		// upstream response, a lost compare-and-swap) rather than by it.
		return remotesessionmetrics.RefreshOutcomeInternalError
	case tokenErr.invalidGrant():
		return remotesessionmetrics.RefreshOutcomeInvalidGrant
	case tokenErr.invalidClient():
		return remotesessionmetrics.RefreshOutcomeInvalidClient
	case tokenErr.failure().Status == oautherr.RefreshStatusRateLimited:
		return remotesessionmetrics.RefreshOutcomeRateLimited
	case tokenErr.failure().Status == oautherr.RefreshStatusServerError:
		return remotesessionmetrics.RefreshOutcomeUpstreamError
	case tokenErr.failure().Code == oautherr.RefreshCodeMissing:
		return remotesessionmetrics.RefreshOutcomeRejectedUnparsed
	default:
		return remotesessionmetrics.RefreshOutcomeRejected
	}
}

// refresh is RefreshNow's body: the single-flight lock, the re-reads either
// side of the upstream POST, and the invalid_grant clearing. RefreshNow wraps
// it so the metric sample and the RefreshError are produced in exactly one
// place regardless of which of the many return paths below is taken.
//
// The string is the issuer URL of the client row re-read after the lock,
// the one the POST was sent to; it is empty on every return that happens
// before that read, and RefreshNow falls back to its pre-lock label there.
func (s *RefreshService) refresh(
	ctx context.Context,
	q *remotesessions_repo.Queries,
	sess remotesessions_repo.RemoteSession,
	callerResource string,
	attempted *remotesessions_repo.RemoteSession,
	attribution RefreshAttribution,
) (RefreshResult, *remotesessions_repo.GetRemoteSessionClientWithIssuerByIDRow, *identityRestatement, error) {
	var zero RefreshResult

	// An unreadable refresh token can't be sent, so it never takes the lease;
	// a row that moved since the snapshot is used instead. The post-lock reread checks again.
	// A key that cannot open it right now fails the refresh as retryable.
	if hasRefreshToken(sess) && refreshTokenUsable(sess, time.Now()) {
		if _, err := openRefreshToken(ctx, s.tokens, sess); err != nil && !orgencryption.IsUnreadable(err) {
			return zero, nil, nil, newTokenRefreshError("the session's stored refresh token could not be opened right now; try again shortly", err, refreshRemedyRetry)
		} else if err != nil {
			current, done, rerr := s.rereadActiveSession(ctx, q, sess, sess.UpdatedAt.Time)
			if rerr != nil {
				return zero, nil, nil, rerr
			}
			if done != nil {
				return *done, nil, nil, nil
			}
			sess = current
			*attempted = current
			if hasRefreshToken(sess) && refreshTokenUsable(sess, time.Now()) {
				if _, err := s.readRefreshToken(ctx, sess); err != nil {
					return zero, nil, nil, err
				}
			}
		}
	}

	lockKey := RefreshLockKey(sess.SubjectUrn, sess.RemoteSessionClientID)
	lockAcquiredAt := time.Now()
	// Only a renewable cache holds the lease through the store; Redis is one.
	leases, renewable := s.locks.(cache.RenewableLeaseCache)
	leaseOwner := uuid.NewString()
	acquire := func() (bool, error) {
		if renewable {
			return leases.AcquireLease(ctx, lockKey, leaseOwner, refreshLockTTL)
		}
		return s.locks.Add(ctx, lockKey, refreshLockTTL)
	}
	held, lockErr := acquire()

	if lockErr == nil && !held {
		winner, ok, wait := s.awaitRefreshedSession(ctx, q, sess)
		switch {
		case ok:
			return winner, nil, nil, nil
		case wait > 0:
			return zero, nil, nil, &refreshDeferredError{wait: wait, why: refreshDeferralCooldown, address: s.recordedAddress(ctx, sess)}
		}
		if err := ctx.Err(); err != nil {
			return zero, nil, nil, fmt.Errorf("wait for a concurrent refresh: %w", err)
		}
		// No POST while another request holds the lock: two presenting one token can revoke the family (RFC 9700 section 4.14.2).
		lockAcquiredAt = time.Now()
		held, lockErr = acquire()
		if lockErr == nil && !held {
			return zero, nil, nil, &refreshDeferredError{wait: refreshOutageCooldown, why: refreshDeferralLockHeld, address: guardian.AddressFine}
		}
	}

	switch {
	case lockErr != nil:
		// Refreshing unserialized beats refusing to refresh; the CAS still
		// stops a losing writer from clobbering.
		s.logger.WarnContext(ctx, "outbound session refresh lock unavailable; refreshing without single-flight",
			attr.SlogRemoteSessionClientID(sess.RemoteSessionClientID.String()),
			attr.SlogCacheKey(lockKey),
			attr.SlogError(lockErr),
		)
	default:
		defer o11y.LogDefer(ctx, s.logger, "failed to release outbound session refresh lock", func() error {
			// Detached: MCP clients disconnect mid-refresh routinely, and a
			// skipped release strands the lease for its full TTL.
			releaseCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), refreshReleaseTimeout)
			defer cancel()

			if renewable {
				if _, err := leases.ReleaseLeaseIfOwner(releaseCtx, lockKey, leaseOwner); err != nil {
					return fmt.Errorf("release refresh lease: %w", err)
				}
				return nil
			}

			// Past TTL the key may be a new holder's lock. Skip delete; TTL reaps.
			if time.Since(lockAcquiredAt) >= refreshLockTTL {
				s.logger.WarnContext(ctx, "outbound session refresh outlived its lock lease; leaving release to TTL",
					attr.SlogRemoteSessionClientID(sess.RemoteSessionClientID.String()),
					attr.SlogCacheKey(lockKey),
				)
				return nil
			}

			return s.locks.Delete(releaseCtx, lockKey)
		})
	}

	// sess predates the lock, so a holder that finished while we were acquiring
	// has already consumed its refresh token. Replaying one makes providers with
	// reuse detection (OAuth 2.0 Security BCP, RFC 9700 section 4.14.2) revoke the whole family,
	// the winner's fresh pair included, which nothing below can detect.
	current, done, err := s.rereadActiveSession(ctx, q, sess, sess.UpdatedAt.Time)
	if err != nil {
		return zero, nil, nil, err
	}
	if done != nil {
		return *done, nil, nil, nil
	}
	sess = current
	*attempted = current

	if !hasRefreshToken(current) {
		return zero, nil, nil, ErrNoValidToken
	}
	if !refreshTokenUsable(current, time.Now()) {
		return zero, nil, nil, ErrNoValidToken
	}

	var sendBy time.Time
	if attribution.scheduledEligibility != nil {
		eligibility, err := attribution.scheduledEligibility(ctx, sess)
		if errors.Is(err, pgx.ErrNoRows) {
			return RefreshResult{Outcome: remotesessionmetrics.RefreshOutcomeSessionInactive}, nil, nil, nil //nolint:exhaustruct_v5 // no grant was presented
		}
		if err != nil {
			return zero, nil, nil, fmt.Errorf("recheck scheduled outbound session refresh eligibility: %w", err)
		}
		callerResource = clientUpstreamResource(eligibility.Resources)
		sendBy = eligibility.SendBy
	}

	// The persisted binding wins over the caller-derived fallback: the token
	// family was granted for the resource recorded at code exchange, and a
	// request-derived value can drift from it (e.g. after MCP server moves).
	resource := conv.FromPGTextOrEmpty[string](sess.Resource)
	if resource == "" {
		resource = callerResource
	}
	if resource == "" && attribution.scheduledEligibility == nil {
		// Legacy row minted before the resource column, with no caller value:
		// derive the client's own so it is never replayed against another
		// upstream's audience.
		var err error
		resource, err = s.fallbackResourceForGrant(ctx, sess)
		if err != nil {
			return zero, nil, nil, fmt.Errorf("derive fallback resource: %w", err)
		}
	}

	// A hosted request accepts only an unqualified grant. Recheck after
	// acquiring the lock and deriving any legacy fallback, before sending
	// credentials or asking the provider for an audience we cannot use.
	if ctx.Value(hostedTokenResourceKey{}) == true && resource != "" {
		return zero, nil, nil, ErrNoValidToken
	}

	// Read after the lock: this caller may have waited on it for seconds, and
	// a client secret or token endpoint rotated meanwhile must reach the POST.
	client, err := q.GetRemoteSessionClientWithIssuerByID(ctx, sess.RemoteSessionClientID)
	if err != nil {
		return zero, nil, nil, refreshClientLoadError(err)
	}

	if attribution.scheduledEligibility != nil && resource == "" && (!client.ResourceIndicatorSupported.Valid || client.ResourceIndicatorSupported.Bool) {
		// Do not silently request a provider-default audience for an older
		// grant whose typed route does not yield an unambiguous resource.
		return RefreshResult{Outcome: remotesessionmetrics.RefreshOutcomeSessionInactive}, &client, nil, nil //nolint:exhaustruct_v5 // no grant was presented
	}

	now := time.Now()
	postDeadline := refreshPostDeadline(lockAcquiredAt, now)
	if !postDeadline.After(now) {
		return zero, &client, nil, &refreshDeferredError{wait: refreshOutageCooldown, why: refreshDeferralSetupSlow, address: guardian.AddressFine}
	}

	// The provider may consume the refresh token once the POST starts; keep its replacement.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), refreshRotationTimeout)
	defer cancel()

	if renewable && lockErr == nil && held {
		renewed, err := leases.RenewLease(ctx, lockKey, leaseOwner, refreshRotationTimeout)
		switch {
		case err != nil:
			s.logger.WarnContext(ctx, "failed to extend outbound session refresh lease",
				attr.SlogRemoteSessionClientID(sess.RemoteSessionClientID.String()),
				attr.SlogCacheKey(lockKey),
				attr.SlogError(err),
			)
		case !renewed:
			// Another caller may be presenting this refresh token by now.
			return zero, &client, nil, fmt.Errorf("%w: %w", errRefreshLeaseLost, &refreshDeferredError{wait: refreshOutageCooldown, why: refreshDeferralSetupSlow, address: guardian.AddressFine})
		default:
			// The renewed lease covers the POST and the store.
			postDeadline = time.Now().Add(refreshUpstreamTimeout)
		}
	}

	// Loading the client and renewing the lease can block past a local
	// lifetime deadline or a revocation. Recheck the exact grant before
	// credentials are prepared and sent.
	if attribution.scheduledEligibility != nil {
		eligibility, err := attribution.scheduledEligibility(ctx, sess)
		if errors.Is(err, pgx.ErrNoRows) {
			return RefreshResult{Outcome: remotesessionmetrics.RefreshOutcomeSessionInactive}, &client, nil, nil //nolint:exhaustruct_v5 // no grant was presented
		}
		if err != nil {
			return zero, &client, nil, fmt.Errorf("recheck scheduled remote session refresh eligibility before sending: %w", err)
		}
		sendBy = eligibility.SendBy
	}

	updated, tok, refreshErr := s.refreshSessionTokens(ctx, q, client, sess, resource, postDeadline, sendBy)
	if errors.Is(refreshErr, errScheduledGrantIneligible) {
		return RefreshResult{Outcome: remotesessionmetrics.RefreshOutcomeSessionInactive}, &client, nil, nil //nolint:exhaustruct_v5 // no grant was presented
	}
	if refreshErr == nil {
		accessToken := tok.AccessToken
		// The issuer authenticated the client, so an earlier rejection was not
		// the registration being lost (an operator has since fixed the secret,
		// or the issuer had a bad minute). Clear the marker so the client is
		// not flagged for re-registration; best-effort, the refresh stands.
		if client.UpstreamRejectedAt.Valid {
			if _, err := q.ClearRemoteSessionClientUpstreamRejected(ctx, remotesessions_repo.ClearRemoteSessionClientUpstreamRejectedParams{
				ID:       sess.RemoteSessionClientID,
				ClientID: client.ExternalClientID,
			}); err != nil {
				s.logger.WarnContext(ctx, "failed to clear the upstream rejection marker after a successful refresh",
					attr.SlogRemoteSessionClientID(sess.RemoteSessionClientID.String()),
					attr.SlogError(err),
				)
			}
		}
		// The stamp is permanent, so record which rows the backfill wrote and
		// what it wrote — the only way to find them again if a value is wrong.
		if !sess.Resource.Valid && updated.Resource.Valid {
			s.logger.InfoContext(ctx, "backfilled the outbound session resource binding during refresh",
				attr.SlogRemoteSessionClientID(sess.RemoteSessionClientID.String()),
				attr.SlogUserSessionIssuerID(sess.UserSessionIssuerID.String()),
				attr.SlogOAuthResource(updated.Resource.String),
			)
		}
		return RefreshResult{Session: updated, AccessToken: accessToken, SourceUpdatedAt: sess.UpdatedAt.Time, Outcome: remotesessionmetrics.RefreshOutcomeRefreshed, IssuerURL: ""}, &client, &identityRestatement{client: client, tok: tok, previousSubject: sess.UpstreamSubject.String}, nil
	}

	var tokenRefreshErr *TokenRefreshError
	clearGrant := errors.As(refreshErr, &tokenRefreshErr) && tokenRefreshErr.invalidGrant()
	endedReason := EndedReasonRenewalRefused
	if errors.As(refreshErr, &tokenRefreshErr) && tokenRefreshErr.invalidClient() {
		endedReason = EndedReasonRegistrationRejected
		// The issuer has forgotten the client, not just this grant. Record it on
		// the client row so the next remote login confirms and re-registers,
		// instead of sending the same dead client_id back to the authorize
		// endpoint. The grant is cleared only once that record is on file: a
		// cleared grant with no marker would leave the next login nothing to act
		// on, whereas a kept grant simply lands here again on the next refresh.
		if _, err := q.MarkRemoteSessionClientUpstreamRejected(ctx, remotesessions_repo.MarkRemoteSessionClientUpstreamRejectedParams{
			ID:       sess.RemoteSessionClientID,
			ClientID: client.ExternalClientID,
		}); err != nil {
			s.logger.WarnContext(ctx, "failed to mark outbound session client as rejected by its issuer; keeping the grant so the next refresh retries",
				attr.SlogRemoteSessionClientID(sess.RemoteSessionClientID.String()),
				attr.SlogOAuthIssuer(client.IssuerUrl),
				attr.SlogError(err),
			)
		} else {
			clearGrant = true
		}
	}
	if clearGrant {
		_, err := q.ClearRemoteSessionRefreshTokenAfterInvalidGrant(ctx, remotesessions_repo.ClearRemoteSessionRefreshTokenAfterInvalidGrantParams{
			EndedReason:           endedReason.stored(),
			ID:                    sess.ID,
			SubjectUrn:            sess.SubjectUrn,
			RemoteSessionClientID: sess.RemoteSessionClientID,
			ExpectedUpdatedAt:     sess.UpdatedAt,
		})
		switch {
		case err == nil:
			// A dead grant needs a reconnect, not a retry, so no outage stays on record.
			s.clearRefreshOutage(ctx, sess)
			return zero, &client, nil, refreshErr
		case !errors.Is(err, pgx.ErrNoRows):
			return zero, &client, nil, fmt.Errorf("clear outbound session refresh token after %s: %w: %w", tokenRefreshErr.UpstreamCode(), errRefreshOutcomeNotStored, err)
		}
		// A row that moved after our refresh attempt belongs to a concurrent
		// winner. Re-read it below and adopt that token instead of clearing it.
	}

	latest, err := q.GetActiveRemoteSession(ctx, remotesessions_repo.GetActiveRemoteSessionParams{
		SubjectUrn:            sess.SubjectUrn,
		RemoteSessionClientID: sess.RemoteSessionClientID,
	})
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && latest.ID != sess.ID) {
		zero.Outcome = remotesessionmetrics.RefreshOutcomeSessionInactive
		return zero, &client, nil, nil
	}
	if err != nil {
		return zero, &client, nil, refreshErr
	}

	// Nothing else moved the row, so our failure is the real state of the
	// session rather than the losing half of a race.
	if !latest.UpdatedAt.Time.After(sess.UpdatedAt.Time) {
		return zero, &client, nil, refreshErr
	}

	if !accessTokenLive(latest, time.Now()) {
		return zero, &client, nil, refreshErr
	}
	plain, err := openAccessToken(ctx, s.tokens, latest)
	switch {
	case err != nil && orgencryption.IsKeyProblem(err):
		// A concurrent winner holds a live token the key cannot open right
		// now. Our own failure no longer describes the session, so the caller
		// retries instead of acting on it.
		return zero, &client, nil, newTokenRefreshError("the session's refreshed access token could not be opened right now; try again shortly", err, refreshRemedyRetry)
	case err != nil:
		return zero, &client, nil, refreshErr
	}

	return RefreshResult{Session: latest, AccessToken: plain, SourceUpdatedAt: latest.UpdatedAt.Time, Outcome: remotesessionmetrics.RefreshOutcomeAdoptedConcurrentWinner, IssuerURL: ""}, &client, nil, nil
}

// AccessTokenExpirySkew is the window before access_expires_at within which a
// stored access token is refreshed rather than forwarded. It absorbs clock
// drift against the upstream and the time the proxied call itself takes: a
// token that expires mid-request is rejected upstream exactly as an expired
// one is, so refreshing a moment early costs one refresh grant where
// forwarding the token costs the caller a failed tool call.
const AccessTokenExpirySkew = 30 * time.Second

// accessTokenLive reports whether sess's stored access token is inside its
// stated lifetime at now: the authorization is live and either no access
// expiry is known or the deadline has not passed. This is the bar for adopting
// a row a concurrent refresh wrote moments ago: that token is the newest a
// refresh can produce, so refreshing again would only spend another grant on a
// token with the same lifetime — and against a provider whose tokens live
// shorter than AccessTokenExpirySkew, every waiter would reject every winner.
func accessTokenLive(sess remotesessions_repo.RemoteSession, now time.Time) bool {
	return authorizationUsable(sess, now) &&
		(!sess.AccessExpiresAt.Valid || sess.AccessExpiresAt.Time.After(now))
}

// accessTokenUsable reports whether sess's stored access token should be
// forwarded at now rather than refreshed. A live token is forwarded unless a
// usable refresh grant exists and the deadline is within
// AccessTokenExpirySkew. With no refresh path the token is forwarded until its
// stated deadline: the only alternative is a reconnect prompt
// AccessTokenExpirySkew early, and ListRemoteSessionStatusesForSubject reports
// that same window as active.
func accessTokenUsable(sess remotesessions_repo.RemoteSession, now time.Time) bool {
	if !accessTokenLive(sess, now) {
		return false
	}
	if !sess.AccessExpiresAt.Valid || !hasRefreshToken(sess) || !refreshTokenUsable(sess, now) {
		return true
	}
	return sess.AccessExpiresAt.Time.After(now.Add(AccessTokenExpirySkew))
}

// hasRefreshToken reports whether sess stores a refresh token in either copy.
func hasRefreshToken(sess remotesessions_repo.RemoteSession) bool {
	return upstreamtokens.Has(refreshTokenCopies(sess))
}

func refreshTokenUsable(sess remotesessions_repo.RemoteSession, now time.Time) bool {
	return authorizationUsable(sess, now) &&
		(!sess.RefreshExpiresAt.Valid || sess.RefreshExpiresAt.Time.After(now))
}

func authorizationUsable(sess remotesessions_repo.RemoteSession, now time.Time) bool {
	return !sess.AuthorizationExpiresAt.Valid || sess.AuthorizationExpiresAt.Time.After(now)
}

// rereadActiveSession re-reads sess's binding before a refresh. A revoked or
// replaced row ends it as inactive: refreshing would rotate tokens nothing
// will hold. A row moved past snapshotAt with a live token this key can read
// is adopted. Otherwise it returns the current row to refresh; a winner's
// token this key can't read is renewed instead. A store that can't answer
// fails the refresh, since the write after the POST would fail too.
func (s *RefreshService) rereadActiveSession(ctx context.Context, q *remotesessions_repo.Queries, sess remotesessions_repo.RemoteSession, snapshotAt time.Time) (remotesessions_repo.RemoteSession, *RefreshResult, error) {
	var none remotesessions_repo.RemoteSession
	current, err := q.GetActiveRemoteSession(ctx, remotesessions_repo.GetActiveRemoteSessionParams{
		SubjectUrn:            sess.SubjectUrn,
		RemoteSessionClientID: sess.RemoteSessionClientID,
	})
	switch {
	case errors.Is(err, pgx.ErrNoRows), err == nil && current.ID != sess.ID:
		return none, &RefreshResult{Session: none, AccessToken: "", SourceUpdatedAt: time.Time{}, Outcome: remotesessionmetrics.RefreshOutcomeSessionInactive, IssuerURL: ""}, nil
	case err != nil:
		return none, nil, fmt.Errorf("re-read active remote_session: %w", err)
	}
	if current.UpdatedAt.Time.After(snapshotAt) && accessTokenLive(current, time.Now()) {
		if plain, derr := openAccessToken(ctx, s.tokens, current); derr == nil {
			return none, &RefreshResult{Session: current, AccessToken: plain, SourceUpdatedAt: current.UpdatedAt.Time, Outcome: remotesessionmetrics.RefreshOutcomeAdoptedConcurrentWinner, IssuerURL: ""}, nil
		}
	}
	return current, nil, nil
}

// awaitRefreshedSession returns the session row and access token the lock
// holder wrote, or a terminal inactive result if that exact row was revoked
// or replaced. Reports false if the row has not moved within refreshWaitBudget,
// rather than stranding the caller on a dead holder, and a wait when the holder
// hit an outage that now paces this binding.
func (s *RefreshService) awaitRefreshedSession(
	ctx context.Context,
	q *remotesessions_repo.Queries,
	sess remotesessions_repo.RemoteSession,
) (RefreshResult, bool, time.Duration) {
	var zero RefreshResult

	ticker := time.NewTicker(refreshWaitPoll)
	defer ticker.Stop()

	deadline := time.NewTimer(refreshWaitBudget)
	defer deadline.Stop()

	for {
		select {
		case <-ctx.Done():
			return zero, false, 0
		case <-deadline.C:
			return zero, false, 0
		case <-ticker.C:
		}

		latest, err := q.GetActiveRemoteSession(ctx, remotesessions_repo.GetActiveRemoteSessionParams{
			SubjectUrn:            sess.SubjectUrn,
			RemoteSessionClientID: sess.RemoteSessionClientID,
		})
		if errors.Is(err, pgx.ErrNoRows) || (err == nil && latest.ID != sess.ID) {
			// Terminal for this exact row: do not fall through to a new POST.
			zero.Outcome = remotesessionmetrics.RefreshOutcomeSessionInactive
			return zero, true, 0
		}
		if err != nil {
			return zero, false, 0
		}
		if !latest.UpdatedAt.Time.After(sess.UpdatedAt.Time) {
			if wait := s.refreshCooldownRemaining(ctx, sess); wait > 0 {
				return zero, false, wait
			}
			continue
		}
		if !accessTokenLive(latest, time.Now()) {
			return zero, false, 0
		}

		plain, err := openAccessToken(ctx, s.tokens, latest)
		if err != nil {
			return zero, false, 0
		}

		return RefreshResult{Session: latest, AccessToken: plain, SourceUpdatedAt: latest.UpdatedAt.Time, Outcome: remotesessionmetrics.RefreshOutcomeAdoptedConcurrentWinner, IssuerURL: ""}, true, 0
	}
}
