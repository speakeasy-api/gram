package skills

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/o11y"
	"github.com/speakeasy-api/gram/server/internal/skills/repo"
)

// SummaryRepairReport lists the skills whose summary was, or in a dry run
// would be, reset to the description of their current authored version.
type SummaryRepairReport struct {
	DryRun   bool                   `json:"dry_run"`
	Repaired int                    `json:"repaired"`
	Skills   []SummaryRepairedSkill `json:"skills"`
}

type SummaryRepairedSkill struct {
	ProjectID string `json:"project_id"`
	SkillID   string `json:"skill_id"`
}

// RepairCapturedSkillSummaries resets summaries that a capture wrote while
// captured versions could outrank authored ones; see the
// ListCapturedSkillSummaryRepairCandidates query for the exact conditions.
// An invalid projectID covers every project. capturedBefore is when
// authored-first ranking was deployed: only captures recorded before it could
// have written a summary.
//
// A dry run only reads candidates and takes no locks. An apply repairs each
// candidate in its own transaction: it locks the skill row the way skill
// writes do, then rechecks and updates it, so a concurrent capture, new
// version or details edit is either seen by the recheck or waits for it.
func RepairCapturedSkillSummaries(ctx context.Context, db *pgxpool.Pool, projectID uuid.NullUUID, capturedBefore time.Time, dryRun bool) (*SummaryRepairReport, error) {
	if capturedBefore.IsZero() {
		return nil, errors.New("a capture cutoff time is required")
	}
	cutoff := conv.ToPGTimestamptz(capturedBefore)
	candidates, err := repo.New(db).ListCapturedSkillSummaryRepairCandidates(ctx, repo.ListCapturedSkillSummaryRepairCandidatesParams{ProjectID: projectID, CapturedBefore: cutoff})
	if err != nil {
		return nil, fmt.Errorf("list skill summary repair candidates: %w", err)
	}
	report := &SummaryRepairReport{DryRun: dryRun, Repaired: 0, Skills: make([]SummaryRepairedSkill, 0, len(candidates))}
	for _, candidate := range candidates {
		repaired := true
		if !dryRun {
			repaired, err = repairCapturedSkillSummary(ctx, db, candidate.ProjectID, candidate.ID, cutoff)
			if err != nil {
				return report, err
			}
		}
		if repaired {
			report.Repaired++
			report.Skills = append(report.Skills, SummaryRepairedSkill{ProjectID: candidate.ProjectID.String(), SkillID: candidate.ID.String()})
		}
	}
	return report, nil
}

func repairCapturedSkillSummary(ctx context.Context, db *pgxpool.Pool, projectID, skillID uuid.UUID, capturedBefore pgtype.Timestamptz) (bool, error) {
	tx, err := db.Begin(ctx)
	if err != nil {
		return false, fmt.Errorf("begin skill summary repair: %w", err)
	}
	defer o11y.NoLogDefer(func() error { return tx.Rollback(ctx) })
	queries := repo.New(tx)

	if _, err := queries.GetSkillForUpdate(ctx, repo.GetSkillForUpdateParams{ProjectID: projectID, ID: skillID}); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return false, nil
		}
		return false, fmt.Errorf("lock skill %s for summary repair: %w", skillID, err)
	}
	_, err = queries.RepairCapturedSkillSummary(ctx, repo.RepairCapturedSkillSummaryParams{ProjectID: projectID, ID: skillID, CapturedBefore: capturedBefore})
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("repair summary of skill %s: %w", skillID, err)
	}
	if err := tx.Commit(ctx); err != nil {
		return false, fmt.Errorf("commit summary repair of skill %s: %w", skillID, err)
	}
	return true, nil
}
