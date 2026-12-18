package admin

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	gen "github.com/speakeasy-api/gram/server/gen/admin"
	"github.com/speakeasy-api/gram/server/internal/admin/repo"
	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/o11y"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

// SetEmailSuppressionWritesEnabled configures the default-off rollout gate shared
// by staff HTTP and Admin MCP writes.
func (s *Service) SetEmailSuppressionWritesEnabled(enabled bool) {
	s.emailSuppressionWritesEnabled = enabled
}

// RequireEmailSuppressionWrites refuses manual changes until every sender enforces them.
func (s *Service) RequireEmailSuppressionWrites() error {
	if !s.emailSuppressionWritesEnabled {
		return oops.E(oops.CodeUnavailable, nil, "manual email suppression writes are disabled")
	}
	return nil
}

// OrganizationEmailSuppressionState keeps manual and automatic suppression independent.
type OrganizationEmailSuppressionState = audit.OrganizationEmailSuppressionSnapshot

// ReadOrganizationEmailSuppression optionally locks only the organization, never the trial.
func ReadOrganizationEmailSuppression(ctx context.Context, db repo.DBTX, id string, lock bool) (OrganizationEmailSuppressionState, error) {
	queries := repo.New(db)
	if lock {
		if _, err := queries.LockOrganizationEmailSuppression(ctx, id); err != nil {
			return OrganizationEmailSuppressionState{}, fmt.Errorf("lock organization email suppression: %w", err)
		}
	}
	row, err := queries.GetOrganizationEmailSuppression(ctx, id)
	if err != nil {
		return OrganizationEmailSuppressionState{}, fmt.Errorf("read organization email suppression: %w", err)
	}
	state := OrganizationEmailSuppressionState{OrganizationID: row.ID, ManualAt: nil, Automatic: row.AutomaticallySuppressed}
	if row.NonMarketingEmailSuppressedAt.Valid {
		state.ManualAt = &row.NonMarketingEmailSuppressedAt.Time
	}
	return state, nil
}

// SetOrganizationEmailSuppressionTx changes only manual suppression and writes an internal
// staff audit event atomically. No email, webhook, or trial mutation is performed.
func SetOrganizationEmailSuppressionTx(ctx context.Context, tx pgx.Tx, id string, suppressed bool, actor urn.Principal, displayName *string) (OrganizationEmailSuppressionState, error) {
	before, err := ReadOrganizationEmailSuppression(ctx, tx, id, true)
	if err != nil {
		return before, err
	}
	if (before.ManualAt != nil) == suppressed {
		return before, nil
	}
	err = repo.New(tx).SetOrganizationEmailSuppression(ctx, repo.SetOrganizationEmailSuppressionParams{ID: id, Suppressed: suppressed})
	if err != nil {
		return before, fmt.Errorf("set manual email suppression: %w", err)
	}
	after, err := ReadOrganizationEmailSuppression(ctx, tx, id, false)
	if err != nil {
		return before, err
	}
	if err := audit.NewLogger().LogOrganizationEmailSuppressionUpdated(ctx, tx, audit.LogOrganizationEmailSuppressionUpdatedEvent{
		OrganizationID:             id,
		Actor:                      actor,
		ActorDisplayName:           displayName,
		OrganizationSnapshotBefore: &before,
		OrganizationSnapshotAfter:  &after,
	}); err != nil {
		return before, fmt.Errorf("audit manual email suppression: %w", err)
	}
	return after, nil
}

func (s *Service) SetOrganizationEmailSuppression(ctx context.Context, payload *gen.SetOrganizationEmailSuppressionPayload) (*gen.AdminOrganization, error) {
	if err := s.RequireEmailSuppressionWrites(); err != nil {
		return nil, err
	}
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "begin email suppression change")
	}
	defer o11y.NoLogDefer(func() error { return tx.Rollback(ctx) })
	actor, displayName, _ := adminActor(ctx)
	if _, err := SetOrganizationEmailSuppressionTx(ctx, tx, payload.ID, payload.Suppressed, actor, displayName); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, oops.C(oops.CodeNotFound)
		}
		return nil, oops.E(oops.CodeUnexpected, err, "set manual email suppression").LogError(ctx, s.logger)
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "commit email suppression change")
	}
	return s.GetOrganization(ctx, &gen.GetOrganizationPayload{AdminSessionToken: nil, IDOrSlug: payload.ID})
}
