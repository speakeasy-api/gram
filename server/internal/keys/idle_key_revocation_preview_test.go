package keys_test

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/keys"
)

func TestIdleAPIKeyRevocation_PreviewListsWhatARunWouldActOnAndRevokesNothing(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestKeysService(t)
	f := idleKeyFixtures{t: t, ti: ti}
	organizationID := testAuthContext(t, ctx).ActiveOrganizationID
	recent := 2 * day

	idle := f.legacyWithPrefix(ctx, "ci-deploy", "gram_local_ci-de", 60*day, nil)
	f.legacy(ctx, "used-recently", 90*day, &recent)
	f.legacy(ctx, "young-never-used", 10*day, nil)
	dryRunOrg := "org-" + uuid.NewString()
	backlog := f.inOrganization(ctx, dryRunOrg, "backlog", 90*day)

	preview, err := newIdleKeyRevocation(t, ti, dryRunFor(dryRunOrg)).Preview(ctx, 100)
	require.NoError(t, err)

	require.Equal(t, 2, preview.IdleKeys)
	require.False(t, preview.Truncated)
	require.Len(t, preview.Organizations, 2)

	enforced := preview.Organizations[0]
	require.Equal(t, organizationID, enforced.ID, "organizations a run revokes come first")
	require.True(t, enforced.Enforced)
	require.Equal(t, 1, enforced.IdleKeys)
	require.Len(t, enforced.Keys, 1)
	require.Equal(t, idle, enforced.Keys[0].ID)
	require.Equal(t, "ci-deploy", enforced.Keys[0].Name)
	require.Equal(t, "gram_local_ci-de", enforced.Keys[0].KeyPrefix)
	require.Nil(t, enforced.Keys[0].LastUsedAt)

	dryRun := preview.Organizations[1]
	require.Equal(t, dryRunOrg, dryRun.ID)
	require.False(t, dryRun.Enforced, "the kill switch is on for this organization")
	require.Len(t, dryRun.Keys, 1)
	require.Equal(t, backlog, dryRun.Keys[0].ID)

	require.False(t, f.deleted(ctx, idle), "a preview revokes nothing")
	require.False(t, f.deletedIn(ctx, dryRunOrg, backlog))
}

func TestIdleAPIKeyRevocation_PreviewStopsListingAtItsLimitButCountsEveryKey(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestKeysService(t)
	f := idleKeyFixtures{t: t, ti: ti}

	oldest := f.legacy(ctx, "idle-oldest", 90*day, nil)
	middle := f.legacy(ctx, "idle-middle", 80*day, nil)
	f.legacy(ctx, "idle-newest", 70*day, nil)

	preview, err := newIdleKeyRevocation(t, ti, revokeByDefault()).Preview(ctx, 2)
	require.NoError(t, err)

	require.Equal(t, 3, preview.IdleKeys)
	require.True(t, preview.Truncated)
	require.Len(t, preview.Organizations, 1)
	require.Equal(t, 3, preview.Organizations[0].IdleKeys)
	ids := make([]uuid.UUID, 0, 2)
	for _, key := range preview.Organizations[0].Keys {
		ids = append(ids, key.ID)
	}
	require.Equal(t, []uuid.UUID{oldest, middle}, ids, "oldest first")
}

func TestIdleAPIKeyRevocation_PreviewWithNoIdleKeys(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestKeysService(t)

	preview, err := newIdleKeyRevocation(t, ti, revokeByDefault()).Preview(ctx, 100)
	require.NoError(t, err)
	require.False(t, preview.AsOf.IsZero(), "the preview records its snapshot time")
	preview.AsOf = time.Time{}
	require.Equal(t, keys.IdleAPIKeyRevocationPreview{Organizations: []keys.IdleAPIKeyPreviewOrganization{}, IdleKeys: 0, Truncated: false, AsOf: time.Time{}}, preview)
}
