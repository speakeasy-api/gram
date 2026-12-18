package email

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	adminrepo "github.com/speakeasy-api/gram/server/internal/admin/repo"
	"github.com/speakeasy-api/gram/server/internal/email/repo"
	"github.com/speakeasy-api/gram/server/internal/testenv/testrepo"
	trialsrepo "github.com/speakeasy-api/gram/server/internal/trials/repo"
	"github.com/stretchr/testify/require"
)

func newEmailTestDatabase(t *testing.T) (context.Context, *pgxpool.Pool) {
	t.Helper()
	db, err := infra.CloneTestDatabase(t, "email")
	require.NoError(t, err)
	return t.Context(), db
}

func seedEmailOrganization(t *testing.T, ctx context.Context, db repo.DBTX, orgID string) {
	t.Helper()
	require.NoError(t, testrepo.New(db).CreateOrganizationMetadataFixture(ctx, testrepo.CreateOrganizationMetadataFixtureParams{
		ID: orgID, Name: "Example", Slug: orgID, GramAccountType: "free",
		FreeTrialStartedAt: pgtype.Timestamptz{Time: time.Now(), Valid: true},
		FreeTrialEndsAt:    pgtype.Timestamptz{Time: time.Now().Add(14 * 24 * time.Hour), Valid: true},
	}))
}

func seedEmailTrial(t *testing.T, ctx context.Context, db repo.DBTX, orgID string) {
	t.Helper()
	require.NoError(t, trialsrepo.New(db).CreateTrial(ctx, trialsrepo.CreateTrialParams{OrganizationID: orgID, Tier: "enterprise", EndsAt: pgtype.Timestamptz{Time: time.Now().Add(-24 * time.Hour), Valid: true}}))
}

func setEmailSuppression(t *testing.T, ctx context.Context, db repo.DBTX, orgID string, suppressed bool) {
	t.Helper()
	require.NoError(t, adminrepo.New(db).SetOrganizationEmailSuppression(ctx, adminrepo.SetOrganizationEmailSuppressionParams{ID: orgID, Suppressed: suppressed}))
}

func emailObservationTime(t *testing.T, ctx context.Context, db repo.DBTX) time.Time {
	t.Helper()
	at, err := repo.New(db).GetEmailObservationTimeFixture(ctx)
	require.NoError(t, err)
	return at.Time
}
