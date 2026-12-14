package plugins_test

import (
	"errors"
	"testing"

	gen "github.com/speakeasy-api/gram/server/gen/plugins"
	"github.com/speakeasy-api/gram/server/internal/plugins"
	"github.com/stretchr/testify/require"
)

func TestLegacyHooksPassiveReadersBackOffAndExplicitPublishRetries(t *testing.T) {
	t.Parallel()
	ctx, f := newAutoSyncFixture(t, "passive-backoff")
	makeAmbiguousLegacyHooks(t, ctx, f, false)
	f.mock.getRepoFilesErr = errors.New("proof unavailable")
	f.mock.getRepoFilesCalled = false
	status, err := f.ti.service.GetPublishStatus(ctx, &gen.GetPublishStatusPayload{})
	require.NoError(t, err)
	require.True(t, status.Connected)
	require.False(t, status.ObservabilityPublished)
	require.True(t, f.mock.getRepoFilesCalled)
	for range 3 {
		f.mock.getRepoFilesCalled = false
		settings, err := f.ti.service.GetMarketplaceSettings(ctx, &gen.GetMarketplaceSettingsPayload{})
		require.NoError(t, err)
		require.NotEmpty(t, settings.EffectiveName)
		status, err := f.ti.service.GetPublishStatus(ctx, &gen.GetPublishStatusPayload{})
		require.NoError(t, err)
		require.True(t, status.Connected)
		require.False(t, status.ObservabilityPublished)
		require.False(t, f.mock.getRepoFilesCalled)
	}
	_, err = f.ti.service.PublishProject(ctx, plugins.PublishProjectInput{ProjectID: f.projectID, CreatedByUserID: f.userID, SkipIfUnchanged: true})
	require.Error(t, err)
	require.True(t, f.mock.getRepoFilesCalled, "explicit publication bypasses passive cooldown")
}

func TestLegacyHooksPassiveStatusAndSettingsCoalesce(t *testing.T) {
	t.Parallel()
	ctx, f := newAutoSyncFixture(t, "passive-coalescing")
	makeAmbiguousLegacyHooks(t, ctx, f, false)
	calls := 0
	f.mock.getRepoFilesHook = func() {
		calls++
		// A simultaneous/nested passive read must not fetch or block the leader.
		settings, err := f.ti.service.GetMarketplaceSettings(ctx, &gen.GetMarketplaceSettingsPayload{})
		require.NoError(t, err)
		require.NotEmpty(t, settings.EffectiveName)
	}
	status, err := f.ti.service.GetPublishStatus(ctx, &gen.GetPublishStatusPayload{})
	require.NoError(t, err)
	require.True(t, status.Connected)
	require.Equal(t, 1, calls)
}
