// What sign-in steps record on their connection attempt. None of this changes a response.

package mcp

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	redisCache "github.com/go-redis/cache/v9"
	"github.com/google/uuid"

	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/guardian"
	"github.com/speakeasy-api/gram/server/internal/mcp/mcpmetrics"
	"github.com/speakeasy-api/gram/server/internal/mcp/mcpversions"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionattempts"
	"github.com/speakeasy-api/gram/server/internal/networkingress"
	"github.com/speakeasy-api/gram/server/internal/oauthui"
	"github.com/speakeasy-api/gram/server/internal/oauthwire"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/remotemcp"
	"github.com/speakeasy-api/gram/server/internal/remotesessions"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/identitychaining"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/remotesessionmetrics"
	"github.com/speakeasy-api/gram/server/internal/signins"
	"github.com/speakeasy-api/gram/server/internal/urn"
	"github.com/speakeasy-api/gram/server/internal/usersessions/assertion/idjag"
	"github.com/speakeasy-api/gram/server/internal/usersessions/assertion/privatekeyjwt"
	"github.com/speakeasy-api/gram/server/internal/usersessions/jwks"
	"github.com/speakeasy-api/gram/tunnel/wire"
)

// connectionAttemptEndTTL outlives the longest a browser attempt can stay live.
const connectionAttemptEndTTL = 2 * time.Hour

const (
	// attemptEndingReferenceWait is how long a failure response waits for its ending to be accepted.
	attemptEndingReferenceWait = 200 * time.Millisecond

	// attemptEndingTimeout bounds one claim of an attempt's ending.
	attemptEndingTimeout = 5 * time.Second

	// memberStatusTimeout bounds the consent page's member status check; past it every row is written.
	memberStatusTimeout = time.Second

	// maxPendingAttemptEndings bounds claims waiting on a slow Redis.
	maxPendingAttemptEndings = 256
)

// federatedHappened names a failure of the organization's own sign-in service.
func federatedHappened(err error) mcpconnectionattempts.Code {
	switch {
	case errors.Is(err, remotesessions.ErrFederatedConfiguration):
		return mcpconnectionattempts.CodeConfigurationRequired
	case errors.Is(err, remotesessions.ErrFederatedSigning):
		return mcpconnectionattempts.CodeInternalError
	case errors.Is(err, remotesessions.ErrFederatedUnavailable):
		return mcpconnectionattempts.CodeIDPTransientFailure
	case errors.Is(err, remotesessions.ErrFederatedIdentity):
		return mcpconnectionattempts.CodeSignInProviderError
	default:
		return mcpconnectionattempts.CodeInternalError
	}
}

// federatedOnward records a consumed handoff without changing its response.
func federatedOnward(ctx context.Context, t *mcpconnectionattempts.Tracker, err error) error {
	if err != nil {
		t.Refuse(ctx, federatedHappened(err))
		return err
	}
	t.Continue()
	return nil
}

// recoveryScope is the server a recovery link connects.
func recoveryScope(recovery connectionRecovery) mcpconnectionattempts.Scope {
	return mcpconnectionattempts.ServerScope(recovery.OrganizationID, recovery.ProjectID, recovery.McpServerID, mcpconnectionattempts.AppRecoveryLink)
}

func recoveryHappened(err error) mcpconnectionattempts.Code {
	switch {
	case errors.Is(err, errRecoveryNoAccess):
		return mcpconnectionattempts.CodeNoServerAccess
	case errors.Is(err, errRecoveryUnavailable):
		return mcpconnectionattempts.CodeConnectionChanged
	case errors.Is(err, errRecoveryOtherUser):
		return mcpconnectionattempts.CodeSessionChanged
	default:
		return mcpconnectionattempts.CodeInternalError
	}
}

// refusedWithoutRow is a refusal with no proof of a real flow: a metric, never a row.
func (s *Service) refusedWithoutRow(ctx context.Context, t *mcpconnectionattempts.Tracker, reason string) {
	t.Continue()
	s.metrics.RecordConnectionRefusalWithoutRow(ctx, reason)
}

// refuseRemoteSessionUnavailable records an outage under its owner; a lock-held refresh is the lock holder's row.
func (s *Service) refuseRemoteSessionUnavailable(ctx context.Context, t *mcpconnectionattempts.Tracker, err error) {
	code := remotesessions.ConnectionOutageHappened(err)
	if code == (mcpconnectionattempts.Code{}) {
		s.refusedWithoutRow(ctx, t, "refresh_busy")
		return
	}
	t.Refuse(ctx, code)
}

// recordWrongConsentBrowser leaves the page usable for the right browser. The
// endpoint comes from the route, so the state must belong to it before writing.
func (s *Service) recordWrongConsentBrowser(r *http.Request, endpoint *ResolvedMcpEndpoint, challengeState AuthnChallengeState) {
	ctx := r.Context()
	fromRequest := mcpconnectionattempts.FromRequest(r)
	if endpoint.validateChallengeRef(challengeState.Endpoint, challengeState.UserSessionIssuerID) != nil {
		return
	}
	attempt := challengeState.connectionAttempt(s.aiCatalog.SnapshotFor(ctx), endpoint)
	if challengeState.CodeReconnect.expired(time.Now()) || challengeState.WorkloadReconnect.expired(time.Now()) || browserBindingExpired(challengeState, time.Now()) {
		s.endAttemptOnce(ctx, s.logger, attempt, mcpconnectionattempts.StepInboundConsent, mcpconnectionattempts.CodeExpired, fromRequest, mcpconnectionattempts.Subject(challengeState.Subject))
		return
	}
	s.connections.Step(ctx, attempt, mcpconnectionattempts.StepInboundConsent, mcpconnectionattempts.CodeSessionChanged, fromRequest, mcpconnectionattempts.Subject(challengeState.Subject))
}

// consentBrowserError records a consent request that failed its browser check
// and refuses it: a challenge out of time as expired, any other as a request
// from another browser.
func (s *Service) consentBrowserError(r *http.Request, endpoint *ResolvedMcpEndpoint, challengeState AuthnChallengeState, err error) error {
	s.recordWrongConsentBrowser(r, endpoint, challengeState)
	if errors.Is(err, errChallengeBrowserExpired) {
		return fmt.Errorf("validate consent request: %w", oops.WithBrowserReason(oops.E(oops.CodeBadRequest, err, "authn challenge expired"), oauthui.ReasonExpired))
	}
	return fmt.Errorf("validate consent request: %w", oops.WithBrowserReason(oops.E(oops.CodeBadRequest, err, "invalid consent browser binding"), oauthui.ReasonSessionChanged))
}

// reconnectFailure maps a failed catalogue reconnect, and whether a retry can't fix it.
func reconnectFailure(err error) (mcpconnectionattempts.Code, mcpconnectionattempts.Option, bool) {
	switch {
	case errors.Is(err, errReconnectCatalogSuperseded):
		return mcpconnectionattempts.CodeConnectionCatalogExpired, mcpconnectionattempts.Detail("another_approval"), true
	case errors.Is(err, errConnectionCatalogExpired), errors.Is(err, redisCache.ErrCacheMiss):
		return mcpconnectionattempts.CodeConnectionCatalogExpired, mcpconnectionattempts.Detail(""), true
	case errors.Is(err, errReconnectConnectionInactive):
		return mcpconnectionattempts.CodeRefreshTokenRevoked, mcpconnectionattempts.Detail("revoked_during_review"), true
	case errors.Is(err, errReconnectCatalogChanged), errors.Is(err, errReconnectCatalogNotFrozen), errors.Is(err, errConsentConfigurationChanged):
		return mcpconnectionattempts.CodeConnectionChanged, mcpconnectionattempts.Detail("catalog_setup"), true
	case errors.Is(err, errConnectionCatalogTooLarge):
		return mcpconnectionattempts.CodeCatalogTooLarge, mcpconnectionattempts.Detail(""), false
	default:
		return mcpconnectionattempts.CodeInternalError, mcpconnectionattempts.Detail(""), false
	}
}

// refuseReconnect ends the attempt once when a retry can't help. The review page
// stays reachable, so this can repeat.
func (s *Service) refuseReconnect(r *http.Request, logger *slog.Logger, t *mcpconnectionattempts.Tracker, attempt mcpconnectionattempts.Attempt, err error) {
	ctx := r.Context()
	code, detail, terminal := reconnectFailure(err)
	if !terminal {
		t.Attach(attempt)
		t.Refuse(ctx, code, detail)
		return
	}
	s.endAttemptOnce(ctx, logger, attempt, mcpconnectionattempts.StepInboundConsent, code, detail, mcpconnectionattempts.FromRequest(r))
	t.Continue()
}

// recordTicketExpired is a live connection ticket past its time, on the endpoint it was minted for.
func (s *Service) recordTicketExpired(r *http.Request, endpoint *ResolvedMcpEndpoint, ticket AuthnChallengeState, app mcpconnectionattempts.App) {
	if endpoint.validateChallengeRef(ticket.Endpoint, ticket.UserSessionIssuerID) != nil {
		return
	}
	s.connections.Once(r.Context(), connectionScope(endpoint, app), mcpconnectionattempts.StepInboundAuthorize, mcpconnectionattempts.CodeExpired, mcpconnectionattempts.FromRequest(r))
}

// accessHappened is no_server_access only when access was truly refused.
func accessHappened(err error) mcpconnectionattempts.Code {
	if errors.Is(err, errConsentAgentDenied) {
		return mcpconnectionattempts.CodeNoServerAccess
	}
	if denied, ok := errors.AsType[*oops.ShareableError](err); ok && denied.Code == oops.CodeForbidden {
		return mcpconnectionattempts.CodeNoServerAccess
	}
	return mcpconnectionattempts.CodeInternalError
}

// accessRefusal explains a refused access check without blaming the MCP client; it may refuse an agent or a server rather than the reader.
func accessRefusal(cause, failure error) error {
	if accessHappened(cause) != mcpconnectionattempts.CodeNoServerAccess {
		return failure
	}
	return fmt.Errorf("refuse access: %w", oops.WithBrowserReason(failure, oauthui.ReasonConnectionNotAllowed))
}

// noReadyServerHappened tells a first connect waiting on sign-ins from a real gateway problem.
func noReadyServerHappened(gateway *gatewayConsentView) mcpconnectionattempts.Code {
	waiting, notSetUp := false, false
	for _, server := range gateway.Servers {
		switch server.Status {
		case gatewayServerNotConnected, gatewayServerReconnect, gatewayServerChainPending:
			waiting = true
		case gatewayServerNotSetUp:
			notSetUp = true
		case gatewayServerNoAccess:
		case gatewayServerUnavailable, gatewayServerNoSignIn, gatewayServerConnected, gatewayServerChained:
			return mcpconnectionattempts.CodeMemberToolsMissing
		}
	}
	switch {
	case notSetUp:
		return mcpconnectionattempts.CodeUpstreamSignInNotSetUp
	case waiting:
		return mcpconnectionattempts.CodeNeedsSignIn
	default:
		return mcpconnectionattempts.CodeResourceNotAvailable
	}
}

// ticketClaimHappened reads a failed claim of a connection link. Only a spent or lapsed link is expired.
func ticketClaimHappened(err error) mcpconnectionattempts.Code {
	if errors.Is(err, redisCache.ErrCacheMiss) || errors.Is(err, errCodeReconnectTicketInvalid) {
		return mcpconnectionattempts.CodeExpired
	}
	return mcpconnectionattempts.CodeInternalError
}

// recordConsentPage records what a rendered consent page told the person.
func (s *Service) recordConsentPage(
	ctx context.Context,
	logger *slog.Logger,
	fromRequest mcpconnectionattempts.Option,
	endpoint *ResolvedMcpEndpoint,
	challengeState AuthnChallengeState,
	gateway *gatewayConsentView,
	cards []remoteSessionCard,
	problem mcpconnectionattempts.Happened,
) {
	attempt := challengeState.connectionAttempt(s.aiCatalog.SnapshotFor(ctx), endpoint)
	subject := mcpconnectionattempts.Subject(challengeState.Subject)
	if gateway != nil {
		statuses := make([]memberStatus, 0, len(gateway.Servers))
		for _, server := range gateway.Servers {
			if status, ok := gatewayMemberStatus(gateway, server); ok {
				statuses = append(statuses, status)
			}
		}
		s.recordMemberStatuses(ctx, logger, attempt, statuses, true, subject, fromRequest)
	} else {
		statuses := make([]memberStatus, 0, len(cards))
		for _, card := range cards {
			if status, ok := cardMemberStatus(card); ok {
				statuses = append(statuses, status)
			}
		}
		// Card rows are best effort: without the record of what was written, the next render writes them.
		s.recordMemberStatuses(ctx, logger, attempt, statuses, false, subject, fromRequest)
	}
	if problem != nil {
		s.recordConsentProblem(ctx, logger, attempt, problem, subject, fromRequest)
	}
	if challengeState.FirstParty && !challengeState.CodeReconnect.undecidedOrCanceled() && firstPartyConnected(gateway, cards) {
		s.endAttemptOnce(ctx, logger, attempt, mcpconnectionattempts.StepInboundConsent, mcpconnectionattempts.ResultComplete, subject, fromRequest)
	}
}

// recordConsentProblem folds reloads of an expired-catalog page into one row per attempt; a cache failure records it.
func (s *Service) recordConsentProblem(ctx context.Context, logger *slog.Logger, attempt mcpconnectionattempts.Attempt, problem mcpconnectionattempts.Happened, opts ...mcpconnectionattempts.Option) {
	if problem != mcpconnectionattempts.CodeConnectionCatalogExpired || s.userSessionRefreshReplayCoordination == nil || attempt.IsZero() {
		s.connections.Step(ctx, attempt, mcpconnectionattempts.StepInboundConsent, problem, opts...)
		return
	}
	key := "connectionAttemptCatalogExpired:" + attempt.ID().String()
	cacheCtx, cancel := context.WithTimeout(ctx, memberStatusTimeout)
	won, err := s.userSessionRefreshReplayCoordination.Add(cacheCtx, key, connectionAttemptEndTTL)
	cancel()
	switch {
	case err != nil:
		logger.WarnContext(ctx, "claim expired catalog row", attr.SlogError(err))
		s.connections.Step(ctx, attempt, mcpconnectionattempts.StepInboundConsent, problem, opts...)
		return
	case !won:
		return
	}
	if s.connections.Step(ctx, attempt, mcpconnectionattempts.StepInboundConsent, problem, opts...) {
		return
	}
	// Not accepted, so the next render offers it again.
	cacheCtx, cancel = context.WithTimeout(ctx, memberStatusTimeout)
	defer cancel()
	if err := s.userSessionRefreshReplayCoordination.Delete(cacheCtx, key); err != nil {
		logger.WarnContext(ctx, "forget expired catalog row", attr.SlogError(err))
	}
}

// memberStatus is one gateway member's discovery row; status is its result and reason.
type memberStatus struct {
	id     string
	status string
	what   mcpconnectionattempts.Happened
	opts   []mcpconnectionattempts.Option
}

func gatewayMemberStatus(gateway *gatewayConsentView, server gatewayServer) (memberStatus, bool) {
	serverID, err := uuid.Parse(server.ServerID)
	if err != nil {
		return memberStatus{id: "", status: "", what: nil, opts: nil}, false
	}
	var authClient *authClientResolution
	for i := range gateway.members {
		if gateway.members[i].serverID == serverID {
			authClient = gateway.members[i].authClient
			break
		}
	}
	what, detail := gatewayServerHappened(server.Status, authClient)
	opts := []mcpconnectionattempts.Option{mcpconnectionattempts.Member(serverID)}
	switch {
	case server.cause != (mcpconnectionattempts.Code{}):
		// The listing's failure names the code and host together.
		what = server.cause
		opts = append(opts, mcpconnectionattempts.Provider(server.upstreamHost))
	case detail == string(server.Status) && server.Status != gatewayServerConnected:
		// Unless a gap in its sign-in choice explains it, the card that set the status says why.
		for _, card := range gateway.cards {
			// An address that stopped the server comes with the card that has it.
			if slices.Contains(server.cardIDs, card.ClientID) && cardStatus(card) == server.Status && (server.address == guardian.AddressFine || card.SignInAddress) {
				what, detail = cardHappened(card)
				opts = append(opts, cardProvider(card, what)...)
				break
			}
		}
	}
	if code, ok := mcpconnectionattempts.AddressCode(server.address); ok && server.Status == gatewayServerUnavailable {
		what = code
	}
	opts = append(opts, mcpconnectionattempts.Detail(detail))
	status := fmt.Sprint(what) + "|" + detail
	if authClient != nil {
		opts = append(opts, mcpconnectionattempts.AuthClient(authClient.clientID))
		status += "|" + authClient.clientID.String()
	}
	return memberStatus{id: serverID.String(), status: status, what: what, opts: opts}, true
}

// memberStatusCache is the cache side of changedMemberStatuses.
type memberStatusCache interface {
	Mutate(ctx context.Context, key string, value any, ttl time.Duration, fn func(exists bool) error) error
}

// recordedMember is a slice element, not a map entry, so a retried read can't keep stale keys.
type recordedMember struct {
	ID     string `json:"id"`
	Status string `json:"status"`
}

var errMemberStatusesUnchanged = errors.New("member statuses unchanged")

func memberStatusesKey(attempt mcpconnectionattempts.Attempt) string {
	return "connectionAttemptMembers:" + attempt.ID().String()
}

// recordMemberStatuses writes members whose status changed this attempt. keepOnCacheFailure writes every status when that can't be read.
func (s *Service) recordMemberStatuses(ctx context.Context, logger *slog.Logger, attempt mcpconnectionattempts.Attempt, statuses []memberStatus, keepOnCacheFailure bool, opts ...mcpconnectionattempts.Option) {
	var dropped []memberStatus
	for _, status := range s.changedMemberStatuses(ctx, logger, attempt, statuses, keepOnCacheFailure) {
		if !s.connections.Step(ctx, attempt, mcpconnectionattempts.StepDiscoveryMember, status.what, slices.Concat(status.opts, opts)...) {
			dropped = append(dropped, status)
		}
	}
	s.forgetMemberStatuses(ctx, logger, attempt, dropped)
}

// forgetMemberStatuses clears rows the recorder did not accept, so the next render records them again.
// Rows accepted but lost later in the writer are not retried.
func (s *Service) forgetMemberStatuses(ctx context.Context, logger *slog.Logger, attempt mcpconnectionattempts.Attempt, dropped []memberStatus) {
	store, ok := s.userSessionRefreshReplayCoordination.(memberStatusCache)
	if !ok || len(dropped) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, memberStatusTimeout)
	defer cancel()
	var recorded []recordedMember
	err := store.Mutate(ctx, memberStatusesKey(attempt), &recorded, connectionAttemptEndTTL, func(bool) error {
		kept := recorded[:0]
		for _, member := range recorded {
			if !slices.ContainsFunc(dropped, func(status memberStatus) bool { return status.id == member.ID && status.status == member.Status }) {
				kept = append(kept, member)
			}
		}
		recorded = kept
		return nil
	})
	if err != nil {
		logger.WarnContext(ctx, "forget dropped gateway member statuses", attr.SlogError(err))
	}
}

// changedMemberStatuses keeps members whose status changed this attempt; a cache failure keeps all, or none without keepOnCacheFailure.
func (s *Service) changedMemberStatuses(ctx context.Context, logger *slog.Logger, attempt mcpconnectionattempts.Attempt, statuses []memberStatus, keepOnCacheFailure bool) []memberStatus {
	store, ok := s.userSessionRefreshReplayCoordination.(memberStatusCache)
	if !ok || attempt.IsZero() || len(statuses) == 0 {
		return statuses
	}
	ctx, cancel := context.WithTimeout(ctx, memberStatusTimeout)
	defer cancel()
	var changed []memberStatus
	var recorded []recordedMember
	err := store.Mutate(ctx, memberStatusesKey(attempt), &recorded, connectionAttemptEndTTL, func(bool) error {
		last := make(map[string]int, len(recorded))
		for i, member := range recorded {
			last[member.ID] = i
		}
		changed = changed[:0]
		for _, status := range statuses {
			i, seen := last[status.id]
			switch {
			case !seen:
				last[status.id] = len(recorded)
				recorded = append(recorded, recordedMember{ID: status.id, Status: status.status})
			case recorded[i].Status != status.status:
				recorded[i].Status = status.status
			default:
				continue
			}
			changed = append(changed, status)
		}
		if len(changed) == 0 {
			return errMemberStatusesUnchanged
		}
		return nil
	})
	switch {
	case errors.Is(err, errMemberStatusesUnchanged):
		return nil
	case err != nil:
		logger.WarnContext(ctx, "read recorded gateway member statuses", attr.SlogError(err))
		if !keepOnCacheFailure {
			return nil
		}
		return statuses
	}
	return changed
}

func refusedConsentKey(attempt mcpconnectionattempts.Attempt, clientID, signInID uuid.UUID, code mcpconnectionattempts.Code, cause string) string {
	key := "connectionAttemptIneligible:" + attempt.ID().String() + ":" + clientID.String()
	if signInID != uuid.Nil {
		key += ":" + signInID.String()
	}
	key += ":" + code.String()
	if cause != "" {
		key += ":" + cause
	}
	return key
}

// chainingRefusalCode is the row for a company sign-in the consent check refused, naming who fixes it.
// The exchange and the check of what it issued are the company sign-in service's answer, as the page says.
func chainingRefusalCode(outcome identitychaining.Outcome) (mcpconnectionattempts.Code, bool) {
	companySignIn := outcome.Stage == identitychaining.StageExchange || outcome.Stage == identitychaining.StageValidation
	switch outcome.Reason {
	case identitychaining.ReasonIneligibleIdentity:
		return mcpconnectionattempts.CodeIneligibleIdentity, true
	case identitychaining.ReasonUnmanagedAccount:
		return mcpconnectionattempts.CodeUnmanagedAccount, true
	case identitychaining.ReasonReauthenticationRequired:
		return chainingReauthenticationHappened(outcome.Cause), true
	case identitychaining.ReasonConfigurationRequired:
		if outcome.Retained {
			// A saved sign-in paused for automatic retries after the renewal was refused.
			return mcpconnectionattempts.CodeRenewalMisconfigured, true
		}
		return mcpconnectionattempts.CodeConfigurationRequired, true
	case identitychaining.ReasonInvalidGrant, identitychaining.ReasonAccessDenied, identitychaining.ReasonScopePolicyDenied,
		identitychaining.ReasonInvalidClient, identitychaining.ReasonInvalidTarget, identitychaining.ReasonInsufficientScope:
		if !companySignIn {
			// The service refused what the exchange gave it.
			return mcpconnectionattempts.CodeEMAProviderRejected, true
		}
		switch outcome.Reason {
		case identitychaining.ReasonInvalidGrant:
			// The company sign-in service turned down the saved sign-in, which a new one may repair.
			return mcpconnectionattempts.CodeReauthenticationRequired, true
		case identitychaining.ReasonAccessDenied:
			return mcpconnectionattempts.CodeAccessDenied, true
		case identitychaining.ReasonScopePolicyDenied:
			return mcpconnectionattempts.CodeScopePolicyDenied, true
		case identitychaining.ReasonInvalidTarget:
			return mcpconnectionattempts.CodeInvalidTarget, true
		case identitychaining.ReasonInsufficientScope:
			return mcpconnectionattempts.CodeInsufficientScope, true
		default:
			return mcpconnectionattempts.CodeConfigurationRequired, true
		}
	default:
		return mcpconnectionattempts.Code{}, false
	}
}

// chainingReauthenticationHappened is the row for a company sign-in Speakeasy asked to repeat. Where the
// recorded sign-in check names a cause a new sign-in cannot clear, the row names who can.
func chainingReauthenticationHappened(cause string) mcpconnectionattempts.Code {
	switch signins.Reason(cause) {
	case signins.ReasonNotMember:
		return mcpconnectionattempts.CodeNotOrgMember
	case signins.ReasonDeprovisioned:
		return mcpconnectionattempts.CodeSubjectNotProvisioned
	case signins.ReasonOrganizationDisabled:
		return mcpconnectionattempts.CodeOrganizationNotServed
	case signins.ReasonUnmanagedAccount:
		return mcpconnectionattempts.CodeUnmanagedAccount
	case signins.ReasonMethodNotEligible, signins.ReasonMethodNotAllowed, signins.ReasonTenantNotAllowed, signins.ReasonEmailDomain,
		signins.ReasonEmailNotVerified, signins.ReasonAccountDomainNotVerified, signins.ReasonAccountEvidenceUnavailable:
		return mcpconnectionattempts.CodeIneligibleIdentity
	case signins.ReasonEligible, signins.ReasonSessionNotFound, signins.ReasonSessionExpired, signins.ReasonNotLinked, signins.ReasonNotUserSubject,
		signins.ReasonSignInRevoked, signins.ReasonExpired, signins.ReasonEmailChanged, signins.ReasonAuthTimeUnknown:
	}
	return mcpconnectionattempts.CodeReauthenticationRequired
}

// reconnectableCause prefers a cause a new sign-in clears, so a provider the person can reconnect to is not hidden by one only an admin can fix.
func reconnectableCause(causes []string, fallback string) string {
	for _, c := range causes {
		if chainingReauthenticationHappened(c) == mcpconnectionattempts.CodeReauthenticationRequired {
			return c
		}
	}
	return fallback
}

// chainingRefusalCause is the refusal's own reason, or the check that asked for a new sign-in.
func chainingRefusalCause(outcome identitychaining.Outcome) string {
	return cmp.Or(outcome.Cause, string(outcome.Reason))
}

// chainingRefusalSite keeps the resource issuer as context but not as the failure's site, unless the service refused.
func chainingRefusalSite(code mcpconnectionattempts.Code) []mcpconnectionattempts.Option {
	if code == mcpconnectionattempts.CodeEMAProviderRejected {
		return nil
	}
	return []mcpconnectionattempts.Option{mcpconnectionattempts.FailedElsewhere()}
}

// recordRefusedConsent writes one row per attempt, client, sign-in and code, however often the page reloads; a cache failure writes it anyway.
func (s *Service) recordRefusedConsent(ctx context.Context, logger *slog.Logger, attempt mcpconnectionattempts.Attempt, clientID, signInID uuid.UUID, code mcpconnectionattempts.Code, cause string, opts ...mcpconnectionattempts.Option) {
	if attempt.IsZero() {
		return
	}
	key := refusedConsentKey(attempt, clientID, signInID, code, cause)
	opts = append(opts, mcpconnectionattempts.Cause(cause))
	marked := false
	if s.userSessionRefreshReplayCoordination != nil {
		cacheCtx, cancel := context.WithTimeout(ctx, memberStatusTimeout)
		won, err := s.userSessionRefreshReplayCoordination.Add(cacheCtx, key, connectionAttemptEndTTL)
		cancel()
		switch {
		case err != nil:
			logger.WarnContext(ctx, "claim ineligible consent row", attr.SlogError(err))
		case !won:
			return
		default:
			marked = true
		}
	}
	if s.connections.Step(ctx, attempt, mcpconnectionattempts.StepInboundConsent, code, opts...) || !marked {
		return
	}
	// Not accepted, so the next render offers it again.
	cacheCtx, cancel := context.WithTimeout(ctx, memberStatusTimeout)
	defer cancel()
	if err := s.userSessionRefreshReplayCoordination.Delete(cacheCtx, key); err != nil {
		logger.WarnContext(ctx, "forget ineligible consent row", attr.SlogError(err))
	}
}

// memberSetupChangedDetail marks a member whose saved choice no longer fits the sign-in setup an admin changed.
const memberSetupChangedDetail = "setup_changed"

// staleChoiceHappened is the code for whoever the stale choice's message tells to act first.
// An unchecked remedy is our failed lookup, not the person's or an admin's.
func staleChoiceHappened(remedy staleChoiceRemedy) mcpconnectionattempts.Code {
	switch remedy {
	case staleChoiceReconnect, staleChoiceReconnectThenAdmin:
		return mcpconnectionattempts.CodeNeedsSignIn
	case staleChoiceAskAdmin:
		return mcpconnectionattempts.CodeApprovalNeedsAdmin
	case staleChoiceUnchecked:
	}
	return mcpconnectionattempts.CodeInternalError
}

// gatewayServerHappened maps a server's consent status, and any gap in its
// connection choice, to what it records. The detail is the status or the gap.
// A member not connected yet with no client named has no choice to be stale.
func gatewayServerHappened(status gatewayServerStatus, authClient *authClientResolution) (mcpconnectionattempts.Happened, string) {
	detail := string(status)
	firstConnect := status == gatewayServerNotConnected && authClient != nil && authClient.outcome == authClientGap && authClient.clientID == uuid.Nil
	if authClient != nil && !firstConnect && (authClient.outcome == authClientGap || authClient.outcome == authClientNoAccess) {
		detail = authClient.reason
	}
	switch status {
	case gatewayServerConnected, gatewayServerChained, gatewayServerNoSignIn:
		return mcpconnectionattempts.ResultAllowed, detail
	case gatewayServerChainPending:
		return mcpconnectionattempts.ResultAccepted, detail
	case gatewayServerReconnect, gatewayServerNotConnected:
		return mcpconnectionattempts.CodeNeedsSignIn, detail
	case gatewayServerNotSetUp:
		return mcpconnectionattempts.CodeUpstreamSignInNotSetUp, detail
	case gatewayServerNoAccess:
		return mcpconnectionattempts.CodeNoServerAccess, detail
	case gatewayServerUnavailable:
		return mcpconnectionattempts.CodeMemberToolsMissing, detail
	}
	return mcpconnectionattempts.CodeMemberToolsMissing, detail
}

// cardMemberStatus is a direct page card's row, keyed by its service connection.
func cardMemberStatus(card remoteSessionCard) (memberStatus, bool) {
	clientID, err := uuid.Parse(card.ClientID)
	if err != nil {
		return memberStatus{id: "", status: "", what: nil, opts: nil}, false
	}
	what, detail := cardHappened(card)
	opts := append([]mcpconnectionattempts.Option{
		mcpconnectionattempts.Detail(detail),
		mcpconnectionattempts.RemoteSessionClient(clientID),
	}, cardProvider(card, what)...)
	// A company sign-in serves a chained card, not the stored personal grant.
	if !card.Chained {
		opts = append(opts, mcpconnectionattempts.RemoteSession(card.remoteSessionID))
	}
	return memberStatus{id: card.ClientID, status: fmt.Sprint(what) + "|" + detail, what: what, opts: opts}, true
}

// cardProvider names the card's issuer, and marks it as not where the failure was unless the issuer's own answer is what the card shows.
func cardProvider(card remoteSessionCard, what mcpconnectionattempts.Happened) []mcpconnectionattempts.Option {
	opts := []mcpconnectionattempts.Option{mcpconnectionattempts.Provider(card.issuerURL)}
	code, failed := what.(mcpconnectionattempts.Code)
	if !failed {
		return opts
	}
	switch code {
	case mcpconnectionattempts.CodeRemoteSessionUnavailable, mcpconnectionattempts.CodeProviderOAuthInvalidClient, mcpconnectionattempts.CodeRefreshInvalidClient,
		mcpconnectionattempts.CodeAddressNotAllowed, mcpconnectionattempts.CodeAddressNotFound:
		return opts
	case mcpconnectionattempts.CodeProviderRejected:
		// An inactive verdict is the issuer's own introspection answer.
		if card.Inactive {
			return opts
		}
	}
	return append(opts, mcpconnectionattempts.FailedElsewhere())
}

// credentialListingCause is what a listing that found no usable credential records, and the upstream it names.
func (g *metaGateContext) credentialListingCause(member metaMember, lost error) (mcpconnectionattempts.Code, string) {
	failure, ok := errors.AsType[memberConnectionError](lost)
	if !ok || failure.code == (mcpconnectionattempts.Code{}) {
		return mcpconnectionattempts.Code{}, ""
	}
	if failure.code == mcpconnectionattempts.CodeInvalidRemoteSession {
		return g.memberNoCredentialHappened(member), memberUpstreamHost(lost)
	}
	return failure.code, memberUpstreamHost(lost)
}

// cardHappened is what a card's status records, and the stored fact behind it.
func cardHappened(card remoteSessionCard) (mcpconnectionattempts.Happened, string) {
	switch {
	case card.SignInAddress:
		if code, ok := mcpconnectionattempts.AddressCode(card.signInAddressFailure); ok {
			return code, "sign_in_address"
		}
		return mcpconnectionattempts.CodeInternalError, "sign_in_address"
	case card.Unavailable && card.outageUnknown:
		return mcpconnectionattempts.CodeInternalError, "outage_unknown"
	case card.UnavailableTunnel:
		return mcpconnectionattempts.CodeTunnelUnavailable, "tunnel_outage"
	case card.Unavailable:
		return mcpconnectionattempts.CodeRemoteSessionUnavailable, "provider_outage"
	// A company sign-in serves the card in place of its expired personal grant, as the page shows.
	case card.Chained && card.ChainCheck == chainCheckConnected:
		return mcpconnectionattempts.ResultAllowed, "chained"
	case card.Chained && card.ChainCheck == chainCheckRejected:
		return mcpconnectionattempts.CodeNeedsSignIn, "chain_rejected"
	case card.Chained:
		return mcpconnectionattempts.ResultAccepted, "chain_pending"
	case card.Expired:
		cause := string(card.expiredBecause)
		switch card.expiredBecause {
		case remotesessions.ExpirySignInUnreadable:
			return mcpconnectionattempts.CodeStoredSignInUnreadable, cause
		case remotesessions.ExpiryRegistrationRejected:
			if card.canReregister {
				return mcpconnectionattempts.CodeRefreshInvalidClient, cause
			}
			return mcpconnectionattempts.CodeProviderOAuthInvalidClient, cause
		case remotesessions.ExpiryNone, remotesessions.ExpiryAuthorizationEnded, remotesessions.ExpiryMaximumDuration,
			remotesessions.ExpiryInactivityLimit, remotesessions.ExpiryRefreshExpired, remotesessions.ExpiryNoRefreshToken:
		}
		return mcpconnectionattempts.CodeNeedsSignIn, cause
	case card.Unroutable:
		return mcpconnectionattempts.CodeNeedsSignIn, "different_address"
	// The stored verdict is recorded with the code its check recorded.
	case card.Rejected:
		return mcpconnectionattempts.CodeRejectedByMember, "validation_rejected"
	case card.Inactive:
		return mcpconnectionattempts.CodeProviderRejected, "validation_inactive"
	case card.IdentityReconnect:
		return mcpconnectionattempts.CodeNeedsSignIn, "identity_scope_missing"
	case card.AttachmentReconnect:
		return mcpconnectionattempts.CodeNeedsSignIn, "attachment_reconnect"
	case card.Connected:
		return mcpconnectionattempts.ResultAllowed, "connected"
	}
	return mcpconnectionattempts.CodeNeedsSignIn, "not_connected"
}

// firstPartyConnected reports a first-party page with nothing left to connect.
// It has no /token to end on, so this is its Connected ending.
func firstPartyConnected(gateway *gatewayConsentView, cards []remoteSessionCard) bool {
	switch {
	case gateway == nil:
		return firstPartyCardsDone(cards)
	case gateway.FocusUnavailable:
		return false
	case gateway.Focus != nil:
		if len(cards) == 0 {
			return gateway.Focus.Ready()
		}
		return firstPartyCardsDone(cards)
	}
	visible := gateway.VisibleServers()
	for _, server := range visible {
		if !server.Ready() {
			return false
		}
	}
	return len(visible) > 0
}

func firstPartyCardsDone(cards []remoteSessionCard) bool {
	for _, c := range cards {
		chained := c.Chained && c.ChainCheck == chainCheckConnected
		if !chained && (!c.Connected || c.needsAction()) {
			return false
		}
	}
	return true
}

// endChainedFirstParty ends a first-party attempt once a chained check leaves nothing to do. It never touches the response.
func (s *Service) endChainedFirstParty(ctx context.Context, logger *slog.Logger, fromRequest mcpconnectionattempts.Option, endpoint *ResolvedMcpEndpoint, challengeState AuthnChallengeState, checked uuid.UUID) {
	if challengeState.connectionAttempt(s.aiCatalog.SnapshotFor(ctx), endpoint).IsZero() {
		return
	}
	s.runAttemptEnding(ctx, logger, func(ctx context.Context) {
		s.endChainedFirstPartyInBackground(ctx, logger, fromRequest, endpoint, challengeState, checked)
	})
}

func (s *Service) endChainedFirstPartyInBackground(ctx context.Context, logger *slog.Logger, fromRequest mcpconnectionattempts.Option, endpoint *ResolvedMcpEndpoint, challengeState AuthnChallengeState, checked uuid.UUID) {
	if challengeState.CodeReconnect.undecidedOrCanceled() {
		return
	}
	cards, err := s.buildRemoteSessionCards(ctx, endpoint, challengeState, false, nil)
	if err != nil {
		logger.WarnContext(ctx, "read cards to end connection attempt", attr.SlogError(err))
		return
	}
	for i := range cards {
		if cards[i].ClientID == checked.String() {
			cards[i].ChainCheck = chainCheckConnected
		}
	}
	var gateway *gatewayConsentView
	if endpoint.MetaMcpServerID.Valid {
		gateway, cards, err = s.gatewayConsent(ctx, endpoint, challengeState, cards, challengeState.FocusServer, nil, challengeState.FocusServer)
		if err != nil {
			logger.WarnContext(ctx, "read gateway to end connection attempt", attr.SlogError(err))
			return
		}
	}
	if firstPartyConnected(gateway, cards) {
		s.claimAttemptEnding(ctx, logger, challengeState.connectionAttempt(s.aiCatalog.SnapshotFor(ctx), endpoint), mcpconnectionattempts.StepInboundConsent, mcpconnectionattempts.ResultComplete, fromRequest, mcpconnectionattempts.Subject(challengeState.Subject))
	}
}

// attemptEndMarker's writers must share one store, which NewService gives them through cacheImpl.
func attemptEndMarker(attempt mcpconnectionattempts.Attempt) string {
	return "connectionAttemptEnded:" + attempt.ID().String()
}

// consumeChallenge spends a sign-in state and reserves its attempt's ending in one
// Redis call, so a provider callback can't read the gap as an expired sign-in.
func (s *Service) consumeChallenge(ctx context.Context, stateID string, attempt mcpconnectionattempts.Attempt) (AuthnChallengeState, error) {
	if attempt.IsZero() {
		return s.authnChallengeCache.GetAndDelete(ctx, "authnChallenge:"+stateID) //nolint:wrapcheck // the typed cache names the key
	}
	return s.authnChallengeCache.GetAndDeleteMarking(ctx, "authnChallenge:"+stateID, attemptEndMarker(attempt), connectionAttemptEndTTL) //nolint:wrapcheck // the typed cache names the key
}

// attemptEndings runs once-only endings off the request path, so a slow Redis can't slow a sign-in.
type attemptEndings struct {
	slots chan struct{}
	wg    sync.WaitGroup
}

func newAttemptEndings() *attemptEndings {
	return &attemptEndings{slots: make(chan struct{}, maxPendingAttemptEndings), wg: sync.WaitGroup{}}
}

// drain waits for endings in flight, or ctx.
func (a *attemptEndings) drain(ctx context.Context) error {
	if a == nil {
		return nil
	}
	drained := make(chan struct{})
	go func() {
		a.wg.Wait()
		close(drained)
	}()
	select {
	case <-drained:
		return nil
	case <-ctx.Done():
		return ctx.Err() //nolint:wrapcheck // the caller names the drain
	}
}

// endAttemptOnce ends an attempt from a path that can repeat, off the request path. A failure
// someone will read a reference for waits up to attemptEndingReferenceWait for the ending to be accepted.
// If the marker can't be read or too many are waiting, the attempt stays open rather than ending twice.
func (s *Service) endAttemptOnce(ctx context.Context, logger *slog.Logger, attempt mcpconnectionattempts.Attempt, step mcpconnectionattempts.Step, what mcpconnectionattempts.Happened, opts ...mcpconnectionattempts.Option) {
	if attempt.IsZero() {
		return
	}
	wanted := contextvalues.ConnectionReferenceWanted(ctx) && mcpconnectionattempts.FailureWorthAReference(what)
	claimed := make(chan struct{})
	reference := ""
	if !s.runAttemptEnding(ctx, logger, func(ctx context.Context) {
		defer close(claimed)
		// Its own slot, so an ending accepted after the wait can't label a later error.
		ctx = contextvalues.WithConnectionReferenceSlot(ctx)
		s.claimAttemptEnding(ctx, logger, attempt, step, what, opts...)
		reference = contextvalues.ConnectionReference(ctx)
	}) {
		if wanted {
			contextvalues.SetConnectionReference(ctx, "")
		}
		return
	}
	if !wanted {
		return
	}
	// The accepted row's id, or none past the wait.
	select {
	case <-claimed:
		contextvalues.SetConnectionReference(ctx, reference)
	case <-time.After(attemptEndingReferenceWait):
		contextvalues.SetConnectionReference(ctx, "")
	case <-ctx.Done():
		contextvalues.SetConnectionReference(ctx, "")
	}
}

// runAttemptEnding bounds all ending work, including readiness reads, off the response path.
// It reports whether the work was taken on.
func (s *Service) runAttemptEnding(ctx context.Context, logger *slog.Logger, work func(context.Context)) bool {
	if s.connections == nil || s.userSessionRefreshReplayCoordination == nil || s.attemptEndings == nil {
		return false
	}
	select {
	case s.attemptEndings.slots <- struct{}{}:
	default:
		logger.WarnContext(ctx, "too many connection attempt endings waiting; leaving this one open")
		return false
	}
	claimCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), attemptEndingTimeout)
	s.attemptEndings.wg.Go(func() {
		defer cancel()
		defer func() { <-s.attemptEndings.slots }()
		work(claimCtx)
	})
	return true
}

func (s *Service) claimAttemptEnding(ctx context.Context, logger *slog.Logger, attempt mcpconnectionattempts.Attempt, step mcpconnectionattempts.Step, what mcpconnectionattempts.Happened, opts ...mcpconnectionattempts.Option) {
	won, err := s.userSessionRefreshReplayCoordination.Add(ctx, attemptEndMarker(attempt), connectionAttemptEndTTL)
	if err != nil {
		logger.WarnContext(ctx, "claim connection attempt ending", attr.SlogError(err))
		return
	}
	if won {
		s.connections.End(ctx, attempt, step, what, opts...)
	}
}

// recordRemoteLoginRefusal records a provider callback refused before its login
// state is spent. A missing parent ends the attempt. The browser preflight also
// ends an expired reconnect lifetime, even if the same request has a browser or
// session mismatch: no browser can complete that expired connection anymore.
func (s *Service) recordRemoteLoginRefusal(r *http.Request, remote remotesessions.RemoteLoginState, err error) {
	ctx := r.Context()
	opts := append(remote.ConnectionOptions(), mcpconnectionattempts.FromRequest(r))
	if errors.Is(err, redisCache.ErrCacheMiss) || errors.Is(err, errRecoveryLoginExpired) {
		s.endAttemptOnce(ctx, s.logger, remote.Attempt, mcpconnectionattempts.StepProviderSignIn, mcpconnectionattempts.CodeExpired, append(opts, refusalElsewhere(mcpconnectionattempts.CodeExpired))...)
		return
	}
	code := remoteLoginRefusalHappened(err)
	s.connections.Step(ctx, remote.Attempt, mcpconnectionattempts.StepProviderSignIn, code, append(opts, refusalElsewhere(code))...)
}

// refusalElsewhere says a callback refusal was Speakeasy's checks, not the provider's. Only our own
// fault is stored as Speakeasy's; the others keep the source their code gives.
func refusalElsewhere(code mcpconnectionattempts.Code) mcpconnectionattempts.Option {
	if code == mcpconnectionattempts.CodeInternalError {
		return mcpconnectionattempts.FailedAt(mcpconnectionattempts.ElsewhereSpeakeasy)
	}
	return mcpconnectionattempts.FailedElsewhere()
}

func remoteLoginRefusalHappened(err error) mcpconnectionattempts.Code {
	switch {
	case errors.Is(err, errRecoveryNoAccess):
		return mcpconnectionattempts.CodeNoServerAccess
	case errors.Is(err, errRecoveryUnavailable), errors.Is(err, errToolsetEndpointMismatch):
		return mcpconnectionattempts.CodeConnectionChanged
	case errors.Is(err, errRecoveryWrongLogin), errors.Is(err, errRecoveryNoBrowserBinding), errors.Is(err, errRecoveryOtherBrowser), errors.Is(err, errRecoveryBrowserUnconfirmed), errors.Is(err, errRecoveryOtherUser), errors.Is(err, errRecoveryNotSignedIn):
		return mcpconnectionattempts.CodeSessionChanged
	}
	if failure, ok := errors.AsType[*oops.ShareableError](err); ok {
		switch failure.Code {
		case oops.CodeUnauthorized:
			return mcpconnectionattempts.CodeSessionChanged
		case oops.CodeForbidden:
			return mcpconnectionattempts.CodeNoServerAccess
		default:
			return mcpconnectionattempts.CodeInternalError
		}
	}
	return mcpconnectionattempts.CodeInternalError
}

// recordTokenClientRefusal records /token refusing the client of an authorization
// code or ID-JAG. A client that never resolved is no proof of a real flow: a metric, never a row.
func (s *Service) recordTokenClientRefusal(r *http.Request, endpoint *ResolvedMcpEndpoint, grantType, clientID, reason string) {
	if grantType != oauthwire.GrantTypeAuthorizationCode && grantType != oauthwire.GrantTypeJWTBearer {
		return
	}
	what, recorded := tokenClientRefusalHappened(reason)
	if !recorded || clientID == "" {
		s.metrics.RecordConnectionRefusalWithoutRow(r.Context(), "token_"+reason)
		return
	}
	app := mcpconnectionattempts.AppUnverified
	switch what {
	case mcpconnectionattempts.CodeCIMDMetadataInvalid, mcpconnectionattempts.CodeCIMDAdmissionDenied:
		app = mcpconnectionattempts.AppOf(s.aiCatalog.SnapshotFor(r.Context()), clientID, mcpconnectionattempts.ClientIDNotAdmitted)
	case mcpconnectionattempts.CodeAIToolBlocked:
		app = mcpconnectionattempts.AppOf(s.aiCatalog.SnapshotFor(r.Context()), clientID, mcpconnectionattempts.ClientIDAdmitted)
	}
	s.connections.Once(r.Context(), connectionScope(endpoint, app), mcpconnectionattempts.StepInboundToken, what, mcpconnectionattempts.FromRequest(r), mcpconnectionattempts.Grant(grantType), mcpconnectionattempts.Detail(reason))
}

func tokenClientRefusalHappened(reason string) (mcpconnectionattempts.Code, bool) {
	switch reason {
	case "missing_client_id", "unknown_client_id", clientIDNamesEndpointReason:
		return mcpconnectionattempts.Code{}, false
	case "cimd_metadata_invalid":
		return mcpconnectionattempts.CodeCIMDMetadataInvalid, true
	case cimdFirstFetchLimitedReason:
		return mcpconnectionattempts.CodeTransientFailure, true
	case "cimd_admission_denied", "cimd_admission_disabled":
		return mcpconnectionattempts.CodeCIMDAdmissionDenied, true
	case "ai_tool_blocked":
		return mcpconnectionattempts.CodeAIToolBlocked, true
	case "assertion_verifier_unavailable", string(privatekeyjwt.ReasonVerifierMisconfigured):
		return mcpconnectionattempts.CodeAssertionVerifierMisconfigured, true
	case string(privatekeyjwt.ReasonReplayStoreUnavailable):
		return mcpconnectionattempts.CodeAssertionCheckUnavailable, true
	case "client_method_unreadable":
		return mcpconnectionattempts.CodeInternalError, true
	}
	if strings.HasPrefix(reason, "assertion_") && reason != "assertion_client_presented_secret" {
		return mcpconnectionattempts.CodeAssertionInvalid, true
	}
	return mcpconnectionattempts.CodeClientAuthFailed, true
}

// recordTokenClientFailure records /token unable to check an authorization code's or ID-JAG's client.
func (s *Service) recordTokenClientFailure(r *http.Request, endpoint *ResolvedMcpEndpoint, grantType, clientID string, reason mcpmetrics.IDJAGRejectionReason) {
	// A caller disconnect is not evidence that the check failed.
	if errors.Is(r.Context().Err(), context.Canceled) || (grantType != oauthwire.GrantTypeAuthorizationCode && grantType != oauthwire.GrantTypeJWTBearer) {
		return
	}
	what, check := mcpconnectionattempts.CodeAIToolCheckUnavailable, mcpconnectionattempts.ClientIDAdmitted
	if reason == mcpmetrics.IDJAGRejectionClientMetadataUnavailable {
		what, check = mcpconnectionattempts.CodeCIMDFetchFailed, mcpconnectionattempts.ClientIDNotAdmitted
	}
	s.connections.Once(r.Context(), connectionScope(endpoint, mcpconnectionattempts.AppOf(s.aiCatalog.SnapshotFor(r.Context()), clientID, check)), mcpconnectionattempts.StepInboundToken, what, mcpconnectionattempts.FromRequest(r), mcpconnectionattempts.Grant(grantType))
}

// recordRemoteSessionVerdict records the check of a provider sign-in on its
// attempt. The person can reconnect, so it never ends it. A keepalive has no attempt.
func (s *Service) recordRemoteSessionVerdict(
	ctx context.Context,
	fromRequest mcpconnectionattempts.Option,
	endpoint *ResolvedMcpEndpoint,
	challengeState AuthnChallengeState,
	client remotesessions.Client,
	target validationTarget,
	remoteSessionID uuid.UUID,
	verdict remotesessions.ValidationOutcome,
	failure probeFailure,
	trigger remotesessionmetrics.ValidationTrigger,
) {
	if verdict == remotesessions.ValidationOutcomeUnknown && errors.Is(ctx.Err(), context.Canceled) {
		return
	}
	what := verdictHappened(verdict, target.tunnelID.Valid, failure)
	if verdict == remotesessions.ValidationOutcomeUnknown && target.setupFailed {
		what = mcpconnectionattempts.CodeMemberToolsMissing
	}
	opts := []mcpconnectionattempts.Option{mcpconnectionattempts.Member(target.memberID), mcpconnectionattempts.RemoteSession(remoteSessionID)}
	// Only an inactive verdict came from the issuer.
	if verdict != remotesessions.ValidationOutcomeInactive {
		opts = append(opts, mcpconnectionattempts.FailedElsewhere(), mcpconnectionattempts.FailedAt(rejectionAt(verdict, target.tunnelID.Valid, failure)))
	}
	// A refusal keeps its trigger and names how the server answered, as trigger:answer.
	if verdict == remotesessions.ValidationOutcomeRejectedByMember && failure.rejection != "" {
		opts = append(opts, mcpconnectionattempts.Cause(string(trigger)+":"+failure.rejection))
	}
	s.recordRemoteSessionCheck(ctx, fromRequest, endpoint, challengeState, client, trigger, what, opts...)
}

// recordRemoteSessionCheck writes one check's row on the challenge's attempt; a keepalive writes none.
func (s *Service) recordRemoteSessionCheck(
	ctx context.Context,
	fromRequest mcpconnectionattempts.Option,
	endpoint *ResolvedMcpEndpoint,
	challengeState AuthnChallengeState,
	client remotesessions.Client,
	trigger remotesessionmetrics.ValidationTrigger,
	what mcpconnectionattempts.Happened,
	opts ...mcpconnectionattempts.Option,
) {
	if trigger == remotesessionmetrics.ValidationTriggerKeepalive {
		return
	}
	opts = append([]mcpconnectionattempts.Option{
		fromRequest,
		mcpconnectionattempts.Detail(string(trigger)),
		mcpconnectionattempts.Provider(client.IssuerURL),
		mcpconnectionattempts.RemoteSessionClient(client.ID),
		mcpconnectionattempts.RemoteSessionIssuer(client.RemoteSessionIssuerID),
		mcpconnectionattempts.Subject(challengeState.Subject),
	}, opts...)
	s.connections.Step(ctx, challengeState.connectionAttempt(s.aiCatalog.SnapshotFor(ctx), endpoint), mcpconnectionattempts.StepProviderSignIn, what, opts...)
}

func verdictHappened(verdict remotesessions.ValidationOutcome, tunneled bool, failure probeFailure) mcpconnectionattempts.Happened {
	switch verdict {
	case remotesessions.ValidationOutcomeValid:
		return mcpconnectionattempts.ResultAllowed
	case remotesessions.ValidationOutcomeRejectedByMember:
		return mcpconnectionattempts.CodeRejectedByMember
	case remotesessions.ValidationOutcomeInactive:
		return mcpconnectionattempts.CodeProviderRejected
	case remotesessions.ValidationOutcomeUnknown:
	}
	if tunneled {
		return tunneledProbeHappened(failure)
	}
	if code, ok := mcpconnectionattempts.AddressHappened(failure.err, tunneled); ok {
		return code
	}
	return mcpconnectionattempts.CodeProviderUnavailable
}

// rejectionAt is who certainly refused a check: our tunnel gateway when it refused to forward,
// otherwise the member that answered 401 or 403. Anything else is not certain and stores nothing.
func rejectionAt(verdict remotesessions.ValidationOutcome, tunneled bool, failure probeFailure) mcpconnectionattempts.Elsewhere {
	var none mcpconnectionattempts.Elsewhere
	switch {
	case verdict != remotesessions.ValidationOutcomeRejectedByMember:
		return none
	case tunneled && failure.tunnelError == wire.TunnelErrorForwardRejected:
		return mcpconnectionattempts.ElsewhereSpeakeasy
	case tunneled && failure.tunnelError != "":
		return none
	default:
		return mcpconnectionattempts.ElsewhereServer
	}
}

// tunneledProbeHappened blames the tunnel only when it reported the failure itself.
func tunneledProbeHappened(failure probeFailure) mcpconnectionattempts.Code {
	if failure.status == 0 && failure.tunnelError == "" && errors.Is(failure.err, context.DeadlineExceeded) {
		return mcpconnectionattempts.CodeProviderUnreachable
	}
	credential := remotemcp.UpstreamCredentialSent{Attached: false, Self: false, Configured: false, Forwarded: false}
	if code, ok := remotemcp.UpstreamFailureHappened(failure.status, remotemcp.AnswerUnknown, credential, true, failure.tunnelError, failure.err); ok {
		return code
	}
	// It answered, but not with a usable result.
	return mcpconnectionattempts.CodeProviderServerError
}

// recordListingFailures writes one row per member a Direct listing lost. Sign-ins not done yet are not failures.
func (s *Service) recordListingFailures(ctx context.Context, gate *metaGateContext, unavailable []unavailableMember) {
	app := mcpconnectionattempts.AppUnverified
	if clientID, ok := contextvalues.GetOAuthClientID(ctx); ok {
		app = mcpconnectionattempts.AppOf(s.aiCatalog.SnapshotFor(ctx), clientID, mcpconnectionattempts.ClientIDAdmitted)
	}
	scope := mcpconnectionattempts.GatewayScope(gate.organizationID, gate.projectID, gate.metaServerID, app)
	if gate.projectID == uuid.Nil {
		scope = mcpconnectionattempts.OrganizationGatewayScope(gate.organizationID, gate.metaServerID, app)
	}
	var subject *urn.SessionSubject
	if gate.authentication != nil {
		subject = &gate.authentication.subject
	}
	for _, failed := range unavailable {
		if errors.Is(ctx.Err(), context.Canceled) && errors.Is(failed.err, context.Canceled) {
			continue
		}
		if what, recorded := gate.listingFailureHappened(failed.member, failed.err); recorded {
			method := memberRequestMethod(failed.err)
			if failed.err == nil {
				// No error is a tools/list that answered with tools the gateway could not use.
				method = remotemcp.RequestMethod(mcpversions.MethodToolsList)
			}
			s.connections.Once(ctx, scope, mcpconnectionattempts.StepDiscoveryMember, what, gate.fromRequest, mcpconnectionattempts.Member(failed.member.serverID), mcpconnectionattempts.Subject(subject), mcpconnectionattempts.Provider(memberUpstreamHost(failed.err)), method)
		}
	}
}

// listingFailureHappened is what a lost member's listing records, as a call would; credential errors record nothing.
func (g *metaGateContext) listingFailureHappened(member metaMember, err error) (mcpconnectionattempts.Code, bool) {
	if _, credential := errors.AsType[memberCredentialError](err); credential {
		return mcpconnectionattempts.Code{}, false
	}
	if _, cut := errors.AsType[listingCutError](err); cut {
		return mcpconnectionattempts.CodeMemberToolsMissing, true
	}
	if failure, ok := errors.AsType[memberConnectionError](err); ok && refusedSignIn(err) {
		return failure.code, true
	}
	if address, _ := memberAddressCause(err); address != guardian.AddressFine {
		return mcpconnectionattempts.AddressCode(address)
	}
	if failure, ok := errors.AsType[memberConnectionError](err); ok && failure.code == mcpconnectionattempts.CodeInvalidRemoteSession {
		return g.memberNoCredentialHappened(member), true
	} else if ok && failure.code != (mcpconnectionattempts.Code{}) {
		return failure.code, true
	}
	if denied, ok := errors.AsType[*oops.ShareableError](err); ok && (denied.Code == oops.CodeForbidden || denied.Code == oops.CodeNotFound) {
		return mcpconnectionattempts.CodeNoServerAccess, true
	}
	return mcpconnectionattempts.CodeMemberToolsMissing, true
}

// adminCredentialRejected is a member whose admin-saved credential the upstream rejected.
func adminCredentialRejected(err error) (mcpconnectionattempts.Code, bool) {
	failure, ok := errors.AsType[memberConnectionError](err)
	return failure.code, ok && (failure.code == mcpconnectionattempts.CodeSharedCredentialRejected || failure.code == mcpconnectionattempts.CodeStaticKeyRejected)
}

// memberAddressCause is the address Speakeasy did not dial that stopped a member, and whether it is its sign-in provider's.
func memberAddressCause(err error) (guardian.AddressFailure, bool) {
	if outage, ok := errors.AsType[memberUnavailableError](err); ok && outage.address != guardian.AddressFine {
		return outage.address, true
	}
	if failure, ok := errors.AsType[memberConnectionError](err); ok {
		return mcpconnectionattempts.AddressOf(failure.code), false
	}
	return guardian.AddressFine, false
}

// recordIDPAuthorityRefusal keeps dependency outages retryable but ends a revoked authority once.
func (s *Service) recordIDPAuthorityRefusal(ctx context.Context, logger *slog.Logger, endpoint *ResolvedMcpEndpoint, state AuthnChallengeState, request mcpconnectionattempts.Option, err error) {
	code, detail := remotesessions.AuthorityHappened(err)
	if errors.Is(err, networkingress.ErrAuthorityUnavailable) {
		s.connections.Step(ctx, state.connectionAttempt(s.aiCatalog.SnapshotFor(ctx), endpoint), mcpconnectionattempts.StepInboundSignIn, code, detail, request)
		return
	}
	s.endAttemptOnce(ctx, logger, state.connectionAttempt(s.aiCatalog.SnapshotFor(ctx), endpoint), mcpconnectionattempts.StepInboundSignIn, code, detail, request)
}

// refuseWorkloadGrantRow records a refused workload or assistant token grant.
func refuseWorkloadGrantRow(ctx context.Context, t *mcpconnectionattempts.Tracker, err error) {
	code, detail := workloadGrantHappened(err)
	t.Refuse(ctx, code, detail)
}

// workloadGrantHappened names a refused workload or assistant token grant, or any grant's headless upstream choice; the detail is the logged reason.
// Workload refusals before the assertion's signature verifies never reach it: they are a metric.
func workloadGrantHappened(err error) (mcpconnectionattempts.Code, mcpconnectionattempts.Option) {
	if refusal, ok := errors.AsType[*workloadGrantError](err); ok {
		detail := mcpconnectionattempts.Detail(refusal.reason)
		switch refusal.reason {
		case "issuer_untrusted":
			return mcpconnectionattempts.CodeIssuerNotTrusted, detail
		case "subject_not_admitted":
			return mcpconnectionattempts.CodeSubjectNotAdmitted, detail
		case endpointNotAgentAddressableReason:
			return mcpconnectionattempts.CodeEndpointNotAgentAddressable, detail
		case "gateway_no_reachable_members":
			return mcpconnectionattempts.CodeNoServerAccess, detail
		case "agent_admission_denied":
			return mcpconnectionattempts.CodeNoServerAccess, detail
		case "issuer_policy_changed":
			return mcpconnectionattempts.CodeTransientFailure, detail
		}
		switch refusal.outcome {
		case workloadGrantUnavailable, workloadGrantRateLimited:
			return mcpconnectionattempts.CodeAssertionCheckUnavailable, detail
		case workloadGrantRefused:
		}
		if strings.HasPrefix(refusal.reason, "assertion_") {
			return mcpconnectionattempts.CodeAssertionInvalid, detail
		}
		return mcpconnectionattempts.CodeAssertionOther, detail
	}
	if problem, ok := errors.AsType[headlessChoiceError](err); ok {
		detail := mcpconnectionattempts.Detail(string(problem))
		if problem.personConnects() {
			return mcpconnectionattempts.CodeInvalidRemoteSession, detail
		}
		switch problem {
		case errChoiceNotSetUp, errChoiceChosenNotSetUp:
			return mcpconnectionattempts.CodeUpstreamSignInNotSetUp, detail
		case errChoiceNotConnected, errChoiceNoneConnected:
			// Answered by personConnects above.
		case errChoiceDenied, errChoiceNoneAllowed:
			return mcpconnectionattempts.CodeUpstreamCredentialDenied, detail
		case errChoiceNotNamed:
			return mcpconnectionattempts.CodeUpstreamCredentialNotChosen, detail
		case errChoiceServerNotReached, errChoiceTakesNoCredential, errChoiceNeedsCredential:
			return mcpconnectionattempts.CodeCredentialChoiceInvalid, detail
		}
	}
	return mcpconnectionattempts.CodeInternalError, mcpconnectionattempts.Detail("")
}

// unverifiedIDJAGReasons are refusals decided by what the caller sent before the assertion's signature verified.
var unverifiedIDJAGReasons = []idjag.Reason{
	idjag.ReasonMalformed, idjag.ReasonTypeMismatch, idjag.ReasonIssuerMismatch,
	idjag.ReasonKeyUnknown, idjag.ReasonKeyUnusable, idjag.ReasonSignatureInvalid,
}

// providerMintedIDJAGReasons are verified claims the identity provider's setup decides, not the app.
var providerMintedIDJAGReasons = []idjag.Reason{
	idjag.ReasonClaimsMalformed, idjag.ReasonClientMismatch, idjag.ReasonExpiryMissing,
	idjag.ReasonIssuedAtMissing, idjag.ReasonLifetimeTooLong, idjag.ReasonIDMissing,
}

// keyFetchCancelled is a key set fetch that ended because a request context ended.
func keyFetchCancelled(err error) bool {
	return errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)
}

// idJAGAssertionHappened names an ID-JAG the validator refused or could not check; the detail is its reason.
// A refusal with no proof of a real flow returns only a metric label, never a code.
func idJAGAssertionHappened(ctx context.Context, err error) (mcpconnectionattempts.Code, mcpconnectionattempts.Option, string) {
	reason := idjag.ReasonOf(err)
	detail := mcpconnectionattempts.Detail(string(reason))
	none := mcpconnectionattempts.Code{}
	switch {
	case reason == idjag.ReasonTrustUnavailable && errors.Is(err, idjag.ErrNoTrustedIssuer):
		return none, detail, "token_trusted_issuer_not_configured"
	// Our key store failing in the stale-key fallback, recorded like any key store outage.
	case reason == idjag.ReasonKeyUnusable && errors.Is(err, idjag.ErrStaleKeysUnreadable):
		return mcpconnectionattempts.CodeAssertionCheckUnavailable, mcpconnectionattempts.Detail(string(idjag.ReasonKeyStoreUnavailable)), ""
	// This request ended while the key set was fetched: nothing shows the key set failed.
	case reason == idjag.ReasonKeyUnusable && keyFetchCancelled(err) && ctx.Err() != nil:
		return none, detail, "token_assertion_key_fetch_cancelled"
	// The stored key set itself failed, not the caller's key: the administrator's setup.
	case reason == idjag.ReasonKeyUnusable && !errors.Is(err, jwks.ErrKeyAlgorithmMismatch):
		return mcpconnectionattempts.CodeConfigurationRequired, mcpconnectionattempts.Detail("key_set_unusable"), ""
	case slices.Contains(unverifiedIDJAGReasons, reason):
		return none, detail, "token_" + string(reason)
	case reason == idjag.ReasonKeyUnresolvable:
		return mcpconnectionattempts.CodeIDPTransientFailure, detail, ""
	case idjag.IsOutage(err):
		return mcpconnectionattempts.CodeAssertionCheckUnavailable, detail, ""
	case idjag.IsStoreFault(err):
		return mcpconnectionattempts.CodeInternalError, detail, ""
	case reason == idjag.ReasonTrustUnavailable:
		return mcpconnectionattempts.CodeConfigurationRequired, detail, ""
	case reason == idjag.ReasonVerifierMisconfigured:
		return mcpconnectionattempts.CodeAssertionVerifierMisconfigured, detail, ""
	case reason == idjag.ReasonNotProvisioned:
		return mcpconnectionattempts.CodeSubjectNotProvisioned, detail, ""
	case reason == idjag.ReasonSubjectMissing, reason == idjag.ReasonEmailMissing:
		return mcpconnectionattempts.CodeInvalidIdentity, detail, ""
	case reason == idjag.ReasonResourceMismatch && errors.Is(err, idjag.ErrResourceClaimInvalid):
		return mcpconnectionattempts.CodeMalformedAssertion, mcpconnectionattempts.Detail("assertion_resource_claim_invalid"), ""
	case reason == idjag.ReasonResourceMismatch:
		return mcpconnectionattempts.CodeResourceMismatch, detail, ""
	case reason == idjag.ReasonResourceNotIndicated:
		return mcpconnectionattempts.CodeInvalidRequest, detail, ""
	case slices.Contains(providerMintedIDJAGReasons, reason):
		return mcpconnectionattempts.CodeMalformedAssertion, detail, ""
	case strings.HasPrefix(string(reason), "assertion_"):
		return mcpconnectionattempts.CodeAssertionInvalid, detail, ""
	default:
		return mcpconnectionattempts.CodeAssertionOther, detail, ""
	}
}
