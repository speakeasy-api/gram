package oauthwire_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/oauthwire"
)

func TestNormalizeRedirectHosts(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		in   []string
		want []string
	}{
		{name: "omitted"},
		{name: "explicitly empty", in: []string{}, want: []string{}},
		{
			name: "canonical sorted unique hosts",
			in:   []string{" EXAMPLE.com. ", "example.com", "[::1]", "127.0.0.1", "localhost"},
			want: []string{"127.0.0.1", "::1", "example.com", "localhost"},
		},
		{
			name: "mapped IPv6 remains distinct",
			in:   []string{"[::ffff:7f00:1]", "127.0.0.1"},
			want: []string{"127.0.0.1", "::ffff:127.0.0.1"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := oauthwire.NormalizeRedirectHosts(tc.in)
			require.NoError(t, err)
			require.Equal(t, tc.want, got)
		})
	}
	// The Kelvin sign must not pass validation through non-ASCII case folding.
	for _, host := range []string{"", ".", "https://example.com", "example.com/cb", "example.com:443", "a@b.test", "*.example.com", "example..com", "[example.com]", "-bad.test", "::1%eth0", "\u212a.test", "127.1", "0x7f000001", "example.123"} {
		t.Run("invalid/"+host, func(t *testing.T) {
			t.Parallel()
			_, err := oauthwire.NormalizeRedirectHosts([]string{host})
			require.Errorf(t, err, "host %q", host)
		})
	}
}

func TestRedirectHostAllowed(t *testing.T) {
	t.Parallel()
	allowed := []string{"example.com", "localhost", "::1", "127.0.0.1"}
	for _, tc := range []struct {
		name string
		uri  string
		want bool
	}{
		{"case insensitive", "https://Example.com/callback?next=/", true},
		{"trailing dot and port", "https://example.com.:444/cb", true},
		{"localhost", "http://localhost:1234/cb", true},
		{"IPv6 loopback", "http://[::1]:3456", true},
		{"IPv4 loopback", "http://127.0.0.1:3456", true},
		{"IPv4 mapped IPv6 is not IPv4", "http://[::ffff:127.0.0.1]:3456", false},
		{"unlisted IP", "http://127.0.0.2:3456", false},
		{"subdomain", "https://sub.example.com/cb", false},
		{"hostname lookalike", "https://example.com.evil.test/", false},
		{"allowed host in userinfo", "https://example.com@evil.test/", false},
		{"userinfo with allowed host", "https://evil.test@example.com/", false},
		{"backslash authority", "https://evil.test\\@example.com/", false},
		{"native scheme with allowed host", "native://example.com/cb", false},
		{"opaque custom scheme", "app:callback", false},
		{"relative path", "/example.com", false},
		{"empty host", "https://", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, tc.want, oauthwire.RedirectHostAllowed(allowed, tc.uri))
		})
	}
	t.Run("explicitly allowed mapped IPv6", func(t *testing.T) {
		t.Parallel()
		allowed, err := oauthwire.NormalizeRedirectHosts([]string{"[::ffff:7f00:1]"})
		require.NoError(t, err)
		require.True(t, oauthwire.RedirectHostAllowed(allowed, "http://[::ffff:127.0.0.1]:3456"))
		require.False(t, oauthwire.RedirectHostAllowed(allowed, "http://127.0.0.1:3456"))
	})
	t.Run("unrestricted native callback", func(t *testing.T) {
		t.Parallel()
		require.True(t, oauthwire.RedirectHostAllowed(nil, "native:callback"))
	})
}
