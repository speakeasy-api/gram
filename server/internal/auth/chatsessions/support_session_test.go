package chatsessions_test

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/auth/chatsessions"
	"github.com/speakeasy-api/gram/server/internal/auth/sessions"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
)

// A chat session token minted during a support session authorizes as the
// staff member's own user, so it carries none of the support session's
// organization-wide grants once issued.
func TestManagerAuthorize_TokenFromSupportSessionCarriesNoSupportAuthority(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	mgr, sessionManager, _ := newTestManager(t)

	organizationID := testClaims().OrgID
	projectID := uuid.MustParse(testProjectID)
	projectSlug := "support-project"
	sessionID := uuid.NewString()
	staffUserID := "staff-" + uuid.NewString()

	require.NoError(t, sessionManager.StoreSessionIssuedAt(ctx, sessions.Session{
		SessionID:             sessionID,
		ActiveOrganizationID:  organizationID,
		UserID:                staffUserID,
		WorkOSSessionID:       "",
		ImpersonatorEmail:     "",
		SupportOrganizationID: organizationID,
		SupportExpiresAt:      time.Now().Add(time.Hour),
	}, time.Now()))

	supportCtx := contextvalues.WithValidatedSupportSession(ctx, &contextvalues.AuthContext{
		ActiveOrganizationID:  organizationID,
		UserID:                staffUserID,
		SessionID:             &sessionID,
		ProjectID:             &projectID,
		OrganizationSlug:      "support-org",
		ProjectSlug:           &projectSlug,
		IsAdmin:               true,
		SupportOrganizationID: organizationID,
	})
	require.True(t, contextvalues.IsSupportSession(supportCtx))
	supportAuth, ok := contextvalues.GetAuthContext(supportCtx)
	require.True(t, ok)

	// The claims chatSessions.create builds from the caller's auth context.
	claims := chatsessions.ChatSessionClaims{
		OrgID:            supportAuth.ActiveOrganizationID,
		ProjectID:        supportAuth.ProjectID.String(),
		OrganizationSlug: supportAuth.OrganizationSlug,
		ProjectSlug:      *supportAuth.ProjectSlug,
		ExternalUserID:   nil,
		APIKeyID:         supportAuth.APIKeyID,
		UserID:           supportAuth.UserID,
		SessionID:        supportAuth.SessionID,
		AccountType:      supportAuth.AccountType,
	}
	token, _, err := mgr.GenerateToken(supportCtx, claims, "https://example.com", 3600)
	require.NoError(t, err)

	authorizedCtx, err := mgr.Authorize(ctx, token)
	require.NoError(t, err)

	require.False(t, contextvalues.IsSupportSession(authorizedCtx))
	require.False(t, contextvalues.IsLegacyImpersonatedSession(authorizedCtx))
	authCtx, ok := contextvalues.GetAuthContext(authorizedCtx)
	require.True(t, ok)
	require.False(t, authCtx.IsAdmin)
	require.Empty(t, authCtx.SupportOrganizationID)
	require.Equal(t, staffUserID, authCtx.UserID)
	require.NotNil(t, authCtx.SessionID, "a session ID makes the authz engine evaluate the user's own grants")
	require.Equal(t, sessionID, *authCtx.SessionID)
}
