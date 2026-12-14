package agent

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"slices"

	"github.com/google/uuid"

	gen "github.com/speakeasy-api/gram/server/gen/agent"
	"github.com/speakeasy-api/gram/server/internal/agent/repo"
	"github.com/speakeasy-api/gram/server/internal/auth"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/mv"
	"github.com/speakeasy-api/gram/server/internal/oops"
)

// ClaudeObservabilityPlugins renders a member's Claude observability plugin
// for upload to claude.ai, with a hooks key owned by that member.
type ClaudeObservabilityPlugins interface {
	ClaudeWebObservabilityPlugin(ctx context.Context, orgID, orgSlug string, projectID uuid.UUID, projectSlug, userID string) ([]byte, error)
}

// claudeObservabilityVerifier is an internal preflight, not a polling or wire
// contract. It may record repository evidence but must not mint a key.
type claudeObservabilityVerifier interface {
	VerifyClaudeObservabilityDownload(context.Context, string, uuid.UUID, []string) error
}

// WithClaudeObservabilityPlugins sets the renderer behind
// getClaudeObservabilityPlugin. Nil reports the plugin as unavailable.
func (s *Service) WithClaudeObservabilityPlugins(renderer ClaudeObservabilityPlugins) *Service {
	s.claudePlugins = renderer
	return s
}

// GetClaudeObservabilityPlugin returns the observability plugin the device
// installs locally, packaged for claude.ai: Claude's cloud environment runs no
// device agent to report the user, so the plugin's own key identifies them.
func (s *Service) GetClaudeObservabilityPlugin(ctx context.Context, payload *gen.GetClaudeObservabilityPluginPayload) (*gen.GetClaudeObservabilityPluginResult, io.ReadCloser, error) {
	// Only a per-user key: the org install key is shared by every device in
	// the organization, so a vouched email from it proves nothing, and this
	// call mints a key attributed to the member and revokes their previous
	// one. resolveMember refuses agent identities and charges the member's
	// getMyConnections budget, so repeated downloads cannot churn keys
	// without limit.
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil {
		return nil, nil, oops.C(oops.CodeUnauthorized)
	}
	// A GET, but it stores a new key, so the read-only demo refuses it.
	if err := authz.RequireWritable(ctx); err != nil {
		return nil, nil, err
	}
	if slices.Contains(authCtx.APIKeyScopes, auth.APIKeyScopeAgent.String()) {
		return nil, nil, oops.E(oops.CodeForbidden, nil, "the Claude observability plugin requires a per-user key; the org install key cannot download it")
	}
	member, err := s.resolveMember(ctx, nil, "the Claude observability plugin")
	if err != nil {
		return nil, nil, err
	}
	if member.userID == "" {
		return nil, nil, oops.E(oops.CodeForbidden, nil, "the enrolled user is not a member of this organization")
	}
	organizationID, userID, principals := member.organizationID, member.userID, member.principals

	rows, err := s.repo.GetAgentPluginSet(ctx, repo.GetAgentPluginSetParams{
		OrganizationID: organizationID,
		PrincipalUrns:  principals,
	})
	if err != nil {
		return nil, nil, oops.E(oops.CodeUnexpected, err, "error listing agent plugins").LogError(ctx, s.logger)
	}
	if verifier, ok := s.claudePlugins.(claudeObservabilityVerifier); ok && mv.ObservabilityPluginRow(rows) == nil {
		var verificationErr error
		// Bound attempts to the initially authorized candidates. Before each
		// attempt, recheck current assignments, opt-in and name ownership.
		for _, candidate := range mv.ObservabilityPluginVerificationRows(rows) {
			eligible := slices.ContainsFunc(mv.ObservabilityPluginVerificationRows(rows), func(row repo.GetAgentPluginSetRow) bool {
				return row.ProjectID == candidate.ProjectID && !row.ObservabilityDownloadEnabled
			})
			if !eligible {
				continue
			}
			if err := verifier.VerifyClaudeObservabilityDownload(ctx, organizationID, candidate.ProjectID, principals); err != nil && verificationErr == nil {
				verificationErr = fmt.Errorf("verify Claude observability download: %w", err)
			}
			// Even a failed preflight may update evidence (including verified
			// absence). Only the current authorized strict selector can render.
			rows, err = s.repo.GetAgentPluginSet(ctx, repo.GetAgentPluginSetParams{OrganizationID: organizationID, PrincipalUrns: principals})
			if err != nil {
				return nil, nil, oops.E(oops.CodeUnexpected, err, "error listing verified agent plugins")
			}
			if mv.ObservabilityPluginRow(rows) != nil {
				break
			}
			if verificationErr == nil {
				verificationErr = oops.E(oops.CodeFailedPrecondition, nil, "The published Claude observability package could not be verified. Retry the download or ask an administrator to verify the published integration.")
			}
		}
		if mv.ObservabilityPluginRow(rows) == nil && verificationErr != nil {
			return nil, nil, verificationErr
		}
	}
	row := mv.ObservabilityPluginRow(rows)
	if row == nil || s.claudePlugins == nil {
		return nil, nil, oops.E(oops.CodeNotFound, nil, "this organization has no observability plugin")
	}

	archive, err := s.claudePlugins.ClaudeWebObservabilityPlugin(ctx, organizationID, row.OrganizationSlug, row.ProjectID, row.ProjectSlug, userID)
	if err != nil {
		return nil, nil, oops.E(oops.CodeUnexpected, err, "error generating claude observability plugin").LogError(ctx, s.logger)
	}
	return &gen.GetClaudeObservabilityPluginResult{
		ContentType:        "application/zip",
		ContentDisposition: fmt.Sprintf(`attachment; filename="%s-observability-claude.zip"`, row.OrganizationSlug),
	}, io.NopCloser(bytes.NewReader(archive)), nil
}
