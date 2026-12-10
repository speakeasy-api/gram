package feature_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/feature"
)

const testFeatureFlag feature.Flag = "test-feature"

func TestEvaluateFlagInMemory(t *testing.T) {
	t.Parallel()

	provider := &feature.InMemory{}
	provider.SetFlag(testFeatureFlag, "enabled", true)
	provider.SetFlag(testFeatureFlag, "disabled", false)

	enabled, err := feature.EvaluateFlag(t.Context(), provider, testFeatureFlag, "enabled", nil)
	require.NoError(t, err)
	require.Equal(t, feature.EvaluationEnabled, enabled)

	disabled, err := feature.EvaluateFlag(t.Context(), provider, testFeatureFlag, "disabled", nil)
	require.NoError(t, err)
	require.Equal(t, feature.EvaluationDisabled, disabled)

	missing, err := feature.EvaluateFlag(t.Context(), provider, testFeatureFlag, "missing", nil)
	require.NoError(t, err)
	require.Equal(t, feature.EvaluationIndeterminate, missing)
}

func TestInMemoryAnyDistinctIDFallback(t *testing.T) {
	t.Parallel()

	provider := &feature.InMemory{}
	provider.SetFlag(testFeatureFlag, feature.AnyDistinctID, true)
	provider.SetFlag(testFeatureFlag, "opted-out", false)

	enabled, err := provider.IsFlagEnabled(t.Context(), testFeatureFlag, "anyone", nil)
	require.NoError(t, err)
	require.True(t, enabled)

	evaluation, err := feature.EvaluateFlag(t.Context(), provider, testFeatureFlag, "anyone", nil)
	require.NoError(t, err)
	require.Equal(t, feature.EvaluationEnabled, evaluation)

	evaluation, err = feature.EvaluateFlag(t.Context(), provider, testFeatureFlag, "opted-out", nil)
	require.NoError(t, err)
	require.Equal(t, feature.EvaluationDisabled, evaluation)
}

func TestInMemoryHasFlagDefinition(t *testing.T) {
	t.Parallel()

	const otherFlag feature.Flag = "other-feature"
	const payloadFlag feature.Flag = "payload-feature"
	provider := &feature.InMemory{}
	provider.SetFlag(testFeatureFlag, "org-a", false)
	provider.SetFlagPayload(payloadFlag, "org-a", []byte(`{}`))

	for _, tc := range []struct {
		flag feature.Flag
		want bool
	}{
		{flag: testFeatureFlag, want: true},
		{flag: payloadFlag, want: true},
		{flag: otherFlag, want: false},
	} {
		definition, err := provider.HasFlagDefinition(t.Context(), tc.flag)
		require.NoError(t, err)
		require.False(t, definition.ConfirmedAt.IsZero(), "in-memory flags are always current")
		require.Equal(t, tc.want, definition.Defined, string(tc.flag))
	}
}

func TestEvaluateFlagLegacyProviderIsIndeterminate(t *testing.T) {
	t.Parallel()

	result, err := feature.EvaluateFlag(t.Context(), legacyProvider{}, testFeatureFlag, "organization", nil)
	require.NoError(t, err)
	require.Equal(t, feature.EvaluationIndeterminate, result)
}

type legacyProvider struct{}

func (legacyProvider) IsFlagEnabled(context.Context, feature.Flag, string, map[string]string) (bool, error) {
	return false, nil
}

func (legacyProvider) IsFlagEnabledLocal(context.Context, feature.Flag, string, map[string]string, map[string]string) (bool, error) {
	return false, nil
}

func (legacyProvider) FlagPayload(context.Context, feature.Flag, string, map[string]string) ([]byte, error) {
	return nil, nil
}

func TestOrgProjectGroups_OrgAndProject(t *testing.T) {
	t.Parallel()

	got := feature.OrgProjectGroups("speakeasy-team", "default")
	require.Equal(t, map[string]string{
		"organization": "speakeasy-team",
		"slug":         "speakeasy-team/default",
	}, got)
}

func TestOrgProjectGroups_OrgOnly(t *testing.T) {
	t.Parallel()

	got := feature.OrgProjectGroups("speakeasy-team", "")
	require.Equal(t, map[string]string{"organization": "speakeasy-team"}, got)
}

func TestOrgProjectGroups_NoOrgReturnsNil(t *testing.T) {
	t.Parallel()

	require.Nil(t, feature.OrgProjectGroups("", "default"))
	require.Nil(t, feature.OrgProjectGroups("", ""))
}

func TestFlagVariantLocal(t *testing.T) {
	t.Parallel()

	provider := &feature.InMemory{}
	provider.SetFlagVariant(testFeatureFlag, "organization", "treatment")

	variant, err := feature.FlagVariantLocal(t.Context(), provider, testFeatureFlag, "organization", nil, map[string]string{"harness": "codex"})
	require.NoError(t, err)
	require.Equal(t, feature.Variant("treatment"), variant)

	variant, err = feature.FlagVariantLocal(t.Context(), legacyProvider{}, testFeatureFlag, "organization", nil, nil)
	require.NoError(t, err)
	require.Empty(t, variant, "a provider without local variants serves no variant")

	variant, err = feature.FlagVariantLocal(t.Context(), nil, testFeatureFlag, "organization", nil, nil)
	require.NoError(t, err)
	require.Empty(t, variant)
}

func TestEvaluateFlagLocal(t *testing.T) {
	t.Parallel()

	provider := &feature.InMemory{}
	provider.SetFlag(testFeatureFlag, "on", true)
	provider.SetFlag(testFeatureFlag, "off", false)

	for distinctID, want := range map[string]feature.Evaluation{
		"on":    feature.EvaluationEnabled,
		"off":   feature.EvaluationDisabled,
		"unset": feature.EvaluationDisabled,
	} {
		result, err := feature.EvaluateFlagLocal(t.Context(), provider, testFeatureFlag, distinctID, nil, nil)
		require.NoError(t, err)
		require.Equal(t, want, result, distinctID)
	}

	result, err := feature.EvaluateFlagLocal(t.Context(), nil, testFeatureFlag, "organization", nil, nil)
	require.NoError(t, err)
	require.Equal(t, feature.EvaluationDisabled, result, "no provider configured is off")

	result, err = feature.EvaluateFlagLocal(t.Context(), legacyProvider{}, testFeatureFlag, "organization", nil, nil)
	require.NoError(t, err)
	require.Equal(t, feature.EvaluationIndeterminate, result, "a legacy false cannot be told from undecided")
}

// switchedOffFlags is a provider that configuration switched off.
type switchedOffFlags struct{ *feature.InMemory }

func (switchedOffFlags) FlagsSwitchedOff() bool { return true }

func TestFlagsSwitchedOff(t *testing.T) {
	t.Parallel()

	require.True(t, feature.FlagsSwitchedOff(nil), "no provider")
	require.True(t, feature.FlagsSwitchedOff(switchedOffFlags{InMemory: &feature.InMemory{}}))
	require.False(t, feature.FlagsSwitchedOff(&feature.InMemory{}), "in-memory flags are never switched off")
}
