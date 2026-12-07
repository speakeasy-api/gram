package authz_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/constants"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/oops"
)

func TestRequireWritable(t *testing.T) {
	t.Parallel()

	require.NoError(t, authz.RequireWritable(t.Context()), "a request with no auth context is not read-only")

	ordinary := contextvalues.SetAuthContext(t.Context(), &contextvalues.AuthContext{ActiveOrganizationID: "org_ordinary"})
	require.NoError(t, authz.RequireWritable(ordinary))

	demo := contextvalues.SetAuthContext(t.Context(), &contextvalues.AuthContext{ActiveOrganizationID: constants.DemoOrganizationID, IsAdmin: true})
	err := authz.RequireWritable(demo)
	var oopsErr *oops.ShareableError
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, oops.CodeForbidden, oopsErr.Code)
	require.ErrorIs(t, err, authz.ErrReadOnlyOrganization)
}
