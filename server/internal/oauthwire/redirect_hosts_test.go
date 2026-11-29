package oauthwire_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/oauthwire"
)

func TestNormalizeRedirectHosts(t *testing.T) {
	t.Parallel()
	for _, hosts := range [][]string{nil, {}} {
		got, err := oauthwire.NormalizeRedirectHosts(hosts)
		require.NoError(t, err)
		require.Equal(t, hosts, got)
	}
	got, err := oauthwire.NormalizeRedirectHosts([]string{" EXAMPLE.com. ", "example.com", "[::1]", "127.0.0.1", "localhost"})
	require.NoError(t, err)
	require.Equal(t, []string{"127.0.0.1", "::1", "example.com", "localhost"}, got)
	// The Kelvin sign must not pass validation through non-ASCII case folding.
	for _, host := range []string{"", ".", "https://example.com", "example.com/cb", "example.com:443", "a@b.test", "*.example.com", "example..com", "[example.com]", "-bad.test", "::1%eth0", "\u212a.test", "127.1", "0x7f000001", "example.123"} {
		_, err := oauthwire.NormalizeRedirectHosts([]string{host})
		require.Errorf(t, err, "host %q", host)
	}
}

func TestRedirectHostAllowed(t *testing.T) {
	t.Parallel()
	allowed := []string{"example.com", "localhost", "::1"}
	for _, uri := range []string{"https://Example.com/callback?next=/", "https://example.com.:444/cb", "http://localhost:1234/cb", "http://[::1]:3456"} {
		require.Truef(t, oauthwire.RedirectHostAllowed(allowed, uri), "uri %q", uri)
	}
	for _, uri := range []string{"https://sub.example.com/cb", "https://example.com.evil.test/", "https://example.com@evil.test/", "https://evil.test@example.com/", "https://evil.test\\@example.com/", "http://127.0.0.1:3456", "native://example.com/cb", "app:callback", "/example.com", "https://"} {
		require.Falsef(t, oauthwire.RedirectHostAllowed(allowed, uri), "uri %q", uri)
	}
	require.True(t, oauthwire.RedirectHostAllowed(nil, "native:callback"))
}
