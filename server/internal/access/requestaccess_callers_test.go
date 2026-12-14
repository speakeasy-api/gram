package access

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/access"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

func chatReadRequestPayload() *gen.RequestAccessPayload {
	return &gen.RequestAccessPayload{
		Scope:        string(authz.ScopeChatRead),
		ResourceID:   nil,
		ResourceName: nil,
		Message:      nil,
		SessionToken: nil,
		ApikeyToken:  nil,
	}
}

// TestService_RequestAccess_CallerMatrix pins which callers can file an access
// request and email administrators. The dashboard's signed-in session and the
// device agent's verified per-user key file requests; OAuth clients (including
// Platform MCP connections), assistants, and non-user actors receive 403.
func TestService_RequestAccess_CallerMatrix(t *testing.T) {
	t.Parallel()

	refused := map[string]func(t *testing.T, ctx context.Context) context.Context{
		"oauth client acting for the signed-in user": func(t *testing.T, ctx context.Context) context.Context {
			t.Helper()
			return contextvalues.SetOAuthClientID(ctx, "client_"+uuid.NewString())
		},
		"assistant principal": func(t *testing.T, ctx context.Context) context.Context {
			t.Helper()
			return contextvalues.SetAssistantPrincipal(ctx, contextvalues.AssistantPrincipal{AssistantID: uuid.New(), ThreadID: uuid.New()})
		},
		"agent actor": func(t *testing.T, ctx context.Context) context.Context {
			t.Helper()
			authCtx := testAccessAuthContext(t, ctx)
			return contextvalues.WithAuthenticatedActor(ctx, authCtx, urn.NewPrincipal(urn.PrincipalTypeAgent, uuid.NewString()))
		},
	}
	for name, asCaller := range refused {
		t.Run(name+" refused", func(t *testing.T) {
			t.Parallel()

			ctx, ti, _ := newAccessRequestService(t)
			res, err := ti.service.RequestAccess(asCaller(t, ctx), chatReadRequestPayload())
			require.Nil(t, res)
			requireOopsCode(t, err, oops.CodeForbidden)
			require.Empty(t, ti.emailSender.Sent())
		})
	}

	t.Run("signed-in session files and notifies", func(t *testing.T) {
		t.Parallel()

		ctx, ti, _ := newAccessRequestService(t)
		res, err := ti.service.RequestAccess(ctx, chatReadRequestPayload())
		require.NoError(t, err)
		require.NotNil(t, res.Request)
		require.Positive(t, res.SentToCount)
		require.Len(t, ti.emailSender.Sent(), res.SentToCount)
	})

	t.Run("device agent per-user key files and notifies", func(t *testing.T) {
		t.Parallel()

		ctx, ti, _ := newAccessRequestService(t)
		authCtx := testAccessAuthContext(t, ctx)
		keyAuth := *authCtx
		keyAuth.APIKeyID = uuid.NewString()
		keyAuth.SessionID = nil
		keyCtx := contextvalues.WithPrincipalAPIKeyAuthorization(
			ctx,
			&keyAuth,
			urn.NewPrincipal(urn.PrincipalTypeUser, authCtx.UserID),
			contextvalues.PrincipalCredential{AuthorizerUserID: authCtx.UserID},
		)

		request, created, err := ti.service.RequestAccessFromDevice(keyCtx, &keyAuth, chatReadRequestPayload())
		require.NoError(t, err)
		require.True(t, created)
		require.NotNil(t, request.Request)
		require.NotEmpty(t, ti.emailSender.Sent())
	})
}
