package dashboards_test

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/dashboards"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/authztest"
	"github.com/speakeasy-api/gram/server/internal/constants"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/dashboards"
	"github.com/speakeasy-api/gram/server/internal/oops"
)

// asDemoVisitor returns the creator's context moved into the shared demo
// organization with only project:read, as a demo session holds.
func asDemoVisitor(t *testing.T, ctx context.Context, ti *testInstance) context.Context {
	t.Helper()

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	copied := *authCtx
	copied.ActiveOrganizationID = constants.DemoOrganizationID
	ctx = contextvalues.SetAuthContext(ctx, &copied)
	return authztest.WithExactGrants(t, ctx, authz.NewGrant(authz.ScopeProjectRead, ti.projectID.String()))
}

func TestDemoOrganizationDashboardsAreReadOnly(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	// The demo visitor is this dashboard's creator, so the creator-may-change
	// rule would admit them anywhere else.
	dashboard, err := ti.service.CreateDashboard(ctx, createPayload("seeded"))
	require.NoError(t, err)
	card := addCard(t, ctx, ti, dashboard.ID, insertWidget(t, ti, "Tool calls", numberQuery, numberChart).ID)
	spare := insertWidget(t, ti, "Tool calls by user", barQuery, barChart)
	listed, err := ti.service.ListDashboards(ctx, &gen.ListDashboardsPayload{SessionToken: nil, ProjectSlugInput: nil})
	require.NoError(t, err)
	require.NotEmpty(t, listed.BuiltIn)
	builtIn := listed.BuiltIn[0].Slug
	demo := asDemoVisitor(t, ctx, ti)

	writes := map[string]func(t *testing.T) error{
		"create": func(t *testing.T) error {
			t.Helper()
			return errOf(ti.service.CreateDashboard(demo, createPayload("new")))
		},
		"update": func(t *testing.T) error {
			t.Helper()
			return errOf(ti.service.UpdateDashboard(demo, &gen.UpdateDashboardPayload{ID: dashboard.ID, Name: "changed", Description: nil, SessionToken: nil, ProjectSlugInput: nil}))
		},
		"save layout": func(t *testing.T) error {
			t.Helper()
			return errOf(ti.service.SaveDashboardLayout(demo, layoutPayload(dashboard.ID, placement(&card.ID, card.WidgetID, 0, 0, 3, 2))))
		},
		"add widget": func(t *testing.T) error {
			t.Helper()
			return errOf(ti.service.AddDashboardWidget(demo, &gen.AddDashboardWidgetPayload{ID: dashboard.ID, WidgetID: spare.ID.String(), SessionToken: nil, ProjectSlugInput: nil}))
		},
		"remove widget": func(t *testing.T) error {
			t.Helper()
			return errOf(ti.service.RemoveDashboardWidget(demo, &gen.RemoveDashboardWidgetPayload{ID: dashboard.ID, PlacementID: card.ID, SessionToken: nil, ProjectSlugInput: nil}))
		},
		"save filters": func(t *testing.T) error {
			t.Helper()
			return errOf(ti.service.SaveDashboardFilters(demo, &gen.SaveDashboardFiltersPayload{ID: dashboard.ID, Filters: &gen.DashboardFilters{Range: nil, Values: map[string][]string{}}, SessionToken: nil, ProjectSlugInput: nil}))
		},
		"edit layout": func(t *testing.T) error {
			t.Helper()
			x := 0
			_, err := inTestTx(t, demo, ti, func(dbtx pgx.Tx) (*gen.Dashboard, error) {
				return ti.service.EditDashboardLayoutInTx(demo, dbtx, dashboard.ID, "", []dashboards.LayoutOperation{{Kind: dashboards.LayoutMoveCard, WidgetID: "", PlacementID: card.ID, X: &x, Y: nil, W: nil, H: nil}})
			})
			return err
		},
		"duplicate": func(t *testing.T) error {
			t.Helper()
			return errOf(ti.service.DuplicateDashboard(demo, &gen.DuplicateDashboardPayload{ID: dashboard.ID, SessionToken: nil, ProjectSlugInput: nil}))
		},
		"duplicate built-in": func(t *testing.T) error {
			t.Helper()
			return errOf(ti.service.DuplicateBuiltInDashboard(demo, &gen.DuplicateBuiltInDashboardPayload{Slug: builtIn, SessionToken: nil, ProjectSlugInput: nil}))
		},
		"delete": func(t *testing.T) error {
			t.Helper()
			return ti.service.DeleteDashboard(demo, &gen.DeleteDashboardPayload{ID: dashboard.ID, SessionToken: nil, ProjectSlugInput: nil})
		},
	}
	for name, write := range writes {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			err := write(t)
			require.Error(t, err)
			requireOopsCode(t, err, oops.CodeForbidden)
		})
	}

	demoListed, err := ti.service.ListDashboards(demo, &gen.ListDashboardsPayload{SessionToken: nil, ProjectSlugInput: nil})
	require.NoError(t, err, "a demo visitor still reads dashboards")
	require.Len(t, demoListed.Dashboards, 1)
	got, err := ti.service.GetDashboard(demo, getPayload(dashboard.ID))
	require.NoError(t, err)
	require.Equal(t, "seeded", got.Name)
	require.Len(t, got.Widgets, 1)
}

// errOf keeps only the error of a call, so a table of writes can compare
// each one's refusal.
func errOf[T any](_ T, err error) error { return err }
