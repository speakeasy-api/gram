package risk_test

import (
	"context"
	"encoding/json"
	"strconv"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/risk"
	"github.com/speakeasy-api/gram/server/gen/types"
	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/constants"
	"github.com/speakeasy-api/gram/server/internal/contentmac/contentmactest"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/feature"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/risk/approval"
	"github.com/speakeasy-api/gram/server/internal/risk/policycore"
	riskrepo "github.com/speakeasy-api/gram/server/internal/risk/repo"
	"github.com/speakeasy-api/gram/server/internal/testenv"
)

// pendingApproval holds a call under the policy and files its request, as an
// agent would, and returns the request token.
func pendingApproval(t *testing.T, ctx context.Context, ti *testInstance, policyID string, arguments string) string {
	t.Helper()
	return pendingAgentApproval(t, ctx, ti, policyID, arguments, "agent:"+uuid.NewString())
}

// testAgent adds a managed agent owned by the caller and returns its URN.
func testAgent(t *testing.T, ctx context.Context, ti *testInstance, name string) string {
	t.Helper()
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	var id uuid.UUID
	err := ti.conn.QueryRow(ctx, `INSERT INTO agents (organization_id, project_id, owner_user_id, name) VALUES ($1, $2, $3, $4) RETURNING id`, authCtx.ActiveOrganizationID, *authCtx.ProjectID, authCtx.UserID, name).Scan(&id) //nolint:glint // notestingrawsql: minimal agent row for approval labels.
	require.NoError(t, err)
	return "agent:" + id.String()
}

// pendingAgentApproval is pendingApproval for a call made by agentURN.
func pendingAgentApproval(t *testing.T, ctx context.Context, ti *testInstance, policyID string, arguments string, agentURN string) string {
	t.Helper()
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	row, err := riskrepo.New(ti.conn).GetRiskPolicy(ctx, riskrepo.GetRiskPolicyParams{ID: uuid.MustParse(policyID), ProjectID: *authCtx.ProjectID})
	require.NoError(t, err)
	service := approval.NewService(testenv.NewLogger(t), ti.conn, testenv.DefaultSiteURL(t), audit.NewLogger(), contentmactest.Keyring{})
	outcome, err := service.HoldCall(ctx, approval.HoldInput{
		Policies:        []policycore.Policy{policycore.Project(row, nil)},
		OrganizationID:  authCtx.ActiveOrganizationID,
		ProjectID:       *authCtx.ProjectID,
		RequesterURN:    agentURN,
		RequesterUserID: "",
		Surface:         "hosted_mcp",
		ToolsetID:       "",
		ServerID:        uuid.NewString(),
		ToolName:        "post_message",
		ChatID:          "",
		Arguments:       []byte(arguments),
	})
	require.NoError(t, err)
	_, status, err := service.Request(ctx, approval.RequestInput{Token: outcome.Token, RequesterURN: agentURN, OrganizationID: authCtx.ActiveOrganizationID, Reason: "Tell the team the deploy finished.", Scope: "", ExpiresIn: 0})
	require.NoError(t, err)
	require.Equal(t, approval.StatusPending, status)
	return outcome.Token
}

func createApprovalPolicy(t *testing.T, ctx context.Context, ti *testInstance, name string, approvers ...string) *types.RiskPolicy {
	t.Helper()
	policy, err := ti.service.CreateRiskPolicy(ctx, &gen.CreateRiskPolicyPayload{
		Name:           &name,
		Action:         "require_approval",
		McpScope:       approvalScope(),
		ApprovalConfig: &types.RiskPolicyApprovalConfig{Approvers: approvers},
	})
	require.NoError(t, err)
	return policy
}

func TestApprovalRequestsListGetAndDecide(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestRiskService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	ti.flags.SetFlag(feature.FlagToolApprovals, authCtx.ActiveOrganizationID, true)
	policy := createApprovalPolicy(t, ctx, ti, "Approve Slack posts", "user:"+authCtx.UserID)
	pendingApproval(t, ctx, ti, policy.ID, `{"channel":"C1","text":"Deploy finished"}`)

	listed, err := ti.service.ListRiskPolicyApprovals(ctx, &gen.ListRiskPolicyApprovalsPayload{Status: new("pending"), Limit: 50})
	require.NoError(t, err)
	require.Len(t, listed.Approvals, 1)
	require.Nil(t, listed.NextCursor)
	got := listed.Approvals[0]
	require.Equal(t, "pending", got.Status)
	require.Equal(t, "Approve Slack posts", got.PolicyName)
	require.Equal(t, "post_message", got.ToolName)
	require.Equal(t, "Tell the team the deploy finished.", *got.Reason)
	require.Equal(t, "exact_once", *got.RequestedScope)
	preview, err := json.Marshal(got.ArgumentsPreview)
	require.NoError(t, err)
	require.JSONEq(t, `{"channel":"C1","text":"Deploy finished"}`, string(preview))
	require.True(t, got.CanDecide)
	require.Nil(t, got.CannotDecideReason)
	require.False(t, *got.ContentWithheld)

	fetched, err := ti.service.GetRiskPolicyApproval(ctx, &gen.GetRiskPolicyApprovalPayload{ID: got.ID})
	require.NoError(t, err)
	require.Equal(t, got, fetched)

	decided, err := ti.service.DecideRiskPolicyApproval(ctx, &gen.DecideRiskPolicyApprovalPayload{ID: got.ID, Decision: "approve", Note: new("Go ahead.")})
	require.NoError(t, err)
	require.Equal(t, "approved", decided.Status)
	require.Equal(t, "dashboard", *decided.DecidedVia)
	require.Equal(t, "user:"+authCtx.UserID, *decided.DecidedByUrn)
	require.Equal(t, "Go ahead.", *decided.DecisionNote)
	require.Equal(t, "exact_once", *decided.GrantedScope)
	require.False(t, decided.CanDecide)
	require.Nil(t, decided.CannotDecideReason, "a settled request needs no reason")

	_, err = ti.service.DecideRiskPolicyApproval(ctx, &gen.DecideRiskPolicyApprovalPayload{ID: got.ID, Decision: "deny", Note: nil})
	requireOopsCode(t, err, oops.CodeConflict)

	pending, err := ti.service.ListRiskPolicyApprovals(ctx, &gen.ListRiskPolicyApprovalsPayload{Status: new("pending"), Limit: 50})
	require.NoError(t, err)
	require.Empty(t, pending.Approvals)
}

func TestApprovalRequestsPaginate(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestRiskService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	ti.flags.SetFlag(feature.FlagToolApprovals, authCtx.ActiveOrganizationID, true)
	policy := createApprovalPolicy(t, ctx, ti, "Approve posts", approverRole(t, ctx, ti, "approvers"))
	for i := range 3 {
		pendingApproval(t, ctx, ti, policy.ID, `{"n":`+strconv.Itoa(i)+`}`)
	}

	first, err := ti.service.ListRiskPolicyApprovals(ctx, &gen.ListRiskPolicyApprovalsPayload{Limit: 2})
	require.NoError(t, err)
	require.Len(t, first.Approvals, 2)
	require.NotNil(t, first.NextCursor)
	second, err := ti.service.ListRiskPolicyApprovals(ctx, &gen.ListRiskPolicyApprovalsPayload{Cursor: first.NextCursor, Limit: 2})
	require.NoError(t, err)
	require.Len(t, second.Approvals, 1)
	require.Nil(t, second.NextCursor)
}

func TestApprovalRequestsVisibleOnlyToApproversAndAdmins(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestRiskService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	ti.flags.SetFlag(feature.FlagToolApprovals, authCtx.ActiveOrganizationID, true)
	mine := createApprovalPolicy(t, ctx, ti, "Mine", "user:"+authCtx.UserID)
	theirs := createApprovalPolicy(t, ctx, ti, "Theirs", approverRole(t, ctx, ti, "security-team"))
	pendingApproval(t, ctx, ti, mine.ID, `{"a":1}`)
	pendingApproval(t, ctx, ti, theirs.ID, `{"b":2}`)

	// An org admin sees both, but can decide only where listed.
	all, err := ti.service.ListRiskPolicyApprovals(ctx, &gen.ListRiskPolicyApprovalsPayload{Limit: 50})
	require.NoError(t, err)
	require.Len(t, all.Approvals, 2)
	var theirsID string
	for _, item := range all.Approvals {
		require.Equal(t, item.PolicyID == mine.ID, item.CanDecide)
		if item.PolicyID == theirs.ID {
			theirsID = item.ID
			require.Equal(t, "not_approver", *item.CannotDecideReason)
		}
	}
	_, err = ti.service.DecideRiskPolicyApproval(ctx, &gen.DecideRiskPolicyApprovalPayload{ID: theirsID, Decision: "approve", Note: nil})
	requireOopsCode(t, err, oops.CodeForbidden)

	// A project member who is not an admin sees only the policy that lists them.
	member := withExactAccessGrants(t, ctx, ti.conn, authz.Grant{Scope: authz.ScopeProjectRead, Selector: authz.NewSelector(authz.ScopeProjectRead, authCtx.ProjectID.String())})
	visible, err := ti.service.ListRiskPolicyApprovals(member, &gen.ListRiskPolicyApprovalsPayload{Limit: 50})
	require.NoError(t, err)
	require.Len(t, visible.Approvals, 1)
	require.Equal(t, mine.ID, visible.Approvals[0].PolicyID)
	_, err = ti.service.GetRiskPolicyApproval(member, &gen.GetRiskPolicyApprovalPayload{ID: theirsID})
	requireOopsCode(t, err, oops.CodeNotFound)
}

func TestDecideApprovalNeedsSignedInPerson(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestRiskService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	ti.flags.SetFlag(feature.FlagToolApprovals, authCtx.ActiveOrganizationID, true)
	policy := createApprovalPolicy(t, ctx, ti, "Approve posts", "user:"+authCtx.UserID)
	pendingApproval(t, ctx, ti, policy.ID, `{}`)
	listed, err := ti.service.ListRiskPolicyApprovals(ctx, &gen.ListRiskPolicyApprovalsPayload{Limit: 50})
	require.NoError(t, err)
	require.Len(t, listed.Approvals, 1)

	// No session: RBAC does not apply, so only the explicit person check
	// stands between this caller and a decision.
	noSession := *authCtx
	noSession.SessionID = nil
	noSessionCtx := contextvalues.SetAuthContext(ctx, &noSession)
	_, err = ti.service.DecideRiskPolicyApproval(noSessionCtx, &gen.DecideRiskPolicyApprovalPayload{ID: listed.Approvals[0].ID, Decision: "approve", Note: nil})
	requireOopsCode(t, err, oops.CodeForbidden)

	// The same caller is not offered a decision it cannot make.
	offered, err := ti.service.ListRiskPolicyApprovals(noSessionCtx, &gen.ListRiskPolicyApprovalsPayload{Limit: 50})
	require.NoError(t, err)
	require.Len(t, offered.Approvals, 1)
	require.False(t, offered.Approvals[0].CanDecide)
	require.Equal(t, "content_withheld", *offered.Approvals[0].CannotDecideReason)

	still, err := ti.service.GetRiskPolicyApproval(ctx, &gen.GetRiskPolicyApprovalPayload{ID: listed.Approvals[0].ID})
	require.NoError(t, err)
	require.Equal(t, "pending", still.Status)
}

// Deciding checks approver membership, not a write scope, so the read-only
// demo organization must refuse it by organization.
func TestDecideApprovalRefusedInDemoOrganization(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestRiskService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	ti.flags.SetFlag(feature.FlagToolApprovals, authCtx.ActiveOrganizationID, true)
	policy := createApprovalPolicy(t, ctx, ti, "Approve posts", "user:"+authCtx.UserID)
	pendingApproval(t, ctx, ti, policy.ID, `{}`)
	listed, err := ti.service.ListRiskPolicyApprovals(ctx, &gen.ListRiskPolicyApprovalsPayload{Limit: 50})
	require.NoError(t, err)
	require.Len(t, listed.Approvals, 1)

	demo := *authCtx
	demo.ActiveOrganizationID = constants.DemoOrganizationID
	demoCtx := contextvalues.SetAuthContext(ctx, &demo)
	_, err = ti.service.DecideRiskPolicyApproval(demoCtx, &gen.DecideRiskPolicyApprovalPayload{ID: listed.Approvals[0].ID, Decision: "approve", Note: nil})
	requireOopsCode(t, err, oops.CodeForbidden)
	require.ErrorContains(t, err, "read-only")

	still, err := ti.service.GetRiskPolicyApproval(ctx, &gen.GetRiskPolicyApprovalPayload{ID: listed.Approvals[0].ID})
	require.NoError(t, err)
	require.Equal(t, "pending", still.Status)
}

func TestApprovalRequestsWithoutRBACAreNotAdminWide(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestRiskService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	ti.flags.SetFlag(feature.FlagToolApprovals, authCtx.ActiveOrganizationID, true)
	mine := createApprovalPolicy(t, ctx, ti, "Mine", "user:"+authCtx.UserID)
	theirs := createApprovalPolicy(t, ctx, ti, "Theirs", approverRole(t, ctx, ti, "security-team"))
	pendingApproval(t, ctx, ti, mine.ID, `{"a":1}`)
	pendingApproval(t, ctx, ti, theirs.ID, `{"b":2}`)

	// A caller RBAC does not check (no session) sees only what it approves,
	// never every request as an admin would.
	unchecked := *authCtx
	unchecked.SessionID = nil
	listed, err := ti.service.ListRiskPolicyApprovals(contextvalues.SetAuthContext(ctx, &unchecked), &gen.ListRiskPolicyApprovalsPayload{Limit: 50})
	require.NoError(t, err)
	require.Len(t, listed.Approvals, 1)
	require.Equal(t, mine.ID, listed.Approvals[0].PolicyID)
}

func TestApprovalRequestsKeepPolicyNameAfterActionChange(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestRiskService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	ti.flags.SetFlag(feature.FlagToolApprovals, authCtx.ActiveOrganizationID, true)
	policy := createApprovalPolicy(t, ctx, ti, "Approve posts", "user:"+authCtx.UserID)
	pendingApproval(t, ctx, ti, policy.ID, `{}`)

	_, err := ti.service.UpdateRiskPolicy(ctx, &gen.UpdateRiskPolicyPayload{
		ID:      policy.ID,
		Name:    policy.Name,
		Action:  new("flag"),
		Sources: []string{"destructive_tool"},
	})
	require.NoError(t, err)

	listed, err := ti.service.ListRiskPolicyApprovals(ctx, &gen.ListRiskPolicyApprovalsPayload{Limit: 50})
	require.NoError(t, err)
	require.Len(t, listed.Approvals, 1)
	require.Equal(t, "Approve posts", listed.Approvals[0].PolicyName)
	require.False(t, listed.Approvals[0].CanDecide, "a policy that no longer requires approval has no approvers")
}
