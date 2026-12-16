// Package upstreamtokenstest builds upstreamtokens.Tokens for tests in other
// packages.
package upstreamtokenstest

import (
	"testing"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/encryption"
	"github.com/speakeasy-api/gram/server/internal/orgencryption"
	"github.com/speakeasy-api/gram/server/internal/orgencryption/orgencryptiontest"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/upstreamtokens"
	"github.com/speakeasy-api/gram/server/internal/testenv"
)

// New builds Tokens over conn as a process with organization encryption
// does: an organization's key is created on its first write, over the
// organization encryption fixture every helper for conn shares.
func New(t *testing.T, conn *pgxpool.Pool, platform *encryption.Client) *upstreamtokens.Tokens {
	t.Helper()

	return upstreamtokens.New(testenv.NewLogger(t), orgencryptiontest.Cipher(t, conn, platform))
}

// Seal seals plaintext for the organization's column the way Tokens stores
// it, for fixtures that write a stored value directly. Tokens built by New
// over the same conn open it.
func Seal(t *testing.T, conn *pgxpool.Pool, organizationID string, columns orgencryption.CopyColumns, plaintext string) string {
	t.Helper()

	cipher := orgencryptiontest.Cipher(t, conn, testenv.NewEncryptionClient(t))
	decision, err := cipher.DecideToWrite(t.Context(), organizationID, columns.UseCase)
	require.NoError(t, err)

	copies, err := cipher.Seal(t.Context(), decision, columns, []byte(plaintext))
	require.NoError(t, err)
	require.True(t, copies.Org.Valid, "the value is sealed under the organization key")

	return copies.Org.String
}

// SealText is Seal as a nullable column value.
func SealText(t *testing.T, conn *pgxpool.Pool, organizationID string, columns orgencryption.CopyColumns, plaintext string) pgtype.Text {
	t.Helper()

	return pgtype.Text{String: Seal(t, conn, organizationID, columns, plaintext), Valid: true}
}
