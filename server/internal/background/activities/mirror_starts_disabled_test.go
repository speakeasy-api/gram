package activities_test

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/workos/workos-go/v6/pkg/events"

	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/audit/audittest"
	"github.com/speakeasy-api/gram/server/internal/background/activities"
	"github.com/speakeasy-api/gram/server/internal/cache"
	"github.com/speakeasy-api/gram/server/internal/conv"
	orgid "github.com/speakeasy-api/gram/server/internal/organizations/id"
	orgrepo "github.com/speakeasy-api/gram/server/internal/organizations/repo"
	"github.com/speakeasy-api/gram/server/internal/testenv"
)

func runOrganizationCreatedEvent(t *testing.T, name, workosOrgID, externalIDField string) (orgrepo.OrganizationMetadatum, func(audit.Action) int64) {
	t.Helper()

	ctx := context.Background()
	conn := newOrgEventsTestConn(t, name)
	stub := newWorkOSClientWithEvents([][]events.Event{{{
		ID:        "event_" + workosOrgID,
		Event:     "organization.created",
		CreatedAt: time.Now(),
		Data:      []byte(`{"id":"` + workosOrgID + `","object":"organization","name":"Mirror Org"` + externalIDField + `,"updated_at":"2026-11-30T12:00:00Z"}`),
	}}})

	activity := activities.NewProcessWorkOSOrganizationEvents(testenv.NewLogger(t), conn, stub, cache.NoopCache, nil)
	_, err := activity.Do(ctx, activities.ProcessWorkOSOrganizationEventsParams{WorkOSOrganizationID: workosOrgID})
	require.NoError(t, err)

	row, err := orgrepo.New(conn).GetOrganizationByWorkosID(ctx, conv.ToPGText(workosOrgID))
	require.NoError(t, err)

	count := func(action audit.Action) int64 {
		n, err := audittest.AuditLogCountByAction(ctx, conn, action)
		require.NoError(t, err)
		return n
	}
	return row, count
}

func TestProcessWorkOSOrganizationEvents_ForeignExternalIDStartsDisabled(t *testing.T) {
	t.Parallel()

	const externalID = "3d1c9a5e-7b2f-4e8a-9c41-2f6b8d0e7a13"
	row, count := runOrganizationCreatedEvent(t, "workos_org_events_foreign_starts_disabled", "org_01HZFOREIGN", `,"external_id":"`+externalID+`"`)

	require.Equal(t, externalID, row.ID)
	require.True(t, row.DisabledAt.Valid, "an organization another application created starts disabled")
	require.False(t, row.Whitelisted, "and behind the book-a-demo gate")
	require.Equal(t, int64(1), count(audit.ActionOrganizationDisabledOnCreation))
}

func TestProcessWorkOSOrganizationEvents_SpeakeasyExternalIDStartsEnabled(t *testing.T) {
	t.Parallel()

	const workosOrgID = "org_01HZSPEAKEASY"
	row, count := runOrganizationCreatedEvent(t, "workos_org_events_speakeasy_starts_enabled", workosOrgID, `,"external_id":"`+orgid.FromWorkOSID(workosOrgID)+`"`)

	require.False(t, row.DisabledAt.Valid)
	require.True(t, row.Whitelisted)
	require.Equal(t, int64(0), count(audit.ActionOrganizationDisabledOnCreation))
}

func TestProcessWorkOSOrganizationEvents_MissingExternalIDStartsEnabled(t *testing.T) {
	t.Parallel()

	// Speakeasy signup writes external_id after the create, so its created event
	// can arrive without one.
	row, count := runOrganizationCreatedEvent(t, "workos_org_events_missing_external_starts_enabled", "org_01HZNOEXTERNAL", "")

	require.False(t, row.DisabledAt.Valid)
	require.Equal(t, int64(0), count(audit.ActionOrganizationDisabledOnCreation))
}

func TestProcessWorkOSOrganizationEvents_ForeignExternalIDLeavesExistingOrganizationEnabled(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	conn := newOrgEventsTestConn(t, "workos_org_events_foreign_existing_enabled")
	const workosOrgID = "org_01HZEXISTING"
	const organizationID = "9a0e2c47-1f3b-4d6e-8a5c-7b2d1e0f4c36"
	seedWorkOSOrganization(t, ctx, conn, organizationID, workosOrgID)

	stub := newWorkOSClientWithEvents([][]events.Event{{{
		ID:        "event_01HZEXISTINGUPDATE",
		Event:     "organization.updated",
		CreatedAt: time.Now(),
		Data:      []byte(`{"id":"` + workosOrgID + `","object":"organization","name":"Renamed","external_id":"` + organizationID + `","updated_at":"2026-11-30T12:00:00Z"}`),
	}}})
	activity := activities.NewProcessWorkOSOrganizationEvents(testenv.NewLogger(t), conn, stub, cache.NoopCache, nil)
	_, err := activity.Do(ctx, activities.ProcessWorkOSOrganizationEventsParams{WorkOSOrganizationID: workosOrgID})
	require.NoError(t, err)

	row, err := orgrepo.New(conn).GetOrganizationMetadata(ctx, organizationID)
	require.NoError(t, err)
	require.Equal(t, "Renamed", row.Name)
	require.False(t, row.DisabledAt.Valid, "only a new row starts disabled")
}
