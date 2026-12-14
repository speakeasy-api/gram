package k8s

import (
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

var rfc1123LabelRegex = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`)

func TestTLSSecretNameForDomainLowercasesLikeSanitizedNames(t *testing.T) {
	t.Parallel()

	upper, err := TLSSecretNameForDomain("Example.Com")
	require.NoError(t, err)
	lower, err := TLSSecretNameForDomain("example.com")
	require.NoError(t, err)
	require.Equal(t, lower, upper)
	require.True(t, strings.HasSuffix(lower, "-tls"))

	mcpSecret, err := TLSSecretNameForDomain("mcp.example.com")
	require.NoError(t, err)
	mcpPrimary, err := SanitizeDomainForK8sName("mcp.example.com")
	require.NoError(t, err)
	require.Equal(t, mcpPrimary+"-tls", mcpSecret)
}

func TestWellKnownRootIngressNameIsDeterministicAndLengthSafe(t *testing.T) {
	t.Parallel()

	primaryName := strings.Repeat("a", 63)
	first, err := WellKnownRootIngressName(primaryName)
	require.NoError(t, err)
	second, err := WellKnownRootIngressName(primaryName)
	require.NoError(t, err)

	require.Equal(t, first, second)
	require.LessOrEqual(t, len(first), 63)
	require.Contains(t, first, "-wellknown-root-")
}

func TestCustomDomainResourceNames_DistinctHostnamesProduceDistinctNames(t *testing.T) {
	t.Parallel()

	longLabel := strings.Repeat("a", 63)
	cases := []struct {
		name   string
		first  string
		second string
	}{
		{
			name:   "dot versus hyphen",
			first:  "a.b.example",
			second: "a-b.example",
		},
		{
			name:   "truncated past 63 characters",
			first:  longLabel + ".one.example.com",
			second: longLabel + ".two.example.com",
		},
		{
			name:   "punycode dot versus hyphen",
			first:  "xn--bcher-kva.example",
			second: "xn--bcher.kva.example",
		},
		{
			name:   "primary versus root-like suffix",
			first:  "a.b.example",
			second: "a.b.example.root",
		},
		{
			name:   "primary versus wellknown-root-like suffix",
			first:  "a.b.example",
			second: "a.b.example.wellknown.root",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			firstPrimary, err := SanitizeDomainForK8sName(tc.first)
			require.NoError(t, err)
			secondPrimary, err := SanitizeDomainForK8sName(tc.second)
			require.NoError(t, err)
			require.NotEqual(t, firstPrimary, secondPrimary)
			require.LessOrEqual(t, len(firstPrimary), 63)
			require.LessOrEqual(t, len(secondPrimary), 63)
			require.Regexp(t, rfc1123LabelRegex, firstPrimary)
			require.Regexp(t, rfc1123LabelRegex, secondPrimary)

			firstSecret, err := TLSSecretNameForDomain(tc.first)
			require.NoError(t, err)
			secondSecret, err := TLSSecretNameForDomain(tc.second)
			require.NoError(t, err)
			require.NotEqual(t, firstSecret, secondSecret)
			require.LessOrEqual(t, len(firstSecret), 63)
			require.LessOrEqual(t, len(secondSecret), 63)
			require.Regexp(t, rfc1123LabelRegex, firstSecret)
			require.Regexp(t, rfc1123LabelRegex, secondSecret)

			firstRoot, err := RootIngressName(firstPrimary)
			require.NoError(t, err)
			require.NotEqual(t, firstRoot, secondPrimary)
			require.LessOrEqual(t, len(firstRoot), 63)
			require.Regexp(t, rfc1123LabelRegex, firstRoot)

			firstWellKnown, err := WellKnownRootIngressName(firstPrimary)
			require.NoError(t, err)
			require.NotEqual(t, firstWellKnown, secondPrimary)
			require.LessOrEqual(t, len(firstWellKnown), 63)
			require.Regexp(t, rfc1123LabelRegex, firstWellKnown)
		})
	}
}

func TestCustomDomainResourceNames_EquivalentNormalizationsMatch(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name   string
		first  string
		second string
	}{
		{
			name:   "mixed case",
			first:  "A.B.Example",
			second: "a.b.example",
		},
		{
			name:   "trailing dot",
			first:  "a.b.example.",
			second: "a.b.example",
		},
		{
			name:   "mixed case and trailing dot",
			first:  "  A.B.Example. ",
			second: "a.b.example",
		},
		{
			name:   "unicode and punycode",
			first:  "bücher.example",
			second: "xn--bcher-kva.example",
		},
		{
			name:   "uppercase unicode and punycode",
			first:  "BÜCHER.EXAMPLE.",
			second: "xn--bcher-kva.example",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			firstPrimary, err := SanitizeDomainForK8sName(tc.first)
			require.NoError(t, err)
			secondPrimary, err := SanitizeDomainForK8sName(tc.second)
			require.NoError(t, err)
			require.Equal(t, firstPrimary, secondPrimary)

			firstSecret, err := TLSSecretNameForDomain(tc.first)
			require.NoError(t, err)
			secondSecret, err := TLSSecretNameForDomain(tc.second)
			require.NoError(t, err)
			require.Equal(t, firstSecret, secondSecret)
		})
	}
}

func TestCustomDomainResourceNames_RejectsInvalidDomains(t *testing.T) {
	t.Parallel()

	for _, invalid := range []string{
		"", "   ", ".", "...", "a..b.example", "a.b.example..", "---",
		"a_b.example", "-ab.example", "ab-.example", "ab cd.example", "bü\u200dcher.example",
		strings.Repeat("a", 64) + ".example",
		strings.Repeat("a", 63) + "." + strings.Repeat("b", 63) + "." + strings.Repeat("c", 63) + "." + strings.Repeat("d", 62),
	} {
		t.Run(invalid, func(t *testing.T) {
			t.Parallel()

			_, err := SanitizeDomainForK8sName(invalid)
			require.Error(t, err)

			_, err = TLSSecretNameForDomain(invalid)
			require.Error(t, err)
		})
	}
}

func TestTLSSecretNameForBindingPreservesOnlyHistoricalNames(t *testing.T) {
	t.Parallel()
	domain := strings.Repeat("long", 12) + ".legacy.example.com"
	flattened := strings.ReplaceAll(domain, ".", "-")
	hashedPrimary, err := SanitizeDomainForK8sName(domain)
	require.NoError(t, err)
	for _, tc := range []struct {
		name, domain, saved, expected string
	}{
		{name: "legacy", domain: domain, saved: flattened[:63], expected: flattened + "-tls"},
		{name: "uppercase legacy", domain: strings.ToUpper(domain), saved: flattened[:63], expected: flattened + "-tls"},
		{name: "legacy filters before lowercasing", domain: "K.example.com", saved: "example-com", expected: "k-example-com-tls"},
		{name: "new binding", domain: domain, expected: hashedPrimary + "-tls"},
		{name: "saved hashed binding", domain: domain, saved: hashedPrimary, expected: hashedPrimary + "-tls"},
		{name: "other saved binding", domain: domain, saved: "custom-saved-primary", expected: "custom-saved-primary-tls"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			actual, err := TLSSecretNameForBinding(tc.domain, tc.saved)
			require.NoError(t, err)
			require.Equal(t, tc.expected, actual)
		})
	}
}

func TestResourceNamesForBindingKeepsPersistedNamesAndDerivesMissingOnes(t *testing.T) {
	t.Parallel()

	const domain = "binding.example.com"
	derivedName, err := SanitizeDomainForK8sName(domain)
	require.NoError(t, err)
	derivedSecret, err := TLSSecretNameForDomain(domain)
	require.NoError(t, err)

	name, secret, err := ResourceNamesForBinding(domain, "")
	require.NoError(t, err)
	require.Equal(t, derivedName, name)
	require.Equal(t, derivedSecret, secret)

	name, secret, err = ResourceNamesForBinding(domain, "binding-example-com")
	require.NoError(t, err)
	require.Equal(t, "binding-example-com", name)
	require.Equal(t, "binding-example-com-tls", secret)

	_, _, err = ResourceNamesForBinding("", "")
	require.Error(t, err)
}
