package risk_test

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/contentmac"
	"github.com/speakeasy-api/gram/server/internal/contentmac/contentmactest"
	"github.com/speakeasy-api/gram/server/internal/risk"
)

func warnResult(t *testing.T, keys contentmac.Keyring, organizationID, text string) *risk.ScanResult {
	t.Helper()
	result := &risk.ScanResult{}
	_ = result.FingerprintCall(keys, organizationID, text)
	return result
}

func coworkFingerprint(t *testing.T, prompt string) string {
	t.Helper()
	result := warnResult(t, contentmactest.Keyring{}, "org", "scanned text")
	require.NoError(t, result.UseCoworkPromptFingerprint(prompt))
	return result.CallFingerprint
}

func TestCoworkPromptCallFingerprintMasksSendTime(t *testing.T) {
	t.Parallel()

	sentAt := func(minute string) string {
		return "<system-reminder>The user's timezone is Europe/London. Message sent at Thu 2026-11-12 13:" + minute + " local time.</system-reminder>\nSort Priya Okafor 731-52-8806"
	}
	require.Equal(t, coworkFingerprint(t, sentAt("36")), coworkFingerprint(t, sentAt("37")), "only the send minute differs")
	require.NotEqual(t, coworkFingerprint(t, sentAt("36")), coworkFingerprint(t, sentAt("36")+" and 284-19-6637"), "a different prompt is a different call")

	inReminder := func(id string) string {
		return "<system-reminder>Payroll " + id + "</system-reminder>\nSort Priya Okafor"
	}
	require.NotEqual(t, coworkFingerprint(t, inReminder("731-52-8806")), coworkFingerprint(t, inReminder("284-19-6637")), "other reminder text still counts")

	plain := "Sort Priya Okafor 731-52-8806"
	require.Equal(t, warnResult(t, contentmactest.Keyring{}, "org", plain).CallFingerprint, coworkFingerprint(t, plain), "a prompt without a send time hashes as typed")
}

func TestWarnCallFingerprintIsKeyedPerOrganization(t *testing.T) {
	t.Parallel()

	text := "rm -rf /srv/payroll"
	result := warnResult(t, contentmactest.Keyring{}, "org", text)
	require.True(t, strings.HasPrefix(result.CallFingerprint, "v2:"), "stored under the current pepper version")
	require.NotEqual(t, result.CallFingerprint, warnResult(t, contentmactest.Keyring{}, "other-org", text).CallFingerprint)

	sum := sha256.Sum256([]byte(text))
	legacy := hex.EncodeToString(sum[:])
	require.NotContains(t, result.CallFingerprint, legacy, "the stored value is not the unkeyed digest")

	matches := result.CallFingerprintMatches()
	require.Len(t, matches, 3)
	require.Equal(t, result.CallFingerprint, matches[0])
	require.True(t, strings.HasPrefix(matches[1], "v1:"), "older pepper versions still match")
	require.Equal(t, legacy, matches[2], "challenges recorded before the switch still match")
}

func TestWarnCallFingerprintFailsClosedWithoutKeyring(t *testing.T) {
	t.Parallel()

	result := &risk.ScanResult{Action: "warn"}
	require.True(t, result.IsWarnChallenge())
	require.ErrorIs(t, result.FingerprintCall(nil, "org", "rm -rf /"), contentmac.ErrUnavailable)
	require.False(t, result.IsWarnChallenge(), "an unkeyed warn offers no acknowledgement link and blocks instead")
	require.True(t, strings.HasPrefix(result.CallFingerprint, "unkeyed:"), "never empty: an empty fingerprint would match any call to the tool")

	again := &risk.ScanResult{}
	_ = again.FingerprintCall(nil, "org", "rm -rf /")
	require.NotEqual(t, result.CallFingerprint, again.CallFingerprint, "an identical retry cannot match, so the warning is never acknowledged")
	require.Equal(t, []string{result.CallFingerprint}, result.CallFingerprintMatches())
}
