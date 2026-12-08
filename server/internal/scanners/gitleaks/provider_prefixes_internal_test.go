package gitleaks

import (
	"regexp"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/zricethezav/gitleaks/v8/config"
)

func TestProviderFormats_ReadsBuiltinRules(t *testing.T) {
	t.Parallel()
	cfgs, err := effectiveConfigs()
	require.NoError(t, err)

	var prefixes []string
	for _, p := range cfgs.providers {
		prefixes = append(prefixes, p.prefixes...)
	}
	for _, want := range []string{"sk_test_", "rk_live_", "ghp_", "github_pat_", "glpat-", "xoxb-", "npm_", "sk-ant-api03-"} {
		require.Contains(t, prefixes, want)
	}
	for _, skipped := range []string{"gh", "sk", "AKIA", "ASIA"} {
		require.NotContains(t, prefixes, skipped, "too short, or from a rule that never reports")
	}

	lookalike := func(v string) bool { return providerLookalike(v, cfgs.providers) }
	require.True(t, lookalike("sk_test_DEMO_KEY_Zq8Lr2Vx6Tn4"), "Stripe prefix without Stripe's format")
	require.False(t, lookalike("sk_test_Zq8Lr2Vx6Tn4Mb7Kc1Hd9F"), "a real Stripe-format key keeps its generic finding")
	require.False(t, lookalike("npm_Zq8Lr2Vx6Tn4Mb7Kc1Hd9Fs3Gw5Jy0PaQeRt"), "a real npm-format key keeps its generic finding")
	require.True(t, lookalike("NPM_DEMO_TOKEN_1234"), "case-insensitive rules stay case-insensitive")
	require.False(t, lookalike("Zq8Lr2Vx6Tn4Mb7Kc1Hd9F"))
}

func TestProviderFormats_OnlyLeadingSecrets(t *testing.T) {
	t.Parallel()
	rule := func(id, pattern string, group int) config.Rule {
		return config.Rule{RuleID: id, Regex: regexp.MustCompile(pattern), SecretGroup: group}
	}
	anchor := rule("anchor", `\b(ANCR[A-Z0-9]{16})\b`, 1)
	anchor.SkipReport = true
	rules := map[string]config.Rule{
		"prefixed":          rule("prefixed", `\b((?:sk|rk)_live_[a-z0-9]{20})\b`, 1),
		"whole match":       rule("whole match", `acme-[a-z0-9]{20}`, 0),
		"label anchored":    rule("label anchored", `api_key\s*=\s*(test_[a-z0-9]{20})`, 1),
		"wide class":        rule("wide class", `\b([a-z]{4}_[a-z0-9]{20})`, 1),
		"anchor":            anchor,
		genericAPIKeyRuleID: rule(genericAPIKeyRuleID, `(zzzz_[a-z0-9]{20})`, 1),
	}

	var prefixes []string
	for _, p := range providerFormats(rules) {
		prefixes = append(prefixes, p.prefixes...)
	}
	require.ElementsMatch(t, []string{"rk_live_", "sk_live_", "acme-"}, prefixes)
}
