package email

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/thirdparty/loops"
)

// audienceContactTimeout bounds best-effort Loops contact upserts so they
// cannot stall request handlers.
const audienceContactTimeout = 3 * time.Second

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
	logger   *slog.Logger
	send     func(context.Context, string, string, Template) error
	budget   *SendBudget
	contacts loops.WorkflowClient
	enabled  bool
}

// NewService returns an email Service backed by the supplied Loops client.
// The sender is expected to be a usable client — pass loops.New(...) which
// returns a no-op when the API key is unset. Enabled must reflect whether that
// API key configures real delivery; disabled services intentionally drop sends.
func NewService(logger *slog.Logger, sender loops.Client, ids TemplateIDs, enabled bool) *Service {
	return &Service{
		logger:   logger.With(attr.SlogComponent("email")),
		budget:   nil,
		contacts: nil,
		enabled:  enabled,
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

// WithSendBudget attaches a shared rolling-window send budget for
// caller-triggered platform emails.
func (s *Service) WithSendBudget(budget *SendBudget) *Service {
	s.budget = budget
	return s
}

// WithContacts attaches a Loops workflow client used to enroll accepted users
// in the mailing audience.
func (s *Service) WithContacts(contacts loops.WorkflowClient) *Service {
	s.contacts = contacts
	return s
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

	claim, skip, err := s.budget.claimIdempotency(ctx, s.logger, idempotencyKey, template)
	if err != nil {
		return err
	}
	if skip {
		return nil
	}

	if err := s.budget.allow(ctx, s.logger, recipient, template); err != nil {
		claim.release(ctx)
		return err
	}

	if err := s.send(ctx, recipient, idempotencyKey, template); err != nil {
		claim.release(ctx)
		return fmt.Errorf("send email %q: %w", template.Key(), err)
	}

	claim.complete(ctx)
	return nil
}

// AddToAudience upserts an accepted user in the mailing audience on a
// best-effort basis. Errors are logged without recipient details and never
// fail the caller.
func (s *Service) AddToAudience(ctx context.Context, recipient, userID string) {
	if s == nil || !s.enabled || s.contacts == nil {
		return
	}
	normalized := conv.NormalizeEmail(recipient)
	if normalized == "" {
		return
	}
	contactCtx, cancel := context.WithTimeout(ctx, audienceContactTimeout)
	defer cancel()
	if err := s.contacts.UpdateContact(contactCtx, loops.UpdateContactInput{
		Email:            normalized,
		FirstName:        nil,
		UserID:           userID,
		CustomProperties: nil,
	}); err != nil {
		// Provider errors can contain recipient data; log the operation, not the body.
		s.logger.WarnContext(ctx, "Loops contact upsert failed")
	}
}
