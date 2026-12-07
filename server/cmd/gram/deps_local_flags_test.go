package gram

import (
	"log/slog"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/feature"
)

// TestNewLocalFeatureFlagsAcceptsRowsWithAndWithoutVariant pins the contract
// flags.csv relies on: the header names four columns while rows carry three
// or four, a three-column row still sets its boolean, and only a non-empty
// fourth column sets a variant.
func TestNewLocalFeatureFlagsAcceptsRowsWithAndWithoutVariant(t *testing.T) {
	t.Chdir(t.TempDir())
	wd, err := os.Getwd()
	require.NoError(t, err)
	path := filepath.Join(wd, "flags.csv")
	require.NoError(t, os.WriteFile(path, []byte(
		"distinct_id,flag,enabled,variant\n"+
			"org_three,gram-risk-llm-analyzer,true\n"+
			"org_four,gram-risk-llm-analyzer,true,shadow\n"+
			"# a comment line\n"+
			"org_empty,gram-risk-llm-analyzer,true,\n"+
			"org_off,gram-explore,false\n"+
			"org_no_pubsub,risk-enforcement-pubsub,false\n",
	), 0o600))

	flags := newLocalFeatureFlags(t.Context(), slog.New(slog.DiscardHandler), path)

	for _, tc := range []struct {
		distinctID string
		flag       feature.Flag
		enabled    bool
		variant    feature.Variant
	}{
		{distinctID: "org_three", flag: feature.FlagRiskLLMAnalyzer, enabled: true, variant: ""},
		{distinctID: "org_four", flag: feature.FlagRiskLLMAnalyzer, enabled: true, variant: feature.VariantRiskLLMShadow},
		{distinctID: "org_empty", flag: feature.FlagRiskLLMAnalyzer, enabled: true, variant: ""},
		{distinctID: "org_off", flag: feature.FlagExplore, enabled: false, variant: ""},
		{distinctID: "org_three", flag: feature.FlagRiskEnforcementPubsub, enabled: true, variant: ""},
		{distinctID: "org_no_pubsub", flag: feature.FlagRiskEnforcementPubsub, enabled: false, variant: ""},
	} {
		enabled, err := flags.IsFlagEnabled(t.Context(), tc.flag, tc.distinctID, nil)
		require.NoError(t, err, tc.distinctID)
		require.Equal(t, tc.enabled, enabled, tc.distinctID)
		variant, err := flags.FlagVariant(t.Context(), tc.flag, tc.distinctID, nil)
		require.NoError(t, err, tc.distinctID)
		require.Equal(t, tc.variant, variant, tc.distinctID)
	}
}

// TestNewLocalFeatureFlagsKeepsIdleKeyRevocationDryRunWhenTheFileFailsToLoad
// pins that a configured flags file that cannot load, which may have held the
// kill switch, or has a row that cannot be read, leaves idle API key
// revocation a dry run, while no file at all, or a file that loads without the
// switch, leaves it unset, so revocation runs.
func TestNewLocalFeatureFlagsKeepsIdleKeyRevocationDryRunWhenTheFileFailsToLoad(t *testing.T) {
	t.Chdir(t.TempDir())
	wd, err := os.Getwd()
	require.NoError(t, err)
	logger := slog.New(slog.DiscardHandler)

	missingFile := newLocalFeatureFlags(t.Context(), logger, filepath.Join(wd, "missing.csv"))
	enabled, err := missingFile.IsFlagEnabled(t.Context(), feature.FlagIdleAPIKeyRevocationDryRun, "org_any", nil)
	require.NoError(t, err)
	require.True(t, enabled)

	badRow := filepath.Join(wd, "bad-row.csv")
	require.NoError(t, os.WriteFile(badRow, []byte(
		"distinct_id,flag,enabled,variant\n"+
			"org_any,idle-api-key-revocation-dry-run,maybe\n",
	), 0o600))
	unreadableRow := newLocalFeatureFlags(t.Context(), logger, badRow)
	enabled, err = unreadableRow.IsFlagEnabled(t.Context(), feature.FlagIdleAPIKeyRevocationDryRun, "org_any", nil)
	require.NoError(t, err)
	require.True(t, enabled, "a row that cannot be read may have been the switch")

	// A valid "off" row for one organization must not outrank the wildcard
	// dry run that an unreadable row elsewhere in the file sets.
	offWithBadRow := filepath.Join(wd, "off-with-bad-row.csv")
	require.NoError(t, os.WriteFile(offWithBadRow, []byte(
		"distinct_id,flag,enabled,variant\n"+
			"org_any,idle-api-key-revocation-dry-run,false\n"+
			"org_other,gram-explore,true\n"+
			"org_other,idle-api-key-revocation-dry-run,maybe\n",
	), 0o600))
	partlyRead := newLocalFeatureFlags(t.Context(), logger, offWithBadRow)
	enabled, err = partlyRead.IsFlagEnabled(t.Context(), feature.FlagIdleAPIKeyRevocationDryRun, "org_any", nil)
	require.NoError(t, err)
	require.True(t, enabled, "an organization's off row is dropped when another row cannot be read")
	enabled, err = partlyRead.IsFlagEnabled(t.Context(), feature.FlagExplore, "org_other", nil)
	require.NoError(t, err)
	require.True(t, enabled, "valid rows for other flags still load")

	for name, content := range map[string]string{
		"a variant on the switch": "distinct_id,flag,enabled,variant\n" +
			"org_any,idle-api-key-revocation-dry-run,false,hold\n",
		"no header": "*,idle-api-key-revocation-dry-run,true\n" +
			"org_other,gram-explore,true\n",
		"a blank target on the switch": "distinct_id,flag,enabled\n" +
			",idle-api-key-revocation-dry-run,true\n",
		"a whitespace target on the switch": "distinct_id,flag,enabled\n" +
			"  ,idle-api-key-revocation-dry-run,true\n",
		"a padded wildcard on the switch": "distinct_id,flag,enabled\n" +
			"org_any,idle-api-key-revocation-dry-run,false\n" +
			"* ,idle-api-key-revocation-dry-run,true\n",
		"a padded organization on the switch": "distinct_id,flag,enabled\n" +
			" org_any,idle-api-key-revocation-dry-run,true\n",
		"a switch name with trailing whitespace": "distinct_id,flag,enabled\n" +
			"*,idle-api-key-revocation-dry-run ,true\n",
		"a switch name with leading whitespace": "distinct_id,flag,enabled\n" +
			"*, idle-api-key-revocation-dry-run,true\n",
		// Without a header row there is nothing to check the header against.
		"an empty file":        "",
		"a comments-only file": "# flags go here\n# distinct_id,flag,enabled\n",
	} {
		path := filepath.Join(wd, "invalid.csv")
		require.NoError(t, os.WriteFile(path, []byte(content), 0o600), name)
		flags := newLocalFeatureFlags(t.Context(), logger, path)
		enabled, err = flags.IsFlagEnabled(t.Context(), feature.FlagIdleAPIKeyRevocationDryRun, "org_any", nil)
		require.NoError(t, err, name)
		require.True(t, enabled, name)
	}

	cleanFile := filepath.Join(wd, "clean.csv")
	require.NoError(t, os.WriteFile(cleanFile, []byte(
		"distinct_id,flag,enabled,variant\n"+
			"org_any,gram-explore,true\n",
	), 0o600))
	loaded := newLocalFeatureFlags(t.Context(), logger, cleanFile)
	definition, err := loaded.HasFlagDefinition(t.Context(), feature.FlagIdleAPIKeyRevocationDryRun)
	require.NoError(t, err)
	require.False(t, definition.Defined, "a file that loads without the switch leaves it unset")

	headerOnly := filepath.Join(wd, "header-only.csv")
	require.NoError(t, os.WriteFile(headerOnly, []byte("distinct_id,flag,enabled\n"), 0o600))
	definition, err = newLocalFeatureFlags(t.Context(), logger, headerOnly).HasFlagDefinition(t.Context(), feature.FlagIdleAPIKeyRevocationDryRun)
	require.NoError(t, err)
	require.False(t, definition.Defined, "a file with only the header is a file with no flags")

	noFile := newLocalFeatureFlags(t.Context(), logger, "")
	definition, err = noFile.HasFlagDefinition(t.Context(), feature.FlagIdleAPIKeyRevocationDryRun)
	require.NoError(t, err)
	require.False(t, definition.Defined)
}
