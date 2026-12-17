package admin

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/speakeasy-api/gram/server/internal/admin/repo"
	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/orglifecycle"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

var (
	ErrLifecycleConflict           = orglifecycle.ErrConflict
	ErrLifecycleTransition         = errors.New("organization lifecycle transition is not allowed")
	ErrLifecycleAutomationDisabled = errors.New("organization lifecycle automation is disabled")
)

type LifecycleOutcome = orglifecycle.Outcome

const (
	LifecycleOutcomeSucceeded = orglifecycle.OutcomeSucceeded
	LifecycleOutcomeFailed    = orglifecycle.OutcomeFailed
	LifecycleOutcomeSkipped   = orglifecycle.OutcomeSkipped
)

type OrganizationLifecycleState = orglifecycle.State

type OrganizationLifecycleRequest struct {
	OrganizationID     string        `json:"organization_id"`
	ExpectedGeneration int64         `json:"expected_generation"`
	OperationID        string        `json:"operation_id"`
	Action             string        `json:"action"`
	Reason             string        `json:"reason"`
	Actor              urn.Principal `json:"actor"`
	ActorDisplayName   *string       `json:"actor_display_name"`
	Automated          bool          `json:"automated"`
	AutomationEnabled  bool          `json:"automation_enabled"`
	Eligible           bool          `json:"eligible"`
	// FreshAuthority attests that recovery uses newly established authority, never revoked credentials.
	FreshAuthority   bool             `json:"fresh_authority"`
	LastActivityAt   *time.Time       `json:"last_activity_at"`
	PlannedDisableAt *time.Time       `json:"planned_disable_at"`
	OutcomeKey       string           `json:"outcome_key"`
	Outcome          LifecycleOutcome `json:"outcome"`
}

// GetOrganizationLifecycleTx requires the metadata lock when its result is used
// to authorize work. Missing historical rows have no destructive deadlines.
func GetOrganizationLifecycleTx(ctx context.Context, tx pgx.Tx, organizationID string) (OrganizationLifecycleState, error) {
	state, err := orglifecycle.GetTx(ctx, tx, organizationID)
	if err != nil {
		return state, fmt.Errorf("read organization lifecycle: %w", err)
	}
	return state, nil
}

// MutateOrganizationLifecycleTx holds the same metadata lock as manual access
// writes. The caller must roll back on error and commit before external I/O.
// Automated mutations require explicit caller opt-in; the default is disabled.
func MutateOrganizationLifecycleTx(ctx context.Context, tx pgx.Tx, logger *audit.Logger, req OrganizationLifecycleRequest) (OrganizationLifecycleState, error) {
	if req.Automated && !req.AutomationEnabled {
		return OrganizationLifecycleState{}, ErrLifecycleAutomationDisabled
	}
	if req.OrganizationID == "" || req.OperationID == "" || req.Reason == "" {
		return OrganizationLifecycleState{}, ErrLifecycleTransition
	}
	access, err := LockOrganizationAccessTx(ctx, tx, req.OrganizationID)
	if err != nil {
		return OrganizationLifecycleState{}, err
	}
	before, err := GetOrganizationLifecycleTx(ctx, tx, req.OrganizationID)
	if err != nil {
		return before, err
	}
	requestJSON, err := json.Marshal(req)
	if err != nil {
		return before, fmt.Errorf("encode lifecycle request: %w", err)
	}
	fingerprint := fmt.Sprintf("%x", sha256.Sum256(requestJSON))
	queries := repo.New(tx)
	prior, err := queries.GetOrganizationLifecycleOperation(ctx, repo.GetOrganizationLifecycleOperationParams{OrganizationID: req.OrganizationID, OperationID: req.OperationID})
	if err == nil {
		if prior.RequestHash != fingerprint {
			return before, ErrLifecycleConflict
		}
		var result OrganizationLifecycleState
		if err := json.Unmarshal(prior.Result, &result); err != nil {
			return before, fmt.Errorf("decode lifecycle operation: %w", err)
		}
		if before.Generation != result.Generation {
			return before, ErrLifecycleConflict
		}
		return result, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return before, fmt.Errorf("read lifecycle operation: %w", err)
	}
	if before.Generation != req.ExpectedGeneration {
		return before, ErrLifecycleConflict
	}
	now, err := queries.OrganizationLifecycleNow(ctx)
	if err != nil {
		return before, fmt.Errorf("read lifecycle clock: %w", err)
	}
	after, err := transitionOrganizationLifecycle(before, access, req, now.Time)
	if err != nil {
		return before, err
	}
	if req.Action == "disable" || req.Action == "restore" || req.Action == "manual_suspend" || req.Action == "manual_enable" {
		access, err = setOrganizationAccessTx(ctx, tx, logger, req.OrganizationID, (req.Action == "restore" || req.Action == "manual_enable"), req.Actor, req.ActorDisplayName, req.Action == "disable" || req.Action == "restore")
		if err != nil {
			return before, err
		}
		if req.Action == "disable" {
			after.DisabledAt = access.DisabledAt
			restore := access.DisabledAt.Add(15 * 24 * time.Hour)
			retrieve := access.DisabledAt.Add(30 * 24 * time.Hour)
			after.RestoreUntil = &restore
			after.RetrieveUntil = &retrieve
		}
	}
	encoded, err := json.Marshal(after)
	if err != nil {
		return before, fmt.Errorf("encode lifecycle state: %w", err)
	}
	_, err = queries.SaveOrganizationLifecycle(ctx, repo.SaveOrganizationLifecycleParams{OrganizationID: req.OrganizationID, Generation: after.Generation, State: encoded, ExpectedGeneration: before.Generation})
	if errors.Is(err, pgx.ErrNoRows) {
		return before, ErrLifecycleConflict
	}
	if err != nil {
		return before, fmt.Errorf("save lifecycle state: %w", err)
	}
	err = queries.SaveOrganizationLifecycleOperation(ctx, repo.SaveOrganizationLifecycleOperationParams{OrganizationID: req.OrganizationID, OperationID: req.OperationID, RequestHash: fingerprint, Result: encoded})
	if err != nil {
		return before, fmt.Errorf("save lifecycle operation: %w", err)
	}
	err = logger.LogOrganizationLifecycleChanged(ctx, tx, audit.LogOrganizationLifecycleEvent{
		OrganizationID: req.OrganizationID, Actor: req.Actor, ActorDisplayName: req.ActorDisplayName, ActorSlug: nil,
		OrganizationName: access.Name, OrganizationSlug: access.Slug, Reason: req.Reason, OperationID: req.OperationID,
		OrganizationSnapshotBefore: lifecycleAuditSnapshot(before), OrganizationSnapshotAfter: lifecycleAuditSnapshot(after),
	})
	if err != nil {
		return before, fmt.Errorf("audit lifecycle change: %w", err)
	}
	return after, nil
}

func lifecycleAuditSnapshot(s OrganizationLifecycleState) *audit.OrganizationLifecycleSnapshot {
	return orglifecycle.Snapshot(s)
}

func transitionOrganizationLifecycle(before OrganizationLifecycleState, access OrganizationAccessState, req OrganizationLifecycleRequest, now time.Time) (OrganizationLifecycleState, error) {
	s := before
	s.Reminders = copyLifecycleOutcomes(before.Reminders)
	s.Steps = copyLifecycleOutcomes(before.Steps)
	if before.Generation != req.ExpectedGeneration {
		return before, ErrLifecycleConflict
	}
	s.OperationID = req.OperationID
	s.Reason = req.Reason
	switch req.Action {
	case "warn":
		if s.State != "active" || s.SuspensionCauses["workos_deleted"] || access.DisabledAt != nil || !s.Eligible || s.LastActivityAt == nil || now.Before(s.LastActivityAt.Add(76*24*time.Hour)) {
			return before, ErrLifecycleTransition
		}
		s.State = "warning_pending"
		s.EpisodeID = req.OperationID
		s.WarningStartedAt = &now
		cutoff := s.LastActivityAt.Add(90 * 24 * time.Hour)
		if req.PlannedDisableAt != nil && !req.PlannedDisableAt.Equal(cutoff) {
			return before, ErrLifecycleTransition
		}
		s.PlannedDisableAt = &cutoff
		s.Reminders = map[string]LifecycleOutcome{}
		s.Steps = map[string]LifecycleOutcome{}
	case "manual_enable":
		if s.State != "active" || s.SuspensionCauses["workos_deleted"] || !s.SuspensionCauses["membership_cap"] {
			return before, ErrLifecycleTransition
		}
		s.SuspensionCauses = make(map[string]bool, len(before.SuspensionCauses))
		for cause, blocked := range before.SuspensionCauses {
			if cause != "membership_cap" {
				s.SuspensionCauses[cause] = blocked
			}
		}
		s.Eligible = false
	case "manual_suspend":
		if s.State != "warning_pending" {
			return before, ErrLifecycleTransition
		}
		s.EndEpisode()
	case "activity":
		if s.State == "purge_in_progress" || s.State == "purged" || req.LastActivityAt == nil || req.LastActivityAt.After(now) {
			return before, ErrLifecycleTransition
		}
		if s.LastActivityAt != nil && !req.LastActivityAt.After(*s.LastActivityAt) {
			return before, ErrLifecycleTransition
		}
		activity := *req.LastActivityAt
		s.LastActivityAt = &activity
		if s.State == "warning_pending" {
			s.EndEpisode()
		}
	case "eligibility":
		if s.State == "purge_in_progress" || s.State == "purged" {
			return before, ErrLifecycleTransition
		}
		s.Eligible = req.Eligible
		if !s.Eligible && s.State == "warning_pending" {
			s.EndEpisode()
		}
	case "disable":
		if s.State != "warning_pending" || !s.Eligible || access.DisabledAt != nil || s.PlannedDisableAt == nil || now.Before(*s.PlannedDisableAt) {
			return before, ErrLifecycleTransition
		}
		s.State = "disabled_restorable"
		s.DisabledAt = &now
		restore, retrieve := now.Add(15*24*time.Hour), now.Add(30*24*time.Hour)
		s.RestoreUntil = &restore
		s.RetrieveUntil = &retrieve
	case "expire_restoration":
		if s.State != "disabled_restorable" || s.RestoreUntil == nil || now.Before(*s.RestoreUntil) {
			return before, ErrLifecycleTransition
		}
		s.State = "disabled_retrievable"
	case "restore":
		if !req.FreshAuthority || !lifecycleWorkAllowed(s, "restore", now) {
			return before, ErrLifecycleTransition
		}
		s.EndEpisode()
		// Completed episode deadlines remain inspectable until the next disable.
		s.Eligible = false
	case "begin_purge":
		if (s.State != "disabled_restorable" && s.State != "disabled_retrievable") || !s.Eligible || s.RetrieveUntil == nil || now.Before(*s.RetrieveUntil) {
			return before, ErrLifecycleTransition
		}
		s.State = "purge_in_progress"
		s.PurgeStartedAt = &now
	case "finish_purge":
		if s.State != "purge_in_progress" || s.Steps["verify_purge"] != LifecycleOutcomeSucceeded || !lifecyclePurgeCleanupComplete(s.Steps) {
			return before, ErrLifecycleTransition
		}
		s.State = "purged"
		s.PurgedAt = &now
	case "reminder", "step":
		if req.Outcome != LifecycleOutcomeSucceeded && req.Outcome != LifecycleOutcomeFailed && req.Outcome != LifecycleOutcomeSkipped {
			return before, ErrLifecycleTransition
		}
		outcomes := s.Steps
		if req.Action == "reminder" {
			if s.State != "warning_pending" || (req.OutcomeKey != "day76" && req.OutcomeKey != "day83" && req.OutcomeKey != "day89") {
				return before, ErrLifecycleTransition
			}
			outcomes = s.Reminders
		} else if (s.State != "disabled_restorable" && s.State != "disabled_retrievable" && s.State != "purge_in_progress") || !validLifecycleStep(req.OutcomeKey, s.State) {
			return before, ErrLifecycleTransition
		}
		if req.Action == "step" {
			work := "revoke"
			if s.State == "purge_in_progress" {
				work = "purge"
			}
			if !lifecycleWorkAllowed(s, work, now) {
				return before, ErrLifecycleTransition
			}
		}
		if req.Action == "step" && req.OutcomeKey == "revoke_credentials" && req.Outcome == LifecycleOutcomeSkipped {
			return before, ErrLifecycleTransition
		}
		if req.Action == "step" && req.OutcomeKey == "verify_purge" {
			if req.Outcome == LifecycleOutcomeSkipped || (req.Outcome == LifecycleOutcomeSucceeded && !lifecyclePurgeCleanupComplete(s.Steps)) {
				return before, ErrLifecycleTransition
			}
		}
		if prior, ok := outcomes[req.OutcomeKey]; ok && (prior == LifecycleOutcomeSucceeded || prior == LifecycleOutcomeSkipped) {
			if prior != req.Outcome {
				return before, ErrLifecycleConflict
			}
			return before, nil
		}
		outcomes[req.OutcomeKey] = req.Outcome
		return s, nil
	default:
		return before, ErrLifecycleTransition
	}
	s.Generation++
	return s, nil
}

func copyLifecycleOutcomes(src map[string]LifecycleOutcome) map[string]LifecycleOutcome {
	dst := make(map[string]LifecycleOutcome, len(src))
	maps.Copy(dst, src)
	return dst
}

// Successful and skipped cleanup receipts are immutable, so successful verification
// remains bound to the completed cleanup it checked. Skipped means not applicable.
func lifecyclePurgeCleanupComplete(steps map[string]LifecycleOutcome) bool {
	for _, key := range []string{"purge_database", "purge_objects", "purge_analytics", "purge_cache", "purge_external", "anonymize_history"} {
		if steps[key] != LifecycleOutcomeSucceeded && steps[key] != LifecycleOutcomeSkipped {
			return false
		}
	}
	return true
}

func validLifecycleStep(key, state string) bool {
	switch key {
	case "revoke_credentials", "stop_execution", "notify_disabled":
		return state == "disabled_restorable" || state == "disabled_retrievable"
	case "purge_database", "purge_objects", "purge_analytics", "purge_cache", "purge_external", "anonymize_history", "verify_purge":
		return state == "purge_in_progress"
	default:
		return false
	}
}

// CheckOrganizationLifecycleWorkTx fences provider dispatch, secret reads and
// retrieval against state, generation and actual deadlines. Hold this transaction
// through the protected database action; external workers must check again when
// recording completion. This does not make a remote provider call transactional.
func CheckOrganizationLifecycleWorkTx(ctx context.Context, tx pgx.Tx, organizationID string, expectedGeneration int64, work string) (OrganizationLifecycleState, error) {
	if _, err := LockOrganizationAccessTx(ctx, tx, organizationID); err != nil {
		return OrganizationLifecycleState{}, err
	}
	state, err := GetOrganizationLifecycleTx(ctx, tx, organizationID)
	if err != nil {
		return state, err
	}
	if state.Generation != expectedGeneration {
		return state, ErrLifecycleConflict
	}
	now, err := repo.New(tx).OrganizationLifecycleNow(ctx)
	if err != nil {
		return state, fmt.Errorf("read lifecycle work clock: %w", err)
	}
	if !lifecycleWorkAllowed(state, work, now.Time) {
		return state, ErrLifecycleTransition
	}
	return state, nil
}

func lifecycleWorkAllowed(s OrganizationLifecycleState, work string, now time.Time) bool {
	switch work {
	case "restore":
		return !s.SuspensionCauses["workos_deleted"] && !s.SuspensionCauses["membership_cap"] && s.State == "disabled_restorable" && s.RestoreUntil != nil && now.Before(*s.RestoreUntil) && s.Steps["revoke_credentials"] == LifecycleOutcomeSucceeded
	case "retrieve", "revoke":
		return (s.State == "disabled_restorable" || s.State == "disabled_retrievable") && s.RetrieveUntil != nil && now.Before(*s.RetrieveUntil)
	case "purge":
		return s.State == "purge_in_progress" && s.RetrieveUntil != nil && !now.Before(*s.RetrieveUntil)
	default:
		return false
	}
}
