package plugins_test

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/auth"
	"github.com/speakeasy-api/gram/server/internal/feature"
	"github.com/speakeasy-api/gram/server/internal/keys"
	keysrepo "github.com/speakeasy-api/gram/server/internal/keys/repo"
	"github.com/speakeasy-api/gram/server/internal/staff"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/testenv/testrepo"
)

// The idle key revocation queries recognize plugin keys by the name and
// key_prefix this package mints. This mints a real key, so changing the name
// format without the queries fails here instead of revoking plugin keys.
func TestIdleAPIKeyRevocation_SparesAMintedPluginKey(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestPluginsService(t)

	_, rawKey := downloadClaudeWebPlugin(t, ctx, ti)
	keyHash, err := auth.GetAPIKeyHash(rawKey)
	require.NoError(t, err)
	key, err := keysrepo.New(ti.conn).GetAPIKeyByKeyHash(ctx, keyHash)
	require.NoError(t, err)
	// Old enough to be idle, and never used.
	require.NoError(t, testrepo.New(ti.conn).SetAPIKeyActivityFixture(ctx, testrepo.SetAPIKeyActivityFixtureParams{
		CreatedAt:      pgtype.Timestamptz{Time: time.Now().Add(-90 * 24 * time.Hour), InfinityModifier: pgtype.Finite, Valid: true},
		LastAccessedAt: pgtype.Timestamptz{Time: time.Time{}, InfinityModifier: pgtype.Finite, Valid: false},
		ID:             key.ID,
	}))

	report, err := keys.IdleAPIKeyRevocation{
		DB:                   ti.conn,
		Audit:                audit.NewLogger(),
		Flags:                &feature.InMemory{},
		Logger:               testenv.NewLogger(t),
		InternalOrganization: staff.Organization{},
		Billing:              nil,
		PageSize:             100,
		TimeBudget:           time.Minute,
		ReportBudget:         time.Minute,
		Now:                  nil,
	}.Run(ctx)
	require.NoError(t, err)
	require.Zero(t, report.Revoked)

	_, err = keysrepo.New(ti.conn).GetAPIKeyByKeyHash(ctx, keyHash)
	require.NoError(t, err, "a minted plugin key is not revoked for being idle")
}
