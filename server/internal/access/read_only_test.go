package access

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/access"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/constants"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/oops"
)

// asDemoOrganization returns ctx with the same caller acting in the shared
// demo organization.
func asDemoOrganization(t *testing.T, ctx context.Context) context.Context {
	t.Helper()
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	demo := *authCtx
	demo.ActiveOrganizationID = constants.DemoOrganizationID
	return contextvalues.SetAuthContext(ctx, &demo)
}

func requireReadOnlyRefusal(t *testing.T, err error) {
	t.Helper()
	requireOopsCode(t, err, oops.CodeForbidden)
	require.ErrorContains(t, err, "read-only")
}

// Requesting and withdrawing access, and a recipient ending their own grant,
// check no write scope, so the read-only demo organization refuses them.
func TestDemoOrganizationRefusesMemberAccessWrites(t *testing.T) {
	t.Parallel()

	t.Run("request access", func(t *testing.T) {
		t.Parallel()
		ctx, ti, _ := newAccessRequestService(t)

		_, err := ti.service.RequestAccess(asDemoOrganization(t, ctx), &gen.RequestAccessPayload{
			Scope:        string(authz.ScopeChatRead),
			ResourceID:   nil,
			ResourceName: nil,
			Message:      nil,
			SessionToken: nil,
			ApikeyToken:  nil,
		})
		requireReadOnlyRefusal(t, err)
		require.Empty(t, ti.emailSender.Sent(), "no administrator is emailed")
	})

	t.Run("withdraw access request", func(t *testing.T) {
		t.Parallel()
		ctx, ti, _ := newAccessRequestService(t)
		request := requestChatRead(t, ctx, ti).Request

		_, err := ti.service.WithdrawAccessRequest(asDemoOrganization(t, ctx), &gen.WithdrawAccessRequestPayload{SessionToken: nil, ID: request.ID})
		requireReadOnlyRefusal(t, err)
	})

	t.Run("revoke own temporary grant", func(t *testing.T) {
		t.Parallel()
		ctx, ti := newTestAccessService(t)
		authCtx, ok := contextvalues.GetAuthContext(ctx)
		require.True(t, ok)
		grant := createTemporaryGrant(t, ctx, ti, authCtx.UserID, authz.ScopeLogRead, nil)

		_, err := ti.service.RevokeTemporaryGrant(asDemoOrganization(t, ctx), &gen.RevokeTemporaryGrantPayload{SessionToken: nil, ID: grant.ID})
		requireReadOnlyRefusal(t, err)
	})
}
