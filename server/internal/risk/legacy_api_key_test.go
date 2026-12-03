package risk_test

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/risk"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/risk"
)

// asLegacyAPIKey returns ctx as a legacy producer key bound to the test
// project arrives: no session, transport scopes, no grants.
func asLegacyAPIKey(t *testing.T, ctx context.Context) context.Context {
	t.Helper()

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	keyed := *authCtx
	keyed.APIKeyID = uuid.NewString()
	keyed.APIKeyScopes = []string{"producer", "consumer"}
	keyed.SessionID = nil

	return contextvalues.WithLegacyAPIKeyAuthorization(ctx, &keyed)
}

// errOf drops a handler's result, so a table entry can return just its error.
func errOf[T any](_ T, err error) error {
	return err
}

// riskMutations calls each write that changes what the organization's risk
// policies detect, block or let through. Every one accepts an API key at the
// transport and must refuse a legacy key in the handler.
var riskMutations = map[string]func(context.Context, *risk.Service) error{
	"createRiskPolicy": func(ctx context.Context, s *risk.Service) error {
		return errOf(s.CreateRiskPolicy(ctx, &gen.CreateRiskPolicyPayload{Name: new("Disabled by key")}))
	},
	"updateRiskPolicy": func(ctx context.Context, s *risk.Service) error {
		return errOf(s.UpdateRiskPolicy(ctx, &gen.UpdateRiskPolicyPayload{ID: uuid.NewString()}))
	},
	"deleteRiskPolicy": func(ctx context.Context, s *risk.Service) error {
		return s.DeleteRiskPolicy(ctx, &gen.DeleteRiskPolicyPayload{ID: uuid.NewString()})
	},
	"releaseSessionQuarantine": func(ctx context.Context, s *risk.Service) error {
		return errOf(s.ReleaseSessionQuarantine(ctx, &gen.ReleaseSessionQuarantinePayload{}))
	},
	"createCustomDetectionRule": func(ctx context.Context, s *risk.Service) error {
		return errOf(s.CreateCustomDetectionRule(ctx, &gen.CreateCustomDetectionRulePayload{}))
	},
	"updateCustomDetectionRule": func(ctx context.Context, s *risk.Service) error {
		return errOf(s.UpdateCustomDetectionRule(ctx, &gen.UpdateCustomDetectionRulePayload{}))
	},
	"deleteCustomDetectionRule": func(ctx context.Context, s *risk.Service) error {
		return s.DeleteCustomDetectionRule(ctx, &gen.DeleteCustomDetectionRulePayload{})
	},
	"saveRiskEvalReview": func(ctx context.Context, s *risk.Service) error {
		return errOf(s.SaveRiskEvalReview(ctx, &gen.SaveRiskEvalReviewPayload{}))
	},
	"deleteRiskEvalReview": func(ctx context.Context, s *risk.Service) error {
		return s.DeleteRiskEvalReview(ctx, &gen.DeleteRiskEvalReviewPayload{})
	},
	"createRiskExclusion": func(ctx context.Context, s *risk.Service) error {
		return errOf(s.CreateRiskExclusion(ctx, &gen.CreateRiskExclusionPayload{}))
	},
	"updateRiskExclusion": func(ctx context.Context, s *risk.Service) error {
		return errOf(s.UpdateRiskExclusion(ctx, &gen.UpdateRiskExclusionPayload{}))
	},
	"deleteRiskExclusion": func(ctx context.Context, s *risk.Service) error {
		return s.DeleteRiskExclusion(ctx, &gen.DeleteRiskExclusionPayload{})
	},
	"markRiskResultsFalsePositive": func(ctx context.Context, s *risk.Service) error {
		return s.MarkRiskResultsFalsePositive(ctx, &gen.MarkRiskResultsFalsePositivePayload{})
	},
	"unmarkRiskResultsFalsePositive": func(ctx context.Context, s *risk.Service) error {
		return s.UnmarkRiskResultsFalsePositive(ctx, &gen.UnmarkRiskResultsFalsePositivePayload{})
	},
	"approveRiskPolicyBypassRequest": func(ctx context.Context, s *risk.Service) error {
		return errOf(s.ApproveRiskPolicyBypassRequest(ctx, &gen.ApproveRiskPolicyBypassRequestPayload{}))
	},
	"denyRiskPolicyBypassRequest": func(ctx context.Context, s *risk.Service) error {
		return errOf(s.DenyRiskPolicyBypassRequest(ctx, &gen.DenyRiskPolicyBypassRequestPayload{}))
	},
	"revokeRiskPolicyBypassRequest": func(ctx context.Context, s *risk.Service) error {
		return errOf(s.RevokeRiskPolicyBypassRequest(ctx, &gen.RevokeRiskPolicyBypassRequestPayload{}))
	},
}

func TestRiskMutations_RefuseLegacyAPIKey(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestRiskService(t)
	keyCtx := asLegacyAPIKey(t, ctx)

	for name, call := range riskMutations {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			var oopsErr *oops.ShareableError
			require.ErrorAs(t, call(keyCtx, ti.service), &oopsErr)
			require.Equal(t, oops.CodeForbidden, oopsErr.Code)
		})
	}
}

// A producer key can read the organization's risk policies but not add one;
// a signed-in admin still can.
func TestCreateRiskPolicy_LegacyAPIKeyRefusedAndSessionAdminAllowed(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestRiskService(t)
	keyCtx := asLegacyAPIKey(t, ctx)

	var oopsErr *oops.ShareableError
	require.ErrorAs(t, riskMutations["createRiskPolicy"](keyCtx, ti.service), &oopsErr)
	require.Equal(t, oops.CodeForbidden, oopsErr.Code)

	listed, err := ti.service.ListRiskPolicies(keyCtx, &gen.ListRiskPoliciesPayload{})
	require.NoError(t, err)
	require.Empty(t, listed.Policies)

	created, err := ti.service.CreateRiskPolicy(ctx, &gen.CreateRiskPolicyPayload{Name: new("Acme policy")})
	require.NoError(t, err)
	require.Equal(t, "Acme policy", created.Name)
}
