package usersessions_test

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	consentsgen "github.com/speakeasy-api/gram/server/gen/user_session_consents"
	issuersgen "github.com/speakeasy-api/gram/server/gen/user_session_issuers"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/constants"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/oops"
)

func demoOrganizationContext(t *testing.T, ctx context.Context) context.Context {
	t.Helper()
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	demoAC := *authCtx
	demoAC.ActiveOrganizationID = constants.DemoOrganizationID
	return authz.GrantsToContext(contextvalues.SetAuthContext(ctx, &demoAC), authz.DemoScopeGrants())
}

func TestUserSessions_DemoOrganizationRefusesIssuerAndClientMutations(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	demoCtx := demoOrganizationContext(t, ctx)

	cases := []struct {
		name string
		call func(t *testing.T)
	}{
		{
			name: "CreateUserSessionIssuer",
			call: func(t *testing.T) {
				t.Helper()
				_, err := ti.service.CreateUserSessionIssuer(demoCtx, &issuersgen.CreateUserSessionIssuerPayload{
					SessionToken:         nil,
					ApikeyToken:          nil,
					ProjectSlugInput:     nil,
					Slug:                 "demo-issuer",
					AuthnChallengeMode:   "chain",
					SessionDurationHours: 24,
				})
				requireDemoIssuerForbidden(t, err)
			},
		},
		{
			name: "DeleteUserSessionIssuer",
			call: func(t *testing.T) {
				t.Helper()
				requireDemoIssuerForbidden(t, ti.service.DeleteUserSessionIssuer(demoCtx, &issuersgen.DeleteUserSessionIssuerPayload{
					ID: uuid.NewString(),
				}))
			},
		},
		{
			name: "RevokeUserSessionConsent",
			call: func(t *testing.T) {
				t.Helper()
				requireDemoIssuerForbidden(t, ti.service.RevokeUserSessionConsent(demoCtx, &consentsgen.RevokeUserSessionConsentPayload{
					ID: uuid.NewString(),
				}))
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tc.call(t)
		})
	}
}

func requireDemoIssuerForbidden(t *testing.T, err error) {
	t.Helper()
	var oopsErr *oops.ShareableError
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, oops.CodeForbidden, oopsErr.Code)
	require.ErrorIs(t, err, authz.ErrReadOnlyOrganization)
}
