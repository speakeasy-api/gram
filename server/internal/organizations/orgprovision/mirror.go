package orgprovision

import (
	"context"
	"fmt"

	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/audit/repo"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	orgid "github.com/speakeasy-api/gram/server/internal/organizations/id"
	orgrepo "github.com/speakeasy-api/gram/server/internal/organizations/repo"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

var mirrorActor = urn.NewSystemPrincipal("organization-mirror")

const mirrorActorDisplayName = "Organization mirror"

// MirrorStartsDisabled reports whether an organization first seen through the
// identity provider must be created disabled. Speakeasy always sets a WorkOS
// organization's external_id to the ID derived from its WorkOS ID, and leaves it
// empty only until that second write lands. Any other external_id means another
// Speakeasy application, such as the registry, created the organization, and it
// stays disabled and behind the book-a-demo gate until staff enable it.
func MirrorStartsDisabled(externalID, workosOrgID string) bool {
	return externalID != "" && externalID != orgid.FromWorkOSID(workosOrgID)
}

// RecordDisabledOnCreation writes the audit row for an organization that
// MirrorStartsDisabled created disabled. Call it in the transaction that
// inserted the row.
func RecordDisabledOnCreation(ctx context.Context, dbtx repo.DBTX, org orgrepo.OrganizationMetadatum) error {
	if !org.DisabledAt.Valid {
		return nil
	}
	ctx = contextvalues.SetActingSurface(ctx, string(audit.SurfaceSystem))
	disabledAt := org.DisabledAt.Time
	displayName := mirrorActorDisplayName
	if err := audit.NewLogger().LogOrganizationDisabledOnCreation(ctx, dbtx, audit.LogOrganizationAccessEvent{
		OrganizationID:             org.ID,
		Actor:                      mirrorActor,
		ActorDisplayName:           &displayName,
		ActorSlug:                  nil,
		OrganizationName:           org.Name,
		OrganizationSlug:           org.Slug,
		OrganizationSnapshotBefore: nil,
		OrganizationSnapshotAfter:  &audit.OrganizationAccessSnapshot{DisabledAt: &disabledAt},
	}); err != nil {
		return fmt.Errorf("audit organization disabled on creation: %w", err)
	}
	return nil
}
