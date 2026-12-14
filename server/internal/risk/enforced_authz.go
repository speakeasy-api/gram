package risk

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"

	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/risk/chrepo"
	"github.com/speakeasy-api/gram/server/internal/risk/repo"
)

// rbacEnforced reports whether the authorization engine evaluates grants for
// ctx. Handlers that must not treat unenforced contexts as granted check this
// before relying on Decide or Require.
func (s *Service) rbacEnforced(ctx context.Context) (bool, error) {
	enforced, err := s.authz.ShouldEnforce(ctx)
	if err != nil {
		if _, ok := errors.AsType[*oops.ShareableError](err); ok {
			return false, err
		}
		return false, oops.E(oops.CodeUnexpected, err, "check authorization enforcement").LogError(ctx, s.logger)
	}
	return enforced, nil
}

// requireRBACEnforced refuses callers for whom RBAC is not enforced, so
// subsequent Require checks cannot succeed without an evaluated grant.
func (s *Service) requireRBACEnforced(ctx context.Context) error {
	enforced, err := s.rbacEnforced(ctx)
	if err != nil {
		return err
	}
	if !enforced {
		return oops.E(oops.CodeForbidden, nil, "reading risk content requires an enforced RBAC grant")
	}
	return nil
}

// findingChatCheck is the chat:read check for content of the given chat. Content
// tied to no chat (the nil UUID) needs an unrestricted grant.
func findingChatCheck(chatID uuid.UUID) authz.Check {
	if chatID == uuid.Nil {
		return authz.UnrestrictedChats().Read()
	}
	return authz.Chat(authz.ChatIDOf(chatID)).Read()
}

// canReadRiskContent reports whether ctx passes the content read rule (no
// impersonated session, enforced grants) and holds check. It records no denial:
// callers withhold content instead of failing.
func (s *Service) canReadRiskContent(ctx context.Context, check authz.Check) (bool, error) {
	readable, err := s.authz.CanReadContent(ctx)
	if err != nil || !readable {
		return false, err
	}
	decision, err := s.authz.Decide(authz.WithoutChallenges(ctx), check)
	if err != nil {
		return false, oops.E(oops.CodeUnexpected, err, "check risk content access").LogError(ctx, s.logger)
	}
	return decision.AllAllowed, nil
}

// canReadUnrestrictedRiskContent reports whether ctx may read project-wide risk
// content: the content read rule and an unrestricted chat:read grant.
func (s *Service) canReadUnrestrictedRiskContent(ctx context.Context) (bool, error) {
	return s.canReadRiskContent(ctx, authz.UnrestrictedChats().Read())
}

// canReadRiskContentForChats evaluates the content gates once for a page of
// findings or chat summaries. It returns whether unrestricted chat:read is
// held (used for chatless findings) and which of chatIDs the caller may read:
// those a chat:read grant covers, plus, for a human member, the sessions they
// own.
func (s *Service) canReadRiskContentForChats(
	ctx context.Context,
	authCtx *contextvalues.AuthContext,
	chatIDs []uuid.UUID,
) (bool, map[uuid.UUID]bool, error) {
	readable, err := s.authz.CanReadContent(ctx)
	if err != nil || !readable {
		return false, nil, err
	}

	unique := make([]uuid.UUID, 0, len(chatIDs))
	seen := make(map[uuid.UUID]struct{}, len(chatIDs))
	for _, id := range chatIDs {
		if id == uuid.Nil {
			continue
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		unique = append(unique, id)
	}

	checks := make([]authz.Check, 0, 1+len(unique))
	checks = append(checks, authz.UnrestrictedChats().Read())
	for _, id := range unique {
		checks = append(checks, findingChatCheck(id))
	}

	decisions, err := s.authz.Decide(authz.WithoutChallenges(ctx), checks...)
	if err != nil {
		return false, nil, oops.E(oops.CodeUnexpected, err, "check risk content access").LogError(ctx, s.logger)
	}

	allowedChats := make(map[uuid.UUID]bool, len(unique))
	var denied []uuid.UUID
	for i, id := range unique {
		if decisions.Each[i+1].Allowed {
			allowedChats[id] = true
		} else {
			denied = append(denied, id)
		}
	}
	if len(denied) > 0 && s.sessionAccess != nil && ownerPathCaller(ctx, authCtx) {
		owned, err := s.sessionAccess.OwnedSessions(ctx, denied)
		if err != nil {
			return false, nil, oops.E(oops.CodeUnexpected, err, "check risk chat ownership").LogError(ctx, s.logger)
		}
		for _, id := range owned {
			allowedChats[id] = true
		}
	}

	return decisions.Each[0].Allowed, allowedChats, nil
}

// findingRowsContentVisible reports, for each row of a listing page, whether
// the caller may read its content. It attributes a row to a chat exactly as
// the reveal does (resolveFindingChat): the anchored message's own chat stands
// in for an absent stamp, and a stamp that disagrees with the anchor is withheld
// from everyone. The rows keep their stored chat ID, which is the one the
// chat-filtered listing matches on, so a finding is never reported under a chat
// whose listing cannot return it.
func (s *Service) findingRowsContentVisible(
	ctx context.Context,
	authCtx *contextvalues.AuthContext,
	projectID uuid.UUID,
	rows []chrepo.RiskFindingListRow,
) ([]bool, error) {
	anchors, err := s.findingAnchorChats(ctx, projectID, rows)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "resolve risk finding chats").LogError(ctx, s.logger)
	}

	chatIDs := make([]uuid.UUID, len(rows))
	attributed := make([]bool, len(rows))
	for i := range rows {
		chatIDs[i], attributed[i] = resolveFindingChat(rows[i].ChatID, anchors[i])
	}

	unrestricted, allowedChats, err := s.canReadRiskContentForChats(ctx, authCtx, chatIDs)
	if err != nil {
		return nil, err
	}

	visible := make([]bool, len(rows))
	for i, id := range chatIDs {
		switch {
		case !attributed[i]:
		case id == uuid.Nil:
			visible[i] = unrestricted
		default:
			visible[i] = allowedChats[id]
		}
	}
	return visible, nil
}

// findingAnchorChats returns the chat of each row's anchored message or content
// part, invalid when it has none or it is gone. Findings on MCP executions are
// revealed from stored evidence under their stamped chat, so they have none.
func (s *Service) findingAnchorChats(ctx context.Context, projectID uuid.UUID, rows []chrepo.RiskFindingListRow) ([]uuid.NullUUID, error) {
	anchorIDs := make([]uuid.UUID, len(rows))
	messageIDs := make([]uuid.UUID, 0, len(rows))
	partIDs := make([]uuid.UUID, 0)
	for i, row := range rows {
		if row.MediationSurface != "" {
			continue
		}
		if id, err := uuid.Parse(row.ChatMessageID); err == nil {
			anchorIDs[i] = id
			messageIDs = append(messageIDs, id)
		} else if id, err := uuid.Parse(row.ContentPartID); err == nil {
			anchorIDs[i] = id
			partIDs = append(partIDs, id)
		}
	}

	anchors := make([]uuid.NullUUID, len(rows))
	if len(messageIDs)+len(partIDs) == 0 {
		return anchors, nil
	}
	found, err := s.repo.ListFindingAnchorChats(ctx, repo.ListFindingAnchorChatsParams{
		MessageIds:     messageIDs,
		ContentPartIds: partIDs,
		ProjectID:      projectID,
	})
	if err != nil {
		return nil, fmt.Errorf("list finding anchor chats: %w", err)
	}
	chats := make(map[uuid.UUID]uuid.UUID, len(found))
	for _, row := range found {
		chats[row.ID] = row.ChatID
	}
	for i, id := range anchorIDs {
		if chatID, ok := chats[id]; ok {
			anchors[i] = uuid.NullUUID{UUID: chatID, Valid: true}
		}
	}
	return anchors, nil
}
