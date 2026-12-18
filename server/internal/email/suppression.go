package email

import (
	"context"
	"errors"
	"log/slog"

	"github.com/speakeasy-api/gram/server/internal/attr"
)

// suppressionError preserves the terminal sentinel while explaining the policy
// decision to operators. The reason never includes recipients or template data.
type suppressionError struct{ reason string }

func (e *suppressionError) Error() string { return ErrSuppressed.Error() + ": " + e.reason }
func (e *suppressionError) Unwrap() error { return ErrSuppressed }

// LogSuppressed records a terminal policy outcome without implying delivery.
// Prechecks that consume ErrSuppressed before reaching Service should call this;
// Service records suppression at dispatch itself. Other errors are ignored.
func LogSuppressed(ctx context.Context, logger *slog.Logger, orgID string, template Template, err error) {
	if !errors.Is(err, ErrSuppressed) {
		return
	}
	reason := "organization_policy"
	if decision, ok := errors.AsType[*suppressionError](err); ok {
		reason = decision.reason
	}
	logger.InfoContext(ctx, "email suppressed",
		attr.SlogOrganizationID(orgID),
		attr.SlogEmailTemplate(string(template.Key())),
		attr.SlogEmailOutcome("suppressed"),
		attr.SlogEmailSuppressionReason(reason),
	)
}
