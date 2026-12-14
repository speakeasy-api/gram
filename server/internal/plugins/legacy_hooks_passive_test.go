package plugins

import (
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/plugins/repo"
)

func TestLegacyHooksPassiveCooldown(t *testing.T) {
	t.Parallel()
	var p legacyHooksPassive
	var key [32]byte
	now := time.Now()
	start, _, err := p.begin(key, now)
	require.True(t, start)
	require.NoError(t, err)
	failure := errors.New("proof unavailable")
	p.finish(key, failure, now, flatCredentialReference{})
	for i := 1; i < 12; i++ {
		start, _, err = p.begin(key, now.Add(time.Duration(i)*5*time.Second))
		require.False(t, start)
		require.ErrorIs(t, err, failure, "preserve the original verification error")
	}
	start, _, err = p.begin(key, now.Add(time.Minute))
	require.True(t, start)
	require.NoError(t, err)
	p.finish(key, nil, now.Add(time.Minute), flatCredentialReference{})
	require.Empty(t, p.entries, "ordinary successes do not occupy cache slots")
}

func TestLegacyHooksPassiveConcurrent(t *testing.T) {
	t.Parallel()
	var p legacyHooksPassive
	var starts atomic.Int32
	var wg sync.WaitGroup
	for range 32 {
		wg.Go(func() {
			start, _, err := p.begin([32]byte{}, time.Now())
			if start {
				starts.Add(1)
			} else {
				require.ErrorIs(t, err, errLegacyHooksPassivePending)
			}
		})
	}
	wg.Wait()
	require.EqualValues(t, 1, starts.Load())
}

func TestLegacyHooksPassiveBounded(t *testing.T) {
	t.Parallel()
	var p legacyHooksPassive
	now := time.Now()
	for i := range legacyHooksPassiveLimit + 10 {
		key := [32]byte{byte(i), byte(i >> 8)}
		start, _, _ := p.begin(key, now)
		if start {
			p.finish(key, errors.New("failed"), now, flatCredentialReference{})
		}
	}
	require.Len(t, p.entries, legacyHooksPassiveLimit)
	start, _, err := p.begin([32]byte{}, now.Add(time.Minute))
	require.True(t, start)
	require.NoError(t, err)
	require.Len(t, p.entries, 1, "expired entries are swept on use")
}

func TestLegacyHooksPassiveKeyTracksState(t *testing.T) {
	t.Parallel()
	projectID := uuid.New()
	connection := repo.PluginGithubConnection{ID: uuid.New()}
	binding := repo.PluginRepositoryBinding{ID: uuid.New(), RepositoryID: 1, InstallationID: 2}
	settings := repo.ProjectMarketplaceSetting{}
	key, err := legacyHooksPassiveKey(projectID, "org", 2, connection, binding, settings)
	require.NoError(t, err)
	for _, change := range []func(*repo.PluginGithubConnection, *repo.PluginRepositoryBinding, *repo.ProjectMarketplaceSetting){
		func(c *repo.PluginGithubConnection, _ *repo.PluginRepositoryBinding, _ *repo.ProjectMarketplaceSetting) {
			c.ID = uuid.New()
		},
		func(c *repo.PluginGithubConnection, _ *repo.PluginRepositoryBinding, _ *repo.ProjectMarketplaceSetting) {
			c.PublishedFingerprint = pgtype.Text{String: "changed", Valid: true}
		},
		func(c *repo.PluginGithubConnection, _ *repo.PluginRepositoryBinding, _ *repo.ProjectMarketplaceSetting) {
			c.PublishedMcpFingerprints = []byte(`{"changed":"value"}`)
		},
		func(c *repo.PluginGithubConnection, _ *repo.PluginRepositoryBinding, _ *repo.ProjectMarketplaceSetting) {
			c.PublishedHooksConfig = []byte(`{"hooks_verified_absent":true}`)
		},
		func(c *repo.PluginGithubConnection, _ *repo.PluginRepositoryBinding, _ *repo.ProjectMarketplaceSetting) {
			c.PublishedHooksVersion = pgtype.Text{String: "13", Valid: true}
		},
		func(_ *repo.PluginGithubConnection, b *repo.PluginRepositoryBinding, _ *repo.ProjectMarketplaceSetting) {
			b.ID = uuid.New()
		},
		func(_ *repo.PluginGithubConnection, b *repo.PluginRepositoryBinding, _ *repo.ProjectMarketplaceSetting) {
			b.RepositoryID++
		},
		func(_ *repo.PluginGithubConnection, b *repo.PluginRepositoryBinding, _ *repo.ProjectMarketplaceSetting) {
			b.InstallationID++
		},
		func(_ *repo.PluginGithubConnection, b *repo.PluginRepositoryBinding, _ *repo.ProjectMarketplaceSetting) {
			b.RepoOwner = "relocated"
		},
		func(_ *repo.PluginGithubConnection, b *repo.PluginRepositoryBinding, _ *repo.ProjectMarketplaceSetting) {
			b.RepoName = "replacement"
		},
		func(_ *repo.PluginGithubConnection, _ *repo.PluginRepositoryBinding, s *repo.ProjectMarketplaceSetting) {
			s.ObservabilityEnabled = pgtype.Bool{Bool: true, Valid: true}
		},
		func(_ *repo.PluginGithubConnection, _ *repo.PluginRepositoryBinding, s *repo.ProjectMarketplaceSetting) {
			s.ObservabilityEnabled = pgtype.Bool{Bool: false, Valid: true}
		},
	} {
		c, b, s := connection, binding, settings
		change(&c, &b, &s)
		changed, err := legacyHooksPassiveKey(projectID, "org", 2, c, b, s)
		require.NoError(t, err)
		require.NotEqual(t, key, changed)
		var p legacyHooksPassive
		start, _, _ := p.begin(key, time.Now())
		require.True(t, start)
		p.finish(key, errors.New("old proof failed"), time.Now(), flatCredentialReference{})
		start, _, err = p.begin(changed, time.Now())
		require.True(t, start, "changed state bypasses the prior failure")
		require.NoError(t, err)
	}
}
