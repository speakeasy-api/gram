//go:build demoseed_safety

package demoseed

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/demoseed/repo"
)

func TestSuspendedTriggerReseed(t *testing.T) {
	t.Parallel()

	for _, spec := range []Spec{DefaultSpec(), LocalSpec()} {
		t.Run(spec.OrgSlug, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			db, err := infra.CloneTestDatabase(t, "testdb")
			require.NoError(t, err)
			q := repo.New(db)
			s := seeder{spec: spec}

			seedLocalPostgres(ctx, t, db, spec)
			for _, disabled := range []bool{false, true, true, false} {
				require.NoError(t, q.ChannelsTestSetOrgDisabled(ctx, repo.ChannelsTestSetOrgDisabledParams{Disabled: disabled, OrgID: spec.OrgID}))
				seedLocalPostgres(ctx, t, db, spec)
				count, err := q.PostflightIDSuspendedTrigger(ctx, repo.PostflightIDSuspendedTriggerParams{
					OrgID: spec.OrgID, ProjectID: uuid.MustParse(spec.ProjectID()),
					TriggerID: s.det("assistant-suspended-cron"),
				})
				require.NoError(t, err)
				require.EqualValues(t, 1, count, "reseed preserves suspended configuration regardless of organization access")
			}
		})
	}
}
