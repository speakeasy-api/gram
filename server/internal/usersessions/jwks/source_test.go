package jwks

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/oauthwire"
)

func TestNewRemoteSource_Accepted(t *testing.T) {
	t.Parallel()

	source, err := NewRemoteSource("https://chatgpt.com/oauth/jwks.json")
	require.NoError(t, err)
	require.Equal(t, "https://chatgpt.com/oauth/jwks.json", source.CacheKey())
}

func TestNewRemoteSource_NoOriginRule(t *testing.T) {
	t.Parallel()

	// Deliberately no origin relationship is required between a jwks_uri and
	// whoever published it: RFC 7591 and RFC 8414 constrain the URL only to
	// the https scheme, and real deployments cross hosts (Google publishes
	// issuer accounts.google.com with a jwks_uri on www.googleapis.com).
	source, err := NewRemoteSource("https://www.googleapis.com/oauth2/v3/certs")
	require.NoError(t, err)
	require.Equal(t, "https://www.googleapis.com/oauth2/v3/certs", source.CacheKey())
}

// NewRemoteSource and ValidateURI are checked against one list, so the
// registration-time answer and the resolve-time answer cannot drift apart: a
// jwks_uri that passes registration must not fail to resolve later for a
// reason registration could have caught.
func TestNewRemoteSource_InvalidURIRejected(t *testing.T) {
	t.Parallel()

	for _, uri := range []string{
		"",
		"http://example.com/jwks.json",
		"https://example.com/jwks.json#frag",
		"https://user:pass@example.com/jwks.json",
		"https://user@example.com/jwks.json",
		"https://",
		"https://:443/jwks.json",
		"https://example.com/" + strings.Repeat("a", maxJWKSURILength),
	} {
		_, err := NewRemoteSource(uri)
		require.Error(t, err, "jwks_uri %q should be rejected", uri)
		require.Error(t, ValidateURI(uri), "ValidateURI must agree that %q is rejected", uri)
	}

	for _, uri := range []string{
		"https://chatgpt.com/oauth/jwks.json",
		"https://example.com/.well-known/jwks.json?v=2",
		"https://example.com:8443/jwks.json",
	} {
		_, err := NewRemoteSource(uri)
		require.NoError(t, err, "jwks_uri %q should be accepted", uri)
		require.NoError(t, ValidateURI(uri), "ValidateURI must agree that %q is accepted", uri)
	}
}

// A key set on a public request-capture service vouches for nobody, so the
// URL is refused at registration and again at resolve time, which covers a
// client stored before the rule existed.
func TestNewRemoteSource_CaptureHostRejected(t *testing.T) {
	t.Parallel()

	for _, uri := range []string{
		"https://webhook.site/3149b065-e0b6-4327-befb-000000000000",
		"https://abc.oast.fun/jwks.json",
		"https://WEBHOOK.SITE/jwks.json",
		"https://webhook.site./jwks.json",
		"https://webhook.site:8443/jwks.json",
	} {
		_, err := NewRemoteSource(uri)
		require.ErrorContains(t, err, "host is not permitted", uri)
		require.Error(t, ValidateURI(uri), "ValidateURI must agree that %q is rejected", uri)
	}

	// A host that only contains a listed name is a different host.
	_, err := NewRemoteSource("https://notwebhook.site/jwks.json")
	require.NoError(t, err)
}

func TestNewRemoteSource_ExtraCaptureHostRejected(t *testing.T) { //nolint:paralleltest // sets the process-wide extra capture host list
	_, err := oauthwire.SetExtraCaptureHosts([]string{"httpbingo.org"})
	require.NoError(t, err)
	t.Cleanup(func() { _, _ = oauthwire.SetExtraCaptureHosts(nil) })

	for _, uri := range []string{
		"https://httpbingo.org/base64/eyJrZXlzIjpbXX0",
		"https://x.HTTPBINGO.org/jwks.json",
	} {
		_, err := NewRemoteSource(uri)
		require.ErrorContains(t, err, "host is not permitted", uri)
		require.Error(t, ValidateURI(uri), "ValidateURI must agree that %q is rejected", uri)
	}

	_, err = NewRemoteSource("https://nothttpbingo.org/jwks.json")
	require.NoError(t, err)
}

func TestNewInlineSource_EmptyRejected(t *testing.T) {
	t.Parallel()

	_, err := NewInlineSource(nil)
	require.Error(t, err)

	_, err = NewInlineSource(json.RawMessage{})
	require.Error(t, err)
}

func TestNewInlineSource_HasNoCacheKey(t *testing.T) {
	t.Parallel()

	source, err := NewInlineSource(json.RawMessage(`{"keys":[]}`))
	require.NoError(t, err)
	require.Empty(t, source.CacheKey())
}

// A plain-http key set location is named as such, so it can be reported as
// the configuration error it is.
func TestValidateURI_PlainHTTPIsNamed(t *testing.T) {
	t.Parallel()

	for _, raw := range []string{
		"http://token.actions.githubusercontent.com/.well-known/jwks",
		"HTTP://oidc.example.com/keys",
		"http://127.0.0.1:35291/keys",
	} {
		require.ErrorIs(t, ValidateURI(raw), ErrURINotHTTPS, raw)
	}
	for _, raw := range []string{
		"",
		"https://oidc.example.com/keys#frag",
		"https://user@oidc.example.com/keys",
		"https:///keys",
	} {
		err := ValidateURI(raw)
		require.Error(t, err, raw)
		require.NotErrorIs(t, err, ErrURINotHTTPS, raw)
	}
	require.NoError(t, ValidateURI("HTTPS://oidc.example.com:8443/keys"))
}
