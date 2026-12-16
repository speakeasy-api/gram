package remotesessions

import (
	"context"
	"errors"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/speakeasy-api/gram/server/internal/orgencryption"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/upstreamtokens"
	"github.com/speakeasy-api/gram/server/internal/sessionlist"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	orgsessionsgen "github.com/speakeasy-api/gram/server/gen/organization_remote_sessions"
	"github.com/speakeasy-api/gram/server/gen/types"
	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionattempts"
	"github.com/speakeasy-api/gram/server/internal/mv"
	"github.com/speakeasy-api/gram/server/internal/o11y"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/remotesessionmetrics"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/repo"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

// clientUpstreamResource derives the RFC 8707 resource for a client's
// sessions from the resources of its MCP servers. Exactly one distinct
// upstream binds the audience; zero or multiple return "" so the parameter is
// omitted (matching pre-resource behavior — an ambiguous multi-upstream client
// can't be bound to a single audience). An empty resource is skipped: a
// server that has none routes by its own issuer identity instead, so an
// identifier here would only risk making a mixed issuer read as ambiguous.
//
// The result is sent upstream, so it is the registered URL as stored:
// providers may match the indicator exactly against their RFC 9728 resource,
// where https://host and https://host/ differ. Trailing slashes are ignored
// only when deciding whether resources name the same upstream. Resources that
// differ only in trailing slashes resolve to the shortest spelling, so the result
// does not depend on row order.
func clientUpstreamResource(resources []string) string {
	resource := ""
	for _, candidate := range resources {
		if strings.TrimRight(candidate, "/") == "" {
			continue
		}
		switch {
		case resource == "":
			resource = candidate
		case !sameUpstream(resource, candidate):
			return ""
		case len(candidate) < len(resource):
			resource = candidate
		}
	}
	return resource
}

// claimableUpstream qualifies a client's grant for the upstream the user is
// connecting through. A client that derives a resource of its own keeps it
// (claimable false). A client whose derivation is ambiguous may claim upstream
// when it is attached to it — the caller must still check that no sibling
// bound to the same endpoint serves it: an endpoint's own server sits in every
// bound client's rows, so a looser rule would let a second client record the
// same resource and fail routing closed as a duplicate. A claimed upstream is
// returned verbatim, because it is sent upstream as the resource.
func claimableUpstream(own []string, upstream string) (resource string, claimable bool) {
	derived := clientUpstreamResource(own)
	if strings.TrimRight(upstream, "/") == "" || derived != "" || !resourcesServeUpstream(own, upstream) {
		return derived, false
	}
	return upstream, true
}

func resourcesServeUpstream(resources []string, upstream string) bool {
	for _, resource := range resources {
		if sameUpstream(resource, upstream) {
			return true
		}
	}
	return false
}

// sameUpstream reports whether two upstream URLs name the same destination,
// ignoring trailing slashes as credential routing does.
func sameUpstream(a, b string) bool {
	return strings.TrimRight(a, "/") == strings.TrimRight(b, "/")
}

// ListClientSessions lists the sessions minted against a client in the
// caller's organization.
func (s *Service) ListClientSessions(ctx context.Context, payload *orgsessionsgen.ListClientSessionsPayload) (*orgsessionsgen.ListOrganizationRemoteSessionsResult, error) {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil {
		return nil, oops.C(oops.CodeUnauthorized)
	}

	logger := s.logger.With(attr.SlogOrganizationID(authCtx.ActiveOrganizationID))

	clientID, err := uuid.Parse(payload.ClientID)
	if err != nil {
		return nil, oops.E(oops.CodeBadRequest, err, "invalid remote_session_client id").LogError(ctx, logger)
	}

	if err := s.authz.Require(ctx, authz.Org(authz.OrgIDFrom(authCtx.ActiveOrganizationID)).Read()); err != nil {
		return nil, err
	}

	limit := pageLimit(payload.Limit)
	sort := conv.PtrValOr(payload.Sort, "id")
	status := conv.PtrValOr(payload.Status, "all")
	search := strings.TrimSpace(conv.PtrValOr(payload.Search, ""))
	switch sort {
	case "id", "newest", "oldest", "last_used", "expiry":
	default:
		return nil, oops.E(oops.CodeBadRequest, nil, "invalid session ordering")
	}
	switch status {
	case "active", "expired", "all":
	default:
		return nil, oops.E(oops.CodeBadRequest, nil, "invalid session status")
	}
	after, err := sessionlist.Date(payload.CreatedAfter)
	if err != nil {
		return nil, oops.E(oops.CodeBadRequest, err, "invalid created_after")
	}
	before, err := sessionlist.Date(payload.CreatedBefore)
	if err != nil {
		return nil, oops.E(oops.CodeBadRequest, err, "invalid created_before")
	}
	if after.Valid && before.Valid && !after.Time.Before(before.Time) {
		return nil, oops.E(oops.CodeBadRequest, nil, "created_after must precede created_before")
	}
	fingerprint := sessionlist.Fingerprint(authCtx.ActiveOrganizationID, payload.ClientID, search, status, sort, conv.PtrValOr(payload.CreatedAfter, ""), conv.PtrValOr(payload.CreatedBefore, ""))
	cursorTime := pgtype.Timestamptz{Time: time.Time{}, InfinityModifier: 0, Valid: false}
	cursorID := uuid.NullUUID{UUID: uuid.Nil, Valid: false}
	cursor := uuid.NullUUID{UUID: uuid.Nil, Valid: false}
	if sort == "id" {
		cursor, err = parseCursor(payload.Cursor)
	} else {
		cursorTime, cursorID, err = sessionlist.Decode(payload.Cursor, fingerprint)
	}
	if err != nil {
		return nil, oops.E(oops.CodeBadRequest, err, "invalid cursor")
	}
	rows, err := repo.New(s.db).ListOrganizationRemoteSessionsByClientID(ctx, repo.ListOrganizationRemoteSessionsByClientIDParams{
		RemoteSessionClientID: clientID, OrganizationID: authCtx.ActiveOrganizationID,
		Cursor: cursor, CursorID: cursorID, CursorTime: cursorTime, LimitValue: limit + 1,
		Search: search, Status: status, Sort: sort, CreatedAfter: after, CreatedBefore: before,
	})
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "list organization Authorization Server sessions").LogError(ctx, logger)
	}
	var nextCursor *string
	if len(rows) > int(limit) {
		rows = rows[:limit]
		last := rows[len(rows)-1].RemoteSession
		if sort == "id" {
			nextCursor = new(last.ID.String())
		} else {
			at := last.CreatedAt.Time
			switch sort {
			case "last_used":
				at = time.Time{}
				if last.LastUsedAt.Valid {
					at = last.LastUsedAt.Time
				}
			case "expiry":
				at = time.Date(9999, 12, 31, 0, 0, 0, 0, time.UTC)
				grantExpiry := last.AccessExpiresAt
				if upstreamtokens.Has(upstreamtokens.Stored(last.RefreshTokenEncrypted, last.RefreshTokenOrgEncrypted)) {
					grantExpiry = last.RefreshExpiresAt
				}
				for _, deadline := range []pgtype.Timestamptz{last.AuthorizationExpiresAt, grantExpiry} {
					if deadline.Valid && deadline.Time.Before(at) {
						at = deadline.Time
					}
				}
			}
			nextCursor = new(sessionlist.Encode(at, last.ID, fingerprint))
		}
	}

	items := make([]*types.RemoteSession, 0, len(rows))
	for _, row := range rows {
		items = append(items, mv.BuildRemoteSessionView(row.RemoteSession, conv.FromPGText[string](row.SubjectDisplayName), conv.FromPGText[string](row.SubjectEmail)))
	}
	if err := s.redactDemoRemoteSessions(ctx, items); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "redact demo organization remote sessions").LogError(ctx, logger)
	}
	if search != "" && authz.IsDemoOrganization(ctx) {
		// The search matched identity fields the response hides, so a hidden
		// session never counts as a match.
		items = slices.DeleteFunc(items, func(item *types.RemoteSession) bool { return item.SubjectUrn == "" })
	}

	return &orgsessionsgen.ListOrganizationRemoteSessionsResult{
		Items:      items,
		NextCursor: nextCursor,
	}, nil
}

// RevokeSession soft-deletes a single session in the caller's organization.
func (s *Service) RevokeSession(ctx context.Context, payload *orgsessionsgen.RevokeSessionPayload) error {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil {
		return oops.C(oops.CodeUnauthorized)
	}

	logger := s.logger.With(attr.SlogOrganizationID(authCtx.ActiveOrganizationID))

	sessionID, err := uuid.Parse(payload.ID)
	if err != nil {
		return oops.E(oops.CodeBadRequest, err, "invalid remote_session id").LogError(ctx, logger)
	}

	if err := s.authz.RequireOrgAdminMutation(ctx, authCtx.ActiveOrganizationID); err != nil {
		return err
	}

	dbtx, err := s.db.Begin(ctx)
	if err != nil {
		return oops.E(oops.CodeUnexpected, err, "begin transaction").LogError(ctx, logger)
	}
	defer o11y.NoLogDefer(func() error { return dbtx.Rollback(ctx) })

	txRepo := repo.New(dbtx)

	revoked, err := txRepo.RevokeOrganizationRemoteSession(ctx, repo.RevokeOrganizationRemoteSessionParams{
		EndedReason:    EndedReasonRevokedByAdmin.stored(),
		ID:             sessionID,
		OrganizationID: conv.ToPGText(authCtx.ActiveOrganizationID),
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		return oops.E(oops.CodeUnexpected, err, "revoke organization admin Authorization Server session").LogError(ctx, logger)
	}

	if err := s.auditLogger.LogRemoteSessionDelete(ctx, dbtx, audit.LogRemoteSessionDeleteEvent{
		OrganizationID:   authCtx.ActiveOrganizationID,
		ProjectID:        orgProjectID(revoked.ClientProjectID),
		Actor:            urn.NewPrincipal(urn.PrincipalTypeUser, authCtx.UserID),
		ActorDisplayName: authCtx.Email,
		ActorSlug:        nil,
		RemoteSessionURN: urn.NewRemoteSession(revoked.ID),
		SubjectURN:       revoked.SubjectUrn,
	}); err != nil {
		return oops.E(oops.CodeUnexpected, err, "log organization admin Authorization Server session revoke").LogError(ctx, logger)
	}

	if err := dbtx.Commit(ctx); err != nil {
		return oops.E(oops.CodeUnexpected, err, "commit transaction").LogError(ctx, logger)
	}

	// Best-effort outbound revocation, post-commit. Same rationale as the
	// project-scoped RevokeRemoteSession; see upstreamrevoke.go.
	s.revoker.RevokeDetached(ctx, RevokedCredentials{
		RemoteSessionID:       revoked.ID,
		RemoteSessionClientID: revoked.RemoteSessionClientID,
		OrganizationID:        revoked.OrganizationID,
		AccessToken:           upstreamtokens.Stored(revoked.AccessTokenEncrypted, revoked.AccessTokenOrgEncrypted),
		RefreshToken:          upstreamtokens.Stored(revoked.RefreshTokenEncrypted, revoked.RefreshTokenOrgEncrypted),
	})

	return nil
}

// RefreshSession forces an outbound token refresh on a single session in the
// caller's organization, regardless of current access-token expiry, and returns
// the updated session view.
//
// The outbound token POST is an external call, so the refresh (load client →
// POST → upsert) runs on the pool, never inside a transaction; only the audit
// log is wrapped in a short transaction afterwards.
func (s *Service) RefreshSession(ctx context.Context, payload *orgsessionsgen.RefreshSessionPayload) (*types.RemoteSession, error) {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil {
		return nil, oops.C(oops.CodeUnauthorized)
	}

	logger := s.logger.With(attr.SlogOrganizationID(authCtx.ActiveOrganizationID))

	sessionID, err := uuid.Parse(payload.ID)
	if err != nil {
		return nil, oops.E(oops.CodeBadRequest, err, "invalid remote_session id").LogError(ctx, logger)
	}

	if err := s.authz.RequireOrgAdminMutation(ctx, authCtx.ActiveOrganizationID); err != nil {
		return nil, err
	}

	row, err := repo.New(s.db).GetOrganizationRemoteSessionByID(ctx, repo.GetOrganizationRemoteSessionByIDParams{
		ID:             sessionID,
		OrganizationID: conv.ToPGText(authCtx.ActiveOrganizationID),
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, oops.E(oops.CodeNotFound, err, "Authorization Server session not found").LogError(ctx, logger)
		}
		return nil, oops.E(oops.CodeUnexpected, err, "get organization admin Authorization Server session").LogError(ctx, logger)
	}

	// Defense in depth: the UI hides the action for sessions without a refresh
	// token, but the gate is not authoritative.
	if !hasRefreshToken(row.RemoteSession) {
		return nil, oops.E(oops.CodeBadRequest, nil, "Authorization Server session has no refresh token").LogError(ctx, logger)
	}

	// Refresh through the shared single-flighted primitive — the same lock the
	// lazy MCP path and the scheduled sweep hold, so an admin click can never
	// replay a refresh token a concurrent refresh already consumed. Two
	// behavior notes versus the old direct call: a concurrent winner's tokens
	// are adopted instead of double-POSTing, and a definitive upstream
	// invalid_grant clears only the dead refresh grant so a still-working
	// access token remains connected.
	result, err := s.refresher.RefreshNow(ctx, row.RemoteSession, "", remotesessionmetrics.RefreshTriggerManual, RefreshIn(mcpconnectionattempts.ProviderSessionScope(authCtx.ActiveOrganizationID, row.ClientProjectID.UUID, mcpconnectionattempts.AppFirstParty)))
	if err != nil {
		// The organization's key cannot store a refreshed pair right now. The
		// request itself is fine and succeeds once the key is usable again.
		if orgencryption.IsKeyProblem(err) {
			return nil, oops.E(oops.CodeUnavailable, err, "the session's tokens cannot be stored right now; try again shortly").LogWarn(ctx, logger)
		}
		// Operator-actionable failures carry a public-safe reason; surface it so
		// the admin sees why the refresh failed instead of a generic error.
		if refreshErr, ok := errors.AsType[*TokenRefreshError](err); ok {
			return nil, oops.E(oops.CodeBadRequest, err, "Unable to refresh: %s", refreshErr.Reason).LogWarn(ctx, logger)
		}
		return nil, oops.E(oops.CodeUnexpected, err, "refresh organization admin Authorization Server session").LogError(ctx, logger)
	}
	if result.Outcome == remotesessionmetrics.RefreshOutcomeSessionInactive {
		return nil, oops.E(oops.CodeNotFound, nil, "Authorization Server session was revoked while refreshing").LogWarn(ctx, logger)
	}
	updated := result.Session

	// The refresh happened whether or not the admin is still waiting, so record it.
	auditCtx, cancelAudit := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancelAudit()

	dbtx, err := s.db.Begin(auditCtx)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "begin transaction").LogError(ctx, logger)
	}
	defer o11y.NoLogDefer(func() error { return dbtx.Rollback(auditCtx) })

	if err := s.auditLogger.LogRemoteSessionRefresh(auditCtx, dbtx, audit.LogRemoteSessionRefreshEvent{
		OrganizationID:   authCtx.ActiveOrganizationID,
		ProjectID:        orgProjectID(row.ClientProjectID),
		Actor:            urn.NewPrincipal(urn.PrincipalTypeUser, authCtx.UserID),
		ActorDisplayName: authCtx.Email,
		ActorSlug:        nil,
		RemoteSessionURN: urn.NewRemoteSession(updated.ID),
		SubjectURN:       updated.SubjectUrn,
	}); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "log organization admin Authorization Server session refresh").LogError(ctx, logger)
	}

	if err := dbtx.Commit(auditCtx); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "commit transaction").LogError(ctx, logger)
	}

	return mv.BuildRemoteSessionView(updated, conv.FromPGText[string](row.SubjectDisplayName), conv.FromPGText[string](row.SubjectEmail)), nil
}

// RevokeAllClientSessions soft-deletes all sessions minted against a client
// in the caller's organization, recording a single bulk audit event.
func (s *Service) RevokeAllClientSessions(ctx context.Context, payload *orgsessionsgen.RevokeAllClientSessionsPayload) (*orgsessionsgen.RevokeAllRemoteSessionsResult, error) {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil {
		return nil, oops.C(oops.CodeUnauthorized)
	}

	logger := s.logger.With(attr.SlogOrganizationID(authCtx.ActiveOrganizationID))

	clientID, err := uuid.Parse(payload.ClientID)
	if err != nil {
		return nil, oops.E(oops.CodeBadRequest, err, "invalid remote_session_client id").LogError(ctx, logger)
	}

	if err := s.authz.RequireOrgAdminMutation(ctx, authCtx.ActiveOrganizationID); err != nil {
		return nil, err
	}

	dbtx, err := s.db.Begin(ctx)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "begin transaction").LogError(ctx, logger)
	}
	defer o11y.NoLogDefer(func() error { return dbtx.Rollback(ctx) })

	txRepo := repo.New(dbtx)

	clientRow, err := txRepo.GetOrganizationRemoteSessionClientByID(ctx, repo.GetOrganizationRemoteSessionClientByIDParams{
		ID:             clientID,
		OrganizationID: conv.ToPGText(authCtx.ActiveOrganizationID),
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, oops.E(oops.CodeNotFound, err, "Client not found").LogError(ctx, logger)
		}
		return nil, oops.E(oops.CodeUnexpected, err, "get organization admin Client").LogError(ctx, logger)
	}
	client := clientRow.RemoteSessionClient

	revoked, err := txRepo.SoftDeleteRemoteSessionsByClientID(ctx, repo.SoftDeleteRemoteSessionsByClientIDParams{EndedReason: EndedReasonRevokedByAdmin.stored(), RemoteSessionClientID: client.ID})
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "revoke all Authorization Server sessions").LogError(ctx, logger)
	}
	revokedCount := int64(len(revoked))

	if err := s.auditLogger.LogRemoteSessionClientRevokeSessions(ctx, dbtx, audit.LogRemoteSessionClientRevokeSessionsEvent{
		OrganizationID:         authCtx.ActiveOrganizationID,
		ProjectID:              orgProjectID(client.ProjectID),
		Actor:                  urn.NewPrincipal(urn.PrincipalTypeUser, authCtx.UserID),
		ActorDisplayName:       authCtx.Email,
		ActorSlug:              nil,
		RemoteSessionClientURN: urn.NewRemoteSessionClient(client.ID),
		ClientID:               client.ClientID,
		RevokedCount:           revokedCount,
	}); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "log organization admin Authorization Server session revoke-all").LogError(ctx, logger)
	}

	if err := dbtx.Commit(ctx); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "commit transaction").LogError(ctx, logger)
	}

	// Best-effort outbound revocation, post-commit and bounded. RevokedCount
	// above reports the local tombstones, which are what the caller asked for
	// and what has definitely happened; the upstream results land in metrics.
	s.revoker.RevokeAllDetached(ctx, revokedCredentials(revoked))

	return &orgsessionsgen.RevokeAllRemoteSessionsResult{RevokedCount: int(revokedCount)}, nil
}
