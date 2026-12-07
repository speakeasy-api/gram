package mcp_test

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"

	agentsrepo "github.com/speakeasy-api/gram/server/internal/agents/repo"
	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/audit/audittest"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

func workloadSignInCount(t *testing.T, f workloadGrantFixture) int64 {
	t.Helper()
	count, err := audittest.SecurityAuditLogCountByAction(t.Context(), f.ti.conn, audit.ActionWorkloadSignIn)
	require.NoError(t, err)
	return count
}

// requireWorkloadSignIn checks the latest sign-in names the fixture's agent as
// actor and its workload as subject, with the issuer and subject admitted.
func requireWorkloadSignIn(t *testing.T, f workloadGrantFixture) audittest.LogRecord {
	t.Helper()

	record, err := audittest.LatestSecurityAuditLogByAction(t.Context(), f.ti.conn, audit.ActionWorkloadSignIn)
	require.NoError(t, err)
	require.Equal(t, f.fx.orgID, record.OrganizationID)
	require.Equal(t, string(urn.PrincipalTypeAgent), record.ActorType)
	require.Equal(t, f.agentID.String(), record.ActorID, "the sign-in is attributed to the agent the workload acts for")
	require.Equal(t, audit.SubjectTypeWorkload, record.SubjectType)
	require.Equal(t, urn.NewWorkloadPrincipal(f.issuerID, f.subject).ID, record.SubjectID)
	require.Equal(t, f.subject, record.SubjectDisplay)

	metadata, err := audittest.DecodeAuditData(record.Metadata)
	require.NoError(t, err)
	require.Equal(t, f.issuer.OAuth21URL, metadata["issuer"])
	require.Equal(t, f.issuerID.String(), metadata["workload_issuer_id"])
	require.Equal(t, f.subject, metadata["subject"])
	return record
}

// A workload's sign-in at an MCP server is recorded in the security log, in
// the server's project, and a refresh within the interval is folded into it.
func TestWorkloadAssertionGrant_SignInRecordedForTheAgent(t *testing.T) {
	t.Parallel()

	f := newWorkloadGrantFixture(t)

	w := f.exchange(t, f.assertion(t, f.advertisedIssuer), f.resource)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	record := requireWorkloadSignIn(t, f)
	require.True(t, record.ProjectID.Valid)
	require.Equal(t, f.fx.target.ProjectID, record.ProjectID.UUID)

	w = f.exchange(t, f.assertion(t, f.advertisedIssuer), f.resource)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.Equal(t, int64(1), workloadSignInCount(t, f), "a second exchange within the interval is folded")

	configuration, err := audittest.AuditLogCountByAction(t.Context(), f.ti.conn, audit.ActionWorkloadSignIn)
	require.NoError(t, err)
	require.Zero(t, configuration, "a sign-in is not a configuration change")
}

// A refused exchange signs nothing in, so it records no sign-in.
func TestWorkloadAssertionGrant_RefusedSignInNotRecorded(t *testing.T) {
	t.Parallel()

	f := newWorkloadGrantFixture(t)
	_, err := agentsrepo.New(f.ti.conn).SuspendAgent(t.Context(), agentsrepo.SuspendAgentParams{OrganizationID: f.fx.orgID, ID: f.agentID})
	require.NoError(t, err)

	requireWorkloadGrantRefused(t, f.exchange(t, f.assertion(t, f.advertisedIssuer), f.resource))
	require.Zero(t, workloadSignInCount(t, f))
}

// The device agent's own sign-in, the exchange a CI job or device makes when
// it starts, is recorded organization-wide. Its first MCP connection in a
// project is recorded again in that project, whose audit view lists only its
// own entries, and later ones in the interval fold into each.
func TestDeviceAgentToken_SignInRecordedForTheAgent(t *testing.T) {
	t.Parallel()

	f := newDeviceAgentGrantFixture(t)

	w := f.exchangeDeviceAgent(t, f.assertion(t, f.tokenURL))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	record := requireWorkloadSignIn(t, f.workloadGrantFixture)
	require.False(t, record.ProjectID.Valid, "the device agent signs in to the organization")

	for range 2 {
		w = f.exchange(t, f.assertion(t, f.advertisedIssuer), f.resource)
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	}
	record = requireWorkloadSignIn(t, f.workloadGrantFixture)
	require.True(t, record.ProjectID.Valid, "the server's project has its own entry")
	require.Equal(t, f.fx.target.ProjectID, record.ProjectID.UUID)

	w = f.exchangeDeviceAgent(t, f.assertion(t, f.tokenURL))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.Equal(t, int64(2), workloadSignInCount(t, f.workloadGrantFixture))
}

// Reassigning the workload to another agent records its next sign-in at once,
// attributed to the new agent.
func TestDeviceAgentToken_SignInRecordedAgainForAnotherAgent(t *testing.T) {
	t.Parallel()

	f := newDeviceAgentGrantFixture(t)
	w := f.exchangeDeviceAgent(t, f.assertion(t, f.tokenURL))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())

	other := createConsentAgent(t, f.ctx, f.ti, f.fx, "Reassigned workload agent")
	unassignWorkloadAgent(t, f.ctx, f.ti, f.assignmentID)
	assignAgentToWorkload(t, f.ctx, f.ti, f.fx.orgID, f.issuerID, f.subject, other.ID)

	w = f.exchangeDeviceAgent(t, f.assertion(t, f.tokenURL))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.Equal(t, int64(2), workloadSignInCount(t, f.workloadGrantFixture))
	record, err := audittest.LatestSecurityAuditLogByAction(t.Context(), f.ti.conn, audit.ActionWorkloadSignIn)
	require.NoError(t, err)
	require.Equal(t, other.ID.String(), record.ActorID)
}
