package mcp

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	assistantrepo "github.com/speakeasy-api/gram/server/internal/assistants/repo"
	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/environments"
	environmentsrepo "github.com/speakeasy-api/gram/server/internal/environments/repo"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/toolconfig"
	toolsetsrepo "github.com/speakeasy-api/gram/server/internal/toolsets/repo"
)

// headerEnvironment is the environment a hosted MCP request runs with.
type headerEnvironment struct {
	slug string
	// id is the environment admitted for the request, or uuid.Nil when only
	// the toolset's default slug is known. Credential loads use it in
	// preference to the slug so they read the row that was authorized.
	id uuid.UUID
}

// environmentHeaderRefusal is why a Gram-Environment header selection outside
// the attached set was refused. The value is the reason on the refusal's log
// line.
type environmentHeaderRefusal string

const (
	// environmentHeaderRefusalAuthzUnavailable means the service has no
	// authorization engine, so no selection outside the attached set can be
	// checked.
	environmentHeaderRefusalAuthzUnavailable environmentHeaderRefusal = "authz_unavailable"

	// environmentHeaderRefusalCallerOutsideEnforcement means RBAC does not
	// enforce the caller, as with an API key of consumer, chat or producer
	// scope, so the caller cannot hold environment:read and may select only
	// attached environments.
	environmentHeaderRefusalCallerOutsideEnforcement environmentHeaderRefusal = "caller_outside_rbac_enforcement"

	// environmentHeaderRefusalReadDenied means the caller was refused
	// environment:read on the selection, whether no grant covers it or a
	// block on the environment overrides one. It also covers a slug that
	// names no environment when the caller cannot read the project's
	// environments.
	environmentHeaderRefusalReadDenied environmentHeaderRefusal = "environment_read_denied"

	// environmentHeaderRefusalNotFound means the caller may read the project's
	// environments and the selection names none of them.
	environmentHeaderRefusalNotFound environmentHeaderRefusal = "environment_not_found"
)

// resolveHeaderEnvironment resolves the environment selected by the
// Gram-Environment request header for an authenticated hosted MCP request.
//
// An environment already attached to what is being called is permitted
// without requiring environment:read on the caller: the serving toolset's
// default environment, the environment linked to the toolset, the environment
// on the fronting mcp_server, and the calling assistant's environment for that
// server. Any other selection requires RBAC enforcement and environment:read
// via environments.ResolveReadableEnvironment; callers outside RBAC
// enforcement are refused with CodeForbidden for both existing and unknown
// slugs.
//
// Every refusal is logged with its reason. A caller that cannot read the
// project's environments gets the same response whichever rule refused it.
func (s *Service) resolveHeaderEnvironment(
	ctx context.Context,
	toolset *toolsetsrepo.Toolset,
	mcpSlug string,
	cfg *hostedServing,
	defaultEnvironment string,
	headerValue string,
) (headerEnvironment, error) {
	if strings.TrimSpace(headerValue) == "" {
		return headerEnvironment{slug: defaultEnvironment, id: uuid.Nil}, nil
	}

	requestedSlug := conv.ToSlug(headerValue)
	if requestedSlug != "" {
		attached, ok, err := s.attachedHeaderEnvironment(ctx, toolset, cfg, defaultEnvironment, requestedSlug)
		if err != nil {
			return headerEnvironment{}, err
		}
		if ok {
			return attached, nil
		}
	}

	if s.authz == nil {
		s.logHeaderEnvironmentRefusal(ctx, toolset, mcpSlug, cfg, requestedSlug, environmentHeaderRefusalAuthzUnavailable)
		return headerEnvironment{}, oops.C(oops.CodeForbidden)
	}

	if cfg.isPublic {
		prepared, err := s.authz.PrepareContext(ctx)
		if err != nil {
			var shareable *oops.ShareableError
			if errors.As(err, &shareable) && shareable.Code != oops.CodeUnexpected {
				return headerEnvironment{}, fmt.Errorf("principal credential admission: %w", err)
			}
			return headerEnvironment{}, oops.E(oops.CodeUnexpected, err, "failed to load access grants").LogError(ctx, s.logger)
		}
		ctx = prepared
	}

	enforced, err := s.authz.ShouldEnforce(ctx)
	if err != nil {
		return headerEnvironment{}, err
	}
	if !enforced {
		s.logHeaderEnvironmentRefusal(ctx, toolset, mcpSlug, cfg, requestedSlug, environmentHeaderRefusalCallerOutsideEnforcement)
		return headerEnvironment{}, oops.C(oops.CodeForbidden)
	}

	if requestedSlug == "" {
		if authErr := s.authz.Require(ctx, authz.Environments(authz.ProjectIDOf(toolset.ProjectID)).Read()); authErr != nil {
			s.logHeaderEnvironmentRefusal(ctx, toolset, mcpSlug, cfg, requestedSlug, environmentHeaderRefusalReadDenied)
			return headerEnvironment{}, authErr
		}
		s.logHeaderEnvironmentRefusal(ctx, toolset, mcpSlug, cfg, requestedSlug, environmentHeaderRefusalNotFound)
		return headerEnvironment{}, oops.E(oops.CodeNotFound, nil, "environment not found")
	}

	env, err := environments.ResolveReadableEnvironment(ctx, s.logger, s.authz, s.db, toolset.ProjectID, toolconfig.Slug(requestedSlug))
	if err != nil {
		// Any other code is a failed lookup, which is logged where it fails.
		if shareable, ok := errors.AsType[*oops.ShareableError](err); ok {
			if shareable.Code == oops.CodeForbidden {
				s.logHeaderEnvironmentRefusal(ctx, toolset, mcpSlug, cfg, requestedSlug, environmentHeaderRefusalReadDenied)
			}
			if shareable.Code == oops.CodeNotFound {
				s.logHeaderEnvironmentRefusal(ctx, toolset, mcpSlug, cfg, requestedSlug, environmentHeaderRefusalNotFound)
			}
		}
		return headerEnvironment{}, err
	}
	return headerEnvironment{slug: env.Slug, id: env.ID}, nil
}

// logHeaderEnvironmentRefusal records why a header selection was refused. It
// names the selected environment only when the selection is a live environment
// in the toolset's project, the one an operator would attach to the server or
// grant environment:read on. The header value is caller-chosen, so any other
// value stays out of the log: a credential sent in the header by mistake would
// otherwise be recoverable from it.
func (s *Service) logHeaderEnvironmentRefusal(
	ctx context.Context,
	toolset *toolsetsrepo.Toolset,
	mcpSlug string,
	cfg *hostedServing,
	requestedSlug string,
	reason environmentHeaderRefusal,
) {
	attrs := []any{
		attr.SlogReason(string(reason)),
		attr.SlogProjectID(toolset.ProjectID.String()),
		attr.SlogToolsetID(toolset.ID.String()),
		attr.SlogToolsetMCPSlug(mcpSlug),
	}
	if cfg.mcpServerID != nil {
		attrs = append(attrs, attr.SlogMcpServerID(cfg.mcpServerID.String()))
	}

	if requestedSlug != "" {
		selected, err := environmentsrepo.New(s.db).GetEnvironmentBySlug(ctx, environmentsrepo.GetEnvironmentBySlugParams{
			Slug:      requestedSlug,
			ProjectID: toolset.ProjectID,
		})
		if err == nil {
			attrs = append(attrs, attr.SlogEnvironmentID(selected.ID.String()), attr.SlogEnvironmentSlug(selected.Slug))
		}
	}

	s.logger.WarnContext(ctx, "mcp environment header refused", attrs...)
}

// attachedHeaderEnvironment reports whether requestedSlug names an environment
// attached to the toolset, the fronting server, or the calling assistant's
// binding for that server. Every candidate must be a live environment in the
// toolset's project.
func (s *Service) attachedHeaderEnvironment(
	ctx context.Context,
	toolset *toolsetsrepo.Toolset,
	cfg *hostedServing,
	defaultEnvironment string,
	requestedSlug string,
) (headerEnvironment, bool, error) {
	if defaultEnvironment != "" && strings.EqualFold(requestedSlug, defaultEnvironment) {
		return headerEnvironment{slug: defaultEnvironment, id: uuid.Nil}, true, nil
	}

	matches := func(id uuid.UUID, slug string) (headerEnvironment, bool) {
		if id == uuid.Nil || slug == "" || !strings.EqualFold(requestedSlug, slug) {
			return headerEnvironment{slug: "", id: uuid.Nil}, false
		}
		return headerEnvironment{slug: slug, id: id}, true
	}

	linked, err := environmentsrepo.New(s.db).GetEnvironmentForToolset(ctx, environmentsrepo.GetEnvironmentForToolsetParams{
		ToolsetID: toolset.ID,
		ProjectID: toolset.ProjectID,
	})
	switch {
	case errors.Is(err, pgx.ErrNoRows):
	case err != nil:
		return headerEnvironment{}, false, oops.E(oops.CodeUnexpected, err, "failed to load toolset environment").LogError(ctx, s.logger, attr.SlogProjectID(toolset.ProjectID.String()))
	case linked.ProjectID == toolset.ProjectID:
		if env, ok := matches(linked.ID, linked.Slug); ok {
			return env, true, nil
		}
	}

	if cfg.environmentID.Valid {
		row, err := environmentsrepo.New(s.db).GetEnvironmentByID(ctx, environmentsrepo.GetEnvironmentByIDParams{
			ID:        cfg.environmentID.UUID,
			ProjectID: toolset.ProjectID,
		})
		switch {
		case errors.Is(err, pgx.ErrNoRows):
		case err != nil:
			return headerEnvironment{}, false, oops.E(oops.CodeUnexpected, err, "failed to load environment").LogError(ctx, s.logger, attr.SlogProjectID(toolset.ProjectID.String()))
		default:
			if env, ok := matches(row.ID, row.Slug); ok {
				return env, true, nil
			}
		}
	}

	if assistant, ok := contextvalues.GetAssistantPrincipal(ctx); ok && cfg.mcpServerID != nil {
		row, err := assistantrepo.New(s.db).GetAssistantMcpServerEnvironment(ctx, assistantrepo.GetAssistantMcpServerEnvironmentParams{
			AssistantID: assistant.AssistantID,
			McpServerID: *cfg.mcpServerID,
			ProjectID:   toolset.ProjectID,
		})
		switch {
		case errors.Is(err, pgx.ErrNoRows):
		case err != nil:
			return headerEnvironment{}, false, oops.E(oops.CodeUnexpected, err, "failed to load assistant server environment").LogError(ctx, s.logger, attr.SlogProjectID(toolset.ProjectID.String()))
		default:
			if env, ok := matches(row.ID, row.Slug); ok {
				return env, true, nil
			}
		}
	}

	return headerEnvironment{slug: "", id: uuid.Nil}, false, nil
}

// environmentRef returns the reference credential loads use for the request's
// environment: the admitted ID when one is known, otherwise the slug.
func (p *mcpInputs) environmentRef() toolconfig.SlugOrID {
	if p.environmentID != uuid.Nil {
		return toolconfig.ID(p.environmentID)
	}
	return toolconfig.Slug(p.environment)
}

// liveEnvironmentLoader loads an environment by ID only while it is a live
// environment in the project, as the slug lookup already requires. An ID that
// names a deleted environment reports toolconfig.ErrNotFound.
type liveEnvironmentLoader struct {
	toolconfig.EnvironmentLoader
	db environmentsrepo.DBTX
}

func (l liveEnvironmentLoader) Load(ctx context.Context, projectID uuid.UUID, ref toolconfig.SlugOrID) (map[string]string, error) {
	if ref.ID != uuid.Nil {
		_, err := environmentsrepo.New(l.db).GetEnvironmentByID(ctx, environmentsrepo.GetEnvironmentByIDParams{
			ID:        ref.ID,
			ProjectID: projectID,
		})
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			return nil, toolconfig.ErrNotFound
		case err != nil:
			return nil, fmt.Errorf("get environment by id: %w", err)
		}
	}
	envMap, err := l.EnvironmentLoader.Load(ctx, projectID, ref)
	if err != nil {
		return nil, fmt.Errorf("load environment: %w", err)
	}
	return envMap, nil
}
