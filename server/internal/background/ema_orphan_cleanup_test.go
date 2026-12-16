package background

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/repo"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/testenv/testrepo"
)

func TestDeleteOrphanedEMACredentialsBatchDeletesOnlyDetachedCredentials(t *testing.T) {
	t.Parallel()

	pg, cleanup, err := testenv.Launch(t.Context(), testenv.LaunchOptions{Postgres: true})
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, cleanup()) })
	db, err := pg.CloneTestDatabase(t, "emaorphans")
	require.NoError(t, err)

	ctx := t.Context()
	organizationID := "org_" + uuid.NewString()
	require.NoError(t, testrepo.New(db).CreateOrganizationMetadataFixture(ctx, testrepo.CreateOrganizationMetadataFixtureParams{
		ID:                 organizationID,
		Name:               "EMA orphans",
		Slug:               "ema-orphans-" + uuid.NewString()[:8],
		GramAccountType:    "free",
		WorkosID:           pgtype.Text{String: "", Valid: false},
		Whitelisted:        false,
		FreeTrialStartedAt: conv.ToPGTimestamptz(time.Now()),
		FreeTrialEndsAt:    conv.ToPGTimestamptz(time.Now().Add(time.Hour)),
		DisabledAt:         pgtype.Timestamptz{},
		CreatedAt:          pgtype.Timestamptz{},
	}))
	projectID, err := testrepo.New(db).CreateProjectFixture(ctx, testrepo.CreateProjectFixtureParams{
		ID:             uuid.New(),
		Name:           "EMA orphans",
		Slug:           "ema-orphans",
		OrganizationID: organizationID,
	})
	require.NoError(t, err)

	q := repo.New(db)
	_, err = q.CreateEMAIssuerPurgeCredentialFixture(ctx, repo.CreateEMAIssuerPurgeCredentialFixtureParams{
		OrganizationID: conv.ToPGText(organizationID),
		ProjectID:      uuid.NullUUID{UUID: projectID, Valid: true},
		SubjectUrn:     "user:attached",
		EmaProvider:    "speakeasy",
		Retired:        false,
	})
	require.NoError(t, err)

	const orphans = 3
	for i := range orphans {
		_, err = q.CreateEMAIssuerPurgeCredentialFixture(ctx, repo.CreateEMAIssuerPurgeCredentialFixtureParams{
			OrganizationID: pgtype.Text{String: "", Valid: false},
			ProjectID:      uuid.NullUUID{UUID: uuid.Nil, Valid: false},
			SubjectUrn:     "user:orphan-" + string(rune('a'+i)),
			EmaProvider:    "speakeasy",
			Retired:        i == 0,
		})
		require.NoError(t, err)
	}

	deleted, err := q.DeleteOrphanedEMACredentialsBatch(ctx, 2)
	require.NoError(t, err)
	require.Equal(t, int64(2), deleted, "a batch deletes at most its size")

	deleted, err = q.DeleteOrphanedEMACredentialsBatch(ctx, 2)
	require.NoError(t, err)
	require.Equal(t, int64(1), deleted)

	remaining, err := q.CountOrphanedEMACredentialsFixture(ctx)
	require.NoError(t, err)
	require.Zero(t, remaining)

	attached, err := q.ListEMAIssuerPurgeCredentialsFixture(ctx, uuid.NullUUID{UUID: projectID, Valid: true})
	require.NoError(t, err)
	require.Len(t, attached, 1, "a credential that still belongs to an organization is kept")
}
