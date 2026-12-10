package devicecredentials_test

import (
	"testing"

	"github.com/speakeasy-api/gram/server/internal/orgencryption/orgencryptiontest"
)

// TestOnlyCredentialQueriesWriteTheCredentials keeps every write of either
// copy in credential_queries.sql, behind the use case's writer and CopyStore.
// A statement elsewhere could write one copy without the other, or skip the
// transition fence.
func TestOnlyCredentialQueriesWriteTheCredentials(t *testing.T) {
	t.Parallel()

	orgencryptiontest.RequireOwnedWrites(t, orgencryptiontest.ColumnOwnership{
		Root:    "../..",
		Owner:   credentialQueriesPath,
		Table:   "device_integration_configs",
		Columns: []string{"credentials_encrypted", "credentials_org_encrypted"},
		Exempt: map[string]string{
			// The demo organization's Jamf config holds a fixed placeholder,
			// not a ciphertext, and the demo organization never leaves
			// platform_key.
			"RolesInsertJamfIntegration": "demo seed placeholder",
		},
	})
}
