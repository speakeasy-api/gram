// Package contentmac hashes customer content under a per-organization secret key, so a stored
// hash still matches a repeat of the same content but cannot confirm a guess without the key.
// Use it wherever content would otherwise be stored as an unkeyed digest.
//
// A stored hash only matches while its pepper version stays in the keyring. Before retiring a
// version, let the rows hashed under it expire or rehash them under the current one.
package contentmac

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
)

// infoPrefix namespaces every purpose's key derivation, apart from other uses of the same pepper.
const infoPrefix = "gram/contentmac/"

// ErrUnavailable means no keyring is configured, so no keyed hash can be made.
var ErrUnavailable = errors.New("content mac keyring not configured")

// Keyring derives per-organization keys from a versioned server pepper. risk.Fingerprinter
// implements it; this package can't import risk, which many of its callers can't depend on.
type Keyring interface {
	// CurrentVersion is the version that keys new hashes, or "" when unconfigured.
	CurrentVersion() string

	// Versions lists every version in the keyring, for matching hashes made before a rotation.
	Versions() []string

	// DeriveKey derives the key for info and organizationID under version.
	DeriveKey(version, info, organizationID string) ([]byte, error)
}

// Hasher hashes content for one purpose. The zero Hasher returns ErrUnavailable.
type Hasher struct {
	keys Keyring
	info string
}

// New returns a Hasher whose keys are separate from every other purpose's.
func New(keys Keyring, purpose string) Hasher {
	return Hasher{keys: keys, info: infoPrefix + purpose}
}

// Sum hashes parts for organizationID under the current key, as "<version>:<hex>".
func (h Hasher) Sum(organizationID string, parts ...string) (string, error) {
	if h.keys == nil || h.keys.CurrentVersion() == "" {
		return "", ErrUnavailable
	}
	return h.sum(h.keys.CurrentVersion(), organizationID, parts)
}

// SumAll hashes parts under every key version, current first, so a lookup also finds
// hashes stored before the pepper rotated.
func (h Hasher) SumAll(organizationID string, parts ...string) ([]string, error) {
	current, err := h.Sum(organizationID, parts...)
	if err != nil {
		return nil, err
	}

	sums := []string{current}
	for _, version := range h.keys.Versions() {
		if version == h.keys.CurrentVersion() {
			continue
		}
		sum, err := h.sum(version, organizationID, parts)
		if err != nil {
			return nil, err
		}
		sums = append(sums, sum)
	}
	return sums, nil
}

func (h Hasher) sum(version, organizationID string, parts []string) (string, error) {
	if strings.TrimSpace(organizationID) == "" {
		return "", errors.New("content mac: organization id is required")
	}

	key, err := h.keys.DeriveKey(version, h.info, organizationID)
	if err != nil {
		return "", fmt.Errorf("derive content mac key: %w", err)
	}

	// Each part is length-prefixed so no two different part lists hash the same bytes.
	mac := hmac.New(sha256.New, key)
	for _, part := range parts {
		_, _ = mac.Write(binary.BigEndian.AppendUint64(nil, uint64(len(part))))
		_, _ = mac.Write([]byte(part))
	}
	return version + ":" + hex.EncodeToString(mac.Sum(nil)), nil
}
