package envattach

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/environments/repo"
	mcpmetadatarepo "github.com/speakeasy-api/gram/server/internal/mcpmetadata/repo"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/toolconfig"
)

func safeLogger(logger *slog.Logger) *slog.Logger {
	if logger != nil {
		return logger
	}
	return slog.New(slog.DiscardHandler)
}

// RequireEnforced refuses callers for whom RBAC is not enforced, such as
// API keys without principal grants or session-less contexts outside enforced
// surfaces.
func RequireEnforced(ctx context.Context, logger *slog.Logger, engine *authz.Engine, projectID uuid.UUID) error {
	log := safeLogger(logger)
	if engine == nil {
		return oops.E(oops.CodeUnexpected, nil, "authorization engine is required").LogError(ctx, log, attr.SlogProjectID(projectID.String()))
	}

	enforced, err := engine.ShouldEnforce(ctx)
	if err != nil {
		if _, ok := errors.AsType[*oops.ShareableError](err); ok {
			return err
		}
		return oops.E(oops.CodeUnexpected, err, "check authorization enforcement").LogError(ctx, log, attr.SlogProjectID(projectID.String()))
	}
	if !enforced {
		return oops.E(oops.CodeForbidden, nil, "attaching an environment requires an enforced authorization grant").LogWarn(ctx, log, attr.SlogProjectID(projectID.String()))
	}
	return nil
}

// ResolveReadable loads an environment by slug or ID within projectID and
// requires enforced RBAC and environment:read on it before returning.
//
// A selection that does not resolve requires project-wide
// environment:read before reporting not found, so callers without
// environment:read receive 403 Forbidden rather than an existence signal.
func ResolveReadable(
	ctx context.Context,
	logger *slog.Logger,
	engine *authz.Engine,
	db repo.DBTX,
	projectID uuid.UUID,
	selected toolconfig.SlugOrID,
) (repo.Environment, error) {
	if err := RequireEnforced(ctx, logger, engine, projectID); err != nil {
		return repo.Environment{}, err
	}
	return resolveReadableAfterEnforcement(ctx, logger, engine, db, projectID, selected)
}

func resolveReadableAfterEnforcement(
	ctx context.Context,
	logger *slog.Logger,
	engine *authz.Engine,
	db repo.DBTX,
	projectID uuid.UUID,
	selected toolconfig.SlugOrID,
) (repo.Environment, error) {
	if selected.IsEmpty() {
		return repo.Environment{}, oops.E(oops.CodeBadRequest, nil, "environment id or slug is required")
	}

	queries := repo.New(db)
	var environment repo.Environment
	var err error
	if selected.ID != uuid.Nil {
		environment, err = queries.GetEnvironmentByID(ctx, repo.GetEnvironmentByIDParams{
			ID:        selected.ID,
			ProjectID: projectID,
		})
	} else {
		environment, err = queries.GetEnvironmentBySlug(ctx, repo.GetEnvironmentBySlugParams{
			Slug:      strings.ToLower(selected.Slug),
			ProjectID: projectID,
		})
	}

	switch {
	case errors.Is(err, pgx.ErrNoRows):
		if authErr := engine.Require(ctx, authz.Environments(authz.ProjectIDOf(projectID)).Read()); authErr != nil {
			return repo.Environment{}, authErr
		}
		return repo.Environment{}, oops.E(oops.CodeNotFound, err, "environment not found")
	case err != nil:
		return repo.Environment{}, oops.E(oops.CodeUnexpected, err, "failed to load environment").LogError(ctx, safeLogger(logger), attr.SlogProjectID(projectID.String()))
	}

	if err := engine.Require(ctx, authz.Environment(authz.EnvironmentIDOf(environment.ID), authz.ProjectIDOf(projectID)).Read()); err != nil {
		return repo.Environment{}, err
	}

	return environment, nil
}

// Authorize verifies that the caller may attach the selected environment to
// the target resource(s). It requires:
//  1. Enforced RBAC for ctx (unenforced callers receive 403 Forbidden).
//  2. Every targetWrite check (at least one check is required).
//  3. environment:read on the resolved environment (with project-wide
//     environment:read required before reporting not found).
func Authorize(
	ctx context.Context,
	logger *slog.Logger,
	engine *authz.Engine,
	db repo.DBTX,
	projectID uuid.UUID,
	selected toolconfig.SlugOrID,
	targetWrite ...authz.Check,
) (repo.Environment, error) {
	if err := RequireEnforced(ctx, logger, engine, projectID); err != nil {
		return repo.Environment{}, err
	}
	if len(targetWrite) == 0 {
		return repo.Environment{}, oops.E(oops.CodeUnexpected, nil, "target write check is required").LogError(ctx, safeLogger(logger), attr.SlogProjectID(projectID.String()))
	}
	if err := engine.Require(ctx, targetWrite...); err != nil {
		return repo.Environment{}, err
	}
	return resolveReadableAfterEnforcement(ctx, logger, engine, db, projectID, selected)
}

// AuthorizeUnlink verifies that the caller may remove an environment link from
// the target resource(s). It requires enforced RBAC, every targetWrite check, and
// environment:read on the linked environment (or project-wide environment:read
// when no link exists).
func AuthorizeUnlink(
	ctx context.Context,
	logger *slog.Logger,
	engine *authz.Engine,
	projectID uuid.UUID,
	linked repo.Environment,
	lookupErr error,
	targetWrite ...authz.Check,
) error {
	if err := RequireEnforced(ctx, logger, engine, projectID); err != nil {
		return err
	}
	if len(targetWrite) == 0 {
		return oops.E(oops.CodeUnexpected, nil, "target write check is required").LogError(ctx, safeLogger(logger), attr.SlogProjectID(projectID.String()))
	}
	if err := engine.Require(ctx, targetWrite...); err != nil {
		return err
	}

	switch {
	case errors.Is(lookupErr, pgx.ErrNoRows):
		return engine.Require(ctx, authz.Environments(authz.ProjectIDOf(projectID)).Read())
	case lookupErr != nil:
		return oops.E(oops.CodeUnexpected, lookupErr, "failed to load linked environment").LogError(ctx, safeLogger(logger), attr.SlogProjectID(projectID.String()))
	}
	return engine.Require(ctx, authz.Environment(authz.EnvironmentIDOf(linked.ID), authz.ProjectIDOf(projectID)).Read())
}

// CanAttach reports whether the caller may attach environment to the target
// resource(s) without recording an authz challenge denial. Unenforced callers
// always receive false.
func CanAttach(
	ctx context.Context,
	engine *authz.Engine,
	environment repo.Environment,
	targetWrite ...authz.Check,
) (bool, error) {
	if engine == nil {
		return false, oops.E(oops.CodeUnexpected, nil, "authorization engine is required")
	}
	if len(targetWrite) == 0 {
		return false, oops.E(oops.CodeUnexpected, nil, "target write check is required")
	}

	enforced, err := engine.ShouldEnforce(ctx)
	if err != nil {
		return false, fmt.Errorf("check authorization enforcement: %w", err)
	}
	if !enforced {
		return false, nil
	}

	checks := make([]authz.Check, 0, len(targetWrite)+1)
	checks = append(checks, targetWrite...)
	checks = append(checks, authz.Environment(authz.EnvironmentIDOf(environment.ID), authz.ProjectIDOf(environment.ProjectID)).Read())

	decision, err := engine.Decide(authz.WithoutChallenges(ctx), checks...)
	if err != nil {
		return false, fmt.Errorf("authorize environment attachment: %w", err)
	}
	return decision.AllAllowed, nil
}

// ContentSource names the source of a tool or resource: its URN kind and
// source slug. Hosted calls load the environment linked to it.
type ContentSource struct {
	Kind string
	Slug string
}

// AuthorizeToolsetContent verifies that the caller may add tools or resources
// from added to toolsetID. Hosted calls to them load stored values from every
// environment the call can run with: the environment linked to each added
// item's source, the toolset's linked environment, the MCP metadata default
// environment of its server, the toolset's default environment, the
// environment on each MCP server that serves it, and each environment an
// assistant binds to those servers. When any such environment exists, this
// requires enforced RBAC, every targetWrite check, and environment:read on
// each of them. With none, it requires nothing beyond the caller's own target
// check.
func AuthorizeToolsetContent(
	ctx context.Context,
	logger *slog.Logger,
	engine *authz.Engine,
	db repo.DBTX,
	projectID uuid.UUID,
	toolsetID uuid.UUID,
	added []ContentSource,
	targetWrite ...authz.Check,
) error {
	log := safeLogger(logger)
	if engine == nil {
		return oops.E(oops.CodeUnexpected, nil, "authorization engine is required").LogError(ctx, log, attr.SlogProjectID(projectID.String()))
	}
	if len(targetWrite) == 0 {
		return oops.E(oops.CodeUnexpected, nil, "target write check is required").LogError(ctx, log, attr.SlogProjectID(projectID.String()))
	}

	queries := repo.New(db)
	envIDs := make([]uuid.UUID, 0, 4)
	seen := make(map[uuid.UUID]struct{}, 4)
	add := func(id uuid.UUID) {
		if _, ok := seen[id]; ok {
			return
		}
		seen[id] = struct{}{}
		envIDs = append(envIDs, id)
	}

	seenSources := make(map[ContentSource]struct{}, len(added))
	for _, source := range added {
		if _, ok := seenSources[source]; ok {
			continue
		}
		seenSources[source] = struct{}{}
		sourceEnv, err := queries.GetEnvironmentForSource(ctx, repo.GetEnvironmentForSourceParams{
			SourceKind: source.Kind,
			SourceSlug: source.Slug,
			ProjectID:  projectID,
		})
		switch {
		case err == nil:
			add(sourceEnv.ID)
		case !errors.Is(err, pgx.ErrNoRows):
			return oops.E(oops.CodeUnexpected, err, "fetch source environment").LogError(ctx, log, attr.SlogProjectID(projectID.String()))
		}
	}

	linked, err := queries.GetEnvironmentForToolset(ctx, repo.GetEnvironmentForToolsetParams{
		ToolsetID: toolsetID,
		ProjectID: projectID,
	})
	switch {
	case err == nil:
		add(linked.ID)
	case !errors.Is(err, pgx.ErrNoRows):
		return oops.E(oops.CodeUnexpected, err, "fetch linked toolset environment").LogError(ctx, log, attr.SlogProjectID(projectID.String()))
	}

	metadata, err := mcpmetadatarepo.New(db).GetMetadataByBackendID(ctx, mcpmetadatarepo.GetMetadataByBackendIDParams{
		ProjectID:      projectID,
		BackendID:      toolsetID,
		ToolsetBackend: true,
	})
	switch {
	case err == nil:
		if metadata.DefaultEnvironmentID.Valid {
			add(metadata.DefaultEnvironmentID.UUID)
		}
	case !errors.Is(err, pgx.ErrNoRows):
		return oops.E(oops.CodeUnexpected, err, "fetch MCP metadata environment").LogError(ctx, log, attr.SlogProjectID(projectID.String()))
	}

	serving, err := queries.ListServingEnvironmentIDsForToolset(ctx, repo.ListServingEnvironmentIDsForToolsetParams{
		ToolsetID: toolsetID,
		ProjectID: projectID,
	})
	if err != nil {
		return oops.E(oops.CodeUnexpected, err, "list environments serving toolset").LogError(ctx, log, attr.SlogProjectID(projectID.String()))
	}
	for _, id := range serving {
		add(id)
	}

	if len(envIDs) == 0 {
		return nil
	}

	if err := RequireEnforced(ctx, logger, engine, projectID); err != nil {
		return err
	}

	// targetWrite may be an authz.Either, which must be checked on its own.
	if err := engine.Require(ctx, targetWrite...); err != nil {
		return err
	}
	checks := make([]authz.Check, 0, len(envIDs))
	for _, id := range envIDs {
		checks = append(checks, authz.Environment(authz.EnvironmentIDOf(id), authz.ProjectIDOf(projectID)).Read())
	}
	return engine.Require(ctx, checks...)
}
