package mcpconnectionhealth

import (
	"context"
	"strings"
	"time"

	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/feature"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

// rolloutStaleAfter is how old flag definitions may be before they can no
// longer confirm the flag is off: two missed one-minute polls.
const rolloutStaleAfter = 150 * time.Second

// flagEvaluation checks the rollout flag as the person from cached definitions,
// then as the organization, which also covers remote-only setups. Either on is
// enabled; off only when the provider confirms it; anything else is unknown.
func (s *Service) flagEvaluation(ctx context.Context, authCtx *contextvalues.AuthContext) feature.Evaluation {
	if s.features == nil {
		return feature.EvaluationDisabled
	}
	groups := feature.OrgProjectGroups(authCtx.OrganizationSlug, conv.PtrValOr(authCtx.ProjectSlug, ""))
	distinctID, person := flagTarget(ctx, authCtx)
	personEvaluation, personErr := feature.EvaluateFlagLocal(ctx, s.features, feature.FlagMCPConnectionHealth, distinctID, groups, person)
	if personErr != nil {
		s.logger.DebugContext(ctx, "evaluate mcp connection health flag locally", attr.SlogError(personErr))
	}
	if personEvaluation == feature.EvaluationEnabled {
		return feature.EvaluationEnabled
	}
	organizationEvaluation, organizationErr := feature.EvaluateFlag(ctx, s.features, feature.FlagMCPConnectionHealth, authCtx.ActiveOrganizationID, groups)
	if organizationErr != nil {
		s.logger.WarnContext(ctx, "evaluate mcp connection health flag", attr.SlogError(organizationErr))
	}
	if organizationEvaluation == feature.EvaluationEnabled {
		return feature.EvaluationEnabled
	}
	if feature.FlagsSwitchedOff(s.features) {
		return feature.EvaluationDisabled
	}
	if personErr != nil || organizationErr != nil {
		return feature.EvaluationIndeterminate
	}
	return s.confirmedOff(ctx, authCtx, groups, personEvaluation, organizationEvaluation)
}

// confirmedOff is disabled when fresh local definitions lack the flag or decide
// it off for every target checked, else indeterminate. An organization left
// undecided remotely counts as off only if the local definitions decide it off.
func (s *Service) confirmedOff(ctx context.Context, authCtx *contextvalues.AuthContext, groups map[string]string, personEvaluation, organizationEvaluation feature.Evaluation) feature.Evaluation {
	definitions, ok := s.features.(feature.FlagDefinitions)
	if !ok {
		return feature.EvaluationIndeterminate
	}
	definition, err := definitions.HasFlagDefinition(ctx, feature.FlagMCPConnectionHealth)
	if err != nil || s.now().Sub(definition.ConfirmedAt) > rolloutStaleAfter {
		return feature.EvaluationIndeterminate
	}
	if !definition.Defined {
		return feature.EvaluationDisabled
	}
	if personEvaluation != feature.EvaluationDisabled {
		return feature.EvaluationIndeterminate
	}
	if organizationEvaluation == feature.EvaluationIndeterminate {
		organizationEvaluation, err = feature.EvaluateFlagLocal(ctx, s.features, feature.FlagMCPConnectionHealth, authCtx.ActiveOrganizationID, groups, map[string]string{"email": ""})
		if err != nil {
			return feature.EvaluationIndeterminate
		}
	}
	if organizationEvaluation != feature.EvaluationDisabled {
		return feature.EvaluationIndeterminate
	}
	return feature.EvaluationDisabled
}

// flagTarget is the person's stored email with a lowercased "email", for a
// signed-in session or a person the Platform MCP or a project assistant acts
// for. Anyone else, API keys included, is the organization with an empty "email".
func flagTarget(ctx context.Context, authCtx *contextvalues.AuthContext) (distinctID string, personProperties map[string]string) {
	surface, _ := contextvalues.GetActingSurface(ctx)
	marked := surface == contextvalues.ActingSurfacePlatformMCP || surface == contextvalues.ActingSurfaceProjectAssistant
	_, apiKey := contextvalues.APIKeyAuthorization(ctx)
	actor, hasActor := contextvalues.AuthenticatedActor(ctx)
	actsForPerson := marked && !apiKey && authCtx.APIKeyID == "" && hasActor && actor.Type == urn.PrincipalTypeUser && actor.ID == authCtx.UserID
	if (contextvalues.HasValidatedGramSession(ctx) || actsForPerson) && authCtx.Email != nil {
		if email := strings.ToLower(strings.TrimSpace(*authCtx.Email)); email != "" {
			return *authCtx.Email, map[string]string{"email": email}
		}
	}
	return authCtx.ActiveOrganizationID, map[string]string{"email": ""}
}
