package remotemcp

import (
	"context"
	"errors"
	"log/slog"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/mcpservers/serveraccess"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/remotemcp/repo"
)

// headerBackend is the remote backend a header belongs to. An unknown header
// gives uuid.Nil, which no server fronts, so only callers who could read or
// manage every server learn that it does not exist.
func (s *Service) headerBackend(ctx context.Context, logger *slog.Logger, projectID uuid.UUID, headerID uuid.UUID) (uuid.UUID, error) {
	header, err := repo.New(s.db).GetServerHeader(ctx, repo.GetServerHeaderParams{
		ID:        headerID,
		ProjectID: projectID,
	})
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return uuid.Nil, nil
	case err != nil:
		return uuid.Nil, oops.E(oops.CodeUnexpected, err, "get remote mcp server header").LogError(ctx, logger)
	}
	return header.RemoteMcpServerID, nil
}

// managesEveryServerOnURL reports whether the caller manages every live server
// proxying to url, through any backend. Failures read as false.
func (s *Service) managesEveryServerOnURL(ctx context.Context, logger *slog.Logger, projectID uuid.UUID, url string) bool {
	sharing, err := repo.New(s.db).ListMcpServerIDsByRemoteURL(ctx, repo.ListMcpServerIDsByRemoteURLParams{ProjectID: projectID, Url: url})
	if err != nil {
		logger.WarnContext(ctx, "list mcp servers sharing the protected resource", attr.SlogError(err))
		return false
	}
	perServer := make([]authz.Check, len(sharing))
	for i, id := range sharing {
		perServer[i] = authz.MCPServer(authz.MCPServerIDOf(id), authz.ProjectIDOf(projectID)).Write()
	}
	decisions, err := s.authz.Decide(authz.WithoutChallenges(ctx), serveraccess.WriteChecks(projectID, perServer)...)
	if err != nil {
		logger.WarnContext(ctx, "evaluate protected resource write access", attr.SlogError(err))
		return false
	}
	return decisions.AllAllowed
}
