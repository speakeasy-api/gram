package assistants

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/assistants"
	"github.com/speakeasy-api/gram/server/internal/constants"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/oops"
)

// The service has no authz engine, store or model client, so any step past
// the guard would panic. A clean CodeForbidden proves the refusal comes first.
func TestDemoOrganizationRefusesAssistantWrites(t *testing.T) {
	t.Parallel()
	projectID := uuid.New()
	ctx := contextvalues.SetAuthContext(t.Context(), &contextvalues.AuthContext{
		ActiveOrganizationID: constants.DemoOrganizationID,
		ProjectID:            &projectID,
		UserID:               "demo-visitor",
	})
	s := &Service{}
	assistantID := uuid.NewString()

	for name, call := range map[string]func() error{
		"sendMessage": func() error {
			_, err := s.SendMessage(ctx, &gen.SendMessagePayload{AssistantID: assistantID, Message: "hello"})
			return err
		},
		"interruptTurn": func() error {
			_, err := s.InterruptTurn(ctx, &gen.InterruptTurnPayload{AssistantID: assistantID, ChatID: uuid.NewString()})
			return err
		},
		"inferIntent": func() error {
			_, err := s.InferIntent(ctx, inferIntentPayload())
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var oopsErr *oops.ShareableError
			require.ErrorAs(t, call(), &oopsErr)
			require.Equal(t, oops.CodeForbidden, oopsErr.Code)
		})
	}
}
