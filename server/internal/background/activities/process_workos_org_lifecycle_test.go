package activities_test

import (
	"encoding/json"
	"testing"
	"time"

	accessrepo "github.com/speakeasy-api/gram/server/internal/access/repo"
	adminrepo "github.com/speakeasy-api/gram/server/internal/admin/repo"
	"github.com/speakeasy-api/gram/server/internal/background/activities"
	"github.com/speakeasy-api/gram/server/internal/cache"
	"github.com/speakeasy-api/gram/server/internal/conv"
	orgid "github.com/speakeasy-api/gram/server/internal/organizations/id"
	orgrepo "github.com/speakeasy-api/gram/server/internal/organizations/repo"
	"github.com/speakeasy-api/gram/server/internal/orglifecycle"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/testenv/testrepo"
	"github.com/stretchr/testify/require"
	"github.com/workos/workos-go/v6/pkg/events"
)

func TestWorkOSUpsertLifecycleArbitration(t *testing.T) {
	t.Parallel()

	for _, state := range []string{"disabled_restorable", "purge_in_progress", "purged", "stale", "stale_replacement", "duplicate_replacement"} {
		t.Run(state, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			db := newOrgEventsTestConn(t, "workos_lifecycle_"+state)
			q := orgrepo.New(db)
			const org = "org_lifecycle_placeholder"
			require.NoError(t, q.CreateOrganizationMetadata(ctx, orgrepo.CreateOrganizationMetadataParams{ID: org, Name: "Retained", Slug: "retained"}))
			_, err := q.UpdateOrganizationMetadataFromWorkOS(ctx, orgrepo.UpdateOrganizationMetadataFromWorkOSParams{ID: org, Name: "Retained", WorkosID: conv.ToPGText("org_old_placeholder"), WorkosLastEventID: conv.ToPGText("event_300")})
			require.NoError(t, err)
			_, err = q.DisableOrganizationByWorkosID(ctx, orgrepo.DisableOrganizationByWorkosIDParams{WorkosID: conv.ToPGText("org_old_placeholder"), WorkosLastEventID: conv.ToPGText("event_400")})
			require.NoError(t, err)
			tx := testenv.BeginTx(t, ctx, db)
			before, err := orglifecycle.GetTx(ctx, tx, org)
			require.NoError(t, err)
			before.State = state
			if state == "stale" || state == "stale_replacement" || state == "duplicate_replacement" {
				before.State = "active"
			}
			encoded, err := json.Marshal(before)
			require.NoError(t, err)
			_, err = adminrepo.New(tx).SaveOrganizationLifecycle(ctx, adminrepo.SaveOrganizationLifecycleParams{OrganizationID: org, Generation: before.Generation, ExpectedGeneration: before.Generation, State: encoded})
			require.NoError(t, err)
			require.NoError(t, tx.Commit(ctx))
			if state == "purged" {
				require.NoError(t, q.ClearWorkosOrgID(ctx, org))
				require.NoError(t, testrepo.New(db).SetOrganizationVerifiedDomainsFixture(ctx, testrepo.SetOrganizationVerifiedDomainsFixtureParams{ID: org}))
			}
			rowBefore, err := q.GetOrganizationMetadata(ctx, org)
			require.NoError(t, err)
			newLink := "org_replacement_placeholder"
			if state == "stale" {
				newLink = "org_old_placeholder"
			}
			data, err := json.Marshal(map[string]any{"id": newLink, "external_id": org, "name": "Replacement", "updated_at": "2026-05-06T12:00:00Z", "domains": []map[string]any{{"domain": "example.com", "state": "verified"}}})
			require.NoError(t, err)
			eventID := "event_500"
			switch state {
			case "stale", "stale_replacement":
				eventID = "event_200"
			case "duplicate_replacement":
				eventID = "event_400"
			}
			stub := newWorkOSClientWithEvents([][]events.Event{{{ID: eventID, Event: "organization.updated", CreatedAt: time.Now(), Data: data}}})
			activity := activities.NewProcessWorkOSOrganizationEvents(testenv.NewLogger(t), db, stub, cache.NoopCache, nil, testOrganizationIssuerHosts)
			_, err = activity.Do(ctx, activities.ProcessWorkOSOrganizationEventsParams{WorkOSOrganizationID: newLink})
			require.NoError(t, err)
			rowAfter, err := q.GetOrganizationMetadata(ctx, org)
			require.NoError(t, err)
			tx = testenv.BeginTx(t, ctx, db)
			after, err := orglifecycle.GetTx(ctx, tx, org)
			require.NoError(t, err)
			if state == "disabled_restorable" {
				require.False(t, after.SuspensionCauses["workos_deleted"])
				require.Equal(t, "Replacement", rowAfter.Name)
				require.Equal(t, newLink, rowAfter.WorkosID.String)
				require.Equal(t, rowBefore.DisabledAt, rowAfter.DisabledAt)
				require.Equal(t, before.Generation+1, after.Generation)
			} else {
				require.Equal(t, rowBefore, rowAfter)
				require.Equal(t, before, after)
				grants, err := accessrepo.New(tx).ListPrincipalGrantsByOrg(ctx, accessrepo.ListPrincipalGrantsByOrgParams{OrganizationID: org})
				require.NoError(t, err)
				require.Empty(t, grants)
			}
		})
	}
}

func TestWorkOSReplacementRejectsHistoricalFormerLink(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	db := newOrgEventsTestConn(t, "workos_historical_former_link")
	const org = "org_historical_placeholder"
	const formerLink = "org_former_placeholder"
	const currentLink = "org_current_placeholder"
	seedWorkOSOrganization(t, ctx, db, org, formerLink)

	apply := func(link, eventID, kind string) {
		t.Helper()
		data, err := json.Marshal(map[string]any{"id": link, "external_id": org, "name": link, "updated_at": "2026-05-06T12:00:00Z"})
		require.NoError(t, err)
		stub := newWorkOSClientWithEvents([][]events.Event{{{ID: eventID, Event: kind, CreatedAt: time.Now(), Data: data}}})
		activity := activities.NewProcessWorkOSOrganizationEvents(testenv.NewLogger(t), db, stub, cache.NoopCache, nil, testOrganizationIssuerHosts)
		_, err = activity.Do(ctx, activities.ProcessWorkOSOrganizationEventsParams{WorkOSOrganizationID: link})
		require.NoError(t, err)
	}

	apply(currentLink, "event_300", "organization.updated")
	apply(currentLink, "event_400", "organization.deleted")
	q := orgrepo.New(db)
	before, err := q.GetOrganizationMetadata(ctx, org)
	require.NoError(t, err)
	require.Equal(t, currentLink, before.WorkosID.String)
	tx := testenv.BeginTx(t, ctx, db)
	lifecycleBefore, err := orglifecycle.GetTx(ctx, tx, org)
	require.NoError(t, err)
	require.True(t, lifecycleBefore.SuspensionCauses["workos_deleted"])
	require.NoError(t, tx.Commit(ctx))

	// A recent delivery time and matching external_id do not make the old
	// event fresh. Both created and updated events share the upsert path.
	for _, kind := range []string{"organization.created", "organization.updated"} {
		apply(formerLink, "event_200", kind)
		after, err := q.GetOrganizationMetadata(ctx, org)
		require.NoError(t, err)
		require.Equal(t, before, after)
		tx = testenv.BeginTx(t, ctx, db)
		lifecycleAfter, err := orglifecycle.GetTx(ctx, tx, org)
		require.NoError(t, err)
		require.Equal(t, lifecycleBefore, lifecycleAfter)
		require.NoError(t, tx.Commit(ctx))
	}
}

func TestWorkOSReplacementRequiresExplicitExternalID(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	db := newOrgEventsTestConn(t, "workos_replacement_requires_external_id")
	const formerLink = "org_01HZFORMERLINK"
	const currentLink = "org_01HZCURRENTLINK"
	org := orgid.FromWorkOSID(formerLink)
	seedWorkOSOrganization(t, ctx, db, org, currentLink)
	q := orgrepo.New(db)
	before, err := q.GetOrganizationMetadata(ctx, org)
	require.NoError(t, err)

	// The original creation event can lack external_id, because provisioning
	// writes that field after creating the WorkOS organization. Deriving its
	// local ID must not authorize replacing the account's current link.
	data, err := json.Marshal(map[string]any{"id": formerLink, "name": "Former", "updated_at": "2026-05-06T12:00:00Z"})
	require.NoError(t, err)
	stub := newWorkOSClientWithEvents([][]events.Event{{{ID: "event_500", Event: "organization.created", CreatedAt: time.Now(), Data: data}}})
	activity := activities.NewProcessWorkOSOrganizationEvents(testenv.NewLogger(t), db, stub, cache.NoopCache, nil, testOrganizationIssuerHosts)
	_, err = activity.Do(ctx, activities.ProcessWorkOSOrganizationEventsParams{WorkOSOrganizationID: formerLink})
	require.NoError(t, err)
	after, err := q.GetOrganizationMetadata(ctx, org)
	require.NoError(t, err)
	require.Equal(t, before, after)
}
