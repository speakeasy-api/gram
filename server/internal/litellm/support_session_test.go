package litellm

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/litellm"
	"github.com/speakeasy-api/gram/server/internal/auth"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	keysrepo "github.com/speakeasy-api/gram/server/internal/keys/repo"
	litellmrepo "github.com/speakeasy-api/gram/server/internal/litellm/repo"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/testenv/testrepo"
)

// withSupportOrganization returns ctx as a validated support session that
// targets supportOrganizationID.
func withSupportOrganization(t *testing.T, ctx context.Context, supportOrganizationID string) context.Context {
	t.Helper()

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)

	supportAuth := *authCtx
	supportAuth.IsAdmin = true
	supportAuth.SupportOrganizationID = supportOrganizationID
	return contextvalues.WithValidatedSupportSession(ctx, &supportAuth)
}

func countLiteLLMOrganizationKeys(t *testing.T, ctx context.Context, ti *realTestInstance) int {
	t.Helper()

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)

	// ListAPIKeysByOrganization hides instance-managed keys, so count every
	// key row the organization holds.
	count, err := testrepo.New(ti.conn).CountDemoSeedAPIKeysFixture(ctx, authCtx.ActiveOrganizationID)
	require.NoError(t, err)
	return int(count)
}

func countLiteLLMInstances(t *testing.T, ctx context.Context, ti *realTestInstance) int {
	t.Helper()

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)

	instances, err := litellmrepo.New(ti.conn).ListLiteLLMInstances(ctx, litellmrepo.ListLiteLLMInstancesParams{
		ProjectID:      *authCtx.ProjectID,
		OrganizationID: authCtx.ActiveOrganizationID,
	})
	require.NoError(t, err)
	return len(instances)
}

func requireLiteLLMForbidden(t *testing.T, err error) {
	t.Helper()

	var oopsErr *oops.ShareableError
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, oops.CodeForbidden, oopsErr.Code)
}

func TestLiteLLMInstanceKeyIssuance_RefusesSupportSession(t *testing.T) {
	t.Parallel()

	t.Run("create instance", func(t *testing.T) {
		t.Parallel()
		ctx, ti := newRealTestService(t, nil)
		authCtx, ok := contextvalues.GetAuthContext(ctx)
		require.True(t, ok)
		beforeKeys := countLiteLLMOrganizationKeys(t, ctx, ti)
		beforeInstances := countLiteLLMInstances(t, ctx, ti)

		supportCtx := withSupportOrganization(t, ctx, authCtx.ActiveOrganizationID)
		require.True(t, contextvalues.IsSupportSession(supportCtx))
		created, err := ti.service.CreateInstance(supportCtx, &gen.CreateInstancePayload{Name: "support", FailurePosture: "fail_closed"})
		requireLiteLLMForbidden(t, err)
		require.Nil(t, created)
		require.Equal(t, beforeKeys, countLiteLLMOrganizationKeys(t, ctx, ti))
		require.Equal(t, beforeInstances, countLiteLLMInstances(t, ctx, ti))
	})

	t.Run("rotate instance key", func(t *testing.T) {
		t.Parallel()
		ctx, ti := newRealTestService(t, nil)
		authCtx, ok := contextvalues.GetAuthContext(ctx)
		require.True(t, ok)
		created, err := ti.service.CreateInstance(ctx, &gen.CreateInstancePayload{Name: "rotate", FailurePosture: "fail_closed"})
		require.NoError(t, err)
		beforeKeys := countLiteLLMOrganizationKeys(t, ctx, ti)

		supportCtx := withSupportOrganization(t, ctx, authCtx.ActiveOrganizationID)
		rotated, err := ti.service.RotateInstanceKey(supportCtx, &gen.RotateInstanceKeyPayload{ID: created.Instance.ID})
		requireLiteLLMForbidden(t, err)
		require.Nil(t, rotated)
		require.Equal(t, beforeKeys, countLiteLLMOrganizationKeys(t, ctx, ti))

		keyHash, err := auth.GetAPIKeyHash(created.Key)
		require.NoError(t, err)
		key, err := keysrepo.New(ti.conn).GetAPIKeyByKeyHash(ctx, keyHash)
		require.NoError(t, err)
		require.False(t, key.DeletedAt.Valid, "the existing instance key stays live")
	})
}

func TestLiteLLMInstanceKeyIssuance_AllowsAdminWithSupportSessionOnAnotherOrganization(t *testing.T) {
	t.Parallel()

	ctx, ti := newRealTestService(t, nil)
	beforeKeys := countLiteLLMOrganizationKeys(t, ctx, ti)

	ownOrgCtx := withSupportOrganization(t, ctx, "other-organization")
	require.False(t, contextvalues.IsSupportSession(ownOrgCtx))
	created, err := ti.service.CreateInstance(ownOrgCtx, &gen.CreateInstancePayload{Name: "own-org", FailurePosture: "fail_closed"})
	require.NoError(t, err)
	require.NotEmpty(t, created.Key)
	require.Equal(t, beforeKeys+1, countLiteLLMOrganizationKeys(t, ctx, ti))
}
