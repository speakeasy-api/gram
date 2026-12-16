//go:build demoseed_safety

package demoseed

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/demoseed/repo"
	"github.com/speakeasy-api/gram/server/internal/testenv"
)

// A disabled organization cannot have its Channels message keys provisioned,
// so the seed writes it no Channels data rather than plaintext bodies that the
// sealing sweep could never seal. Enabling it again restores the data on the
// next run.
func TestSeedWritesNoChannelsDataForADisabledOrganization(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	db, err := infra.CloneTestDatabase(t, "testdb")
	require.NoError(t, err)
	spec := DefaultSpec()
	seedPostgresWith(ctx, t, db, spec, platformKeyEncryption(t, db, testenv.NewEncryptionClient(t)))

	q := repo.New(db)
	messages, err := q.PostflightCountChannelsMessages(ctx, spec.OrgID)
	require.NoError(t, err)
	require.Equal(t, int64(len(channelsMessages)), messages)

	require.NoError(t, q.ChannelsTestSetOrgDisabled(ctx, repo.ChannelsTestSetOrgDisabledParams{Disabled: true, OrgID: spec.OrgID}))
	seedPostgresWith(ctx, t, db, spec, platformKeyEncryption(t, db, testenv.NewEncryptionClient(t)))

	rows, err := q.PostflightCountChannelsTenantRows(ctx, spec.OrgID)
	require.NoError(t, err)
	require.Zero(t, rows)

	require.NoError(t, q.ChannelsTestSetOrgDisabled(ctx, repo.ChannelsTestSetOrgDisabledParams{Disabled: false, OrgID: spec.OrgID}))
	seedPostgresWith(ctx, t, db, spec, platformKeyEncryption(t, db, testenv.NewEncryptionClient(t)))

	messages, err = q.PostflightCountChannelsMessages(ctx, spec.OrgID)
	require.NoError(t, err)
	require.Equal(t, int64(len(channelsMessages)), messages)
}
