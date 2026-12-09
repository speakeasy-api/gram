package risk

import (
	"crypto/hkdf"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/speakeasy-api/gram/server/internal/inv"
)

// hkdfInfo is the application-specific context string mixed into HKDF when
// deriving per-tenant fingerprint keys. It domain-separates these keys from any
// other use of the same pepper.
const hkdfInfo = "gram/risk/fingerprint/tenant"

// derivedKeyBytes is the length of a key derived from the pepper, sized for HMAC-SHA256.
const derivedKeyBytes = 32

// minCurrentPepperBytes is the minimum length of the key that signs new
// fingerprints; an HMAC pepper shorter than this is guessable.
const minCurrentPepperBytes = 16

var (
	ErrInvalidFingerprintPepperJSON    = errors.New("invalid fingerprint pepper keyring json")
	ErrInvalidFingerprintPepperKeyRing = errors.New("invalid fingerprint pepper keyring")
	ErrFingerprintPepperKeyNotFound    = errors.New("fingerprint pepper key not found")
	ErrReservedKeyInfo                 = errors.New("info label is reserved for fingerprints")
)

type Fingerprinter struct {
	currentVersion string
	keys           map[string][]byte
}

// tenantedOptions holds the configurable behaviour for the tenanted
// fingerprinting methods.
type tenantedOptions struct {
	keyCache map[string][]byte
}

// TenantedOption customizes the behaviour of TenantedHS256 and
// TenantedHS256WithVersion.
type TenantedOption func(*tenantedOptions)

// WithKeyCache supplies a cache for per-tenant derived keys so that repeated
// fingerprinting under the same (version, tenant) pair does not re-run HKDF.
// The cache is keyed by version and tenant ID and is read from and written to
// by the tenanted fingerprinting methods. The caller owns the map and is
// responsible for its lifetime and any concurrency control; a fresh map scoped
// to a single batch is the typical usage.
func WithKeyCache(cache map[string][]byte) TenantedOption {
	return func(o *tenantedOptions) {
		o.keyCache = cache
	}
}

// EncodeFingerprint renders a fingerprint sum in the encoding stored on
// ClickHouse rows (unpadded base64url, matching the ingest writer).
func EncodeFingerprint(sum []byte) string {
	return base64.RawURLEncoding.EncodeToString(sum)
}

// Versions returns every pepper version in the keyring, sorted, for callers
// that must match fingerprints written under any historical pepper (e.g. the
// retroactive exclusion reconcile matching rows across rotations). A zero
// Fingerprinter returns nil, which such callers treat as "fingerprinting
// unavailable".
func (p Fingerprinter) Versions() []string {
	if len(p.keys) == 0 {
		return nil
	}
	versions := make([]string, 0, len(p.keys))
	for v := range p.keys {
		versions = append(versions, v)
	}
	slices.Sort(versions)
	return versions
}

func (p Fingerprinter) get(version string) ([]byte, error) {
	key, ok := p.keys[version]
	if !ok {
		return nil, fmt.Errorf("%s: %w", version, ErrFingerprintPepperKeyNotFound)
	}

	return key, nil
}

func (p Fingerprinter) HS256(message []byte) ([]byte, string, error) {
	inv.Require(
		"fingerprint pepper keyring",
		"current version is set", p.currentVersion != "",
		"current version exists in keys", func() bool {
			_, ok := p.keys[p.currentVersion]
			return ok
		},
	)

	s, err := p.HS256WithVersion(p.currentVersion, message)
	if err != nil {
		return nil, "", err
	}

	return s, p.currentVersion, nil
}

func (p Fingerprinter) HS256WithVersion(version string, message []byte) ([]byte, error) {
	key, err := p.get(version)
	if err != nil {
		return nil, err
	}

	mac := hmac.New(sha256.New, key)
	mac.Write(message)
	result := mac.Sum(nil)

	return result, nil
}

// TenantedHS256 fingerprints message under a per-tenant key derived from the
// current pepper version, so the same secret in two different tenants produces
// unrelated fingerprints (tenant isolation).
func (p Fingerprinter) TenantedHS256(tenantID string, message []byte, opts ...TenantedOption) ([]byte, string, error) {
	inv.Require(
		"fingerprint pepper keyring",
		"current version is set", p.currentVersion != "",
		"current version exists in keys", func() bool {
			_, ok := p.keys[p.currentVersion]
			return ok
		},
	)

	s, err := p.TenantedHS256WithVersion(p.currentVersion, tenantID, message, opts...)
	if err != nil {
		return nil, "", err
	}

	return s, p.currentVersion, nil
}

// TenantedHS256WithVersion is like HS256WithVersion but keys the HMAC with a
// per-tenant key instead of the raw pepper. See deriveKey for the derivation.
func (p Fingerprinter) TenantedHS256WithVersion(version string, tenantID string, message []byte, opts ...TenantedOption) ([]byte, error) {
	var o tenantedOptions
	for _, opt := range opts {
		opt(&o)
	}

	key, err := p.deriveKey(version, tenantID, o.keyCache)
	if err != nil {
		return nil, err
	}

	mac := hmac.New(sha256.New, key)
	mac.Write(message)
	result := mac.Sum(nil)

	return result, nil
}

// deriveKey derives a per-tenant 32-byte key from the pepper via HKDF, with the
// tenant ID as salt. Same pepper + same tenant always yields the same key, so
// fingerprints are stable; different tenants get independent keys, so the same
// secret in two tenants produces unrelated fingerprints (tenant isolation).
func (p Fingerprinter) deriveKey(version string, tenantID string, cache map[string][]byte) ([]byte, error) {
	cacheKey := version + "\x00" + tenantID
	if cache != nil {
		if key, ok := cache[cacheKey]; ok {
			return key, nil
		}
	}

	pepper, err := p.get(version)
	if err != nil {
		return nil, err
	}

	key, err := hkdf.Key(sha256.New, pepper, []byte(tenantID), hkdfInfo, derivedKeyBytes)
	if err != nil {
		return nil, fmt.Errorf("hkdf: %w", err)
	}

	if cache != nil {
		cache[cacheKey] = key
	}

	return key, nil
}

// DeriveCurrentKey derives a per-tenant key from the current pepper for another use of it. The
// info label keeps it cryptographically separate from fingerprints and from other uses, so the
// fingerprint label is refused. A zero Fingerprinter returns an error.
func (p Fingerprinter) DeriveCurrentKey(info, tenantID string) ([]byte, error) {
	return p.DeriveKey(p.currentVersion, info, tenantID)
}

// CurrentVersion returns the pepper version that keys new values, or "" for a zero Fingerprinter.
func (p Fingerprinter) CurrentVersion() string {
	return p.currentVersion
}

// DeriveKey is DeriveCurrentKey under a given pepper version, so values keyed before a rotation
// can still be matched.
func (p Fingerprinter) DeriveKey(version, info, tenantID string) ([]byte, error) {
	if info == hkdfInfo {
		return nil, ErrReservedKeyInfo
	}
	pepper, err := p.get(version)
	if err != nil {
		return nil, err
	}
	key, err := hkdf.Key(sha256.New, pepper, []byte(tenantID), info, derivedKeyBytes)
	if err != nil {
		return nil, fmt.Errorf("hkdf: %w", err)
	}
	return key, nil
}

// ParsePepperKeyRing parses a JSON payload containing the pepper keyring for
// fingerprinting risk findings. The expected format is:
//
//	{
//	  "current": "v2",
//	  "keys": {
//	    "v1": "base64-encoded-key-for-v1",
//	    "v2": "base64-encoded-key-for-v2"
//	  }
//	}
func ParsePepperKeyRing(jsonSecret []byte) (Fingerprinter, error) {
	var empty Fingerprinter

	type rawPepperKeyRing struct {
		CurrentVersion string            `json:"current"`
		Keys           map[string]string `json:"keys"`
	}

	var raw rawPepperKeyRing
	if err := json.Unmarshal(jsonSecret, &raw); err != nil {
		return empty, fmt.Errorf("%w: %w", ErrInvalidFingerprintPepperJSON, err)
	}

	keyring := Fingerprinter{
		currentVersion: raw.CurrentVersion,
		keys:           make(map[string][]byte, len(raw.Keys)),
	}

	for version, keyb64 := range raw.Keys {
		keyBytes, err := base64.StdEncoding.DecodeString(keyb64)
		if err != nil {
			return empty, fmt.Errorf("%w: failed to decode key for version %s: %w", ErrInvalidFingerprintPepperKeyRing, version, err)
		}
		keyring.keys[version] = keyBytes
	}

	if keyring.currentVersion == "" {
		return empty, fmt.Errorf("current version not set: %w", ErrInvalidFingerprintPepperKeyRing)
	}

	if _, ok := keyring.keys[keyring.currentVersion]; !ok {
		return empty, fmt.Errorf("current version %s not found in keys: %w", keyring.currentVersion, ErrInvalidFingerprintPepperKeyRing)
	}

	if len(keyring.keys) == 0 {
		return empty, fmt.Errorf("no keys found in keyring: %w", ErrInvalidFingerprintPepperKeyRing)
	}

	// Only the current key signs new fingerprints; retired keys may be any
	// length. Mirrors the pystreams keyring validation.
	if len(keyring.keys[keyring.currentVersion]) < minCurrentPepperBytes {
		return empty, fmt.Errorf("current pepper %s is %d bytes; minimum is %d: %w", keyring.currentVersion, len(keyring.keys[keyring.currentVersion]), minCurrentPepperBytes, ErrInvalidFingerprintPepperKeyRing)
	}

	return keyring, nil
}
