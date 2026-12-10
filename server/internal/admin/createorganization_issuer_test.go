package admin

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/admin"
	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/audit/audittest"
	"github.com/speakeasy-api/gram/server/internal/urn"
	"github.com/speakeasy-api/gram/server/internal/usersessions"
	usersessionsrepo "github.com/speakeasy-api/gram/server/internal/usersessions/repo"
)

// requireOneOrganizationIssuer asserts the organization has exactly one live
// organization-level issuer, the one creation provisions, and returns the
// audit record of its creation.
func requireOneOrganizationIssuer(t *testing.T, ctx context.Context, conn *pgxpool.Pool, organizationID string) audittest.LogRecord {
	t.Helper()

	rows, err := usersessionsrepo.New(conn).ListOrganizationUserSessionIssuers(ctx, usersessionsrepo.ListOrganizationUserSessionIssuersParams{
		OrganizationID:         organizationID,
		IncludeOrganizational:  true,
		IncludeProjectSpecific: false,
		Cursor:                 uuid.NullUUID{UUID: uuid.Nil, Valid: false},
		LimitValue:             10,
	})
	require.NoError(t, err)
	require.Len(t, rows, 1, "a created organization must have exactly one organization-level issuer")
	require.Equal(t, usersessions.NewOrganizationIssuerSlug, rows[0].UserSessionIssuer.Slug)

	record, err := audittest.LatestAuditLogByActionAndSubject(ctx, conn, audit.ActionUserSessionIssuerCreate, rows[0].UserSessionIssuer.ID.String())
	require.NoError(t, err, "the issuer's creation must be audited")
	require.Equal(t, organizationID, record.OrganizationID)
	return record
}

func TestCreateOrganization_CreatesOrganizationIssuer(t *testing.T) {
	t.Parallel()

	const workosOrgID = "org_01HZADMINISSUER"
	ctx, svc, conn := newTestAdminServiceWithWorkOS(t, newFakeWorkOS(workosOrgID))
	before, err := audittest.AuditLogCountByAction(ctx, conn, audit.ActionUserSessionIssuerCreate)
	require.NoError(t, err)

	res, err := svc.CreateOrganization(ctx, &gen.CreateOrganizationPayload{URL: "issuer.example.com", OwnershipConfirmed: true, AdminSessionToken: nil})
	require.NoError(t, err)

	record := requireOneOrganizationIssuer(t, ctx, conn, res.ID)
	actor, _, _ := adminActor(ctx)
	require.Equal(t, string(actor.Type), record.ActorType, "staff creation is attributed to the operator")
	require.Equal(t, actor.ID, record.ActorID)
	after, err := audittest.AuditLogCountByAction(ctx, conn, audit.ActionUserSessionIssuerCreate)
	require.NoError(t, err)
	require.Equal(t, before+1, after)
}

func TestCreateOrganization_WebhookAfterwardsCreatesNoSecondIssuer(t *testing.T) {
	t.Parallel()

	const workosOrgID = "org_01HZADMINTHENHOOKISSUER"
	ctx, svc, conn := newTestAdminServiceWithWorkOS(t, newFakeWorkOS(workosOrgID))

	res, err := svc.CreateOrganization(ctx, &gen.CreateOrganizationPayload{URL: "hook-issuer.example.com", OwnershipConfirmed: true, AdminSessionToken: nil})
	require.NoError(t, err)
	runOrganizationWebhook(t, ctx, conn, workosOrgID, organizationEvent("event_01HZISSA", "organization.created", workosOrgID, "Hook Issuer Co", ""))

	requireOneOrganizationIssuer(t, ctx, conn, res.ID)
}

func TestCreateOrganization_WebhookThatWonTheRaceKeepsOneIssuer(t *testing.T) {
	t.Parallel()

	const workosOrgID = "org_01HZHOOKTHENADMINISSUER"
	ctx, svc, conn := newTestAdminServiceWithWorkOS(t, newFakeWorkOS(workosOrgID))

	runOrganizationWebhook(t, ctx, conn, workosOrgID, organizationEvent("event_01HZISSB", "organization.created", workosOrgID, "Race Issuer Co", ""))
	res, err := svc.CreateOrganization(ctx, &gen.CreateOrganizationPayload{URL: "race-issuer.example.com", OwnershipConfirmed: true, AdminSessionToken: nil})
	require.NoError(t, err)

	record := requireOneOrganizationIssuer(t, ctx, conn, res.ID)
	require.Equal(t, string(urn.PrincipalTypeSystem), record.ActorType, "the mirror created the issuer before the operator's create landed")
	require.Equal(t, "workos-organization-sync", record.ActorID)
}
