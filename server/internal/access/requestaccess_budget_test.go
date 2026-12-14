package access

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/access"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/email"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

func TestService_RequestAccess_RefusesAPIKeyCallers(t *testing.T) {
	t.Parallel()

	t.Run("legacy API key refused", func(t *testing.T) {
		t.Parallel()

		ctx, ti, _ := newAccessRequestService(t)
		keyCtx := asLegacyAPIKey(t, ctx)

		res, err := ti.service.RequestAccess(keyCtx, &gen.RequestAccessPayload{
			Scope:        string(authz.ScopeChatRead),
			ResourceID:   nil,
			ResourceName: nil,
			Message:      nil,
			SessionToken: nil,
			ApikeyToken:  nil,
		})
		require.Nil(t, res)
		requireOopsCode(t, err, oops.CodeForbidden)
		require.Empty(t, ti.emailSender.Sent())
	})

	t.Run("principal API key refused", func(t *testing.T) {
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

		res, err := ti.service.RequestAccess(keyCtx, &gen.RequestAccessPayload{
			Scope:        string(authz.ScopeChatRead),
			ResourceID:   nil,
			ResourceName: nil,
			Message:      nil,
			SessionToken: nil,
			ApikeyToken:  nil,
		})
		require.Nil(t, res)
		requireOopsCode(t, err, oops.CodeForbidden)
		require.Empty(t, ti.emailSender.Sent())
	})
}

func TestService_RequestAccess_CapsVaryingResourceIDEmails(t *testing.T) {
	t.Parallel()

	ctx, ti, orgID := newAccessRequestService(t)
	const attempts = 25

	var zeroSentSeen bool
	for range attempts {
		resourceID := seedMCPServer(t, ctx, ti.conn, orgID)
		res, err := ti.service.RequestAccess(ctx, &gen.RequestAccessPayload{
			Scope:        string(authz.ScopeMCPConnect),
			ResourceID:   &resourceID,
			ResourceName: nil,
			Message:      nil,
			SessionToken: nil,
			ApikeyToken:  nil,
		})
		require.NoError(t, err)
		require.NotNil(t, res)
		require.NotNil(t, res.Request)
		if res.SentToCount == 0 {
			zeroSentSeen = true
		}
	}

	require.True(t, zeroSentSeen)
	require.Len(t, ti.emailSender.Sent(), email.DefaultRecipientSendBudgetTokens)
}

func TestService_RequestAccess_EnforcesOrgAndRecipientCaps(t *testing.T) {
	t.Parallel()

	ctx, ti, orgID := newAccessRequestService(t)
	seedConnectedUser(t, ctx, ti.conn, orgID, "local_third_admin", "third-admin@example.com", "Third Admin", "user_third_admin", "membership_third_admin")
	seedRoleAssignment(t, ctx, ti.conn, orgID, "local_third_admin", mockMember("", "membership_third_admin", "user_third_admin", "admin"))

	ti.emailService.WithSendBudget(email.NewSendBudget(ti.redis, email.SendBudgetConfig{
		Namespace:         "test-access-tight-" + uuid.NewString(),
		OrgLimit:          3,
		RecipientLimit:    2,
		Window:            time.Hour,
		IdempotencyWindow: email.DefaultIdempotencyWindow,
		Now:               time.Now,
	}))

	var sentCounts []int
	for range 4 {
		resourceID := seedMCPServer(t, ctx, ti.conn, orgID)
		res, err := ti.service.RequestAccess(ctx, &gen.RequestAccessPayload{
			Scope:        string(authz.ScopeMCPConnect),
			ResourceID:   &resourceID,
			ResourceName: nil,
			Message:      nil,
			SessionToken: nil,
			ApikeyToken:  nil,
		})
		require.NoError(t, err)
		require.NotNil(t, res.Request)
		sentCounts = append(sentCounts, res.SentToCount)
	}

	// First request emails both admins (2/3 org budget), second emails 1 admin
	// (3/3 org budget), and later requests store while sending 0 emails.
	require.Equal(t, []int{2, 1, 0, 0}, sentCounts)
	require.Len(t, ti.emailSender.Sent(), 3)
}

func TestService_RequestAccessFromDevice_RolloutOffSendsNoEmails(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestAccessService(t)
	authCtx := testAccessAuthContext(t, ctx)
	seedConnectedUser(t, ctx, ti.conn, authCtx.ActiveOrganizationID, "local_admin", "admin@example.com", "Admin", "user_admin", "membership_admin")
	seedRole(t, ctx, ti.conn, authCtx.ActiveOrganizationID, mockSystemRole("role_admin", "Admin", "admin"))
	seedRoleAssignment(t, ctx, ti.conn, authCtx.ActiveOrganizationID, "local_admin", mockMember("", "membership_admin", "user_admin", "admin"))

	_, created, err := ti.service.RequestAccessFromDevice(ctx, authCtx, &gen.RequestAccessPayload{
		Scope:        string(authz.ScopeChatRead),
		ResourceID:   nil,
		ResourceName: nil,
		Message:      nil,
		SessionToken: nil,
		ApikeyToken:  nil,
	})
	require.ErrorIs(t, err, ErrAccessRequestsOff)
	require.False(t, created)
	require.Empty(t, ti.emailSender.Sent())
}
