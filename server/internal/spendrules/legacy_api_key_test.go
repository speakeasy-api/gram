package spendrules_test

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/spend_rules"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/oops"
)

// asLegacyAPIKey returns ctx as a legacy producer key of the same
// organization arrives: no session, transport scopes, no grants.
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

func requireForbidden(t *testing.T, err error) {
	t.Helper()

	var oopsErr *oops.ShareableError
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, oops.CodeForbidden, oopsErr.Code)
}

// A producer key cannot create, change or archive the organization's budgets.
// It can still read them, and a signed-in admin can still change them.
func TestSpendRuleMutations_RefuseLegacyAPIKey(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestSpendRulesService(t)
	ctx = withOrgAdmin(t, ctx, ti.conn)
	keyCtx := asLegacyAPIKey(t, ctx)

	_, err := ti.service.CreateSpendRule(keyCtx, createTestRulePayload())
	requireForbidden(t, err)

	created, err := ti.service.CreateSpendRule(ctx, createTestRulePayload())
	require.NoError(t, err)

	_, err = ti.service.UpdateSpendRule(keyCtx, &gen.UpdateSpendRulePayload{ID: created.ID, LimitUsd: new(1_000_000.0)})
	requireForbidden(t, err)
	err = ti.service.ArchiveSpendRule(keyCtx, &gen.ArchiveSpendRulePayload{ID: created.ID})
	requireForbidden(t, err)

	list, err := ti.service.ListSpendRules(keyCtx, &gen.ListSpendRulesPayload{})
	require.NoError(t, err)
	require.Len(t, list.Rules, 1)
	require.InDelta(t, 500.0, list.Rules[0].LimitUsd, 0)
}
