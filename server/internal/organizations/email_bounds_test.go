package organizations_test

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/organizations"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/email"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/thirdparty/loops"
	userrepo "github.com/speakeasy-api/gram/server/internal/users/repo"
)

func TestService_SendInvite_DoesNotAddToAudienceBeforeAcceptance(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestOrganizationsServiceWithEmail(t)
	sent := recordLoopsSends(t, ti.loops)

	_, err := ti.service.SendInvite(ctx, &gen.SendInvitePayload{
		Email: "unaccepted@example.com",
	})
	require.NoError(t, err)

	got := sent()
	require.Len(t, got, 1)
	require.False(t, got[0].AddToAudience)
}

func TestService_SendEnterpriseAdminOnboardingEmail_DoesNotAddToAudienceBeforeAcceptance(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestOrganizationsServiceWithEmail(t)
	sent := recordLoopsSends(t, ti.loops)
	staffCtx := platformAdminContext(t, ctx)

	_, err := ti.service.SendEnterpriseAdminOnboardingEmail(staffCtx, &gen.SendEnterpriseAdminOnboardingEmailPayload{
		Recipients: []string{fmt.Sprintf("onboarding-%s@example.com", uuid.NewString())},
	})
	require.NoError(t, err)

	got := sent()
	require.Len(t, got, 1)
	require.False(t, got[0].AddToAudience)
}

func TestService_SendInvite_RevokeAndReinviteBoundedBySendBudget(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestOrganizationsServiceWithEmail(t)
	sent := recordLoopsSends(t, ti.loops)
	const attempts = 25

	limited := 0
	for range attempts {
		invite, err := ti.service.SendInvite(ctx, &gen.SendInvitePayload{
			Email: "repeat-target@example.com",
		})
		if err != nil {
			// A suppressed invitation email revokes the new invitation and
			// reports the limit, so the next attempt does not conflict with a
			// pending row.
			requireOopsCode(t, err, oops.CodeRateLimitExceeded)
			limited++
			continue
		}
		require.Equal(t, "pending", invite.State)
		require.NoError(t, ti.service.RevokeInvite(ctx, &gen.RevokeInvitePayload{
			InvitationID: invite.ID,
		}))
	}

	require.Len(t, sent(), email.DefaultRecipientSendBudgetTokens)
	require.Equal(t, attempts-email.DefaultRecipientSendBudgetTokens, limited)
}

// Reassigning the same task to the same recipient reuses one timestamp-free
// idempotency key, so the repeat is deduplicated before it reaches the provider
// or spends send budget.
func TestService_UpdateSetupTask_ReassignmentUsesStableIdempotencyKeyWithoutTime(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestOrganizationsServiceWithEmail(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)

	var mu sync.Mutex
	var keys []string
	sent := make(chan struct{}, 2)
	ti.loops.On("SendTransactional", mock.Anything, mock.Anything).Run(func(args mock.Arguments) {
		input, ok := args.Get(1).(loops.SendTransactionalInput)
		if !ok {
			t.Errorf("expected loops.SendTransactionalInput, got %T", args.Get(1))
			return
		}
		mu.Lock()
		keys = append(keys, input.IdempotencyKey)
		mu.Unlock()
		sent <- struct{}{}
	}).Return(nil).Once()

	assign := &gen.UpdateSetupTaskPayload{
		TaskKey:  "configure-policies",
		Assignee: &gen.SetupTaskAssigneeInput{UserID: &authCtx.UserID},
	}
	_, err := ti.service.UpdateSetupTask(ctx, assign)
	require.NoError(t, err)
	waitForAssignmentEmail(t, sent)

	clearAssignee := true
	_, err = ti.service.UpdateSetupTask(ctx, &gen.UpdateSetupTaskPayload{
		TaskKey:       "configure-policies",
		ClearAssignee: &clearAssignee,
	})
	require.NoError(t, err)

	_, err = ti.service.UpdateSetupTask(ctx, assign)
	require.NoError(t, err)
	require.Never(t, func() bool { return len(sent) > 0 }, 500*time.Millisecond, 20*time.Millisecond)

	mu.Lock()
	defer mu.Unlock()
	require.Len(t, keys, 1)
	require.NotEmpty(t, keys[0])
	require.LessOrEqual(t, len(keys[0]), 100)
}

func TestService_SharedSendBudgetCapsInvitesAndSetupTaskReassignments(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestOrganizationsServiceWithEmail(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)

	const orgCap = 4
	ti.emailService.WithSendBudget(email.NewSendBudget(ti.redis, email.SendBudgetConfig{
		Namespace:         "test-org-combined-" + uuid.NewString(),
		OrgLimit:          orgCap,
		RecipientLimit:    10,
		Window:            time.Hour,
		IdempotencyWindow: email.DefaultIdempotencyWindow,
		Now:               time.Now,
	}))
	sent := recordLoopsSends(t, ti.loops)

	// Send 2 invites (uses 2 of 4 org budget).
	for i := range 2 {
		invite, err := ti.service.SendInvite(ctx, &gen.SendInvitePayload{
			Email: fmt.Sprintf("invitee-%d@example.com", i),
		})
		require.NoError(t, err)
		require.Equal(t, "pending", invite.State)
	}

	// Assign 2 distinct setup tasks (uses remaining 2 of 4 org budget).
	for i, taskKey := range []string{"configure-policies", "platform-mcp"} {
		addr := fmt.Sprintf("assignee-%d@example.com", i)
		_, err := ti.service.UpdateSetupTask(ctx, &gen.UpdateSetupTaskPayload{
			TaskKey:  taskKey,
			Assignee: &gen.SetupTaskAssigneeInput{Email: &addr},
		})
		require.NoError(t, err)
	}
	require.EventuallyWithT(t, func(c *assert.CollectT) {
		assert.Len(c, sent(), orgCap)
	}, 2*time.Second, 20*time.Millisecond)

	// Over-budget invitations report the limit and leave no pending
	// invitation behind; setup-task reassignments succeed while the shared
	// budget suppresses their emails.
	for i := range 3 {
		_, err := ti.service.SendInvite(ctx, &gen.SendInvitePayload{
			Email: fmt.Sprintf("over-budget-%d@example.com", i),
		})
		requireOopsCode(t, err, oops.CodeRateLimitExceeded)
	}
	invites, err := ti.service.ListInvites(ctx, &gen.ListInvitesPayload{SessionToken: nil})
	require.NoError(t, err)
	for _, invite := range invites.Invitations {
		require.NotContains(t, invite.Email, "over-budget-")
	}
	for i := range 3 {
		addr := fmt.Sprintf("over-budget-assignee-%d@example.com", i)
		_, err := ti.service.UpdateSetupTask(ctx, &gen.UpdateSetupTaskPayload{
			TaskKey:  "distribute-servers",
			Assignee: &gen.SetupTaskAssigneeInput{Email: &addr},
		})
		require.NoError(t, err)
	}
	// An access-request email for the same organization is also suppressed.
	err = ti.emailService.Send(email.WithOrganization(ctx, authCtx.ActiveOrganizationID), "admin@example.com", email.AccessRequest{
		RequesterName:    "Example User",
		OrganizationName: "Example Organization",
		ManageAccessLink: "https://example.com/access",
		PermissionLabel:  "Read",
		PermissionScope:  "chat:read",
	})
	require.ErrorIs(t, err, email.ErrSendBudgetExceeded)

	require.Len(t, sent(), orgCap)
}

func TestService_AcceptInvitation_AddsInviteeToAudienceAfterAcceptance(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestOrganizationsServiceWithEmail(t)
	sent := recordLoopsSends(t, ti.loops)
	audience := &captureAudienceClient{}
	ti.emailService.WithContacts(audience)

	inviteeEmail := fmt.Sprintf("acceptee-%s@example.com", uuid.NewString())
	invite, err := ti.service.SendInvite(ctx, &gen.SendInvitePayload{
		Email: inviteeEmail,
	})
	require.NoError(t, err)
	require.Len(t, sent(), 1)
	require.False(t, sent()[0].AddToAudience)
	require.Empty(t, audience.Updated(), "sending an invite must not enroll the invitee in the audience")

	inviteeUserID := "user_local_" + uuid.NewString()
	_, err = userrepo.New(ti.conn).UpsertUser(ctx, userrepo.UpsertUserParams{
		ID:          inviteeUserID,
		Email:       inviteeEmail,
		DisplayName: "Accepted User",
		PhotoUrl:    conv.ToPGText(""),
		Admin:       false,
	})
	require.NoError(t, err)
	require.NoError(t, userrepo.New(ti.conn).OverwriteUserWorkosID(ctx, userrepo.OverwriteUserWorkosIDParams{
		ID:       inviteeUserID,
		WorkosID: conv.ToPGText("user_01WORKOS_ACCEPTEE"),
	}))

	accepted, err := ti.service.AcceptPendingInvitationForUser(ctx, inviteeUserID, inviteeEmail, "", invite.ID)
	require.NoError(t, err)
	require.Equal(t, invite.ID, accepted.ID)

	updated := audience.Updated()
	require.Len(t, updated, 1)
	require.Equal(t, inviteeEmail, updated[0].Email)
	require.Equal(t, inviteeUserID, updated[0].UserID)
}

func TestService_SendInvite_RevokesUndeliveredInviteWhenRequestIsCanceled(t *testing.T) {
	t.Parallel()

	baseCtx, ti := newTestOrganizationsServiceWithEmail(t)
	ctx, cancel := context.WithCancel(baseCtx)
	defer cancel()

	// The request is canceled while its invitation email is being sent, after
	// the invitation row is committed.
	ti.loops.On("SendTransactional", mock.Anything, mock.Anything).Run(func(mock.Arguments) {
		cancel()
	}).Return(errors.New("provider unavailable")).Once()
	sent := recordLoopsSends(t, ti.loops)

	const invitee = "canceled-invite@example.com"
	_, err := ti.service.SendInvite(ctx, &gen.SendInvitePayload{Email: invitee})
	require.Error(t, err)

	invite, err := ti.service.SendInvite(baseCtx, &gen.SendInvitePayload{Email: invitee})
	require.NoError(t, err)
	require.Equal(t, "pending", invite.State)
	require.Len(t, sent(), 1)
}
