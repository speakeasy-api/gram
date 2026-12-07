package admin

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"

	gen "github.com/speakeasy-api/gram/server/gen/admin"
	"github.com/speakeasy-api/gram/server/internal/admin/repo"
	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/o11y"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/secretbackfills/riskresultsplaintext"
)

const (
	secretBackfillRiskResultsPlaintext = "risk_results_plaintext"

	// riskResultsPlaintextPageSize is the most findings one statement reads
	// and updates. Each page commits on its own.
	riskResultsPlaintextPageSize = 1000

	// riskResultsPlaintextBudget is how long one call keeps starting pages.
	// The table is large, so the page calls again until the walk ends, and
	// each call stays well inside request and pool timeouts.
	riskResultsPlaintextBudget = 40 * time.Second

	// riskResultsPlaintextCountTimeout bounds the whole-table count, which
	// outlasts the pool's statement timeout on a large table.
	riskResultsPlaintextCountTimeout = 5 * time.Minute
)

func (s *Service) GetRiskResultsPlaintextCleanup(ctx context.Context, _ *gen.GetRiskResultsPlaintextCleanupPayload) (*gen.AdminRiskResultsPlaintextCleanup, error) {
	counts, err := riskresultsplaintext.Count(ctx, s.db, riskResultsPlaintextCountTimeout)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "count what the risk results plaintext cleanup has left").LogError(ctx, s.logger)
	}

	return &gen.AdminRiskResultsPlaintextCleanup{
		Plaintext:          counts.Plaintext,
		ShadowMcpLocations: counts.ShadowMCPLocations,
		AccountEmails:      counts.AccountEmails,
	}, nil
}

func (s *Service) RunRiskResultsPlaintextCleanup(ctx context.Context, payload *gen.RunRiskResultsPlaintextCleanupPayload) (*gen.AdminRiskResultsPlaintextCleanupRun, error) {
	subject, err := secretBackfillOperator(ctx)
	if err != nil {
		return nil, err
	}

	after := uuid.Nil
	if payload.AfterID != nil {
		after, err = uuid.Parse(*payload.AfterID)
		if err != nil {
			return nil, oops.E(oops.CodeBadRequest, err, "after_id is not a finding id")
		}
	}

	auditAttrs := secretBackfillAuditAttrs(secretBackfillRiskResultsPlaintext, subject, "")
	progress, err := s.runRiskResultsPlaintext(ctx, after, func() {
		s.logger.InfoContext(ctx, "risk results plaintext cleanup started", auditAttrs...)
	})
	if errors.Is(err, errSecretBackfillRunning) {
		return nil, oops.E(oops.CodeConflict, err, "%s", err.Error()).LogInfo(ctx, s.logger)
	}

	// Pages commit on their own, so a failed call may still have written.
	outcome := slices.Concat(auditAttrs, []any{attr.SlogDBUpdatedRowsCount(progress.Scrubbed)})
	if err != nil {
		s.logger.ErrorContext(ctx, "risk results plaintext cleanup stopped", slices.Concat(outcome, []any{attr.SlogError(err)})...)
		return nil, oops.E(oops.CodeUnexpected, err, "the cleanup stopped after updating %d findings; apply again to continue", progress.Scrubbed)
	}
	s.logger.InfoContext(ctx, "risk results plaintext cleanup applied", outcome...)

	var next *string
	if progress.Next != uuid.Nil {
		next = new(progress.Next.String())
	}

	return &gen.AdminRiskResultsPlaintextCleanupRun{
		Scanned:     progress.Scanned,
		Scrubbed:    progress.Scrubbed,
		NextAfterID: next,
	}, nil
}

// runRiskResultsPlaintext runs one bounded call on a connection of its own,
// holding a session lock for the whole call. Pages commit on that connection,
// so it is never idle in a transaction, and closing it releases the lock
// however the call ends.
func (s *Service) runRiskResultsPlaintext(ctx context.Context, after uuid.UUID, started func()) (riskresultsplaintext.Progress, error) {
	none := riskresultsplaintext.Progress{Scanned: 0, Scrubbed: 0, Next: after}
	runCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), riskResultsPlaintextBudget+time.Minute)
	defer cancel()

	pooled, err := s.db.Acquire(runCtx)
	if err != nil {
		return none, fmt.Errorf("acquire a connection: %w", err)
	}
	conn := pooled.Hijack()
	defer o11y.NoLogDefer(func() error { return conn.Close(context.WithoutCancel(runCtx)) })

	locked, err := repo.New(conn).AdminTryLockSecretBackfillSession(runCtx, secretBackfillRiskResultsPlaintext)
	if err != nil {
		return none, fmt.Errorf("take the cleanup lock: %w", err)
	}
	if !locked {
		return none, errSecretBackfillRunning
	}
	started()

	progress, err := riskresultsplaintext.Scrub(runCtx, conn, after, riskResultsPlaintextPageSize, time.Now().Add(riskResultsPlaintextBudget))
	if err != nil {
		return progress, fmt.Errorf("apply the risk results plaintext cleanup: %w", err)
	}
	return progress, nil
}
