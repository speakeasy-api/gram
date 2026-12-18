package email

import (
	"context"
	"fmt"
	"time"
)

// CheckEligibility checks organization policy before resolving an audience. It
// does not admit a delivery: sends still check policy at provider dispatch.
// Callers consuming ErrSuppressed should record it with LogSuppressed.
func (s *Service) CheckEligibility(ctx context.Context, orgID string, template Template) error {
	if orgID == "" {
		return ErrMissingOrganization
	}
	if s.eligibility == nil {
		return nil
	}
	queuedAt, _ := ctx.Value(queuedAtKey{}).(time.Time)
	if err := s.eligibility.Check(ctx, orgID, template, queuedAt); err != nil {
		return fmt.Errorf("check email eligibility: %w", err)
	}
	return nil
}
