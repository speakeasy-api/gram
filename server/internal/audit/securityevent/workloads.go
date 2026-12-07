package securityevent

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/audit/securityevent/repo"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/outbox/events"
)

// WorkloadSignInInterval is how long one sign-in entry stands for a workload
// that keeps signing in for the same agent. Workload credentials last 15
// minutes and a device agent exchanges one per MCP server it connects to, so a
// single CI job or device signs in many times an hour. One entry per workload,
// agent, project and hour still shows each job run and each active device
// without following the refresh cadence. A sign-in for a different agent than
// the last entry in its project names is always recorded, and so is the first
// in a project, since a project's audit view lists only its own entries.
const WorkloadSignInInterval = time.Hour

// LogWorkloadSignIn records an admitted workload signing in, unless the same
// workload's latest sign-in entry in the same project (or organization-wide
// for none) names the same agent and was recorded within
// WorkloadSignInInterval of now. It reports whether it wrote an entry.
func LogWorkloadSignIn(ctx context.Context, dbtx repo.DBTX, now time.Time, event audit.LogWorkloadSignInEvent) (bool, error) {
	action := audit.ActionWorkloadSignIn
	subjectID := event.WorkloadURN.ID

	recorded, err := repo.New(dbtx).SecurityAuditLogRecordedSince(ctx, repo.SecurityAuditLogRecordedSinceParams{
		ActorID:        event.Actor.ID,
		Since:          pgtype.Timestamptz{Time: now.Add(-WorkloadSignInInterval), InfinityModifier: pgtype.Finite, Valid: true},
		OrganizationID: event.OrganizationID,
		SubjectType:    audit.SubjectTypeWorkload,
		SubjectID:      subjectID,
		Action:         string(action),
		ProjectID:      event.ProjectID,
	})
	if err != nil {
		return false, fmt.Errorf("check recent %s: %w", action, err)
	}
	if recorded {
		return false, nil
	}

	metadata, err := json.Marshal(event.Metadata)
	if err != nil {
		return false, fmt.Errorf("marshal %s metadata: %w", action, err)
	}
	err = record(ctx, dbtx, repo.InsertSecurityAuditLogParams{
		IsInternal:     false,
		OrganizationID: event.OrganizationID,
		ProjectID:      event.ProjectID,

		ActorID:          event.Actor.ID,
		ActorType:        string(event.Actor.Type),
		ActorDisplayName: conv.PtrToPGTextEmpty(event.ActorDisplayName),
		ActorSlug:        conv.PtrToPGTextEmpty(event.ActorSlug),

		Action: string(action),

		SubjectID:          subjectID,
		SubjectType:        audit.SubjectTypeWorkload,
		SubjectDisplayName: conv.ToPGTextEmpty(event.Metadata.Subject),
		SubjectSlug:        conv.ToPGTextEmpty(""),

		Metadata:       metadata,
		BeforeSnapshot: nil,
		AfterSnapshot:  nil,

		ActingSurface:  conv.ToPGTextEmpty(""),
		ActingClientID: conv.ToPGTextEmpty(""),
	}, events.WorkloadV1)
	if err != nil {
		return false, err
	}
	return true, nil
}
