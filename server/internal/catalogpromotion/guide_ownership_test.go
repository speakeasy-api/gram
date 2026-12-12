package catalogpromotion

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/o11y"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	delivery "github.com/speakeasy-api/gram/server/internal/thirdparty/catalogpromotion"
	"github.com/speakeasy-api/gram/server/internal/thirdparty/linear"
)

func validateGuideRetry(t *testing.T, f promotionFixture, candidate Candidate) error {
	t.Helper()
	id, err := uuid.Parse(candidate.ID)
	require.NoError(t, err)
	tx := testenv.BeginTx(t, t.Context(), f.db)
	defer o11y.NoLogDefer(func() error { return tx.Rollback(context.WithoutCancel(t.Context())) })
	_, err = f.service.ValidateDocsRetryTx(t.Context(), tx, f.target.OrganizationID, id, candidate.DocsRevision)
	return err
}

func TestIntakeHandsUnrequestedGuideToFactory(t *testing.T) {
	t.Parallel()
	f := newPromotionFixture(t)
	r := &recordingDelivery{}
	f.service.delivery = r
	intake := &recordingIntake{mu: sync.Mutex{}, configured: true, issues: nil, err: nil}
	f.service.WithIntake(intake)
	_, err := f.promote(t)
	require.NoError(t, err)

	// Docs delivery runs before intake in the hourly activity; the guide waits
	// for the ticket instead of racing it.
	require.NoError(t, f.service.Dispatch(t.Context()))
	require.Empty(t, r.guides)
	require.Equal(t, "pending", deliveryCandidate(t, f).DocsStatus)

	require.NoError(t, f.service.DispatchIntake(t.Context()))
	require.Len(t, intake.issues, 1)
	require.Contains(t, intake.issues[0].Description, "the guide is yours")
	candidate := deliveryCandidate(t, f)
	require.Equal(t, "factory", candidate.DocsStatus)
	require.Empty(t, candidate.DocsURL)
	require.Empty(t, candidate.DeliveryError)
	require.False(t, candidate.DocsRetryAllowed)
	require.ErrorIs(t, validateGuideRetry(t, f, candidate), ErrConflict, "promotion refuses retries for a factory-owned guide")

	f.service.now = func() time.Time { return f.health.now.Add(30 * 24 * time.Hour) }
	require.NoError(t, f.service.Dispatch(t.Context()))
	require.Empty(t, r.guides, "promotion never files a guide draft the factory owns")
	status, err := f.service.Status(t.Context())
	require.NoError(t, err)
	require.Zero(t, status.PendingDocs)
	require.Zero(t, status.NeedsAttention)
}

func TestIntakeLeavesRequestedGuideWithPromotion(t *testing.T) {
	t.Parallel()
	f := newPromotionFixture(t)
	r := &recordingDelivery{}
	f.service.delivery = r
	intake := &recordingIntake{mu: sync.Mutex{}, configured: false, issues: nil, err: nil}
	f.service.WithIntake(intake)
	_, err := f.promote(t)
	require.NoError(t, err)

	// Without a configured intake client nothing holds the guide.
	require.NoError(t, f.service.Dispatch(t.Context()))
	require.Len(t, r.guides, 1)
	requested := deliveryCandidate(t, f)
	require.Equal(t, "queued", requested.DocsStatus)

	intake.configured = true
	require.NoError(t, f.service.DispatchIntake(t.Context()))
	require.Len(t, intake.issues, 1)
	candidate := deliveryCandidate(t, f)
	require.Equal(t, "queued", candidate.DocsStatus)
	require.Equal(t, requested.DocsURL, candidate.DocsURL)
	require.Equal(t, requested.DocsQueuedAt, candidate.DocsQueuedAt)
	require.Contains(t, intake.issues[0].Description, "Promotion is keeping ownership")
}

func TestIntakeLeavesGuideInReviewWithPromotion(t *testing.T) {
	t.Parallel()
	f := newPromotionFixture(t)
	r := &recordingDelivery{result: guideInReview}
	f.service.delivery = r
	intake := &recordingIntake{mu: sync.Mutex{}, configured: false, issues: nil, err: nil}
	f.service.WithIntake(intake)
	_, err := f.promote(t)
	require.NoError(t, err)
	require.NoError(t, f.service.Dispatch(t.Context()))
	require.Equal(t, "guide_in_review", deliveryCandidate(t, f).DocsStatus)

	// A failed daily check clears the outcome but does not transfer ownership.
	intake.configured = true
	f.service.now = func() time.Time { return f.health.now.Add(25 * time.Hour) }
	r.err = &delivery.DeliveryError{Kind: delivery.ErrorTransient, Code: "request_failed"}
	require.Error(t, f.service.Dispatch(t.Context()))
	require.Len(t, r.guides, 2)

	require.NoError(t, f.service.DispatchIntake(t.Context()))
	require.Len(t, intake.issues, 1)
	require.Equal(t, "retrying", deliveryCandidate(t, f).DocsStatus)
	require.Contains(t, intake.issues[0].Description, "Promotion is keeping ownership")

	// The pull request closes unmerged: promotion still owns the guide and
	// requests it as normal.
	r.result = delivery.GuideResult{}
	r.err = nil
	f.service.now = func() time.Time { return f.health.now.Add(50 * time.Hour) }
	require.NoError(t, f.service.Dispatch(t.Context()))
	require.Len(t, r.guides, 3)
	require.Equal(t, "queued", deliveryCandidate(t, f).DocsStatus)
}

func TestIntakeLeavesFailedGuideEligibleForRetry(t *testing.T) {
	t.Parallel()
	f := newPromotionFixture(t)
	r := &recordingDelivery{err: &delivery.DeliveryError{Kind: delivery.ErrorPermanent, Code: "marker_conflict"}}
	f.service.delivery = r
	intake := &recordingIntake{mu: sync.Mutex{}, configured: false, issues: nil, err: nil}
	f.service.WithIntake(intake)
	_, err := f.promote(t)
	require.NoError(t, err)
	require.Error(t, f.service.Dispatch(t.Context()))
	failed := deliveryCandidate(t, f)
	require.Equal(t, "needs_attention", failed.DocsStatus)
	require.True(t, failed.DocsRetryAllowed)

	// A failed attempt may have left a GitHub issue without its draft label.
	intake.configured = true
	require.NoError(t, f.service.DispatchIntake(t.Context()))
	candidate := deliveryCandidate(t, f)
	require.Equal(t, "needs_attention", candidate.DocsStatus)
	require.Equal(t, failed.DeliveryError, candidate.DeliveryError)
	require.Equal(t, failed.DocsRevision, candidate.DocsRevision)
	require.True(t, candidate.DocsRetryAllowed)
	retryGuide(t, f, candidate)
	r.err = nil
	require.NoError(t, f.service.Dispatch(t.Context()))
	require.Len(t, r.guides, 2)
	require.Equal(t, "queued", deliveryCandidate(t, f).DocsStatus)
}

func TestParkedIntakeReleasesGuideToPromotion(t *testing.T) {
	t.Parallel()
	f := newPromotionFixture(t)
	r := &recordingDelivery{}
	f.service.delivery = r
	intake := &recordingIntake{mu: sync.Mutex{}, configured: true, issues: nil, err: linear.PermanentError("invalid_metadata")}
	f.service.WithIntake(intake)
	_, err := f.promote(t)
	require.NoError(t, err)

	require.Error(t, f.service.DispatchIntake(t.Context()))
	require.NoError(t, f.service.Dispatch(t.Context()))
	require.Len(t, r.guides, 1, "a parked ticket does not hold the guide")
	require.Equal(t, "queued", deliveryCandidate(t, f).DocsStatus)
}
