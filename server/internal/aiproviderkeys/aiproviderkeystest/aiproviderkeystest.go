// Package aiproviderkeystest wires AI provider keys for tests.
package aiproviderkeystest

import (
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/speakeasy-api/gram/server/internal/aiproviderkeys"
	"github.com/speakeasy-api/gram/server/internal/orgencryption"
	"github.com/speakeasy-api/gram/server/internal/orgencryption/orgencryptiontest"
	"github.com/speakeasy-api/gram/server/internal/testenv"
)

// New returns AI provider keys wired as the servers wire them, over a test
// organization encryption fixture: AI integration keys are stored only under
// organization keys, and their first write creates the organization's key.
// Model provider and OpenRouter keys follow ai-provider-keys transitions, so
// with no transition they are stored under the platform key.
//
// Each call has its own stand-in KMS, so a key stored through one Keys does
// not open through another. Build one per database and share it.
func New(t *testing.T, conn *pgxpool.Pool) *aiproviderkeys.Keys {
	t.Helper()

	logger := testenv.NewLogger(t)
	fixture := orgencryptiontest.New(t, conn)
	transitions := orgencryption.NewTransitions(logger, conn, nil, nil, orgencryption.TransitionsConfig{ClearSettleDelay: 0})
	cipher := orgencryption.NewCipher(logger, testenv.NewEncryptionClient(t), fixture.Service, transitions)

	return aiproviderkeys.New(logger, cipher).WithProvisioner(fixture.Provisioner)
}
