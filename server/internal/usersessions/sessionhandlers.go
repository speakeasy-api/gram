package usersessions

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/speakeasy-api/gram/server/gen/types"
	gen "github.com/speakeasy-api/gram/server/gen/user_sessions"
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
	"github.com/speakeasy-api/gram/server/internal/urn"
	"github.com/speakeasy-api/gram/server/internal/usersessions/repo"
)

// loadUpstreamsForSessions resolves the outbound leg for a page of sessions in
// one query, keyed by the (subject_urn, user_session_issuer_id) pair both
// tables carry. One round trip for the page rather than one per row: a page of
// 50 sessions would otherwise be 51 queries.
//
// Distinct pairs are collected first because a subject commonly holds several
// sessions against the same issuer — one per MCP client — and every one of them
// shares the same outbound tokens.
// A gateway ID always limits reach to that gateway. Without an ID,
// gatewayInventory distinguishes the organization/project gateway from the
// general session list, which can also see direct and stored gateway offers.
func (s *Service) loadUpstreamsForSessions(ctx context.Context, projectIDs []uuid.UUID, organizationID string, gatewayID uuid.NullUUID, gatewayInventory bool, rows []repo.ListUserSessionsByProjectIDRow) (map[mv.UpstreamKey][]*types.UserSessionUpstream, error) {
	if len(rows) == 0 {
		return map[mv.UpstreamKey][]*types.UserSessionUpstream{}, nil
	}

	seen := make(map[mv.UpstreamKey]struct{}, len(rows))
	subjectURNs := make([]string, 0, len(rows))
	issuerIDs := make([]uuid.UUID, 0, len(rows))
	for _, row := range rows {
		key := mv.UpstreamKey{
			SubjectURN:          row.SubjectUrn.String(),
			UserSessionIssuerID: row.UserSessionIssuerID,
		}
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		subjectURNs = append(subjectURNs, key.SubjectURN)
		issuerIDs = append(issuerIDs, key.UserSessionIssuerID)
	}

	upstreamRows, err := repo.New(s.db).ListRemoteSessionUpstreamsForSubjects(ctx, repo.ListRemoteSessionUpstreamsForSubjectsParams{
		SubjectUrns:      subjectURNs,
		IssuerIds:        issuerIDs,
		GatewayID:        gatewayID,
		GatewayInventory: gatewayInventory,
		// Scopes on the user_session_issuer's tenancy, with org-level clients
		// additionally pinned to the caller's organization so a stray
		// cross-tenant binding row can never surface a foreign credential.
		ProjectIds:     projectIDs,
		OrganizationID: organizationID,
	})
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "list Authorization Server sessions").LogError(ctx, s.logger)
	}

	return mv.BuildUserSessionUpstreamIndex(upstreamRows), nil
}

// loadWorkloadLabelsForSessions resolves the workloads behind a page of
// sessions in one query. Workloads are keyed on (workload issuer, subject)
// parsed through the session subject, never on the subject alone.
func (s *Service) loadWorkloadLabelsForSessions(ctx context.Context, projectIDs []uuid.UUID, organizationID string, rows []repo.ListUserSessionsByProjectIDRow) (map[mv.WorkloadKey]*types.UserSessionWorkload, error) {
	seen := make(map[mv.WorkloadKey]struct{})
	issuerIDs := make([]uuid.UUID, 0)
	subjects := make([]string, 0)
	for _, row := range rows {
		key, ok := mv.WorkloadKeyForSession(row.SubjectUrn)
		if !ok {
			continue
		}
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		issuerIDs = append(issuerIDs, key.WorkloadIssuerID)
		subjects = append(subjects, key.ExternalSubject)
	}
	if len(issuerIDs) == 0 {
		return map[mv.WorkloadKey]*types.UserSessionWorkload{}, nil
	}

	queries := repo.New(s.db)
	labelRows, err := queries.ListWorkloadSessionLabels(ctx, repo.ListWorkloadSessionLabelsParams{
		WorkloadIssuerIds: issuerIDs,
		Subjects:          subjects,
		OrganizationID:    organizationID,
		ProjectIds:        projectIDs,
	})
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "list workload session labels").LogError(ctx, s.logger)
	}

	admissionRows, err := queries.ListWorkloadSessionAdmissions(ctx, repo.ListWorkloadSessionAdmissionsParams{
		WorkloadIssuerIds: issuerIDs,
		Subjects:          subjects,
		OrganizationID:    organizationID,
		ProjectIds:        projectIDs,
	})
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "list workload session admissions").LogError(ctx, s.logger)
	}

	return mv.BuildUserSessionWorkloadIndex(labelRows, admissionRows), nil
}

// Lists issued sessions; keyset paginated by id (descending).
// refresh_token_hash is excluded from the projection.
func (s *Service) ListUserSessions(ctx context.Context, payload *gen.ListUserSessionsPayload) (*gen.ListUserSessionsResult, error) {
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

	issuerFilter, err := conv.PtrToNullUUID(payload.UserSessionIssuerID)
	if err != nil {
		return nil, oops.E(oops.CodeBadRequest, err, "invalid user_session_issuer_id").LogError(ctx, s.logger)
	}

	clientFilter, err := conv.PtrToNullUUID(payload.ClientID)
	if err != nil {
		return nil, oops.E(oops.CodeBadRequest, err, "invalid client_id").LogError(ctx, s.logger)
	}

	if hidden, err := s.isHiddenDemoSubject(ctx, authCtx.UserID, payload.SubjectUrn); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "resolve demo session subject").LogError(ctx, s.logger)
	} else if hidden {
		return &gen.ListUserSessionsResult{Items: []*types.UserSession{}, NextCursor: nil}, nil
	}

	rows, err := repo.New(s.db).ListUserSessionsByProjectID(ctx, repo.ListUserSessionsByProjectIDParams{
		ProjectID:           *authCtx.ProjectID,
		OrganizationID:      authCtx.ActiveOrganizationID,
		Status:              conv.PtrToPGTextEmpty(payload.Status),
		SubjectUrn:          conv.PtrToPGTextEmpty(payload.SubjectUrn),
		UserSessionIssuerID: issuerFilter,
		ClientID:            clientFilter,
		ID:                  uuid.NullUUID{UUID: uuid.Nil, Valid: false},
		Cursor:              cursor,
		LimitValue:          limit,
	})
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "list MCP sessions").LogError(ctx, s.logger)
	}

	upstreams, err := s.loadUpstreamsForSessions(ctx, []uuid.UUID{*authCtx.ProjectID}, authCtx.ActiveOrganizationID, uuid.NullUUID{UUID: uuid.Nil, Valid: false}, false, rows)
	if err != nil {
		return nil, err
	}

	workloads, err := s.loadWorkloadLabelsForSessions(ctx, []uuid.UUID{*authCtx.ProjectID}, authCtx.ActiveOrganizationID, rows)
	if err != nil {
		return nil, err
	}

	items := mv.BuildUserSessionListView(rows, upstreams, workloads)
	if err := s.redactDemoUserSessions(ctx, authCtx.UserID, items); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "redact demo user sessions").LogError(ctx, s.logger)
	}

	var nextCursor *string
	if len(rows) >= int(limit) {
		c := rows[len(rows)-1].ID.String()
		nextCursor = &c
	}

	return &gen.ListUserSessionsResult{
		Items:      items,
		NextCursor: nextCursor,
	}, nil
}

// ListFacets returns available facet values for the user session feed filters.
func (s *Service) ListFacets(ctx context.Context, _ *gen.ListFacetsPayload) (*gen.ListUserSessionFacetsResult, error) {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil || authCtx.ProjectID == nil {
		return nil, oops.C(oops.CodeUnauthorized)
	}
	if err := s.authz.Require(ctx, authz.Project(authz.ProjectIDOf(*authCtx.ProjectID)).Read()); err != nil {
		return nil, err
	}

	q := repo.New(s.db)
	clients, err := q.ListUserSessionClientFacets(ctx, repo.ListUserSessionClientFacetsParams{
		ProjectID:      *authCtx.ProjectID,
		OrganizationID: authCtx.ActiveOrganizationID,
	})
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "list client facets").LogError(ctx, s.logger)
	}
	users, err := q.ListUserSessionUserFacets(ctx, repo.ListUserSessionUserFacetsParams{
		ProjectID:      *authCtx.ProjectID,
		OrganizationID: authCtx.ActiveOrganizationID,
	})
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "list user facets").LogError(ctx, s.logger)
	}
	servers, err := q.ListUserSessionServerFacets(ctx, repo.ListUserSessionServerFacetsParams{
		ProjectID:      *authCtx.ProjectID,
		OrganizationID: authCtx.ActiveOrganizationID,
	})
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "list server facets").LogError(ctx, s.logger)
	}

	clientOpts := make([]*gen.UserSessionFacetOption, len(clients))
	for i, r := range clients {
		clientOpts[i] = &gen.UserSessionFacetOption{Value: r.Value, DisplayName: r.DisplayName, Count: r.Count}
	}
	userOpts := make([]*gen.UserSessionFacetOption, 0, len(users))
	if authz.IsDemoOrganization(ctx) {
		userIDs := make([]string, 0, len(users))
		for _, r := range users {
			if userID, ok := strings.CutPrefix(r.Value, "user:"); ok && userID != "" {
				userIDs = append(userIDs, userID)
			}
		}
		demoMembers, err := s.demoMemberIDs(ctx, userIDs)
		if err != nil {
			return nil, oops.E(oops.CodeUnexpected, err, "resolve demo user session facets").LogError(ctx, s.logger)
		}
		for _, r := range users {
			if userID, ok := strings.CutPrefix(r.Value, "user:"); ok && userID != "" && userID != authCtx.UserID && !demoMembers[userID] {
				continue
			}
			userOpts = append(userOpts, &gen.UserSessionFacetOption{Value: r.Value, DisplayName: r.DisplayName, Count: r.Count})
		}
	} else {
		for _, r := range users {
			userOpts = append(userOpts, &gen.UserSessionFacetOption{Value: r.Value, DisplayName: r.DisplayName, Count: r.Count})
		}
	}
	serverOpts := make([]*gen.UserSessionFacetOption, len(servers))
	for i, r := range servers {
		serverOpts[i] = &gen.UserSessionFacetOption{Value: r.Value, DisplayName: r.DisplayName, Count: r.Count}
	}

	return &gen.ListUserSessionFacetsResult{
		Clients: clientOpts,
		Users:   userOpts,
		Servers: serverOpts,
	}, nil
}

// Soft-deletes the session and pushes its jti into the revocation cache
// so the access token stops validating before its TTL expires.
func (s *Service) RevokeUserSession(ctx context.Context, payload *gen.RevokeUserSessionPayload) error {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil || authCtx.ProjectID == nil {
		return oops.C(oops.CodeUnauthorized)
	}

	id, err := uuid.Parse(payload.ID)
	if err != nil {
		return oops.E(oops.CodeBadRequest, err, "invalid session id").LogError(ctx, s.logger)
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

	revoked, err := txRepo.RevokeUserSession(ctx, repo.RevokeUserSessionParams{
		ID:             id,
		ProjectID:      *authCtx.ProjectID,
		OrganizationID: authCtx.ActiveOrganizationID,
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return oops.E(oops.CodeNotFound, err, "MCP session not found").LogError(ctx, logger)
		}
		return oops.E(oops.CodeUnexpected, err, "revoke MCP session").LogError(ctx, logger)
	}

	if err := s.audit.LogUserSessionRevoke(ctx, dbtx, audit.LogUserSessionRevokeEvent{
		OrganizationID:   authCtx.ActiveOrganizationID,
		ProjectID:        *authCtx.ProjectID,
		Actor:            urn.NewPrincipal(urn.PrincipalTypeUser, authCtx.UserID),
		ActorDisplayName: authCtx.Email,
		ActorSlug:        nil,
		UserSessionURN:   urn.NewUserSession(revoked.ID),
		Principal:        revoked.SubjectUrn,
		Jti:              revoked.Jti,
	}); err != nil {
		return oops.E(oops.CodeUnexpected, err, "log MCP session revocation").LogError(ctx, logger)
	}

	// Tombstone the subject's outbound grants in the same transaction; the
	// RFC 7009 pushes wait until it commits.
	revokedUpstream, err := s.revoker.SoftDeleteSubjectSessions(ctx, dbtx, revoked.SubjectUrn, revoked.UserSessionIssuerID, revoked.ProjectID.UUID, authCtx.ActiveOrganizationID, revoked.ID)
	if err != nil {
		return oops.E(oops.CodeUnexpected, err, "revoke Authorization Server sessions").LogError(ctx, logger)
	}

	if err := dbtx.Commit(ctx); err != nil {
		return oops.E(oops.CodeUnexpected, err, "commit transaction").LogError(ctx, logger)
	}

	// Push the jti into the revocation cache after the DB commit so a cached
	// jti always corresponds to a soft-deleted row. Cache-write failure is
	// surfaced as Unexpected — the row is gone but the access token would keep
	// validating until expiry, which is the case the cache exists to prevent.
	pushErr := s.chatSessions.RevokeToken(ctx, revoked.Jti)

	// Strictly after the jti push, and attempted even when it failed. The
	// upstream call is a synchronous round trip to a third party, so running it
	// first would hold Speakeasy's own access token valid for the length of someone
	// else's timeout — trading a prompt local revocation for a best-effort
	// remote one. The two are independent controls, so a cache outage must not
	// also cost the outbound revocation.
	s.revoker.RevokeAllDetached(ctx, revokedUpstream)

	if pushErr != nil {
		return oops.E(oops.CodeUnexpected, pushErr, "push jti into revocation cache").LogError(ctx, logger)
	}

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
	members, err := s.demoMemberIDs(ctx, []string{userID})
	if err != nil {
		return false, err
	}
	return !members[userID], nil
}

func (s *Service) demoMemberIDs(ctx context.Context, userIDs []string) (map[string]bool, error) {
	if len(userIDs) == 0 {
		return nil, nil
	}
	memberIDs, err := orgrepo.New(s.db).FilterOrganizationMemberUserIDs(ctx, orgrepo.FilterOrganizationMemberUserIDsParams{
		OrganizationID: constants.DemoOrganizationID,
		UserIds:        userIDs,
	})
	if err != nil {
		return nil, fmt.Errorf("filter demo org members: %w", err)
	}
	members := make(map[string]bool, len(memberIDs))
	for _, id := range memberIDs {
		members[id] = true
	}
	return members, nil
}

func (s *Service) redactDemoUserSessions(ctx context.Context, callerUserID string, items []*types.UserSession) error {
	if !authz.IsDemoOrganization(ctx) || len(items) == 0 {
		return nil
	}
	userIDs := make([]string, 0, len(items))
	for _, item := range items {
		if userID, ok := strings.CutPrefix(item.SubjectUrn, "user:"); ok && userID != "" {
			userIDs = append(userIDs, userID)
		}
	}
	demoMembers, err := s.demoMemberIDs(ctx, userIDs)
	if err != nil {
		return err
	}
	for _, item := range items {
		if userID, ok := strings.CutPrefix(item.SubjectUrn, "user:"); ok && userID != "" && userID != callerUserID && !demoMembers[userID] {
			item.SubjectUrn = ""
			item.SubjectDisplayName = nil
			item.SubjectPhotoURL = nil
		}
	}
	return nil
}
