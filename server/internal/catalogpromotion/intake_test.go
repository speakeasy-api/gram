package catalogpromotion

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/catalogpromotion/repo"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/mcpregistry"
	"github.com/speakeasy-api/gram/server/internal/thirdparty/linear"
)

type recordingIntake struct {
	mu         sync.Mutex
	configured bool
	issues     []linear.Issue
	err        error
}

func (r *recordingIntake) Configured() bool { return r.configured }

func (r *recordingIntake) LookupIssue(_ context.Context, id uuid.UUID) (*linear.Filed, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.err != nil {
		return nil, r.err
	}
	for _, issue := range r.issues {
		if issue.ID == id {
			return &linear.Filed{Identifier: "GRW-1", URL: "https://linear.app/example/issue/GRW-1"}, nil
		}
	}
	return nil, nil
}

func (r *recordingIntake) EnsureIssue(_ context.Context, issue linear.Issue) (linear.Filed, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.issues = append(r.issues, issue)
	if r.err != nil {
		return linear.Filed{}, r.err
	}
	return linear.Filed{Identifier: "GRW-1", URL: "https://linear.app/example/issue/GRW-1"}, nil
}

func TestDispatchIntakeFilesTicketOnce(t *testing.T) {
	t.Parallel()
	f := newPromotionFixture(t)
	intake := &recordingIntake{mu: sync.Mutex{}, configured: true, issues: nil, err: nil}
	f.service.WithIntake(intake)
	candidate, err := f.promote(t)
	require.NoError(t, err)

	row := promotionRow(t, f, candidate)
	require.True(t, row.IntakeIssueID.Valid, "approval records the intake job in the same transaction")

	require.NoError(t, f.service.DispatchIntake(t.Context()))
	require.Len(t, intake.issues, 1)
	issue := intake.issues[0]
	require.Equal(t, row.IntakeIssueID.UUID, issue.ID)
	require.Equal(t, "Add Synthetic MCP to the MCP catalogue", issue.Title)
	require.Contains(t, issue.Description, "`io.example/catalog`")
	require.Contains(t, issue.Description, row.RegistryEntryID.UUID.String())
	require.Contains(t, issue.Description, "https://catalog.example.com/mcp")
	// The ticket carries the public record only, never the source's tenant.
	require.NotContains(t, issue.Description, f.target.OrganizationID)
	require.NotContains(t, issue.Description, f.target.ProjectID.String())
	require.NotContains(t, issue.Description, f.target.MCPServerID.String())

	row = promotionRow(t, f, candidate)
	require.True(t, row.IntakeFiledAt.Valid)
	require.Equal(t, "https://linear.app/example/issue/GRW-1", row.IntakeIssueUrl.String)
	require.Zero(t, row.IntakeFailures)

	require.NoError(t, f.service.DispatchIntake(t.Context()))
	require.Len(t, intake.issues, 1, "a filed ticket is not filed again")
	status, err := f.service.Status(t.Context())
	require.NoError(t, err)
	require.Zero(t, status.PendingIntake)
}

func TestDispatchIntakeWaitsWhenUnconfigured(t *testing.T) {
	t.Parallel()
	f := newPromotionFixture(t)
	intake := &recordingIntake{mu: sync.Mutex{}, configured: false, issues: nil, err: nil}
	f.service.WithIntake(intake)
	candidate, err := f.promote(t)
	require.NoError(t, err)

	require.NoError(t, f.service.DispatchIntake(t.Context()))
	require.Empty(t, intake.issues)
	row := promotionRow(t, f, candidate)
	require.False(t, row.IntakeFiledAt.Valid)
	require.Zero(t, row.IntakeFailures, "an unconfigured client does not count as a failure")
	status, err := f.service.Status(t.Context())
	require.NoError(t, err)
	require.EqualValues(t, 1, status.PendingIntake)

	// Without any client the job also waits.
	f.service.intake = nil
	require.NoError(t, f.service.DispatchIntake(t.Context()))
}

func TestDispatchIntakeRetriesThenParks(t *testing.T) {
	t.Parallel()
	f := newPromotionFixture(t)
	intake := &recordingIntake{mu: sync.Mutex{}, configured: true, issues: nil, err: errors.New("network down")}
	f.service.WithIntake(intake)
	candidate, err := f.promote(t)
	require.NoError(t, err)

	now := f.service.now()
	for attempt := 1; attempt <= maxIntakeFailures; attempt++ {
		require.Error(t, f.service.DispatchIntake(t.Context()))
		row := promotionRow(t, f, candidate)
		require.EqualValues(t, attempt, row.IntakeFailures)
		if attempt < maxIntakeFailures {
			require.Equal(t, "unavailable", row.IntakeError.String)
			require.False(t, row.IntakeNeedsAttention)
			require.True(t, row.IntakeNextAttemptAt.Time.After(now))
			// Not due yet: nothing is attempted.
			calls := len(intake.issues)
			require.NoError(t, f.service.DispatchIntake(t.Context()))
			require.Len(t, intake.issues, calls)
			now = row.IntakeNextAttemptAt.Time
			at := now
			f.service.now = func() time.Time { return at }
		} else {
			require.False(t, row.IntakeNeedsAttention)
			// Only a successful lookup with no matching issue permits parking.
			intake.err = nil
			intake.issues = nil
			f.service.now = func() time.Time { return row.IntakeNextAttemptAt.Time }
			require.Error(t, f.service.DispatchIntake(t.Context()))
			require.Empty(t, intake.issues)
			parked := promotionRow(t, f, candidate)
			require.True(t, parked.IntakeNeedsAttention)
			require.Equal(t, "attempts_exhausted", parked.IntakeError.String)
		}
	}
	status, err := f.service.Status(t.Context())
	require.NoError(t, err)
	require.EqualValues(t, 1, status.IntakeNeedsAttention)
	require.Zero(t, status.PendingIntake)
}

func TestDispatchIntakeRecoversAfterConfigurationFailure(t *testing.T) {
	t.Parallel()
	f := newPromotionFixture(t)
	intake := &recordingIntake{mu: sync.Mutex{}, configured: true, issues: nil, err: linear.ErrNotConfigured}
	f.service.WithIntake(intake)
	candidate, err := f.promote(t)
	require.NoError(t, err)

	require.Error(t, f.service.DispatchIntake(t.Context()))
	row := promotionRow(t, f, candidate)
	require.False(t, row.IntakeNeedsAttention)
	require.Zero(t, row.IntakeFailures)
	require.False(t, row.IntakeLeaseToken.Valid)
	require.True(t, row.IntakeNextAttemptAt.Valid)

	intake.err = nil
	f.service.now = func() time.Time { return row.IntakeNextAttemptAt.Time }
	require.NoError(t, f.service.DispatchIntake(t.Context()))
	require.Len(t, intake.issues, 2)
	require.Equal(t, intake.issues[0].ID, intake.issues[1].ID)
	require.True(t, promotionRow(t, f, candidate).IntakeFiledAt.Valid)
}

func TestDispatchIntakeHonorsProviderCooldownFromParkedTicket(t *testing.T) {
	t.Parallel()
	f := newPromotionFixture(t)
	intake := &recordingIntake{mu: sync.Mutex{}, configured: true, issues: nil, err: nil}
	f.service.WithIntake(intake)
	candidate, err := f.promote(t)
	require.NoError(t, err)
	row := promotionRow(t, f, candidate)
	now := f.service.now()
	next := now.Add(3 * time.Hour)
	q := repo.New(f.db)
	token := uuid.New()
	_, err = q.ClaimIntake(t.Context(), repo.ClaimIntakeParams{ID: row.ID, Now: conv.ToPGTimestamptz(now), LeaseUntil: conv.ToPGTimestamptz(now.Add(time.Minute)), LeaseToken: token})
	require.NoError(t, err)
	var outcome repo.FinishIntakeParams
	outcome.ID = row.ID
	outcome.LeaseToken = token
	outcome.NeedsAttention = true
	outcome.IntakeError = conv.ToPGText("rate_limited")
	outcome.NextAttemptAt = conv.ToPGTimestamptz(next.Add(24 * time.Hour))
	outcome.ProviderCooldownUntil = conv.ToPGTimestamptz(next)
	_, err = q.FinishIntake(t.Context(), outcome)
	require.NoError(t, err)

	require.NoError(t, f.service.DispatchIntake(t.Context()))
	require.Empty(t, intake.issues)
	require.Zero(t, promotionRow(t, f, candidate).IntakeFailures)

	f.service.now = func() time.Time { return next }
	require.NoError(t, f.service.DispatchIntake(t.Context()))
	require.Empty(t, intake.issues, "the parked job remains parked after cooldown")
}

func TestDispatchIntakeReconcilesExpiredClaimsWithoutCreating(t *testing.T) {
	t.Parallel()
	for _, exists := range []bool{false, true} {
		name := "missing"
		if exists {
			name = "already filed"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			testExhaustedIntake(t, exists)
		})
	}
}

func testExhaustedIntake(t *testing.T, exists bool) {
	t.Helper()
	f := newPromotionFixture(t)
	intake := &recordingIntake{mu: sync.Mutex{}, configured: true, issues: nil, err: nil}
	f.service.WithIntake(intake)
	candidate, err := f.promote(t)
	require.NoError(t, err)
	row := promotionRow(t, f, candidate)
	now := f.service.now()
	for range maxIntakeFailures {
		leaseEnd := now.Add(time.Minute)
		_, err = repo.New(f.db).ClaimIntake(t.Context(), repo.ClaimIntakeParams{ID: row.ID, Now: conv.ToPGTimestamptz(now), LeaseUntil: conv.ToPGTimestamptz(leaseEnd), LeaseToken: uuid.New()})
		require.NoError(t, err)
		now = leaseEnd
	}
	f.service.now = func() time.Time { return now }

	if exists {
		issue, err := intakeIssue(row)
		require.NoError(t, err)
		intake.issues = append(intake.issues, issue)
		intake.err = errors.New("lookup unavailable")
		require.Error(t, f.service.DispatchIntake(t.Context()))
		pending := promotionRow(t, f, candidate)
		require.False(t, pending.IntakeNeedsAttention)
		require.EqualValues(t, maxIntakeFailures, pending.IntakeFailures)
		require.True(t, pending.IntakeNextAttemptAt.Valid)
		require.True(t, pending.IntakeNextAttemptAt.Time.After(now))

		intake.err = nil
		now = pending.IntakeNextAttemptAt.Time
		require.NoError(t, f.service.DispatchIntake(t.Context()))
		require.Len(t, intake.issues, 1, "reconciliation does not create another ticket")
		require.True(t, promotionRow(t, f, candidate).IntakeFiledAt.Valid)
		return
	}
	require.Error(t, f.service.DispatchIntake(t.Context()))
	require.Empty(t, intake.issues)
	row = promotionRow(t, f, candidate)
	require.True(t, row.IntakeNeedsAttention)
	require.Equal(t, "attempts_exhausted", row.IntakeError.String)
}

func TestDispatchIntakeReconcilesLostResponse(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		attempt  int
		withdraw bool
	}{
		{"last create", maxIntakeFailures, false},
		{"withdrawn after create", 1, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newPromotionFixture(t)
			intake := &recordingIntake{mu: sync.Mutex{}, configured: true, issues: nil, err: errors.New("lost response")}
			f.service.WithIntake(intake)
			candidate, err := f.promote(t)
			require.NoError(t, err)
			row := promotionRow(t, f, candidate)
			now := f.service.now()
			for i := 1; i < tc.attempt; i++ {
				end := now.Add(time.Minute)
				_, err = repo.New(f.db).ClaimIntake(t.Context(), repo.ClaimIntakeParams{ID: row.ID, Now: conv.ToPGTimestamptz(now), LeaseUntil: conv.ToPGTimestamptz(end), LeaseToken: uuid.New()})
				require.NoError(t, err)
				now = end
			}
			f.service.now = func() time.Time { return now }
			require.Error(t, f.service.DispatchIntake(t.Context()))
			if tc.withdraw {
				entry, err := f.service.registry.Get(t.Context(), row.RegistryEntryID.UUID)
				require.NoError(t, err)
				_, err = f.service.registry.SetPublished(t.Context(), entry.ID, mcpregistry.Token(entry), false)
				require.NoError(t, err)
			}
			now = promotionRow(t, f, candidate).IntakeNextAttemptAt.Time
			requireGuideReserved(t, f, row, now)
			require.Error(t, f.service.DispatchIntake(t.Context()), "lookup unavailable")
			pending := promotionRow(t, f, candidate)
			require.False(t, pending.IntakeNeedsAttention)
			now = pending.IntakeNextAttemptAt.Time
			requireGuideReserved(t, f, row, now)
			intake.err = nil
			require.NoError(t, f.service.DispatchIntake(t.Context()))
			require.True(t, promotionRow(t, f, candidate).IntakeFiledAt.Valid)
			requireGuideReserved(t, f, row, now)
			require.Len(t, intake.issues, 1)
		})
	}
}

func requireGuideReserved(t *testing.T, f promotionFixture, row repo.RegistryPromotionCandidate, now time.Time) {
	t.Helper()
	q := repo.New(f.db)
	pending, err := q.PendingDeliveries(t.Context(), repo.PendingDeliveriesParams{Now: conv.ToPGTimestamptz(now), HoldForIntake: false})
	require.NoError(t, err)
	require.Empty(t, pending)
	_, err = q.ClaimDocs(t.Context(), repo.ClaimDocsParams{
		ID: row.ID, ProjectID: row.ProjectID, Now: conv.ToPGTimestamptz(now), HoldForIntake: false,
		LeaseToken: uuid.New(), LeaseUntil: conv.ToPGTimestamptz(now.Add(time.Minute)),
	})
	require.ErrorIs(t, err, pgx.ErrNoRows, "a worker without Linear cannot claim a reserved guide")
}

func TestIntakeReservesGuideBeforeSendingInstructions(t *testing.T) {
	t.Parallel()
	f := newPromotionFixture(t)
	candidate, err := f.promote(t)
	require.NoError(t, err)
	row := promotionRow(t, f, candidate)
	now := f.service.now()
	token := uuid.New()
	q := repo.New(f.db)
	_, err = q.ClaimIntake(t.Context(), repo.ClaimIntakeParams{ID: row.ID, Now: conv.ToPGTimestamptz(now), LeaseUntil: conv.ToPGTimestamptz(now.Add(time.Minute)), LeaseToken: token})
	require.NoError(t, err)
	requireGuideReserved(t, f, row, now)
	requireGuideReserved(t, f, row, now.Add(time.Hour))
	var receipt repo.FinishIntakeParams
	receipt.ID = row.ID
	receipt.LeaseToken = token
	receipt.FiledAt = conv.ToPGTimestamptz(now)
	receipt.IssueUrl = conv.ToPGText("https://linear.app/example/issue/GRW-1")
	written, err := q.FinishIntake(t.Context(), receipt)
	require.NoError(t, err)
	require.EqualValues(t, 1, written)
	final := promotionRow(t, f, candidate)
	require.Zero(t, final.DocsAttempts)
	require.Equal(t, docsOutcomeFactory, final.DocsOutcome.String)
}

func TestDispatchIntakeSkipsUnpublishedOverlay(t *testing.T) {
	t.Parallel()
	f := newPromotionFixture(t)
	intake := &recordingIntake{mu: sync.Mutex{}, configured: true, issues: nil, err: nil}
	f.service.WithIntake(intake)
	candidate, err := f.promote(t)
	require.NoError(t, err)
	row := promotionRow(t, f, candidate)
	entry, err := f.service.registry.Get(t.Context(), row.RegistryEntryID.UUID)
	require.NoError(t, err)
	_, err = f.service.registry.SetPublished(t.Context(), entry.ID, mcpregistry.Token(entry), false)
	require.NoError(t, err)

	require.NoError(t, f.service.DispatchIntake(t.Context()))
	require.Empty(t, intake.issues)
	row = promotionRow(t, f, candidate)
	require.Equal(t, "superseded", row.IntakeError.String)
	require.False(t, row.IntakeFiledAt.Valid)
	status, err := f.service.Status(t.Context())
	require.NoError(t, err)
	require.Zero(t, status.PendingIntake)
}

func TestDispatchIntakeParksPermanentFailure(t *testing.T) {
	t.Parallel()
	f := newPromotionFixture(t)
	intake := &recordingIntake{mu: sync.Mutex{}, configured: true, issues: nil, err: linear.PermanentError("invalid_metadata")}
	f.service.WithIntake(intake)
	candidate, err := f.promote(t)
	require.NoError(t, err)

	require.Error(t, f.service.DispatchIntake(t.Context()))
	row := promotionRow(t, f, candidate)
	require.True(t, row.IntakeNeedsAttention)
	require.Equal(t, "invalid_metadata", row.IntakeError.String)
	require.False(t, row.IntakeLeaseToken.Valid, "the lease is released")
}
