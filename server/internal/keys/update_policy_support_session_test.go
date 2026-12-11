package keys_test

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/keys"
	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/audit/audittest"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

func TestKeysService_UpdateKeyPolicy_RefusesSupportSession(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestKeysService(t)
	project := keyProject(t, ctx)
	client := seedAuthClient(t, ctx, ti)

	key, err := ti.service.CreateKey(ctx, &gen.CreateKeyPayload{Name: "support-policy" + randstr(6), Scopes: []string{"consumer"},
		PolicyGrants: []*gen.APIKeyPolicyGrant{keyGrant(string(authz.ScopeMCPConnect), authz.ResourceKindMCP, "*", &project)}})
	require.NoError(t, err)

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	support := *authCtx
	support.IsAdmin = true
	support.SupportOrganizationID = authCtx.ActiveOrganizationID
	supportCtx := contextvalues.WithValidatedSupportSession(ctx, &support)

	before, err := audittest.AuditLogCountByAction(ctx, ti.conn, audit.ActionKeyPolicyUpdate)
	require.NoError(t, err)

	updated, err := ti.service.UpdateKeyPolicy(supportCtx, &gen.UpdateKeyPolicyPayload{ID: key.ID, PolicyGrants: []*gen.APIKeyPolicyGrant{
		keyGrant(string(authz.ScopeMCPConnect), authz.ResourceKindMCP, "*", &project),
		keyGrant(string(authz.ScopeMCPAuth), authz.ResourceKindMCPAuthClient, client, nil),
	}})
	require.Nil(t, updated)
	var oopsErr *oops.ShareableError
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, oops.CodeForbidden, oopsErr.Code)

	grants, err := authz.LoadGrants(ctx, ti.conn, key.OrganizationID, []urn.Principal{urn.NewAPIKeyPrincipal(uuid.MustParse(key.ID))})
	require.NoError(t, err)
	require.Len(t, grants, 1)

	after, err := audittest.AuditLogCountByAction(ctx, ti.conn, audit.ActionKeyPolicyUpdate)
	require.NoError(t, err)
	require.Equal(t, before, after)
}
