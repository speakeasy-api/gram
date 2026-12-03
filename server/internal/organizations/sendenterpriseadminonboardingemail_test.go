package organizations_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	goahttp "goa.design/goa/v3/http"

	mockidp "github.com/speakeasy-api/gram/dev-idp/pkg/testidp"
	gen "github.com/speakeasy-api/gram/server/gen/organizations"
	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/auth/sessions"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/authztest"
	"github.com/speakeasy-api/gram/server/internal/cache"
	"github.com/speakeasy-api/gram/server/internal/constants"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/email"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/organizations"
	orgrepo "github.com/speakeasy-api/gram/server/internal/organizations/repo"
	"github.com/speakeasy-api/gram/server/internal/productfeatures"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/thirdparty/loops"
	"github.com/speakeasy-api/gram/server/internal/thirdparty/resend"
	thirdpartyworkos "github.com/speakeasy-api/gram/server/internal/thirdparty/workos"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

func recordLoopsSends(t *testing.T, loopsMock *MockLoopsClient) func() []loops.SendTransactionalInput {
	t.Helper()

	var mu sync.Mutex
	var sent []loops.SendTransactionalInput
	loopsMock.On("SendTransactional", mock.Anything, mock.Anything).Run(func(args mock.Arguments) {
		input, ok := args.Get(1).(loops.SendTransactionalInput)
		if !ok {
			t.Errorf("expected loops.SendTransactionalInput, got %T", args.Get(1))
			return
		}
		mu.Lock()
		sent = append(sent, input)
		mu.Unlock()
	}).Return(nil).Maybe()

	return func() []loops.SendTransactionalInput {
		mu.Lock()
		defer mu.Unlock()
		return append([]loops.SendTransactionalInput(nil), sent...)
	}
}

func platformAdminContext(t *testing.T, ctx context.Context) context.Context {
	t.Helper()

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)

	adminAuth := *authCtx
	adminAuth.IsAdmin = true
	return contextvalues.SetAuthContext(ctx, &adminAuth)
}

func TestService_SendEnterpriseAdminOnboardingEmail_RequiresPlatformAdmin(t *testing.T) {
	t.Parallel()

	t.Run("non-staff organization admin refused", func(t *testing.T) {
		t.Parallel()

		ctx, ti := newTestOrganizationsServiceWithEmail(t)
		sent := recordLoopsSends(t, ti.loops)

		res, err := ti.service.SendEnterpriseAdminOnboardingEmail(ctx, &gen.SendEnterpriseAdminOnboardingEmailPayload{
			Recipients: []string{"target@example.com"},
		})
		require.Nil(t, res)
		requireOopsCode(t, err, oops.CodeForbidden)
		require.Empty(t, sent())
	})

	t.Run("non-staff organization admin refused over HTTP endpoint", func(t *testing.T) {
		t.Parallel()

		ctx, ti := newTestOrganizationsServiceWithEmail(t)
		sent := recordLoopsSends(t, ti.loops)

		authCtx, ok := contextvalues.GetAuthContext(ctx)
		require.True(t, ok)
		require.NotNil(t, authCtx.SessionID)
		require.NoError(t, authz.NewProvisioner(ti.conn).ProvisionOrganizationAdmin(ctx, authCtx.ActiveOrganizationID, authz.InitialOrganizationAdmin{
			UserID:             authCtx.UserID,
			WorkOSUserID:       testAuthUserWorkOSID,
			WorkOSMembershipID: "om_test_admin",
		}))

		mux := goahttp.NewMuxer()
		organizations.Attach(mux, ti.service)

		body, err := json.Marshal(map[string]any{
			"recipients": []string{"target@example.com"},
		})
		require.NoError(t, err)

		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/rpc/organizations.sendEnterpriseAdminOnboardingEmail", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set(constants.SessionHeader, *authCtx.SessionID)

		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)

		require.Equal(t, http.StatusForbidden, rec.Code)
		require.Empty(t, sent())
	})

	t.Run("demo organization visitor refused", func(t *testing.T) {
		t.Parallel()

		ctx, ti := newTestOrganizationsServiceWithEmail(t)
		sent := recordLoopsSends(t, ti.loops)

		require.NoError(t, orgrepo.New(ti.conn).CreateOrganizationMetadata(ctx, orgrepo.CreateOrganizationMetadataParams{
			ID:   constants.DemoOrganizationID,
			Name: "Demo Organization",
			Slug: "demo-organization",
		}))

		authCtx, ok := contextvalues.GetAuthContext(ctx)
		require.True(t, ok)

		demoAuth := *authCtx
		demoAuth.ActiveOrganizationID = constants.DemoOrganizationID
		demoAuth.IsAdmin = false
		demoCtx := contextvalues.SetAuthContext(ctx, &demoAuth)
		demoCtx = authz.GrantsToContext(demoCtx, authz.DemoScopeGrants())

		res, err := ti.service.SendEnterpriseAdminOnboardingEmail(demoCtx, &gen.SendEnterpriseAdminOnboardingEmailPayload{
			Recipients: []string{"target@example.com"},
		})
		require.Nil(t, res)
		requireOopsCode(t, err, oops.CodeForbidden)
		require.Empty(t, sent())
	})

	t.Run("demo organization refused for platform admin", func(t *testing.T) {
		t.Parallel()

		ctx, ti := newTestOrganizationsServiceWithEmail(t)
		sent := recordLoopsSends(t, ti.loops)

		require.NoError(t, orgrepo.New(ti.conn).CreateOrganizationMetadata(ctx, orgrepo.CreateOrganizationMetadataParams{
			ID:   constants.DemoOrganizationID,
			Name: "Demo Organization",
			Slug: "demo-organization",
		}))

		authCtx, ok := contextvalues.GetAuthContext(ctx)
		require.True(t, ok)

		demoStaffAuth := *authCtx
		demoStaffAuth.ActiveOrganizationID = constants.DemoOrganizationID
		demoStaffAuth.IsAdmin = true
		demoStaffCtx := contextvalues.SetAuthContext(ctx, &demoStaffAuth)
		demoStaffCtx = authz.GrantsToContext(demoStaffCtx, authz.DemoScopeGrants())

		res, err := ti.service.SendEnterpriseAdminOnboardingEmail(demoStaffCtx, &gen.SendEnterpriseAdminOnboardingEmailPayload{
			Recipients: []string{"target@example.com"},
		})
		require.Nil(t, res)
		requireOopsCode(t, err, oops.CodeForbidden)
		require.Empty(t, sent())
	})

	t.Run("unauthenticated caller refused", func(t *testing.T) {
		t.Parallel()

		_, ti := newTestOrganizationsServiceWithEmail(t)
		sent := recordLoopsSends(t, ti.loops)

		res, err := ti.service.SendEnterpriseAdminOnboardingEmail(t.Context(), &gen.SendEnterpriseAdminOnboardingEmailPayload{
			Recipients: []string{"target@example.com"},
		})
		require.Nil(t, res)
		requireOopsCode(t, err, oops.CodeUnauthorized)
		require.Empty(t, sent())
	})
}

func TestService_SendEnterpriseAdminOnboardingEmail_RefusesAPIKeyAndImpersonatedUser(t *testing.T) {
	t.Parallel()

	t.Run("legacy API key refused", func(t *testing.T) {
		t.Parallel()

		ctx, ti := newTestOrganizationsServiceWithEmail(t)
		sent := recordLoopsSends(t, ti.loops)

		authCtx, ok := contextvalues.GetAuthContext(ctx)
		require.True(t, ok)

		keyAuth := *authCtx
		keyAuth.APIKeyID = uuid.NewString()
		keyAuth.APIKeyScopes = []string{"producer", "consumer"}
		keyAuth.SessionID = nil
		keyCtx := contextvalues.WithLegacyAPIKeyAuthorization(t.Context(), &keyAuth)

		res, err := ti.service.SendEnterpriseAdminOnboardingEmail(keyCtx, &gen.SendEnterpriseAdminOnboardingEmailPayload{
			Recipients: []string{"target@example.com"},
		})
		require.Nil(t, res)
		requireOopsCode(t, err, oops.CodeForbidden)
		require.Empty(t, sent())
	})

	t.Run("principal API key refused even with admin flag", func(t *testing.T) {
		t.Parallel()

		ctx, ti := newTestOrganizationsServiceWithEmail(t)
		sent := recordLoopsSends(t, ti.loops)

		authCtx, ok := contextvalues.GetAuthContext(ctx)
		require.True(t, ok)

		keyAuth := *authCtx
		keyAuth.IsAdmin = true
		keyAuth.APIKeyID = uuid.NewString()
		keyAuth.SessionID = nil
		keyCtx := contextvalues.WithPrincipalAPIKeyAuthorization(
			t.Context(),
			&keyAuth,
			urn.NewPrincipal(urn.PrincipalTypeUser, authCtx.UserID),
			contextvalues.PrincipalCredential{AuthorizerUserID: authCtx.UserID},
		)
		keyCtx = authztest.WithAdminGrants(keyCtx)

		res, err := ti.service.SendEnterpriseAdminOnboardingEmail(keyCtx, &gen.SendEnterpriseAdminOnboardingEmailPayload{
			Recipients: []string{"target@example.com"},
		})
		require.Nil(t, res)
		requireOopsCode(t, err, oops.CodeForbidden)
		require.Empty(t, sent())
	})

	t.Run("impersonated user session refused", func(t *testing.T) {
		t.Parallel()

		ctx, ti := newTestOrganizationsServiceWithEmail(t)
		sent := recordLoopsSends(t, ti.loops)

		authCtx, ok := contextvalues.GetAuthContext(ctx)
		require.True(t, ok)

		sessionID := uuid.NewString()
		require.NoError(t, ti.sessionManager.StoreSession(ctx, sessions.Session{
			SessionID:            sessionID,
			UserID:               mockidp.MockUserID,
			ActiveOrganizationID: authCtx.ActiveOrganizationID,
			ImpersonatorEmail:    "staff@example.com",
		}))
		impersonatedCtx, err := ti.sessionManager.Authenticate(ctx, sessionID)
		require.NoError(t, err)
		impersonatedCtx = authztest.WithAdminGrants(impersonatedCtx)

		res, err := ti.service.SendEnterpriseAdminOnboardingEmail(impersonatedCtx, &gen.SendEnterpriseAdminOnboardingEmailPayload{
			Recipients: []string{"target@example.com"},
		})
		require.Nil(t, res)
		requireOopsCode(t, err, oops.CodeForbidden)
		require.Empty(t, sent())
	})
}

func TestService_SendEnterpriseAdminOnboardingEmail_StaffAndSupportSessionSucceed(t *testing.T) {
	t.Parallel()

	t.Run("platform admin succeeds", func(t *testing.T) {
		t.Parallel()

		ctx, ti := newTestOrganizationsServiceWithEmail(t)
		sent := recordLoopsSends(t, ti.loops)
		staffCtx := platformAdminContext(t, ctx)
		recipient := fmt.Sprintf("staff-admin-%s@example.com", uuid.NewString())

		res, err := ti.service.SendEnterpriseAdminOnboardingEmail(staffCtx, &gen.SendEnterpriseAdminOnboardingEmailPayload{
			Recipients: []string{recipient},
		})
		require.NoError(t, err)
		require.Equal(t, 1, res.SentCount)
		require.Contains(t, res.SetupLink, "/setup")

		got := sent()
		require.Len(t, got, 1)
		require.Equal(t, "enterprise-admin-onboarding-test-id", got[0].TransactionalID)
		require.Equal(t, recipient, got[0].Email)
		require.Equal(t, map[string]string{"setup_link": res.SetupLink}, got[0].DataVariables)
		require.True(t, got[0].AddToAudience)
		require.NotEmpty(t, got[0].IdempotencyKey)
		require.LessOrEqual(t, len(got[0].IdempotencyKey), 100)
	})

	t.Run("validated support session succeeds for target organization", func(t *testing.T) {
		t.Parallel()

		ctx, ti := newTestOrganizationsServiceWithEmail(t)
		sent := recordLoopsSends(t, ti.loops)

		authCtx, ok := contextvalues.GetAuthContext(ctx)
		require.True(t, ok)

		supportAuth := *authCtx
		supportAuth.IsAdmin = true
		supportAuth.SupportOrganizationID = authCtx.ActiveOrganizationID
		supportCtx := contextvalues.WithValidatedSupportSession(ctx, &supportAuth)
		recipient := fmt.Sprintf("support-admin-%s@example.com", uuid.NewString())

		res, err := ti.service.SendEnterpriseAdminOnboardingEmail(supportCtx, &gen.SendEnterpriseAdminOnboardingEmailPayload{
			Recipients: []string{recipient},
		})
		require.NoError(t, err)
		require.Equal(t, 1, res.SentCount)
		require.Len(t, sent(), 1)
	})
}

func TestService_SendEnterpriseAdminOnboardingEmail_BoundsRecipientsAndDeduplicates(t *testing.T) {
	t.Parallel()

	t.Run("over-long recipient list rejected with zero sends", func(t *testing.T) {
		t.Parallel()

		ctx, ti := newTestOrganizationsServiceWithEmail(t)
		sent := recordLoopsSends(t, ti.loops)
		staffCtx := platformAdminContext(t, ctx)

		tooMany := make([]string, 26)
		for i := range tooMany {
			tooMany[i] = fmt.Sprintf("admin-%d@example.com", i)
		}

		res, err := ti.service.SendEnterpriseAdminOnboardingEmail(staffCtx, &gen.SendEnterpriseAdminOnboardingEmailPayload{
			Recipients: tooMany,
		})
		require.Nil(t, res)
		requireOopsCode(t, err, oops.CodeBadRequest)
		require.Empty(t, sent())
	})

	t.Run("address validation accepts valid addresses and rejects invalid batches with zero sends", func(t *testing.T) {
		t.Parallel()

		overlongMailbox := strings.Repeat("a", 64) + "@" + strings.Repeat("b", 63) + "." + strings.Repeat("c", 63) + "." + strings.Repeat("d", 62)
		cases := []struct {
			name       string
			recipients []string
			wantEmail  string
			wantErr    bool
		}{
			{name: "plain address accepted", recipients: []string{"valid-plain@example.com"}, wantEmail: "valid-plain@example.com"},
			{name: "trimmed mixed-case address accepted", recipients: []string{"  Valid.Mixed+Tag@Sub.Example.COM  "}, wantEmail: "valid.mixed+tag@sub.example.com"},
			{name: "64-byte local part accepted", recipients: []string{strings.Repeat("a", 64) + "@example.com"}, wantEmail: strings.Repeat("a", 64) + "@example.com"},
			{name: "empty list refused", recipients: []string{}, wantErr: true},
			{name: "whitespace-only entry refused", recipients: []string{"   "}, wantErr: true},
			{name: "missing domain refused after valid recipient", recipients: []string{"alice@example.com", "not-an-email"}, wantErr: true},
			{name: "display name refused after valid recipient", recipients: []string{"alice@example.com", "Alice <alice@example.com>"}, wantErr: true},
			{name: "comment refused after valid recipient", recipients: []string{"alice@example.com", "alice@example.com (comment)"}, wantErr: true},
			{name: "bare hostname refused after valid recipient", recipients: []string{"alice@example.com", "user@localhost"}, wantErr: true},
			{name: "empty domain label refused after valid recipient", recipients: []string{"alice@example.com", "user@example..com"}, wantErr: true},
			{name: "65-byte local part refused after valid recipient", recipients: []string{"alice@example.com", strings.Repeat("a", 65) + "@example.com"}, wantErr: true},
			{name: "64-byte domain label refused after valid recipient", recipients: []string{"alice@example.com", "user@" + strings.Repeat("b", 64) + ".com"}, wantErr: true},
			{name: "255-byte mailbox refused after valid recipient", recipients: []string{"alice@example.com", overlongMailbox}, wantErr: true},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()

				ctx, ti := newTestOrganizationsServiceWithEmail(t)
				sent := recordLoopsSends(t, ti.loops)
				staffCtx := platformAdminContext(t, ctx)

				recipients := tc.recipients
				wantEmail := tc.wantEmail
				if !tc.wantErr {
					// Make accepted test recipients unique across parallel runs sharing Redis.
					local, domain, ok := strings.Cut(tc.wantEmail, "@")
					require.True(t, ok)
					suffix := "-" + uuid.NewString()[:8]
					if len(local)+len(suffix) <= 64 {
						recipients = []string{strings.Replace(tc.recipients[0], "@", suffix+"@", 1)}
						wantEmail = local + suffix + "@" + domain
					} else {
						// Preserve exact 64-byte local part by varying the subdomain instead.
						sub := uuid.NewString()[:8] + "."
						recipients = []string{strings.Replace(tc.recipients[0], "@", "@"+sub, 1)}
						wantEmail = local + "@" + sub + domain
					}
				}

				res, err := ti.service.SendEnterpriseAdminOnboardingEmail(staffCtx, &gen.SendEnterpriseAdminOnboardingEmailPayload{
					Recipients: recipients,
				})
				if tc.wantErr {
					require.Nil(t, res)
					requireOopsCode(t, err, oops.CodeBadRequest)
					require.Empty(t, sent())
					return
				}

				require.NoError(t, err)
				require.Equal(t, 1, res.SentCount)
				got := sent()
				require.Len(t, got, 1)
				require.Equal(t, wantEmail, got[0].Email)
			})
		}
	})

	t.Run("duplicate addresses deduplicated and repeated calls suppressed per organization", func(t *testing.T) {
		t.Parallel()

		ctx, ti := newTestOrganizationsServiceWithEmail(t)
		sent := recordLoopsSends(t, ti.loops)
		staffCtx := platformAdminContext(t, ctx)
		runID := uuid.NewString()
		alice := fmt.Sprintf("alice-%s@example.com", runID)
		bob := fmt.Sprintf("bob-%s@example.com", runID)
		carol := fmt.Sprintf("carol-%s@example.com", runID)

		first, err := ti.service.SendEnterpriseAdminOnboardingEmail(staffCtx, &gen.SendEnterpriseAdminOnboardingEmailPayload{
			Recipients: []string{fmt.Sprintf("Alice-%s@Example.com", runID), " " + alice + " ", bob},
		})
		require.NoError(t, err)
		require.Equal(t, 2, first.SentCount)

		got := sent()
		require.Len(t, got, 2)
		require.Equal(t, alice, got[0].Email)
		require.Equal(t, bob, got[1].Email)

		second, err := ti.service.SendEnterpriseAdminOnboardingEmail(staffCtx, &gen.SendEnterpriseAdminOnboardingEmailPayload{
			Recipients: []string{fmt.Sprintf("ALICE-%s@example.com", runID), bob},
		})
		require.NoError(t, err)
		require.Equal(t, 0, second.SentCount)
		require.Equal(t, first.SetupLink, second.SetupLink)
		require.Len(t, sent(), 2)

		third, err := ti.service.SendEnterpriseAdminOnboardingEmail(staffCtx, &gen.SendEnterpriseAdminOnboardingEmailPayload{
			Recipients: []string{alice, carol},
		})
		require.NoError(t, err)
		require.Equal(t, 1, third.SentCount)
		require.Len(t, sent(), 3)
		require.Equal(t, carol, sent()[2].Email)

		otherOrgID := "org_onboarding_email_other"
		require.NoError(t, orgrepo.New(ti.conn).CreateOrganizationMetadata(ctx, orgrepo.CreateOrganizationMetadataParams{
			ID:   otherOrgID,
			Name: "Other Organization",
			Slug: "other-organization",
		}))
		authCtx, ok := contextvalues.GetAuthContext(staffCtx)
		require.True(t, ok)
		otherAuth := *authCtx
		otherAuth.ActiveOrganizationID = otherOrgID
		otherCtx := contextvalues.SetAuthContext(staffCtx, &otherAuth)

		otherRes, err := ti.service.SendEnterpriseAdminOnboardingEmail(otherCtx, &gen.SendEnterpriseAdminOnboardingEmailPayload{
			Recipients: []string{alice},
		})
		require.NoError(t, err)
		require.Equal(t, 1, otherRes.SentCount)
		require.Len(t, sent(), 4)
	})

	t.Run("delivery error releases reservation for retry", func(t *testing.T) {
		t.Parallel()

		ctx, ti := newTestOrganizationsServiceWithEmail(t)
		staffCtx := platformAdminContext(t, ctx)
		recipient := fmt.Sprintf("retry-%s@example.com", uuid.NewString())

		ti.loops.On("SendTransactional", mock.Anything, mock.Anything).Return(errors.New("temporary delivery failure")).Once()
		ti.loops.On("SendTransactional", mock.Anything, mock.Anything).Return(nil).Once()

		res, err := ti.service.SendEnterpriseAdminOnboardingEmail(staffCtx, &gen.SendEnterpriseAdminOnboardingEmailPayload{
			Recipients: []string{recipient},
		})
		require.Nil(t, res)
		requireOopsCode(t, err, oops.CodeUnexpected)

		retryRes, err := ti.service.SendEnterpriseAdminOnboardingEmail(staffCtx, &gen.SendEnterpriseAdminOnboardingEmailPayload{
			Recipients: []string{recipient},
		})
		require.NoError(t, err)
		require.Equal(t, 1, retryRes.SentCount)
	})

	t.Run("HTTP endpoint rejects over-long recipient list before handler", func(t *testing.T) {
		t.Parallel()

		ctx, ti := newTestOrganizationsServiceWithEmail(t)
		sent := recordLoopsSends(t, ti.loops)

		authCtx, ok := contextvalues.GetAuthContext(ctx)
		require.True(t, ok)
		require.NotNil(t, authCtx.SessionID)

		mux := goahttp.NewMuxer()
		organizations.Attach(mux, ti.service)

		tooMany := make([]string, constants.MaxEnterpriseAdminOnboardingRecipients+1)
		for i := range tooMany {
			tooMany[i] = fmt.Sprintf("admin-%d@example.com", i)
		}
		body, err := json.Marshal(map[string]any{"recipients": tooMany})
		require.NoError(t, err)

		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/rpc/organizations.sendEnterpriseAdminOnboardingEmail", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set(constants.SessionHeader, *authCtx.SessionID)

		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)

		require.Equal(t, http.StatusBadRequest, rec.Code)
		require.Empty(t, sent())
	})
}

type captureResendClient struct {
	mu   sync.Mutex
	sent []resend.SendInput
}

func (c *captureResendClient) Send(_ context.Context, input resend.SendInput) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.sent = append(c.sent, input)
	return nil
}

func (c *captureResendClient) Sent() []resend.SendInput {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]resend.SendInput(nil), c.sent...)
}

type captureAudienceClient struct {
	loops.WorkflowClient
	mu      sync.Mutex
	updated []loops.UpdateContactInput
}

func (c *captureAudienceClient) UpdateContact(_ context.Context, input loops.UpdateContactInput) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.updated = append(c.updated, input)
	return nil
}

func (c *captureAudienceClient) Updated() []loops.UpdateContactInput {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]loops.UpdateContactInput(nil), c.updated...)
}

func TestService_SendEnterpriseAdminOnboardingEmail_GatesEmailSendAndAudienceUpdateSeparately(t *testing.T) {
	t.Parallel()

	logger := testenv.NewLogger(t)
	resendClient := &captureResendClient{}
	audienceClient := &captureAudienceClient{}
	emailService := email.NewResendService(
		logger,
		resendClient,
		audienceClient,
		"platform@notifications.example.com",
		"platform@example.com",
		true,
	)

	ctx, ti := newTestOrganizationsServiceWithEmailSender(t, logger, emailService)

	// Non-staff organization admin triggers neither email delivery nor audience upsert.
	res, err := ti.service.SendEnterpriseAdminOnboardingEmail(ctx, &gen.SendEnterpriseAdminOnboardingEmailPayload{
		Recipients: []string{"blocked@example.com"},
	})
	require.Nil(t, res)
	requireOopsCode(t, err, oops.CodeForbidden)
	require.Empty(t, resendClient.Sent())
	require.Empty(t, audienceClient.Updated())

	staffCtx := platformAdminContext(t, ctx)

	// Invalid batch triggers neither email delivery nor audience upsert.
	for _, invalidBatch := range [][]string{
		{"valid@example.com", "invalid"},
		{"valid@example.com", "Alice <alice@example.com>"},
		{"valid@example.com", strings.Repeat("a", 64) + "@" + strings.Repeat("b", 63) + "." + strings.Repeat("c", 63) + "." + strings.Repeat("d", 62)},
	} {
		res, err = ti.service.SendEnterpriseAdminOnboardingEmail(staffCtx, &gen.SendEnterpriseAdminOnboardingEmailPayload{
			Recipients: invalidBatch,
		})
		require.Nil(t, res)
		requireOopsCode(t, err, oops.CodeBadRequest)
		require.Empty(t, resendClient.Sent())
		require.Empty(t, audienceClient.Updated())
	}

	// Deduplicated staff send dispatches once and updates audience once.
	runID := uuid.NewString()
	recipient := fmt.Sprintf("audience-admin-%s@example.com", runID)
	first, err := ti.service.SendEnterpriseAdminOnboardingEmail(staffCtx, &gen.SendEnterpriseAdminOnboardingEmailPayload{
		Recipients: []string{fmt.Sprintf("Audience-Admin-%s@Example.com", runID), recipient},
	})
	require.NoError(t, err)
	require.Equal(t, 1, first.SentCount)
	require.Len(t, resendClient.Sent(), 1)
	require.Equal(t, []string{recipient}, resendClient.Sent()[0].To)
	require.Len(t, audienceClient.Updated(), 1)
	require.Equal(t, recipient, audienceClient.Updated()[0].Email)

	// Repeated call triggers neither a second email nor a second audience upsert.
	second, err := ti.service.SendEnterpriseAdminOnboardingEmail(staffCtx, &gen.SendEnterpriseAdminOnboardingEmailPayload{
		Recipients: []string{recipient},
	})
	require.NoError(t, err)
	require.Equal(t, 0, second.SentCount)
	require.Len(t, resendClient.Sent(), 1)
	require.Len(t, audienceClient.Updated(), 1)
}

func TestService_SendEnterpriseAdminOnboardingEmail_DisabledSenderDoesNotSuppressLaterSend(t *testing.T) {
	t.Parallel()

	ctx, disabledTI := newTestOrganizationsServiceWithEmailEnabled(t, false)
	staffCtx := platformAdminContext(t, ctx)
	recipient := fmt.Sprintf("disabled-then-enabled-%s@example.com", uuid.NewString())

	disabledRes, err := disabledTI.service.SendEnterpriseAdminOnboardingEmail(staffCtx, &gen.SendEnterpriseAdminOnboardingEmailPayload{
		Recipients: []string{recipient},
	})
	require.NoError(t, err)
	require.Equal(t, 0, disabledRes.SentCount)
	require.Contains(t, disabledRes.SetupLink, "/setup")

	enabledCtx, enabledTI := newTestOrganizationsServiceWithEmail(t)
	sent := recordLoopsSends(t, enabledTI.loops)
	enabledStaffCtx := platformAdminContext(t, enabledCtx)

	enabledRes, err := enabledTI.service.SendEnterpriseAdminOnboardingEmail(enabledStaffCtx, &gen.SendEnterpriseAdminOnboardingEmailPayload{
		Recipients: []string{recipient},
	})
	require.NoError(t, err)
	require.Equal(t, 1, enabledRes.SentCount)
	require.Len(t, sent(), 1)
	require.Equal(t, recipient, sent()[0].Email)
}

func TestService_SendEnterpriseAdminOnboardingEmail_OverlappingPendingSendReturnsConflict(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestOrganizationsServiceWithEmail(t)
	staffCtx := platformAdminContext(t, ctx)
	recipient := fmt.Sprintf("overlap-%s@example.com", uuid.NewString())

	started := make(chan struct{})
	release := make(chan struct{})
	var releaseOnce sync.Once
	t.Cleanup(func() { releaseOnce.Do(func() { close(release) }) })

	ti.loops.On("SendTransactional", mock.Anything, mock.Anything).Run(func(mock.Arguments) {
		close(started)
		<-release
	}).Return(errors.New("temporary delivery failure")).Once()
	ti.loops.On("SendTransactional", mock.Anything, mock.Anything).Return(nil).Once()

	firstErrCh := make(chan error, 1)
	go func() {
		_, err := ti.service.SendEnterpriseAdminOnboardingEmail(staffCtx, &gen.SendEnterpriseAdminOnboardingEmailPayload{
			Recipients: []string{recipient},
		})
		firstErrCh <- err
	}()

	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("first send did not start")
	}

	// Overlapping request sees the pending state and receives a retryable conflict
	// instead of silently succeeding with sent_count=0.
	overlapRes, overlapErr := ti.service.SendEnterpriseAdminOnboardingEmail(staffCtx, &gen.SendEnterpriseAdminOnboardingEmailPayload{
		Recipients: []string{recipient},
	})
	require.Nil(t, overlapRes)
	requireOopsCode(t, overlapErr, oops.CodeConflict)

	releaseOnce.Do(func() { close(release) })
	requireOopsCode(t, <-firstErrCh, oops.CodeUnexpected)

	// Once the failed first send releases its reservation, retrying succeeds.
	retryRes, retryErr := ti.service.SendEnterpriseAdminOnboardingEmail(staffCtx, &gen.SendEnterpriseAdminOnboardingEmailPayload{
		Recipients: []string{recipient},
	})
	require.NoError(t, retryErr)
	require.Equal(t, 1, retryRes.SentCount)
}

type failingSetConditionalCache struct {
	cache.Cache
	conditional cache.ConditionalCache
	mu          sync.Mutex
	recordedTTL time.Duration
	setErr      error
}

func (c *failingSetConditionalCache) SetIfAbsent(ctx context.Context, key string, value any, ttl time.Duration) (bool, error) {
	c.mu.Lock()
	c.recordedTTL = ttl
	c.mu.Unlock()
	ok, err := c.conditional.SetIfAbsent(ctx, key, value, ttl)
	if err != nil {
		return false, fmt.Errorf("test set if absent: %w", err)
	}
	return ok, nil
}

func (c *failingSetConditionalCache) Set(ctx context.Context, key string, value any, ttl time.Duration) error {
	if c.setErr != nil {
		return c.setErr
	}
	if err := c.Cache.Set(ctx, key, value, ttl); err != nil {
		return fmt.Errorf("test set: %w", err)
	}
	return nil
}

func TestService_SendEnterpriseAdminOnboardingEmail_PostSendCacheErrorPreservesFullSuppressionWindow(t *testing.T) {
	t.Parallel()

	ctx, baseTI := newTestOrganizationsServiceWithEmail(t)
	logger := testenv.NewLogger(t)
	tracerProvider := testenv.NewTracerProvider(t)
	redisClient, err := infra.NewRedisClient(t, 0)
	require.NoError(t, err)

	baseCache := cache.NewRedisCacheAdapter(redisClient)
	wrappedCache := &failingSetConditionalCache{
		Cache:       baseCache,
		conditional: baseCache,
		setErr:      errors.New("redis write timeout"),
	}

	resendClient := &captureResendClient{}
	audienceClient := &captureAudienceClient{}
	emailService := email.NewResendService(
		logger,
		resendClient,
		audienceClient,
		"platform@notifications.example.com",
		"platform@example.com",
		true,
	)
	authzEngine := authz.NewEngine(logger, baseTI.conn, authztest.ChallengeLoggingAlwaysDisabled, thirdpartyworkos.NewStubClient())
	svc := organizations.NewService(
		logger,
		tracerProvider,
		baseTI.conn,
		wrappedCache,
		baseTI.sessionManager,
		baseTI.orgs,
		stubUserProvisioner{},
		enabledFeatures(),
		nil,
		authzEngine,
		emailService,
		&fakeTrialNotifier{},
		productfeatures.SeedEnterpriseTrialBundleTx,
		nil,
		nil,
		"http://localhost:5173",
		testOrgHosts(t),
		audit.NewLogger(),
		nil,
	)

	staffCtx := platformAdminContext(t, ctx)
	recipient := fmt.Sprintf("post-send-cache-err-%s@example.com", uuid.NewString())

	first, err := svc.SendEnterpriseAdminOnboardingEmail(staffCtx, &gen.SendEnterpriseAdminOnboardingEmailPayload{
		Recipients: []string{recipient},
	})
	require.NoError(t, err)
	require.Equal(t, 1, first.SentCount)
	require.Equal(t, 24*time.Hour, wrappedCache.recordedTTL)
	require.Len(t, resendClient.Sent(), 1)
	require.Len(t, audienceClient.Updated(), 1)

	// Even though the post-send Set failed, the 24-hour pre-send reservation
	// blocks a repeat dispatch and repeat audience update.
	second, err := svc.SendEnterpriseAdminOnboardingEmail(staffCtx, &gen.SendEnterpriseAdminOnboardingEmailPayload{
		Recipients: []string{recipient},
	})
	require.Nil(t, second)
	requireOopsCode(t, err, oops.CodeConflict)
	require.Len(t, resendClient.Sent(), 1)
	require.Len(t, audienceClient.Updated(), 1)
}
