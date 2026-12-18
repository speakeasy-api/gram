package email

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/thirdparty/loops"
)

type captureLoopsClient struct {
	mu       sync.Mutex
	sent     []loops.SendTransactionalInput
	failNext bool
}

var errCaptureSendFailed = errors.New("capture send failed")

func (c *captureLoopsClient) SendTransactional(_ context.Context, input loops.SendTransactionalInput) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.failNext {
		c.failNext = false
		return errCaptureSendFailed
	}
	c.sent = append(c.sent, input)
	return nil
}

func (c *captureLoopsClient) FailNext() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.failNext = true
}

func (c *captureLoopsClient) Sent() []loops.SendTransactionalInput {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]loops.SendTransactionalInput(nil), c.sent...)
}

// testClock is a manually advanced clock for send budget window tests.
type testClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *testClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *testClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

func newBudgetedTestService(t *testing.T, orgCap, recipientCap int) (*Service, *captureLoopsClient) {
	t.Helper()

	svc, captured, _ := newClockedBudgetedTestService(t, orgCap, recipientCap)
	return svc, captured
}

func newClockedBudgetedTestService(t *testing.T, orgCap, recipientCap int) (*Service, *captureLoopsClient, *testClock) {
	t.Helper()

	client, err := infra.NewRedisClient(t, 0)
	require.NoError(t, err)
	captured := &captureLoopsClient{}
	clock := &testClock{now: time.Now()}
	budget := NewSendBudget(client, SendBudgetConfig{
		Namespace:         "test-platform-email-" + uuid.NewString(),
		OrgLimit:          orgCap,
		RecipientLimit:    recipientCap,
		Window:            time.Hour,
		IdempotencyWindow: DefaultIdempotencyWindow,
		Now:               clock.Now,
	})
	svc := NewService(testenv.NewLogger(t), captured, NewTemplateIDs(map[string]string{
		string(TemplateKeyAccessRequest):             "access-request-id",
		string(TemplateKeyTeamInvite):                "team-invite-id",
		string(TemplateKeySetupTaskAssignment):       "setup-task-id",
		string(TemplateKeyTrialEndingSoon):           "trial-ending-id",
		string(TemplateKeyEnterpriseAdminOnboarding): "onboarding-id",
	}), true).WithSendBudget(budget)
	return svc, captured, clock
}

func TestSendBudget_SharedAcrossOrganizationTemplates(t *testing.T) {
	t.Parallel()

	svc, captured := newBudgetedTestService(t, 4, 10)
	ctx := WithOrganization(t.Context(), "org_"+uuid.NewString())

	templates := []Template{
		AccessRequest{RequesterName: "Example User", OrganizationName: "Example Org", ManageAccessLink: "https://example.com/a", PermissionLabel: "Read", PermissionScope: "chat:read"},
		TeamInvite{InviteLink: "https://example.com/i", InviterName: "Admin", InviterEmail: "admin@example.com", OrganizationName: "Example Org"},
		SetupTaskAssignment{AssignerName: "Admin", OrganizationName: "Example Org", TaskTitle: "Task", TaskDescription: "Desc", SetupLink: "https://example.com/s"},
		TeamInvite{InviteLink: "https://example.com/i2", InviterName: "Admin", InviterEmail: "admin@example.com", OrganizationName: "Example Org"},
		AccessRequest{RequesterName: "Example User", OrganizationName: "Example Org", ManageAccessLink: "https://example.com/a2", PermissionLabel: "Read", PermissionScope: "chat:read"},
		SetupTaskAssignment{AssignerName: "Admin", OrganizationName: "Example Org", TaskTitle: "Task 2", TaskDescription: "Desc", SetupLink: "https://example.com/s2"},
	}

	allowed := 0
	suppressed := 0
	for i, tmpl := range templates {
		err := svc.Send(ctx, fmt.Sprintf("user-%d@example.com", i), tmpl)
		if err == nil {
			allowed++
		} else {
			require.ErrorIs(t, err, ErrSendBudgetExceeded)
			suppressed++
		}
	}

	require.Equal(t, 4, allowed)
	require.Equal(t, 2, suppressed)
	require.Len(t, captured.Sent(), 4)
}

func TestSendBudget_EnforcesPerRecipientCapAcrossCaseAndOrganizations(t *testing.T) {
	t.Parallel()

	svc, captured := newBudgetedTestService(t, 10, 2)
	orgA := WithOrganization(t.Context(), "org_"+uuid.NewString())
	orgB := WithOrganization(t.Context(), "org_"+uuid.NewString())
	target := fmt.Sprintf("victim-%s@example.com", uuid.NewString())

	require.NoError(t, svc.Send(orgA, target, TeamInvite{InviteLink: "https://example.com/1"}))
	require.NoError(t, svc.Send(orgB, "  "+target+"  ", AccessRequest{PermissionScope: "chat:read"}))
	require.ErrorIs(t, svc.Send(orgB, "VICTIM-"+target[7:], SetupTaskAssignment{TaskTitle: "Task"}), ErrSendBudgetExceeded)

	// Another recipient in orgB has its own recipient budget.
	require.NoError(t, svc.Send(orgB, fmt.Sprintf("other-%s@example.com", uuid.NewString()), TeamInvite{InviteLink: "https://example.com/2"}))
	require.Len(t, captured.Sent(), 3)
}

func TestSendBudget_ReadsOrganizationFromAuthContext(t *testing.T) {
	t.Parallel()

	svc, captured := newBudgetedTestService(t, 1, 5)
	ctx := contextvalues.SetAuthContext(t.Context(), &contextvalues.AuthContext{
		ActiveOrganizationID: "org_" + uuid.NewString(),
	})

	require.NoError(t, svc.Send(ctx, "one@example.com", TeamInvite{InviteLink: "https://example.com/1"}))
	require.ErrorIs(t, svc.Send(ctx, "two@example.com", TeamInvite{InviteLink: "https://example.com/2"}), ErrSendBudgetExceeded)
	require.Len(t, captured.Sent(), 1)
}

func TestSendBudget_DoesNotThrottleNonBudgetedTemplates(t *testing.T) {
	t.Parallel()

	svc, captured := newBudgetedTestService(t, 1, 1)
	ctx := WithOrganization(t.Context(), "org_"+uuid.NewString())
	recipient := fmt.Sprintf("billing-%s@example.com", uuid.NewString())

	// Exhaust the caller-triggered budget first.
	require.NoError(t, svc.Send(ctx, recipient, TeamInvite{InviteLink: "https://example.com/1"}))
	require.ErrorIs(t, svc.Send(ctx, recipient, TeamInvite{InviteLink: "https://example.com/2"}), ErrSendBudgetExceeded)

	// Operational and billing templates are unaffected.
	require.NoError(t, svc.Send(ctx, recipient, TrialEndingSoon{OrganizationName: "Example Org", TrialEndDate: "2026-12-31", ActionURL: "https://example.com"}))
	require.NoError(t, svc.Send(ctx, recipient, EnterpriseAdminOnboarding{SetupLink: "https://example.com/setup"}))
	require.Len(t, captured.Sent(), 3)
}

func TestSendBudget_FailsClosedWhenMissingOrgOrStoreUnavailable(t *testing.T) {
	t.Parallel()

	t.Run("missing organization context", func(t *testing.T) {
		t.Parallel()

		svc, captured := newBudgetedTestService(t, 10, 10)
		err := svc.Send(t.Context(), "person@example.com", TeamInvite{InviteLink: "https://example.com/1"})
		require.ErrorIs(t, err, ErrSendBudgetExceeded)
		require.Empty(t, captured.Sent())
	})

	t.Run("unavailable redis store", func(t *testing.T) {
		t.Parallel()

		down := redis.NewClient(&redis.Options{
			Addr:        "127.0.0.1:1",
			DialTimeout: 50 * time.Millisecond,
			MaxRetries:  0,
		})
		t.Cleanup(func() { _ = down.Close() })

		captured := &captureLoopsClient{}
		budget := NewSendBudget(down, DefaultSendBudgetConfig())
		svc := NewService(testenv.NewLogger(t), captured, NewTemplateIDs(map[string]string{
			string(TemplateKeyTeamInvite): "team-invite-id",
		}), true).WithSendBudget(budget)

		ctx := WithOrganization(t.Context(), "org_"+uuid.NewString())
		err := svc.Send(ctx, "person@example.com", TeamInvite{InviteLink: "https://example.com/1"})
		require.ErrorIs(t, err, ErrSendBudgetExceeded)
		require.Empty(t, captured.Sent())
	})
}

func TestSendBudget_CountsSendsForTheFullTrailingWindow(t *testing.T) {
	t.Parallel()

	svc, captured, clock := newClockedBudgetedTestService(t, 3, 10)
	ctx := WithOrganization(t.Context(), "org_"+uuid.NewString())
	send := func(i int) error {
		return svc.Send(ctx, fmt.Sprintf("window-%d-%s@example.com", i, uuid.NewString()), TeamInvite{InviteLink: "https://example.com/i"})
	}

	for i := range 3 {
		require.NoError(t, send(i))
	}
	require.ErrorIs(t, send(3), ErrSendBudgetExceeded)

	// A partial window does not restore capacity after a full burst.
	clock.Advance(30 * time.Minute)
	require.ErrorIs(t, send(4), ErrSendBudgetExceeded)
	clock.Advance(29 * time.Minute)
	require.ErrorIs(t, send(5), ErrSendBudgetExceeded)

	// Capacity returns once the burst ages out of the trailing hour.
	clock.Advance(time.Minute + time.Millisecond)
	require.NoError(t, send(6))
	require.Len(t, captured.Sent(), 4)
}

func TestSendBudget_RecipientDenialDoesNotChargeOrganization(t *testing.T) {
	t.Parallel()

	svc, captured := newBudgetedTestService(t, 2, 1)
	orgA := WithOrganization(t.Context(), "org_"+uuid.NewString())
	orgB := WithOrganization(t.Context(), "org_"+uuid.NewString())
	shared := fmt.Sprintf("shared-%s@example.com", uuid.NewString())

	require.NoError(t, svc.Send(orgA, shared, TeamInvite{InviteLink: "https://example.com/1"}))
	require.ErrorIs(t, svc.Send(orgB, shared, TeamInvite{InviteLink: "https://example.com/2"}), ErrSendBudgetExceeded)

	// orgB keeps its full organization allowance after the recipient denial.
	require.NoError(t, svc.Send(orgB, fmt.Sprintf("b1-%s@example.com", uuid.NewString()), TeamInvite{InviteLink: "https://example.com/3"}))
	require.NoError(t, svc.Send(orgB, fmt.Sprintf("b2-%s@example.com", uuid.NewString()), TeamInvite{InviteLink: "https://example.com/4"}))
	require.ErrorIs(t, svc.Send(orgB, fmt.Sprintf("b3-%s@example.com", uuid.NewString()), TeamInvite{InviteLink: "https://example.com/5"}), ErrSendBudgetExceeded)
	require.Len(t, captured.Sent(), 3)
}

func TestSendBudget_IdempotentRepeatsDoNotSpendAllowance(t *testing.T) {
	t.Parallel()

	svc, captured := newBudgetedTestService(t, 10, 2)
	ctx := WithOrganization(t.Context(), "org_"+uuid.NewString())
	recipient := fmt.Sprintf("assignee-%s@example.com", uuid.NewString())
	key := "setup-task:" + uuid.NewString()
	tmpl := SetupTaskAssignment{TaskTitle: "Task", SetupLink: "https://example.com/s"}

	for range 3 {
		require.NoError(t, svc.SendIdempotent(ctx, recipient, key, tmpl))
	}
	require.Len(t, captured.Sent(), 1)

	// One recipient send remains after three deliveries of the same key.
	require.NoError(t, svc.Send(ctx, recipient, TeamInvite{InviteLink: "https://example.com/i"}))
	require.ErrorIs(t, svc.Send(ctx, recipient, TeamInvite{InviteLink: "https://example.com/i2"}), ErrSendBudgetExceeded)
	require.Len(t, captured.Sent(), 2)
}

func TestSendBudget_SuppressedOrFailedIdempotentSendsStayRetryable(t *testing.T) {
	t.Parallel()

	t.Run("budget suppression", func(t *testing.T) {
		t.Parallel()

		svc, captured, clock := newClockedBudgetedTestService(t, 1, 10)
		ctx := WithOrganization(t.Context(), "org_"+uuid.NewString())
		require.NoError(t, svc.Send(ctx, fmt.Sprintf("first-%s@example.com", uuid.NewString()), TeamInvite{InviteLink: "https://example.com/i"}))

		recipient := fmt.Sprintf("assignee-%s@example.com", uuid.NewString())
		key := "setup-task:" + uuid.NewString()
		tmpl := SetupTaskAssignment{TaskTitle: "Task", SetupLink: "https://example.com/s"}
		require.ErrorIs(t, svc.SendIdempotent(ctx, recipient, key, tmpl), ErrSendBudgetExceeded)

		clock.Advance(time.Hour + time.Millisecond)
		require.NoError(t, svc.SendIdempotent(ctx, recipient, key, tmpl))
		require.Len(t, captured.Sent(), 2)
	})

	t.Run("provider failure", func(t *testing.T) {
		t.Parallel()

		svc, captured := newBudgetedTestService(t, 10, 10)
		ctx := WithOrganization(t.Context(), "org_"+uuid.NewString())
		recipient := fmt.Sprintf("assignee-%s@example.com", uuid.NewString())
		key := "setup-task:" + uuid.NewString()
		tmpl := SetupTaskAssignment{TaskTitle: "Task", SetupLink: "https://example.com/s"}

		captured.FailNext()
		require.ErrorIs(t, svc.SendIdempotent(ctx, recipient, key, tmpl), errCaptureSendFailed)
		require.NoError(t, svc.SendIdempotent(ctx, recipient, key, tmpl))
		require.Len(t, captured.Sent(), 1)
		require.Equal(t, key, captured.Sent()[0].IdempotencyKey)
	})
}

func TestSendBudget_ReplayedAdmissionIsNotChargedTwice(t *testing.T) {
	t.Parallel()

	client, err := infra.NewRedisClient(t, 0)
	require.NoError(t, err)
	namespace := "test-replay-" + uuid.NewString()
	keys := []string{
		fmt.Sprintf("emailbudget:%s:org:%s", namespace, uuid.NewString()),
		fmt.Sprintf("emailbudget:%s:recipient:%s", namespace, uuid.NewString()),
	}
	args := []any{time.Now().UnixMilli(), time.Hour.Milliseconds(), 1, 1, "same-member"}

	for range 2 {
		code, err := slidingWindowAllowScript.Run(t.Context(), client, keys, args...).Int()
		require.NoError(t, err)
		require.Zero(t, code)
	}
	for _, key := range keys {
		require.EqualValues(t, 1, client.ZCard(t.Context(), key).Val())
	}
}

// lostSetNXReplyHook stores SET NX values but reports them as not stored, as
// a client sees when the first reply is lost and the retry finds its own key.
type lostSetNXReplyHook struct{}

func (lostSetNXReplyHook) DialHook(next redis.DialHook) redis.DialHook { return next }

func (lostSetNXReplyHook) ProcessHook(next redis.ProcessHook) redis.ProcessHook {
	return func(ctx context.Context, cmd redis.Cmder) error {
		err := next(ctx, cmd)
		if boolCmd, ok := cmd.(*redis.BoolCmd); ok && cmd.Name() == "set" && err == nil {
			boolCmd.SetVal(false)
		}
		return err
	}
}

func (lostSetNXReplyHook) ProcessPipelineHook(next redis.ProcessPipelineHook) redis.ProcessPipelineHook {
	return next
}

func TestSendBudget_ClaimRecognizesOwnReservationAfterLostReply(t *testing.T) {
	t.Parallel()

	client, err := infra.NewRedisClient(t, 0)
	require.NoError(t, err)
	client.AddHook(lostSetNXReplyHook{})
	budget := NewSendBudget(client, SendBudgetConfig{
		Namespace:         "test-claim-replay-" + uuid.NewString(),
		OrgLimit:          10,
		RecipientLimit:    10,
		Window:            time.Hour,
		IdempotencyWindow: DefaultIdempotencyWindow,
		Now:               time.Now,
	})

	claim, skip, err := budget.claimIdempotency(t.Context(), testenv.NewLogger(t), "setup-task:"+uuid.NewString(), SetupTaskAssignment{TaskTitle: "Task"})
	require.NoError(t, err)
	require.False(t, skip)
	require.NotNil(t, claim)
}

func TestSendBudget_SuppressionPrecedesReservation(t *testing.T) {
	t.Parallel()
	ctx, db := newEmailTestDatabase(t)
	const org = "org-budget"
	seedEmailOrganization(t, ctx, db, org)
	budgeted, captured := newBudgetedTestService(t, 1, 1)
	svc := NewService(testenv.NewLogger(t), captured, NewTemplateIDs(map[string]string{string(TemplateKeySetupTaskAssignment): "setup-task-id"}), true, WithEligibility(NewDatabaseEligibility(db))).WithSendBudget(budgeted.budget)
	send := func(key string) error {
		return svc.SendIdempotentForOrganization(ctx, org, "person@example.com", key, SetupTaskAssignment{})
	}
	setEmailSuppression(t, ctx, db, org, true)
	require.ErrorIs(t, send("assignment"), ErrSuppressed)
	require.Empty(t, captured.Sent())
	setEmailSuppression(t, ctx, db, org, false)
	require.NoError(t, send("assignment"))
	require.ErrorIs(t, send("another"), ErrSendBudgetExceeded)
	require.Len(t, captured.Sent(), 1)
}
