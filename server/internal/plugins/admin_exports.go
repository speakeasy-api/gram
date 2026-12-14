package plugins

import (
	"context"
	"log/slog"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/speakeasy-api/gram/server/internal/hooksrollout"
	"github.com/speakeasy-api/gram/server/internal/staff"
)

// HooksRolloutEligible reports whether an organization is cleared for the
// current hooks generator version, using the gate publishing applies. Staff
// repository replacement calls it because a replacement repository has no
// hooks to carry, so its first publish would otherwise skip the gate.
//
// Only the staff canary and the admin-managed pins are consulted. The legacy
// rollout flag is not evaluated, so an organization covered by the flag alone
// is reported as not eligible (fail closed).
func HooksRolloutEligible(ctx context.Context, logger *slog.Logger, db *pgxpool.Pool, staffOrg staff.Organization, organizationID string) bool {
	s := &Service{
		legacyHooksPassive:    newLegacyHooksPassive(),
		tracer:                nil,
		logger:                logger,
		db:                    nil,
		repo:                  nil,
		auth:                  nil,
		authz:                 nil,
		audit:                 nil,
		cache:                 nil,
		github:                nil,
		serverURL:             "",
		keyPrefix:             "",
		hooksPins:             hooksrollout.NewStore(db),
		features:              nil,
		publisher:             nil,
		publicationRequests:   PublicationRequests{Enabled: false},
		distributionAdmission: nil,
		orgHosts:              nil,
		staffOrg:              staffOrg,
		marketplaceTokens:     nil,
	}
	return s.hooksRolloutEligible(ctx, organizationID, "")
}
