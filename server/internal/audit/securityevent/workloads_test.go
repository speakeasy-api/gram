package securityevent_test

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"

	webhooksv1 "github.com/speakeasy-api/gram/infra/gen/gram/webhooks/v1"

	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/audit/audittest"
	audittestrepo "github.com/speakeasy-api/gram/server/internal/audit/audittest/repo"
	"github.com/speakeasy-api/gram/server/internal/audit/securityevent"
	"github.com/speakeasy-api/gram/server/internal/outbox/events"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

func workloadSignIn(orgID string, agent, workload urn.Principal) audit.LogWorkloadSignInEvent {
	return audit.LogWorkloadSignInEvent{
		OrganizationID:   orgID,
		ProjectID:        uuid.NullUUID{UUID: uuid.Nil, Valid: false},
		Actor:            agent,
		ActorDisplayName: nil,
		ActorSlug:        nil,
		WorkloadURN:      workload,
		Metadata: audit.WorkloadSignInMetadata{
			Issuer:           "https://token.actions.githubusercontent.com",
			WorkloadIssuerID: uuid.NewString(),
			Subject:          "repo:acme/app:ref:refs/heads/main",
		},
	}
}

func signInCount(t *testing.T, conn *pgxpool.Pool) int64 {
	t.Helper()
	count, err := audittest.SecurityAuditLogCountByAction(t.Context(), conn, audit.ActionWorkloadSignIn)
	require.NoError(t, err)
	return count
}

// A sign-in lands in the security log only, attributed to the agent and naming
// the workload, and publishes a workload webhook event with the security
// category.
func TestLogWorkloadSignIn_RecordsASecurityEvent(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	conn, err := infra.CloneTestDatabase(t, "testdb")
	require.NoError(t, err)
	orgID := newOrganization(t, conn)
	agent := urn.NewPrincipal(urn.PrincipalTypeAgent, uuid.NewString())
	workload := urn.NewWorkloadPrincipal(uuid.New(), "repo:acme/app:ref:refs/heads/main")

	recorded, err := securityevent.LogWorkloadSignIn(ctx, conn, time.Now(), workloadSignIn(orgID, agent, workload))
	require.NoError(t, err)
	require.True(t, recorded)

	record, err := audittest.LatestSecurityAuditLogByAction(ctx, conn, audit.ActionWorkloadSignIn)
	require.NoError(t, err)
	require.Equal(t, string(urn.PrincipalTypeAgent), record.ActorType)
	require.Equal(t, agent.ID, record.ActorID)
	require.Equal(t, audit.SubjectTypeWorkload, record.SubjectType)
	require.Equal(t, workload.ID, record.SubjectID)
	require.Equal(t, "repo:acme/app:ref:refs/heads/main", record.SubjectDisplay)
	metadata, err := audittest.DecodeAuditData(record.Metadata)
	require.NoError(t, err)
	require.Equal(t, "https://token.actions.githubusercontent.com", metadata["issuer"])
	require.Equal(t, "repo:acme/app:ref:refs/heads/main", metadata["subject"])

	configuration, err := audittest.AuditLogCountByAction(ctx, conn, audit.ActionWorkloadSignIn)
	require.NoError(t, err)
	require.Zero(t, configuration, "a sign-in is not a configuration change")

	envelope, err := audittestrepo.New(conn).GetLatestOutboxPayloadByOrg(ctx, audittestrepo.GetLatestOutboxPayloadByOrgParams{
		OrganizationID: orgID,
		EventType:      string(events.WorkloadV1.EventType()),
	})
	require.NoError(t, err)
	var event webhooksv1.Event
	require.NoError(t, proto.Unmarshal(envelope, &event))
	var payload events.AuditLogCreatedPayloadV1
	require.NoError(t, json.Unmarshal(event.GetPayload(), &payload))
	require.Equal(t, string(audit.CategorySecurity), payload.Category)
	require.Equal(t, string(audit.ActionWorkloadSignIn), payload.Action)
}

// Repeated sign-ins by the same workload for the same agent fold into one
// entry per interval, and the next interval records again.
func TestLogWorkloadSignIn_FoldsRepeatsWithinTheInterval(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	conn, err := infra.CloneTestDatabase(t, "testdb")
	require.NoError(t, err)
	orgID := newOrganization(t, conn)
	agent := urn.NewPrincipal(urn.PrincipalTypeAgent, uuid.NewString())
	workload := urn.NewWorkloadPrincipal(uuid.New(), "repo:acme/app:ref:refs/heads/main")
	now := time.Now()

	recorded, err := securityevent.LogWorkloadSignIn(ctx, conn, now, workloadSignIn(orgID, agent, workload))
	require.NoError(t, err)
	require.True(t, recorded)

	recorded, err = securityevent.LogWorkloadSignIn(ctx, conn, now.Add(15*time.Minute), workloadSignIn(orgID, agent, workload))
	require.NoError(t, err)
	require.False(t, recorded, "a refresh within the interval is folded")
	require.Equal(t, int64(1), signInCount(t, conn))

	recorded, err = securityevent.LogWorkloadSignIn(ctx, conn, now.Add(securityevent.WorkloadSignInInterval+time.Minute), workloadSignIn(orgID, agent, workload))
	require.NoError(t, err)
	require.True(t, recorded, "a sign-in after the interval is recorded")
	require.Equal(t, int64(2), signInCount(t, conn))
}

// A different workload, or the same workload acting for another agent, is
// recorded at once.
func TestLogWorkloadSignIn_RecordsOtherWorkloadsAndAgents(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	conn, err := infra.CloneTestDatabase(t, "testdb")
	require.NoError(t, err)
	orgID := newOrganization(t, conn)
	agent := urn.NewPrincipal(urn.PrincipalTypeAgent, uuid.NewString())
	workload := urn.NewWorkloadPrincipal(uuid.New(), "repo:acme/app:ref:refs/heads/main")
	now := time.Now()

	recorded, err := securityevent.LogWorkloadSignIn(ctx, conn, now, workloadSignIn(orgID, agent, workload))
	require.NoError(t, err)
	require.True(t, recorded)

	other := urn.NewWorkloadPrincipal(uuid.New(), "repo:acme/other:ref:refs/heads/main")
	recorded, err = securityevent.LogWorkloadSignIn(ctx, conn, now, workloadSignIn(orgID, agent, other))
	require.NoError(t, err)
	require.True(t, recorded, "another workload is recorded")

	reassigned := urn.NewPrincipal(urn.PrincipalTypeAgent, uuid.NewString())
	recorded, err = securityevent.LogWorkloadSignIn(ctx, conn, now, workloadSignIn(orgID, reassigned, workload))
	require.NoError(t, err)
	require.True(t, recorded, "the workload acting for another agent is recorded")

	otherOrg := newOrganization(t, conn)
	recorded, err = securityevent.LogWorkloadSignIn(ctx, conn, now, workloadSignIn(otherOrg, agent, workload))
	require.NoError(t, err)
	require.True(t, recorded, "another organization's log is separate")

	require.Equal(t, int64(4), signInCount(t, conn))
}

// Folding keeps to one project scope. A project's audit view and webhooks see
// only its own entries, so an organization-wide sign-in, or another project's,
// must not stand in for the first sign-in in a project.
func TestLogWorkloadSignIn_FoldsWithinOneProject(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	conn, err := infra.CloneTestDatabase(t, "testdb")
	require.NoError(t, err)
	orgID := newOrganization(t, conn)
	agent := urn.NewPrincipal(urn.PrincipalTypeAgent, uuid.NewString())
	workload := urn.NewWorkloadPrincipal(uuid.New(), "repo:acme/app:ref:refs/heads/main")
	now := time.Now()
	in := func(project uuid.NullUUID) audit.LogWorkloadSignInEvent {
		event := workloadSignIn(orgID, agent, workload)
		event.ProjectID = project
		return event
	}
	organization := uuid.NullUUID{UUID: uuid.Nil, Valid: false}
	first := uuid.NullUUID{UUID: uuid.New(), Valid: true}
	second := uuid.NullUUID{UUID: uuid.New(), Valid: true}

	for _, step := range []struct {
		name     string
		project  uuid.NullUUID
		recorded bool
	}{
		{"the organization-wide sign-in", organization, true},
		{"the first project's first sign-in", first, true},
		{"the first project's refresh", first, false},
		{"the second project's first sign-in", second, true},
		{"the organization-wide refresh", organization, false},
	} {
		recorded, err := securityevent.LogWorkloadSignIn(ctx, conn, now, in(step.project))
		require.NoError(t, err)
		require.Equal(t, step.recorded, recorded, step.name)
	}
	require.Equal(t, int64(3), signInCount(t, conn))
}
