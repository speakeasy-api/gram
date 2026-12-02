package chat

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/speakeasy-api/gram/server/internal/auth/assistanttokens"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/chat/repo"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/oops"
)

// authorizeCompletionChat decides whether the caller may add a turn to the
// chat a completion names.
//
// The id arrives on the Gram-Chat-ID header, so it can name any chat: the
// caller's own, another user's in the same project, or one in another project
// or organization. A completion writes to that chat twice. The capture
// strategy stores the turn, and the reply is republished on the chat's turn
// stream, which is keyed by chat id alone. Both happen after the model is
// called, so the id is checked here first, with the gate every other per-chat
// endpoint uses.
//
// An id that names no chat passes: clients mint the id of a new chat
// themselves, and its first completion creates the row.
func (s *Service) authorizeCompletionChat(ctx context.Context, authCtx *contextvalues.AuthContext, chatID uuid.UUID) error {
	if chatID == uuid.Nil {
		return nil
	}

	// A runtime credential is bound to the chat of its own thread, and the
	// handler has already replaced the header with that id.
	if _, bound := assistanttokens.RuntimeChatID(ctx); bound {
		return nil
	}

	target, err := s.repo.GetChatWriteTarget(ctx, chatID)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return nil
	case err != nil:
		return oops.E(oops.CodeUnexpected, err, "failed to load chat").LogError(ctx, s.logger)
	}

	// A chat in another project reads as missing, as it does on every other
	// per-chat endpoint.
	if target.ProjectID != *authCtx.ProjectID {
		return oops.E(oops.CodeNotFound, nil, "chat not found")
	}

	// Impersonation bypasses RBAC, so a support session holds chat:write on
	// every chat. The sensitive-content policy that keeps it out of existing
	// transcripts on read keeps it out of them on write too, with the same
	// demo organization exception.
	if err := authz.CheckSensitiveContentAccess(ctx); err != nil {
		return fmt.Errorf("authorize completion chat: %w", err)
	}

	// An agent continuing the session it drives is that session's author. The
	// shared gate has no such rule for writes because no other endpoint lets
	// an agent write to a session.
	if agentID, actsAsAgent := contextvalues.EffectiveAgentID(ctx); actsAsAgent && target.AgentID.Valid && target.AgentID.UUID == agentID {
		return nil
	}

	// The gate reads only who the chat belongs to, which is all this carries.
	var chat repo.GetChatRow
	chat.ID = target.ID
	chat.ProjectID = target.ProjectID
	chat.OrganizationID = target.OrganizationID
	chat.UserID = target.UserID
	chat.ExternalUserID = target.ExternalUserID
	chat.AgentID = target.AgentID

	return s.access.authorizeChatAccess(ctx, authCtx, chat, chatAccessWrite, nil)
}
