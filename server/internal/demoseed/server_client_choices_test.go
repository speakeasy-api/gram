//go:build demoseed_safety

package demoseed

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/demoseed/demoseedtest"
	"github.com/speakeasy-api/gram/server/internal/demoseed/repo"
	"github.com/speakeasy-api/gram/server/internal/mcpservers/upstreamclients/selectionbackfill"
)

func TestDemoServerClientChoices(t *testing.T) {
	t.Parallel()
	testServerClientChoices(t, DefaultSpec())
}

func TestLocalServerClientChoices(t *testing.T) {
	t.Parallel()
	testServerClientChoices(t, LocalSpec())
}

// Every seeded credential carries the choice issuance would have recorded for
// each server it reaches, so a reseeded organization is already migrated and
// no seeded credential is asked to reconnect.
func testServerClientChoices(t *testing.T, spec Spec) {
	t.Helper()
	ctx := t.Context()
	db, err := infra.CloneTestDatabase(t, "testdb")
	require.NoError(t, err)

	for range 2 {
		seedLocalPostgres(ctx, t, db, spec)

		report, err := selectionbackfill.Run(ctx, db, selectionbackfill.Options{OrganizationID: spec.OrgID, Apply: false, PageSize: 0})
		require.NoError(t, err)
		require.Positive(t, report.Credentials, "the seed must leave live credentials to check")
		require.Positive(t, report.Pairs[selectionbackfill.OutcomeSelected], "the seed must leave server choices to check")
		require.Empty(t, report.Gaps, "no seeded credential may be asked to reconnect")
		require.Len(t, report.Pairs, 1, "the seed must record every choice: %v", report.Pairs)
		require.Equal(t, report.Credentials, report.FullyCovered)
	}
}

// A seeded sign-in's choice on the Example OAuth server that is not the
// person's own account fails postflight.
func TestMisassignedLinearChoicesFailPostflight(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	db, err := infra.CloneTestDatabase(t, "testdb")
	require.NoError(t, err)
	spec := DefaultSpec()
	seedLocalPostgres(ctx, t, db, spec)

	s := &seeder{spec: spec, now: time.Now()}
	q := repo.New(db)
	params := repo.PostflightIDMisassignedLinearChoicesParams{
		ProjectID:          s.projectID(),
		LinearServerID:     s.det("mcpserver-linear"),
		LinearClientID:     s.det("remote-identity-client-linear"),
		LinearAuthClientID: s.det("auth-client-linear"),
	}
	before, err := q.PostflightIDMisassignedLinearChoices(ctx, params)
	require.NoError(t, err)
	require.Zero(t, before, "native seed choices must already pass postflight")

	changed, err := demoseedtest.New(db).MisassignOneLinearChoice(ctx, demoseedtest.MisassignOneLinearChoiceParams{
		AuthClientID: pgUUID(s.det("auth-client-github-token")), ProjectID: pgUUID(s.projectID()), McpServerID: pgUUID(s.det("mcpserver-linear")),
	})
	require.NoError(t, err)
	require.Equal(t, int64(1), changed)
	after, err := q.PostflightIDMisassignedLinearChoices(ctx, params)
	require.NoError(t, err)
	require.Equal(t, before+1, after, "a choice of the shared token is misassigned")
}

func pgUUID(id uuid.UUID) pgtype.UUID { return pgtype.UUID{Bytes: id, Valid: true} }
