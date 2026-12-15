package risk

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"slices"
	"strings"

	"github.com/google/uuid"

	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/contentmac"
)

// warnCallPurpose separates warn call fingerprint keys from every other content MAC purpose.
const warnCallPurpose = "risk/warn-call"

// unkeyedCallFingerprintPrefix marks a fingerprint made without a keyring. Its
// random suffix matches no retry, so the warn can't be acknowledged: it fails closed.
const unkeyedCallFingerprintPrefix = "unkeyed:"

// callMatch keeps the organization's keys with a warn result, so the hooks layer
// can re-key the call (UseCoworkPromptFingerprint) without its own keyring.
type callMatch struct {
	keys           contentmac.Hasher
	organizationID string
	matches        []string
}

// SetCallKeys sets the keyring that keys warn call fingerprints per organization.
// Without one, warn acknowledgements never match and every warn stays a challenge.
func (s *Scanner) SetCallKeys(keys contentmac.Keyring) {
	s.callKeys = keys
}

func (s *Scanner) setCallFingerprint(ctx context.Context, result *ScanResult, organizationID, text string) {
	if err := result.FingerprintCall(s.callKeys, organizationID, text); err != nil {
		s.logger.ErrorContext(ctx, "warn call fingerprint unavailable; the warning cannot be acknowledged", attr.SlogError(err), attr.SlogOrganizationID(organizationID))
	}
}

// FingerprintCall scopes a warn result to the concrete call text, keyed for
// organizationID. On error the result carries a fingerprint no retry matches.
func (r *ScanResult) FingerprintCall(keys contentmac.Keyring, organizationID, text string) error {
	r.callMatch = &callMatch{keys: contentmac.New(keys, warnCallPurpose), organizationID: organizationID, matches: nil}
	return r.fingerprintCall(text)
}

// fingerprintCall sets CallFingerprint to the keyed hash of text, and the matches
// to its hash under every pepper version plus the legacy unkeyed digest, which
// challenges recorded before DNO-1664 carry until they are cleared.
func (r *ScanResult) fingerprintCall(text string) error {
	sums, err := r.callMatch.keys.SumAll(r.callMatch.organizationID, text)
	if err != nil {
		r.CallFingerprint = unkeyedCallFingerprintPrefix + uuid.NewString()
		r.callMatch.matches = []string{r.CallFingerprint}
		return fmt.Errorf("key warn call fingerprint: %w", err)
	}
	r.CallFingerprint = sums[0]
	r.callMatch.matches = slices.Concat(sums, []string{legacyCallFingerprint(text)})
	return nil
}

// callFingerprintUnavailable reports a warn that could not be keyed. No retry
// can match it, so it is not offered as a challenge and blocks instead.
func (r *ScanResult) callFingerprintUnavailable() bool {
	return strings.HasPrefix(r.CallFingerprint, unkeyedCallFingerprintPrefix)
}

// CallFingerprintMatches lists every stored challenge fingerprint that matches
// this call. It is empty only when the result has no fingerprint.
func (r *ScanResult) CallFingerprintMatches() []string {
	if r == nil || r.CallFingerprint == "" {
		return nil
	}
	if r.callMatch == nil {
		return []string{r.CallFingerprint}
	}
	return r.callMatch.matches
}

// UseCoworkPromptFingerprint re-keys a warn result for a prompt typed in Claude
// Cowork. Cowork puts the minute the message was sent in a reminder before the
// prompt, so that one sentence is masked: the same prompt sent again a minute
// later must still match its challenge. Everything else, reminders included,
// still counts. A result without a fingerprint is left as it is.
func (r *ScanResult) UseCoworkPromptFingerprint(prompt string) error {
	if r == nil || r.callMatch == nil || r.CallFingerprint == "" {
		return nil
	}
	return r.fingerprintCall(coworkSendTime.ReplaceAllString(prompt, "Message sent at <time>."))
}

// legacyCallFingerprint is the unkeyed SHA-256 (hex) that challenges stored
// before DNO-1664. It is only compared, never stored.
func legacyCallFingerprint(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])
}
