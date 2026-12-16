package admission

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/speakeasy-api/gram/server/internal/networkaccess"
	platformrepo "github.com/speakeasy-api/gram/server/internal/platformmcp/repo"
	pluginsrepo "github.com/speakeasy-api/gram/server/internal/plugins/repo"
	"github.com/speakeasy-api/gram/server/internal/shadowmcp"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

var (
	// ErrApprovalRequired means the complete desired audience is not covered by a
	// standing Shadow MCP approval.
	ErrApprovalRequired = errors.New("shadow MCP distribution approval required")
	// ErrUnavailable means distribution admission could not reach a complete,
	// trustworthy decision.
	ErrUnavailable = errors.New("shadow MCP distribution admission unavailable")
	// ErrPrivateGatewayAudience prevents a private-only gateway address from
	// being advertised to an unrestricted plugin audience.
	ErrPrivateGatewayAudience = errors.New("private-only gateway cannot be distributed to Everyone")
)

// ApprovalRequiredError is the ErrApprovalRequired refusal with the exact
// remote target that lacked standing approval, so a caller can file a
// review request for that URL rather than only reporting the refusal.
type ApprovalRequiredError struct {
	// CanonicalURL is the Shadow MCP inventory form of the refused target.
	CanonicalURL string
}

func (e *ApprovalRequiredError) Error() string { return ErrApprovalRequired.Error() }
func (e *ApprovalRequiredError) Unwrap() error { return ErrApprovalRequired }

// Guard applies the organisation's enabled Shadow MCP block policies to every
// exposure mutation of an MCP server backed by a remote MCP source, however
// the server was added: when a block policy is enabled on the
// project and the complete desired audience is not covered by a standing
// approval, the write is refused with ErrApprovalRequired. Every decision is
// made inside the caller's transaction from the same policy and decision rows
// the runtime scanner reads, so no exposure write can bypass the policy the
// dashboard enforces.
//
// An organization administrator's write counts as review for the audience
// it explicitly grants. Any other recipients must already be approved.
type Guard struct {
	approver      Approver
	approvalRoles map[string]struct{} // nil for unrestricted exposure writes
}

func NewGuard() *Guard {
	return &Guard{approver: nil, approvalRoles: nil}
}

// ForRoleGrants limits implicit approval to the roles granted use in this
// write. A plugin may also reach other principals who need prior approval.
// Return a separate guard so concurrent writes keep their own scope.
func (g *Guard) ForRoleGrants(roles ...string) *Guard {
	if g == nil {
		return nil
	}
	scoped := *g
	scoped.approvalRoles = make(map[string]struct{}, len(roles))
	for _, role := range roles {
		scoped.approvalRoles[role] = struct{}{}
	}
	return &scoped
}

// CheckAttachment validates adding one MCP server to an exact existing plugin.
// The plugin's complete current audience is the resulting audience because
// attachment does not mutate assignments.
func (g *Guard) CheckAttachment(ctx context.Context, tx pgx.Tx, organizationID string, projectID, pluginID, mcpServerID uuid.UUID) error {
	target, scoped, err := remoteTarget(ctx, tx, organizationID, projectID, mcpServerID)
	if err != nil {
		return unavailable(err)
	}
	if !scoped {
		return nil
	}
	if target == "" {
		return unavailable(errors.New("remote-backed MCP server has no live remote target"))
	}

	assignments, err := listPluginAssignments(ctx, tx, organizationID, projectID, pluginID)
	if err != nil {
		return unavailable(err)
	}
	return g.checkURL(ctx, tx, organizationID, projectID, target, assignments)
}

// CheckAttachmentWithSeededAudience validates an attachment against an already
// resolved plugin plus the audience that plugin creation would seed. It avoids
// creating the plugin before admission while preserving the existing default-
// project Everyone behavior.
func (g *Guard) CheckAttachmentWithSeededAudience(ctx context.Context, tx pgx.Tx, organizationID string, projectID, mcpServerID uuid.UUID, desired []string) error {
	target, scoped, err := remoteTarget(ctx, tx, organizationID, projectID, mcpServerID)
	if err != nil {
		return unavailable(err)
	}
	if !scoped {
		return nil
	}
	if target == "" {
		return unavailable(errors.New("remote-backed MCP server has no live remote target"))
	}
	return g.checkURL(ctx, tx, organizationID, projectID, target, desired)
}

// CheckProspectiveDefaultAttachment checks an existing Default plugin's complete
// audience, or the exact audience EnsureDefaultPlugin would seed if missing,
// without creating rows or suppressing the established creation audit.
func (g *Guard) CheckProspectiveDefaultAttachment(ctx context.Context, tx pgx.Tx, organizationID string, projectID, mcpServerID uuid.UUID) error {
	plugin, err := pluginsrepo.New(tx).GetProspectiveDefaultPlugin(ctx, pluginsrepo.GetProspectiveDefaultPluginParams{OrganizationID: organizationID, ProjectID: projectID})
	if err == nil {
		return g.CheckAttachment(ctx, tx, organizationID, projectID, plugin.ID, mcpServerID)
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return unavailable(fmt.Errorf("resolve prospective default plugin: %w", err))
	}
	isDefaultProject, err := pluginsrepo.New(tx).IsDefaultProject(ctx, pluginsrepo.IsDefaultProjectParams{OrganizationID: organizationID, ProjectID: projectID})
	if err != nil {
		return unavailable(fmt.Errorf("resolve prospective default plugin audience: %w", err))
	}
	var desired []string
	if isDefaultProject {
		desired = []string{urn.PrincipalWildcard}
	}
	return g.CheckAttachmentWithSeededAudience(ctx, tx, organizationID, projectID, mcpServerID, desired)
}

// CheckGatewayAttachment validates adding one gateway to an exact existing
// plugin against every remote-backed member reached by that gateway. The
// gateway's immediate member set is resolved transactionally by the query, and
// nested gateways are not traversed.
func (g *Guard) CheckGatewayAttachment(ctx context.Context, tx pgx.Tx, organizationID string, projectID, pluginID, gatewayID uuid.UUID) error {
	assignments, err := listPluginAssignments(ctx, tx, organizationID, projectID, pluginID)
	if err != nil {
		return unavailable(err)
	}
	if err := checkPrivateGatewayAudience(ctx, tx, organizationID, projectID, pluginID, gatewayID, assignments); err != nil {
		return err
	}
	return g.checkGatewayRemoteMembers(ctx, tx, organizationID, projectID, pluginID, gatewayID, assignments)
}

// CheckGatewayEnable checks a disabled gateway's remote-backed members against
// every live plugin that still carries it, before the gateway serves again.
// Its plugins and endpoint outlive the disable, so turning it back on reaches
// their audiences the way attaching it would. The private-only network rule is
// left to the caller, which knows the network mode the write proposes.
func (g *Guard) CheckGatewayEnable(ctx context.Context, tx pgx.Tx, organizationID string, projectID, gatewayID uuid.UUID) error {
	rows, err := platformrepo.New(tx).ListRemoteAdmissionAudiencesForGateway(ctx, platformrepo.ListRemoteAdmissionAudiencesForGatewayParams{
		GatewayID:      gatewayID,
		OrganizationID: organizationID,
		ProjectID:      projectID,
	})
	if err != nil {
		return unavailable(fmt.Errorf("list remote gateway audiences: %w", err))
	}
	pluginIDs := make([]uuid.UUID, 0, len(rows))
	audiences := make(map[uuid.UUID][]string)
	for _, row := range rows {
		if _, ok := audiences[row.PluginID]; !ok {
			audiences[row.PluginID] = nil
			pluginIDs = append(pluginIDs, row.PluginID)
		}
		if row.PrincipalUrn.Valid {
			audiences[row.PluginID] = append(audiences[row.PluginID], row.PrincipalUrn.String)
		}
	}
	for _, pluginID := range pluginIDs {
		if err := g.checkGatewayRemoteMembers(ctx, tx, organizationID, projectID, pluginID, gatewayID, audiences[pluginID]); err != nil {
			return err
		}
	}
	return nil
}

func (g *Guard) checkGatewayRemoteMembers(ctx context.Context, tx pgx.Tx, organizationID string, projectID, pluginID, gatewayID uuid.UUID, assignments []string) error {
	targets, err := platformrepo.New(tx).ListRemoteAdmissionTargetsForGateway(ctx, platformrepo.ListRemoteAdmissionTargetsForGatewayParams{
		PluginID:       pluginID,
		GatewayID:      gatewayID,
		OrganizationID: organizationID,
		ProjectID:      projectID,
	})
	if err != nil {
		return unavailable(fmt.Errorf("list remote gateway targets: %w", err))
	}
	if len(targets) == 0 {
		return nil
	}
	if g == nil {
		return unavailable(errors.New("distribution admission guard is missing"))
	}

	for _, target := range targets {
		if !target.RemoteUrl.Valid || target.RemoteUrl.String == "" {
			return unavailable(errors.New("remote gateway target has no live remote URL"))
		}
		if err := g.checkURL(ctx, tx, organizationID, projectID, target.RemoteUrl.String, assignments); err != nil {
			return err
		}
	}
	return nil
}

// CheckGatewayMemberAddition checks a new member against every live plugin
// carrying its gateway. The query preserves plugins with no assignments so
// the complete audience, including an empty one, is evaluated.
func (g *Guard) CheckGatewayMemberAddition(ctx context.Context, tx pgx.Tx, organizationID string, projectID, gatewayID, mcpServerID uuid.UUID) error {
	target, scoped, err := lookupRemoteTarget(ctx, tx, organizationID, projectID, mcpServerID, true)
	if err != nil {
		return unavailable(err)
	}
	if !scoped {
		return nil
	}
	if target == "" {
		return unavailable(errors.New("remote gateway member has no live remote URL"))
	}

	rows, err := platformrepo.New(tx).ListRemoteAdmissionAudiencesForGateway(ctx, platformrepo.ListRemoteAdmissionAudiencesForGatewayParams{
		GatewayID:      gatewayID,
		OrganizationID: organizationID,
		ProjectID:      projectID,
	})
	if err != nil {
		return unavailable(fmt.Errorf("list remote gateway audiences: %w", err))
	}
	if len(rows) == 0 {
		return nil
	}
	if g == nil {
		return unavailable(errors.New("distribution admission guard is missing"))
	}

	audiences := make(map[uuid.UUID][]string)
	for _, row := range rows {
		if _, ok := audiences[row.PluginID]; !ok {
			audiences[row.PluginID] = nil
		}
		if row.PrincipalUrn.Valid {
			audiences[row.PluginID] = append(audiences[row.PluginID], row.PrincipalUrn.String)
		}
	}
	for _, audience := range audiences {
		if err := g.checkURL(ctx, tx, organizationID, projectID, target, audience); err != nil {
			return err
		}
	}
	return nil
}

// CheckPluginAudience validates the complete desired assignment set against
// every in-scope MCP currently attached to one exact plugin.
func (g *Guard) CheckPluginAudience(ctx context.Context, tx pgx.Tx, organizationID string, projectID, pluginID uuid.UUID, desired []string) error {
	if err := checkPluginPrivateGateways(ctx, tx, organizationID, projectID, pluginID, desired); err != nil {
		return err
	}
	targets, err := platformrepo.New(tx).ListRemoteAdmissionTargetsForPlugin(ctx, platformrepo.ListRemoteAdmissionTargetsForPluginParams{
		PluginID:       pluginID,
		OrganizationID: organizationID,
		ProjectID:      projectID,
	})
	if err != nil {
		return unavailable(fmt.Errorf("list remote plugin targets: %w", err))
	}
	if len(targets) == 0 {
		return nil
	}
	for _, target := range targets {
		if !target.RemoteUrl.Valid || target.RemoteUrl.String == "" {
			return unavailable(errors.New("remote plugin target has no live remote URL"))
		}
		if err := g.checkURL(ctx, tx, organizationID, projectID, target.RemoteUrl.String, desired); err != nil {
			return err
		}
	}
	return nil
}

// CheckMCPServerTarget validates the URL an MCP server will be served from
// against every current plugin audience for it. A server that reaches no
// audience is never refused: nobody receives it yet.
//
// When targetChange is set, proposedURL is the URL of the backend the server is
// switching to, and empty means the new backend is not a remote MCP source, so
// nothing is in scope. Otherwise a non-empty proposedURL restates the current
// remote URL, and an empty one reads it from the server's live backend.
func (g *Guard) CheckMCPServerTarget(ctx context.Context, tx pgx.Tx, organizationID string, projectID, mcpServerID uuid.UUID, proposedURL string, targetChange bool) error {
	target := proposedURL
	if !targetChange && target == "" {
		current, scoped, err := remoteTarget(ctx, tx, organizationID, projectID, mcpServerID)
		if err != nil {
			return unavailable(err)
		}
		if !scoped {
			return nil
		}
		if current == "" {
			return unavailable(errors.New("remote-backed MCP server has no live remote target"))
		}
		target = current
	}
	if target == "" {
		return nil
	}
	rows, err := platformrepo.New(tx).ListRemoteAdmissionAudiencesForMCPServer(ctx, platformrepo.ListRemoteAdmissionAudiencesForMCPServerParams{
		CurrentDistributionOnly: false,
		OrganizationID:          organizationID,
		ProjectID:               projectID,
		McpServerID:             mcpServerID,
	})
	if err != nil {
		return unavailable(fmt.Errorf("list remote MCP audiences: %w", err))
	}

	audiences := make(map[uuid.UUID][]string)
	for _, row := range rows {
		if !row.PluginID.Valid {
			continue
		}
		if _, ok := audiences[row.PluginID.UUID]; !ok {
			audiences[row.PluginID.UUID] = nil
		}
		if row.PrincipalUrn.Valid {
			audiences[row.PluginID.UUID] = append(audiences[row.PluginID.UUID], row.PrincipalUrn.String)
		}
	}
	for _, audience := range audiences {
		if err := g.checkURL(ctx, tx, organizationID, projectID, target, audience); err != nil {
			return err
		}
	}
	return nil
}

// CheckRemoteTarget validates a proposed URL for every enabled MCP server
// currently using one remote source, against each server's plugin audiences.
func (g *Guard) CheckRemoteTarget(ctx context.Context, tx pgx.Tx, organizationID string, projectID, remoteMCPServerID uuid.UUID, proposedURL string) error {
	serverIDs, err := platformrepo.New(tx).ListRemoteAdmissionMCPServersForRemote(ctx, platformrepo.ListRemoteAdmissionMCPServersForRemoteParams{
		OrganizationID:    organizationID,
		ProjectID:         projectID,
		RemoteMcpServerID: uuid.NullUUID{UUID: remoteMCPServerID, Valid: true},
	})
	if err != nil {
		return unavailable(fmt.Errorf("list MCP servers for remote target: %w", err))
	}
	if len(serverIDs) == 0 {
		return nil
	}
	for _, server := range serverIDs {
		if err := g.CheckMCPServerTarget(ctx, tx, organizationID, projectID, server, proposedURL, true); err != nil {
			return err
		}
	}
	return nil
}

func (g *Guard) checkURL(ctx context.Context, tx pgx.Tx, organizationID string, projectID uuid.UUID, rawURL string, desired []string) error {
	canonical, ok := shadowmcp.CanonicalizeInventoryURL(rawURL)
	if !ok {
		return unavailable(errors.New("remote URL is not canonicalizable"))
	}
	verdict, err := Check(ctx, tx, organizationID, projectID, canonical.CanonicalURL, desired)
	if err != nil {
		return unavailable(err)
	}
	if verdict.State != StateApprovalRequired {
		return nil
	}
	actor := ActorFromContext(ctx)
	if g.approver == nil || !actor.OrgAdmin {
		return &ApprovalRequiredError{CanonicalURL: canonical.CanonicalURL}
	}
	approval := desired
	if g.approvalRoles != nil {
		for _, principal := range verdict.MissingPrincipalURNs {
			if _, ok := g.approvalRoles[principal]; !ok {
				return &ApprovalRequiredError{CanonicalURL: canonical.CanonicalURL}
			}
		}
		approval = verdict.MissingPrincipalURNs
	}
	if err := g.approver.ApproveDirectRemote(ctx, tx, ApproveDirectRemoteInput{
		OrganizationID: organizationID,
		ProjectID:      projectID,
		CanonicalURL:   canonical.CanonicalURL,
		PrincipalURNs:  append([]string(nil), approval...),
		ActorUserID:    actor.UserID,
		ActorEmail:     actor.Email,
		Rationale:      "Approved by an organization administrator who shared this server with these people.",
	}); err != nil {
		return unavailable(fmt.Errorf("record administrator approval: %w", err))
	}
	// Read the decision back rather than trusting the write: the approval must
	// cover the audience the way the runtime will evaluate it.
	verdict, err = Check(ctx, tx, organizationID, projectID, canonical.CanonicalURL, desired)
	if err != nil {
		return unavailable(err)
	}
	if verdict.State == StateApprovalRequired {
		return unavailable(errors.New("administrator approval did not cover the audience"))
	}
	return nil
}

// RemoteTarget reports whether an MCP server is in Shadow MCP admission scope
// (backed by a remote MCP source) and, if so, its live remote URL, read in the
// caller's transaction.
func RemoteTarget(ctx context.Context, tx pgx.Tx, organizationID string, projectID, mcpServerID uuid.UUID) (string, bool, error) {
	return remoteTarget(ctx, tx, organizationID, projectID, mcpServerID)
}

// remoteTarget reports whether an MCP server is backed by a remote MCP source,
// and if so the source's live URL. A remote-backed server whose source is gone
// is in scope with an empty URL, which callers refuse as incomplete.
func remoteTarget(ctx context.Context, tx pgx.Tx, organizationID string, projectID, mcpServerID uuid.UUID) (string, bool, error) {
	return lookupRemoteTarget(ctx, tx, organizationID, projectID, mcpServerID, false)
}

func lookupRemoteTarget(ctx context.Context, tx pgx.Tx, organizationID string, projectID, mcpServerID uuid.UUID, enabledOnly bool) (string, bool, error) {
	row, err := platformrepo.New(tx).GetRemoteAdmissionTargetForMCPServer(ctx, platformrepo.GetRemoteAdmissionTargetForMCPServerParams{
		EnabledOnly:    enabledOnly,
		OrganizationID: organizationID,
		ProjectID:      projectID,
		McpServerID:    mcpServerID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("resolve remote admission target: %w", err)
	}
	if !row.RemoteUrl.Valid || row.RemoteUrl.String == "" {
		return "", true, nil
	}
	return row.RemoteUrl.String, true, nil
}

// CheckGatewayNetworkMode prevents an existing Everyone assignment from
// becoming incompatible when its attached gateway switches to private-only.
func CheckGatewayNetworkMode(ctx context.Context, tx pgx.Tx, organizationID string, projectID, gatewayID uuid.UUID, mode networkaccess.Mode) error {
	if mode != networkaccess.ModePrivateOnly {
		return nil
	}
	distributed, err := pluginsrepo.New(tx).GatewayDistributedToPrincipal(ctx, pluginsrepo.GatewayDistributedToPrincipalParams{
		OrganizationID: organizationID,
		ProjectID:      projectID,
		PrincipalUrn:   urn.PrincipalWildcard,
		GatewayID:      uuid.NullUUID{UUID: gatewayID, Valid: true},
	})
	if err != nil {
		return unavailable(fmt.Errorf("check gateway plugin audience: %w", err))
	}
	if distributed {
		return ErrPrivateGatewayAudience
	}
	return nil
}

func checkPrivateGatewayAudience(ctx context.Context, tx pgx.Tx, organizationID string, projectID, pluginID, gatewayID uuid.UUID, desired []string) error {
	if !containsEveryone(desired) {
		return nil
	}
	storedMode, err := pluginsrepo.New(tx).GetPluginGatewayNetworkAccessMode(ctx, pluginsrepo.GetPluginGatewayNetworkAccessModeParams{
		PluginID:       pluginID,
		GatewayID:      gatewayID,
		OrganizationID: organizationID,
		ProjectID:      projectID,
	})
	if err != nil {
		return unavailable(fmt.Errorf("resolve plugin gateway network access: %w", err))
	}
	mode, err := networkaccess.Effective(storedMode)
	if err != nil {
		return unavailable(fmt.Errorf("resolve plugin gateway network access: %w", err))
	}
	if mode == networkaccess.ModePrivateOnly {
		return ErrPrivateGatewayAudience
	}
	return nil
}

func checkPluginPrivateGateways(ctx context.Context, tx pgx.Tx, organizationID string, projectID, pluginID uuid.UUID, desired []string) error {
	if !containsEveryone(desired) {
		return nil
	}
	storedModes, err := pluginsrepo.New(tx).ListPluginGatewayNetworkAccessModes(ctx, pluginsrepo.ListPluginGatewayNetworkAccessModesParams{
		OrganizationID: organizationID,
		ProjectID:      projectID,
		PluginID:       pluginID,
	})
	if err != nil {
		return unavailable(fmt.Errorf("list plugin gateway network access: %w", err))
	}
	for _, storedMode := range storedModes {
		mode, err := networkaccess.Effective(storedMode)
		if err != nil {
			return unavailable(fmt.Errorf("resolve plugin gateway network access: %w", err))
		}
		if mode == networkaccess.ModePrivateOnly {
			return ErrPrivateGatewayAudience
		}
	}
	return nil
}

func containsEveryone(principals []string) bool {
	return slices.Contains(principals, urn.PrincipalWildcard)
}

func listPluginAssignments(ctx context.Context, tx pgx.Tx, organizationID string, projectID, pluginID uuid.UUID) ([]string, error) {
	result, err := pluginsrepo.New(tx).ListCompletePluginAudience(ctx, pluginsrepo.ListCompletePluginAudienceParams{
		PluginID:       pluginID,
		OrganizationID: organizationID,
		ProjectID:      projectID,
	})
	if err != nil {
		return nil, fmt.Errorf("list complete plugin audience: %w", err)
	}
	return result, nil
}

func unavailable(cause error) error {
	if cause == nil {
		cause = ErrUnavailable
	}
	return fmt.Errorf("%w: %w", ErrUnavailable, cause)
}
