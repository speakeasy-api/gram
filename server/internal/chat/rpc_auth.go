package chat

import (
	"context"
	"errors"

	"goa.design/goa/v3/security"

	"github.com/speakeasy-api/gram/server/internal/oops"
)

type chatSessionAuthFailureKey struct{}
type chatSessionAuthFailure struct{ err error }

func (s *Service) APIKeyAuth(ctx context.Context, key string, schema *security.APIKeyScheme) (context.Context, error) {
	authorized, err := s.auth.Authorize(ctx, key, schema)
	if err == nil {
		// A valid alternate credential wins. Its subsequent project authorization
		// must report its own result, not a previous JWT infrastructure error.
		return context.WithValue(authorized, chatSessionAuthFailureKey{}, chatSessionAuthFailure{err: nil}), nil
	}
	failure, _ := ctx.Value(chatSessionAuthFailureKey{}).(chatSessionAuthFailure)
	var shareable *oops.ShareableError
	if failure.err != nil && errors.As(err, &shareable) && (shareable.Code == oops.CodeUnauthorized || shareable.Code == oops.CodeForbidden) {
		return authorized, failure.err
	}
	return authorized, err
}

func (s *Service) JWTAuth(ctx context.Context, token string, schema *security.JWTScheme) (context.Context, error) {
	authorized, err := s.chatSessions.Authorize(ctx, token)
	var shareable *oops.ShareableError
	if errors.As(err, &shareable) && (shareable.Code == oops.CodeUnavailable || shareable.Code == oops.CodeUnexpected) {
		// Goa tries the producer-key alternative after JWT failure on chat-load
		// RPCs. Remember an outage so a missing/invalid alternative cannot mask it.
		authorized = context.WithValue(authorized, chatSessionAuthFailureKey{}, chatSessionAuthFailure{err: err})
	}
	return authorized, err
}
