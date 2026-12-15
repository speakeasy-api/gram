package access

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	gen "github.com/speakeasy-api/gram/server/gen/access"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/constants"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	telemetryrepo "github.com/speakeasy-api/gram/server/internal/telemetry/repo"
	"github.com/stretchr/testify/require"
)

func TestService_SearchAIDetections_BoundedScopedMetadata(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestAccessService(t)
	ctx, orgID, _ := withUniqueDetectionOrg(t, ctx, ti)
	now := time.Now().UTC()
	// More matches than the search cap; the late target must remain searchable.
	for i := 0; i < 25; i++ {
		category := "assistant"
		if i%2 == 0 {
			category = "harness"
		}
		seedAIDetection(t, ctx, ti, orgID, fmt.Sprintf("search-tool-%02d", i), "serial", "member@example.com", "installed", category, "sensitive-version", now)
	}
	seedAIDetection(t, ctx, ti, "other-"+orgID, "search-tool-other-org", "serial", "member@example.com", "installed", "assistant", "", now)
	result, err := ti.service.SearchAIDetections(ctx, &gen.SearchAIDetectionsPayload{Q: "  SEARCH-tool  "})
	require.NoError(t, err)
	require.Len(t, result.Detections, 20)
	require.Equal(t, "search-tool-00", result.Detections[0].TargetID)
	for i, detection := range result.Detections {
		require.Equal(t, fmt.Sprintf("search-tool-%02d", i), detection.TargetID)
		category := "assistant"
		if i%2 == 0 {
			category = "harness"
		}
		require.Equal(t, category, detection.Category)
	}
	result, err = ti.service.SearchAIDetections(ctx, &gen.SearchAIDetectionsPayload{Q: "search-tool-24"})
	require.NoError(t, err)
	require.Len(t, result.Detections, 1)
	require.Equal(t, "search-tool-24", result.Detections[0].DisplayName)
	require.Equal(t, "harness", result.Detections[0].Category)
	// A known target is found by its catalog name, not just its stored ID.
	seedAIDetection(t, ctx, ti, orgID, "claude-code", "serial", "member@example.com", "installed", "harness", "", now)
	result, err = ti.service.SearchAIDetections(ctx, &gen.SearchAIDetectionsPayload{Q: "Claude Code"})
	require.NoError(t, err)
	require.Len(t, result.Detections, 1)
	require.Equal(t, "claude-code", result.Detections[0].TargetID)
	require.Equal(t, "Claude Code", result.Detections[0].DisplayName)
	// Exact catalog display names rank above more than a cap of ID substrings.
	for i := 0; i < 25; i++ {
		seedAIDetection(t, ctx, ti, orgID, fmt.Sprintf("a-claude code-%02d", i), "serial", "member@example.com", "installed", "assistant", "", now)
	}
	result, err = ti.service.SearchAIDetections(ctx, &gen.SearchAIDetectionsPayload{Q: "cLaUdE cOdE"})
	require.NoError(t, err)
	require.Len(t, result.Detections, 20)
	require.Equal(t, "claude-code", result.Detections[0].TargetID)
	require.Equal(t, "a-claude code-00", result.Detections[1].TargetID)
	seedAIDetection(t, ctx, ti, orgID, "CLAUDE CODE", "serial", "member@example.com", "installed", "assistant", "", now)
	result, err = ti.service.SearchAIDetections(ctx, &gen.SearchAIDetectionsPayload{Q: "cLaUdE cOdE"})
	require.NoError(t, err)
	require.Len(t, result.Detections, 20)
	require.Equal(t, "CLAUDE CODE", result.Detections[0].TargetID)
	require.Equal(t, "claude-code", result.Detections[1].TargetID)
	// Exact IDs must survive the cap despite sorting after many substrings.
	seedAIDetection(t, ctx, ti, orgID, "tool", "serial", "member@example.com", "installed", "assistant", "", now)
	result, err = ti.service.SearchAIDetections(ctx, &gen.SearchAIDetectionsPayload{Q: "TOOL"})
	require.NoError(t, err)
	require.Len(t, result.Detections, 20)
	require.Equal(t, "tool", result.Detections[0].TargetID)
	// One-character queries only return exact IDs/names, never substrings.
	seedAIDetection(t, ctx, ti, orgID, "a", "serial", "member@example.com", "installed", "assistant", "", now)
	result, err = ti.service.SearchAIDetections(ctx, &gen.SearchAIDetectionsPayload{Q: " A "})
	require.NoError(t, err)
	require.Len(t, result.Detections, 1)
	require.Equal(t, "a", result.Detections[0].TargetID)
	seedAIDetection(t, ctx, ti, orgID, "é", "serial", "member@example.com", "installed", "assistant", "", now)
	result, err = ti.service.SearchAIDetections(ctx, &gen.SearchAIDetectionsPayload{Q: "É"})
	require.NoError(t, err)
	require.Len(t, result.Detections, 1)
	require.Equal(t, "é", result.Detections[0].TargetID)
	// The public projection cannot accidentally carry full evidence fields.
	require.Equal(t, 3, reflect.TypeFor[gen.AIDetectionSearchItem]().NumField())
	for _, query := range []string{" ", strings.Repeat("x", 129)} {
		_, err = ti.service.SearchAIDetections(ctx, &gen.SearchAIDetectionsPayload{Q: query})
		require.Error(t, err)
	}
}

func TestService_SearchAIDetections_RequiresAdmin(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestAccessService(t)
	// The ordinary prepared project reader is not a live organization admin.
	ac, _ := contextvalues.GetAuthContext(ctx)
	require.NotNil(t, ac)
	_, err := ti.service.SearchAIDetections(ctx, &gen.SearchAIDetectionsPayload{Q: "cursor"})
	require.Error(t, err)
	// Demo grants never bypass live membership outside the demo organization.
	ctx = withRBACGrants(t, ctx, authz.DemoScopeGrants()...)
	_, err = ti.service.SearchAIDetections(ctx, &gen.SearchAIDetectionsPayload{Q: "cursor"})
	require.Error(t, err)
	// A stale/prepared org-admin grant does not substitute for live membership.
	ctx = withRBACGrants(t, ctx, authz.Grant{Scope: authz.ScopeOrgAdmin, Selector: authz.NewSelector(authz.ScopeOrgAdmin, ac.ActiveOrganizationID)})
	_, err = ti.service.SearchAIDetections(ctx, &gen.SearchAIDetectionsPayload{Q: "cursor"})
	require.Error(t, err)
	_, err = ti.service.SearchAIDetections(context.Background(), &gen.SearchAIDetectionsPayload{Q: "cursor"})
	require.Error(t, err)
}

func TestService_SearchAIDetections_AllowsDemoOrganizationGrants(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestAccessService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	demo := *authCtx
	demo.ActiveOrganizationID = constants.DemoOrganizationID
	ctx = contextvalues.SetAuthContext(ctx, &demo)
	ctx = withRBACGrants(t, ctx, authz.DemoScopeGrants()...)

	_, err := ti.service.SearchAIDetections(ctx, &gen.SearchAIDetectionsPayload{Q: "cursor"})
	require.NoError(t, err)
}

func TestService_SearchAIDetections_CategoryMatchesInventoryDespiteDelayedWrite(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestAccessService(t)
	ctx, orgID, _ := withUniqueDetectionOrg(t, ctx, ti)
	q := telemetryrepo.New(ti.chConn)
	now := time.Now().UTC()
	// The second write arrives later but describes an older sighting on a
	// different storage key. Global argMax(category, updated_at) would choose
	// assistant, while inventory correctly chooses the latest-seen harness.
	for i, row := range []telemetryrepo.UpsertAIDetectionParams{
		{DeviceSerial: "recent-device", Category: "harness", SeenAt: now},
		{DeviceSerial: "delayed-device", Category: "assistant", SeenAt: now.Add(-time.Hour)},
	} {
		row.OrganizationID = orgID
		row.TargetID = "uncatalogued-delayed-tool"
		row.UserEmail = "member@example.com"
		row.Signal = "installed"
		row.UpdatedAt = now.Add(time.Duration(i) * time.Second)
		_, err := q.UpsertAIDetections(ctx, []telemetryrepo.UpsertAIDetectionParams{row})
		require.NoError(t, err)
	}
	inventory, err := q.ListAIDetectionSummaries(ctx, telemetryrepo.ListAIDetectionSummariesParams{
		OrganizationID: orgID,
		TargetID:       "uncatalogued-delayed-tool",
	})
	require.NoError(t, err)
	require.Len(t, inventory, 1)
	result, err := ti.service.SearchAIDetections(ctx, &gen.SearchAIDetectionsPayload{Q: "uncatalogued-delayed-tool"})
	require.NoError(t, err)
	require.Len(t, result.Detections, 1)
	require.Equal(t, "harness", inventory[0].Category)
	require.Equal(t, inventory[0].Category, result.Detections[0].Category)
}
