package slackcredentials_test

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
		Table:   "slack_directory_connections",
		Columns: []string{"credentials_encrypted", "credentials_org_encrypted"},
		Exempt:  nil,
	})
}
