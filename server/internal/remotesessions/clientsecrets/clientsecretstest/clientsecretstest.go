// Package clientsecretstest builds clientsecrets.Secrets for tests in other
// packages.
package clientsecretstest

import (
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/speakeasy-api/gram/server/internal/encryption"
	"github.com/speakeasy-api/gram/server/internal/orgencryption/orgencryptiontest"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/clientsecrets"
	"github.com/speakeasy-api/gram/server/internal/testenv"
)

// New builds Secrets over conn as a process with organization encryption
// does: an organization's key is created on its first write, over the
// organization encryption fixture every helper for conn shares. Global
// clients seal under platform.
func New(t *testing.T, conn *pgxpool.Pool, platform *encryption.Client) *clientsecrets.Secrets {
	t.Helper()

	return clientsecrets.New(testenv.NewLogger(t), orgencryptiontest.Cipher(t, conn, platform), platform)
}
