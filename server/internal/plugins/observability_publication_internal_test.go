package plugins

import (
	"testing"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/plugins/repo"
)

func TestObservabilityPublicationCurrentRequiresCurrentArtifact(t *testing.T) {
	t.Parallel()
	cfg := GenerateConfig{OrgName: "Example", ServerURL: "https://example.com", MarketplaceName: "example"}
	snapshot, err := marshalHooksConfig(hooksConfigSnapshot(cfg))
	require.NoError(t, err)
	for _, tc := range []struct {
		name    string
		version pgtype.Text
		config  []byte
		current bool
	}{
		{name: "missing"},
		{name: "legacy-fingerprint"},
		{name: "deferred-release", version: pgtype.Text{String: "0", Valid: true}, config: snapshot},
		{name: "missing-config", version: pgtype.Text{String: hooksGeneratorVersion, Valid: true}},
		{name: "current", version: pgtype.Text{String: hooksGeneratorVersion, Valid: true}, config: snapshot, current: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			row := repo.PluginGithubConnection{PublishedFingerprint: pgtype.Text{String: "historical", Valid: true}, PublishedHooksVersion: tc.version, PublishedHooksConfig: tc.config}
			require.Equal(t, tc.current, observabilityPublicationCurrent(row, cfg))
			changed := cfg
			changed.BrowserLogin = true
			require.False(t, observabilityPublicationCurrent(row, changed), "deferred configuration is not publication evidence")
		})
	}
}

func TestEffectiveObservabilityEnabledLegacyDefault(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		setting   pgtype.Bool
		config    string
		published bool
		enabled   bool
	}{
		{name: "fresh"},
		{name: "fresh-opt-in", setting: pgtype.Bool{Bool: true, Valid: true}, enabled: true},
		{name: "unmarked-published", published: true, enabled: true},
		{name: "name-only-split", published: true, config: `{"published_marketplace_name":"legacy"}`, enabled: true},
		{name: "explicit-off", published: true, setting: pgtype.Bool{Valid: true}},
		{name: "inherited-off", published: true, config: `{"observability_desired":false}`},
		{name: "explicit-over-inherited", published: true, setting: pgtype.Bool{Bool: true, Valid: true}, config: `{"observability_desired":false}`, enabled: true},
		{name: "verified-absent", published: true, config: `{"hooks_verified_absent":true}`},
		{name: "inherited-intent-over-absence", published: true, config: `{"hooks_verified_absent":true,"observability_desired":true}`, enabled: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			connection := repo.PluginGithubConnection{PublishedHooksConfig: []byte(tc.config)}
			if tc.published {
				connection.PublishedFingerprint = pgtype.Text{String: "published", Valid: true}
				connection.PublishedMcpFingerprints = []byte(`{}`)
			}
			require.Equal(t, tc.enabled, EffectiveObservabilityEnabled(tc.setting, connection))
		})
	}
}
