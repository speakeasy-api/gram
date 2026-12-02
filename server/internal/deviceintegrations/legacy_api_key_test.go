package deviceintegrations

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/device_integrations"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/authztest"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/thirdparty/workos"
)

// newAuthorizationTestService builds the service as far as authorization
// needs, with a session context that holds org:admin.
func newAuthorizationTestService(t *testing.T) (context.Context, *Service) {
	t.Helper()

	ctx, conn, store, orgID := newStoreTestDB(t)
	logger := testenv.NewLogger(t)
	engine := authz.NewEngine(logger, conn, authztest.ChallengeLoggingAlwaysDisabled, workos.NewStubClient())
	service := &Service{logger: logger, db: conn, authz: engine, store: store}
	ctx = contextvalues.SetAuthContext(ctx, &contextvalues.AuthContext{ActiveOrganizationID: orgID, UserID: "user_device_test", SessionID: conv.PtrEmpty("test_session"), AccountType: "enterprise"})
	ctx = authz.GrantsToContext(ctx, []authz.Grant{authz.NewGrant(authz.ScopeOrgAdmin, orgID)})

	return ctx, service
}

var orgAdminMutations = []struct {
	name string
	call func(context.Context, *Service) error
}{
	{name: "upsertConfig", call: func(ctx context.Context, s *Service) error {
		_, err := s.UpsertConfig(ctx, &gen.UpsertConfigPayload{Provider: "no-such-provider", Enabled: false})
		return err
	}},
	{name: "deleteConfig", call: func(ctx context.Context, s *Service) error {
		return s.DeleteConfig(ctx, &gen.DeleteConfigPayload{Provider: "no-such-provider"})
	}},
	{name: "setScheduleEnabled", call: func(ctx context.Context, s *Service) error {
		_, err := s.SetScheduleEnabled(ctx, &gen.SetScheduleEnabledPayload{Provider: "no-such-provider", Schedule: "inventory", Enabled: false})
		return err
	}},
	{name: "retrySchedule", call: func(ctx context.Context, s *Service) error {
		_, err := s.RetrySchedule(ctx, &gen.RetrySchedulePayload{Provider: "no-such-provider", Schedule: "inventory"})
		return err
	}},
}

// The device integration config holds provider credentials for the whole
// organization, so every write refuses a legacy API key, which carries no
// grants and may be bound to a single project.
func TestOrgAdminMutations_RefuseLegacyAPIKey(t *testing.T) {
	t.Parallel()

	for _, tc := range orgAdminMutations {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			ctx, service := newAuthorizationTestService(t)
			authCtx, ok := contextvalues.GetAuthContext(ctx)
			require.True(t, ok)
			keyed := *authCtx
			keyed.APIKeyID = uuid.NewString()
			keyed.APIKeyScopes = []string{"producer"}
			keyed.SessionID = nil

			err := tc.call(contextvalues.WithLegacyAPIKeyAuthorization(ctx, &keyed), service)
			var oopsErr *oops.ShareableError
			require.ErrorAs(t, err, &oopsErr)
			require.Equal(t, oops.CodeForbidden, oopsErr.Code)
		})
	}
}

// A session admin passes authorization on the same calls: each one gets as
// far as rejecting the unknown provider.
func TestOrgAdminMutations_AdmitSessionAdmin(t *testing.T) {
	t.Parallel()

	for _, tc := range orgAdminMutations {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			ctx, service := newAuthorizationTestService(t)

			err := tc.call(ctx, service)
			var oopsErr *oops.ShareableError
			require.ErrorAs(t, err, &oopsErr)
			require.NotEqual(t, oops.CodeForbidden, oopsErr.Code)
			require.NotEqual(t, oops.CodeUnauthorized, oopsErr.Code)
		})
	}
}
