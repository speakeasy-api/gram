package usersessions

import (
	"context"
	"errors"
	"fmt"
	"math"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/speakeasy-api/gram/server/gen/types"
	gen "github.com/speakeasy-api/gram/server/gen/user_session_issuers"
	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/constants"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/conv"
	mcpserversrepo "github.com/speakeasy-api/gram/server/internal/mcpservers/repo"
	"github.com/speakeasy-api/gram/server/internal/o11y"
	"github.com/speakeasy-api/gram/server/internal/oauthwire"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/sessionlimits"
	toolsetsrepo "github.com/speakeasy-api/gram/server/internal/toolsets/repo"
	"github.com/speakeasy-api/gram/server/internal/urn"
	"github.com/speakeasy-api/gram/server/internal/usersessions/authserver"
	"github.com/speakeasy-api/gram/server/internal/usersessions/cimd/admission"
	"github.com/speakeasy-api/gram/server/internal/usersessions/dcr"
	"github.com/speakeasy-api/gram/server/internal/usersessions/lifecycle"
	"github.com/speakeasy-api/gram/server/internal/usersessions/repo"
)

const maxSessionDurationHours = int64(math.MaxInt64) / int64(time.Hour)

func sessionDurationFromHours(hours int) (time.Duration, error) {
	if hours <= 0 {
		return 0, fmt.Errorf("session_duration_hours must be positive")
	}
	if int64(hours) > maxSessionDurationHours {
		return 0, fmt.Errorf("session_duration_hours must not exceed %d", maxSessionDurationHours)
	}

	return time.Duration(int64(hours) * int64(time.Hour)), nil
}

// legacyMaximumSessionDurationHours is the longest fixed session length, with
// no inactivity timeout, a caller without org:admin may give an issuer it
// creates: the 14-day default setup flows used before inactivity timeouts.
const legacyMaximumSessionDurationHours = 14 * 24

// createNeedsSessionLimitAdmin reports whether creating an issuer with these
// limits is an org:admin decision. Project members may create an issuer with
// the default limits (sessionlimits.DefaultIssuerInactivitySeconds and
// sessionlimits.DefaultIssuerMaximumHours) or tighter ones, or with a fixed
// length up to the legacy 14-day default and no inactivity timeout.
func createNeedsSessionLimitAdmin(sessionDurationHours int, inactivitySeconds *int) bool {
	if !sessionlimits.Set(inactivitySeconds) {
		return sessionDurationHours > legacyMaximumSessionDurationHours
	}
	return *inactivitySeconds > sessionlimits.DefaultIssuerInactivitySeconds ||
		sessionDurationHours > sessionlimits.DefaultIssuerMaximumHours
}

// requireSessionLimitAdmin gates a change to how long an issuer's sessions
// last, which reaches every user signing in through it.
func (s *Service) requireSessionLimitAdmin(ctx context.Context, authCtx *contextvalues.AuthContext) error {
	return s.authz.RequireOrgAdminMutation(ctx, authCtx.ActiveOrganizationID)
}

// Creates an issuer. authn_challenge_mode is "chain" (the issuer
// re-uses a trusted identity provider without prompting) or "interactive" (the
// issuer collects user consent before issuing a session).
func (s *Service) CreateUserSessionIssuer(ctx context.Context, payload *gen.CreateUserSessionIssuerPayload) (*types.UserSessionIssuer, error) {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil || authCtx.ProjectID == nil {
		return nil, oops.C(oops.CodeUnauthorized)
	}

	if err := s.authz.Require(ctx, authz.Project(authz.ProjectIDOf(*authCtx.ProjectID)).Write()); err != nil {
		return nil, err
	}
	if err := authz.RefuseImpersonatedSession(ctx, "sign-in issuer changes"); err != nil {
		return nil, err
	}

	logger := s.logger.With(attr.SlogProjectID(authCtx.ProjectID.String()))

	if payload.Slug == "" {
		return nil, oops.E(oops.CodeBadRequest, nil, "slug is required").LogError(ctx, logger)
	}
	dur, err := sessionDurationFromHours(payload.SessionDurationHours)
	if err != nil {
		return nil, oops.E(oops.CodeBadRequest, err, "invalid session_duration_hours: %v", err).LogError(ctx, logger)
	}
	if err := sessionlimits.Validate("session_inactivity_timeout_seconds", payload.SessionInactivityTimeoutSeconds); err != nil {
		return nil, oops.E(oops.CodeBadRequest, err, "invalid session_inactivity_timeout_seconds: %v", err).LogWarn(ctx, logger)
	}
	// A project member may create an issuer with the default session limits
	// or tighter ones; anything looser is an org:admin decision.
	if createNeedsSessionLimitAdmin(payload.SessionDurationHours, payload.SessionInactivityTimeoutSeconds) {
		if err := s.requireSessionLimitAdmin(ctx, authCtx); err != nil {
			return nil, err
		}
	}

	allowedRedirectHosts, err := oauthwire.NormalizeRedirectHosts(payload.AllowedRedirectHosts)
	if err != nil {
		return nil, oops.E(oops.CodeBadRequest, err, "invalid allowed_redirect_hosts: %v", err).LogError(ctx, logger)
	}

	mode := authserver.ModeEndpoint
	if payload.AuthorizationServerMode != "" {
		mode = authserver.Mode(payload.AuthorizationServerMode)
	}
	if mode != authserver.ModeEndpoint && mode != authserver.ModeShared {
		return nil, oops.E(oops.CodeBadRequest, nil, "invalid authorization_server_mode")
	}

	dbtx, err := s.db.Begin(ctx)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "begin transaction").LogError(ctx, logger)
	}
	defer o11y.NoLogDefer(func() error { return dbtx.Rollback(ctx) })

	row, err := repo.New(dbtx).CreateUserSessionIssuer(ctx, repo.CreateUserSessionIssuerParams{
		AuthorizationServerMode:         conv.ToPGText(string(mode)),
		UseAuthenticationHost:           pgtype.Bool{Bool: mode == authserver.ModeShared && s.sharedHosts.AuthenticationHostAvailable(), Valid: true},
		ProjectID:                       *authCtx.ProjectID,
		OrganizationID:                  conv.ToPGText(authCtx.ActiveOrganizationID),
		Slug:                            payload.Slug,
		AuthnChallengeMode:              payload.AuthnChallengeMode,
		SessionDuration:                 pgtype.Interval{Microseconds: dur.Microseconds(), Days: 0, Months: 0, Valid: true},
		SessionInactivityTimeoutSeconds: sessionlimits.CreateParam(payload.SessionInactivityTimeoutSeconds),
		AllowedRedirectHosts:            allowedRedirectHosts,
	})
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "create MCP sign-in").LogError(ctx, logger)
	}

	if mode == authserver.ModeShared {
		if _, err := s.sharedHosts.SharedAuthorizationServer(row); err != nil {
			return nil, oops.E(oops.CodeBadRequest, err, "shared authorization server is unavailable").LogError(ctx, logger)
		}
	}

	if err := s.audit.LogUserSessionIssuerCreate(ctx, dbtx, audit.LogUserSessionIssuerCreateEvent{
		OrganizationID:                 authCtx.ActiveOrganizationID,
		ProjectID:                      *authCtx.ProjectID,
		Actor:                          urn.NewPrincipal(urn.PrincipalTypeUser, authCtx.UserID),
		ActorDisplayName:               authCtx.Email,
		ActorSlug:                      nil,
		UserSessionIssuerURN:           urn.NewUserSessionIssuer(row.ID),
		Slug:                           row.Slug,
		UserSessionIssuerSnapshotAfter: UserSessionIssuerView(row),
	}); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "log MCP sign-in creation").LogError(ctx, logger)
	}

	if err := dbtx.Commit(ctx); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "commit transaction").LogError(ctx, logger)
	}

	return s.issuerView(ctx, row), nil
}

// Patches an issuer; nil fields are no-ops.
func (s *Service) UpdateUserSessionIssuer(ctx context.Context, payload *gen.UpdateUserSessionIssuerPayload) (*types.UserSessionIssuer, error) {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil || authCtx.ProjectID == nil {
		return nil, oops.C(oops.CodeUnauthorized)
	}

	if err := s.authz.Require(ctx, authz.Project(authz.ProjectIDOf(*authCtx.ProjectID)).Write()); err != nil {
		return nil, err
	}
	if err := authz.RefuseImpersonatedSession(ctx, "sign-in issuer changes"); err != nil {
		return nil, err
	}

	id, err := uuid.Parse(payload.ID)
	if err != nil {
		return nil, oops.E(oops.CodeBadRequest, err, "invalid issuer id").LogError(ctx, s.logger)
	}

	logger := s.logger.With(attr.SlogProjectID(authCtx.ProjectID.String()))

	allowedRedirectHosts, err := oauthwire.NormalizeRedirectHosts(payload.AllowedRedirectHosts)
	if err != nil {
		return nil, oops.E(oops.CodeBadRequest, err, "invalid allowed_redirect_hosts: %v", err).LogError(ctx, logger)
	}
	var durPtr *time.Duration
	if payload.SessionDurationHours != nil {
		parsed, parseErr := sessionDurationFromHours(*payload.SessionDurationHours)
		if parseErr != nil {
			return nil, oops.E(oops.CodeBadRequest, parseErr, "invalid session_duration_hours: %v", parseErr).LogError(ctx, logger)
		}
		durPtr = &parsed
	}
	if err := sessionlimits.Validate("session_inactivity_timeout_seconds", payload.SessionInactivityTimeoutSeconds); err != nil {
		return nil, oops.E(oops.CodeBadRequest, err, "invalid session_inactivity_timeout_seconds: %v", err).LogWarn(ctx, logger)
	}
	// Validated in app code: the column carries no CHECK constraint by
	// convention, and the Goa Enum only guards the generated client. A
	// direct API caller can still send anything.
	if payload.ClientIDMetadataAdmissionMode != nil && !admission.IsValidMode(*payload.ClientIDMetadataAdmissionMode) {
		return nil, oops.E(oops.CodeBadRequest, nil, "client_id_metadata_admission_mode must be one of %v", admission.Modes()).LogError(ctx, s.logger)
	}
	if payload.DynamicClientRegistrationAdmissionMode != nil && !dcr.IsValidMode(*payload.DynamicClientRegistrationAdmissionMode) {
		return nil, oops.E(oops.CodeBadRequest, nil, "dynamic_client_registration_admission_mode must be one of %v", dcr.Modes()).LogWarn(ctx, s.logger)
	}

	dbtx, err := s.db.Begin(ctx)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "begin transaction").LogError(ctx, logger)
	}
	defer o11y.NoLogDefer(func() error { return dbtx.Rollback(ctx) })

	txRepo := repo.New(dbtx)
	if err := lifecycle.LockUserIssuer(ctx, dbtx, authCtx.ActiveOrganizationID, *authCtx.ProjectID, id); err != nil {
		return nil, fmt.Errorf("lock project inbound session issuer: %w", err)
	}

	existing, err := txRepo.GetProjectUserSessionIssuerByID(ctx, repo.GetProjectUserSessionIssuerByIDParams{
		ID:        id,
		ProjectID: *authCtx.ProjectID,
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, oops.E(oops.CodeNotFound, err, "MCP sign-in not found").LogError(ctx, logger)
		}
		return nil, oops.E(oops.CodeUnexpected, err, "get MCP sign-in").LogError(ctx, logger)
	}

	// Other fields keep project:write; a change to how long sessions last
	// needs org:admin. Resending the stored value is not a change, so a
	// form that submits every field still works for project members.
	if sessionLimitsChange(existing, durPtr, payload.SessionInactivityTimeoutSeconds) {
		if err := s.requireSessionLimitAdmin(ctx, authCtx); err != nil {
			return nil, err
		}
	}

	beforeView := UserSessionIssuerView(existing)

	updated, err := txRepo.UpdateUserSessionIssuer(ctx, repo.UpdateUserSessionIssuerParams{
		Slug:                            conv.PtrToPGText(payload.Slug),
		AuthnChallengeMode:              conv.PtrToPGText(payload.AuthnChallengeMode),
		SessionDuration:                 conv.PtrToPGInterval(durPtr),
		SessionInactivityTimeoutSeconds: sessionlimits.UpdateParam(payload.SessionInactivityTimeoutSeconds),
		AllowedRedirectHosts:            allowedRedirectHosts,
		// Omitted leaves the stored value untouched, NULL included; the
		// query COALESCEs on it.
		ClientIDMetadataAdmissionMode:          conv.PtrToPGText(payload.ClientIDMetadataAdmissionMode),
		DynamicClientRegistrationAdmissionMode: conv.PtrToPGText(payload.DynamicClientRegistrationAdmissionMode),
		ID:                                     id,
		ProjectID:                              *authCtx.ProjectID,
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, oops.E(oops.CodeNotFound, err, "MCP sign-in not found").LogError(ctx, logger)
		}
		return nil, oops.E(oops.CodeUnexpected, err, "update MCP sign-in").LogError(ctx, logger)
	}

	afterView := UserSessionIssuerView(updated)

	if err := s.audit.LogUserSessionIssuerUpdate(ctx, dbtx, audit.LogUserSessionIssuerUpdateEvent{
		OrganizationID:                  authCtx.ActiveOrganizationID,
		ProjectID:                       *authCtx.ProjectID,
		Actor:                           urn.NewPrincipal(urn.PrincipalTypeUser, authCtx.UserID),
		ActorDisplayName:                authCtx.Email,
		ActorSlug:                       nil,
		UserSessionIssuerURN:            urn.NewUserSessionIssuer(updated.ID),
		Slug:                            updated.Slug,
		UserSessionIssuerSnapshotBefore: beforeView,
		UserSessionIssuerSnapshotAfter:  afterView,
	}); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "log MCP sign-in update").LogError(ctx, logger)
	}

	if err := dbtx.Commit(ctx); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "commit transaction").LogError(ctx, logger)
	}

	return s.issuerView(ctx, updated), nil
}

// sessionLimitsChange reports whether an update changes the issuer's session
// length or inactivity timeout.
func sessionLimitsChange(existing repo.UserSessionIssuer, duration *time.Duration, inactivitySeconds *int) bool {
	if duration != nil {
		stored, ok := conv.PGIntervalToDuration(existing.SessionDuration)
		if !ok || stored != *duration {
			return true
		}
	}
	return sessionlimits.Changes(existing.SessionInactivityTimeoutSeconds, inactivitySeconds)
}

// Lists issuers; keyset paginated by id (descending).
func (s *Service) ListUserSessionIssuers(ctx context.Context, payload *gen.ListUserSessionIssuersPayload) (*gen.ListUserSessionIssuersResult, error) {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil || authCtx.ProjectID == nil {
		return nil, oops.C(oops.CodeUnauthorized)
	}

	mcpResourceID := *authCtx.ProjectID
	if payload.McpResourceID != nil {
		requestedResourceID, err := uuid.Parse(*payload.McpResourceID)
		if err != nil {
			return nil, oops.E(oops.CodeBadRequest, err, "invalid mcp_resource_id").LogError(ctx, s.logger)
		}

		if requestedResourceID != *authCtx.ProjectID {
			_, toolsetErr := toolsetsrepo.New(s.db).GetToolsetByIDAndProject(ctx, toolsetsrepo.GetToolsetByIDAndProjectParams{
				ID:        requestedResourceID,
				ProjectID: *authCtx.ProjectID,
			})
			if toolsetErr != nil && !errors.Is(toolsetErr, pgx.ErrNoRows) {
				return nil, oops.E(oops.CodeUnexpected, toolsetErr, "validate MCP resource project").LogError(ctx, s.logger)
			}

			if errors.Is(toolsetErr, pgx.ErrNoRows) {
				_, serverErr := mcpserversrepo.New(s.db).GetMCPServerByIDAndProjectID(ctx, mcpserversrepo.GetMCPServerByIDAndProjectIDParams{
					ID:        requestedResourceID,
					ProjectID: *authCtx.ProjectID,
				})
				if errors.Is(serverErr, pgx.ErrNoRows) {
					return nil, oops.C(oops.CodeForbidden)
				}
				if serverErr != nil {
					return nil, oops.E(oops.CodeUnexpected, serverErr, "validate MCP resource project").LogError(ctx, s.logger)
				}
			}
		}

		mcpResourceID = requestedResourceID
	}

	if err := s.authz.Require(ctx, authz.Either(
		authz.Project(authz.ProjectIDOf(*authCtx.ProjectID)).Read(),
		authz.MCPServer(authz.MCPServerIDOf(mcpResourceID), authz.ProjectIDOf(*authCtx.ProjectID)).Write(),
	)); err != nil {
		return nil, err
	}

	limit := pageLimit(payload.Limit)
	cursor, err := parseCursor(payload.Cursor)
	if err != nil {
		return nil, oops.E(oops.CodeBadRequest, err, "invalid cursor").LogError(ctx, s.logger)
	}

	rows, err := repo.New(s.db).ListUserSessionIssuersByProjectID(ctx, repo.ListUserSessionIssuersByProjectIDParams{
		ProjectID:      *authCtx.ProjectID,
		OrganizationID: authCtx.ActiveOrganizationID,
		Cursor:         cursor,
		LimitValue:     limit,
	})
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "list MCP sign-ins").LogError(ctx, s.logger)
	}

	items := make([]*types.UserSessionIssuer, len(rows))
	for i, row := range rows {
		items[i] = s.issuerView(ctx, row)
	}

	var nextCursor *string
	if len(rows) >= int(limit) {
		c := rows[len(rows)-1].ID.String()
		nextCursor = &c
	}

	return &gen.ListUserSessionIssuersResult{
		Items:      items,
		NextCursor: nextCursor,
	}, nil
}

// Fetches an issuer by id or slug. Exactly one must be supplied.
func (s *Service) GetUserSessionIssuer(ctx context.Context, payload *gen.GetUserSessionIssuerPayload) (*types.UserSessionIssuer, error) {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil || authCtx.ProjectID == nil {
		return nil, oops.C(oops.CodeUnauthorized)
	}

	if err := s.authz.Require(ctx, authz.Project(authz.ProjectIDOf(*authCtx.ProjectID)).Read()); err != nil {
		return nil, err
	}

	hasID := payload.ID != nil && *payload.ID != ""
	hasSlug := payload.Slug != nil && *payload.Slug != ""
	if hasID == hasSlug {
		return nil, oops.E(oops.CodeBadRequest, nil, "exactly one of id or slug must be provided").LogError(ctx, s.logger)
	}

	var row repo.UserSessionIssuer
	if hasID {
		id, err := uuid.Parse(*payload.ID)
		if err != nil {
			return nil, oops.E(oops.CodeBadRequest, err, "invalid issuer id").LogError(ctx, s.logger)
		}

		row, err = repo.New(s.db).GetUserSessionIssuerByID(ctx, repo.GetUserSessionIssuerByIDParams{
			ID:             id,
			ProjectID:      *authCtx.ProjectID,
			OrganizationID: authCtx.ActiveOrganizationID,
		})
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return nil, oops.E(oops.CodeNotFound, err, "MCP sign-in not found").LogError(ctx, s.logger)
			}
			return nil, oops.E(oops.CodeUnexpected, err, "get MCP sign-in").LogError(ctx, s.logger)
		}
	} else {
		var err error
		row, err = repo.New(s.db).GetUserSessionIssuerBySlug(ctx, repo.GetUserSessionIssuerBySlugParams{
			Slug:      *payload.Slug,
			ProjectID: *authCtx.ProjectID,
		})
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return nil, oops.E(oops.CodeNotFound, err, "MCP sign-in not found").LogError(ctx, s.logger)
			}
			return nil, oops.E(oops.CodeUnexpected, err, "get MCP sign-in").LogError(ctx, s.logger)
		}
	}

	return s.issuerView(ctx, row), nil
}

// DeleteUserSessionIssuer retires the issuer, its sessions and consents, and
// its explicit attachment and orphaned grant targets.
func (s *Service) DeleteUserSessionIssuer(ctx context.Context, payload *gen.DeleteUserSessionIssuerPayload) error {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil || authCtx.ProjectID == nil {
		return oops.C(oops.CodeUnauthorized)
	}

	if err := s.authz.Require(ctx, authz.Project(authz.ProjectIDOf(*authCtx.ProjectID)).Write()); err != nil {
		return err
	}

	id, err := uuid.Parse(payload.ID)
	if err != nil {
		return oops.E(oops.CodeBadRequest, err, "invalid issuer id").LogError(ctx, s.logger)
	}

	logger := s.logger.With(attr.SlogProjectID(authCtx.ProjectID.String()))

	dbtx, err := s.db.Begin(ctx)
	if err != nil {
		return oops.E(oops.CodeUnexpected, err, "begin transaction").LogError(ctx, logger)
	}
	defer o11y.NoLogDefer(func() error { return dbtx.Rollback(ctx) })

	txRepo := repo.New(dbtx)
	if err := guardScopedUserIssuerEMABindings(ctx, dbtx, authCtx.ActiveOrganizationID, *authCtx.ProjectID, id); err != nil {
		return err
	}
	if err := txRepo.LockUserSessionIssuerForOwnerBinding(ctx, id); err != nil {
		return oops.E(oops.CodeUnexpected, err, "lock MCP sign-in for owner binding").LogError(ctx, logger)
	}

	// Lock the issuer row before the ownership check. A concurrent meta MCP
	// attach holds this same row lock while writing its reference, so once the
	// lock is acquired the statements below run on a snapshot that includes
	// any newly committed owner.
	if _, err := txRepo.LockUserSessionIssuer(ctx, repo.LockUserSessionIssuerParams{
		ID:        id,
		ProjectID: *authCtx.ProjectID,
	}); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return oops.E(oops.CodeNotFound, err, "MCP sign-in not found").LogError(ctx, logger)
		}
		return oops.E(oops.CodeUnexpected, err, "lock MCP sign-in").LogError(ctx, logger)
	}

	hasActiveOwner, err := txRepo.UserSessionIssuerHasActiveOwner(ctx, repo.UserSessionIssuerHasActiveOwnerParams{
		ProjectID:           *authCtx.ProjectID,
		UserSessionIssuerID: id,
	})
	if err != nil {
		return oops.E(oops.CodeUnexpected, err, "check MCP sign-in ownership").LogError(ctx, logger)
	}
	if hasActiveOwner {
		return oops.E(oops.CodeConflict, nil, "MCP sign-in is still in use by an active MCP server, toolset, or meta MCP server")
	}

	deleted, err := txRepo.DeleteUserSessionIssuer(ctx, repo.DeleteUserSessionIssuerParams{
		ID:        id,
		ProjectID: *authCtx.ProjectID,
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			hasActiveOwner, ownerErr := txRepo.UserSessionIssuerHasActiveOwner(ctx, repo.UserSessionIssuerHasActiveOwnerParams{
				ProjectID:           *authCtx.ProjectID,
				UserSessionIssuerID: id,
			})
			if ownerErr != nil {
				return oops.E(oops.CodeUnexpected, ownerErr, "recheck MCP sign-in ownership").LogError(ctx, logger)
			}
			if hasActiveOwner {
				return oops.E(oops.CodeConflict, nil, "MCP sign-in is still in use by an active MCP server, toolset, or meta MCP server")
			}
			return oops.E(oops.CodeNotFound, err, "MCP sign-in not found").LogError(ctx, logger)
		}
		return oops.E(oops.CodeUnexpected, err, "delete MCP sign-in").LogError(ctx, logger)
	}

	orphanCreds, err := s.revoker.RetireDeletedUserSessionIssuer(ctx, dbtx, deleted.ID, *authCtx.ProjectID, authCtx.ActiveOrganizationID)
	if err != nil {
		return oops.E(
			oops.CodeUnexpected,
			err,
			"failed to retire grants for deleted inbound session issuer %s",
			deleted.ID,
		).LogError(ctx, logger)
	}

	if _, err := txRepo.SoftDeleteUserSessionsByIssuerID(ctx, deleted.ID); err != nil {
		return oops.E(oops.CodeUnexpected, err, "delete child MCP sessions").LogError(ctx, logger)
	}

	if _, err := txRepo.SoftDeleteUserSessionConsentsByIssuerID(ctx, deleted.ID); err != nil {
		return oops.E(oops.CodeUnexpected, err, "delete child MCP session consents").LogError(ctx, logger)
	}

	if err := s.audit.LogUserSessionIssuerDelete(ctx, dbtx, audit.LogUserSessionIssuerDeleteEvent{
		OrganizationID:       authCtx.ActiveOrganizationID,
		ProjectID:            *authCtx.ProjectID,
		Actor:                urn.NewPrincipal(urn.PrincipalTypeUser, authCtx.UserID),
		ActorDisplayName:     authCtx.Email,
		ActorSlug:            nil,
		UserSessionIssuerURN: urn.NewUserSessionIssuer(deleted.ID),
		Slug:                 deleted.Slug,
	}); err != nil {
		return oops.E(oops.CodeUnexpected, err, "log MCP sign-in deletion").LogError(ctx, logger)
	}

	if err := dbtx.Commit(ctx); err != nil {
		return oops.E(oops.CodeUnexpected, err, "commit transaction").LogError(ctx, logger)
	}

	// Post-commit, best-effort: RFC 7009 for the orphaned grants.
	s.revoker.RevokeAllDetached(ctx, orphanCreds)

	return nil
}

// UserSessionIssuerView projects an issuer row onto the API view. Exported so
// the Platform MCP admission tools build the same audit snapshots this service
// writes, rather than a second, drifting projection of the same row.
//
// It holds only what the row stores. Where a shared authorization server is
// served depends on the deployment's hosts too, so issuerView adds it to
// responses and audit snapshots leave it out.
func UserSessionIssuerView(row repo.UserSessionIssuer) *types.UserSessionIssuer {
	dur, _ := conv.PGIntervalToDuration(row.SessionDuration)
	// The EFFECTIVE mode, never the raw column: an issuer that has never had
	// one set stores NULL and reports the resolved default. Clients of this
	// API — including the audit snapshots built from this view — should never
	// have to know the unset state exists.
	mode, _ := admission.ResolveMode(row.ClientIDMetadataAdmissionMode.String, row.ClientIDMetadataAdmissionMode.Valid)
	// Likewise the effective DCR mode. An unrecognized stored value reports
	// enabled because that is what registration does with it; the
	// registration handler logs it.
	dcrMode, _ := dcr.ResolveMode(row.DynamicClientRegistrationAdmissionMode.String, row.DynamicClientRegistrationAdmissionMode.Valid)
	// Likewise the effective authorization server mode: the column is not
	// constrained, and any value but 'shared' serves per-endpoint
	// authorization servers.
	authorizationServerMode := authserver.ModeEndpoint
	if authserver.IssuerInSharedMode(row) {
		authorizationServerMode = authserver.ModeShared
	}
	allowedRedirectHosts := row.AllowedRedirectHosts
	if allowedRedirectHosts == nil {
		allowedRedirectHosts = []string{}
	}
	projectID := ""
	if row.ProjectID.Valid {
		projectID = row.ProjectID.UUID.String()
	}

	return &types.UserSessionIssuer{
		ID:                                     row.ID.String(),
		ProjectID:                              projectID,
		OrganizationID:                         conv.FromPGTextOrEmpty[string](row.OrganizationID),
		Slug:                                   row.Slug,
		AuthnChallengeMode:                     row.AuthnChallengeMode,
		SessionDurationHours:                   int(dur / time.Hour),
		SessionInactivityTimeoutSeconds:        sessionlimits.View(row.SessionInactivityTimeoutSeconds),
		AllowedRedirectHosts:                   allowedRedirectHosts,
		RegisteredRedirectClients:              nil,
		ClientIDMetadataAdmissionMode:          string(mode),
		DynamicClientRegistrationAdmissionMode: string(dcrMode),
		TrustedRemoteSessionIssuerID:           conv.FromNullableUUID(row.TrustedRemoteSessionIssuerID),
		TrustedRemoteSessionClientID:           conv.FromNullableUUID(row.TrustedRemoteSessionClientID),
		AuthorizationServerMode:                string(authorizationServerMode),
		UseAuthenticationHost:                  row.UseAuthenticationHost,
		IssuerURLPinned:                        authserver.IssuerURLPinned(row),
		IssuerURL:                              nil,
		TokenEndpoint:                          nil,
		AuthorizationServerUnavailableReason:   nil,
		ProjectName:                            nil,
		AuthenticationHostAvailable:            nil,
		CreatedAt:                              row.CreatedAt.Time.Format(time.RFC3339),
		UpdatedAt:                              row.UpdatedAt.Time.Format(time.RFC3339),
	}
}

// authorizationServerUnavailableReason is why a shared issuer's authorization
// server is not served. Its values are the API's
// authorization_server_unavailable_reason enum.
type authorizationServerUnavailableReason string

const (
	// authorizationServerPinnedIssuerURLInvalid is a pinned issuer URL that is
	// not the issuer's own shared authorization server.
	authorizationServerPinnedIssuerURLInvalid authorizationServerUnavailableReason = "pinned_issuer_url_invalid"

	// authorizationServerHostNotServed is a shared authorization server on a
	// host the deployment does not serve.
	authorizationServerHostNotServed authorizationServerUnavailableReason = "host_not_served"
)

// issuerView is the response view of an issuer: UserSessionIssuerView plus
// where its shared authorization server is served, derived from the same hosts
// the MCP service serves it on.
func (s *Service) issuerView(ctx context.Context, row repo.UserSessionIssuer) *types.UserSessionIssuer {
	view := UserSessionIssuerView(row)
	view.AuthenticationHostAvailable = new(s.sharedHosts.AuthenticationHostAvailable())
	if !authserver.IssuerInSharedMode(row) {
		return view
	}

	server, err := s.sharedHosts.SharedAuthorizationServer(row)
	switch {
	case err == nil:
		view.IssuerURL = &server.IssuerURL
		view.TokenEndpoint = &server.TokenEndpoint
	case errors.Is(err, authserver.ErrPinnedIssuerURLInvalid):
		view.AuthorizationServerUnavailableReason = new(string(authorizationServerPinnedIssuerURLInvalid))
	case errors.Is(err, authserver.ErrHostNotServed):
		view.AuthorizationServerUnavailableReason = new(string(authorizationServerHostNotServed))
	default:
		// No reason the API can name: the issuer reads as shared with neither
		// its authorization server nor why it is unavailable.
		s.logger.WarnContext(ctx, "derive inbound session issuer shared authorization server", attr.SlogError(err))
	}
	return view
}

// pageLimit clamps the user-supplied limit into the documented range and
// returns it as an int32 ready for sqlc parameters. The clamp guarantees the
// value stays within int32 range.
func pageLimit(in *int) int32 {
	limit := constants.DefaultPageLimit
	if in != nil {
		limit = *in
	}
	if limit <= 0 {
		limit = constants.DefaultPageLimit
	}
	if limit > constants.MaxPageLimit {
		limit = constants.MaxPageLimit
	}
	return int32(limit)
}

// parseCursor decodes a list cursor. Cursors are the id of the last row
// on the previous page; an empty/nil cursor means "start of list".
func parseCursor(cursor *string) (uuid.NullUUID, error) {
	if cursor == nil || *cursor == "" {
		return uuid.NullUUID{UUID: uuid.Nil, Valid: false}, nil
	}
	id, err := uuid.Parse(*cursor)
	if err != nil {
		return uuid.NullUUID{UUID: uuid.Nil, Valid: false}, fmt.Errorf("parse cursor: %w", err)
	}
	return uuid.NullUUID{UUID: id, Valid: true}, nil
}
