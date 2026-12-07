package email

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/thirdparty/loops"
)

// ErrEmptyRecipient is returned when Send is called without a recipient
// address. It is a sentinel so tests and callers can distinguish input errors
// from transport failures.
var ErrEmptyRecipient = errors.New("email: recipient is required")

// ErrUnregisteredTemplate is returned when the provider cannot resolve the
// supplied template key.
var ErrUnregisteredTemplate = errors.New("email: template has no configured transactional ID")

// Service is the application-facing facade for sending transactional emails.
// Callers depend on this type instead of the underlying transport so we can
// swap providers without touching feature code.
type Service struct {
	logger  *slog.Logger
	send    func(context.Context, string, string, Template) error
	enabled bool
}

// NewService returns an email Service backed by the supplied Loops client.
// The sender is expected to be a usable client — pass loops.New(...) which
// returns a no-op when the API key is unset. Enabled must reflect whether that
// API key configures real delivery; disabled services intentionally drop sends.
func NewService(logger *slog.Logger, sender loops.Client, ids TemplateIDs, enabled bool) *Service {
	return &Service{
		logger:  logger.With(attr.SlogComponent("email")),
		enabled: enabled,
		send: func(ctx context.Context, recipient, idempotencyKey string, template Template) error {
			id := ids[template.Key()]
			if id == "" {
				return fmt.Errorf("%w: %q", ErrUnregisteredTemplate, template.Key())
			}
			if err := sender.SendTransactional(ctx, loops.SendTransactionalInput{
				TransactionalID: string(id), Email: recipient, DataVariables: template.Variables(),
				AddToAudience: template.AddToAudience(), IdempotencyKey: idempotencyKey,
			}); err != nil {
				return fmt.Errorf("send Loops template %q: %w", id, err)
			}
			return nil
		},
	}
}

// Enabled reports whether this service dispatches emails to its provider.
func (s *Service) Enabled() bool {
	return s != nil && s.enabled
}

// Send dispatches a transactional email rendered from the supplied template.
// The template carries strongly typed variables and a stable key resolved
// by the selected provider.
func (s *Service) Send(ctx context.Context, recipient string, template Template) error {
	return s.SendIdempotent(ctx, recipient, "", template)
}

// SendIdempotent dispatches a transactional email with a provider-level
// idempotency key.
func (s *Service) SendIdempotent(ctx context.Context, recipient string, idempotencyKey string, template Template) error {
	if recipient == "" {
		return ErrEmptyRecipient
	}
	if !s.enabled {
		return nil
	}

	if err := s.send(ctx, recipient, idempotencyKey, template); err != nil {
		return fmt.Errorf("send email %q: %w", template.Key(), err)
	}
	return nil
}
