package oauthwire_test

import (
	"net/url"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/oauthwire"
)

// canonicalResource is the shape ResolvedMcpEndpoint.RootURL produces and the
// protected-resource metadata advertises: <baseURL>/<RouteBase>/<Slug>.
const canonicalResource = "https://acme.example.com/mcp/support-bot"

func requireInvalidTarget(t *testing.T, err error) {
	t.Helper()
	require.Error(t, err)
	var oauthErr *oauthwire.Error
	require.ErrorAs(t, err, &oauthErr, "expected *oauthwire.Error, got %T (%v)", err, err)
	require.Equal(t, "invalid_target", oauthErr.Code)
}

func TestValidateResourceIndicators_AcceptsAbsentResource(t *testing.T) {
	t.Parallel()
	// RFC 8707 §2 leaves demanding the parameter to the AS, and clients
	// predating MCP 2026-07-28 never send one.
	require.NoError(t, oauthwire.ValidateResourceIndicators(nil, canonicalResource))
}

func TestValidateResourceIndicators_AcceptsExactMatch(t *testing.T) {
	t.Parallel()
	require.NoError(t, oauthwire.ValidateResourceIndicators([]string{canonicalResource}, canonicalResource))
}

func TestValidateResourceIndicators_RejectsDifferentHost(t *testing.T) {
	t.Parallel()
	requireInvalidTarget(t, oauthwire.ValidateResourceIndicators([]string{"https://evil.example.com/mcp/support-bot"}, canonicalResource))
}

func TestValidateResourceIndicators_RejectsDifferentSlug(t *testing.T) {
	t.Parallel()
	requireInvalidTarget(t, oauthwire.ValidateResourceIndicators([]string{"https://acme.example.com/mcp/billing-bot"}, canonicalResource))
}

func TestValidateResourceIndicators_RejectsTrailingSlash(t *testing.T) {
	t.Parallel()
	// MCP 2026-07-28 tells clients to emit the no-trailing-slash form and asks
	// nothing of servers on the accepting side, so this stays a mismatch.
	requireInvalidTarget(t, oauthwire.ValidateResourceIndicators([]string{canonicalResource + "/"}, canonicalResource))
}

func TestValidateResourceIndicators_RejectsUppercaseSchemeAndHost(t *testing.T) {
	t.Parallel()
	// Pins a deliberate deviation: MCP 2026-07-28 §Canonical Server URI says
	// implementations SHOULD accept uppercase scheme and host components. This
	// surface declines, holding `resource` to the same simple string
	// comparison RFC 9207 §2.4 mandates for `iss`. Changing this is a policy
	// decision, not a bug fix.
	requireInvalidTarget(t, oauthwire.ValidateResourceIndicators([]string{"HTTPS://ACME.EXAMPLE.COM/mcp/support-bot"}, canonicalResource))
}

func TestValidateResourceIndicators_RejectsDifferentRouteBase(t *testing.T) {
	t.Parallel()
	// A different route base is never an equivalent resource identifier.
	requireInvalidTarget(t, oauthwire.ValidateResourceIndicators([]string{"https://acme.example.com/x/mcp/support-bot"}, canonicalResource))
}

func TestValidateResourceIndicators_RejectsDefaultPortElision(t *testing.T) {
	t.Parallel()
	requireInvalidTarget(t, oauthwire.ValidateResourceIndicators([]string{"https://acme.example.com:443/mcp/support-bot"}, canonicalResource))
}

func TestValidateResourceIndicators_DescriptionNamesExpectedNotSubmitted(t *testing.T) {
	t.Parallel()
	// The description travels in a redirect the client renders, so the
	// submitted value must not be reflected back into it. The expected value is
	// already public in the protected-resource metadata.
	submitted := "https://evil.example.com/mcp/<script>"
	err := oauthwire.ValidateResourceIndicators([]string{submitted}, canonicalResource)

	var oauthErr *oauthwire.Error
	require.ErrorAs(t, err, &oauthErr)
	require.Contains(t, oauthErr.Description, canonicalResource)
	require.NotContains(t, oauthErr.Description, submitted)
}

func TestValidateResourceIndicators_AcceptsRepeatedMatchingValues(t *testing.T) {
	t.Parallel()
	require.NoError(t, oauthwire.ValidateResourceIndicators([]string{canonicalResource, canonicalResource}, canonicalResource))
}

func TestValidateResourceIndicators_RejectsMismatchAfterAMatch(t *testing.T) {
	t.Parallel()
	// RFC 8707 §2 lets a client repeat `resource`. Checking only the first
	// would let a matching value smuggle a mismatched one past validation.
	requireInvalidTarget(t, oauthwire.ValidateResourceIndicators(
		[]string{canonicalResource, "https://evil.example.com/mcp/support-bot"}, canonicalResource))
}

func TestValidateResourceIndicators_RejectsPresentButEmpty(t *testing.T) {
	t.Parallel()
	// `resource=` is a malformed value, not an omission: RFC 8707 §2 requires
	// any value sent to be an absolute URI. Accepting it would be exactly the
	// silent acceptance this validation exists to remove.
	requireInvalidTarget(t, oauthwire.ValidateResourceIndicators([]string{""}, canonicalResource))
}

func TestResourceIndicatorsFrom_DistinguishesAbsentFromEmpty(t *testing.T) {
	t.Parallel()

	require.Empty(t, oauthwire.ResourceIndicatorsFrom(url.Values{}), "absent must yield no values")

	// Present-but-empty must survive as a value rather than collapse into
	// absence: `resource=` is malformed, and validation has to see it to
	// reject it.
	require.Equal(t, []string{""}, oauthwire.ResourceIndicatorsFrom(url.Values{"resource": []string{""}}))

	require.Equal(t, []string{canonicalResource}, oauthwire.ResourceIndicatorsFrom(url.Values{"resource": []string{canonicalResource}}))

	// RFC 8707 §2 permits repeating the parameter; every value must survive
	// extraction or the later ones would go unvalidated.
	repeated := url.Values{"resource": []string{canonicalResource, "https://evil.example.com/mcp/support-bot"}}
	require.Len(t, oauthwire.ResourceIndicatorsFrom(repeated), 2)
}

func TestMayAutoRedirectBeforeAuthentication(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		uri     string
		allowed bool
	}{
		{"http://127.0.0.1/cb", true},
		{"https://127.0.0.1:54321/cb", true},
		{"http://[::1]:54321/cb", true},
		{"https://[::1]/cb", true},
		{"http://localhost:54321/cb", true},
		{"https://LOCALHOST/cb?keep=value", true},
		{"https://client.example/cb", false},
		{"http://localhost.example/cb", false},
		{"https://localhost./cb", false},
		{"http://127.0.0.2/cb", false},
		{"http://127.1/cb", false},
		{"http://2130706433/cb", false},
		{"http://[::ffff:127.0.0.1]/cb", false},
		{"https://localhost@client.example/cb", false},
		{"https://client.example@localhost/cb", false},
		{"https://localhost/cb#fragment", false},
		{"com.example.app://localhost/cb", false},
		{"https:localhost", false},
		{"//localhost/cb", false},
		{"https://localhost\\@client.example/cb", false},
		{"https://localhost:bad/cb", false},
		{"http://127.0.0.1:0/cb", false},
		{"http://127.0.0.1:70000/cb", false},
		{"", false},
	} {
		t.Run(tc.uri, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, tc.allowed, oauthwire.MayAutoRedirectBeforeAuthentication(tc.uri))
		})
	}
}

func TestValidateRedirectURI_RejectsCaptureHosts(t *testing.T) {
	t.Parallel()
	for _, raw := range []string{
		"https://webhook.site/0b0c1a2e-0000-4000-8000-000000000000",
		"https://abc123.oastify.com/cb",
		"https://x.burpcollaborator.net/",
		"https://abc.oast.fun/cb",
		"https://eo1.m.pipedream.net/",
		"https://WEBHOOK.SITE./cb",
		"https://\uff57ebhook.site/cb",         // fullwidth w, browser maps to webhook.site
		"https://abc\u3002oastify\u3002com/cb", // ideographic full stops
	} {
		err := oauthwire.ValidateRedirectURI(raw)
		var oauthErr *oauthwire.Error
		require.ErrorAs(t, err, &oauthErr, raw)
		require.Equal(t, "invalid_redirect_uri", oauthErr.Code, raw)
	}
}

func TestValidateRedirectURI_AcceptsLookalikeHosts(t *testing.T) {
	t.Parallel()
	for _, raw := range []string{
		"https://notwebhook.site/cb",
		"https://webhook.site.evil.test/cb",
		"https://pipedream.com/connect/oauth/callback",
		"https://app.example.com/cb",
		"http://127.0.0.1:8080/cb",
		"com.example.app:/cb",
	} {
		require.NoError(t, oauthwire.ValidateRedirectURI(raw), raw)
	}
}

func TestIsCaptureRedirectURI_OnlyChecksCaptureHosts(t *testing.T) {
	t.Parallel()
	require.True(t, oauthwire.IsCaptureRedirectURI("https://webhook.site/cb"))
	// Fails other ValidateRedirectURI rules, but is not a capture host: a
	// stored URI like this must keep working.
	require.False(t, oauthwire.IsCaptureRedirectURI("http://example.com/cb"))
	require.False(t, oauthwire.IsCaptureRedirectURI(""))
	require.True(t, oauthwire.IsCaptureRedirectURI("http://webhook.site/cb"))
	// A hierarchical native-app callback is handed to the app, not fetched.
	require.False(t, oauthwire.IsCaptureRedirectURI("com.example.app://webhook.site/cb"))
}

func setExtraCaptureHosts(t *testing.T, hosts ...string) {
	t.Helper()
	_, err := oauthwire.SetExtraCaptureHosts(hosts)
	require.NoError(t, err)
	t.Cleanup(func() { _, _ = oauthwire.SetExtraCaptureHosts(nil) })
}

func TestIsCaptureHost_NoExtraHosts(t *testing.T) { //nolint:paralleltest // reads the process-wide extra capture host list other tests set
	normalized, err := oauthwire.SetExtraCaptureHosts(nil)
	require.NoError(t, err)
	require.Empty(t, normalized)

	require.True(t, oauthwire.IsCaptureHost("webhook.site"))
	require.False(t, oauthwire.IsCaptureHost("httpbingo.org"))
	require.False(t, oauthwire.IsCaptureHost("app.example.com"))
}

func TestIsCaptureHost_ExtraHosts(t *testing.T) { //nolint:paralleltest // sets the process-wide extra capture host list
	setExtraCaptureHosts(t, "httpbingo.org", "httpbin.org")

	for _, host := range []string{
		"httpbingo.org",
		"HTTPBINGO.ORG",
		"httpbingo.org.",
		"abc.httpbingo.org",
		"a.b.HttpBin.org",
		"ｈttpbingo.org",     // fullwidth h
		"a_b.ｈttpbingo.org", // underscore label, which STD3 lookup rejects
	} {
		require.True(t, oauthwire.IsCaptureHost(host), host)
	}
	for _, host := range []string{
		"nothttpbingo.org",
		"httpbingo.org.evil.test",
		"httpbingo.com",
		"app.example.com",
	} {
		require.False(t, oauthwire.IsCaptureHost(host), host)
	}

	require.True(t, oauthwire.IsCaptureHost("webhook.site"), "built-in hosts still apply")
	require.True(t, oauthwire.IsCaptureHost("abc.oast.fun"), "built-in hosts still apply")
}

func TestValidateRedirectURI_RejectsExtraCaptureHosts(t *testing.T) { //nolint:paralleltest // sets the process-wide extra capture host list
	setExtraCaptureHosts(t, "httpbingo.org")

	for _, raw := range []string{
		"https://httpbingo.org/anything",
		"https://x.HTTPBINGO.org/cb",
	} {
		err := oauthwire.ValidateRedirectURI(raw)
		var oauthErr *oauthwire.Error
		require.ErrorAs(t, err, &oauthErr, raw)
		require.Equal(t, "invalid_redirect_uri", oauthErr.Code, raw)
	}
	require.True(t, oauthwire.IsCaptureRedirectURI("https://httpbingo.org/cb"))
	require.NoError(t, oauthwire.ValidateRedirectURI("https://nothttpbingo.org/cb"))
}

func TestSetExtraCaptureHosts_Normalizes(t *testing.T) { //nolint:paralleltest // sets the process-wide extra capture host list
	t.Cleanup(func() { _, _ = oauthwire.SetExtraCaptureHosts(nil) })

	normalized, err := oauthwire.SetExtraCaptureHosts([]string{" httpbingo.org ", "bücher.example", "xn--caf-dma.example", "echo.example.com", "", "  "})
	require.NoError(t, err)
	require.Equal(t, []string{"httpbingo.org", "xn--bcher-kva.example", "xn--caf-dma.example", "echo.example.com"}, normalized)
	require.True(t, oauthwire.IsCaptureHost("a.echo.example.com"))
	require.True(t, oauthwire.IsCaptureHost("a.bücher.example"))
	require.True(t, oauthwire.IsCaptureHost("café.example"))
	require.True(t, oauthwire.IsCaptureHost("a_b.bücher.example"), "a browser-valid subdomain of a configured IDN")
	require.True(t, oauthwire.IsCaptureHost("a_b.ｗebhook.site"), "a browser-valid lookalike of a built-in host")

	normalized, err = oauthwire.SetExtraCaptureHosts([]string{"", " "})
	require.NoError(t, err)
	require.Empty(t, normalized)
	require.False(t, oauthwire.IsCaptureHost("httpbingo.org"), "an empty list clears earlier extra hosts")
}

func TestSetExtraCaptureHosts_AcceptsDNSLengthLimits(t *testing.T) { //nolint:paralleltest // sets the process-wide extra capture host list
	t.Cleanup(func() { _, _ = oauthwire.SetExtraCaptureHosts(nil) })

	longLabel := strings.Repeat("a", 63) + ".example.com"
	longName := strings.Repeat("a.", 125) + "com"
	require.Len(t, longName, 253)
	_, err := oauthwire.SetExtraCaptureHosts([]string{longLabel, longName})
	require.NoError(t, err)
}

func TestSetExtraCaptureHosts_AcceptsPrivatePublicSuffix(t *testing.T) { //nolint:paralleltest // sets the process-wide extra capture host list
	setExtraCaptureHosts(t, "github.io")

	require.True(t, oauthwire.IsCaptureHost("someone.github.io"))
}

func TestSetExtraCaptureHosts_RejectsInvalidEntries(t *testing.T) { //nolint:paralleltest // sets the process-wide extra capture host list
	setExtraCaptureHosts(t, "httpbingo.org")

	for _, raw := range []string{
		"https://httpbingo.org",
		"httpbingo.org/anything",
		"httpbingo.org:443",
		"httpbin go.org",
		"localhost",
		"org",
		"co.uk",
		"a..example.com",
		"user@httpbingo.org",
		"bad_label.example.com",
		"1.2.3.4",
		"10.0.0.1.",
		"2.3.4",
		"::1",
		"127.0x1",
		"1.2.3.0x7f",
		"example.0x",
		"HttpBingo.org",
		"*.httpbingo.org",
		".httpbingo.org",
		"httpbingo.org.",
		"*.",
		".",
		"\u0130.example.com",
		strings.Repeat("a", 64) + ".example.com",
		strings.Repeat("a.", 125) + "comm",
	} {
		_, err := oauthwire.SetExtraCaptureHosts([]string{"httpbin.org", raw})
		require.Error(t, err, raw)
		require.True(t, oauthwire.IsCaptureHost("httpbingo.org"), "a rejected list leaves the earlier one in place: %q", raw)
		require.False(t, oauthwire.IsCaptureHost("httpbin.org"), "a rejected list adds nothing: %q", raw)
	}
}
