package admin

// Consolidation Station: a temporary, one-time staff tool for moving one
// organization's MCP sign-ins onto a single organization-level one. Every
// method runs the organizationUserSessionIssuers code for an organization the
// staff member names. Delete this file, usersessionissuers_hosts.go, their
// tests, the design file, and the registration lines in impl.go and
// cmd/gram/admin.go to remove it.

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	gen "github.com/speakeasy-api/gram/server/gen/admin"
	orggen "github.com/speakeasy-api/gram/server/gen/organization_user_session_issuers"
	"github.com/speakeasy-api/gram/server/gen/types"
	"github.com/speakeasy-api/gram/server/internal/admin/repo"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/sessionlimits"
	"github.com/speakeasy-api/gram/server/internal/usersessions"
	"github.com/speakeasy-api/gram/server/internal/usersessions/authserver"
)

// organizationIssuerAuthnChallengeMode is how a new organization MCP sign-in
// presents multi-remote challenges: interactive, as Platform MCP setup and the
// dashboard's attach flow create them.
const organizationIssuerAuthnChallengeMode = "interactive"

// consolidationTargetSlug names the organization MCP sign-in every other one
// is consolidated into.
const consolidationTargetSlug = "default"

// SetOrganizationIssuerService supplies the MCP sign-in operations
// Consolidation Station runs. unavailable, when set, is why it cannot run in
// this deployment, and every method refuses with it.
func (s *Service) SetOrganizationIssuerService(service *usersessions.Service, hosts authserver.Hosts, unavailable error) {
	s.organizationIssuers = service
	s.organizationIssuerHosts = hosts
	s.organizationIssuersUnavailable = unavailable
}

// organizationIssuerCaller resolves the staff member and checks the named
// organization exists, so a mistyped id is a 404 rather than a foreign key
// failure.
func (s *Service) organizationIssuerCaller(ctx context.Context, organizationID string) (usersessions.OrganizationIssuerCaller, error) {
	var none usersessions.OrganizationIssuerCaller
	if s.organizationIssuersUnavailable != nil {
		return none, oops.E(oops.CodeUnavailable, s.organizationIssuersUnavailable, "%v", s.organizationIssuersUnavailable)
	}
	if s.organizationIssuers == nil {
		return none, oops.C(oops.CodeUnavailable)
	}

	actor, displayName, _ := adminActor(ctx)
	if _, err := repo.New(s.db).AdminGetOrganization(ctx, repo.AdminGetOrganizationParams{ID: organizationID, AllowSlug: false}); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return none, oops.E(oops.CodeNotFound, err, "organization not found").LogWarn(ctx, s.logger)
		}
		return none, oops.E(oops.CodeUnexpected, err, "get organization").LogError(ctx, s.logger)
	}
	return usersessions.OrganizationIssuerCaller{
		OrganizationID: organizationID,
		UserID:         actor.ID,
		DisplayName:    displayName,
	}, nil
}

func (s *Service) ListOrganizationUserSessionIssuers(ctx context.Context, payload *gen.ListOrganizationUserSessionIssuersPayload) (*gen.ListAdminOrganizationUserSessionIssuersResult, error) {
	caller, err := s.organizationIssuerCaller(ctx, payload.OrganizationID)
	if err != nil {
		return nil, err
	}

	page, err := s.organizationIssuers.ListOrganizationIssuers(ctx, caller.OrganizationID, &orggen.ListIssuersPayload{
		Cursor:       payload.Cursor,
		Limit:        payload.Limit,
		Tier:         nil,
		SessionToken: nil,
	})
	if err != nil {
		return nil, fmt.Errorf("admin ListOrganizationUserSessionIssuers: %w", err)
	}

	ids := make([]uuid.UUID, 0, len(page.Items))
	for _, issuer := range page.Items {
		id, err := uuid.Parse(issuer.ID)
		if err != nil {
			return nil, oops.E(oops.CodeUnexpected, err, "parse MCP sign-in id").LogError(ctx, s.logger)
		}
		ids = append(ids, id)
	}
	summaries, err := s.organizationIssuers.IssuerConsolidationSummaries(ctx, caller.OrganizationID, ids)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "summarize MCP sign-ins").LogError(ctx, s.logger)
	}

	items := make([]*gen.AdminOrganizationUserSessionIssuer, len(page.Items))
	for i, issuer := range page.Items {
		summary := summaries[ids[i]]
		items[i] = &gen.AdminOrganizationUserSessionIssuer{
			Issuer:                    issuer,
			McpServerCount:            summary.MCPServerCount,
			HostedMcpServerCount:      summary.HostedMCPServerCount,
			CreatedByPlatformMcpSetup: summary.CreatedByPlatformMCPSetup,
		}
	}
	return &gen.ListAdminOrganizationUserSessionIssuersResult{Items: items, NextCursor: page.NextCursor}, nil
}

func (s *Service) CreateOrganizationUserSessionIssuer(ctx context.Context, payload *gen.CreateOrganizationUserSessionIssuerPayload) (*types.UserSessionIssuer, error) {
	caller, err := s.organizationIssuerCaller(ctx, payload.OrganizationID)
	if err != nil {
		return nil, err
	}

	issuer, err := s.organizationIssuers.CreateFirstOrganizationIssuer(ctx, caller, &orggen.CreateIssuerPayload{
		SessionToken:                    nil,
		Slug:                            payload.Slug,
		AuthnChallengeMode:              organizationIssuerAuthnChallengeMode,
		SessionDurationHours:            sessionlimits.DefaultIssuerMaximumHours,
		SessionInactivityTimeoutSeconds: new(sessionlimits.DefaultIssuerInactivitySeconds),
		AllowedRedirectHosts:            nil,
		TrustedRemoteSessionIssuerID:    nil,
		TrustedRemoteSessionClientID:    nil,
	})
	if errors.Is(err, usersessions.ErrOrganizationIssuerExists) {
		return nil, oops.E(oops.CodeConflict, err, "this organization already has an organization MCP sign-in; use Rename to default instead").LogWarn(ctx, s.logger)
	}
	if err != nil {
		return nil, fmt.Errorf("admin CreateOrganizationUserSessionIssuer: %w", err)
	}
	return issuer, nil
}

func (s *Service) RenameOrganizationUserSessionIssuer(ctx context.Context, payload *gen.RenameOrganizationUserSessionIssuerPayload) (*types.UserSessionIssuer, error) {
	caller, err := s.organizationIssuerCaller(ctx, payload.OrganizationID)
	if err != nil {
		return nil, err
	}

	issuer, err := s.organizationIssuers.RenameOrganizationIssuer(ctx, caller, payload.ID, payload.Slug)
	if err != nil {
		return nil, fmt.Errorf("admin RenameOrganizationUserSessionIssuer: %w", err)
	}
	return issuer, nil
}

// requireDefaultTarget refuses a consolidation whose target is not the
// organization's one live organization MCP sign-in named "default", so a
// rename after the preview cannot redirect it.
func (s *Service) requireDefaultTarget(ctx context.Context, organizationID, targetID string) error {
	target, err := uuid.Parse(targetID)
	if err != nil {
		return oops.E(oops.CodeBadRequest, err, "invalid target_id").LogWarn(ctx, s.logger)
	}
	var defaults []uuid.UUID
	var cursor *string
	for {
		page, err := s.organizationIssuers.ListOrganizationIssuers(ctx, organizationID, &orggen.ListIssuersPayload{
			Cursor:       cursor,
			Limit:        nil,
			Tier:         new("organization"),
			SessionToken: nil,
		})
		if err != nil {
			return fmt.Errorf("list organization MCP sign-ins: %w", err)
		}
		for _, issuer := range page.Items {
			if issuer.Slug != consolidationTargetSlug {
				continue
			}
			id, err := uuid.Parse(issuer.ID)
			if err != nil {
				return oops.E(oops.CodeUnexpected, err, "parse MCP sign-in id").LogError(ctx, s.logger)
			}
			defaults = append(defaults, id)
		}
		if page.NextCursor == nil {
			break
		}
		cursor = page.NextCursor
	}
	if len(defaults) != 1 || defaults[0] != target {
		return oops.E(oops.CodeConflict, nil, "the target must be the organization's one organization MCP sign-in named %q; reload and try again", consolidationTargetSlug).LogWarn(ctx, s.logger)
	}
	return nil
}

func (s *Service) GetOrganizationUserSessionIssuerMigratePreflight(ctx context.Context, payload *gen.GetOrganizationUserSessionIssuerMigratePreflightPayload) (*types.OrganizationUserSessionIssuerMigratePreflight, error) {
	caller, err := s.organizationIssuerCaller(ctx, payload.OrganizationID)
	if err != nil {
		return nil, err
	}
	if err := s.requireDefaultTarget(ctx, caller.OrganizationID, payload.TargetID); err != nil {
		return nil, err
	}

	preflight, err := s.organizationIssuers.PreviewOrganizationIssuerMigration(ctx, caller, &orggen.GetIssuerMigratePreflightPayload{
		SourceID:     payload.SourceID,
		TargetID:     payload.TargetID,
		SessionToken: nil,
	})
	if err != nil {
		return nil, fmt.Errorf("admin GetOrganizationUserSessionIssuerMigratePreflight: %w", err)
	}
	return preflight, nil
}

func (s *Service) MigrateOrganizationUserSessionIssuer(ctx context.Context, payload *gen.MigrateOrganizationUserSessionIssuerPayload) (*types.MigrateOrganizationUserSessionIssuerResult, error) {
	caller, err := s.organizationIssuerCaller(ctx, payload.OrganizationID)
	if err != nil {
		return nil, err
	}
	if err := s.requireDefaultTarget(ctx, caller.OrganizationID, payload.TargetID); err != nil {
		return nil, err
	}

	result, err := s.organizationIssuers.MigrateOrganizationIssuer(ctx, caller, &orggen.MigrateIssuerPayload{
		SourceID:                     payload.SourceID,
		TargetID:                     payload.TargetID,
		ConfirmedWarningsFingerprint: payload.ConfirmedWarningsFingerprint,
		SessionToken:                 nil,
	})
	if err != nil {
		return nil, fmt.Errorf("admin MigrateOrganizationUserSessionIssuer: %w", err)
	}
	return result, nil
}
