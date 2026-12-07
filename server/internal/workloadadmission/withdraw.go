// Package workloadadmission holds what withdrawing an admitted workload subject
// has to do wherever it happens: on the workload policy API, and when the agent
// the subject runs under is deleted. It sits below both services so agent
// management can use it without importing the workload policy service, which
// imports agent management.
package workloadadmission

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/audit/securityevent"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/urn"
	"github.com/speakeasy-api/gram/server/internal/workloadidentity"
	"github.com/speakeasy-api/gram/server/internal/workloadpolicy/repo"
)

// Tier names in audit snapshots and the withdraw response. A subject can be
// admitted at both tiers independently and withdrawing one leaves the other in
// force, so an entry that does not say which tier it describes cannot be acted
// on.
const (
	tierOrganization = "organization"
	tierProject      = "project"
)

// Tier names the scope a row was written at.
func Tier(projectID uuid.NullUUID) string {
	if projectID.Valid {
		return tierProject
	}
	return tierOrganization
}

// Snapshot is the audited state of an admission row, under the issuer it names
// and the agent its (issuer, match_kind, subject) tuple is assigned.
func Snapshot(row repo.WorkloadIdentityAdmission, issuer repo.WorkloadIssuer, assignedAgentID string) *audit.WorkloadAdmissionSnapshot {
	return &audit.WorkloadAdmissionSnapshot{
		Issuer:          issuer.Issuer,
		IssuerName:      issuer.Name,
		Subject:         row.Subject,
		MatchKind:       row.MatchKind,
		Name:            conv.FromPGTextOrEmpty[string](row.Name),
		Tags:            conv.DefaultSlice(row.Tags, []string{}),
		AssignedAgentID: assignedAgentID,
		Tier:            Tier(row.ProjectID),
	}
}

// Actor is who a withdrawal's audit entries are attributed to.
type Actor struct {
	// Principal identifies the person or system that caused the withdrawal.
	Principal urn.Principal

	// DisplayName is how the audit log renders the principal, when known.
	DisplayName *string
}

// Withdraw soft-deletes one admission and applies what follows from it: the
// tuple's agent assignment and device key go once no tier admits the tuple any
// more, and the withdrawal is recorded in the configuration audit log.
//
// The caller must hold the issuer's write lock (LockWorkloadIssuerForWrite) in
// tx, and issuer must be the row the admission names.
func Withdraw(ctx context.Context, tx pgx.Tx, logger *audit.Logger, actor Actor, issuer repo.WorkloadIssuer, admission repo.SoftDeleteWorkloadAdmissionParams) (repo.WorkloadIdentityAdmission, error) {
	withdrawn, err := repo.New(tx).SoftDeleteWorkloadAdmission(ctx, admission)
	if err != nil {
		return repo.WorkloadIdentityAdmission{}, fmt.Errorf("withdraw admission: %w", err)
	}

	if err := release(ctx, tx, logger, actor, issuer, withdrawn.MatchKind, withdrawn.Subject, []repo.WorkloadIdentityAdmission{withdrawn}, nil); err != nil {
		return repo.WorkloadIdentityAdmission{}, err
	}

	return withdrawn, nil
}

// WithdrawForAgent withdraws every rule an agent holds, because the agent is
// being deleted: each live assignment naming it, and every tier's admission of
// those assignments' (issuer, match_kind, subject) tuples, with what Withdraw
// applies per rule. Left behind, they would keep the subject from being
// admitted again and would have no agent page to be withdrawn from.
//
// The caller must hold the agent's row lock (FOR UPDATE) in tx. Admitting or
// repointing a rule, enrolling a device, and provisioning a Kit runtime's
// workload each lock the live agent row (LockAgentForAssignment, or the same
// FOR UPDATE) before they lock the issuer. So one already in flight commits
// before the caller gets its lock, and its assignment is listed here; one that
// starts later waits for the caller to commit and then finds no live agent.
// The assignment's foreign key alone would not do this: it waits on the row,
// then succeeds against a soft-deleted agent.
//
// Each cascaded withdrawal is audited in the log that holds the admission's
// history, as withdrawing an issuer does: the security log when a Kit runtime
// admitted the subject for itself there, the configuration log otherwise.
func WithdrawForAgent(ctx context.Context, tx pgx.Tx, logger *audit.Logger, actor Actor, organizationID string, agentID uuid.UUID) error {
	q := repo.New(tx)

	// Every write under an issuer serializes on its row, so the tuples below
	// cannot gain an admission between being read and being withdrawn. Locked
	// in id order so two deletions sharing issuers cannot deadlock. Re-listed
	// after locking: an assignment read before its issuer was locked may since
	// have been withdrawn or repointed to another agent, and must then be left
	// alone.
	issuers := make(map[uuid.UUID]repo.WorkloadIssuer)
	var assignments []repo.WorkloadAgentAssignment
	for {
		var err error
		assignments, err = q.ListWorkloadAgentAssignmentsForAgent(ctx, repo.ListWorkloadAgentAssignmentsForAgentParams{
			OrganizationID: organizationID,
			AgentID:        agentID,
		})
		if err != nil {
			return fmt.Errorf("list the agent's workload assignments: %w", err)
		}

		var unlocked []uuid.UUID
		for _, assignment := range assignments {
			if _, ok := issuers[assignment.WorkloadIssuerID]; !ok && !slices.Contains(unlocked, assignment.WorkloadIssuerID) {
				unlocked = append(unlocked, assignment.WorkloadIssuerID)
			}
		}
		if len(unlocked) == 0 {
			break
		}
		slices.SortFunc(unlocked, func(a, b uuid.UUID) int { return slices.Compare(a[:], b[:]) })

		for _, id := range unlocked {
			// A withdrawn issuer has no row to lock and needs none: nothing can
			// be admitted under it. An assignment still live under one is
			// cleared all the same.
			if _, err := q.LockWorkloadIssuerForWrite(ctx, repo.LockWorkloadIssuerForWriteParams{OrganizationID: organizationID, ID: id}); err != nil && !errors.Is(err, pgx.ErrNoRows) {
				return fmt.Errorf("lock workload issuer: %w", err)
			}

			issuer, err := q.GetWorkloadIssuerForAgentWithdrawal(ctx, repo.GetWorkloadIssuerForAgentWithdrawalParams{OrganizationID: organizationID, ID: id})
			if errors.Is(err, pgx.ErrNoRows) {
				// Not wrapped: callers read pgx.ErrNoRows as their own
				// mutation matching nothing.
				return fmt.Errorf("workload issuer %s of a live assignment does not exist", id)
			}
			if err != nil {
				return fmt.Errorf("read workload issuer: %w", err)
			}
			issuers[id] = issuer
		}
	}

	withdrawn := make([][]repo.WorkloadIdentityAdmission, 0, len(assignments))
	var admissionIDs []uuid.UUID
	for _, assignment := range assignments {
		rows, err := q.SoftDeleteWorkloadAdmissionsForSubject(ctx, repo.SoftDeleteWorkloadAdmissionsForSubjectParams{
			OrganizationID:   organizationID,
			WorkloadIssuerID: assignment.WorkloadIssuerID,
			MatchKind:        assignment.MatchKind,
			Subject:          assignment.Subject,
		})
		if err != nil {
			return fmt.Errorf("withdraw the agent's admissions: %w", err)
		}

		withdrawn = append(withdrawn, rows)
		for _, row := range rows {
			admissionIDs = append(admissionIDs, row.ID)
		}
	}

	securityLogged, err := securityevent.RuntimeAdmittedSubjects(ctx, tx, organizationID, admissionIDs)
	if err != nil {
		return fmt.Errorf("classify cascaded workload withdrawals: %w", err)
	}

	for i, assignment := range assignments {
		if err := release(ctx, tx, logger, actor, issuers[assignment.WorkloadIssuerID], assignment.MatchKind, assignment.Subject, withdrawn[i], securityLogged); err != nil {
			return err
		}
	}

	return nil
}

// release finishes withdrawing admissions of one tuple under issuer, after
// their rows have been soft-deleted. withdrawn may be empty when an assignment
// had no admission left. An admission listed in securityLogged is audited in
// the security log; every other one in the configuration log.
func release(ctx context.Context, tx pgx.Tx, logger *audit.Logger, actor Actor, issuer repo.WorkloadIssuer, matchKind string, subject string, withdrawn []repo.WorkloadIdentityAdmission, securityLogged map[uuid.UUID]bool) error {
	q := repo.New(tx)

	// The assignment is keyed on (issuer, match_kind, subject) rather than on the
	// admission, because an admission is tiered and an assignment is not — so one
	// assignment serves both tiers. It may only go when the last admission naming
	// the tuple has gone: stripping it while the other tier is still admitted
	// would leave that admission with no policy, which the token endpoint refuses
	// for having no agent and which reads as a broken rule rather than a
	// withdrawn one.
	remaining, err := q.CountLiveAdmissionsForSubject(ctx, repo.CountLiveAdmissionsForSubjectParams{
		OrganizationID:   issuer.OrganizationID,
		WorkloadIssuerID: issuer.ID,
		MatchKind:        matchKind,
		Subject:          subject,
	})
	if err != nil {
		return fmt.Errorf("count admissions for the withdrawn subject: %w", err)
	}

	// Read before the conditional delete, and unconditionally: the snapshot has to
	// record which agent the admission ran under whether or not the assignment
	// itself goes.
	live, err := q.GetWorkloadAgentAssignmentForSubject(ctx, repo.GetWorkloadAgentAssignmentForSubjectParams{
		OrganizationID:   issuer.OrganizationID,
		WorkloadIssuerID: issuer.ID,
		MatchKind:        matchKind,
		Subject:          subject,
	})
	if err != nil {
		return fmt.Errorf("read the workload's agent assignment: %w", err)
	}

	assignedAgent := ""
	if len(live) > 0 {
		assignedAgent = live[0].AgentID.String()
	}

	if remaining == 0 {
		if _, err := q.SoftDeleteWorkloadAgentAssignmentForSubject(ctx, repo.SoftDeleteWorkloadAgentAssignmentForSubjectParams{
			OrganizationID:   issuer.OrganizationID,
			WorkloadIssuerID: issuer.ID,
			MatchKind:        matchKind,
			Subject:          subject,
		}); err != nil {
			return fmt.Errorf("clear the workload's agent assignment: %w", err)
		}

		// A withdrawn device's key goes with it, so re-admitting the subject
		// cannot quietly bring the old key back into service.
		if issuer.KeySource.Valid && issuer.KeySource.String == workloadidentity.KeySourceDeviceKeys {
			if _, err := q.SoftDeleteWorkloadDeviceKeysForSubject(ctx, repo.SoftDeleteWorkloadDeviceKeysForSubjectParams{
				OrganizationID:   issuer.OrganizationID,
				WorkloadIssuerID: issuer.ID,
				Subject:          subject,
			}); err != nil {
				return fmt.Errorf("retire the device's key: %w", err)
			}
		}
	}

	for _, admission := range withdrawn {
		event := audit.LogWorkloadAdmissionWithdrawEvent{
			OrganizationID:          issuer.OrganizationID,
			ProjectID:               admission.ProjectID,
			Actor:                   actor.Principal,
			ActorDisplayName:        actor.DisplayName,
			ActorSlug:               nil,
			AdmissionURN:            urn.NewWorkloadAdmission(admission.ID),
			AdmissionDisplayName:    admission.Subject,
			AdmissionSnapshotBefore: Snapshot(admission, issuer, assignedAgent),
		}

		if securityLogged[admission.ID] {
			err = securityevent.LogWorkloadAdmissionWithdraw(ctx, tx, event)
		} else {
			err = logger.LogWorkloadAdmissionWithdraw(ctx, tx, event)
		}
		if err != nil {
			return fmt.Errorf("record workload withdrawal: %w", err)
		}
	}

	return nil
}
