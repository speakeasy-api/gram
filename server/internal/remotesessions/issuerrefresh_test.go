package remotesessions

import (
	"testing"

	"github.com/speakeasy-api/gram/server/internal/oauth/wellknown"
	"github.com/stretchr/testify/require"
)

func TestVetDiscoveredDocumentRequiresExactIssuer(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name, requested, served string
		wantErr                 bool
	}{
		{"exact", "https://issuer.example/tenant", "https://issuer.example/tenant", false},
		{"exact slash", "https://issuer.example/tenant/", "https://issuer.example/tenant/", false},
		{"added slash", "https://issuer.example/tenant", "https://issuer.example/tenant/", true},
		{"removed slash", "https://issuer.example/tenant/", "https://issuer.example/tenant", true},
		{"host case", "https://issuer.example/tenant", "https://ISSUER.example/tenant", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			doc := wellknown.IssuerDocument{
				Issuer:                tc.served,
				AuthorizationEndpoint: "https://issuer.example/authorize",
				TokenEndpoint:         "https://issuer.example/token",
			}
			err := vetDiscoveredDocument(doc, tc.requested)
			if tc.wantErr {
				var untrusted *wellknown.UntrustedIssuerDocumentError
				require.ErrorAs(t, err, &untrusted)
				return
			}
			require.NoError(t, err)
		})
	}
}

func TestBuildIssuerDraftCapturesAuthorizationGrantProfiles(t *testing.T) {
	t.Parallel()

	for _, profiles := range [][]string{nil, {}, {"urn:ietf:params:oauth:grant-profile:id-jag"}} {
		draft := buildIssuerDraft(wellknown.IssuerDocument{AuthorizationGrantProfilesSupported: profiles}, "https://issuer.example", nil)
		require.NotNil(t, draft.AuthorizationGrantProfilesSupported)
		require.Equal(t, orEmptySlice(profiles), draft.AuthorizationGrantProfilesSupported)
	}
}
