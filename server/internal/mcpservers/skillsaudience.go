package mcpservers

import (
	"context"
	"errors"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	gen "github.com/speakeasy-api/gram/server/gen/mcp_servers"
	"github.com/speakeasy-api/gram/server/gen/types"
	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/mcp/mcpskills"
	"github.com/speakeasy-api/gram/server/internal/mcpservers/repo"
	"github.com/speakeasy-api/gram/server/internal/mcpservers/serveraccess"
	"github.com/speakeasy-api/gram/server/internal/mv"
	"github.com/speakeasy-api/gram/server/internal/o11y"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

// skillsAudienceFromAPI maps the API's audience to the stored one, where the
// members-only default is stored as NULL.
func skillsAudienceFromAPI(audience types.McpServerSkillsAudience) (mcpskills.Audience, bool) {
	switch audience {
	case "members":
		return mcpskills.AudienceMembers, true
	case "all_users":
		return mcpskills.AudienceAllUsers, true
	default:
		return mcpskills.AudienceMembers, false
	}
}

// SetSkillsAudience chooses who an MCP server serves its linked skills to.
// Serving all users makes the server's linked skills as public as the server,
// so only a public server may choose it.
func (s *Service) SetSkillsAudience(ctx context.Context, payload *gen.SetSkillsAudiencePayload) (*types.McpServer, error) {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil || authCtx.ProjectID == nil {
		return nil, oops.C(oops.CodeUnauthorized)
	}

	logger := s.logger.With(attr.SlogProjectID(authCtx.ProjectID.String()))

	serverID, err := uuid.Parse(payload.ID)
	if err != nil {
		return nil, oops.E(oops.CodeBadRequest, err, "invalid mcp server id").LogError(ctx, logger)
	}
	audience, ok := skillsAudienceFromAPI(payload.SkillsAudience)
	if !ok {
		return nil, oops.E(oops.CodeBadRequest, nil, "invalid skills audience").LogError(ctx, logger)
	}

	if _, err := s.requireServerWriteUnlocked(ctx, serverID, *authCtx.ProjectID, logger); err != nil {
		return nil, err
	}

	dbtx, err := s.db.Begin(ctx)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "begin transaction").LogError(ctx, logger)
	}
	defer o11y.NoLogDefer(func() error { return dbtx.Rollback(ctx) })

	txRepo := repo.New(dbtx)
	existing, err := txRepo.LockMCPServerByIDAndProjectID(ctx, repo.LockMCPServerByIDAndProjectIDParams{
		ID:        serverID,
		ProjectID: *authCtx.ProjectID,
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, oops.E(oops.CodeNotFound, err, "mcp server not found").LogError(ctx, logger)
		}
		return nil, oops.E(oops.CodeUnexpected, err, "get mcp server").LogError(ctx, logger)
	}
	// Authorization keys on the locked row, which is authoritative if the
	// backing changed after the unlocked check.
	if err := s.authz.Require(ctx, authz.MCPServer(serveraccess.ResourceID(existing.ID, existing.ToolsetID), authz.ProjectIDOf(*authCtx.ProjectID)).Write()); err != nil {
		return nil, err
	}
	if audience == mcpskills.AudienceAllUsers {
		// Widening publishes the server's linked skills beyond the
		// organization, so the caller must also be able to read the
		// project's skills. Narrowing stays open to every server writer.
		if err := s.authz.Require(ctx, authz.Skills(authz.ProjectIDOf(*authCtx.ProjectID)).Read()); err != nil {
			return nil, err
		}
		// Only the hosted serving path applies the audience; remote and
		// tunneled servers pass skills requests through to their upstream.
		if !existing.ToolsetID.Valid {
			return nil, oops.E(oops.CodeBadRequest, nil, "only a hosted MCP server can serve its skills to all users").LogInfo(ctx, logger)
		}
		if existing.Visibility != VisibilityPublic {
			return nil, oops.E(oops.CodeBadRequest, nil, "only a public MCP server can serve its skills to all users").LogInfo(ctx, logger)
		}
	}

	updated, err := txRepo.SetMCPServerSkillsAudience(ctx, repo.SetMCPServerSkillsAudienceParams{
		SkillsAudience: conv.ToPGTextEmpty(string(audience)),
		ID:             serverID,
		ProjectID:      *authCtx.ProjectID,
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, oops.E(oops.CodeNotFound, err, "mcp server not found").LogError(ctx, logger)
		}
		return nil, oops.E(oops.CodeUnexpected, err, "update mcp server skills audience").LogError(ctx, logger)
	}

	if err := s.audit.LogMcpServerUpdate(ctx, dbtx, audit.LogMcpServerUpdateEvent{
		OrganizationID:          authCtx.ActiveOrganizationID,
		ProjectID:               *authCtx.ProjectID,
		Actor:                   urn.NewPrincipal(urn.PrincipalTypeUser, authCtx.UserID),
		ActorDisplayName:        authCtx.Email,
		ActorSlug:               nil,
		McpServerURN:            urn.NewMcpServer(updated.ID),
		McpServerName:           conv.FromPGTextOrEmpty[string](updated.Name),
		McpServerSlug:           conv.FromPGTextOrEmpty[string](updated.Slug),
		McpServerSnapshotBefore: mv.BuildMcpServerView(existing),
		McpServerSnapshotAfter:  mv.BuildMcpServerView(updated),
	}); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "log mcp server skills audience update").LogError(ctx, logger)
	}

	if err := dbtx.Commit(ctx); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "commit transaction").LogError(ctx, logger)
	}

	view, _ := s.buildMcpServerView(ctx, authCtx.ActiveOrganizationID, updated)
	return view, nil
}
