package environments

import (
	"context"
	"log/slog"

	"github.com/google/uuid"

	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/environments/envattach"
	"github.com/speakeasy-api/gram/server/internal/environments/repo"
	"github.com/speakeasy-api/gram/server/internal/toolconfig"
)

// ResolveReadableEnvironment loads an environment the caller selected by slug
// or ID and requires enforced RBAC and environment:read on it before returning.
//
// A selection that does not resolve is authorized against the project before
// not-found is reported, so the response cannot be used as an existence oracle
// by callers without environment:read. Every returned error is an
// *oops.ShareableError.
func ResolveReadableEnvironment(ctx context.Context, logger *slog.Logger, engine *authz.Engine, db repo.DBTX, projectID uuid.UUID, selected toolconfig.SlugOrID) (repo.Environment, error) {
	return envattach.ResolveReadable(ctx, logger, engine, db, projectID, selected)
}
