package plugins

import (
	"context"
	"fmt"
	"slices"

	"github.com/google/uuid"

	agentrepo "github.com/speakeasy-api/gram/server/internal/agent/repo"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/mv"
	"github.com/speakeasy-api/gram/server/internal/oops"
	projectsrepo "github.com/speakeasy-api/gram/server/internal/projects/repo"
)

// VerifyClaudeObservabilityDownload records proof only for an otherwise eligible
// member download. It deliberately performs no status rendering, publication,
// policy changes, or key minting. The caller must reread authorized rows and
// apply the strict download gate before rendering an archive.
func (s *Service) VerifyClaudeObservabilityDownload(ctx context.Context, orgID string, projectID uuid.UUID, principals []string) error {
	ac, ok := contextvalues.GetAuthContext(ctx)
	if !ok || ac == nil || ac.ActiveOrganizationID != orgID {
		return oops.C(oops.CodeForbidden)
	}
	// Repeat the member endpoint's current selection, not dashboard project-write
	// authorization: verification repairs evidence, not the desired configuration.
	rows, err := agentrepo.New(s.db).GetAgentPluginSet(ctx, agentrepo.GetAgentPluginSetParams{OrganizationID: orgID, PrincipalUrns: principals})
	if err != nil {
		return fmt.Errorf("list agent plugins for download verification: %w", err)
	}
	candidates := mv.ObservabilityPluginVerificationRows(rows)
	index := slices.IndexFunc(candidates, func(row agentrepo.GetAgentPluginSetRow) bool {
		return row.ProjectID == projectID
	})
	if index < 0 {
		return oops.C(oops.CodeForbidden)
	}
	candidate := candidates[index]
	project, err := projectsrepo.New(s.db).GetProjectWithOrganizationMetadata(ctx, projectID)
	if err != nil {
		return fmt.Errorf("load project for download verification: %w", err)
	}
	if project.ID != orgID || project.ProjectID != projectID {
		return oops.C(oops.CodeForbidden)
	}
	connection, err := s.repo.GetGitHubConnection(ctx, projectID)
	if err != nil {
		return fmt.Errorf("load GitHub connection for download verification: %w", err)
	}
	// Check both the project and connection before any repository resolution/RPC.
	// A misplaced historical binding must never become a cross-org fetch target.
	if connection.ProjectID != projectID || !connection.OrganizationID.Valid || connection.OrganizationID.String != orgID {
		return oops.C(oops.CodeForbidden)
	}
	if candidate.ObservabilityDownloadEnabled {
		return nil
	}
	_, err = s.reconcileLegacyHooks(ctx, projectID, orgID, connection, legacyHooksCheck{rename: false, orgSlug: "", flatProof: nil})
	if err != nil {
		return oops.E(oops.CodeFailedPrecondition, err, "The published Claude observability package could not be verified. Retry the download or ask an administrator to verify the published integration.")
	}
	rows, err = agentrepo.New(s.db).GetAgentPluginSet(ctx, agentrepo.GetAgentPluginSetParams{OrganizationID: orgID, PrincipalUrns: principals})
	if err != nil {
		return fmt.Errorf("reread agent plugins after download verification: %w", err)
	}
	verified := mv.ObservabilityPluginRow(rows)
	if verified == nil || verified.ProjectID != projectID {
		return oops.E(oops.CodeFailedPrecondition, nil, "The published Claude observability package could not be verified. Retry the download or ask an administrator to verify the published integration.")
	}
	return nil
}
