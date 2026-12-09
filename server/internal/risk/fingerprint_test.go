package risk_test

import (
	"crypto/hkdf"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/risk"
)

// hkdfInfo mirrors the unexported constant in the risk package. Duplicating it
// here keeps the test black-box while pinning the exact derivation contract: a
// change to the production info string must be reflected here (and would change
// every fingerprint), which is the intended tripwire.
const hkdfInfo = "gram/risk/fingerprint/tenant"

// keyRingJSON builds the JSON payload ParsePepperKeyRing expects. Keys are
// supplied as raw bytes and base64-encoded here so tests can recompute the
// expected HMAC from the same material.
func keyRingJSON(t *testing.T, current string, keys map[string][]byte) []byte {
	t.Helper()
	encKeys := make(map[string]string, len(keys))
	for v, k := range keys {
		encKeys[v] = base64.StdEncoding.EncodeToString(k)
	}
	raw, err := json.Marshal(map[string]any{"current": current, "keys": encKeys})
	require.NoError(t, err)
	return raw
}

func wantHMAC(key, message []byte) []byte {
	mac := hmac.New(sha256.New, key)
	mac.Write(message)
	return mac.Sum(nil)
}

// wantTenantedHMAC recomputes the expected tenant-scoped MAC: derive a
// per-tenant key from the pepper via HKDF (tenant ID as salt), then HMAC.
func wantTenantedHMAC(t *testing.T, pepper []byte, tenantID string, message []byte) []byte {
	t.Helper()
	key, err := hkdf.Key(sha256.New, pepper, []byte(tenantID), hkdfInfo, 32)
	require.NoError(t, err)
	return wantHMAC(key, message)
}

func TestParsePepperKeyRing_Valid(t *testing.T) {
	t.Parallel()

	keyV1 := []byte("key-material-for-v1")
	keyV2 := []byte("key-material-for-v2")
	payload := keyRingJSON(t, "v2", map[string][]byte{"v1": keyV1, "v2": keyV2})

	fp, err := risk.ParsePepperKeyRing(payload)
	require.NoError(t, err)

	msg := []byte("fingerprint me")

	// HS256 uses the current version (v2) and reports which version it used.
	got, version, err := fp.HS256(msg)
	require.NoError(t, err)
	assert.Equal(t, wantHMAC(keyV2, msg), got)
	assert.Equal(t, "v2", version)

	// HS256WithVersion can reach an older key.
	gotV1, err := fp.HS256WithVersion("v1", msg)
	require.NoError(t, err)
	assert.Equal(t, wantHMAC(keyV1, msg), gotV1)

	// Different keys must produce different MACs.
	assert.NotEqual(t, got, gotV1)
}

func TestParsePepperKeyRing_Errors(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		payload []byte
		wantErr error
	}{
		{
			name:    "invalid json",
			payload: []byte("{not json"),
			wantErr: risk.ErrInvalidFingerprintPepperJSON,
		},
		{
			name:    "non-base64 key",
			payload: []byte(`{"current":"v1","keys":{"v1":"not valid base64!"}}`),
			wantErr: risk.ErrInvalidFingerprintPepperKeyRing,
		},
		{
			name:    "missing current version",
			payload: []byte(`{"keys":{"v1":"AAEC"}}`),
			wantErr: risk.ErrInvalidFingerprintPepperKeyRing,
		},
		{
			name:    "current version not in keys",
			payload: []byte(`{"current":"v9","keys":{"v1":"00112233"}}`),
			wantErr: risk.ErrInvalidFingerprintPepperKeyRing,
		},
		{
			name:    "current pepper shorter than 16 bytes",
			payload: []byte(`{"current":"v1","keys":{"v1":"c2hvcnQ="}}`),
			wantErr: risk.ErrInvalidFingerprintPepperKeyRing,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			_, err := risk.ParsePepperKeyRing(tt.payload)
			require.Error(t, err)
			assert.ErrorIs(t, err, tt.wantErr)
		})
	}
}

func TestFingerprinter_HS256WithVersion_UnknownVersion(t *testing.T) {
	t.Parallel()

	payload := keyRingJSON(t, "v1", map[string][]byte{"v1": []byte("key-material-for-v1")})
	fp, err := risk.ParsePepperKeyRing(payload)
	require.NoError(t, err)

	_, err = fp.HS256WithVersion("does-not-exist", []byte("msg"))
	require.Error(t, err)
	assert.ErrorIs(t, err, risk.ErrFingerprintPepperKeyNotFound)
}

func TestFingerprinter_HS256_PanicsWithoutCurrentVersion(t *testing.T) {
	t.Parallel()

	// A zero-value Fingerprinter has no current version configured; HS256
	// asserts the keyring is usable and must panic rather than silently
	// produce an unkeyed hash.
	var fp risk.Fingerprinter
	assert.Panics(t, func() {
		_, _, _ = fp.HS256([]byte("msg"))
	})
}

func TestFingerprinter_TenantedHS256(t *testing.T) {
	t.Parallel()

	keyV1 := []byte("key-material-for-v1")
	keyV2 := []byte("key-material-for-v2")
	payload := keyRingJSON(t, "v2", map[string][]byte{"v1": keyV1, "v2": keyV2})

	fp, err := risk.ParsePepperKeyRing(payload)
	require.NoError(t, err)

	msg := []byte("fingerprint me")

	// TenantedHS256 uses the current version (v2), derives a per-tenant key, and
	// reports the version it used.
	got, version, err := fp.TenantedHS256("tenant-a", msg)
	require.NoError(t, err)
	assert.Equal(t, wantTenantedHMAC(t, keyV2, "tenant-a", msg), got)
	assert.Equal(t, "v2", version)

	// Stable: same tenant + same message + same version is deterministic.
	again, _, err := fp.TenantedHS256("tenant-a", msg)
	require.NoError(t, err)
	assert.Equal(t, got, again)

	// Tenant isolation: the same secret under a different tenant must produce
	// an unrelated fingerprint.
	otherTenant, _, err := fp.TenantedHS256("tenant-b", msg)
	require.NoError(t, err)
	assert.NotEqual(t, got, otherTenant)

	// Tenant scoping must change the MAC versus the un-tenanted HS256.
	plain, _, err := fp.HS256(msg)
	require.NoError(t, err)
	assert.NotEqual(t, plain, got)

	// TenantedHS256WithVersion can reach an older pepper version, and that
	// produces a different fingerprint than the current version.
	gotV1, err := fp.TenantedHS256WithVersion("v1", "tenant-a", msg)
	require.NoError(t, err)
	assert.Equal(t, wantTenantedHMAC(t, keyV1, "tenant-a", msg), gotV1)
	assert.NotEqual(t, got, gotV1)
}

func TestFingerprinter_TenantedHS256_WithKeyCache(t *testing.T) {
	t.Parallel()

	keyV1 := []byte("key-material-for-v1")
	keyV2 := []byte("key-material-for-v2")
	payload := keyRingJSON(t, "v2", map[string][]byte{"v1": keyV1, "v2": keyV2})

	fp, err := risk.ParsePepperKeyRing(payload)
	require.NoError(t, err)

	msg := []byte("fingerprint me")
	cache := make(map[string][]byte)

	// A cached run must match the un-cached fingerprint exactly.
	uncached, _, err := fp.TenantedHS256("tenant-a", msg)
	require.NoError(t, err)

	cached, version, err := fp.TenantedHS256("tenant-a", msg, risk.WithKeyCache(cache))
	require.NoError(t, err)
	assert.Equal(t, "v2", version)
	assert.Equal(t, uncached, cached)

	// The derived key is now memoized for (version, tenant) and reused on the
	// next call without re-running HKDF.
	require.Len(t, cache, 1)

	again, _, err := fp.TenantedHS256("tenant-a", msg, risk.WithKeyCache(cache))
	require.NoError(t, err)
	assert.Equal(t, cached, again)
	require.Len(t, cache, 1)

	// Distinct tenants and distinct versions each get their own cache entry.
	_, _, err = fp.TenantedHS256("tenant-b", msg, risk.WithKeyCache(cache))
	require.NoError(t, err)
	_, err = fp.TenantedHS256WithVersion("v1", "tenant-a", msg, risk.WithKeyCache(cache))
	require.NoError(t, err)
	require.Len(t, cache, 3)
}

func TestFingerprinter_TenantedHS256WithVersion_UnknownVersion(t *testing.T) {
	t.Parallel()

	payload := keyRingJSON(t, "v1", map[string][]byte{"v1": []byte("key-material-for-v1")})
	fp, err := risk.ParsePepperKeyRing(payload)
	require.NoError(t, err)

	_, err = fp.TenantedHS256WithVersion("does-not-exist", "tenant-a", []byte("msg"))
	require.Error(t, err)
	assert.ErrorIs(t, err, risk.ErrFingerprintPepperKeyNotFound)
}

func TestFingerprinter_TenantedHS256_PanicsWithoutCurrentVersion(t *testing.T) {
	t.Parallel()

	// As with HS256, a zero-value Fingerprinter must panic rather than derive a
	// key from an empty pepper.
	var fp risk.Fingerprinter
	assert.Panics(t, func() {
		_, _, _ = fp.TenantedHS256("tenant-a", []byte("msg"))
	})
}

func TestFingerprinter_Versions(t *testing.T) {
	t.Parallel()

	// Zero value: no keyring -> nil, the "fingerprinting unavailable" signal.
	var zero risk.Fingerprinter
	require.Nil(t, zero.Versions())

	fp, err := risk.ParsePepperKeyRing(keyRingJSON(t, "v2", map[string][]byte{
		"v2": []byte("current-pepper-key-material-0002"),
		"v1": []byte("retired-pepper-key-material-0001"),
	}))
	require.NoError(t, err)
	require.Equal(t, []string{"v1", "v2"}, fp.Versions())
}

func TestDeriveCurrentKey_IsSeparatePerPurposeAndTenant(t *testing.T) {
	t.Parallel()

	ring, err := risk.ParsePepperKeyRing([]byte(`{"current":"v1","keys":{"v1":"` + base64.StdEncoding.EncodeToString([]byte("0123456789abcdef0123456789abcdef")) + `"}}`))
	require.NoError(t, err)

	key, err := ring.DeriveCurrentKey("gram/connection/device", "org-a")
	require.NoError(t, err)
	require.Len(t, key, 32)

	same, err := ring.DeriveCurrentKey("gram/connection/device", "org-a")
	require.NoError(t, err)
	require.Equal(t, key, same, "stable until the pepper rotates")

	otherTenant, err := ring.DeriveCurrentKey("gram/connection/device", "org-b")
	require.NoError(t, err)
	require.NotEqual(t, key, otherTenant)

	otherPurpose, err := ring.DeriveCurrentKey("gram/risk/fingerprint/tenant-other", "org-a")
	require.NoError(t, err)
	require.NotEqual(t, key, otherPurpose)
}

// DeriveKey reaches a retired version, and under the current one matches DeriveCurrentKey.
func TestDeriveKey_ByVersion(t *testing.T) {
	t.Parallel()

	ring, err := risk.ParsePepperKeyRing(keyRingJSON(t, "v2", map[string][]byte{
		"v2": []byte("current-pepper-key-material-0002"),
		"v1": []byte("retired-pepper-key-material-0001"),
	}))
	require.NoError(t, err)
	require.Equal(t, "v2", ring.CurrentVersion())

	current, err := ring.DeriveCurrentKey("gram/test", "org-a")
	require.NoError(t, err)
	v2, err := ring.DeriveKey("v2", "gram/test", "org-a")
	require.NoError(t, err)
	require.Equal(t, current, v2)

	v1, err := ring.DeriveKey("v1", "gram/test", "org-a")
	require.NoError(t, err)
	require.NotEqual(t, v2, v1)

	_, err = ring.DeriveKey("v3", "gram/test", "org-a")
	require.ErrorIs(t, err, risk.ErrFingerprintPepperKeyNotFound)
}

// A process with no keyring gets an error, never a panic, so its device key stays empty.
func TestDeriveCurrentKey_ZeroFingerprinterErrors(t *testing.T) {
	t.Parallel()

	var ring risk.Fingerprinter
	_, err := ring.DeriveCurrentKey("gram/connection/device", "org-a")
	require.Error(t, err)
}

// The fingerprint key must never come back through this path.
func TestDeriveCurrentKey_RefusesTheFingerprintLabel(t *testing.T) {
	t.Parallel()

	ring, err := risk.ParsePepperKeyRing([]byte(`{"current":"v1","keys":{"v1":"` + base64.StdEncoding.EncodeToString([]byte("0123456789abcdef0123456789abcdef")) + `"}}`))
	require.NoError(t, err)

	key, err := ring.DeriveCurrentKey("gram/risk/fingerprint/tenant", "org-a")
	require.ErrorIs(t, err, risk.ErrReservedKeyInfo)
	require.Nil(t, key)
}
