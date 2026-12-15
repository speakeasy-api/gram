package auth_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/auth"
	authclient "github.com/speakeasy-api/gram/server/gen/http/auth/client"
	authserver "github.com/speakeasy-api/gram/server/gen/http/auth/server"
	"github.com/speakeasy-api/gram/server/internal/auth/sessions"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/authztest"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/oops"
	orgRepo "github.com/speakeasy-api/gram/server/internal/organizations/repo"
	trialsRepo "github.com/speakeasy-api/gram/server/internal/trials/repo"
)

func TestInfoTransport_TrialNull(t *testing.T) {
	t.Parallel()

	response := authserver.NewInfoResponseBody(&gen.InfoResult{
		UserID:                "user-id",
		UserEmail:             "user@example.com",
		UserSignature:         nil,
		UserDisplayName:       nil,
		UserPhotoURL:          nil,
		IsAdmin:               false,
		ImpersonatorEmail:     nil,
		ActiveOrganizationID:  "organization-id",
		GramAccountType:       "test",
		HasActiveSubscription: false,
		Whitelisted:           false,
		Trial:                 nil,
		Organizations:         nil,
		SessionToken:          "session-token",
		SessionCookie:         "session-cookie",
	})

	bodyJSON, err := json.Marshal(response)
	require.NoError(t, err)
	require.Contains(t, string(bodyJSON), `"trial":null`)

	var body authclient.InfoResponseBody
	require.NoError(t, json.Unmarshal(bodyJSON, &body))
	require.NoError(t, authclient.ValidateInfoResponseBody(&body))

	result := authclient.NewInfoResultOK(&body, "session-token", "session-cookie")
	require.Nil(t, result.Trial)
	require.Nil(t, result.ImpersonatorEmail)
}

func TestService_Info(t *testing.T) {
	t.Parallel()

	insertTrial := func(t *testing.T, ctx context.Context, instance *testInstance, organizationID string, createdAt, endsAt time.Time, convertedAt, demotedAt *time.Time) {
		t.Helper()

		require.NoError(t, trialsRepo.New(instance.conn).InsertTrialFixture(ctx, trialsRepo.InsertTrialFixtureParams{
			OrganizationID: organizationID,
			Tier:           "enterprise",
			CreatedAt:      conv.ToPGTimestamptz(createdAt),
			EndsAt:         conv.ToPGTimestamptz(endsAt),
			ConvertedAt:    conv.PtrToPGTimestamptz(convertedAt),
			DemotedAt:      conv.PtrToPGTimestamptz(demotedAt),
		}))
	}

	timestampPtr := func(value time.Time) *time.Time {
		return &value
	}

	t.Run("returns active trial", func(t *testing.T) {
		t.Parallel()

		ctx, instance, organizationID := setupInfoRequest(t)
		startedAt := time.Date(2100, time.August, 1, 12, 0, 0, 0, time.UTC)
		endsAt := time.Date(2100, time.August, 15, 12, 0, 0, 0, time.UTC)
		insertTrial(t, ctx, instance, organizationID, startedAt, endsAt, nil, nil)

		result, err := instance.service.Info(ctx, &gen.InfoPayload{})
		require.NoError(t, err)
		require.Equal(t, &gen.Trial{
			StartedAt: "2100-08-01T12:00:00Z",
			EndsAt:    "2100-08-15T12:00:00Z",
		}, result.Trial)
	})

	t.Run("returns no trial when the organization has no trial row", func(t *testing.T) {
		t.Parallel()

		ctx, instance, _ := setupInfoRequest(t)

		result, err := instance.service.Info(ctx, &gen.InfoPayload{})
		require.NoError(t, err)
		require.Nil(t, result.Trial)
	})

	// An expired trial has to reach the dashboard so it can tell the user their
	// trial ended instead of falling back to the generic never-trialed gate.
	// Demotion is reported whether or not the clock ran out first: the query
	// filters on conversion alone, so an organization demoted by hand mid-trial
	// still resolves.
	for _, test := range []struct {
		name      string
		endsAt    time.Time
		demotedAt *time.Time
	}{
		{
			name:      "expired",
			endsAt:    time.Date(2026, time.August, 4, 12, 0, 0, 0, time.UTC),
			demotedAt: nil,
		},
		{
			name:      "demoted",
			endsAt:    time.Date(2026, time.August, 4, 12, 0, 0, 0, time.UTC),
			demotedAt: timestampPtr(time.Date(2026, time.August, 4, 13, 0, 0, 0, time.UTC)),
		},
		{
			name:      "demoted before the trial ran out",
			endsAt:    time.Date(2100, time.August, 15, 12, 0, 0, 0, time.UTC),
			demotedAt: timestampPtr(time.Date(2026, time.August, 2, 12, 0, 0, 0, time.UTC)),
		},
	} {
		t.Run("returns "+test.name+" trial", func(t *testing.T) {
			t.Parallel()

			ctx, instance, organizationID := setupInfoRequest(t)
			insertTrial(t, ctx, instance, organizationID, time.Date(2026, time.August, 1, 12, 0, 0, 0, time.UTC), test.endsAt, nil, test.demotedAt)

			result, err := instance.service.Info(ctx, &gen.InfoPayload{})
			require.NoError(t, err)
			require.Equal(t, &gen.Trial{
				StartedAt: "2026-08-01T12:00:00Z",
				EndsAt:    test.endsAt.Format(time.RFC3339),
			}, result.Trial)
		})
	}

	// A converted trial stays hidden so a paying customer never sees trial UI.
	t.Run("does not return converted trial", func(t *testing.T) {
		t.Parallel()

		ctx, instance, organizationID := setupInfoRequest(t)
		insertTrial(
			t,
			ctx,
			instance,
			organizationID,
			time.Date(2026, time.August, 1, 12, 0, 0, 0, time.UTC),
			time.Date(2100, time.August, 15, 12, 0, 0, 0, time.UTC),
			timestampPtr(time.Date(2026, time.August, 2, 12, 0, 0, 0, time.UTC)),
			nil,
		)

		result, err := instance.service.Info(ctx, &gen.InfoPayload{})
		require.NoError(t, err)
		require.Nil(t, result.Trial)
	})

	t.Run("successful info request for regular user", func(t *testing.T) {
		t.Parallel()

		userInfo := defaultMockUserInfo()
		ctx, instance := newTestAuthService(t, userInfo)

		// Create user in database
		err := instance.createTestUser(ctx, userInfo)
		require.NoError(t, err)

		// Create organization in database
		err = instance.createTestOrganization(ctx, userInfo.Organizations[0], userInfo.UserID)
		require.NoError(t, err)

		// Create and store a session first
		session := sessions.Session{
			SessionID:            t.Name(),
			UserID:               userInfo.UserID,
			ActiveOrganizationID: userInfo.Organizations[0].ID,
			WorkOSSessionID:      "",
			ImpersonatorEmail:    "",
		}
		err = instance.sessionManager.StoreSession(ctx, session)
		require.NoError(t, err)

		// Set up auth context
		authCtx := &contextvalues.AuthContext{
			SessionID:            &session.SessionID,
			UserID:               session.UserID,
			ActiveOrganizationID: session.ActiveOrganizationID,
			AccountType:          "test",
			ProjectID:            nil,
			OrganizationSlug:     "",
			Email:                &userInfo.Email,
			ProjectSlug:          nil,
			APIKeyScopes:         nil,
		}
		ctx = contextvalues.SetAuthContext(ctx, authCtx)

		payload := &gen.InfoPayload{
			SessionToken: nil,
		}

		result, err := instance.service.Info(ctx, payload)
		require.NoError(t, err)
		require.NotNil(t, result)

		require.Equal(t, session.SessionID, result.SessionToken)
		require.Equal(t, session.SessionID, result.SessionCookie)
		require.Equal(t, session.ActiveOrganizationID, result.ActiveOrganizationID)
		require.Equal(t, userInfo.UserID, result.UserID)
		require.Equal(t, userInfo.Email, result.UserEmail)
		require.Equal(t, userInfo.Admin, result.IsAdmin)
		require.Equal(t, "test", result.GramAccountType)
		require.Len(t, result.Organizations, 1)

		org := result.Organizations[0]
		require.Equal(t, userInfo.Organizations[0].ID, org.ID)
		require.Equal(t, userInfo.Organizations[0].Name, org.Name)
		require.Equal(t, userInfo.Organizations[0].Slug, org.Slug)
		require.Len(t, org.Projects, 1) // Default project should be created
		require.Equal(t, "Default", org.Projects[0].Name)
	})

	t.Run("info request for admin user filters to active organization", func(t *testing.T) {
		t.Parallel()

		userInfo := adminMockUserInfo()
		// Use a unique ID to avoid Redis cache collisions with other parallel admin tests.
		userInfo.UserID = "admin-multiorg-test-user"
		userInfo.Email = "admin-multiorg@speakeasyapi.dev"
		// Add additional organizations to test filtering
		userInfo.Organizations = append(userInfo.Organizations, MockOrganizationEntry{
			ID:                 "other-org-456",
			Name:               "Other Organization",
			Slug:               "other-org",
			WorkosID:           nil,
			UserWorkspaceSlugs: []string{"other-workspace"},
		})
		ctx, instance := newTestAuthService(t, userInfo)

		err := instance.createTestUser(ctx, userInfo)
		require.NoError(t, err)
		for _, org := range userInfo.Organizations {
			err = instance.createTestOrganization(ctx, org, userInfo.UserID)
			require.NoError(t, err)
		}

		// Create and store a session first
		session := sessions.Session{
			SessionID:            t.Name(),
			UserID:               userInfo.UserID,
			ActiveOrganizationID: userInfo.Organizations[0].ID, // First org is active
			WorkOSSessionID:      "",
			ImpersonatorEmail:    "",
		}
		err = instance.sessionManager.StoreSession(ctx, session)
		require.NoError(t, err)

		// Set up auth context
		authCtx := &contextvalues.AuthContext{
			SessionID:            &session.SessionID,
			UserID:               session.UserID,
			ActiveOrganizationID: session.ActiveOrganizationID,
			AccountType:          "test",
			ProjectID:            nil,
			OrganizationSlug:     "",
			Email:                &userInfo.Email,
			ProjectSlug:          nil,
			APIKeyScopes:         nil,
		}
		ctx = contextvalues.SetAuthContext(ctx, authCtx)

		payload := &gen.InfoPayload{
			SessionToken: nil,
		}

		result, err := instance.service.Info(ctx, payload)
		require.NoError(t, err)
		require.NotNil(t, result)

		require.True(t, result.IsAdmin)
		require.NotNil(t, result.ContentReadable)
		require.True(t, *result.ContentReadable, "an ordinary session reads content under its grants")
		// Admin in their own org sees all real memberships so the org-switcher works.
		// Only when overriding into a foreign org is the list collapsed to 1.
		require.Len(t, result.Organizations, 2)
		orgIDs := []string{result.Organizations[0].ID, result.Organizations[1].ID}
		require.Contains(t, orgIDs, userInfo.Organizations[0].ID)
		require.Contains(t, orgIDs, userInfo.Organizations[1].ID)
	})

	t.Run("info returns non-member org for admin override", func(t *testing.T) {
		t.Parallel()

		userInfo := adminMockUserInfo()
		userInfo.UserID = "admin-info-override-user"
		userInfo.Email = "admin-info-override@speakeasyapi.dev"
		ctx, instance := newTestAuthService(t, userInfo)

		err := instance.createTestUser(ctx, userInfo)
		require.NoError(t, err)
		for _, org := range userInfo.Organizations {
			err = instance.createTestOrganization(ctx, org, userInfo.UserID)
			require.NoError(t, err)
		}
		// Create customer org in DB — admin is NOT a member.
		err = instance.createTestOrganization(ctx, MockOrganizationEntry{
			ID:   "customer-org-for-info",
			Name: "Customer Org",
			Slug: "customer-org",
		}, "")
		require.NoError(t, err)

		// Session active org is the customer org (set by support callback).
		expiresAt := time.Now().Add(time.Hour)
		session := sessions.Session{
			SessionID:             "admin-override-info-session",
			UserID:                userInfo.UserID,
			ActiveOrganizationID:  "customer-org-for-info",
			SupportOrganizationID: "customer-org-for-info",
			SupportExpiresAt:      expiresAt,
		}
		err = instance.sessionManager.StoreSession(ctx, session)
		require.NoError(t, err)

		ctx = contextvalues.WithValidatedSupportSession(ctx, &contextvalues.AuthContext{
			SessionID:             &session.SessionID,
			UserID:                session.UserID,
			ActiveOrganizationID:  session.ActiveOrganizationID,
			AccountType:           "test",
			Email:                 &userInfo.Email,
			IsAdmin:               true,
			SupportOrganizationID: session.SupportOrganizationID,
		})

		result, err := instance.service.Info(ctx, &gen.InfoPayload{})
		require.NoError(t, err)
		require.NotNil(t, result)

		require.True(t, result.IsAdmin)
		require.Len(t, result.Organizations, 1)
		require.Equal(t, "customer-org-for-info", result.Organizations[0].ID)
		require.Equal(t, "Customer Org", result.Organizations[0].Name)
		require.Equal(t, "customer-org", result.Organizations[0].Slug)
		require.Equal(t, "customer-org-for-info", result.ActiveOrganizationID)
		require.True(t, result.OrganizationOverride)
		require.NotNil(t, result.OrganizationOverrideExpiresAt)
		require.Equal(t, expiresAt.UTC().Format(time.RFC3339), *result.OrganizationOverrideExpiresAt)
		require.NotNil(t, result.ContentReadable)
		require.False(t, *result.ContentReadable, "a support session cannot read sensitive content")
	})

	t.Run("info returns correct org after state param callback", func(t *testing.T) {
		t.Parallel()

		userInfo := defaultMockUserInfo()
		userInfo.UserID = "state-info-user"
		userInfo.Email = "state-info@example.com"
		userInfo.Organizations = []MockOrganizationEntry{
			{
				ID:                 "primary-org-info",
				Name:               "Primary",
				Slug:               "primary",
				UserWorkspaceSlugs: []string{"primary-ws"},
			},
			{
				ID:                 "target-org-info",
				Name:               "Target",
				Slug:               "target",
				UserWorkspaceSlugs: []string{"target-ws"},
			},
		}
		ctx, instance := newTestAuthService(t, userInfo)

		err := instance.createTestUser(ctx, userInfo)
		require.NoError(t, err)
		for _, org := range userInfo.Organizations {
			err = instance.createTestOrganization(ctx, org, userInfo.UserID)
			require.NoError(t, err)
		}

		// Simulate callback set active org to target (via state param).
		session := sessions.Session{
			SessionID:            "state-info-session",
			UserID:               userInfo.UserID,
			ActiveOrganizationID: "target-org-info",
			WorkOSSessionID:      "",
			ImpersonatorEmail:    "",
		}
		err = instance.sessionManager.StoreSession(ctx, session)
		require.NoError(t, err)

		ctx = contextvalues.SetAuthContext(ctx, &contextvalues.AuthContext{
			SessionID:            &session.SessionID,
			UserID:               session.UserID,
			ActiveOrganizationID: session.ActiveOrganizationID,
			AccountType:          "test",
			Email:                &userInfo.Email,
		})

		result, err := instance.service.Info(ctx, &gen.InfoPayload{})
		require.NoError(t, err)
		require.NotNil(t, result)

		// Non-admin user sees all their orgs.
		require.Len(t, result.Organizations, 2)
		require.Equal(t, "target-org-info", result.ActiveOrganizationID)
	})

	t.Run("info returns correct org after IDP selection callback", func(t *testing.T) {
		t.Parallel()

		workosOrgID := "workos_idp_info_org"
		userInfo := defaultMockUserInfo()
		userInfo.UserID = "idp-info-user"
		userInfo.Email = "idp-info@example.com"
		userInfo.Organizations = []MockOrganizationEntry{
			{
				ID:                 "org-a-info",
				Name:               "Org A",
				Slug:               "org-a",
				UserWorkspaceSlugs: []string{"org-a-ws"},
			},
			{
				ID:                 "org-b-info",
				Name:               "Org B",
				Slug:               "org-b",
				WorkosID:           &workosOrgID,
				UserWorkspaceSlugs: []string{"org-b-ws"},
			},
		}
		ctx, instance := newTestAuthService(t, userInfo)

		err := instance.createTestUser(ctx, userInfo)
		require.NoError(t, err)
		for _, org := range userInfo.Organizations {
			err = instance.createTestOrganization(ctx, org, userInfo.UserID)
			require.NoError(t, err)
		}

		// Simulate callback set active org to org-b (via IDP selection).
		session := sessions.Session{
			SessionID:            "idp-info-session",
			UserID:               userInfo.UserID,
			ActiveOrganizationID: "org-b-info",
			WorkOSSessionID:      "",
			ImpersonatorEmail:    "",
		}
		err = instance.sessionManager.StoreSession(ctx, session)
		require.NoError(t, err)

		ctx = contextvalues.SetAuthContext(ctx, &contextvalues.AuthContext{
			SessionID:            &session.SessionID,
			UserID:               session.UserID,
			ActiveOrganizationID: session.ActiveOrganizationID,
			AccountType:          "test",
			Email:                &userInfo.Email,
		})

		result, err := instance.service.Info(ctx, &gen.InfoPayload{})
		require.NoError(t, err)
		require.NotNil(t, result)

		// Non-admin user sees all their orgs.
		require.Len(t, result.Organizations, 2)
		require.Equal(t, "org-b-info", result.ActiveOrganizationID)
	})

	t.Run("unauthenticated info request", func(t *testing.T) {
		t.Parallel()

		userInfo := defaultMockUserInfo()
		ctx, instance := newTestAuthService(t, userInfo)

		// No auth context set
		payload := &gen.InfoPayload{
			SessionToken: nil,
		}

		result, err := instance.service.Info(ctx, payload)
		require.Error(t, err)
		require.Nil(t, result)

		var oopsErr *oops.ShareableError
		require.ErrorAs(t, err, &oopsErr)
		require.Equal(t, oops.CodeUnauthorized, oopsErr.Code)
	})

	t.Run("info request without session ID", func(t *testing.T) {
		t.Parallel()

		userInfo := defaultMockUserInfo()
		ctx, instance := newTestAuthService(t, userInfo)

		// Set up auth context without session ID
		authCtx := &contextvalues.AuthContext{
			SessionID:            nil, // No session ID
			UserID:               userInfo.UserID,
			ActiveOrganizationID: userInfo.Organizations[0].ID,
			AccountType:          "test",
			ProjectID:            nil,
			OrganizationSlug:     "",
			Email:                &userInfo.Email,
			ProjectSlug:          nil,
			APIKeyScopes:         nil,
		}
		ctx = contextvalues.SetAuthContext(ctx, authCtx)

		payload := &gen.InfoPayload{
			SessionToken: nil,
		}

		result, err := instance.service.Info(ctx, payload)
		require.Error(t, err)
		require.Nil(t, result)

		var oopsErr *oops.ShareableError
		require.ErrorAs(t, err, &oopsErr)
		require.Equal(t, oops.CodeUnauthorized, oopsErr.Code)
	})

	t.Run("info request creates default project and environment", func(t *testing.T) {
		t.Parallel()

		userInfo := defaultMockUserInfo()
		ctx, instance := newTestAuthService(t, userInfo)

		// Create user in database
		err := instance.createTestUser(ctx, userInfo)
		require.NoError(t, err)

		// Create organization in database
		err = instance.createTestOrganization(ctx, userInfo.Organizations[0], userInfo.UserID)
		require.NoError(t, err)

		// Create and store a session first
		session := sessions.Session{
			SessionID:            t.Name(),
			UserID:               userInfo.UserID,
			ActiveOrganizationID: userInfo.Organizations[0].ID,
			WorkOSSessionID:      "",
			ImpersonatorEmail:    "",
		}
		err = instance.sessionManager.StoreSession(ctx, session)
		require.NoError(t, err)

		// Set up auth context
		authCtx := &contextvalues.AuthContext{
			SessionID:            &session.SessionID,
			UserID:               session.UserID,
			ActiveOrganizationID: session.ActiveOrganizationID,
			AccountType:          "test",
			ProjectID:            nil,
			OrganizationSlug:     "",
			Email:                &userInfo.Email,
			ProjectSlug:          nil,
			APIKeyScopes:         nil,
		}
		ctx = contextvalues.SetAuthContext(ctx, authCtx)

		payload := &gen.InfoPayload{
			SessionToken: nil,
		}

		result, err := instance.service.Info(ctx, payload)
		require.NoError(t, err)
		require.NotNil(t, result)

		require.Len(t, result.Organizations, 1)
		org := result.Organizations[0]
		require.Len(t, org.Projects, 1)

		project := org.Projects[0]
		require.Equal(t, "Default", project.Name)
		require.Equal(t, "default", string(project.Slug))
	})
}

func TestService_Info_OrganizationlessSessionContinuesLogin(t *testing.T) {
	t.Parallel()

	userInfo := defaultMockUserInfo()
	userInfo.UserID = "organizationless-info-user"
	userInfo.Email = "organizationless-info@example.com"
	userInfo.Organizations = nil
	ctx, instance := newTestAuthService(t, userInfo)
	require.NoError(t, instance.createTestUser(ctx, userInfo))

	session := sessions.Session{
		SessionID:            t.Name(),
		UserID:               userInfo.UserID,
		ActiveOrganizationID: "",
		WorkOSSessionID:      "",
		ImpersonatorEmail:    "",
	}
	require.NoError(t, instance.sessionManager.StoreSession(ctx, session))

	authedCtx, err := instance.authorizer.Authorize(t.Context(), session.SessionID, sessionScheme)
	require.NoError(t, err)
	grants, ok := authz.GrantsFromContext(authedCtx)
	require.True(t, ok)
	require.Empty(t, grants)

	result, err := instance.service.Info(authedCtx, &gen.InfoPayload{})
	require.NoError(t, err)
	require.Equal(t, session.SessionID, result.SessionToken)
	require.Empty(t, result.ActiveOrganizationID)
	require.Equal(t, userInfo.UserID, result.UserID)
	require.Empty(t, result.Organizations)
}

func TestService_Info_ProjectFiltering(t *testing.T) {
	t.Parallel()

	// setupInfoCtx is a small helper that creates the user, org, session and
	// auth context needed to call Info. It returns the ready-to-use context.
	setupInfoCtx := func(t *testing.T, instance *testInstance, userInfo *MockUserInfo) context.Context {
		t.Helper()
		ctx := t.Context()

		err := instance.createTestUser(ctx, userInfo)
		require.NoError(t, err)
		err = instance.createTestOrganization(ctx, userInfo.Organizations[0], userInfo.UserID)
		require.NoError(t, err)

		session := sessions.Session{
			SessionID:            "filter-test-session",
			UserID:               userInfo.UserID,
			ActiveOrganizationID: userInfo.Organizations[0].ID,
			WorkOSSessionID:      "",
			ImpersonatorEmail:    "",
		}
		err = instance.sessionManager.StoreSession(ctx, session)
		require.NoError(t, err)

		return contextvalues.SetAuthContext(ctx, &contextvalues.AuthContext{
			SessionID:            &session.SessionID,
			UserID:               session.UserID,
			ActiveOrganizationID: session.ActiveOrganizationID,
			AccountType:          "test",
			Email:                &userInfo.Email,
		})
	}

	t.Run("authz filters disallowed projects", func(t *testing.T) {
		t.Parallel()

		userInfo := defaultMockUserInfo()
		_, instance := newTestAuthServiceWithAuthz(t, userInfo)
		ctx := setupInfoCtx(t, instance, userInfo)

		orgID := userInfo.Organizations[0].ID
		p1, err := instance.createTestProject(ctx, orgID, "ProjectA", "project-a")
		require.NoError(t, err)
		p2, err := instance.createTestProject(ctx, orgID, "ProjectB", "project-b")
		require.NoError(t, err)

		ctx = authztest.WithExactGrants(t, ctx, authz.Grant{Scope: authz.ScopeProjectRead, Selector: authz.NewSelector(authz.ScopeProjectRead, p1.ID.String())})

		result, err := instance.service.Info(ctx, &gen.InfoPayload{})
		require.NoError(t, err)
		require.Len(t, result.Organizations, 1)
		require.Len(t, result.Organizations[0].Projects, 1)
		assert.Equal(t, p1.ID.String(), result.Organizations[0].Projects[0].ID)
		assert.NotEqual(t, p2.ID.String(), result.Organizations[0].Projects[0].ID)
	})

	t.Run("wildcard grant allows all projects", func(t *testing.T) {
		t.Parallel()

		userInfo := defaultMockUserInfo()
		userInfo.UserID = "filter-all-user"
		userInfo.Email = "filterall@example.com"
		userInfo.Organizations[0].ID = "filter-all-org"
		_, instance := newTestAuthServiceWithAuthz(t, userInfo)
		ctx := setupInfoCtx(t, instance, userInfo)

		orgID := userInfo.Organizations[0].ID
		_, err := instance.createTestProject(ctx, orgID, "ProjX", "proj-x")
		require.NoError(t, err)
		_, err = instance.createTestProject(ctx, orgID, "ProjY", "proj-y")
		require.NoError(t, err)

		ctx = authztest.WithExactGrants(t, ctx, authz.Grant{Scope: authz.ScopeProjectRead, Selector: authz.NewSelector(authz.ScopeProjectRead, authz.WildcardResource)})

		result, err := instance.service.Info(ctx, &gen.InfoPayload{})
		require.NoError(t, err)

		assert.Len(t, result.Organizations[0].Projects, 2)
	})

	t.Run("empty grants remove all projects", func(t *testing.T) {
		t.Parallel()

		userInfo := defaultMockUserInfo()
		userInfo.UserID = "filter-none-user"
		userInfo.Email = "filternone@example.com"
		userInfo.Organizations[0].ID = "filter-none-org"
		_, instance := newTestAuthServiceWithAuthz(t, userInfo)
		ctx := setupInfoCtx(t, instance, userInfo)

		orgID := userInfo.Organizations[0].ID
		_, err := instance.createTestProject(ctx, orgID, "Hidden", "hidden")
		require.NoError(t, err)

		ctx = authztest.WithExactGrants(t, ctx)

		result, err := instance.service.Info(ctx, &gen.InfoPayload{})
		require.NoError(t, err)

		assert.Empty(t, result.Organizations[0].Projects)
	})

	t.Run("missing grants error propagates", func(t *testing.T) {
		t.Parallel()

		userInfo := defaultMockUserInfo()
		userInfo.UserID = "filter-err-user"
		userInfo.Email = "filtererr@example.com"
		userInfo.Organizations[0].ID = "filter-err-org"
		_, instance := newTestAuthServiceWithAuthz(t, userInfo)
		ctx := setupInfoCtx(t, instance, userInfo)
		authCtx, ok := contextvalues.GetAuthContext(ctx)
		require.True(t, ok)
		authCtx.AccountType = "enterprise"
		ctx = contextvalues.SetAuthContext(ctx, authCtx)

		orgID := userInfo.Organizations[0].ID
		_, err := instance.createTestProject(ctx, orgID, "Proj", "proj")
		require.NoError(t, err)

		result, err := instance.service.Info(ctx, &gen.InfoPayload{})
		require.ErrorIs(t, err, authz.ErrMissingGrants)
		require.Nil(t, result)
	})
}

// TestService_Info_AdminVisitingCustomerOrgDoesNotUpsertRelationship verifies that
// when an admin uses the org override to view a customer org, no relationship row is
// written for that customer org. Only the admin's own orgs should be upserted.
func TestService_Info_AdminVisitingCustomerOrgDoesNotUpsertRelationship(t *testing.T) {
	t.Parallel()

	// adminMockUserInfo gives the admin a single own org: admin-org-123.
	userInfo := adminMockUserInfo()
	ctx, instance := newTestAuthService(t, userInfo)

	err := instance.createTestUser(ctx, userInfo)
	require.NoError(t, err)

	// Create the admin's own org so the projects loop in Info can resolve it.
	err = instance.createTestOrganization(ctx, userInfo.Organizations[0], userInfo.UserID)
	require.NoError(t, err)

	// Simulate the admin override: the session's active org is a customer org that
	// does not appear in the admin's userInfo.Organizations list.
	const customerOrgID = "customer-org-override-456"
	// Create the customer org in DB without membership.
	err = instance.createTestOrganization(ctx, MockOrganizationEntry{
		ID:   customerOrgID,
		Name: "Customer Override Org",
		Slug: "customer-override",
	}, "")
	require.NoError(t, err)

	expiresAt := time.Now().Add(time.Hour)
	session := sessions.Session{
		SessionID:             "admin-customer-session-id",
		UserID:                userInfo.UserID,
		ActiveOrganizationID:  customerOrgID,
		SupportOrganizationID: customerOrgID,
		SupportExpiresAt:      expiresAt,
	}
	err = instance.sessionManager.StoreSession(ctx, session)
	require.NoError(t, err)

	authCtx := &contextvalues.AuthContext{
		SessionID:             &session.SessionID,
		UserID:                session.UserID,
		ActiveOrganizationID:  session.ActiveOrganizationID,
		AccountType:           "test",
		ProjectID:             nil,
		OrganizationSlug:      "",
		Email:                 &userInfo.Email,
		ProjectSlug:           nil,
		APIKeyScopes:          nil,
		IsAdmin:               true,
		SupportOrganizationID: customerOrgID,
	}
	ctx = contextvalues.WithValidatedSupportSession(ctx, authCtx)

	result, err := instance.service.Info(ctx, &gen.InfoPayload{SessionToken: nil})
	require.NoError(t, err)
	require.NotNil(t, result)
	require.True(t, result.IsAdmin)

	// Info should return the customer org (fetched from DB).
	require.Len(t, result.Organizations, 1)
	require.Equal(t, customerOrgID, result.Organizations[0].ID)
	require.Equal(t, "Customer Override Org", result.Organizations[0].Name)
	require.Equal(t, "customer-override", result.Organizations[0].Slug)

	// No relationship row must be created for the customer org.
	queries := orgRepo.New(instance.conn)
	exists, err := queries.HasOrganizationUserRelationship(ctx, orgRepo.HasOrganizationUserRelationshipParams{
		OrganizationID: customerOrgID,
		UserID:         conv.ToPGText(userInfo.UserID),
	})
	require.NoError(t, err)
	require.False(t, exists, "admin must not be upserted into a customer org's relationship table")
}

func setupInfoRequest(t *testing.T) (context.Context, *testInstance, string) {
	t.Helper()

	userInfo := defaultMockUserInfo()
	ctx, instance := newTestAuthService(t, userInfo)
	require.NoError(t, instance.createTestUser(ctx, userInfo))
	require.NoError(t, instance.createTestOrganization(ctx, userInfo.Organizations[0], userInfo.UserID))

	session := sessions.Session{
		SessionID:            t.Name(),
		UserID:               userInfo.UserID,
		ActiveOrganizationID: userInfo.Organizations[0].ID,
		WorkOSSessionID:      "",
		ImpersonatorEmail:    "",
	}
	require.NoError(t, instance.sessionManager.StoreSession(ctx, session))

	ctx = contextvalues.SetAuthContext(ctx, &contextvalues.AuthContext{
		SessionID:            &session.SessionID,
		UserID:               session.UserID,
		ActiveOrganizationID: session.ActiveOrganizationID,
		AccountType:          "test",
		Email:                &userInfo.Email,
	})

	return ctx, instance, session.ActiveOrganizationID
}

func TestInfoAcceptedSignupOfferNoApplication(t *testing.T) {
	t.Parallel()
	testInfoAcceptedSignupOffer(t, acceptedSignupOfferCase{offer: true, promotionID: "promo_fixture", flow: "tailscale_partner_gateway"})
}

func TestInfoAcceptedSignupOfferMissingOffer(t *testing.T) {
	t.Parallel()
	testInfoAcceptedSignupOffer(t, acceptedSignupOfferCase{accepted: true, want: new("tailscale_partner_gateway")})
}

func TestInfoAcceptedSignupOfferEnabledOffer(t *testing.T) {
	t.Parallel()
	testInfoAcceptedSignupOffer(t, acceptedSignupOfferCase{accepted: true, offer: true, enabled: true, promotionID: "promo_fixture", flow: "tailscale_partner_gateway", want: new("tailscale_partner_gateway")})
}

func TestInfoAcceptedSignupOfferDisabledOffer(t *testing.T) {
	t.Parallel()
	testInfoAcceptedSignupOffer(t, acceptedSignupOfferCase{accepted: true, offer: true, promotionID: "promo_fixture", flow: "tailscale_partner_gateway", want: new("tailscale_partner_gateway")})
}

func TestInfoAcceptedSignupOfferEditedPromotion(t *testing.T) {
	t.Parallel()
	testInfoAcceptedSignupOffer(t, acceptedSignupOfferCase{accepted: true, offer: true, promotionID: "promo_replacement", flow: "tailscale_partner_gateway", want: new("tailscale_partner_gateway")})
}

func TestInfoAcceptedSignupOfferEditedFlow(t *testing.T) {
	t.Parallel()
	testInfoAcceptedSignupOffer(t, acceptedSignupOfferCase{accepted: true, offer: true, promotionID: "promo_fixture", flow: "future_flow", want: new("tailscale_partner_gateway")})
}

type acceptedSignupOfferCase struct {
	accepted, offer, enabled bool
	promotionID, flow        string
	want                     *string
}

func testInfoAcceptedSignupOffer(t *testing.T, tc acceptedSignupOfferCase) {
	t.Helper()
	ctx, instance, orgID := setupInfoRequest(t)
	repo := orgRepo.New(instance.conn)
	if tc.offer {
		seedPartnerOffer(t, ctx, instance)
	}
	if tc.accepted {
		_, err := repo.AttributePartnerSignup(ctx, orgRepo.AttributePartnerSignupParams{OrganizationID: conv.ToPGText(orgID), StripePromotionCodeID: "promo_fixture"})
		require.NoError(t, err)
	}
	if tc.offer {
		changePartnerOffer(t, ctx, instance, tc.promotionID, tc.flow, tc.enabled)
	}
	result, err := instance.service.Info(ctx, &gen.InfoPayload{})
	require.NoError(t, err)
	require.Equal(t, tc.want, result.AcceptedSignupOfferFlow)
	if tc.accepted {
		application, err := repo.GetOrganizationPromotionApplication(ctx, orgID)
		require.NoError(t, err)
		require.Equal(t, "promo_fixture", application.StripePromotionCodeID)
		require.False(t, application.RedeemedAt.Valid)
	}
}
