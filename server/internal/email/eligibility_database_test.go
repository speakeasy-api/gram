package email

import (
	"testing"
	"time"

	"github.com/speakeasy-api/gram/server/internal/email/repo"
	trialsrepo "github.com/speakeasy-api/gram/server/internal/trials/repo"
	"github.com/stretchr/testify/require"
)

func TestDatabaseEligibilityLifecycle(t *testing.T) {
	t.Parallel()
	ctx, db := newEmailTestDatabase(t)
	seedEmailOrganization(t, ctx, db, "org-policy")
	seedEmailOrganization(t, ctx, db, "org-other")
	trials := trialsrepo.New(db)
	policy := NewDatabaseEligibility(db)
	check := func(org string, queued time.Time) error { return policy.Check(ctx, org, TeamInvite{}, queued) }
	require.NoError(t, check("org-policy", time.Time{}))

	// An existing demoted trial is authoritative without any application backfill.
	seedEmailTrial(t, ctx, db, "org-policy")
	_, err := trials.DemoteTrialFixture(ctx, "org-policy")
	require.NoError(t, err)
	// Model rows demoted before the new columns and triggers were deployed.
	require.NoError(t, repo.New(db).ClearEmailSuppressionCutoffFixture(ctx, "org-policy"))
	require.ErrorIs(t, check("org-policy", time.Time{}), ErrSuppressed)
	require.NoError(t, check("org-other", time.Time{}))
	require.NoError(t, policy.Check(ctx, "org-policy", AccessPaused{}, time.Time{}))
	queued := emailObservationTime(t, ctx, db)
	_, err = trials.RearmTrial(ctx, trialsrepo.RearmTrialParams{OrganizationID: "org-policy", RearmForDays: 14})
	require.NoError(t, err)
	require.NoError(t, check("org-policy", time.Time{}))
	require.ErrorIs(t, check("org-policy", queued), ErrSuppressed)

	setEmailSuppression(t, ctx, db, "org-policy", true)
	_, err = trials.DemoteTrialFixture(ctx, "org-policy")
	require.NoError(t, err)
	setEmailSuppression(t, ctx, db, "org-policy", false)
	require.ErrorIs(t, check("org-policy", time.Time{}), ErrSuppressed)
	setEmailSuppression(t, ctx, db, "org-policy", true)
	_, err = trials.MarkTrialConverted(ctx, "org-policy")
	require.NoError(t, err)
	// Conversion removes the automatic reason but leaves the manual reason intact.
	require.ErrorIs(t, check("org-policy", time.Time{}), ErrSuppressed)
	queued = emailObservationTime(t, ctx, db)
	setEmailSuppression(t, ctx, db, "org-policy", false)
	require.NoError(t, check("org-policy", time.Time{}))
	require.ErrorIs(t, check("org-policy", queued), ErrSuppressed)
	fresh := emailObservationTime(t, ctx, db)
	require.NoError(t, check("org-policy", fresh))
	require.NoError(t, check("org-other", queued))
}
