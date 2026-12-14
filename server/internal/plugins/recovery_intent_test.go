package plugins

import (
	"testing"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/speakeasy-api/gram/server/internal/plugins/repo"
	"github.com/stretchr/testify/require"
)

func TestRecoveryObservabilityIntent(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, config, version string
		setting               pgtype.Bool
		want                  pgtype.Bool
		invalid               bool
	}{
		{name: "fresh unknown"},
		{name: "name only unknown", config: `{"published_marketplace_name":"historical"}`},
		{name: "explicit on", setting: pgtype.Bool{Bool: true, Valid: true}, want: pgtype.Bool{Bool: true, Valid: true}},
		{name: "explicit off overrides history", version: "legacy", setting: pgtype.Bool{Valid: true}, want: pgtype.Bool{Valid: true}},
		{name: "persisted on overrides absence", config: `{"observability_desired":true,"hooks_verified_absent":true}`, want: pgtype.Bool{Bool: true, Valid: true}},
		{name: "persisted off overrides version", config: `{"observability_desired":false}`, version: "13", want: pgtype.Bool{Valid: true}},
		{name: "verified absence", config: `{"hooks_verified_absent":true}`, want: pgtype.Bool{Valid: true}},
		{name: "false absence unknown", config: `{"hooks_verified_absent":false}`},
		{name: "null intent unknown", config: `{"observability_desired":null}`},
		{name: "verified legacy publication", version: "legacy", want: pgtype.Bool{Bool: true, Valid: true}},
		{name: "versioned historical publication", version: "13", want: pgtype.Bool{Bool: true, Valid: true}},
		{name: "deferred is not evidence", version: "0"},
		{name: "untyped intent rejected", config: `{"observability_desired":"false"}`, invalid: true},
		{name: "untyped absence rejected", config: `{"hooks_verified_absent":"false"}`, invalid: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			// Tokens and fingerprints intentionally exist in every case: neither is
			// permission to generate a fresh observability package.
			connection := repo.PluginGithubConnection{PublishedHooksConfig: []byte(tc.config), MarketplaceTokenHash: pgtype.Text{String: "synthetic", Valid: true}, PublishedFingerprint: pgtype.Text{String: "historical", Valid: true}, PublishedHooksVersion: pgtype.Text{String: tc.version, Valid: tc.version != ""}}
			got, err := RecoveryObservabilityIntent(tc.setting, connection)
			if tc.invalid {
				require.Error(t, err)
				require.False(t, got.Valid)
				return
			}
			require.NoError(t, err)
			require.Equal(t, tc.want, got)
		})
	}
}
