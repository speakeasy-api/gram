package risk

import (
	"context"
	"errors"

	"github.com/speakeasy-api/gram/server/internal/oops"
)

// rbacEnforced reports whether the authorization engine evaluates grants for
// ctx. Handlers that must not treat unenforced contexts as granted check this
// before relying on Decide or Require.
func (s *Service) rbacEnforced(ctx context.Context) (bool, error) {
	enforced, err := s.authz.ShouldEnforce(ctx)
	if err != nil {
		var shared *oops.ShareableError
		if errors.As(err, &shared) {
			return false, err
		}
		return false, oops.E(oops.CodeUnexpected, err, "check authorization enforcement").LogError(ctx, s.logger)
	}
	return enforced, nil
}

// requireRBACEnforced refuses callers for whom RBAC is not enforced, so
// subsequent Require checks cannot succeed without an evaluated grant.
func (s *Service) requireRBACEnforced(ctx context.Context) error {
	enforced, err := s.rbacEnforced(ctx)
	if err != nil {
		return err
	}
	if !enforced {
		return oops.E(oops.CodeForbidden, nil, "revealing risk result content requires an enforced RBAC grant")
	}
	return nil
}
