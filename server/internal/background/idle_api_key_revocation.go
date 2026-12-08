package background

import (
	"context"
	"fmt"
	"time"

	"go.temporal.io/sdk/workflow"

	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/keys"
	tenv "github.com/speakeasy-api/gram/server/internal/temporal"
)

const (
	// idleAPIKeyRevocationPageSize bounds the keys one query lists and one
	// transaction revokes. A run works through every idle key in pages of
	// this size until it finishes or reaches the time budget.
	idleAPIKeyRevocationPageSize int32 = 1000

	// idleAPIKeyRevocationTimeBudget leaves room inside the activity timeout
	// for the last transaction and the reporting budget.
	idleAPIKeyRevocationTimeBudget = 8 * time.Minute

	// idleAPIKeyRevocationReportBudget bounds the recounts and dry-run log
	// lines after revocation. With the time budget it stays a minute inside
	// the activity timeout, so the run returns what it revoked.
	idleAPIKeyRevocationReportBudget = time.Minute
)

var idleAPIKeyRevocation = hourlyCleanup{
	name:            "idle-api-key-revocation",
	interval:        24 * time.Hour,
	activityTimeout: 10 * time.Minute,
	// One attempt: the time budget caps how long one day's run revokes keys,
	// and each retry would get a full budget of its own. Revocation is safe
	// to repeat, so a failed run's remaining keys wait for the next day.
	maxAttempts:        1,
	retryInterval:      time.Minute,
	backoffCoefficient: 2,
	schedulingMargin:   7 * time.Minute,
}

// IdleAPIKeyRevocationWorkflow revokes idle API keys under the rule on
// keys.IdleAPIKeyRevocation, or only reports them for organizations where the
// feature.FlagIdleAPIKeyRevocationDryRun kill switch is on or cannot be read.
// One global daily schedule and one activity cost about 60 Temporal actions
// per month per namespace, fixed rather than scaling with organizations or
// keys.
func IdleAPIKeyRevocationWorkflow(ctx workflow.Context) (keys.IdleAPIKeyRevocationReport, error) {
	ctx = workflow.WithActivityOptions(ctx, idleAPIKeyRevocation.activityOptions())
	var a *Activities
	var report keys.IdleAPIKeyRevocationReport
	err := workflow.ExecuteActivity(ctx, a.RevokeIdleAPIKeys).Get(ctx, &report)
	return report, err
}

// RevokeIdleAPIKeys runs one idle key revocation pass over every idle key, bounded by the time budget.
func (a *Activities) RevokeIdleAPIKeys(ctx context.Context) (keys.IdleAPIKeyRevocationReport, error) {
	report, err := keys.IdleAPIKeyRevocation{
		DB:                   a.db,
		Audit:                a.auditLogger,
		Flags:                a.features,
		Logger:               a.logger,
		InternalOrganization: a.staffOrg,
		PageSize:             idleAPIKeyRevocationPageSize,
		TimeBudget:           idleAPIKeyRevocationTimeBudget,
		ReportBudget:         idleAPIKeyRevocationReportBudget,
		Now:                  time.Now,
		// The workflow result carries the report, so it stays a count.
		ListRevokedKeys: false,
	}.Run(ctx)
	a.logger.InfoContext(ctx, "idle api key revocation run finished",
		attr.SlogIdleAPIKeysRevoked(report.Revoked),
		attr.SlogIdleAPIKeysDryRun(report.DryRun),
		attr.SlogIdleAPIKeysOutOfTime(report.OutOfTime),
	)
	if err != nil {
		return report, fmt.Errorf("revoke idle api keys: %w", err)
	}
	return report, nil
}

// AddIdleAPIKeyRevocationSchedule installs the daily idle key revocation for
// this task queue.
func AddIdleAPIKeyRevocationSchedule(ctx context.Context, temporalEnv *tenv.Environment) error {
	return idleAPIKeyRevocation.ensureSchedule(ctx, temporalEnv, IdleAPIKeyRevocationWorkflow)
}
