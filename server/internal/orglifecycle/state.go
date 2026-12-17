// Package orglifecycle owns the durable organization-wide lifecycle contract.
package orglifecycle

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/jackc/pgx/v5"
	"github.com/speakeasy-api/gram/server/internal/admin/repo"
	"github.com/speakeasy-api/gram/server/internal/audit"
	"time"
)

var ErrConflict = errors.New("organization lifecycle generation or operation conflict")

// Outcome contains bounded status codes, never provider responses.
type Outcome string

const (
	OutcomeSucceeded Outcome = "succeeded"
	OutcomeFailed    Outcome = "failed"
	OutcomeSkipped   Outcome = "skipped"
)

// State is a durable policy snapshot. Actual disablement,
// not the planned cutoff or notification attempt, anchors both deadlines.
type State struct {
	SuspensionCauses   map[string]bool    `json:"suspension_causes"`
	State              string             `json:"state"`
	Reason             string             `json:"reason"`
	Generation         int64              `json:"generation"`
	OperationID        string             `json:"operation_id"`
	EpisodeID          string             `json:"episode_id"`
	CancelledEpisodeID string             `json:"cancelled_episode_id"`
	WarningStartedAt   *time.Time         `json:"warning_started_at"`
	PlannedDisableAt   *time.Time         `json:"planned_disable_at"`
	DisabledAt         *time.Time         `json:"disabled_at"`
	RestoreUntil       *time.Time         `json:"restore_until"`
	RetrieveUntil      *time.Time         `json:"retrieve_until"`
	PurgeStartedAt     *time.Time         `json:"purge_started_at"`
	PurgedAt           *time.Time         `json:"purged_at"`
	Eligible           bool               `json:"eligible"`
	LastActivityAt     *time.Time         `json:"last_activity_at"`
	Reminders          map[string]Outcome `json:"reminders"`
	Steps              map[string]Outcome `json:"steps"`
}

// EndEpisode returns to active state and records which warning episode ended.
// Callers retain responsibility for eligibility, access, generation changes and
// deadline policy; ending an episode alone must not erase recovery history.
func (s *State) EndEpisode() {
	s.State = "active"
	s.CancelledEpisodeID = s.EpisodeID
	s.EpisodeID = ""
	s.WarningStartedAt = nil
	s.PlannedDisableAt = nil
}

func GetTx(ctx context.Context, tx pgx.Tx, organizationID string) (State, error) {
	row, err := repo.New(tx).GetOrganizationLifecycle(ctx, organizationID)
	if errors.Is(err, pgx.ErrNoRows) {
		var state State
		state.State = "active"
		return state, nil
	}
	if err != nil {
		return State{}, fmt.Errorf("read organization lifecycle: %w", err)
	}
	var state State
	if err := json.Unmarshal(row.State, &state); err != nil {
		return state, fmt.Errorf("decode organization lifecycle: %w", err)
	}
	if state.Generation != row.Generation {
		return state, ErrConflict
	}
	return state, nil
}

func Snapshot(s State) *audit.OrganizationLifecycleSnapshot {
	return &audit.OrganizationLifecycleSnapshot{State: s.State, Reason: s.Reason, Generation: s.Generation, OperationID: s.OperationID, EpisodeID: s.EpisodeID, CancelledEpisodeID: s.CancelledEpisodeID, WarningStartedAt: s.WarningStartedAt, PlannedDisableAt: s.PlannedDisableAt, DisabledAt: s.DisabledAt, RestoreUntil: s.RestoreUntil, RetrieveUntil: s.RetrieveUntil, PurgeStartedAt: s.PurgeStartedAt, PurgedAt: s.PurgedAt, Eligible: s.Eligible, LastActivityAt: s.LastActivityAt, Reminders: auditOutcomes(s.Reminders), Steps: auditOutcomes(s.Steps), SuspensionCauses: s.SuspensionCauses}
}

func auditOutcomes(outcomes map[string]Outcome) map[string]string {
	result := make(map[string]string, len(outcomes))
	for key, outcome := range outcomes {
		result[key] = string(outcome)
	}
	return result
}
