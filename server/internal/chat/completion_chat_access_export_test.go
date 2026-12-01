package chat

import (
	"context"

	"github.com/google/uuid"

	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/thirdparty/posthog"
)

// TestingAuthorizeCompletionChat runs the check HandleCompletion applies to
// the chat id its caller supplied, for callers a test builds as a context.
func (s *Service) TestingAuthorizeCompletionChat(ctx context.Context, chatID uuid.UUID) error {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil || authCtx.ProjectID == nil {
		return oops.C(oops.CodeUnauthorized)
	}

	return s.authorizeCompletionChat(ctx, authCtx, chatID)
}

// TestingServeCompletions gives the service what HandleCompletion uses beyond
// the test constructor's wiring: an event client, which the handler calls on
// every request, and a turn stream to republish replies on.
func (s *Service) TestingServeCompletions(ctx context.Context, stream *TurnStream) {
	s.posthog = posthog.New(ctx, s.logger, "", "", "")
	s.turnStream = stream
}
