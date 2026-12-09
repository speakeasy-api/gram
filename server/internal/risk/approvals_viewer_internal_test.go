package risk

import (
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	approvalrepo "github.com/speakeasy-api/gram/server/internal/risk/approval/repo"
	"github.com/speakeasy-api/gram/server/internal/risk/policycore"
)

func TestCannotDecideReason(t *testing.T) {
	t.Parallel()
	policyID := uuid.New()
	approver := "user:approver"
	policies := map[uuid.UUID]policycore.Policy{
		policyID: {ApprovalConfig: &policycore.ApprovalConfig{Approvers: []string{approver}}},
	}
	row := approvalrepo.RiskPolicyApproval{RiskPolicyID: policyID, RequesterUserID: pgtype.Text{String: "maya", Valid: true}}

	viewer := approvalViewer{userID: "approver", hasSession: true, contentVisible: true, principals: []string{approver}, policies: policies}
	require.Empty(t, viewer.cannotDecideReason(row))

	// A person never approves a call made in their own session, even when
	// they are an approver.
	own := viewer
	own.userID = "maya"
	require.Equal(t, "own_request", own.cannotDecideReason(row))

	// A managed agent's call records no requester user, so today the agent's
	// owner may decide it like any other approver. This pins that rule.
	agentCall := approvalrepo.RiskPolicyApproval{RiskPolicyID: policyID, RequesterUrn: "agent:" + uuid.NewString()}
	require.Empty(t, own.cannotDecideReason(agentCall))

	withheld := viewer
	withheld.contentVisible = false
	require.Equal(t, "content_withheld", withheld.cannotDecideReason(row))

	other := viewer
	other.principals = []string{"user:someone-else"}
	require.Equal(t, "not_approver", other.cannotDecideReason(row))
}
