package toolsets

import (
	"context"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/plugins/configwrite"
	pluginsrepo "github.com/speakeasy-api/gram/server/internal/plugins/repo"
	"github.com/speakeasy-api/gram/server/internal/plugins/roledelivery"
)

// requireToolsetPackageWrite guards package-affecting changes without
// preventing edits to toolsets that no marketplace package carries.
func requireToolsetPackageWrite(ctx context.Context, tx pgx.Tx, actor *contextvalues.AuthContext, toolsetID uuid.UUID) error {
	if configwrite.Refusal(ctx) == nil {
		return nil
	}
	attached, err := pluginsrepo.New(tx).HasPluginMembershipForToolset(ctx, pluginsrepo.HasPluginMembershipForToolsetParams{ProjectID: *actor.ProjectID, ToolsetID: toolsetID})
	if err != nil {
		return oops.E(oops.CodeUnexpected, err, "check toolset plugin membership")
	}
	if !attached {
		return nil
	}
	if err := configwrite.Require(ctx, tx, actor.ActiveOrganizationID, *actor.ProjectID); err != nil {
		return fmt.Errorf("authorize marketplace package change: %w", err)
	}
	return nil
}

// requireHostedServerPackageWrite also sees a disabled canonical server whose
// stored display name remains part of the plugin configuration.
func requireHostedServerPackageWrite(ctx context.Context, tx pgx.Tx, organizationID string, projectID, serverID uuid.UUID) error {
	if configwrite.Refusal(ctx) == nil {
		return nil
	}
	attached, err := pluginsrepo.New(tx).HasPluginMembershipForMCPServer(ctx, pluginsrepo.HasPluginMembershipForMCPServerParams{ProjectID: projectID, McpServerID: serverID})
	if err != nil {
		return oops.E(oops.CodeUnexpected, err, "check hosted server plugin membership")
	}
	if !attached {
		return nil
	}
	if err := configwrite.Require(ctx, tx, organizationID, projectID); err != nil {
		return fmt.Errorf("authorize hosted server package change: %w", err)
	}
	return nil
}

// reconcileToolsetPluginContent may attach an otherwise unattached toolset to
// role plugins. Support sessions in connected projects may edit unattached
// toolsets, but may not change marketplace membership as a side effect.
func reconcileToolsetPluginContent(ctx context.Context, tx pgx.Tx, actor *contextvalues.AuthContext, toolsetID uuid.UUID) ([]uuid.UUID, error) {
	allowed, err := configwrite.Allowed(ctx, pluginsrepo.New(tx), actor.ActiveOrganizationID, *actor.ProjectID)
	if err != nil {
		return nil, fmt.Errorf("check role plugin write eligibility: %w", err)
	}
	if !allowed {
		return nil, nil
	}
	removed, err := roledelivery.ContentChanged(ctx, tx, actor.ActiveOrganizationID, *actor.ProjectID, toolsetID, nil)
	if err != nil {
		return nil, fmt.Errorf("reconcile role plugin content: %w", err)
	}
	return removed, nil
}

// toolsetCarriedByPlugin reports, inside the mutation's transaction, whether a
// plugin carries the toolset directly or through an enabled MCP server it
// backs. Callers probe before any write in the same transaction that could
// detach the toolset from a plugin, such as deleting its hosted wrapper.
func (s *Service) toolsetCarriedByPlugin(ctx context.Context, tx pgx.Tx, authCtx *contextvalues.AuthContext, toolsetID uuid.UUID) (bool, error) {
	// With both publication paths off, only the content lock is needed.
	// Returning true reaches the request helper after the mutation finishes;
	// taking the lock here could invert the later plugin-row lock order.
	if !s.publicationRequests.Enabled && !s.pluginsGitHubEnabled {
		return true, nil
	}
	attached, err := pluginsrepo.New(tx).HasPluginMembershipForToolset(ctx, pluginsrepo.HasPluginMembershipForToolsetParams{ProjectID: *authCtx.ProjectID, ToolsetID: toolsetID})
	if err != nil {
		return false, fmt.Errorf("check toolset plugin membership: %w", err)
	}
	return attached, nil
}

// requestPluginPublication records a durable package refresh in the
// mutation's transaction for a toolset change a plugin carries.
func (s *Service) requestPluginPublication(ctx context.Context, tx pgx.Tx, authCtx *contextvalues.AuthContext) error {
	if err := s.publicationRequests.Project(ctx, tx, authCtx.ActiveOrganizationID, *authCtx.ProjectID, authCtx.UserID); err != nil {
		return fmt.Errorf("request plugin publication: %w", err)
	}
	return nil
}

// publishPluginsAfterToolsetChange queues the existing project publisher after
// a committed toolset change a plugin carries. Projects without a marketplace
// enqueue nothing. A failed probe stays best-effort: the periodic publisher
// sweep remains the safety net.
func (s *Service) publishPluginsAfterToolsetChange(ctx context.Context, authCtx *contextvalues.AuthContext) {
	if !s.pluginsGitHubEnabled {
		return
	}
	connected, err := pluginsrepo.New(s.db).HasPluginGithubConnectionForProject(context.WithoutCancel(ctx), *authCtx.ProjectID)
	if err != nil {
		s.logger.WarnContext(ctx, "check marketplace connection after toolset mutation", attr.SlogError(err))
		return
	}
	s.triggerPluginPublish(ctx, authCtx, connected, false)
}
