package usersessions

import (
	"context"
	"errors"
	"log/slog"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	orggen "github.com/speakeasy-api/gram/server/gen/organization_user_session_issuers"
	"github.com/speakeasy-api/gram/server/gen/types"
	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/o11y"
	"github.com/speakeasy-api/gram/server/internal/oops"
	orgrepo "github.com/speakeasy-api/gram/server/internal/organizations/repo"
	"github.com/speakeasy-api/gram/server/internal/orggateway"
	"github.com/speakeasy-api/gram/server/internal/urn"
	"github.com/speakeasy-api/gram/server/internal/usersessions/authserver"
	"github.com/speakeasy-api/gram/server/internal/usersessions/repo"
)

// GetAuthorizationServerModeImpact previews switching an issuer between
// per-endpoint and shared authorization servers.
func (s *Service) GetAuthorizationServerModeImpact(ctx context.Context, payload *orggen.GetAuthorizationServerModeImpactPayload) (*orggen.UserSessionIssuerAuthorizationServerModeImpact, error) {
	authCtx, err := s.requireOrganizationIssuerScope(ctx, authz.OrgRef.Read)
	if err != nil {
		return nil, err
	}
	logger := s.logger.With(attr.SlogOrganizationID(authCtx.ActiveOrganizationID))

	id, mode, err := parseAuthorizationServerModePayload(ctx, logger, payload.ID, payload.AuthorizationServerMode)
	if err != nil {
		return nil, err
	}

	q := repo.New(s.db)
	row, err := q.GetOrganizationManagedUserSessionIssuerWithProjectByID(ctx, repo.GetOrganizationManagedUserSessionIssuerWithProjectByIDParams{
		ID:             id,
		OrganizationID: authCtx.ActiveOrganizationID,
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, oops.E(oops.CodeNotFound, err, "MCP sign-in not found").LogWarn(ctx, logger)
		}
		return nil, oops.E(oops.CodeUnexpected, err, "get organization MCP sign-in").LogError(ctx, logger)
	}
	issuer := row.UserSessionIssuer
	servers, err := q.CountOrganizationManagedUserSessionIssuerMCPServers(ctx, repo.CountOrganizationManagedUserSessionIssuerMCPServersParams{
		UserSessionIssuerID: id,
		OrganizationID:      authCtx.ActiveOrganizationID,
	})
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "count MCP sign-in MCP servers").LogError(ctx, logger)
	}

	switched := withAuthorizationServerMode(issuer, mode)
	changes := switched.AuthorizationServerMode != issuer.AuthorizationServerMode

	var unavailable *string
	switch {
	case !changes:
	case mode == authserver.ModeShared:
		if _, err := s.sharedHosts.SharedAuthorizationServer(switched); err != nil {
			unavailable = conv.PtrEmpty("shared_unavailable")
		}
	}

	// Only leaving shared mode retires sessions: per-endpoint authorization
	// servers serve whatever the mode, so their sessions keep refreshing.
	var reauthorization int
	if changes && authserver.IssuerInSharedMode(issuer) {
		count, err := q.CountUserSessionIssuerSharedAuthorizationServerRefreshableSessions(ctx, id)
		if err != nil {
			return nil, oops.E(oops.CodeUnexpected, err, "count MCP sign-in shared sessions").LogError(ctx, logger)
		}
		reauthorization = int(count)
	}

	organization, err := orgrepo.New(s.db).GetOrganizationMetadata(ctx, authCtx.ActiveOrganizationID)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "load organization").LogError(ctx, logger)
	}
	gatewayIssuerID, _, err := orggateway.Availability(ctx, s.db, organization)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "resolve organization gateway issuer").LogError(ctx, logger)
	}

	return &orggen.UserSessionIssuerAuthorizationServerModeImpact{
		Issuer:                          s.organizationIssuerView(ctx, issuer, row.ProjectName),
		AuthorizationServerBefore:       s.signInLocation(ctx, issuer),
		AuthorizationServerAfter:        s.signInLocation(ctx, switched),
		Changes:                         changes,
		UnavailableReason:               unavailable,
		McpServerCount:                  int(servers),
		ReauthorizationSessionCount:     reauthorization,
		EnterpriseManagedAuthConfigured: issuer.TrustedRemoteSessionIssuerID.Valid,
		ServesOrganizationGateway:       gatewayIssuerID == id,
	}, nil
}

// SetAuthorizationServerMode switches an issuer between per-endpoint and
// shared authorization servers.
func (s *Service) SetAuthorizationServerMode(ctx context.Context, payload *orggen.SetAuthorizationServerModePayload) (*types.UserSessionIssuer, error) {
	authCtx, err := s.requireOrganizationIssuerScope(ctx, authz.OrgRef.Admin)
	if err != nil {
		return nil, err
	}
	logger := s.logger.With(attr.SlogOrganizationID(authCtx.ActiveOrganizationID))

	id, mode, err := parseAuthorizationServerModePayload(ctx, logger, payload.ID, payload.AuthorizationServerMode)
	if err != nil {
		return nil, err
	}

	dbtx, err := s.db.Begin(ctx)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "begin transaction").LogError(ctx, logger)
	}
	defer o11y.NoLogDefer(func() error { return dbtx.Rollback(ctx) })
	q := repo.New(dbtx)

	existing, err := q.GetOrganizationManagedUserSessionIssuerByIDForUpdate(ctx, repo.GetOrganizationManagedUserSessionIssuerByIDForUpdateParams{
		ID:             id,
		OrganizationID: authCtx.ActiveOrganizationID,
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, oops.E(oops.CodeNotFound, err, "MCP sign-in not found").LogWarn(ctx, logger)
		}
		return nil, oops.E(oops.CodeUnexpected, err, "lock MCP sign-in").LogError(ctx, logger)
	}
	switched := withAuthorizationServerMode(existing, mode)
	if switched.AuthorizationServerMode == existing.AuthorizationServerMode {
		return s.organizationIssuerResponse(ctx, q, existing.ID, authCtx.ActiveOrganizationID)
	}
	// Its MCP servers would quietly keep their per-endpoint authorization
	// servers, so the switch would change nothing a client sees.
	if mode == authserver.ModeShared {
		if _, err := s.sharedHosts.SharedAuthorizationServer(switched); err != nil {
			return nil, oops.E(oops.CodeBadRequest, err, "shared authorization server is unavailable").LogWarn(ctx, logger)
		}
	}

	updated, err := q.SetOrganizationManagedUserSessionIssuerAuthorizationServerMode(ctx, repo.SetOrganizationManagedUserSessionIssuerAuthorizationServerModeParams{
		AuthorizationServerMode: switched.AuthorizationServerMode,
		ID:                      id,
		OrganizationID:          authCtx.ActiveOrganizationID,
	})
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "switch MCP sign-in mode").LogError(ctx, logger)
	}

	if err := s.audit.LogUserSessionIssuerUpdate(ctx, dbtx, audit.LogUserSessionIssuerUpdateEvent{
		OrganizationID:                  authCtx.ActiveOrganizationID,
		ProjectID:                       projectIDValue(updated.ProjectID),
		Actor:                           urn.NewPrincipal(urn.PrincipalTypeUser, authCtx.UserID),
		ActorDisplayName:                authCtx.Email,
		ActorSlug:                       nil,
		UserSessionIssuerURN:            urn.NewUserSessionIssuer(updated.ID),
		Slug:                            updated.Slug,
		UserSessionIssuerSnapshotBefore: UserSessionIssuerView(existing),
		UserSessionIssuerSnapshotAfter:  UserSessionIssuerView(updated),
	}); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "log MCP sign-in mode switch").LogError(ctx, logger)
	}

	view, err := s.organizationIssuerResponse(ctx, q, updated.ID, authCtx.ActiveOrganizationID)
	if err != nil {
		return nil, err
	}
	if err := dbtx.Commit(ctx); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "commit transaction").LogError(ctx, logger)
	}
	return view, nil
}

func parseAuthorizationServerModePayload(ctx context.Context, logger *slog.Logger, rawID, rawMode string) (uuid.UUID, authserver.Mode, error) {
	id, err := uuid.Parse(rawID)
	if err != nil {
		return uuid.Nil, "", oops.E(oops.CodeBadRequest, err, "invalid issuer id").LogWarn(ctx, logger)
	}
	mode := authserver.Mode(rawMode)
	if mode != authserver.ModeEndpoint && mode != authserver.ModeShared {
		return uuid.Nil, "", oops.E(oops.CodeBadRequest, nil, "invalid authorization_server_mode").LogWarn(ctx, logger)
	}
	return id, mode, nil
}

// withAuthorizationServerMode is issuer as switching it to mode leaves it.
func withAuthorizationServerMode(issuer repo.UserSessionIssuer, mode authserver.Mode) repo.UserSessionIssuer {
	switched := issuer
	switched.AuthorizationServerMode = string(mode)
	return switched
}
