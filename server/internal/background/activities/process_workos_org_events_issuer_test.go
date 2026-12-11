package activities_test

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"
	"github.com/workos/workos-go/v6/pkg/events"

	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/audit/audittest"
	"github.com/speakeasy-api/gram/server/internal/background/activities"
	"github.com/speakeasy-api/gram/server/internal/cache"
	"github.com/speakeasy-api/gram/server/internal/conv"
	orgrepo "github.com/speakeasy-api/gram/server/internal/organizations/repo"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/urn"
	"github.com/speakeasy-api/gram/server/internal/usersessions"
	usersessionsrepo "github.com/speakeasy-api/gram/server/internal/usersessions/repo"
)

func listOrganizationIssuers(t *testing.T, conn *pgxpool.Pool, organizationID string) []usersessionsrepo.ListOrganizationUserSessionIssuersRow {
	t.Helper()

	rows, err := usersessionsrepo.New(conn).ListOrganizationUserSessionIssuers(t.Context(), usersessionsrepo.ListOrganizationUserSessionIssuersParams{
		OrganizationID:         organizationID,
		IncludeOrganizational:  true,
		IncludeProjectSpecific: false,
		Cursor:                 uuid.NullUUID{UUID: uuid.Nil, Valid: false},
		LimitValue:             10,
	})
	require.NoError(t, err)
	return rows
}

func TestProcessWorkOSOrganizationEvents_OrganizationCreateProvisionsOrganizationIssuer(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	conn := newOrgEventsTestConn(t, "workos_org_events_org_create_issuer")
	const workosOrgID = "org_01HZCREATEISSUER"
	stub := newWorkOSClientWithEvents([][]events.Event{{{
		ID: "event_01HZCREATEISSUER", Event: "organization.created", CreatedAt: time.Now(), Data: newOrgEventPayload(t, workosOrgID),
	}}})

	_, err := activities.NewProcessWorkOSOrganizationEvents(testenv.NewLogger(t), conn, stub, cache.NoopCache, nil, testOrganizationIssuerHosts).
		Do(ctx, activities.ProcessWorkOSOrganizationEventsParams{WorkOSOrganizationID: workosOrgID})
	require.NoError(t, err)

	row, err := orgrepo.New(conn).GetOrganizationByWorkosID(ctx, conv.ToPGText(workosOrgID))
	require.NoError(t, err)
	issuers := listOrganizationIssuers(t, conn, row.ID)
	require.Len(t, issuers, 1)
	require.Equal(t, usersessions.NewOrganizationIssuerSlug, issuers[0].UserSessionIssuer.Slug)

	record, err := audittest.LatestAuditLogByActionAndSubject(ctx, conn, audit.ActionUserSessionIssuerCreate, issuers[0].UserSessionIssuer.ID.String())
	require.NoError(t, err)
	require.Equal(t, row.ID, record.OrganizationID)
	require.Equal(t, string(urn.PrincipalTypeSystem), record.ActorType)
	require.Equal(t, "workos-organization-sync", record.ActorID)
}

func TestProcessWorkOSOrganizationEvents_ExistingOrgUpdateProvisionsNoOrganizationIssuer(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	conn := newOrgEventsTestConn(t, "workos_org_events_org_update_no_issuer")
	const workosOrgID = "org_01HZUPDATENOISSUER"
	const externalID = "sb_update_no_issuer"
	require.NoError(t, orgrepo.New(conn).CreateOrganizationMetadata(ctx, orgrepo.CreateOrganizationMetadataParams{
		ID: externalID, Name: "Already Here", Slug: "already-here",
	}))
	before, err := audittest.AuditLogCountByAction(ctx, conn, audit.ActionUserSessionIssuerCreate)
	require.NoError(t, err)

	stub := newWorkOSClientWithEvents([][]events.Event{{{
		ID: "event_01HZUPDATENOISSUER", Event: "organization.created", CreatedAt: time.Now(),
		Data: []byte(`{"id":"` + workosOrgID + `","object":"organization","name":"Already Here","external_id":"` + externalID + `","updated_at":"2026-05-06T12:00:00Z"}`),
	}}})
	_, err = activities.NewProcessWorkOSOrganizationEvents(testenv.NewLogger(t), conn, stub, cache.NoopCache, nil, testOrganizationIssuerHosts).
		Do(ctx, activities.ProcessWorkOSOrganizationEventsParams{WorkOSOrganizationID: workosOrgID})
	require.NoError(t, err)

	require.Empty(t, listOrganizationIssuers(t, conn, externalID), "an organization that already existed is never backfilled")
	after, err := audittest.AuditLogCountByAction(ctx, conn, audit.ActionUserSessionIssuerCreate)
	require.NoError(t, err)
	require.Equal(t, before, after)
}
