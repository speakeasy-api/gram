package customdomains_test

import (
	"strings"
	"testing"

	"github.com/speakeasy-api/gram/server/internal/customdomains"
	"github.com/speakeasy-api/gram/server/internal/k8s"
	"github.com/stretchr/testify/require"
)

func TestRegisteredASCIIHostnamesHaveKubernetesIdentity(t *testing.T) {
	t.Parallel()
	for _, domain := range []string{
		"ab--cd.example.com",
		" AB--CD.Example.COM. ",
		"xn--a.example.com",
		"xn--bcher-kva.example.com",
		strings.Repeat("a", 63) + ".example.com",
		strings.Repeat("a", 63) + "." + strings.Repeat("b", 63) + "." + strings.Repeat("c", 63) + "." + strings.Repeat("d", 61),
	} {
		t.Run(domain, func(t *testing.T) {
			t.Parallel()
			require.NoError(t, customdomains.ValidateDomainName(domain))
			actual, err := k8s.SanitizeDomainForK8sName(domain)
			require.NoError(t, err)
			expected, err := k8s.SanitizeDomainForK8sName(customdomains.NormalizeDomainName(domain))
			require.NoError(t, err)
			require.Equal(t, expected, actual)
		})
	}
}
