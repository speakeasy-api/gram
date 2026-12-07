package toolsets

import (
	"context"
	"log/slog"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

func (s *Service) SetLoggerForTest(logger *slog.Logger) { s.logger = logger }

func EnsureGeneratedMcpSlugForTest(ctx context.Context, tx pgx.Tx, logger *slog.Logger, orgSlug, orgID string, projectID uuid.UUID, slug string) (string, error) {
	return ensureGeneratedMcpSlug(ctx, tx, logger, orgSlug, orgID, projectID, slug)
}
