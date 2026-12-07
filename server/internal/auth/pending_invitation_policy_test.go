package auth_test

import (
	"net/url"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/auth"
	"github.com/speakeasy-api/gram/server/internal/auth"
	"github.com/speakeasy-api/gram/server/internal/auth/sessions"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/oops"
	orgRepo "github.com/speakeasy-api/gram/server/internal/organizations/repo"
)

func seedPendingInvitationForEmail(t *testing.T, instance *testInstance, orgID, orgName, email string, verifiedDomains []string) {
	t.Helper()

	ctx := t.Context()
	repo := orgRepo.New(instance.conn)
	_, err := repo.UpsertOrganizationMetadata(ctx, orgRepo.UpsertOrganizationMetadataParams{
		ID:          orgID,
		Name:        orgName,
		Slug:        orgID,
		WorkosID:    conv.ToPGText(orgID),
		Whitelisted: pgtype.Bool{Bool: true, Valid: true},
	})
	require.NoError(t, err)
	if len(verifiedDomains) > 0 {
		require.NoError(t, repo.SetVerifiedDomains(ctx, orgRepo.SetVerifiedDomainsParams{
			ID:              orgID,
			VerifiedDomains: verifiedDomains,
		}))
	}
	_, err = repo.CreateInvitation(ctx, orgRepo.CreateInvitationParams{
		OrganizationID: orgID,
		Email:          conv.NormalizeEmail(email),
		TokenHash:      "token-hash-" + uuid.NewString(),
		InviterUserID:  pgtype.Text{String: "", Valid: false},
		RoleSlug:       pgtype.Text{String: "", Valid: false},
		ExpiresInDays:  7,
	})
	require.NoError(t, err)
}

func TestProvisionPlatformMCPWorkspace_AllowsUnrelatedPendingInvitation(t *testing.T) {
	t.Parallel()

	userInfo := platformMCPWorkspaceUser()
	userInfo.Email = "alice@acme.example.com"
	ctx, instance := newTestAuthServiceForOrganizationProvisioning(t, userInfo)

	seedPendingInvitationForEmail(t, instance, "org-unverified", "Unverified Org", userInfo.Email, nil)
	seedPendingInvitationForEmail(t, instance, "org-other-domain", "Other Domain Org", userInfo.Email, []string{"other.example.com"})

	orgID, orgName, err := instance.service.ProvisionPlatformMCPWorkspace(ctx, userInfo.UserID, "Alice Workspace", "Claude Code")
	require.NoError(t, err)
	require.NotEmpty(t, orgID)
	require.Equal(t, "Alice Workspace", orgName)
}

func TestProvisionPlatformMCPWorkspace_NonASCIIDomainDoesNotMatchVerifiedDomain(t *testing.T) {
	t.Parallel()

	userInfo := platformMCPWorkspaceUser()
	// U+212A KELVIN SIGN lowercases to an ASCII "k".
	userInfo.Email = "alice@\u212Aiosk.example.com"
	ctx, instance := newTestAuthServiceForOrganizationProvisioning(t, userInfo)

	seedPendingInvitationForEmail(t, instance, "org-kiosk", "Kiosk Org", userInfo.Email, []string{"kiosk.example.com"})

	_, _, err := instance.service.ProvisionPlatformMCPWorkspace(ctx, userInfo.UserID, "Alice Workspace", "Claude Code")
	require.NoError(t, err)
}

func TestProvisionPlatformMCPWorkspace_RefusesWhenAnyInvitationMatchesVerifiedDomain(t *testing.T) {
	t.Parallel()

	userInfo := platformMCPWorkspaceUser()
	userInfo.Email = "alice@acme.example.com"
	ctx, instance := newTestAuthServiceForOrganizationProvisioning(t, userInfo)

	seedPendingInvitationForEmail(t, instance, "org-unverified", "Unverified Org", userInfo.Email, nil)
	seedPendingInvitationForEmail(t, instance, "org-acme", "Acme Corp", userInfo.Email, []string{"ACME.EXAMPLE.COM."})

	_, _, err := instance.service.ProvisionPlatformMCPWorkspace(ctx, userInfo.UserID, "Alice Workspace", "Claude Code")
	require.ErrorIs(t, err, auth.ErrUserHasPendingInvitation)

	orgs, err := orgRepo.New(instance.conn).ListOrganizationsForUser(ctx, conv.ToPGText(userInfo.UserID))
	require.NoError(t, err)
	require.Empty(t, orgs)
	require.Empty(t, instance.trialNotifier.trialStarted)
}

func TestRegister_PendingInvitationVerifiedDomainPolicy(t *testing.T) {
	t.Parallel()

	t.Run("refuses when inviting organization has a matching verified domain", func(t *testing.T) {
		t.Parallel()

		userInfo := platformMCPWorkspaceUser()
		userInfo.Email = "alice@acme.example.com"
		ctx, instance := newTestAuthServiceForOrganizationProvisioning(t, userInfo)
		seedPendingInvitationForEmail(t, instance, "org-acme", "Acme Corp", userInfo.Email, []string{"acme.example.com"})

		session := sessions.Session{
			SessionID:            t.Name(),
			UserID:               userInfo.UserID,
			ActiveOrganizationID: "",
			WorkOSSessionID:      "",
			ImpersonatorEmail:    "",
		}
		require.NoError(t, instance.sessionManager.StoreSession(ctx, session))
		ctx = contextvalues.SetAuthContext(ctx, &contextvalues.AuthContext{
			SessionID:            &session.SessionID,
			UserID:               session.UserID,
			ActiveOrganizationID: "",
			ProjectID:            nil,
			OrganizationSlug:     "",
			Email:                &userInfo.Email,
			AccountType:          "test",
			ProjectSlug:          nil,
			APIKeyScopes:         nil,
		})

		err := instance.service.Register(ctx, &gen.RegisterPayload{OrgName: "Solo Org", SessionToken: nil})
		var oopsErr *oops.ShareableError
		require.ErrorAs(t, err, &oopsErr)
		require.Equal(t, oops.CodeConflict, oopsErr.Code)
		require.ErrorIs(t, err, auth.ErrUserHasPendingInvitation)

		orgs, err := orgRepo.New(instance.conn).ListOrganizationsForUser(ctx, conv.ToPGText(userInfo.UserID))
		require.NoError(t, err)
		require.Empty(t, orgs)
	})

	t.Run("allows when inviting organization has no matching verified domain", func(t *testing.T) {
		t.Parallel()

		userInfo := platformMCPWorkspaceUser()
		userInfo.Email = "alice@acme.example.com"
		ctx, instance := newTestAuthServiceForOrganizationProvisioning(t, userInfo)
		seedPendingInvitationForEmail(t, instance, "org-other", "Other Org", userInfo.Email, []string{"other.example.com"})

		session := sessions.Session{
			SessionID:            t.Name(),
			UserID:               userInfo.UserID,
			ActiveOrganizationID: "",
			WorkOSSessionID:      "",
			ImpersonatorEmail:    "",
		}
		require.NoError(t, instance.sessionManager.StoreSession(ctx, session))
		ctx = contextvalues.SetAuthContext(ctx, &contextvalues.AuthContext{
			SessionID:            &session.SessionID,
			UserID:               session.UserID,
			ActiveOrganizationID: "",
			ProjectID:            nil,
			OrganizationSlug:     "",
			Email:                &userInfo.Email,
			AccountType:          "test",
			ProjectSlug:          nil,
			APIKeyScopes:         nil,
		})

		require.NoError(t, instance.service.Register(ctx, &gen.RegisterPayload{OrgName: "Solo Org", SessionToken: nil}))
	})
}

func TestCallback_SignupIntentPendingInvitationVerifiedDomainPolicy(t *testing.T) {
	t.Parallel()

	t.Run("refuses when inviting organization has a matching verified domain", func(t *testing.T) {
		t.Parallel()

		userInfo := platformMCPWorkspaceUser()
		userInfo.Email = "alice@acme.example.com"
		ctx, instance := newTestAuthServiceForOrganizationProvisioning(t, userInfo)
		seedPendingInvitationForEmail(t, instance, "org-acme", "Acme Corp", userInfo.Email, []string{"acme.example.com"})

		ctx, stateParam := instance.stateWithSignupIntent(ctx, t, "", "Solo Org")
		res, err := instance.service.Callback(ctx, &gen.CallbackPayload{
			Code:  new("test-code"),
			State: &stateParam,
		})
		require.NoError(t, err)
		loc, err := url.Parse(res.Location)
		require.NoError(t, err)
		require.Equal(t, "pending_invitation", loc.Query().Get("signin_error"))

		orgs, err := orgRepo.New(instance.conn).ListOrganizationsForUser(ctx, conv.ToPGText(userInfo.UserID))
		require.NoError(t, err)
		require.Empty(t, orgs)
	})

	t.Run("allows when inviting organization has no matching verified domain", func(t *testing.T) {
		t.Parallel()

		userInfo := platformMCPWorkspaceUser()
		userInfo.Email = "alice@acme.example.com"
		ctx, instance := newTestAuthServiceForOrganizationProvisioning(t, userInfo)
		seedPendingInvitationForEmail(t, instance, "org-other", "Other Org", userInfo.Email, nil)

		ctx, stateParam := instance.stateWithSignupIntent(ctx, t, "", "Solo Org")
		res, err := instance.service.Callback(ctx, &gen.CallbackPayload{
			Code:  new("test-code"),
			State: &stateParam,
		})
		require.NoError(t, err)
		loc, err := url.Parse(res.Location)
		require.NoError(t, err)
		require.Empty(t, loc.Query().Get("signin_error"))

		orgs, err := orgRepo.New(instance.conn).ListOrganizationsForUser(ctx, conv.ToPGText(userInfo.UserID))
		require.NoError(t, err)
		require.Len(t, orgs, 1)
	})
}

func TestCallback_AssistantsDispositionPendingInvitationVerifiedDomainPolicy(t *testing.T) {
	t.Parallel()

	t.Run("refuses when inviting organization has a matching verified domain", func(t *testing.T) {
		t.Parallel()

		userInfo := platformMCPWorkspaceUser()
		userInfo.Email = "alice@acme.example.com"
		ctx, instance := newTestAuthServiceForOrganizationProvisioning(t, userInfo)
		seedPendingInvitationForEmail(t, instance, "org-acme", "Acme Corp", userInfo.Email, []string{"acme.example.com"})

		ctx, stateParam := instance.stateWithNonce(ctx, t, "/?disposition=assistants")
		res, err := instance.service.Callback(ctx, &gen.CallbackPayload{
			Code:  new("test-code"),
			State: &stateParam,
		})
		require.NoError(t, err)
		loc, err := url.Parse(res.Location)
		require.NoError(t, err)
		require.Equal(t, "pending_invitation", loc.Query().Get("signin_error"))

		orgs, err := orgRepo.New(instance.conn).ListOrganizationsForUser(ctx, conv.ToPGText(userInfo.UserID))
		require.NoError(t, err)
		require.Empty(t, orgs)
	})

	t.Run("allows when inviting organization has no matching verified domain", func(t *testing.T) {
		t.Parallel()

		userInfo := platformMCPWorkspaceUser()
		userInfo.Email = "alice@acme.example.com"
		ctx, instance := newTestAuthServiceForOrganizationProvisioning(t, userInfo)
		seedPendingInvitationForEmail(t, instance, "org-other", "Other Org", userInfo.Email, nil)

		ctx, stateParam := instance.stateWithNonce(ctx, t, "/?disposition=assistants")
		res, err := instance.service.Callback(ctx, &gen.CallbackPayload{
			Code:  new("test-code"),
			State: &stateParam,
		})
		require.NoError(t, err)
		loc, err := url.Parse(res.Location)
		require.NoError(t, err)
		require.Empty(t, loc.Query().Get("signin_error"))

		orgs, err := orgRepo.New(instance.conn).ListOrganizationsForUser(ctx, conv.ToPGText(userInfo.UserID))
		require.NoError(t, err)
		require.Len(t, orgs, 1)
	})
}
