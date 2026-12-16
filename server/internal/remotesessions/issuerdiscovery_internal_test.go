package remotesessions

import (
	"errors"
	"strings"
	"testing"

	"github.com/speakeasy-api/gram/server/internal/oauth/wellknown"
	"github.com/stretchr/testify/require"
)

func TestDiscoveryFailureMessageIsPublicSafe(t *testing.T) {
	t.Parallel()

	dial := wellknown.NewIssuerDiscoveryError(
		"https://idp.example.com/.well-known/oauth-authorization-server",
		wellknown.MergedIssuerDiscoveryMode,
		errors.New("fetch discovery document: dial tcp 10.0.0.1:443: connect: connection refused"),
	)
	msg, transient := discoveryFailureMessage(dial)
	require.Equal(t, "Could not reach OAuth metadata at https://idp.example.com/.well-known/oauth-authorization-server", msg)
	require.True(t, transient)

	msg, transient = discoveryFailureMessage(&wellknown.UntrustedIssuerDocumentError{Reason: "metadata document at https://idp.example.com advertises no issuer"})
	require.Equal(t, "metadata document at https://idp.example.com advertises no issuer", msg)
	require.False(t, transient)

	msg, transient = discoveryFailureMessage(errors.New("guardian: policy rejected 10.0.0.1"))
	require.Equal(t, "issuer metadata could not be fetched", msg)
	require.False(t, transient)
}

func TestTruncateForMessage(t *testing.T) {
	t.Parallel()

	require.Equal(t, "short", truncateForMessage("short"))
	require.Equal(t, strings.Repeat("a", maxMessageValueBytes)+"…", truncateForMessage(strings.Repeat("a", maxMessageValueBytes)+"tail"))
	require.Equal(t, strings.Repeat("a", maxMessageValueBytes-1)+"…", truncateForMessage(strings.Repeat("a", maxMessageValueBytes-1)+"étail"), "the cut lands on a rune boundary")
}

func TestConfiguredIssuerIdentity(t *testing.T) {
	t.Parallel()
	for _, helper := range []struct {
		name       string
		identifier func([]byte, string) string
	}{
		{"callback issuer", issuerIdentifier},
		{"client assertion audience", clientAssertionIssuer},
	} {
		t.Run(helper.name, func(t *testing.T) {
			t.Parallel()
			for _, configured := range []string{
				"https://idp.example.com", "https://idp.example.com/",
				"https://idp.example.com/tenant//", " https://idp.example.com/tenant/ ",
			} {
				for _, metadata := range []string{
					`{"issuer":"https://idp.example.com/"}`,
					`{"issuer":"https://idp.example.com"}`,
					`{"issuer":"https://idp.example.com/stale/"}`,
					`{"jwks_uri":"https://idp.example.com/jwks"}`, `null`, "",
				} {
					require.Equal(t, configured, helper.identifier([]byte(metadata), configured),
						"stored identity is authoritative and verbatim, regardless of metadata")
				}
			}
		})
	}
}
