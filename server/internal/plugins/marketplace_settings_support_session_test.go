package plugins_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/plugins"
	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/audit/audittest"
)

func TestPluginsService_UpdateMarketplaceSettings_RefusesSupportSession(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestPluginsService(t)

	before, err := audittest.AuditLogCountByAction(ctx, ti.conn, audit.ActionPluginMarketplaceSettingsUpdate)
	require.NoError(t, err)

	name := "support-custom"
	_, err = ti.service.UpdateMarketplaceSettings(pluginSupportSessionContext(t, ctx), &gen.UpdateMarketplaceSettingsPayload{
		MarketplaceName: &name,
	})
	requireForbidden(t, err)

	got, err := ti.service.GetMarketplaceSettings(ctx, &gen.GetMarketplaceSettingsPayload{})
	require.NoError(t, err)
	require.Nil(t, got.MarketplaceName, "a refused update saves nothing")

	after, err := audittest.AuditLogCountByAction(ctx, ti.conn, audit.ActionPluginMarketplaceSettingsUpdate)
	require.NoError(t, err)
	require.Equal(t, before, after)
}
