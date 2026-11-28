// Package orgstatus reads whether an organization is disabled
// (organization_metadata.disabled_at). Staff disable an organization to cut
// off its access. A path that acts for an organization without presenting a
// credential that is checked on every use (a token minted earlier, an inbound
// event, a schedule) asks here before it does any work.
package orgstatus

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/jackc/pgx/v5"

	"github.com/speakeasy-api/gram/server/internal/attr"
	orgrepo "github.com/speakeasy-api/gram/server/internal/organizations/repo"
)

// LogEvent names the log line every refusal of a disabled organization
// writes, so staff can follow a disabled organization's attempts in the logs.
const LogEvent = "organization_disabled_request_refused"

// ErrDisabled marks a refusal because the organization is disabled.
var ErrDisabled = errors.New("organization is disabled")

// LogRefusal records that surface refused work for organizationID because the
// organization is disabled. RequireEnabled calls it; a caller that learns the
// state another way, from a loaded organization row for example, calls it too.
func LogRefusal(ctx context.Context, logger *slog.Logger, surface, organizationID string) {
	logger.WarnContext(ctx, "refused request for disabled organization",
		attr.SlogEvent(LogEvent),
		attr.SlogReason(surface),
		attr.SlogOrganizationID(organizationID),
	)
}

// Disabled reports whether organizationID is disabled. It reads the database
// on every call, so a disable or an enable takes effect on the next call. An
// organization with no metadata row cannot have been disabled, so it reports
// false.
func Disabled(ctx context.Context, db orgrepo.DBTX, organizationID string) (bool, error) {
	organization, err := orgrepo.New(db).GetOrganizationMetadata(ctx, organizationID)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return false, nil
	case err != nil:
		return false, fmt.Errorf("load organization metadata: %w", err)
	}

	return organization.DisabledAt.Valid, nil
}

// RequireEnabled returns ErrDisabled, after logging the refusal for surface,
// when Disabled reports organizationID as disabled.
func RequireEnabled(ctx context.Context, logger *slog.Logger, db orgrepo.DBTX, surface, organizationID string) error {
	disabled, err := Disabled(ctx, db, organizationID)
	if err != nil {
		return err
	}
	if disabled {
		LogRefusal(ctx, logger, surface, organizationID)
		return ErrDisabled
	}

	return nil
}
