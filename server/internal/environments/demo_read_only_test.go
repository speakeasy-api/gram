package environments_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/environments"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/authztest"
	"github.com/speakeasy-api/gram/server/internal/constants"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/oops"
)

// Linking an environment needs only environment:read, which the read-only
// demo grants include, so the links must refuse the demo organization.
func TestEnvironments_DemoOrganizationCannotChangeLinks(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestEnvironmentService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	demo := *authCtx
	demo.ActiveOrganizationID = constants.DemoOrganizationID
	demoCtx := authztest.WithExactGrants(t, contextvalues.SetAuthContext(ctx, &demo), authz.DemoScopeGrants()...)

	writes := map[string]func() error{
		"set source link": func() error {
			return errOf(ti.service.SetSourceEnvironmentLink(demoCtx, &gen.SetSourceEnvironmentLinkPayload{}))
		},
		"delete source link": func() error {
			return ti.service.DeleteSourceEnvironmentLink(demoCtx, &gen.DeleteSourceEnvironmentLinkPayload{})
		},
		"set toolset link": func() error {
			return errOf(ti.service.SetToolsetEnvironmentLink(demoCtx, &gen.SetToolsetEnvironmentLinkPayload{}))
		},
		"delete toolset link": func() error {
			return ti.service.DeleteToolsetEnvironmentLink(demoCtx, &gen.DeleteToolsetEnvironmentLinkPayload{})
		},
	}
	for name, write := range writes {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var oopsErr *oops.ShareableError
			require.ErrorAs(t, write(), &oopsErr)
			require.Equal(t, oops.CodeForbidden, oopsErr.Code)
		})
	}
}

// errOf keeps only the error of a call, so a table of writes can compare
// each one's refusal.
func errOf[T any](_ T, err error) error { return err }
