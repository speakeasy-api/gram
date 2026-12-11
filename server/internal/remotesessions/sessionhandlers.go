package remotesessions

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	gen "github.com/speakeasy-api/gram/server/gen/remote_sessions"
	"github.com/speakeasy-api/gram/server/gen/types"
	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/constants"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/mv"
	"github.com/speakeasy-api/gram/server/internal/o11y"
	"github.com/speakeasy-api/gram/server/internal/oops"
	orgrepo "github.com/speakeasy-api/gram/server/internal/organizations/repo"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/repo"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/upstreamtokens"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

func (s *Service) ListRemoteSessions(ctx context.Context, payload *gen.ListRemoteSessionsPayload) (*gen.ListRemoteSessionsResult, error) {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil || authCtx.ProjectID == nil {
		return nil, oops.C(oops.CodeUnauthorized)
	}

	var op *bindingOperation
	eligibleOnly := payload.PrincipalID != nil || payload.UserSessionIssuerID != nil
	if eligibleOnly {
		if payload.PrincipalID == nil || payload.UserSessionIssuerID == nil {
			return nil, oops.E(oops.CodeBadRequest, nil, "principal_id and user_session_issuer_id must be supplied together")
		}
		var err error
		op, err = s.beginBindingOperation(ctx, *payload.PrincipalID, *payload.UserSessionIssuerID, false)
		if err != nil {
			return nil, err
		}
		defer func() { _ = op.tx.Rollback(ctx) }()
	} else if err := s.authz.Require(ctx, authz.Project(authz.ProjectIDOf(*authCtx.ProjectID)).Read()); err != nil {
		return nil, err
	}

	logger := s.logger.With(attr.SlogProjectID(authCtx.ProjectID.String()))

	subjectFilter := conv.PtrToPGText(payload.SubjectUrn)
	clientFilter, err := conv.PtrToNullUUID(payload.RemoteSessionClientID)
	if err != nil {
		return nil, oops.E(oops.CodeBadRequest, err, "invalid remote_session_client_id").LogError(ctx, logger)
	}

	limit := pageLimit(payload.Limit)
	cursor, err := parseCursor(payload.Cursor)
	if err != nil {
		return nil, oops.E(oops.CodeBadRequest, err, "invalid cursor").LogError(ctx, logger)
	}

	if hidden, err := s.isHiddenDemoSubject(ctx, authCtx.UserID, payload.SubjectUrn); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "resolve demo remote session subject").LogError(ctx, logger)
	} else if hidden {
		return &gen.ListRemoteSessionsResult{Items: []*types.RemoteSession{}, NextCursor: nil}, nil
	}

	var rows []repo.ListRemoteSessionsByProjectIDRow
	if eligibleOnly {
		candidates, err := op.queries.ListPrincipalRemoteSessionCandidates(ctx, repo.ListPrincipalRemoteSessionCandidatesParams{
			ProjectID: op.projectID, OrganizationID: op.organizationID, UserSessionIssuerID: op.issuerID, SubjectUrn: op.subject,
			Cursor: cursor, ClientFilter: clientFilter, LimitValue: pgtype.Int4{Int32: limit, Valid: true},
		})
		if err != nil {
			return nil, oops.E(oops.CodeUnexpected, err, "list eligible Authorization Server sessions").LogError(ctx, logger)
		}
		for _, row := range candidates {
			if subjectFilter.Valid && row.RemoteSession.SubjectUrn.String() != subjectFilter.String {
				continue
			}
			rows = append(rows, repo.ListRemoteSessionsByProjectIDRow(row))
		}
	} else {
		rows, err = repo.New(s.db).ListRemoteSessionsByProjectID(ctx, repo.ListRemoteSessionsByProjectIDParams{
			ProjectID:             *authCtx.ProjectID,
			OrganizationID:        authCtx.ActiveOrganizationID,
			SubjectUrn:            subjectFilter,
			RemoteSessionClientID: clientFilter,
			Cursor:                cursor,
			LimitValue:            limit,
		})
	}
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "list Authorization Server sessions").LogError(ctx, logger)
	}

	items := make([]*types.RemoteSession, 0, len(rows))
	for _, row := range rows {
		items = append(items, mv.BuildRemoteSessionView(row.RemoteSession, conv.FromPGText[string](row.SubjectDisplayName), conv.FromPGText[string](row.SubjectEmail)))
	}
	if err := s.redactDemoRemoteSessions(ctx, authCtx.UserID, items); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "redact demo remote sessions").LogError(ctx, logger)
	}

	var nextCursor *string
	if len(rows) >= int(limit) {
		c := rows[len(rows)-1].RemoteSession.ID.String()
		nextCursor = &c
	}

	return &gen.ListRemoteSessionsResult{
		Items:      items,
		NextCursor: nextCursor,
	}, nil
}

func (s *Service) CountRemoteSessions(ctx context.Context, payload *gen.CountRemoteSessionsPayload) (*gen.CountRemoteSessionsResult, error) {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil || authCtx.ProjectID == nil {
		return nil, oops.C(oops.CodeUnauthorized)
	}

	if err := s.authz.Require(ctx, authz.Project(authz.ProjectIDOf(*authCtx.ProjectID)).Read()); err != nil {
		return nil, err
	}

	logger := s.logger.With(attr.SlogProjectID(authCtx.ProjectID.String()))

	clientID, err := uuid.Parse(payload.RemoteSessionClientID)
	if err != nil {
		return nil, oops.E(oops.CodeBadRequest, err, "invalid remote_session_client_id").LogError(ctx, logger)
	}

	subjects, err := repo.New(s.db).CountRemoteSessionSubjectsByClientID(ctx, repo.CountRemoteSessionSubjectsByClientIDParams{
		ProjectID:             *authCtx.ProjectID,
		OrganizationID:        authCtx.ActiveOrganizationID,
		RemoteSessionClientID: clientID,
	})
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "count Authorization Server sessions").LogError(ctx, logger)
	}

	return &gen.CountRemoteSessionsResult{Subjects: subjects}, nil
}

func (s *Service) RevokeRemoteSession(ctx context.Context, payload *gen.RevokeRemoteSessionPayload) error {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil || authCtx.ProjectID == nil {
		return oops.C(oops.CodeUnauthorized)
	}

	if err := s.authz.Require(ctx, authz.Project(authz.ProjectIDOf(*authCtx.ProjectID)).Write()); err != nil {
		return err
	}

	logger := s.logger.With(attr.SlogProjectID(authCtx.ProjectID.String()))

	sessionID, err := uuid.Parse(payload.ID)
	if err != nil {
		return oops.E(oops.CodeBadRequest, err, "invalid remote_session id").LogError(ctx, logger)
	}

	dbtx, err := s.db.Begin(ctx)
	if err != nil {
		return oops.E(oops.CodeUnexpected, err, "begin transaction").LogError(ctx, logger)
	}
	defer o11y.NoLogDefer(func() error { return dbtx.Rollback(ctx) })

	txRepo := repo.New(dbtx)

	target, err := txRepo.GetRemoteSessionByID(ctx, repo.GetRemoteSessionByIDParams{
		ID:             sessionID,
		ProjectID:      *authCtx.ProjectID,
		OrganizationID: authCtx.ActiveOrganizationID,
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		return oops.E(oops.CodeUnexpected, err, "read Authorization Server session").LogError(ctx, logger)
	}
	// Only the person's own interactive session is a disconnect; a key's UserID is its creator.
	endedReason := EndedReasonRevokedByAdmin
	if human, err := bindingHuman(ctx); err == nil && target.SubjectUrn.String() == urn.NewUserSubject(human.UserID).String() {
		endedReason = EndedReasonDisconnected
	}

	revoked, err := txRepo.RevokeRemoteSession(ctx, repo.RevokeRemoteSessionParams{
		EndedReason:    endedReason.stored(),
		ID:             sessionID,
		ProjectID:      *authCtx.ProjectID,
		OrganizationID: authCtx.ActiveOrganizationID,
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		return oops.E(oops.CodeUnexpected, err, "revoke Authorization Server session").LogError(ctx, logger)
	}

	if err := s.auditLogger.LogRemoteSessionDelete(ctx, dbtx, audit.LogRemoteSessionDeleteEvent{
		OrganizationID:   authCtx.ActiveOrganizationID,
		ProjectID:        *authCtx.ProjectID,
		Actor:            urn.NewPrincipal(urn.PrincipalTypeUser, authCtx.UserID),
		ActorDisplayName: authCtx.Email,
		ActorSlug:        nil,
		RemoteSessionURN: urn.NewRemoteSession(revoked.ID),
		SubjectURN:       revoked.SubjectUrn,
	}); err != nil {
		return oops.E(oops.CodeUnexpected, err, "log Authorization Server session revoke").LogError(ctx, logger)
	}

	if err := dbtx.Commit(ctx); err != nil {
		return oops.E(oops.CodeUnexpected, err, "commit transaction").LogError(ctx, logger)
	}

	// Tell the upstream to drop the credentials the row was holding. Strictly
	// after the commit and strictly best-effort: the local revoke the caller
	// asked for has already taken effect, and an issuer that is slow, down, or
	// simply advertises no revocation endpoint must not turn a successful
	// revoke into a failed request. See upstreamrevoke.go.
	s.revoker.RevokeDetached(ctx, RevokedCredentials{
		RemoteSessionClientID: revoked.RemoteSessionClientID,
		OrganizationID:        revoked.OrganizationID,
		AccessToken:           upstreamtokens.Stored(revoked.AccessTokenEncrypted, revoked.AccessTokenOrgEncrypted),
		RefreshToken:          upstreamtokens.Stored(revoked.RefreshTokenEncrypted, revoked.RefreshTokenOrgEncrypted),
	})

	return nil
}

// isHiddenDemoSubject reports whether subjectURN names a user, in the demo
// organization, who is neither the caller nor a demo member. A filter on such
// a subject returns the same empty page as an unknown subject.
func (s *Service) isHiddenDemoSubject(ctx context.Context, callerUserID string, subjectURN *string) (bool, error) {
	if !authz.IsDemoOrganization(ctx) || subjectURN == nil {
		return false, nil
	}
	userID, ok := strings.CutPrefix(*subjectURN, "user:")
	if !ok || userID == "" || userID == callerUserID {
		return false, nil
	}
	memberIDs, err := orgrepo.New(s.db).FilterOrganizationMemberUserIDs(ctx, orgrepo.FilterOrganizationMemberUserIDsParams{
		OrganizationID: constants.DemoOrganizationID,
		UserIds:        []string{userID},
	})
	if err != nil {
		return false, fmt.Errorf("filter demo org members: %w", err)
	}
	return len(memberIDs) == 0, nil
}

func (s *Service) redactDemoRemoteSessions(ctx context.Context, callerUserID string, items []*types.RemoteSession) error {
	if !authz.IsDemoOrganization(ctx) || len(items) == 0 {
		return nil
	}
	userIDs := make([]string, 0, len(items))
	for _, item := range items {
		if userID, ok := strings.CutPrefix(item.SubjectUrn, "user:"); ok && userID != "" {
			userIDs = append(userIDs, userID)
		}
	}
	if len(userIDs) == 0 {
		return nil
	}
	memberIDs, err := orgrepo.New(s.db).FilterOrganizationMemberUserIDs(ctx, orgrepo.FilterOrganizationMemberUserIDsParams{
		OrganizationID: constants.DemoOrganizationID,
		UserIds:        userIDs,
	})
	if err != nil {
		return fmt.Errorf("filter demo org members: %w", err)
	}
	demoMembers := make(map[string]bool, len(memberIDs))
	for _, id := range memberIDs {
		demoMembers[id] = true
	}
	for _, item := range items {
		if userID, ok := strings.CutPrefix(item.SubjectUrn, "user:"); ok && userID != "" && userID != callerUserID && !demoMembers[userID] {
			item.SubjectUrn = ""
			item.SubjectDisplayName = nil
			item.SubjectEmail = nil
			item.UpstreamEmail = nil
			item.UpstreamDisplayName = nil
		}
	}
	return nil
}
