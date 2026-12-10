package remotesessions

import (
	"context"
	"encoding/json"
	"time"

	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/remotesessionmetrics"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/repo"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/sessiondeadlines"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/upstreamtokens"

	"github.com/google/uuid"
)

// IssuerKeySetCacheKey is the key resolver cache key for an issuer's key set read over direct egress.
func IssuerKeySetCacheKey(jwksURI string, issuerID uuid.UUID) (string, error) {
	source, err := issuerKeySetSource(issuerKeySet{jwksURI: jwksURI, issuerID: issuerID, tunneledMcpServerID: uuid.NullUUID{}, transport: nil})
	if err != nil {
		return "", err
	}
	return source.CacheKey(), nil
}

// WaitIdentityRestatements blocks until every detached refresh and identity restatement has finished.
func (s *RefreshService) WaitIdentityRestatements() {
	s.refreshes.Wait()
	s.restatements.Wait()
}

func (m *ChallengeManager) WaitIdentityRestatements() { m.refresher.WaitIdentityRestatements() }

// SetCreateDiscoveryBudget shortens create-time discovery for timing tests.
func (s *Service) SetCreateDiscoveryBudget(d time.Duration) { s.createDiscoveryBudget = d }

// MaxEnrichmentBytes exposes the enrichment cap to e2e tests.
const MaxEnrichmentBytes = maxEnrichmentBytes

// ErrRemoteLoginWithoutOrganization is the refusal of a grant write that names
// no organization.
var ErrRemoteLoginWithoutOrganization = errRemoteLoginWithoutOrganization

// PlanIssuerMetadataRefresh exposes the on-use decision to tests.
func PlanIssuerMetadataRefresh(use IssuerMetadataUse, now time.Time) (reproject, fetch bool) {
	plan := planIssuerMetadataRefresh(use, now)
	return plan.reproject, plan.fetch
}

// ReactiveIssuerMetadataRefreshDue exposes the reactive decision to tests.
func ReactiveIssuerMetadataRefreshDue(use IssuerMetadataUse, now time.Time) bool {
	return planReactiveIssuerMetadataRefresh(use, now).fetch
}

// IssuerMetadataUseFromRow builds the flow-time view of a stored row the way the flow queries do.
func IssuerMetadataUseFromRow(row repo.RemoteSessionIssuer) IssuerMetadataUse {
	return issuerMetadataUseFromRow(row)
}

// SetBeforeAdmit runs f before every use is admitted; tests hold a producer there to race Shutdown.
func (r *IssuerMetadataRefresher) SetBeforeAdmit(f func()) { r.beforeAdmit = f }

// Reproject exposes the scoped operation to integration tests.
func (r *IssuerMetadataRefresher) Reproject(ctx context.Context, candidate IssuerMetadataRefreshCandidate) (remotesessionmetrics.IssuerMetadataRefreshOutcome, error) {
	existing, outcome, err := r.load(ctx, candidate)
	if err != nil || outcome != "" {
		return r.record(ctx, candidate.IssuerURL, remotesessionmetrics.IssuerMetadataRefreshReasonOnUse, outcome), err
	}
	return r.reproject(ctx, existing, remotesessionmetrics.IssuerMetadataRefreshReasonOnUse)
}

// Refresh exposes the scoped operation to integration tests.
func (r *IssuerMetadataRefresher) Refresh(ctx context.Context, candidate IssuerMetadataRefreshCandidate) (remotesessionmetrics.IssuerMetadataRefreshOutcome, error) {
	existing, outcome, err := r.load(ctx, candidate)
	if err != nil || outcome != "" {
		return r.record(ctx, candidate.IssuerURL, remotesessionmetrics.IssuerMetadataRefreshReasonOnUse, outcome), err
	}
	return r.refresh(ctx, existing, remotesessionmetrics.IssuerMetadataRefreshReasonOnUse)
}

// JWTAccessTokenTarget exposes the inputs to local JWT access-token enrichment to external tests.
type JWTAccessTokenTarget struct {
	IssuerID         uuid.UUID
	IssuerURL        string
	JWKSURI          string
	ExternalClientID string
	Resource         string

	// ResourceIndicatorUnsupported is the issuer's explicit resource_indicator_supported=false.
	ResourceIndicatorUnsupported bool
}

// JWTAccessTokenResult exposes the security-relevant local verification result to external tests.
type JWTAccessTokenResult struct {
	Ran          bool
	Status       string
	Reason       string
	Subject      string
	Email        string
	DisplayName  string
	Source       string
	Scopes       []string
	ScopePresent bool

	// Claims are the retained members an adopted identity carries.
	Claims map[string]json.RawMessage
}

// JWTAccessToken runs local access-token verification through the production implementation.
func (e *SessionEnricher) JWTAccessToken(ctx context.Context, target JWTAccessTokenTarget, raw string) JWTAccessTokenResult {
	result := e.jwtAccessToken(ctx, enrichmentTarget{
		issuerID:                     target.IssuerID,
		issuerURL:                    target.IssuerURL,
		jwksURI:                      target.JWKSURI,
		externalClientID:             target.ExternalClientID,
		resource:                     target.Resource,
		resourceIndicatorUnsupported: target.ResourceIndicatorUnsupported,
	}, raw)
	out := JWTAccessTokenResult{
		Ran: result.ran, Status: result.Status, Reason: result.Reason,
		Scopes: result.scopes, ScopePresent: result.scopePresent,
	}
	if result.identity != nil {
		out.Subject = result.identity.Subject
		out.Email = result.identity.Email
		out.DisplayName = result.identity.DisplayName
		out.Source = result.identity.Source
		out.Claims = result.identity.Claims
	}
	return out
}

// ClientRotationLeaseKey exposes the rotation lease key so a test can hold
// the lease and drive the waiting side of a concurrent rotation.
func ClientRotationLeaseKey(clientID uuid.UUID) string { return clientRotationLeaseKey(clientID) }

// StoreRemoteSessionGrant exposes the consent write to tests.
func StoreRemoteSessionGrant(ctx context.Context, dbtx repo.DBTX, tokens *upstreamtokens.Tokens, organizationID string, params repo.UpsertRemoteSessionGrantParams, issued upstreamtokens.RemoteSessionTokens) (repo.RemoteSession, error) {
	return storeRemoteSessionGrant(ctx, dbtx, tokens, organizationID, params, issued)
}

// SetBeforeResolvedRecheck runs f after a user's own grant is resolved and before it is rechecked.
func (m *ChallengeManager) SetBeforeResolvedRecheck(f func()) { m.beforeResolvedRecheck = f }

// FinishClientLimitChange runs the steps a client update runs after it
// updates the client row, for a change whose grants were locked under old.
func (s *Service) FinishClientLimitChange(ctx context.Context, dbtx repo.DBTX, clientID uuid.UUID, old sessiondeadlines.Limits, live []sessiondeadlines.Grant, authCtx *contextvalues.AuthContext, projectID uuid.UUID) ([]RevokedCredentials, error) {
	change := clientLimitChange{clientID: clientID, old: old, live: live, projectID: projectID, authCtx: authCtx}
	if err := s.storeClientLimitChange(ctx, dbtx, change); err != nil {
		return nil, err
	}
	return s.sweepClientLimitChange(ctx, dbtx, change)
}

// SetAfterLimitStore runs hook after a client limit change stores the new
// deadlines, before the rest of the update.
func (s *Service) SetAfterLimitStore(hook func(context.Context)) { s.afterLimitStore = hook }
