package workloadpolicy_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	agentsgen "github.com/speakeasy-api/gram/server/gen/agents"
	gen "github.com/speakeasy-api/gram/server/gen/workload_identities"
	agentsrepo "github.com/speakeasy-api/gram/server/internal/agents/repo"
	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/audit/audittest"
	securityrepo "github.com/speakeasy-api/gram/server/internal/audit/securityevent/repo"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/testenv/testrepo"
	"github.com/speakeasy-api/gram/server/internal/urn"
	"github.com/speakeasy-api/gram/server/internal/workloadidentity"
	"github.com/speakeasy-api/gram/server/internal/workloadpolicy/repo"
)

const (
	githubDeploySubject = "repo:example/service:environment:production"
)

func deleteAgent(t *testing.T, ctx context.Context, ti *testInstance, agentID uuid.UUID) {
	t.Helper()

	err := ti.agents.Delete(ctx, &agentsgen.DeletePayload{SessionToken: nil, AgentID: agentID.String()})
	require.NoError(t, err)
}

// liveAssignments is every live assignment still naming an agent.
func liveAssignments(t *testing.T, ctx context.Context, ti *testInstance, agentID uuid.UUID) []repo.WorkloadAgentAssignment {
	t.Helper()

	assignments, err := repo.New(ti.conn).ListWorkloadAgentAssignmentsForAgent(ctx, repo.ListWorkloadAgentAssignmentsForAgentParams{
		OrganizationID: ti.orgID,
		AgentID:        agentID,
	})
	require.NoError(t, err)

	return assignments
}

// liveAdmissions counts the admissions of one tuple that are still live, at
// every tier.
func liveAdmissions(t *testing.T, ctx context.Context, ti *testInstance, issuerID string, matchKind workloadidentity.MatchKind, subject string) int64 {
	t.Helper()

	count, err := repo.New(ti.conn).CountLiveAdmissionsForSubject(ctx, repo.CountLiveAdmissionsForSubjectParams{
		OrganizationID:   ti.orgID,
		WorkloadIssuerID: uuid.MustParse(issuerID),
		MatchKind:        string(matchKind),
		Subject:          subject,
	})
	require.NoError(t, err)

	return count
}

func withdrawalCount(t *testing.T, ctx context.Context, ti *testInstance) int64 {
	t.Helper()

	count, err := audittest.AuditLogCountByAction(ctx, ti.conn, audit.ActionWorkloadAdmissionWithdraw)
	require.NoError(t, err)

	return count
}

// The reported orphan: an organization-tier wildcard rule whose agent is
// deleted stayed live, with no agent page left to withdraw it from.
func TestDeleteAgent_WithdrawsItsOrganizationTierWildcardRule(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)

	registered := registerAnthropic(t, ctx, ti, true)
	agentID := newAgent(t, ctx, ti, "claude-tag-poc")
	policy, err := admit(t, ctx, ti, fleetRule, string(workloadidentity.MatchKindWildcard), agentID)
	require.NoError(t, err)
	require.Len(t, policy.Admissions, 1)

	before := withdrawalCount(t, ctx, ti)

	deleteAgent(t, ctx, ti, agentID)

	after, err := ti.service.List(ctx, &gen.ListPayload{SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil})
	require.NoError(t, err)
	require.Empty(t, after.Admissions, "the deleted agent's rule is still admitted")
	// The issuer is not the agent's: other agents' rules still depend on it.
	require.Len(t, after.Issuers, 1)

	require.Empty(t, liveAssignments(t, ctx, ti, agentID), "an assignment still names the deleted agent")
	require.Zero(t, liveAdmissions(t, ctx, ti, registered.Issuers[0].ID, workloadidentity.MatchKindWildcard, fleetRule))

	// Audited as any other withdrawal of the rule is, by the person who deleted
	// the agent, and recording the agent the rule ran under.
	require.Equal(t, before+1, withdrawalCount(t, ctx, ti))
	record, err := audittest.LatestAuditLogByActionAndSubject(ctx, ti.conn, audit.ActionWorkloadAdmissionWithdraw, policy.Admissions[0].ID)
	require.NoError(t, err)
	require.Equal(t, string(urn.PrincipalTypeUser), record.ActorType)
	require.Equal(t, ti.userID, record.ActorID)
	snapshot, err := audittest.DecodeAuditData(record.BeforeSnapshot)
	require.NoError(t, err)
	require.Equal(t, agentID.String(), snapshot["assigned_agent_id"])
	require.Equal(t, "organization", snapshot["tier"])
	require.Equal(t, fleetRule, snapshot["subject"])

	_, err = audittest.LatestAuditLogByActionAndSubject(ctx, ti.conn, audit.ActionAgentDelete, agentID.String())
	require.NoError(t, err, "the agent deletion itself is still audited")
}

// One assignment serves both tiers' admissions of a tuple, so deleting the
// agent has to withdraw both: either one left behind would have no agent.
func TestDeleteAgent_WithdrawsBothTiersOfOneTuple(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	project := selectedProject(t, ctx, ti)

	registered := registerAnthropic(t, ctx, ti, true)
	agentID := newAgent(t, ctx, ti, "claude-tag-poc")

	_, err := admit(t, ctx, ti, channelOne, string(workloadidentity.MatchKindExact), agentID)
	require.NoError(t, err)
	both, err := admitInProject(ctx, ti, project, channelOne, workloadidentity.MatchKindExact, agentID)
	require.NoError(t, err)
	require.Len(t, both.Admissions, 2)

	before := withdrawalCount(t, ctx, ti)

	deleteAgent(t, ctx, ti, agentID)

	after, err := ti.service.List(ctx, &gen.ListPayload{SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: project})
	require.NoError(t, err)
	require.Empty(t, after.Admissions)
	require.Zero(t, liveAdmissions(t, ctx, ti, registered.Issuers[0].ID, workloadidentity.MatchKindExact, channelOne))
	require.Empty(t, liveAssignments(t, ctx, ti, agentID))

	// One entry per tier, each naming its own tier and the agent they shared.
	require.Equal(t, before+2, withdrawalCount(t, ctx, ti))
	tiers := make([]any, 0, len(both.Admissions))
	for _, admission := range both.Admissions {
		record, err := audittest.LatestAuditLogByActionAndSubject(ctx, ti.conn, audit.ActionWorkloadAdmissionWithdraw, admission.ID)
		require.NoError(t, err)
		snapshot, err := audittest.DecodeAuditData(record.BeforeSnapshot)
		require.NoError(t, err)
		require.Equal(t, agentID.String(), snapshot["assigned_agent_id"])
		tiers = append(tiers, snapshot["tier"])
	}
	require.ElementsMatch(t, []any{"organization", "project"}, tiers)
}

func TestDeleteAgent_WithdrawsItsRulesUnderEveryIssuer(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	project := selectedProject(t, ctx, ti)

	registered := registerAnthropic(t, ctx, ti, true)
	github := registerProjectGitHub(t, ctx, ti)
	agentID := newAgent(t, ctx, ti, "claude-tag-poc")

	_, err := admit(t, ctx, ti, fleetRule, string(workloadidentity.MatchKindWildcard), agentID)
	require.NoError(t, err)
	_, err = admit(t, ctx, ti, channelOne, string(workloadidentity.MatchKindExact), agentID)
	require.NoError(t, err)
	_, err = ti.service.AdmitSubject(ctx, &gen.AdmitSubjectPayload{
		SessionToken:     nil,
		ApikeyToken:      nil,
		ProjectSlugInput: project,
		Issuer:           githubIssuer,
		Subject:          githubDeploySubject,
		MatchKind:        string(workloadidentity.MatchKindExact),
		Name:             nil,
		Tags:             nil,
		AgentID:          agentID.String(),
		ProjectScoped:    true,
	})
	require.NoError(t, err)
	require.Len(t, liveAssignments(t, ctx, ti, agentID), 3)

	before := withdrawalCount(t, ctx, ti)

	deleteAgent(t, ctx, ti, agentID)

	after, err := ti.service.List(ctx, &gen.ListPayload{SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: project})
	require.NoError(t, err)
	require.Empty(t, after.Admissions)
	require.Len(t, after.Issuers, 2, "both issuers survive the agent")

	require.Empty(t, liveAssignments(t, ctx, ti, agentID))
	require.Zero(t, liveAdmissions(t, ctx, ti, registered.Issuers[0].ID, workloadidentity.MatchKindWildcard, fleetRule))
	require.Zero(t, liveAdmissions(t, ctx, ti, registered.Issuers[0].ID, workloadidentity.MatchKindExact, channelOne))
	require.Zero(t, liveAdmissions(t, ctx, ti, github.ID, workloadidentity.MatchKindExact, githubDeploySubject))
	require.Equal(t, before+3, withdrawalCount(t, ctx, ti))
}

func TestDeleteAgent_LeavesAnotherAgentsRulesUnderTheSameIssuer(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)

	registered := registerAnthropic(t, ctx, ti, true)
	deleted := newAgent(t, ctx, ti, "retired")
	kept := newAgent(t, ctx, ti, "claude-tag-poc")

	_, err := admit(t, ctx, ti, fleetRule, string(workloadidentity.MatchKindWildcard), deleted)
	require.NoError(t, err)
	_, err = admit(t, ctx, ti, channelOne, string(workloadidentity.MatchKindExact), kept)
	require.NoError(t, err)

	before := withdrawalCount(t, ctx, ti)

	deleteAgent(t, ctx, ti, deleted)

	after, err := ti.service.List(ctx, &gen.ListPayload{SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil})
	require.NoError(t, err)
	require.Len(t, after.Admissions, 1)
	require.Equal(t, channelOne, after.Admissions[0].Subject)
	require.Equal(t, kept.String(), after.Admissions[0].AgentID)
	require.Equal(t, kept, agentFor(t, ctx, ti, registered.Issuers[0].ID, channelOne))
	require.Len(t, liveAssignments(t, ctx, ti, kept), 1)
	require.Equal(t, before+1, withdrawalCount(t, ctx, ti), "only the deleted agent's rule is withdrawn")
}

// What the orphan blocked: the tier's unique key still held the subject, so it
// could not be admitted to any other agent.
func TestDeleteAgent_FreesTheSubjectForAnotherAgent(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)

	registered := registerAnthropic(t, ctx, ti, true)
	deleted := newAgent(t, ctx, ti, "retired")
	_, err := admit(t, ctx, ti, fleetRule, string(workloadidentity.MatchKindWildcard), deleted)
	require.NoError(t, err)

	deleteAgent(t, ctx, ti, deleted)

	replacement := newAgent(t, ctx, ti, "claude-tag-poc")
	policy, err := admit(t, ctx, ti, fleetRule, string(workloadidentity.MatchKindWildcard), replacement)
	require.NoError(t, err)
	require.Len(t, policy.Admissions, 1)
	require.Equal(t, replacement.String(), policy.Admissions[0].AgentID)
	require.Equal(t, replacement, agentFor(t, ctx, ti, registered.Issuers[0].ID, channelOne))
}

// A device's key is retired with its admission, as withdrawing the device
// retires it, so re-enrolling the subject cannot bring the old key back.
func TestDeleteAgent_RetiresItsDevicesKeys(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)

	agentID := newAgent(t, ctx, ti, "runner-fleet")
	token := createJoinToken(t, ctx, ti, agentID)
	reg, err := registerDevice(ctx, ti, token, publicJWK(t, newDeviceKey(t).Public()))
	require.NoError(t, err)

	keys, err := testrepo.New(ti.conn).CountLiveWorkloadDeviceKeysFixture(ctx, testrepo.CountLiveWorkloadDeviceKeysFixtureParams{OrganizationID: ti.orgID, Subject: reg.DeviceSubject})
	require.NoError(t, err)
	require.Equal(t, int64(1), keys)

	deleteAgent(t, ctx, ti, agentID)

	keys, err = testrepo.New(ti.conn).CountLiveWorkloadDeviceKeysFixture(ctx, testrepo.CountLiveWorkloadDeviceKeysFixtureParams{OrganizationID: ti.orgID, Subject: reg.DeviceSubject})
	require.NoError(t, err)
	require.Zero(t, keys, "the deleted agent's device key is still live")
	require.Empty(t, liveAssignments(t, ctx, ti, agentID))

	after, err := ti.service.List(ctx, &gen.ListPayload{SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil})
	require.NoError(t, err)
	require.Empty(t, after.Admissions)
}

// A cascaded withdrawal goes to the log that holds the admission's history, as
// it does when an issuer is withdrawn: the security log for an admission whose
// admit a Kit runtime recorded there.
func TestDeleteAgent_CascadedRuntimeAdmissionsGoToTheSecurityLog(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)

	registerAnthropic(t, ctx, ti, true)
	agentID := newAgent(t, ctx, ti, "claude-tag-poc")

	_, err := admit(t, ctx, ti, fleetRule, string(workloadidentity.MatchKindWildcard), agentID)
	require.NoError(t, err)
	admitted, err := admit(t, ctx, ti, channelOne, string(workloadidentity.MatchKindExact), agentID)
	require.NoError(t, err)

	ids := make(map[string]string, len(admitted.Admissions))
	for _, admission := range admitted.Admissions {
		ids[admission.Subject] = admission.ID
	}
	require.Len(t, ids, 2)

	_, err = securityrepo.New(ti.conn).InsertSecurityAuditLog(ctx, securityrepo.InsertSecurityAuditLogParams{
		OrganizationID: ti.orgID,
		ActorID:        agentID.String(),
		ActorType:      string(urn.PrincipalTypeAgent),
		Action:         string(audit.ActionWorkloadAdmissionAdmit),
		SubjectID:      ids[fleetRule],
		SubjectType:    "workload_admission",
	})
	require.NoError(t, err)

	deleteAgent(t, ctx, ti, agentID)

	runtime, err := audittest.LatestSecurityAuditLogByAction(ctx, ti.conn, audit.ActionWorkloadAdmissionWithdraw)
	require.NoError(t, err)
	require.Equal(t, ids[fleetRule], runtime.SubjectID)
	require.Equal(t, string(urn.PrincipalTypeUser), runtime.ActorType, "the person who deleted the agent is still the actor")
	_, err = audittest.LatestAuditLogByActionAndSubject(ctx, ti.conn, audit.ActionWorkloadAdmissionWithdraw, ids[fleetRule])
	require.ErrorIs(t, err, pgx.ErrNoRows, "the runtime admission's withdrawal is not in the configuration log")

	_, err = audittest.LatestAuditLogByActionAndSubject(ctx, ti.conn, audit.ActionWorkloadAdmissionWithdraw, ids[channelOne])
	require.NoError(t, err)
}

// Deleting takes the issuer's write lock, so an admit under the same issuer
// cannot slip a row in between the rules being read and being withdrawn.
func TestDeleteAgent_WaitsForTheIssuersWriteLock(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)

	registered := registerAnthropic(t, ctx, ti, true)
	agentID := newAgent(t, ctx, ti, "claude-tag-poc")
	_, err := admit(t, ctx, ti, fleetRule, string(workloadidentity.MatchKindWildcard), agentID)
	require.NoError(t, err)

	holder := testenv.BeginTx(t, ctx, ti.conn)
	_, err = repo.New(holder).LockWorkloadIssuerForWrite(ctx, repo.LockWorkloadIssuerForWriteParams{
		OrganizationID: ti.orgID,
		ID:             uuid.MustParse(registered.Issuers[0].ID),
	})
	require.NoError(t, err)
	holderPID, err := testrepo.New(holder).BackendPIDFixture(ctx)
	require.NoError(t, err)

	bounded, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	result := make(chan error, 1)
	go func() {
		result <- ti.agents.Delete(bounded, &agentsgen.DeletePayload{SessionToken: nil, AgentID: agentID.String()})
	}()

	require.Eventually(t, func() bool {
		blocked, err := testrepo.New(ti.conn).CountBackendsBlockedByFixture(ctx, holderPID)
		return err == nil && blocked > 0
	}, 5*time.Second, 10*time.Millisecond)
	require.Len(t, liveAssignments(t, ctx, ti, agentID), 1, "nothing is withdrawn before the lock is held")

	require.NoError(t, holder.Commit(ctx))
	require.NoError(t, <-result)
	require.Empty(t, liveAssignments(t, ctx, ti, agentID))
}

// writeDuringAgentDelete runs write while a transaction holds the agent's row
// as a delete of it does, and lets that transaction soft-delete the agent and
// commit only once write is waiting on it. write is given caller with a
// deadline, and what it returned is returned.
func writeDuringAgentDelete(t *testing.T, ctx context.Context, ti *testInstance, caller context.Context, agentID uuid.UUID, write func(context.Context) error) error {
	t.Helper()

	holder := testenv.BeginTx(t, ctx, ti.conn)
	_, err := agentsrepo.New(holder).GetAgentByIDForUpdate(ctx, agentsrepo.GetAgentByIDForUpdateParams{
		OrganizationID: ti.orgID,
		ID:             agentID,
	})
	require.NoError(t, err)
	holderPID, err := testrepo.New(holder).BackendPIDFixture(ctx)
	require.NoError(t, err)

	bounded, cancel := context.WithTimeout(caller, 10*time.Second)
	defer cancel()
	result := make(chan error, 1)
	go func() { result <- write(bounded) }()

	require.Eventually(t, func() bool {
		blocked, err := testrepo.New(ti.conn).CountBackendsBlockedByFixture(ctx, holderPID)
		return err == nil && blocked > 0
	}, 5*time.Second, 10*time.Millisecond, "the write did not wait for the agent's row lock")

	_, err = agentsrepo.New(holder).DeleteAgent(ctx, agentsrepo.DeleteAgentParams{OrganizationID: ti.orgID, ID: agentID})
	require.NoError(t, err)
	require.NoError(t, holder.Commit(ctx))

	return <-result
}

// A first rule under an issuer gives a delete in flight nothing to lock on that
// issuer, so the admit has to wait on the agent itself. Admitted after the
// delete had listed the agent's rules, the rule would outlive the agent. A key
// is authorized without reading the agent row, so it locks the row itself.
func TestAdmitSubject_ByAPIKeyWaitsForADeleteOfItsAgentAndIsRefused(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)

	registered := registerAnthropic(t, ctx, ti, true)
	agentID := newAgent(t, ctx, ti, "claude-tag-poc")

	err := writeDuringAgentDelete(t, ctx, ti, asAPIKey(t, ctx), agentID, func(caller context.Context) error {
		_, err := admitInProject(caller, ti, nil, channelOne, workloadidentity.MatchKindExact, agentID)
		return err
	})
	requireOopsCode(t, err, oops.CodeNotFound)

	require.Empty(t, liveAssignments(t, ctx, ti, agentID))
	require.Zero(t, liveAdmissions(t, ctx, ti, registered.Issuers[0].ID, workloadidentity.MatchKindExact, channelOne))
}

// A session is authorized by locking the agent row, which makes it wait the
// same way.
func TestAdmitSubject_BySessionWaitsForADeleteOfItsAgentAndIsRefused(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)

	registered := registerAnthropic(t, ctx, ti, true)
	agentID := newAgent(t, ctx, ti, "claude-tag-poc")

	err := writeDuringAgentDelete(t, ctx, ti, ctx, agentID, func(caller context.Context) error {
		_, err := admit(t, caller, ti, fleetRule, string(workloadidentity.MatchKindWildcard), agentID)
		return err
	})
	requireOopsCode(t, err, oops.CodeForbidden)

	require.Empty(t, liveAssignments(t, ctx, ti, agentID))
	require.Zero(t, liveAdmissions(t, ctx, ti, registered.Issuers[0].ID, workloadidentity.MatchKindWildcard, fleetRule))
}

// Repointing a rule to an agent is a first assignment for that agent too, so
// it waits on the agent the same way and leaves the rule where it was.
func TestUpdateSubject_ByAPIKeyWaitsForADeleteOfItsNewAgentAndIsRefused(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)

	registerAnthropic(t, ctx, ti, true)
	first := newAgent(t, ctx, ti, "first-workload")
	second := newAgent(t, ctx, ti, "second-workload")
	keyed := asAPIKey(t, ctx)
	admitted, err := admitInProject(keyed, ti, nil, channelOne, workloadidentity.MatchKindExact, first)
	require.NoError(t, err)

	payload := updateSubjectPayload(onlyAdmission(t, admitted.Admissions).ID)
	payload.AgentID = new(second.String())

	err = writeDuringAgentDelete(t, ctx, ti, keyed, second, func(caller context.Context) error {
		_, err := ti.service.UpdateSubject(caller, payload)
		return refusal(err)
	})
	requireOopsCode(t, err, oops.CodeNotFound)

	require.Empty(t, liveAssignments(t, ctx, ti, second))
	require.Len(t, liveAssignments(t, ctx, ti, first), 1)
}

// A device's enrollment is the first assignment under the device issuer for
// its agent, and may create that issuer, so a delete in flight has no issuer to
// lock. The enrollment waits on the agent and enrolls nothing.
func TestRegisterDevice_WaitsForADeleteOfItsAgentAndIsRefused(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)

	agentID := newAgent(t, ctx, ti, "runner-fleet")
	token := createJoinToken(t, ctx, ti, agentID)
	jwk := publicJWK(t, newDeviceKey(t).Public())

	err := writeDuringAgentDelete(t, ctx, ti, ctx, agentID, func(caller context.Context) error {
		_, err := registerDevice(caller, ti, token, jwk)
		return err
	})
	requireOopsCode(t, err, oops.CodeUnauthorized)

	require.Empty(t, liveAssignments(t, ctx, ti, agentID))
	policy, err := ti.service.List(ctx, &gen.ListPayload{SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil})
	require.NoError(t, err)
	require.Empty(t, policy.Admissions)
}

// Revoking keeps the agent, and with it the page its rules are managed from,
// so its rules stay: only deletion withdraws them.
func TestRevokeAgent_KeepsItsRules(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)

	registerAnthropic(t, ctx, ti, true)
	agentID := newAgent(t, ctx, ti, "claude-tag-poc")
	_, err := admit(t, ctx, ti, fleetRule, string(workloadidentity.MatchKindWildcard), agentID)
	require.NoError(t, err)

	before := withdrawalCount(t, ctx, ti)

	_, err = ti.agents.Revoke(ctx, &agentsgen.RevokePayload{SessionToken: nil, AgentID: agentID.String()})
	require.NoError(t, err)

	after, err := ti.service.List(ctx, &gen.ListPayload{SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil})
	require.NoError(t, err)
	require.Len(t, after.Admissions, 1)
	require.Len(t, liveAssignments(t, ctx, ti, agentID), 1)
	require.Equal(t, before, withdrawalCount(t, ctx, ti))
}
