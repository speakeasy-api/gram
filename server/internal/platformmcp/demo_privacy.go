package platformmcp

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/speakeasy-api/gram/server/internal/constants"
	"github.com/speakeasy-api/gram/server/internal/demoprivacy"
)

// errDemoRuleUnavailable refuses a demo organization read whose service has no
// database to load the identity rule from, so the read fails closed.
var errDemoRuleUnavailable = errors.New("demo organization identity rule unavailable")

// demoRuleLoader loads the demo organization identity rule for a principal. It
// returns nil outside the demo organization, and a nil rule hides nothing.
type demoRuleLoader func(ctx context.Context, principal Principal) (*demoprivacy.Visibility, error)

// postgresDemoRule loads the rule from the demo organization's memberships.
func postgresDemoRule(db *pgxpool.Pool) demoRuleLoader {
	if db == nil {
		return nil
	}
	return func(ctx context.Context, principal Principal) (*demoprivacy.Visibility, error) {
		return demoprivacy.ForCaller(ctx, db, principal.OrganizationID, principal.UserID)
	}
}

// loadDemoRule applies the shared demo organization identity rule to a
// Platform MCP principal: a demo caller sees their own identity and those of
// demo members, and every other identity is hidden. A service built without a
// loader refuses demo organization reads rather than serving them unmasked.
func loadDemoRule(ctx context.Context, load demoRuleLoader, principal Principal) (*demoprivacy.Visibility, error) {
	if principal.OrganizationID != constants.DemoOrganizationID {
		return nil, nil
	}
	if load == nil {
		return nil, fmt.Errorf("%w: %w", ErrUnavailable, errDemoRuleUnavailable)
	}
	rule, err := load(ctx, principal)
	if err != nil {
		return nil, fmt.Errorf("load demo identity rule: %w", err)
	}
	return rule, nil
}

// demoVisibleUserID returns userID, or empty when the demo organization hides
// it from the caller.
func demoVisibleUserID(rule *demoprivacy.Visibility, userID string) string {
	if rule.Hides(userID) {
		return ""
	}
	return userID
}

// demoHiddenIdentity stands in for an identity filter that names nobody the
// caller may see. No telemetry row carries it.
const demoHiddenIdentity = "@@hidden-demo-identity@@"

// demoVisibleIdentities lists the identities a telemetry search may match: nil
// outside the demo organization, where the search is not narrowed, and never
// empty inside it, since an empty list matches everyone.
func demoVisibleIdentities(rule *demoprivacy.Visibility) []string {
	if !rule.Active() {
		return nil
	}
	if visible := rule.Visible(); len(visible) > 0 {
		return visible
	}
	return []string{demoHiddenIdentity}
}
