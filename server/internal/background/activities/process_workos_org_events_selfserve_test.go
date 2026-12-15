package activities_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/workos/workos-go/v6/pkg/events"

	"github.com/speakeasy-api/gram/server/internal/background/activities"
	"github.com/speakeasy-api/gram/server/internal/cache"
	"github.com/speakeasy-api/gram/server/internal/conv"
	orgid "github.com/speakeasy-api/gram/server/internal/organizations/id"
	orgrepo "github.com/speakeasy-api/gram/server/internal/organizations/repo"
	"github.com/speakeasy-api/gram/server/internal/platformswitches"
	"github.com/speakeasy-api/gram/server/internal/testenv"
)

// An organization WorkOS tells the sync about says nothing about who created
// it, so the row is not whitelisted. The flow that created it (signup, staff)
// whitelists it itself.
func TestProcessWorkOSOrganizationEvents_OrganizationCreateIsNotWhitelisted(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	conn := newOrgEventsTestConn(t, "workos_org_events_create_not_whitelisted")
	logger := testenv.NewLogger(t)

	const workosOrgID = "org_01HZNOTWHITELISTED"

	stub := newWorkOSClientWithEvents([][]events.Event{
		{{ID: "event_01HZNW", Event: "organization.created", CreatedAt: time.Now(), Data: []byte(`{"id":"` + workosOrgID + `","object":"organization","name":"Made Elsewhere","updated_at":"2026-05-06T12:00:00Z"}`)}},
	})
	activity := activities.NewProcessWorkOSOrganizationEvents(logger, conn, stub, cache.NoopCache, nil, testOrganizationIssuerHosts)

	_, err := activity.Do(ctx, activities.ProcessWorkOSOrganizationEventsParams{WorkOSOrganizationID: workosOrgID})
	require.NoError(t, err)

	row, err := orgrepo.New(conn).GetOrganizationByWorkosID(ctx, conv.ToPGText(workosOrgID))
	require.NoError(t, err)
	require.Equal(t, orgid.FromWorkOSID(workosOrgID), row.ID)
	require.False(t, row.Whitelisted, "an organization created from a WorkOS event must not be whitelisted")
	require.False(t, row.DisabledAt.Valid, "with self-serve on, the organization starts enabled")
}

// While self-serve is switched off, an organization that first reaches
// Speakeasy through WorkOS (for example one created in the Registry) starts
// disabled, so the switch covers it like the signup paths. An organization
// that already exists is not touched.
func TestProcessWorkOSOrganizationEvents_OrganizationCreateStartsDisabledWhileSelfServeOff(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	conn := newOrgEventsTestConn(t, "workos_org_events_create_selfserve_off")
	logger := testenv.NewLogger(t)

	const newWorkOSOrgID = "org_01HZSELFSERVEOFFNEW"
	const existingWorkOSOrgID = "org_01HZSELFSERVEOFFOLD"

	// The existing organization is created while self-serve is still on.
	seed := newWorkOSClientWithEvents([][]events.Event{
		{{ID: "event_01HZOLD1", Event: "organization.created", CreatedAt: time.Now(), Data: []byte(`{"id":"` + existingWorkOSOrgID + `","object":"organization","name":"Existing","updated_at":"2026-05-06T11:00:00Z"}`)}},
	})
	_, err := activities.NewProcessWorkOSOrganizationEvents(logger, conn, seed, cache.NoopCache, nil, testOrganizationIssuerHosts).
		Do(ctx, activities.ProcessWorkOSOrganizationEventsParams{WorkOSOrganizationID: existingWorkOSOrgID})
	require.NoError(t, err)

	_, err = platformswitches.Set(ctx, conn, platformswitches.KeySelfServeDisabled, true, "staff@speakeasy.com")
	require.NoError(t, err)

	stub := newWorkOSClientWithEvents([][]events.Event{
		{{ID: "event_01HZNEW1", Event: "organization.created", CreatedAt: time.Now(), Data: []byte(`{"id":"` + newWorkOSOrgID + `","object":"organization","name":"Registry Made","updated_at":"2026-05-06T12:00:00Z"}`)}},
	})
	_, err = activities.NewProcessWorkOSOrganizationEvents(logger, conn, stub, cache.NoopCache, nil, testOrganizationIssuerHosts).
		Do(ctx, activities.ProcessWorkOSOrganizationEventsParams{WorkOSOrganizationID: newWorkOSOrgID})
	require.NoError(t, err)

	created, err := orgrepo.New(conn).GetOrganizationByWorkosID(ctx, conv.ToPGText(newWorkOSOrgID))
	require.NoError(t, err)
	require.True(t, created.DisabledAt.Valid, "an organization first seen while self-serve is off must start disabled")
	require.False(t, created.Whitelisted)

	update := newWorkOSClientWithEvents([][]events.Event{
		{{ID: "event_01HZOLD2", Event: "organization.updated", CreatedAt: time.Now(), Data: []byte(`{"id":"` + existingWorkOSOrgID + `","object":"organization","name":"Existing Renamed","updated_at":"2026-05-06T13:00:00Z"}`)}},
	})
	_, err = activities.NewProcessWorkOSOrganizationEvents(logger, conn, update, cache.NoopCache, nil, testOrganizationIssuerHosts).
		Do(ctx, activities.ProcessWorkOSOrganizationEventsParams{WorkOSOrganizationID: existingWorkOSOrgID})
	require.NoError(t, err)

	existing, err := orgrepo.New(conn).GetOrganizationByWorkosID(ctx, conv.ToPGText(existingWorkOSOrgID))
	require.NoError(t, err)
	require.Equal(t, "Existing Renamed", existing.Name)
	require.False(t, existing.DisabledAt.Valid, "the switch must not disable an organization that already exists")
}
