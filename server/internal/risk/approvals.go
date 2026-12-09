package risk

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"

	gen "github.com/speakeasy-api/gram/server/gen/risk"
	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/risk/approval"
	approvalrepo "github.com/speakeasy-api/gram/server/internal/risk/approval/repo"
	"github.com/speakeasy-api/gram/server/internal/risk/policycore"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

// deletedPolicyName stands in for the name of a policy deleted after it held a
// call.
const deletedPolicyName = "Deleted policy"

// approvalViewer is what decides which approval requests a caller sees and
// which they can decide.
type approvalViewer struct {
	userID string

	// isAdmin is true only for a caller whose org admin grant RBAC actually
	// checked. A legacy API key skips RBAC, so it is never an admin here.
	isAdmin bool

	// hasSession is true for a signed-in person, the only kind of caller who
	// may decide.
	hasSession bool

	// contentVisible is true when RBAC is enforced for the caller and the
	// session may read sensitive content. Otherwise the call's arguments and
	// the agent's stated reason are withheld, and the caller cannot decide.
	contentVisible bool

	principals []string

	// policies holds the project's require_approval policies.
	policies map[uuid.UUID]policycore.Policy

	// policyNames names every project policy, so a request whose policy has
	// changed action still shows its name.
	policyNames map[uuid.UUID]string
}

func (v approvalViewer) canApprove(policyID uuid.UUID) bool {
	policy, ok := v.policies[policyID]
	return ok && approval.CanApprove(v.principals, policy.ApprovalConfig)
}

func (v approvalViewer) isRequester(row approvalrepo.RiskPolicyApproval) bool {
	return v.userID != "" && row.RequesterUserID.Valid && row.RequesterUserID.String == v.userID
}

// cannotDecideReason says why this viewer may not decide the request, or ""
// when they may. A requester never approves their own call, even as an
// approver, so that check comes first.
func (v approvalViewer) cannotDecideReason(row approvalrepo.RiskPolicyApproval) string {
	switch {
	case v.isRequester(row):
		return "own_request"
	case !v.hasSession || !v.contentVisible:
		return "content_withheld"
	case !v.canApprove(row.RiskPolicyID):
		return "not_approver"
	}
	return ""
}

// cannotDecideReason reports why a pending request cannot be decided by this
// viewer, or nil when it can or the request is settled.
func cannotDecideReason(v approvalViewer, row approvalrepo.RiskPolicyApproval, status approval.Status) *string {
	if status != approval.StatusPending {
		return nil
	}
	return conv.PtrEmpty(v.cannotDecideReason(row))
}

func (v approvalViewer) canView(row approvalrepo.RiskPolicyApproval) bool {
	return v.isAdmin || v.canApprove(row.RiskPolicyID) || v.isRequester(row)
}

// visiblePolicyIDs narrows a listing for a viewer who is not an org admin.
func (v approvalViewer) visiblePolicyIDs() []uuid.UUID {
	if v.isAdmin {
		return nil
	}
	ids := make([]uuid.UUID, 0, len(v.policies))
	for id := range v.policies {
		if v.canApprove(id) {
			ids = append(ids, id)
		}
	}
	return ids
}

func (s *Service) approvalViewer(ctx context.Context, authCtx *contextvalues.AuthContext) (approvalViewer, error) {
	enforced, err := s.rbacEnforced(ctx)
	if err != nil {
		return approvalViewer{}, err
	}
	isAdmin, err := s.enforcedOrgAdmin(ctx, enforced, authCtx.ActiveOrganizationID)
	if err != nil {
		return approvalViewer{}, err
	}
	principals, err := s.approvals.ApproverPrincipals(ctx, authCtx.ActiveOrganizationID, authCtx.UserID)
	if err != nil {
		return approvalViewer{}, oops.E(oops.CodeUnexpected, err, "resolve approver roles").LogError(ctx, s.logger)
	}
	rows, err := s.repo.ListRiskPolicies(ctx, *authCtx.ProjectID)
	if err != nil {
		return approvalViewer{}, oops.E(oops.CodeUnexpected, err, "list risk policies").LogError(ctx, s.logger)
	}
	policies := make(map[uuid.UUID]policycore.Policy, len(rows))
	policyNames := make(map[uuid.UUID]string, len(rows))
	for _, row := range rows {
		policyNames[row.ID] = row.Name
		if row.Action != policycore.ActionRequireApproval {
			continue
		}
		policies[row.ID] = policycore.Project(row, nil)
	}
	return approvalViewer{
		userID:         authCtx.UserID,
		isAdmin:        isAdmin,
		hasSession:     authCtx.SessionID != nil && authCtx.UserID != "",
		contentVisible: enforced && authz.CheckSensitiveContentAccess(ctx) == nil,
		principals:     principals,
		policies:       policies,
		policyNames:    policyNames,
	}, nil
}

// enforcedOrgAdmin reports whether RBAC checked the caller's org admin grant.
// Decide answers true when RBAC is not enforced at all, as for a legacy API
// key, and that must not widen what the caller sees.
func (s *Service) enforcedOrgAdmin(ctx context.Context, enforced bool, organizationID string) (bool, error) {
	if !enforced {
		return false, nil
	}
	decision, err := s.authz.Decide(authz.WithoutChallenges(ctx), authz.Org(authz.OrgIDFrom(organizationID)).Admin())
	if err != nil {
		return false, oops.E(oops.CodeUnexpected, err, "check admin access").LogError(ctx, s.logger)
	}
	return decision.AllAllowed, nil
}

func (s *Service) requireApprovalsReader(ctx context.Context) (*contextvalues.AuthContext, error) {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil || authCtx.ProjectID == nil {
		return nil, oops.C(oops.CodeUnauthorized)
	}
	if err := s.authz.Require(ctx, authz.Project(authz.ProjectIDOf(*authCtx.ProjectID)).Read()); err != nil {
		return nil, err
	}
	return authCtx, nil
}

func (s *Service) ListRiskPolicyApprovals(ctx context.Context, payload *gen.ListRiskPolicyApprovalsPayload) (*gen.ListRiskPolicyApprovalsResult, error) {
	authCtx, err := s.requireApprovalsReader(ctx)
	if err != nil {
		return nil, err
	}
	cursor, err := conv.PtrToNullUUID(payload.Cursor)
	if err != nil {
		return nil, oops.E(oops.CodeInvalid, err, "invalid cursor")
	}
	viewer, err := s.approvalViewer(ctx, authCtx)
	if err != nil {
		return nil, err
	}

	// Fetch one extra row to learn whether another page follows.
	rows, err := s.approvals.List(ctx, approval.ListInput{
		OrganizationID:   authCtx.ActiveOrganizationID,
		ProjectID:        *authCtx.ProjectID,
		Status:           approval.Status(conv.PtrValOr(payload.Status, "")),
		VisiblePolicyIDs: viewer.visiblePolicyIDs(),
		ViewerUserID:     authCtx.UserID,
		Cursor:           cursor,
		Limit:            payload.Limit + 1,
	})
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "list approval requests").LogError(ctx, s.logger)
	}
	var nextCursor *string
	if len(rows) > int(payload.Limit) {
		rows = rows[:payload.Limit]
		nextCursor = new(rows[len(rows)-1].ID.String())
	}

	labels, err := s.approvals.Labels(ctx, rows...)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "name approval requests").LogError(ctx, s.logger)
	}
	approvals := make([]*gen.RiskPolicyApproval, 0, len(rows))
	for _, row := range rows {
		approvals = append(approvals, s.riskPolicyApprovalView(viewer, row, labels))
	}
	return &gen.ListRiskPolicyApprovalsResult{Approvals: approvals, NextCursor: nextCursor}, nil
}

func (s *Service) GetRiskPolicyApproval(ctx context.Context, payload *gen.GetRiskPolicyApprovalPayload) (*gen.RiskPolicyApproval, error) {
	authCtx, err := s.requireApprovalsReader(ctx)
	if err != nil {
		return nil, err
	}
	id, err := uuid.Parse(payload.ID)
	if err != nil {
		return nil, oops.E(oops.CodeInvalid, err, "invalid approval request id")
	}
	viewer, err := s.approvalViewer(ctx, authCtx)
	if err != nil {
		return nil, err
	}
	row, err := s.approvals.Get(ctx, authCtx.ActiveOrganizationID, *authCtx.ProjectID, id)
	if errors.Is(err, approval.ErrNotFound) {
		return nil, oops.E(oops.CodeNotFound, err, "approval request not found")
	}
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "get approval request").LogError(ctx, s.logger)
	}
	if !viewer.canView(row) {
		return nil, oops.E(oops.CodeNotFound, nil, "approval request not found")
	}
	labels, err := s.approvals.Labels(ctx, row)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "name approval request").LogError(ctx, s.logger)
	}
	return s.riskPolicyApprovalView(viewer, row, labels), nil
}

func (s *Service) DecideRiskPolicyApproval(ctx context.Context, payload *gen.DecideRiskPolicyApprovalPayload) (*gen.RiskPolicyApproval, error) {
	// Deciding checks approver membership, not a write scope, so a read-only
	// organization is refused before anything else.
	if err := authz.RequireWritable(ctx); err != nil {
		return nil, err
	}
	authCtx, err := s.requireApprovalsReader(ctx)
	if err != nil {
		return nil, err
	}
	// Only a person decides. An API key can act for an agent, so a decision
	// needs a signed-in dashboard session.
	if authCtx.SessionID == nil || authCtx.UserID == "" {
		return nil, oops.E(oops.CodeForbidden, nil, "approval requests can only be decided by a signed-in person")
	}
	id, err := uuid.Parse(payload.ID)
	if err != nil {
		return nil, oops.E(oops.CodeInvalid, err, "invalid approval request id")
	}
	// Resolve the viewer first: once the decision commits, a failure here would
	// report an error for a decision that was saved.
	viewer, err := s.approvalViewer(ctx, authCtx)
	if err != nil {
		return nil, err
	}
	// A decision covers the call's arguments, so only a caller who can read
	// them decides.
	if !viewer.contentVisible {
		return nil, oops.E(oops.CodeForbidden, nil, "approval requests can only be decided by a caller who can read the call's arguments")
	}

	decided, err := s.approvals.Decide(ctx, approval.DecideInput{
		OrganizationID:     authCtx.ActiveOrganizationID,
		ProjectID:          *authCtx.ProjectID,
		ApprovalID:         id,
		Approve:            payload.Decision == "approve",
		DeciderUserID:      authCtx.UserID,
		DeciderDisplayName: authCtx.Email,
		Via:                approval.DecidedViaDashboard,
		Note:               conv.PtrValOr(payload.Note, ""),
	})
	switch {
	case errors.Is(err, approval.ErrNotFound):
		return nil, oops.E(oops.CodeNotFound, err, "approval request not found")
	case errors.Is(err, approval.ErrNotApprover):
		return nil, oops.E(oops.CodeForbidden, err, "you are not an approver for this policy")
	case errors.Is(err, approval.ErrSelfApproval):
		return nil, oops.E(oops.CodeForbidden, err, "you cannot decide a request for your own call")
	case errors.Is(err, approval.ErrNotPending):
		return nil, oops.E(oops.CodeConflict, err, "this approval request is no longer waiting for a decision")
	case err != nil:
		return nil, oops.E(oops.CodeUnexpected, err, "decide approval request").LogError(ctx, s.logger)
	}
	// The decision is saved; a server or agent that cannot be named only
	// leaves its name out of the response.
	labels, err := s.approvals.Labels(ctx, decided)
	if err != nil {
		s.logger.WarnContext(ctx, "name approval request", attr.SlogError(err))
	}
	return s.riskPolicyApprovalView(viewer, decided, labels), nil
}

func (s *Service) riskPolicyApprovalView(viewer approvalViewer, row approvalrepo.RiskPolicyApproval, labels approval.Labels) *gen.RiskPolicyApproval {
	status := s.approvals.EffectiveStatus(row)
	policyName := deletedPolicyName
	if name, ok := viewer.policyNames[row.RiskPolicyID]; ok {
		policyName = name
	}
	preview := map[string]any{}
	var reason *string
	if viewer.contentVisible {
		// Keep numbers as stored, so approvers see the exact value the call used.
		decoder := json.NewDecoder(bytes.NewReader(row.ArgumentsPreview))
		decoder.UseNumber()
		if err := decoder.Decode(&preview); err != nil {
			preview = map[string]any{}
		}
		reason = conv.FromPGText[string](row.Reason)
	}
	return &gen.RiskPolicyApproval{
		ID:                 row.ID.String(),
		PolicyID:           row.RiskPolicyID.String(),
		PolicyName:         policyName,
		PolicyVersion:      row.PolicyVersion,
		Status:             string(status),
		RequesterUrn:       row.RequesterUrn,
		Surface:            row.Surface,
		ToolsetID:          nullUUIDString(row.ToolsetID),
		ServerName:         conv.PtrEmpty(labels.Server(row)),
		RequesterName:      requesterName(viewer, labels, row),
		RequesterOwnerUrn:  requesterOwnerURN(viewer, labels, row),
		ChatID:             nullUUIDString(row.ChatID),
		ToolName:           row.ToolName,
		ArgumentsPreview:   preview,
		Reason:             reason,
		RequestedScope:     emptyToNil(approval.ScopeKind(row.RequestedScope)),
		GrantedScope:       emptyToNil(approval.ScopeKind(row.GrantedScope)),
		DecidedByUrn:       conv.FromPGText[string](row.DecidedByUrn),
		DecidedVia:         conv.FromPGText[string](row.DecidedVia),
		DecisionNote:       conv.FromPGText[string](row.DecisionNote),
		CanDecide:          status == approval.StatusPending && viewer.cannotDecideReason(row) == "",
		CannotDecideReason: cannotDecideReason(viewer, row, status),
		ContentWithheld:    new(!viewer.contentVisible),
		RequestedAt:        timestampString(row.RequestedAt),
		DecidedAt:          timestampString(row.DecidedAt),
		ExpiresAt:          timestampString(row.ExpiresAt),
		ConsumedAt:         timestampString(row.ConsumedAt),
		CreatedAt:          row.CreatedAt.Time.UTC().Format(time.RFC3339),
		UpdatedAt:          row.UpdatedAt.Time.UTC().Format(time.RFC3339),
	}
}

// requesterAgent is the agent that made the call, for a viewer allowed to see
// it. Naming the agent and its owner is part of the call's content, so it
// follows the same rule as the arguments and the reason: a viewer whose
// session may not read content, such as a support session, sees neither.
func requesterAgent(viewer approvalViewer, labels approval.Labels, row approvalrepo.RiskPolicyApproval) (approval.AgentLabel, bool) {
	if !viewer.contentVisible {
		var none approval.AgentLabel
		return none, false
	}
	return labels.Agent(row)
}

// requesterName is the name of the agent that made the call, or nil when a
// person made it, the agent is gone or the viewer may not see it.
func requesterName(viewer approvalViewer, labels approval.Labels, row approvalrepo.RiskPolicyApproval) *string {
	agent, ok := requesterAgent(viewer, labels, row)
	if !ok {
		return nil
	}
	return &agent.Name
}

// requesterOwnerURN is the user who owns the agent that made the call, or nil
// when a person made it, the agent is gone or the viewer may not see it.
func requesterOwnerURN(viewer approvalViewer, labels approval.Labels, row approvalrepo.RiskPolicyApproval) *string {
	agent, ok := requesterAgent(viewer, labels, row)
	if !ok {
		return nil
	}
	return new(urn.NewPrincipal(urn.PrincipalTypeUser, agent.OwnerUserID).String())
}

func nullUUIDString(value uuid.NullUUID) *string {
	if !value.Valid {
		return nil
	}
	return new(value.UUID.String())
}

func emptyToNil(value string) *string {
	if value == "" {
		return nil
	}
	return &value
}

func timestampString(value pgtype.Timestamptz) *string {
	if !value.Valid {
		return nil
	}
	return new(value.Time.UTC().Format(time.RFC3339))
}
