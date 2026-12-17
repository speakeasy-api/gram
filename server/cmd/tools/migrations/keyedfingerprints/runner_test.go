package keyedfingerprints_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/cmd/tools/migrations/keyedfingerprints"
	"github.com/speakeasy-api/gram/server/internal/conv"
	orgrepo "github.com/speakeasy-api/gram/server/internal/organizations/repo"
	projectsrepo "github.com/speakeasy-api/gram/server/internal/projects/repo"
	"github.com/speakeasy-api/gram/server/internal/testenv"
)

const legacyDigest = "34fcbb08198f8284c40f3cc6e5fab1c0c606a861935137cb7777157b7d66eaea"

// Legacy digests are cleared once nothing live can match them: approvals and
// challenges untouched for the minimum age and past any expiry, feedback older
// than it. A request under a deleted policy is cleared whatever its status,
// since it can no longer release a call. Keyed values, NULL challenge fingerprints, recent rows and rows
// still inside their window are left alone. A preview writes nothing and a
// second run changes nothing.
func TestRunClearsLegacyFingerprintsNothingLiveDependsOn(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	pool := newTestDB(t)
	q := keyedfingerprints.New(pool)
	org := seedOrganization(t, ctx, pool)
	project := seedProject(t, ctx, pool, org)
	policy, err := q.InsertRiskPolicyFixture(ctx, keyedfingerprints.InsertRiskPolicyFixtureParams{ProjectID: project, OrganizationID: org})
	require.NoError(t, err)

	now := time.Now()
	old := ts(now.Add(-48 * time.Hour))
	recent := ts(now.Add(-time.Hour))
	past := ts(now.Add(-47 * time.Hour))
	future := ts(now.Add(time.Hour))

	deletedPolicy, err := q.InsertRiskPolicyFixture(ctx, keyedfingerprints.InsertRiskPolicyFixtureParams{ProjectID: project, OrganizationID: org})
	require.NoError(t, err)

	approvalUnder := func(policy uuid.UUID, fingerprint, status string, expires, updated pgtype.Timestamptz) uuid.UUID {
		id, err := q.InsertApprovalFixture(ctx, keyedfingerprints.InsertApprovalFixtureParams{
			OrganizationID: org, ProjectID: project, RiskPolicyID: policy, Token: "apr_" + uuid.NewString(),
			CallFingerprint: fingerprint, Status: status, ExpiresAt: expires, UpdatedAt: updated,
		})
		require.NoError(t, err)
		return id
	}
	approval := func(fingerprint, status string, expires, updated pgtype.Timestamptz) uuid.UUID {
		return approvalUnder(policy, fingerprint, status, expires, updated)
	}
	challenge := func(fingerprint pgtype.Text, status string, expires, updated pgtype.Timestamptz) uuid.UUID {
		id, err := q.InsertChallengeFixture(ctx, keyedfingerprints.InsertChallengeFixtureParams{
			OrganizationID: org, ProjectID: project, RiskPolicyID: policy, Status: status,
			CallFingerprint: fingerprint, AcknowledgedAt: expires, ExpiresAt: expires, UpdatedAt: updated,
		})
		require.NoError(t, err)
		return id
	}
	feedback := func(hash string, created pgtype.Timestamptz) uuid.UUID {
		id, err := q.InsertFeedbackFixture(ctx, keyedfingerprints.InsertFeedbackFixtureParams{
			OrganizationID: org, IdempotencyKey: uuid.NewString(), InputHash: hash,
			ExpiresAt: ts(created.Time.Add(180 * 24 * time.Hour)), CreatedAt: created,
		})
		require.NoError(t, err)
		return id
	}
	digest := func(n int) string { return fmt.Sprintf("%064x", n) }
	legacy := func(n int) pgtype.Text { return pgtype.Text{String: digest(n), Valid: true} }

	// Open requests share one key per call, so each approval row gets its own digest.
	approvalCleared := approval(digest(11), "consumed", past, old)
	approvalLapsed := approval(digest(12), "pending", past, old)
	approvalBlocked := approval(digest(13), "blocked", pgtype.Timestamptz{}, old)
	approvalStillApproved := approval(digest(14), "approved", future, old)
	approvalRecent := approval(digest(15), "expired", past, recent)
	approvalKeyed := approval("v1:"+legacyDigest, "consumed", past, old)
	approvalDeletedPolicy := approvalUnder(deletedPolicy, digest(16), "blocked", pgtype.Timestamptz{}, old)
	require.NoError(t, q.DeleteRiskPolicyFixture(ctx, deletedPolicy))

	challengeCleared := challenge(legacy(1), "acknowledged", past, old)
	challengeNeverAcked := challenge(legacy(2), "challenged", pgtype.Timestamptz{}, old)
	challengeRemembered := challenge(legacy(3), "acknowledged", future, old)
	challengeRecent := challenge(legacy(4), "challenged", pgtype.Timestamptz{}, recent)
	challengeToolWide := challenge(pgtype.Text{}, "acknowledged", past, old)

	feedbackCleared := feedback(legacyDigest, old)
	feedbackRecent := feedback(digest(21), recent)
	feedbackKeyed := feedback("v1:"+legacyDigest, old)

	opts := keyedfingerprints.Options{Apply: false, BatchSize: 2, MinAge: 24 * time.Hour, Now: func() time.Time { return now }}
	preview, err := keyedfingerprints.Run(ctx, pool, opts)
	require.NoError(t, err)
	require.Equal(t, keyedfingerprints.Counts{
		Approvals: 6, ApprovalsClearable: 3, ApprovalsOpen: 2,
		Challenges: 4, ChallengesClearable: 2,
		Feedback: 2, FeedbackClearable: 1,
	}, preview.Before)
	require.Equal(t, digest(11), approvalFingerprint(t, ctx, q, approvalCleared), "a preview writes nothing")

	opts.Apply = true
	report, err := keyedfingerprints.Run(ctx, pool, opts)
	require.NoError(t, err)
	require.EqualValues(t, 3, report.ClearedApprovals)
	require.EqualValues(t, 2, report.ClearedChallenges)
	require.EqualValues(t, 1, report.ClearedFeedback)
	require.Equal(t, keyedfingerprints.Counts{Approvals: 3, ApprovalsOpen: 2, Challenges: 2, Feedback: 1}, report.After)

	for _, id := range []uuid.UUID{approvalCleared, approvalLapsed, approvalDeletedPolicy} {
		require.Equal(t, "cleared:"+id.String(), approvalFingerprint(t, ctx, q, id))
	}
	require.Equal(t, digest(13), approvalFingerprint(t, ctx, q, approvalBlocked), "a blocked request can still be asked for, so it keeps its digest")
	require.Equal(t, digest(14), approvalFingerprint(t, ctx, q, approvalStillApproved), "an approval that can still be used keeps its digest")
	require.Equal(t, digest(15), approvalFingerprint(t, ctx, q, approvalRecent))
	require.Equal(t, "v1:"+legacyDigest, approvalFingerprint(t, ctx, q, approvalKeyed))

	for _, id := range []uuid.UUID{challengeCleared, challengeNeverAcked} {
		require.Equal(t, "cleared:"+id.String(), challengeFingerprint(t, ctx, q, id).String)
	}
	require.Equal(t, digest(3), challengeFingerprint(t, ctx, q, challengeRemembered).String, "an acknowledgement still remembered keeps its digest")
	require.Equal(t, digest(4), challengeFingerprint(t, ctx, q, challengeRecent).String)
	require.False(t, challengeFingerprint(t, ctx, q, challengeToolWide).Valid, "a NULL fingerprint is never written")

	require.Equal(t, "cleared:"+feedbackCleared.String(), feedbackHash(t, ctx, q, feedbackCleared))
	require.Equal(t, digest(21), feedbackHash(t, ctx, q, feedbackRecent))
	require.Equal(t, "v1:"+legacyDigest, feedbackHash(t, ctx, q, feedbackKeyed))

	again, err := keyedfingerprints.Run(ctx, pool, opts)
	require.NoError(t, err)
	require.Zero(t, again.ClearedApprovals+again.ClearedChallenges+again.ClearedFeedback, "a repeat run changes nothing")
}

// A clearable row another transaction holds is skipped, and the report says
// it remains so the operator runs again.
func TestRunReportsRowsHeldByOtherTransactions(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	pool := newTestDB(t)
	q := keyedfingerprints.New(pool)
	org := seedOrganization(t, ctx, pool)
	project := seedProject(t, ctx, pool, org)
	policy, err := q.InsertRiskPolicyFixture(ctx, keyedfingerprints.InsertRiskPolicyFixtureParams{ProjectID: project, OrganizationID: org})
	require.NoError(t, err)
	now := time.Now()
	id, err := q.InsertApprovalFixture(ctx, keyedfingerprints.InsertApprovalFixtureParams{
		OrganizationID: org, ProjectID: project, RiskPolicyID: policy, Token: "apr_" + uuid.NewString(),
		CallFingerprint: legacyDigest, Status: "consumed", ExpiresAt: ts(now.Add(-47 * time.Hour)), UpdatedAt: ts(now.Add(-48 * time.Hour)),
	})
	require.NoError(t, err)

	tx := testenv.BeginTx(t, ctx, pool)
	_, err = keyedfingerprints.New(tx).LockApprovalFixture(ctx, id)
	require.NoError(t, err)

	report, err := keyedfingerprints.Run(ctx, pool, keyedfingerprints.Options{Apply: true, BatchSize: 10, MinAge: 24 * time.Hour, Now: func() time.Time { return now }})
	require.NoError(t, err)
	require.Zero(t, report.ClearedApprovals)
	require.EqualValues(t, 1, report.After.Remaining())
}

func ts(t time.Time) pgtype.Timestamptz {
	return pgtype.Timestamptz{Time: t, InfinityModifier: pgtype.Finite, Valid: true}
}

func approvalFingerprint(t *testing.T, ctx context.Context, q *keyedfingerprints.Queries, id uuid.UUID) string {
	t.Helper()
	v, err := q.GetApprovalFingerprintFixture(ctx, id)
	require.NoError(t, err)
	return v
}

func challengeFingerprint(t *testing.T, ctx context.Context, q *keyedfingerprints.Queries, id uuid.UUID) pgtype.Text {
	t.Helper()
	v, err := q.GetChallengeFingerprintFixture(ctx, id)
	require.NoError(t, err)
	return v
}

func feedbackHash(t *testing.T, ctx context.Context, q *keyedfingerprints.Queries, id uuid.UUID) string {
	t.Helper()
	v, err := q.GetFeedbackInputHashFixture(ctx, id)
	require.NoError(t, err)
	return v
}

func seedOrganization(t *testing.T, ctx context.Context, pool *pgxpool.Pool) string {
	t.Helper()
	orgID := "org_" + uuid.NewString()
	_, err := orgrepo.New(pool).UpsertOrganizationMetadata(ctx, orgrepo.UpsertOrganizationMetadataParams{
		ID:       orgID,
		Name:     "Test Org",
		Slug:     orgID,
		WorkosID: conv.ToPGTextEmpty(""),
	})
	require.NoError(t, err)
	return orgID
}

func seedProject(t *testing.T, ctx context.Context, pool *pgxpool.Pool, organizationID string) uuid.UUID {
	t.Helper()
	slug := "p-" + uuid.NewString()[:8]
	project, err := projectsrepo.New(pool).CreateProject(ctx, projectsrepo.CreateProjectParams{Name: slug, Slug: slug, OrganizationID: organizationID})
	require.NoError(t, err)
	return project.ID
}
