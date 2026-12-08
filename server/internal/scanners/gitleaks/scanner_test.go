package gitleaks_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/scanners"
	"github.com/speakeasy-api/gram/server/internal/scanners/gitleaks"
)

func TestPrime(t *testing.T) {
	t.Parallel()
	s := gitleaks.NewScanner()
	// Prime materializes a detector up front; a successful call means the
	// first scan is warm and any init failure surfaces here at startup.
	require.NoError(t, s.Prime())
	// Priming again warms an extra slot (not a no-op) and still succeeds; the
	// scanner remains usable afterward.
	require.NoError(t, s.Prime())
	result, err := s.Scan(t.Context(), "hello world, this is a normal message")
	require.NoError(t, err)
	assert.Empty(t, result.Findings)
}

func TestScan_NoSecrets(t *testing.T) {
	t.Parallel()
	result, err := gitleaks.NewScanner().Scan(t.Context(), "hello world, this is a normal message")
	require.NoError(t, err)
	assert.Empty(t, result.Findings)
	require.True(t, result.Completed)
	require.Positive(t, result.STokens)
}

func TestScan_DetectsAWSKey(t *testing.T) {
	t.Parallel()
	// The access key id anchors detection but is not reported on its own; the
	// secret access key is the flagged finding. ("EXAMPLE" values are globally
	// allowlisted by gitleaks, so the fixtures avoid them.)
	content := `AccessKeyId: ` + fakeAccessKeyID + `, SecretAccessKey: ` + fakeSecret
	result, err := gitleaks.NewScanner().Scan(t.Context(), content)
	require.NoError(t, err)
	assert.NotEmpty(t, result.Findings, "expected at least one finding for AWS credentials")
	for _, f := range result.Findings {
		assert.NotEmpty(t, f.RuleID)
		assert.NotEmpty(t, f.Description)
		assert.NotEqual(t, gitleaks.AccessKeyIDRuleID, f.RuleID,
			"the access key id must not be reported as a finding")
	}
}

func TestScan_DetectsGitHubToken(t *testing.T) {
	t.Parallel()
	content := `export GITHUB_TOKEN=ghp_R2D2C3POLuk3Skywalker1234567890abXyZ`
	result, err := gitleaks.NewScanner().Scan(t.Context(), content)
	require.NoError(t, err)
	assert.NotEmpty(t, result.Findings, "expected at least one finding for GitHub token")
}

func TestScan_EmptyContent(t *testing.T) {
	t.Parallel()
	result, err := gitleaks.NewScanner().Scan(t.Context(), "")
	require.NoError(t, err)
	assert.Empty(t, result.Findings)
	require.True(t, result.Completed)
	require.Zero(t, result.STokens)
}

type expectedFinding struct {
	rule  string
	value string
}

// TestScan_BytePositions verifies the line/column-to-byte-offset conversion
// lines up with actual gitleaks output: the reported StartPos:EndPos slice of
// the content must equal the finding's Match. Byte-position conversion is also
// unit-tested directly via lineColToBytePos.
func TestScan_BytePositions(t *testing.T) {
	t.Parallel()
	testCases := []struct {
		name     string
		content  string
		expected []expectedFinding
	}{
		{
			// The AWS pair rule needs an access key id near the secret.
			name:     "AWS credentials",
			content:  "AWS_ACCESS_KEY_ID=ASIAZ2XY3WNBQR5TUVWX\nAWS_SECRET_ACCESS_KEY=wJalrXUtnFEMIbKp7MDoRZfiCYqTvHgNsQ8xLcWd",
			expected: []expectedFinding{{rule: "secret.aws_secret_access_key", value: "wJalrXUtnFEMIbKp7MDoRZfiCYqTvHgNsQ8xLcWd"}},
		},
		{
			// Disjoint values, so one finding cannot satisfy both.
			name: "Multiple secrets",
			content: `export API_KEY=Kc1Hd9Fs3Gw5Jy0PaQeRtYuIoZq8Lr2Vx
GITHUB_TOKEN=ghp_R2D2C3POLuk3Skywalker1234567890abXyZ`,
			expected: []expectedFinding{
				{rule: "secret.generic_api_key", value: "Kc1Hd9Fs3Gw5Jy0PaQeRtYuIoZq8Lr2Vx"},
				{rule: "secret.github_pat", value: "ghp_R2D2C3POLuk3Skywalker1234567890abXyZ"},
			},
		},
		{
			// Secret on a line after the first: exercises the newline column
			// accounting. Before lineColToBytePos matched gitleaks' "first byte
			// after a newline is column 2" rule, the extracted span dropped the
			// leading byte of the token (and the Equal assertion below failed).
			name:     "secret after newline",
			content:  "clean first line here\nexport GITHUB_TOKEN=ghp_R2D2C3POLuk3Skywalker1234567890abXyZ",
			expected: []expectedFinding{{rule: "secret.github_pat", value: "ghp_R2D2C3POLuk3Skywalker1234567890abXyZ"}},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			result, err := gitleaks.NewScanner().Scan(t.Context(), tc.content)
			require.NoError(t, err)

			// For each finding, verify we can extract the correct match using byte positions
			for _, finding := range result.Findings {
				if finding.StartPos < 0 || finding.EndPos > len(tc.content) {
					t.Errorf("Invalid byte positions: start=%d, end=%d, content_len=%d",
						finding.StartPos, finding.EndPos, len(tc.content))
					continue
				}

				extracted := tc.content[finding.StartPos:finding.EndPos]
				assert.Equal(t, finding.Match, extracted,
					"Byte positions should extract the exact match")

				// Verify the match corresponds to one of the expected secrets.
				// gitleaks may report a superset of the secret value (e.g. it
				// includes the "API_KEY=" assignment prefix), so we require the
				// full expected secret to appear within the match rather than an
				// exact equality. We deliberately do not accept the match being a
				// substring of an expected secret: that reverse direction would
				// let a partial hit like "KEY" pass against "EXAMPLEKEY" and mask
				// a false positive.
				found := slices.ContainsFunc(tc.expected, func(e expectedFinding) bool {
					return strings.Contains(extracted, e.value)
				})
				assert.True(t, found,
					"Extracted match '%s' should be in expected matches", extracted)
			}

			// Every expected secret must be reported by its rule at its exact
			// source range, so a fixture that no rule catches cannot pass
			// without checking any offsets.
			for _, e := range tc.expected {
				start := strings.Index(tc.content, e.value)
				require.Equal(t, start, strings.LastIndex(tc.content, e.value), "fixture value %q must occur once", e.value)
				assert.True(t, slices.ContainsFunc(result.Findings, func(f scanners.Finding) bool {
					return f.RuleID == e.rule && f.StartPos == start && f.EndPos == start+len(e.value)
				}), "expected %s at [%d,%d) for %q", e.rule, start, start+len(e.value), e.value)
			}
		})
	}
}
