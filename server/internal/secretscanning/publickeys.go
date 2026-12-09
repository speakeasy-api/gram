// Package secretscanning receives GitHub secret scanning partner alerts. GitHub
// finds strings that look like our API keys in public repositories and
// packages, and posts them here. Each alert is signed by GitHub; once the
// signature checks out, any live key it names is revoked.
//
// See https://docs.github.com/en/code-security/secret-scanning/secret-scanning-partnership-program/secret-scanning-partner-program
package secretscanning

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/speakeasy-api/gram/server/internal/guardian"
)

// GitHubPublicKeysURL lists the keys GitHub signs secret scanning alerts with.
const GitHubPublicKeysURL = "https://api.github.com/meta/public_keys/secret_scanning"

const (
	publicKeysFetchTimeout  = 10 * time.Second
	maxPublicKeysBodyBytes  = 1 << 20
	githubAPIVersionHeader  = "X-GitHub-Api-Version"
	githubAPIVersion        = "2022-11-28"
	githubJSONContentHeader = "application/vnd.github+json"
)

// PublicKey is one key GitHub may sign alerts with.
type PublicKey struct {
	ID  string
	Key *ecdsa.PublicKey
}

// KeySource fetches the current set of signing keys.
type KeySource interface {
	FetchPublicKeys(ctx context.Context) ([]PublicKey, error)
}

// GitHubKeySource fetches signing keys from GitHub's meta API. Client should
// come from the server's egress policy.
type GitHubKeySource struct {
	Client *guardian.HTTPClient
	URL    string
}

// NewGitHubKeySource returns a source that reads GitHubPublicKeysURL.
func NewGitHubKeySource(client *guardian.HTTPClient) *GitHubKeySource {
	return &GitHubKeySource{Client: client, URL: GitHubPublicKeysURL}
}

func (s *GitHubKeySource) FetchPublicKeys(ctx context.Context) ([]PublicKey, error) {
	ctx, cancel := context.WithTimeout(ctx, publicKeysFetchTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.URL, nil)
	if err != nil {
		return nil, fmt.Errorf("build public keys request: %w", err)
	}
	req.Header.Set("Accept", githubJSONContentHeader)
	req.Header.Set(githubAPIVersionHeader, githubAPIVersion)

	resp, err := s.Client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("fetch public keys: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("fetch public keys: unexpected status %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxPublicKeysBodyBytes))
	if err != nil {
		return nil, fmt.Errorf("read public keys: %w", err)
	}
	return ParsePublicKeys(body)
}

// ParsePublicKeys reads the meta API response. Entries that are not P-256
// ECDSA keys in PEM are skipped; at least one usable key is required.
func ParsePublicKeys(body []byte) ([]PublicKey, error) {
	var payload struct {
		PublicKeys []struct {
			KeyIdentifier string `json:"key_identifier"`
			Key           string `json:"key"`
		} `json:"public_keys"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return nil, fmt.Errorf("decode public keys: %w", err)
	}

	keys := make([]PublicKey, 0, len(payload.PublicKeys))
	for _, entry := range payload.PublicKeys {
		key, err := parseP256PublicKey(entry.Key)
		if entry.KeyIdentifier == "" || err != nil {
			continue
		}
		keys = append(keys, PublicKey{ID: entry.KeyIdentifier, Key: key})
	}
	if len(keys) == 0 {
		return nil, errors.New("decode public keys: no usable P-256 key")
	}
	return keys, nil
}

func parseP256PublicKey(encoded string) (*ecdsa.PublicKey, error) {
	block, _ := pem.Decode([]byte(encoded))
	if block == nil {
		return nil, errors.New("not PEM")
	}
	parsed, err := x509.ParsePKIXPublicKey(block.Bytes)
	if err != nil {
		return nil, fmt.Errorf("parse public key: %w", err)
	}
	key, ok := parsed.(*ecdsa.PublicKey)
	if !ok || key.Curve != elliptic.P256() {
		return nil, errors.New("not a P-256 ECDSA key")
	}
	return key, nil
}
