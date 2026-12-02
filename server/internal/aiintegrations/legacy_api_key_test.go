package aiintegrations

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/ai_integrations"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/oops"
)

// The AI integration config holds provider credentials for the whole
// organization, so every write refuses a legacy API key, which carries no
// grants and may be bound to a single project.
func TestOrgAdminMutations_RefuseLegacyAPIKey(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name string
		call func(context.Context, *Service) error
	}{
		{name: "upsertConfig", call: func(ctx context.Context, s *Service) error {
			_, err := s.UpsertConfig(ctx, &gen.UpsertConfigPayload{Provider: "cursor", APIKey: "not-a-real-key", Enabled: false})
			return err
		}},
		{name: "deleteConfig", call: func(ctx context.Context, s *Service) error {
			return s.DeleteConfig(ctx, &gen.DeleteConfigPayload{Provider: "cursor"})
		}},
		{name: "setScheduleEnabled", call: func(ctx context.Context, s *Service) error {
			_, err := s.SetScheduleEnabled(ctx, &gen.SetScheduleEnabledPayload{Provider: "cursor", Schedule: "usage", Enabled: false})
			return err
		}},
		{name: "retrySchedule", call: func(ctx context.Context, s *Service) error {
			_, err := s.RetrySchedule(ctx, &gen.RetrySchedulePayload{Provider: "cursor", Schedule: "usage"})
			return err
		}},
		{name: "upsertAnthropicInferenceConfig", call: func(ctx context.Context, s *Service) error {
			_, err := s.UpsertAnthropicInferenceConfig(ctx, &gen.UpsertAnthropicInferenceConfigPayload{})
			return err
		}},
		{name: "deleteAnthropicInferenceConfig", call: func(ctx context.Context, s *Service) error {
			return s.DeleteAnthropicInferenceConfig(ctx, &gen.DeleteAnthropicInferenceConfigPayload{})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			ctx, _, service, _ := newInferenceTestService(t)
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
