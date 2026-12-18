package organizations

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/speakeasy-api/gram/server/internal/email"
	emailrepo "github.com/speakeasy-api/gram/server/internal/email/repo"
	"github.com/speakeasy-api/gram/server/internal/o11y"
	orgrepo "github.com/speakeasy-api/gram/server/internal/organizations/repo"
)

// onboardingOccurrence allocates one durable identity per rolling 24-hour
// window. Redis eviction and retries cannot change its observation time or
// resurrect a suppressed operation; a later operation gets a fresh identity.
func (s *Service) onboardingOccurrence(ctx context.Context, orgID, recipientKey string) (string, time.Time, error) {
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return "", time.Time{}, fmt.Errorf("begin onboarding occurrence: %w", err)
	}
	defer o11y.NoLogDefer(func() error {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), enterpriseAdminOnboardingCacheTimeout)
		defer cancel()
		return tx.Rollback(cleanup)
	})
	queries := orgrepo.New(tx)
	// Observe before waiting for a suppression writer. Otherwise a request
	// arriving while suppressed could become fresh work after the writer releases it.
	observation, err := queries.GetOnboardingEmailObservationTime(ctx)
	if err != nil {
		return "", time.Time{}, fmt.Errorf("date onboarding occurrence: %w", err)
	}
	initialState, err := emailrepo.New(tx).GetOrganizationEmailEligibility(ctx, orgID)
	if err != nil {
		return "", time.Time{}, fmt.Errorf("read onboarding eligibility: %w", err)
	}
	if _, err := queries.LockOrganizationForAdminConfiguration(ctx, orgID); err != nil {
		return "", time.Time{}, fmt.Errorf("lock onboarding occurrence: %w", err)
	}
	prefix := "enterprise-admin-onboarding:" + recipientKey + ":"
	recent, err := queries.GetRecentOnboardingEmailOccurrence(ctx, orgrepo.GetRecentOnboardingEmailOccurrenceParams{
		OrganizationID: pgtype.Text{String: orgID, Valid: true}, EventPrefix: prefix,
	})
	key, observedAt := recent.EventKey, recent.CreatedAt.Time
	firstWindow := errors.Is(err, pgx.ErrNoRows)
	if firstWindow || (err == nil && !observation.Time.Before(observedAt.Add(enterpriseAdminOnboardingIdempotencyTTL))) {
		key = prefix + uuid.NewString()
		if firstWindow {
			key = prefix + "legacy"
		}
		observedAt = observation.Time
		_, err = emailrepo.New(tx).RecordOrganizationEmailOccurrence(ctx, emailrepo.RecordOrganizationEmailOccurrenceParams{
			OrganizationID: pgtype.Text{String: orgID, Valid: true}, EventKey: key,
			CreatedAt: pgtype.Timestamptz{Time: observedAt, InfinityModifier: pgtype.Finite, Valid: true},
		})
	}
	if err != nil {
		return "", time.Time{}, fmt.Errorf("reserve onboarding occurrence: %w", err)
	}
	// Check again under the lock and persist the decision with allocation.
	// A release between allocation and RecordOccurrence cannot erase it.
	policy := email.NewDatabaseEligibility(tx)
	eligibilityErr := policy.Check(email.WithConnection(ctx, tx), orgID, email.EnterpriseAdminOnboarding{SetupLink: ""}, observedAt)
	if eligibilityErr != nil && !errors.Is(eligibilityErr, email.ErrSuppressed) {
		return "", time.Time{}, fmt.Errorf("check onboarding occurrence eligibility: %w", eligibilityErr)
	}
	initialCutoff := initialState.NonMarketingEmailSuppressionCutoffAt
	if initialState.ManuallySuppressed || initialState.TrialDemoted ||
		(initialCutoff.Valid && !observedAt.After(initialCutoff.Time)) || errors.Is(eligibilityErr, email.ErrSuppressed) {
		if err := email.NewDatabaseEligibility(tx).SuppressOccurrence(email.WithConnection(ctx, tx), orgID, key); err != nil {
			return "", time.Time{}, fmt.Errorf("retire initially suppressed onboarding occurrence: %w", err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return "", time.Time{}, fmt.Errorf("commit onboarding occurrence: %w", err)
	}
	observedAt, err = email.NewDatabaseEligibility(s.db).RecordOccurrence(ctx, orgID, key, observedAt)
	if err != nil {
		return key, observedAt, fmt.Errorf("record onboarding occurrence eligibility: %w", err)
	}
	return key, observedAt, nil
}
