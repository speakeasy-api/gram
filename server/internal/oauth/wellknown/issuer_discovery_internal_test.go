package wellknown

import (
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestRetainableDocument(t *testing.T) {
	t.Parallel()

	require.JSONEq(t, `{"issuer":"https://idp.example.com"}`, string(RetainableIssuerDocument([]byte(`{"issuer":"https://idp.example.com"}`))))
	require.Nil(t, RetainableIssuerDocument(nil))
	require.Nil(t, RetainableIssuerDocument([]byte(`{"name":"a\u0000b"}`)), "Postgres jsonb rejects the NUL escape")
	require.Nil(t, RetainableIssuerDocument([]byte("{\"name\":\"\xff\"}")), "invalid UTF-8 cannot be stored")
	require.Nil(t, RetainableIssuerDocument([]byte(`{"pad":"`+strings.Repeat("x", MaxRetainedIssuerDocumentBytes)+`"}`)), "oversized documents keep only their typed projection")
}

func TestDiscoveryErrorTransient(t *testing.T) {
	t.Parallel()

	for status, want := range map[int]bool{
		0:                              true,
		http.StatusTooManyRequests:     true,
		http.StatusInternalServerError: true,
		http.StatusBadGateway:          true,
		http.StatusServiceUnavailable:  true,
		http.StatusGatewayTimeout:      true,
		http.StatusNotFound:            false,
		http.StatusBadRequest:          false,
		http.StatusConflict:            false,
		http.StatusOK:                  false,
	} {
		require.Equal(t, want, (&IssuerDiscoveryError{WellKnownURL: "", Status: status, cause: nil, definitive: false, rule: IssuerProbeFailedOnNoResponseServerErrorOrRateLimit}).Transient(), "status %d", status)
	}
	refused := &IssuerDiscoveryError{WellKnownURL: "", Status: 0, cause: errIssuerDiscoveryRedirectRefused, definitive: true, rule: IssuerProbeFailedOnNoResponseServerErrorOrRateLimit}
	require.False(t, refused.Transient(), "a refusal Speakeasy made is not an outage")
}

func TestMergeIssuerMetadataIgnoresNullDocuments(t *testing.T) {
	t.Parallel()

	base := IssuerDocumentFromRaw([]byte(`{"issuer":"https://idp.example.com","authorization_endpoint":"https://idp.example.com/a","token_endpoint":"https://idp.example.com/t"}`))
	merged := MergeIssuerMetadata(base, IssuerDocumentFromRaw([]byte(`null`)))
	require.Equal(t, string(base.Raw()), string(merged.Raw()))
	merged = MergeIssuerMetadata(IssuerDocumentFromRaw([]byte(`null`)), base)
	require.Equal(t, "null", string(merged.Raw()))
}

func TestFederatedProbeFailureRule(t *testing.T) {
	t.Parallel()

	for status, want := range map[int]bool{
		0:                              true,
		http.StatusOK:                  true,
		http.StatusFound:               true,
		http.StatusRequestTimeout:      true,
		http.StatusTooManyRequests:     true,
		http.StatusServiceUnavailable:  true,
		http.StatusBadRequest:          false,
		http.StatusUnauthorized:        false,
		http.StatusNotFound:            false,
		http.StatusGone:                false,
		http.StatusUnprocessableEntity: false,
	} {
		err := &IssuerDiscoveryError{WellKnownURL: "", Status: status, cause: nil, definitive: false, rule: IssuerProbeFailedUnlessRefusedOrClientError}
		require.Equal(t, want, err.Transient(), "status %d", status)
	}
	invalid := &IssuerDiscoveryError{WellKnownURL: "", Status: http.StatusOK, cause: ErrInvalidIssuerDocument, definitive: false, rule: IssuerProbeFailedUnlessRefusedOrClientError}
	require.False(t, invalid.Transient(), "an invalid document is a configuration fault")
	refused := &IssuerDiscoveryError{WellKnownURL: "", Status: 0, cause: errIssuerDiscoveryRedirectRefused, definitive: true, rule: IssuerProbeFailedUnlessRefusedOrClientError}
	require.False(t, refused.Transient(), "a refusal Speakeasy made is not an outage")
}

func TestUnknownProbeFailureRuleIsTransient(t *testing.T) {
	t.Parallel()

	err := &IssuerDiscoveryError{WellKnownURL: "", Status: http.StatusNotFound, cause: nil, definitive: true, rule: ""}
	require.True(t, err.Transient(), "a misconfigured mode retries rather than concluding nothing is published")
}

func TestIssuerProbeCandidatesFollowMode(t *testing.T) {
	t.Parallel()

	merged, err := IssuerMetadataProbeCandidates("https://idp.example.com/tenant", MergedIssuerDiscoveryMode)
	require.NoError(t, err)
	require.Equal(t, []string{
		"https://idp.example.com/.well-known/oauth-authorization-server/tenant",
		"https://idp.example.com/.well-known/openid-configuration/tenant",
		"https://idp.example.com/tenant/.well-known/openid-configuration",
		"https://idp.example.com/.well-known/oauth-authorization-server",
		"https://idp.example.com/.well-known/openid-configuration",
	}, merged)

	merged, err = IssuerMetadataProbeCandidates("https://idp.example.com", MergedIssuerDiscoveryMode)
	require.NoError(t, err)
	require.Equal(t, []string{
		"https://idp.example.com/.well-known/oauth-authorization-server",
		"https://idp.example.com/.well-known/openid-configuration",
	}, merged, "an issuer without a path has no distinct appended or origin-root locations")

	federated, err := IssuerMetadataProbeCandidates("https://idp.example.com", FederatedOIDCDiscoveryMode)
	require.NoError(t, err)
	require.Equal(t, []string{"https://idp.example.com/.well-known/openid-configuration"}, federated)

	federated, err = IssuerMetadataProbeCandidates("https://idp.example.com/tenant/", FederatedOIDCDiscoveryMode)
	require.NoError(t, err)
	require.Equal(t, []string{"https://idp.example.com/tenant/.well-known/openid-configuration"}, federated)
}

func TestIssuerDiscoveryModeRefusesLoopbackHTTP(t *testing.T) {
	t.Parallel()

	httpsOnly := IssuerDiscoveryMode{
		Name:              "test_https_only",
		Families:          []IssuerURLFamily{IssuerURLRFC8414PathInserted},
		AllowLoopbackHTTP: false,
		IssuerMatch:       IssuerMatchExact,
		ProbeFailure:      IssuerProbeFailedOnNoResponseServerErrorOrRateLimit,
	}
	_, err := IssuerMetadataProbeCandidates("http://127.0.0.1:8080", httpsOnly)
	require.ErrorContains(t, err, "must use HTTPS")

	candidates, err := IssuerMetadataProbeCandidates("http://127.0.0.1:8080", MergedIssuerDiscoveryMode)
	require.NoError(t, err)
	require.Equal(t, []string{
		"http://127.0.0.1:8080/.well-known/oauth-authorization-server",
		"http://127.0.0.1:8080/.well-known/openid-configuration",
	}, candidates)

	_, fetchErr := IssuerDiscoverer{Caller: "test", Mode: httpsOnly, Client: http.DefaultClient, Policy: nil}.Fetch(t.Context(), "http://127.0.0.1:8080", IssuerURLRFC8414PathInserted)
	require.NotNil(t, fetchErr)
	require.True(t, fetchErr.Definitive(), "the refusal happens before any request")
}

func TestIssuerDiscovererFetchRefusesFamiliesOutsideMode(t *testing.T) {
	t.Parallel()

	_, err := IssuerDiscoverer{Caller: "test", Mode: FederatedOIDCDiscoveryMode, Client: http.DefaultClient, Policy: nil}.Fetch(t.Context(), "https://idp.example.com", IssuerURLRFC8414PathInserted)
	require.NotNil(t, err)
	require.True(t, err.Definitive())
}

func TestIssuerDiscovererNeedsTransport(t *testing.T) {
	t.Parallel()

	_, err := IssuerDiscoverer{Caller: "test", Mode: MergedIssuerDiscoveryMode, Client: nil, Policy: nil}.Discover(t.Context(), "https://idp.example.com")
	require.ErrorIs(t, err, errIssuerDiscoveryNoTransport)
}
