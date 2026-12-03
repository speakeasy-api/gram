package aiintegrations

import (
	"context"
	"log/slog"
	"strings"
	"time"

	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/feature"
	"github.com/speakeasy-api/gram/server/internal/oops"
)

// GeminiImportDisabledMessage is the error admins see while the Gemini
// conversations import is off for their organization.
const GeminiImportDisabledMessage = "the Gemini conversations import is turned off while Speakeasy rebuilds it"

// GeminiFlagMaxAge bounds how old the flag definitions behind an "on" may be.
// PostHog keeps serving cached definitions when refreshes fail, so without a
// bound a flag turned off during an outage would stay on until it ends.
const GeminiFlagMaxAge = 5 * time.Minute

// GeminiImportEnabled reports whether the Gemini conversations import is on
// for the organization. It fails closed: no provider, an error, an
// indeterminate result, or definitions older than GeminiFlagMaxAge (or of
// unknown age) all count as off.
func GeminiImportEnabled(ctx context.Context, logger *slog.Logger, features feature.Provider, organizationID, organizationSlug string) bool {
	evaluation, err := feature.EvaluateFlag(ctx, features, feature.FlagGeminiConversationsImport, organizationID, feature.OrgProjectGroups(organizationSlug, ""))
	if err != nil && logger != nil {
		logger.WarnContext(ctx, "evaluate gemini conversations import flag; treating as off", attr.SlogOrganizationID(organizationID), attr.SlogError(err))
	}
	if evaluation != feature.EvaluationEnabled {
		return false
	}
	freshness, ok := features.(feature.DefinitionsFreshness)
	if !ok {
		return false
	}
	confirmedAt, known := freshness.FlagDefinitionsConfirmedAt()
	if !known || time.Since(confirmedAt) > GeminiFlagMaxAge {
		if logger != nil {
			logger.WarnContext(ctx, "gemini conversations import flag definitions are stale; treating as off", attr.SlogOrganizationID(organizationID))
		}
		return false
	}
	return true
}

// WithFeatures sets the feature flag provider that gates the Gemini
// conversations import. Without one, the import stays off.
func (s *Service) WithFeatures(features feature.Provider) *Service {
	s.features = features
	return s
}

// requireGeminiImport refuses Gemini-only calls while the import is off.
func (s *Service) requireGeminiImport(ctx context.Context, organizationID, organizationSlug string) error {
	if GeminiImportEnabled(ctx, s.logger, s.features, organizationID, organizationSlug) {
		return nil
	}
	return oops.E(oops.CodeForbidden, nil, GeminiImportDisabledMessage)
}

// requireGeminiImportForSchedule is requireGeminiImport for a raw provider
// and schedule from a request, checked before any saved state is read. Only a
// valid Gemini schedule is gated; anything else passes so the caller reports
// it as invalid as usual.
func (s *Service) requireGeminiImportForSchedule(ctx context.Context, organizationID, organizationSlug, rawProvider, rawSchedule string) error {
	provider, err := normalizeProvider(rawProvider)
	if err != nil || provider != ProviderGeminiCompliance {
		return nil
	}
	if !scheduleBelongsToProvider(provider, strings.ToLower(strings.TrimSpace(rawSchedule))) {
		return nil
	}
	return s.requireGeminiImport(ctx, organizationID, organizationSlug)
}
