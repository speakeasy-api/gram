// Package issuers holds facts about OAuth authorization servers (issuers)
// derived from their discovery metadata.
package issuers

import (
	"slices"

	"github.com/speakeasy-api/gram/server/internal/oauthwire"
)

// SupportsClientIDMetadataDocument reports whether an authorization server's
// metadata lets Speakeasy use a Client ID Metadata Document instead of dynamic
// client registration: it must advertise client_id_metadata_document_supported
// and, when it enumerates token endpoint auth methods, accept "none" (CIMD
// clients are public). An empty method list means the issuer did not advertise
// them, so it is not second-guessed. Every caller that chooses between CIMD,
// dynamic registration and manual setup uses this one predicate.
func SupportsClientIDMetadataDocument(clientIDMetadataDocumentSupported bool, tokenEndpointAuthMethodsSupported []string) bool {
	if !clientIDMetadataDocumentSupported {
		return false
	}
	return len(tokenEndpointAuthMethodsSupported) == 0 || slices.Contains(tokenEndpointAuthMethodsSupported, string(oauthwire.AuthMethodNone))
}
