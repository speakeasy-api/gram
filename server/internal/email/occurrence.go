package email

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/speakeasy-api/gram/server/internal/email/repo"
)

// ErrInvalidOccurrence indicates an event without a stable key or original
// observation time. Substituting the retry time could replay suppressed work.
var ErrInvalidOccurrence = errors.New("email: occurrence key and observed time are required")

// RecordOccurrence durably preserves the first observed time for an organization
// event. Call this before checking eligibility, including while suppressed, and
// pass the returned timestamp to WithQueuedAt on every delivery attempt. The key
// must identify a logical event (including its billing period and generation),
// never a retry, recipient, or cache entry. Records have no TTL: deleting them
// would allow previously suppressed occurrences to become fresh work again.
// This records routine email only. ErrSuppressed is returned after its sticky
// suppression decision commits and must be treated as a terminal skip.
func (p *DatabaseEligibility) RecordOccurrence(ctx context.Context, orgID, eventKey string, observedAt time.Time) (time.Time, error) {
	return p.RecordObservedOccurrence(ctx, orgID, eventKey, observedAt, false)
}

// RecordObservedOccurrence also retains suppression seen by a separate collector.
// The release transaction may have committed before this activity even starts.
func (p *DatabaseEligibility) RecordObservedOccurrence(ctx context.Context, orgID, eventKey string, observedAt time.Time, suppressedAtObservation bool) (time.Time, error) {
	if orgID == "" {
		return time.Time{}, ErrMissingOrganization
	}
	if strings.TrimSpace(eventKey) == "" || observedAt.IsZero() {
		return time.Time{}, ErrInvalidOccurrence
	}
	ctx, cancel := context.WithTimeout(ctx, admissionTimeout)
	defer cancel()
	beginner, ok := p.connection(ctx).(interface {
		BeginTx(context.Context, pgx.TxOptions) (pgx.Tx, error)
	})
	if !ok {
		return time.Time{}, errors.New("email: occurrence recording requires a transaction")
	}
	tx, err := beginner.BeginTx(ctx, pgx.TxOptions{
		IsoLevel:       pgx.ReadCommitted,
		AccessMode:     pgx.ReadWrite,
		DeferrableMode: pgx.NotDeferrable,
		BeginQuery:     "",
		CommitQuery:    "",
	})
	if err != nil {
		return time.Time{}, fmt.Errorf("begin email occurrence: %w", err)
	}
	defer func() {
		releaseCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), admissionCleanupTimeout)
		defer cancel()
		_ = tx.Rollback(releaseCtx)
	}()
	queries := repo.New(tx)
	// A release may already hold the organization lock and have dated its
	// cutoff. Remember suppression visible when recording starts, even if the
	// observation clock is ahead of that cutoff and the lock wait outlasts it.
	initialState, err := queries.GetOrganizationEmailEligibility(ctx, orgID)
	if err != nil {
		return time.Time{}, fmt.Errorf("read initial email occurrence eligibility: %w", err)
	}
	if _, err := queries.LockOrganizationEmailAdmission(ctx, orgID); err != nil {
		return time.Time{}, fmt.Errorf("lock email occurrence admission: %w", err)
	}
	// Read in a new statement after the lock wait. Never lock the trial row:
	// lifecycle writers can hold it while waiting for this organization lock.
	state, err := queries.GetOrganizationEmailEligibility(ctx, orgID)
	if err != nil {
		return time.Time{}, fmt.Errorf("read email occurrence eligibility: %w", err)
	}
	occurrence, err := queries.RecordOrganizationEmailOccurrence(ctx, repo.RecordOrganizationEmailOccurrenceParams{
		OrganizationID: pgtype.Text{String: orgID, Valid: true},
		EventKey:       eventKey,
		CreatedAt:      pgtype.Timestamptz{Time: observedAt, InfinityModifier: pgtype.Finite, Valid: true},
	})
	if err != nil {
		return time.Time{}, fmt.Errorf("record organization email occurrence: %w", err)
	}
	manuallySuppressed := initialState.ManuallySuppressed || state.ManuallySuppressed
	trialDemoted := initialState.TrialDemoted || state.TrialDemoted
	historicallySuppressed := (initialState.NonMarketingEmailSuppressionCutoffAt.Valid && !occurrence.CreatedAt.Time.After(initialState.NonMarketingEmailSuppressionCutoffAt.Time)) ||
		(state.NonMarketingEmailSuppressionCutoffAt.Valid && !occurrence.CreatedAt.Time.After(state.NonMarketingEmailSuppressionCutoffAt.Time))
	suppressed := suppressedAtObservation || occurrence.SuppressedAt.Valid || manuallySuppressed || trialDemoted || historicallySuppressed
	if suppressed {
		if err := NewDatabaseEligibility(tx).SuppressOccurrence(WithConnection(ctx, tx), orgID, eventKey); err != nil {
			return time.Time{}, fmt.Errorf("suppress organization email occurrence: %w", err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return time.Time{}, fmt.Errorf("commit organization email occurrence: %w", err)
	}
	if suppressed {
		reason := "recorded_occurrence"
		switch {
		case suppressedAtObservation:
			reason = "suppressed_at_observation"
		case manuallySuppressed:
			reason = "manual"
		case trialDemoted:
			reason = "trial_demoted"
		case historicallySuppressed:
			reason = "historical_cutoff"
		}
		return occurrence.CreatedAt.Time, &suppressionError{reason: reason}
	}
	return occurrence.CreatedAt.Time, nil
}

// SuppressOccurrence permanently consumes a recorded routine-email event after
// a later eligibility check or dispatch rejects it. Persist this decision before
// retiring cache reservations so cache loss cannot replay the occurrence.
func (p *DatabaseEligibility) SuppressOccurrence(ctx context.Context, orgID, eventKey string) error {
	if orgID == "" {
		return ErrMissingOrganization
	}
	if strings.TrimSpace(eventKey) == "" {
		return ErrInvalidOccurrence
	}
	affected, err := repo.New(p.connection(ctx)).MarkOrganizationEmailOccurrenceSuppressed(ctx, repo.MarkOrganizationEmailOccurrenceSuppressedParams{
		OrganizationID: pgtype.Text{String: orgID, Valid: true},
		EventKey:       eventKey,
	})
	if err != nil {
		return fmt.Errorf("mark organization email occurrence suppressed: %w", err)
	}
	if affected != 1 {
		return fmt.Errorf("suppress unrecorded organization email occurrence: %w", pgx.ErrNoRows)
	}
	return nil
}
