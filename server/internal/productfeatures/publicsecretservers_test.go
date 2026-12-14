package productfeatures_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/features"
	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/audit/audittest"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/authztest"
	"github.com/speakeasy-api/gram/server/internal/productfeatures"
	"github.com/speakeasy-api/gram/server/internal/productfeatures/repo"
)

// A new organization blocks public servers that use stored secrets until an
// org admin allows them. Each change reads back at once, both live and through
// the cached snapshot.
func TestPublicSecretServersBlockedByDefaultAndOrgSettable(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestProductFeaturesService(t)
	orgID := requestedOrganizationID(ctx)

	requireBlocked := func(want bool) {
		t.Helper()
		live, err := ti.client.IsFeatureEnabledUncached(ctx, orgID, productfeatures.FeaturePublicSecretServersBlocked)
		require.NoError(t, err)
		require.Equal(t, want, live)
		require.Equal(t, want, ti.client.Snapshot(ctx, orgID).PublicSecretServersBlocked)
		got, err := ti.service.GetProductFeatures(ctx, &gen.GetProductFeaturesPayload{OrganizationID: orgID})
		require.NoError(t, err)
		require.Equal(t, want, got.PublicSecretServersBlocked)
	}
	requireBlocked(true)

	for _, blocked := range []bool{false, false, true, true, false} {
		require.NoError(t, ti.service.SetProductFeature(ctx, &gen.SetProductFeaturePayload{
			OrganizationID: orgID, FeatureName: gen.ProductFeatureName(productfeatures.FeaturePublicSecretServersBlocked), Enabled: blocked,
		}))
		requireBlocked(blocked)
	}
}

// An organization recorded as allowed (a soft-deleted row, as the backfill
// writes for existing organizations) reads as not blocked.
func TestPublicSecretServersBackfilledOrganizationAllowed(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestProductFeaturesService(t)
	orgID := requestedOrganizationID(ctx)

	q := repo.New(ti.conn)
	params := repo.EnableFeatureParams{OrganizationID: orgID, FeatureName: string(productfeatures.FeaturePublicSecretServersBlocked)}
	_, err := q.EnableFeature(ctx, params)
	require.NoError(t, err)
	_, err = q.DeleteFeature(ctx, repo.DeleteFeatureParams(params))
	require.NoError(t, err)

	blocked, err := ti.client.IsFeatureEnabledUncached(ctx, orgID, productfeatures.FeaturePublicSecretServersBlocked)
	require.NoError(t, err)
	require.False(t, blocked)
}

// Toggling the setting records the generic product feature audit events, and
// only for real transitions.
func TestPublicSecretServersToggleRecordsAudit(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestProductFeaturesService(t)
	orgID := requestedOrganizationID(ctx)
	set := func(blocked bool) {
		t.Helper()
		require.NoError(t, ti.service.SetProductFeature(ctx, &gen.SetProductFeaturePayload{
			OrganizationID: orgID, FeatureName: gen.ProductFeatureName(productfeatures.FeaturePublicSecretServersBlocked), Enabled: blocked,
		}))
	}
	count := func(action audit.Action) int64 {
		t.Helper()
		n, err := audittest.AuditLogCountByAction(ctx, ti.conn, action)
		require.NoError(t, err)
		return n
	}

	enabledBefore := count(audit.ActionOrganizationProductFeatureEnabled)
	disabledBefore := count(audit.ActionOrganizationProductFeatureDisabled)

	// Blocked by default with no row. Turning it on changes nothing the
	// organization can observe, so no toggle is audited, however often it is
	// repeated.
	set(true)
	require.Equal(t, enabledBefore, count(audit.ActionOrganizationProductFeatureEnabled))
	set(true)
	require.Equal(t, enabledBefore, count(audit.ActionOrganizationProductFeatureEnabled))
	blocked, err := ti.client.IsFeatureEnabledUncached(ctx, orgID, productfeatures.FeaturePublicSecretServersBlocked)
	require.NoError(t, err)
	require.True(t, blocked)

	set(false)
	require.Equal(t, disabledBefore+1, count(audit.ActionOrganizationProductFeatureDisabled))
	set(false)
	require.Equal(t, disabledBefore+1, count(audit.ActionOrganizationProductFeatureDisabled))
	record, err := audittest.LatestAuditLogByAction(ctx, ti.conn, audit.ActionOrganizationProductFeatureDisabled)
	require.NoError(t, err)
	metadata, err := audittest.DecodeAuditData(record.Metadata)
	require.NoError(t, err)
	require.Equal(t, string(productfeatures.FeaturePublicSecretServersBlocked), metadata["feature_name"])

	// Turning it back on after it was off is a real change.
	set(true)
	require.Equal(t, enabledBefore+1, count(audit.ActionOrganizationProductFeatureEnabled))
	set(true)
	require.Equal(t, enabledBefore+1, count(audit.ActionOrganizationProductFeatureEnabled))
}

// Only org admins may change the setting.
func TestPublicSecretServersRequiresOrgAdmin(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestProductFeaturesService(t)
	orgID := requestedOrganizationID(ctx)

	readOnly := authztest.WithExactGrants(t, ctx, authz.NewGrant(authz.ScopeOrgRead, orgID))
	err := ti.service.SetProductFeature(readOnly, &gen.SetProductFeaturePayload{
		OrganizationID: orgID, FeatureName: gen.ProductFeatureName(productfeatures.FeaturePublicSecretServersBlocked), Enabled: false,
	})
	require.Error(t, err)

	blocked, err := ti.client.IsFeatureEnabledUncached(ctx, orgID, productfeatures.FeaturePublicSecretServersBlocked)
	require.NoError(t, err)
	require.True(t, blocked, "a refused toggle must not record a choice")
}
