package remotemcp

import (
	"context"
	"time"

	"github.com/speakeasy-api/gram/server/internal/mcpconnectionattempts"
	"github.com/speakeasy-api/gram/server/internal/mcpregistry"
	"github.com/speakeasy-api/gram/server/internal/mcpregistry/catalogue"
	mcpregistryrepo "github.com/speakeasy-api/gram/server/internal/mcpregistry/repo"
	"github.com/speakeasy-api/gram/server/internal/remotemcp/proxy"
)

// SetBeforeClaim runs f between the claim's list and re-read, inside the locked update transaction.
func (s *Service) SetBeforeClaim(f func(holderPID uint32, previousURL string)) { s.beforeClaim = f }

// SetBeforeScopePinLock runs f inside the pin transaction, after authorization and before any lock.
func (s *Service) SetBeforeScopePinLock(f func()) { s.beforeScopePinLock = f }

// SetCatalogue makes version moves read entries instead of the embedded catalogue.
func (s *Service) SetCatalogue(entries []catalogue.Entry) { s.catalogueEntries = entries }

// ResolveCatalogueOriginWithSlots is ResolveCatalogueOrigin reading secret slots from slots instead of the embedded catalogue.
func ResolveCatalogueOriginWithSlots(ctx context.Context, db mcpregistryrepo.DBTX, slots map[string][]mcpregistry.SecretSlot, specifier, version *string, installURL string) (CatalogueOrigin, error) {
	return resolveCatalogueOrigin(ctx, db, func(name string) ([]mcpregistry.SecretSlot, error) { return slots[name], nil }, specifier, version, installURL)
}

// SetAfterChallengeScopes runs fn after a challenge-scope observation is written or debounced.
func (f *ProxyManager) SetAfterChallengeScopes(fn func()) { f.afterChallengeScopes = fn }

// SetBeforeProtectedResourceProbe runs fn synchronously when detached work is scheduled.
func (f *ProxyManager) SetBeforeProtectedResourceProbe(fn func()) {
	f.protectedResources.SetBeforeDetached(fn)
}

// SetAfterProtectedResourceProbe runs fn after a detached on-use probe finishes.
func (f *ProxyManager) SetAfterProtectedResourceProbe(fn func()) {
	f.protectedResources.SetAfterDetached(fn)
}

// SetProtectedResourceProbeClock replaces the clock the on-use probe reads.
func (f *ProxyManager) SetProtectedResourceProbeClock(now func() time.Time) {
	f.protectedResources.SetClock(now)
}

// InstallConnections has p send upstreamAuth and record its failures and refusals the way a direct server's proxy does.
func InstallConnections(p *proxy.Proxy, attribution ConnectionAttribution, recorder *mcpconnectionattempts.Recorder, upstreamAuth string) {
	connections := newRequestConnections(&attribution, recorder, nil, proxy.ServerIdentity{}, p.RemoteURL, upstreamAuth, nil)
	p.AuthorizationOverride = upstreamAuth
	p.ToolsCallFailureInterceptors = connections.withFailures(nil)
	p.ToolsCallRefusalInterceptors = connections.refusals()
	p.JudgeListingAnswers = connections.judgesListings()
	p.RequestFailureInterceptors = connections.requestFailures()
}
