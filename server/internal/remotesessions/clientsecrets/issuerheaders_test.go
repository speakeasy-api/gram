package clientsecrets_test

import (
	"os"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/orgencryption"
	"github.com/speakeasy-api/gram/server/internal/orgencryption/orgencryptiontest"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/clientsecrets"
	"github.com/speakeasy-api/gram/server/internal/testenv"
)

// issuerHeaderQueriesPath is the only queries file allowed to write header
// values, relative to this package.
const issuerHeaderQueriesPath = "../queries.sql"

func TestOnlyIssuerHeaderQueriesWriteTheValues(t *testing.T) {
	t.Parallel()

	orgencryptiontest.RequireOwnedWrites(t, orgencryptiontest.ColumnOwnership{
		Root:    "../..",
		Owner:   issuerHeaderQueriesPath,
		Table:   "remote_session_issuer_headers",
		Columns: []string{"value_org_encrypted"},
		Exempt:  nil,
	})
	queries, err := os.ReadFile(issuerHeaderQueriesPath)
	require.NoError(t, err)
	orgencryptiontest.RequireFencedWrites(t, string(queries), "value_org_encrypted")
}

func TestIssuerHeaderOpensOnlyWithItsOrganizationKey(t *testing.T) {
	t.Parallel()

	ti := newTestInstance(t)
	sealed, err := ti.secrets.SealIssuerHeader(t.Context(), ti.conn, ti.orgID, []byte("s3cret"))
	require.NoError(t, err)
	require.NotContains(t, sealed, "s3cret")

	opened, err := ti.secrets.OpenIssuerHeader(t.Context(), ti.conn, ti.orgID, sealed)
	require.NoError(t, err)
	require.Equal(t, "s3cret", opened)

	_, err = ti.platform.Decrypt(sealed)
	require.Error(t, err, "the platform key does not open a header")
	_, err = ti.secrets.Open(t.Context(), ti.conn, ti.organizationOwner(), clientsecrets.Stored(conv.ToPGTextEmpty(""), conv.ToPGText(sealed)))
	require.True(t, orgencryption.IsUnreadable(err), "a header never opens as a client secret: %v", err)

	platformSealed, err := ti.platform.Encrypt([]byte("s3cret"))
	require.NoError(t, err)
	_, err = ti.secrets.OpenIssuerHeader(t.Context(), ti.conn, ti.orgID, platformSealed)
	require.True(t, orgencryption.IsUnreadable(err), "a platform-key value is never read: %v", err)
}

func TestIssuerHeaderNeedsAnOrganizationAndItsEncryption(t *testing.T) {
	t.Parallel()

	ti := newTestInstance(t)
	_, err := ti.secrets.SealIssuerHeader(t.Context(), ti.conn, "", []byte("s3cret"))
	require.ErrorIs(t, err, clientsecrets.ErrUnattributed)
	_, err = ti.secrets.OpenIssuerHeader(t.Context(), ti.conn, "", "anything")
	require.ErrorIs(t, err, clientsecrets.ErrUnattributed)

	without := clientsecrets.WithoutOrganizationEncryption(testenv.NewLogger(t), ti.conn, ti.platform)
	_, err = without.SealIssuerHeader(t.Context(), ti.conn, ti.orgID, []byte("s3cret"))
	require.True(t, orgencryption.IsKeyProblem(err), "a process without organization encryption fails closed: %v", err)
}
