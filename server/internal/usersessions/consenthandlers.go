package usersessions

import (
	"context"
	"errors"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/speakeasy-api/gram/server/gen/types"
	gen "github.com/speakeasy-api/gram/server/gen/user_session_consents"
	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/mv"
	"github.com/speakeasy-api/gram/server/internal/o11y"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/urn"
	"github.com/speakeasy-api/gram/server/internal/usersessions/repo"
)

// Lists consent records; keyset paginated by id (descending).
func (s *Service) ListUserSessionConsents(ctx context.Context, payload *gen.ListUserSessionConsentsPayload) (*gen.ListUserSessionConsentsResult, error) {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil || authCtx.ProjectID == nil {
		return nil, oops.C(oops.CodeUnauthorized)
	}

	if err := s.authz.Require(ctx, authz.Project(authz.ProjectIDOf(*authCtx.ProjectID)).Read()); err != nil {
		return nil, err
	}

	limit := pageLimit(payload.Limit)
	cursor, err := parseCursor(payload.Cursor)
	if err != nil {
		return nil, oops.E(oops.CodeBadRequest, err, "invalid cursor").LogError(ctx, s.logger)
	}

	clientFilter, err := conv.PtrToNullUUID(payload.UserSessionClientID)
	if err != nil {
		return nil, oops.E(oops.CodeBadRequest, err, "invalid user_session_client_id").LogError(ctx, s.logger)
	}
	issuerFilter, err := conv.PtrToNullUUID(payload.UserSessionIssuerID)
	if err != nil {
		return nil, oops.E(oops.CodeBadRequest, err, "invalid user_session_issuer_id").LogError(ctx, s.logger)
	}

	if hidden, err := s.isHiddenDemoSubject(ctx, authCtx.UserID, payload.SubjectUrn); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "resolve demo consent subject").LogError(ctx, s.logger)
	} else if hidden {
		return &gen.ListUserSessionConsentsResult{Items: []*types.UserSessionConsent{}, NextCursor: nil}, nil
	}

	rows, err := repo.New(s.db).ListUserSessionConsentsByProjectID(ctx, repo.ListUserSessionConsentsByProjectIDParams{
		ProjectID:           *authCtx.ProjectID,
		OrganizationID:      authCtx.ActiveOrganizationID,
		SubjectUrn:          conv.PtrToPGTextEmpty(payload.SubjectUrn),
		UserSessionClientID: clientFilter,
		UserSessionIssuerID: issuerFilter,
		Cursor:              cursor,
		LimitValue:          limit,
	})
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "list MCP session consents").LogError(ctx, s.logger)
	}

	items := make([]*types.UserSessionConsent, len(rows))
	for i, row := range rows {
		items[i] = mv.BuildUserSessionConsentView(repo.UserSessionConsent{
			ID:                  row.ID,
			ProjectID:           row.ProjectID,
			OrganizationID:      row.OrganizationID,
			SubjectUrn:          row.SubjectUrn,
			UserSessionClientID: row.UserSessionClientID,
			RemoteSetHash:       row.RemoteSetHash,
			ConsentedAt:         row.ConsentedAt,
			CreatedAt:           row.CreatedAt,
			UpdatedAt:           row.UpdatedAt,
			DeletedAt:           row.DeletedAt,
			Deleted:             row.Deleted,
		})
	}

	if authz.IsDemoOrganization(ctx) {
		userIDs := make([]string, 0, len(items))
		for _, item := range items {
			if userID, ok := strings.CutPrefix(item.SubjectUrn, "user:"); ok && userID != "" {
				userIDs = append(userIDs, userID)
			}
		}
		demoMembers, err := s.demoMemberIDs(ctx, userIDs)
		if err != nil {
			return nil, oops.E(oops.CodeUnexpected, err, "redact demo user session consents").LogError(ctx, s.logger)
		}
		for _, item := range items {
			if userID, ok := strings.CutPrefix(item.SubjectUrn, "user:"); ok && userID != "" && userID != authCtx.UserID && !demoMembers[userID] {
				item.SubjectUrn = ""
			}
		}
	}

	var nextCursor *string
	if len(rows) >= int(limit) {
		c := rows[len(rows)-1].ID.String()
		nextCursor = &c
	}

	return &gen.ListUserSessionConsentsResult{
		Items:      items,
		NextCursor: nextCursor,
	}, nil
}

// Withdraws all remembered approvals for the selected consent’s subject and
// client under its issuer. Existing sessions and authorization codes survive.
func (s *Service) RevokeUserSessionConsent(ctx context.Context, payload *gen.RevokeUserSessionConsentPayload) error {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil || authCtx.ProjectID == nil {
		return oops.C(oops.CodeUnauthorized)
	}

	id, err := uuid.Parse(payload.ID)
	if err != nil {
		return oops.E(oops.CodeBadRequest, err, "invalid consent id").LogError(ctx, s.logger)
	}

	if err := s.authz.Require(ctx, authz.Project(authz.ProjectIDOf(*authCtx.ProjectID)).Write()); err != nil {
		return err
	}

	logger := s.logger.With(attr.SlogProjectID(authCtx.ProjectID.String()))

	dbtx, err := s.db.Begin(ctx)
	if err != nil {
		return oops.E(oops.CodeUnexpected, err, "begin transaction").LogError(ctx, logger)
	}
	defer o11y.NoLogDefer(func() error { return dbtx.Rollback(ctx) })

	txRepo := repo.New(dbtx)

	selected, err := txRepo.GetUserSessionConsentByID(ctx, repo.GetUserSessionConsentByIDParams{
		ID: id, ProjectID: *authCtx.ProjectID, OrganizationID: authCtx.ActiveOrganizationID,
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return oops.E(oops.CodeNotFound, err, "MCP session consent not found").LogWarn(ctx, logger)
		}
		return oops.E(oops.CodeUnexpected, err, "load consent for withdrawal").LogError(ctx, logger)
	}
	if _, err := txRepo.LockUserSessionConsentClient(ctx, repo.LockUserSessionConsentClientParams{
		UserSessionClientID: selected.UserSessionClientID, ProjectID: *authCtx.ProjectID, OrganizationID: authCtx.ActiveOrganizationID,
	}); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return oops.E(oops.CodeNotFound, err, "MCP session consent not found").LogWarn(ctx, logger)
		}
		return oops.E(oops.CodeUnexpected, err, "lock consent for withdrawal").LogError(ctx, logger)
	}
	// Re-read after waiting: a concurrent withdrawal must remain not-found.
	if _, err := txRepo.GetUserSessionConsentByID(ctx, repo.GetUserSessionConsentByIDParams{
		ID: id, ProjectID: *authCtx.ProjectID, OrganizationID: authCtx.ActiveOrganizationID,
	}); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return oops.E(oops.CodeNotFound, err, "MCP session consent not found").LogWarn(ctx, logger)
		}
		return oops.E(oops.CodeUnexpected, err, "recheck consent for withdrawal").LogError(ctx, logger)
	}
	revoked, err := txRepo.RevokeUserSessionConsentGroup(ctx, repo.RevokeUserSessionConsentGroupParams{
		ProjectID: *authCtx.ProjectID, OrganizationID: authCtx.ActiveOrganizationID,
		UserSessionClientID: selected.UserSessionClientID, SubjectUrn: selected.SubjectUrn,
	})
	if err != nil {
		return oops.E(oops.CodeUnexpected, err, "withdraw client consents").LogError(ctx, logger)
	}
	for _, consent := range revoked {
		if err := s.audit.LogUserSessionConsentRevoke(ctx, dbtx, audit.LogUserSessionConsentRevokeEvent{
			OrganizationID:        authCtx.ActiveOrganizationID,
			ProjectID:             *authCtx.ProjectID,
			Actor:                 urn.NewPrincipal(urn.PrincipalTypeUser, authCtx.UserID),
			ActorDisplayName:      authCtx.Email,
			ActorSlug:             nil,
			UserSessionConsentURN: urn.NewUserSessionConsent(consent.ID),
			Principal:             selected.SubjectUrn,
		}); err != nil {
			return oops.E(oops.CodeUnexpected, err, "log MCP session consent revocation").LogError(ctx, logger)
		}
	}

	if err := dbtx.Commit(ctx); err != nil {
		return oops.E(oops.CodeUnexpected, err, "commit transaction").LogError(ctx, logger)
	}

	return nil
}
