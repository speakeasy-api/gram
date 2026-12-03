package widgets_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/widgets"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/authztest"
	"github.com/speakeasy-api/gram/server/internal/constants"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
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

func TestDemoOrganizationWidgetsAreReadOnly(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	// The demo visitor is this widget's creator, so the creator-may-change
	// rule would admit them anywhere else.
	created, err := ti.service.CreateWidget(ctx, createPayload("seeded", validQuery(), barChart()))
	require.NoError(t, err)
	demo := asDemoVisitor(t, ctx, ti)

	writes := map[string]func() error{
		"create": func() error {
			return errOf(ti.service.CreateWidget(demo, createPayload("new", validQuery(), barChart())))
		},
		"duplicate": func() error {
			return errOf(ti.service.DuplicateWidget(demo, &gen.DuplicateWidgetPayload{ID: created.ID, SessionToken: nil, ProjectSlugInput: nil}))
		},
		"update": func() error {
			return errOf(ti.service.UpdateWidget(demo, &gen.UpdateWidgetPayload{ID: created.ID, Name: "changed", Description: nil, Dataset: "tool_calls", Query: validQuery(), Visualization: barChart(), SessionToken: nil, ProjectSlugInput: nil}))
		},
		"delete": func() error {
			return ti.service.DeleteWidget(demo, &gen.DeleteWidgetPayload{ID: created.ID, SessionToken: nil, ProjectSlugInput: nil})
		},
		"authorize": func() error {
			return errOf(ti.service.Authorize(demo))
		},
		"authorize change": func() error {
			return errOf(ti.service.AuthorizeChange(demo, created.ID))
		},
		"read for change": func() error {
			return errOf(ti.service.ReadForChange(demo, created.ID))
		},
	}
	for name, write := range writes {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			err := write()
			require.Error(t, err)
			requireOopsCode(t, err, oops.CodeForbidden)
		})
	}

	listed, err := ti.service.ListWidgets(demo, &gen.ListWidgetsPayload{SessionToken: nil, ProjectSlugInput: nil})
	require.NoError(t, err, "a demo visitor still reads widgets")
	require.Len(t, listed.Widgets, 1)
	got, err := ti.service.GetWidget(demo, &gen.GetWidgetPayload{ID: created.ID, SessionToken: nil, ProjectSlugInput: nil})
	require.NoError(t, err)
	require.Equal(t, "seeded", got.Name)
}

// errOf keeps only the error of a call, so a table of writes can compare
// each one's refusal.
func errOf[T any](_ T, err error) error { return err }
