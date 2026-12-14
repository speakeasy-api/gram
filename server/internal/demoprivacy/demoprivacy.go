// Package demoprivacy holds the identity rule for readers in the shared demo
// organization. Anyone can sign in to the demo organization, so a demo caller
// sees only their own identity and the identities of demo organization
// members. Every other identity (the user ID, email or external user ID of
// another visitor) is hidden.
//
// Readers load a Visibility once per request with Load and ask it about each
// identity they return or filter on. Load returns nil outside the demo
// organization, and a nil Visibility hides nothing, so readers call it
// unconditionally.
package demoprivacy

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/constants"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/conv"
	orgrepo "github.com/speakeasy-api/gram/server/internal/organizations/repo"
	usersrepo "github.com/speakeasy-api/gram/server/internal/users/repo"
)

// HiddenLabel is the display text a reader shows in place of a hidden
// identity when it keeps the row.
const HiddenLabel = "Hidden visitor"

// Visibility decides which identities a demo caller may see. The zero value
// and nil both hide nothing.
type Visibility struct {
	active bool
	// visible holds the caller's identifiers and every member's user ID and
	// email. Emails are normalized with conv.NormalizeEmail.
	visible map[string]struct{}
}

// Load returns the rule for the caller in ctx. It returns nil when the caller
// is not acting in the demo organization.
func Load(ctx context.Context, db orgrepo.DBTX) (*Visibility, error) {
	if !authz.IsDemoOrganization(ctx) {
		return nil, nil
	}
	v, err := withMembers(ctx, db)
	if err != nil {
		return nil, err
	}
	// The caller's external user ID is not added: it is a claim the caller
	// chooses, so it cannot vouch for an identity.
	if authCtx, ok := contextvalues.GetAuthContext(ctx); ok && authCtx != nil {
		v.allow(authCtx.UserID)
		if authCtx.Email != nil {
			v.allow(*authCtx.Email)
		}
	}
	return v, nil
}

// withMembers builds an active rule that shows every demo member's user ID
// and email.
func withMembers(ctx context.Context, db orgrepo.DBTX) (*Visibility, error) {
	members, err := orgrepo.New(db).ListOrganizationUsers(ctx, constants.DemoOrganizationID)
	if err != nil {
		return nil, fmt.Errorf("list demo organization members: %w", err)
	}
	v := &Visibility{active: true, visible: make(map[string]struct{}, 2*len(members)+3)}
	for _, m := range members {
		if m.UserID.Valid {
			v.allow(m.UserID.String)
		}
		v.allow(m.UserEmail)
	}
	return v, nil
}

// NewForTest builds a rule from explicit identifiers. Tests use it to exercise
// readers without a database.
func NewForTest(visible ...string) *Visibility {
	v := &Visibility{active: true, visible: make(map[string]struct{}, len(visible))}
	for _, id := range visible {
		v.allow(id)
	}
	return v
}

func (v *Visibility) allow(identifier string) {
	if key := normalize(identifier); key != "" {
		v.visible[key] = struct{}{}
	}
}

// normalize folds emails to lower case so an email matches however it was
// recorded. Other identifiers are compared as they are.
func normalize(identifier string) string {
	identifier = strings.TrimSpace(identifier)
	if strings.Contains(identifier, "@") {
		return conv.NormalizeEmail(identifier)
	}
	return identifier
}

// Active reports whether the rule hides anything, that is whether the caller
// is acting in the demo organization.
func (v *Visibility) Active() bool {
	return v != nil && v.active
}

// Hides reports whether identifier, a user ID, email or external user ID,
// names someone other than the caller or a demo member. An empty identifier
// is never hidden.
func (v *Visibility) Hides(identifier string) bool {
	if !v.Active() {
		return false
	}
	key := normalize(identifier)
	if key == "" {
		return false
	}
	_, ok := v.visible[key]
	return !ok
}

// Visible lists the identifiers the caller may see, for readers that apply
// the rule inside a query. It is nil when the rule hides nothing. Emails are
// normalized to lower case.
func (v *Visibility) Visible() []string {
	if !v.Active() {
		return nil
	}
	out := make([]string, 0, len(v.visible))
	for key := range v.visible {
		out = append(out, key)
	}
	slices.Sort(out)
	return out
}

// HidesPtr is Hides for an optional identifier.
func (v *Visibility) HidesPtr(identifier *string) bool {
	return identifier != nil && v.Hides(*identifier)
}

// HidesAny reports whether any of the identifiers is hidden.
func (v *Visibility) HidesAny(identifiers ...string) bool {
	return slices.ContainsFunc(identifiers, v.Hides)
}

// HidesOwner reports whether a record owned by userID, and also carrying the
// given aliases (external user IDs, account emails), is hidden. The internal
// user ID is authoritative when present, so a visible owner stays visible
// whatever alias is linked. A record with no internal owner has no
// established owner, so it is visible only when every alias is.
func (v *Visibility) HidesOwner(userID string, aliases ...string) bool {
	if strings.TrimSpace(userID) != "" {
		return v.Hides(userID)
	}
	return v.HidesAny(aliases...)
}

// HidesPrincipal reports whether a principal URN such as "user:<id>" names a
// hidden user. Principals of other types (roles, agents, API keys) are not
// personal identities and are never hidden.
func (v *Visibility) HidesPrincipal(principalURN string) bool {
	userID, ok := strings.CutPrefix(principalURN, "user:")
	return ok && v.Hides(userID)
}

// ForCaller returns the rule for a caller named by organization and user ID
// rather than by an AuthContext, as Platform MCP principals are. It returns
// nil outside the demo organization. The caller's own email stays visible.
func ForCaller(ctx context.Context, db orgrepo.DBTX, organizationID, callerUserID string) (*Visibility, error) {
	if organizationID != constants.DemoOrganizationID {
		return nil, nil
	}
	v, err := withMembers(ctx, db)
	if err != nil {
		return nil, err
	}
	if callerUserID != "" {
		v.allow(callerUserID)
		caller, err := usersrepo.New(db).GetUser(ctx, callerUserID)
		switch {
		case err == nil:
			v.allow(caller.Email)
		case !errors.Is(err, pgx.ErrNoRows):
			return nil, fmt.Errorf("get demo caller: %w", err)
		}
	}
	return v, nil
}
