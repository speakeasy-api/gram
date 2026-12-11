package projects

import (
	"context"
	"errors"
	"fmt"

	"github.com/speakeasy-api/gram/server/internal/ratelimit"
)

var (
	// errCreateRateLimited reports that a project creation exceeded its
	// user or organization allowance.
	errCreateRateLimited = errors.New("project creation rate limited")

	// errCreateBudgetUnavailable reports that the creation allowance could
	// not be checked. Creation is refused rather than left unmetered.
	errCreateBudgetUnavailable = errors.New("project creation budget unavailable")
)

// CreateBudget meters project creation through the management API. Every
// creation charges both limiters, the user bucket first.
type CreateBudget struct {
	// User bounds how often one user creates projects. It is keyed by the
	// creating user's id.
	User *ratelimit.Limiter

	// Organization bounds how often projects are created in one organization.
	// It is keyed by the organization id. Composition gives it the limit name
	// and rate of the Platform MCP project mutation budget, so the dashboard
	// and the Platform MCP draw on one organization allowance.
	Organization *ratelimit.Limiter
}

// createBudgetUserKeyPrefix separates management API users from the
// Platform MCP connection keys that can share the user limiter's name.
const createBudgetUserKeyPrefix = "user:"

func (b CreateBudget) charge(ctx context.Context, organizationID, userID string) error {
	if b.User == nil || b.Organization == nil || organizationID == "" || userID == "" {
		return errCreateBudgetUnavailable
	}

	user, err := b.User.Allow(ctx, createBudgetUserKeyPrefix+userID)
	if err != nil {
		return fmt.Errorf("limit project creation by user: %w: %w", errCreateBudgetUnavailable, err)
	}
	if !user.Allowed {
		return errCreateRateLimited
	}

	organization, err := b.Organization.Allow(ctx, organizationID)
	if err != nil {
		return fmt.Errorf("limit project creation by organization: %w: %w", errCreateBudgetUnavailable, err)
	}
	if !organization.Allowed {
		return errCreateRateLimited
	}
	return nil
}
