package cliauth_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	goahttp "goa.design/goa/v3/http"

	mockidp "github.com/speakeasy-api/gram/dev-idp/pkg/testidp"
	gen "github.com/speakeasy-api/gram/server/gen/cli_auth"
	"github.com/speakeasy-api/gram/server/internal/auth/sessions"
	"github.com/speakeasy-api/gram/server/internal/authztest"
	"github.com/speakeasy-api/gram/server/internal/cliauth"
	"github.com/speakeasy-api/gram/server/internal/constants"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/oops"
)

// A plain org member completes the full authorize→redeem PKCE exchange.
func TestAuthorize_MemberSessionSucceeds(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	verifier, challenge := pkcePair(t)

	authorized, err := ti.service.Authorize(ctx, &gen.AuthorizePayload{
		CodeChallenge:       challenge,
		CodeChallengeMethod: "S256",
		CallbackURL:         "http://127.0.0.1:5555/callback?state=test-state",
		OrganizationID:      new(mockidp.MockOrgID),
		ProjectSlug:         nil,
		KeyScope:            "agent_user",
		SessionToken:        nil,
	})
	require.NoError(t, err)
	require.NotEmpty(t, authorized.Code)
	require.Positive(t, authorized.ExpiresIn)
	require.Contains(t, authorized.RedirectURL, "http://127.0.0.1:5555/callback?")
	require.Contains(t, authorized.RedirectURL, "code="+authorized.Code)
	require.Contains(t, authorized.RedirectURL, "state=test-state")

	redeemed, err := ti.service.Redeem(ctx, &gen.RedeemPayload{
		Code:         authorized.Code,
		CodeVerifier: verifier,
	})
	require.NoError(t, err)
	require.True(t, strings.HasPrefix(redeemed.AccessToken, "gram_local_"))
	require.Equal(t, mockidp.MockUserEmail, redeemed.UserEmail)
	require.NotEmpty(t, redeemed.ProjectSlug)
}

// Organization membership, not org:read, authorizes self-service enrollment.
func TestAuthorize_MemberWithoutGrantsSucceeds(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	ctx = authztest.WithExactGrants(t, ctx)
	_, challenge := pkcePair(t)

	authorized, err := ti.service.Authorize(ctx, &gen.AuthorizePayload{
		CodeChallenge:       challenge,
		CodeChallengeMethod: "S256",
		CallbackURL:         "http://127.0.0.1:5555/callback",
		OrganizationID:      nil,
		ProjectSlug:         nil,
		KeyScope:            "agent_user",
		SessionToken:        nil,
	})
	require.NoError(t, err)
	require.NotEmpty(t, authorized.Code)
}

// An admin impersonating the active org via a support session is refused.
func TestAuthorize_ImpersonatingAdminSupportSessionBlocked(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	authCtx.IsAdmin = true
	authCtx.SupportOrganizationID = authCtx.ActiveOrganizationID
	ctx = contextvalues.WithValidatedSupportSession(ctx, authCtx)

	_, challenge := pkcePair(t)
	_, err := ti.service.Authorize(ctx, &gen.AuthorizePayload{
		CodeChallenge:       challenge,
		CodeChallengeMethod: "S256",
		CallbackURL:         "http://127.0.0.1:5555/callback",
		OrganizationID:      nil,
		ProjectSlug:         nil,
		KeyScope:            "agent_user",
		SessionToken:        nil,
	})
	requireOopsCode(t, err, oops.CodeForbidden)
	require.ErrorContains(t, err, "impersonating an organization")
}

// A support session opened against another org must not block an admin's
// own-org enrollment.
func TestAuthorize_AdminWithSupportSessionElsewhereOnOwnOrgSucceeds(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	authCtx.IsAdmin = true
	authCtx.SupportOrganizationID = "customer-org"
	ctx = contextvalues.WithValidatedSupportSession(ctx, authCtx)

	_, challenge := pkcePair(t)
	authorized, err := ti.service.Authorize(ctx, &gen.AuthorizePayload{
		CodeChallenge:       challenge,
		CodeChallengeMethod: "S256",
		CallbackURL:         "http://127.0.0.1:5555/callback",
		OrganizationID:      nil,
		ProjectSlug:         nil,
		KeyScope:            "agent_user",
		SessionToken:        nil,
	})
	require.NoError(t, err)
	require.NotEmpty(t, authorized.Code)
}

// Support authority only takes effect for admins; a non-admin member with a
// support org recorded on the session still enrolls fine.
func TestAuthorize_NonAdminWithSupportOrgSucceeds(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	authCtx.SupportOrganizationID = authCtx.ActiveOrganizationID
	ctx = contextvalues.WithValidatedSupportSession(ctx, authCtx)

	_, challenge := pkcePair(t)
	authorized, err := ti.service.Authorize(ctx, &gen.AuthorizePayload{
		CodeChallenge:       challenge,
		CodeChallengeMethod: "S256",
		CallbackURL:         "http://127.0.0.1:5555/callback",
		OrganizationID:      nil,
		ProjectSlug:         nil,
		KeyScope:            "agent_user",
		SessionToken:        nil,
	})
	require.NoError(t, err)
	require.NotEmpty(t, authorized.Code)
}

// A WorkOS user-impersonation session is refused.
func TestAuthorize_ImpersonatedUserSessionBlocked(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)

	ctx = authenticateSession(t, ctx, ti, sessions.Session{
		SessionID:            uuid.NewString(),
		UserID:               mockidp.MockUserID,
		ActiveOrganizationID: mockidp.MockOrgID,
		WorkOSSessionID:      "",
		ImpersonatorEmail:    "support-admin@speakeasy.com",
	})

	_, challenge := pkcePair(t)
	_, err := ti.service.Authorize(ctx, &gen.AuthorizePayload{
		CodeChallenge:       challenge,
		CodeChallengeMethod: "S256",
		CallbackURL:         "http://127.0.0.1:5555/callback",
		OrganizationID:      nil,
		ProjectSlug:         nil,
		KeyScope:            "agent_user",
		SessionToken:        nil,
	})
	requireOopsCode(t, err, oops.CodeForbidden)
	require.ErrorContains(t, err, "impersonating a user")
}

// An admin parked on a non-member org without a live support session never
// reaches the handler: session authentication itself refuses. Pinned here so a
// relaxation upstream shows up as a cliauth failure — the membership backstop
// in Authorize is the second line of defense, not the first.
func TestAuthorize_AdminSessionOnNonMemberOrgRefusedAtAuth(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)

	adminID := seedUser(t, ctx, ti.conn, "test-admin-"+uuid.NewString()[:8], "admin@speakeasy.com", true)
	customerOrgID := uuid.NewString()
	seedOrgMetadata(t, ctx, ti.conn, customerOrgID, "Customer Org", "customer-org-"+customerOrgID[:8])

	session := sessions.Session{
		SessionID:            uuid.NewString(),
		UserID:               adminID,
		ActiveOrganizationID: customerOrgID,
		WorkOSSessionID:      "",
		ImpersonatorEmail:    "",
	}
	require.NoError(t, ti.sessionManager.StoreSession(ctx, session))

	_, err := ti.sessionManager.Authenticate(ctx, session.SessionID)
	requireOopsCode(t, err, oops.CodeForbidden)
}

// The shared demo org has no memberships; devices must never enroll there.
func TestAuthorize_DemoOrgSessionBlocked(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)

	seedOrgMetadata(t, ctx, ti.conn, constants.DemoOrganizationID, "Acme Demo Workspace", "acme-demo")

	ctx = authenticateSession(t, ctx, ti, sessions.Session{
		SessionID:            uuid.NewString(),
		UserID:               mockidp.MockUserID,
		ActiveOrganizationID: constants.DemoOrganizationID,
		WorkOSSessionID:      "",
		ImpersonatorEmail:    "",
	})

	_, challenge := pkcePair(t)
	_, err := ti.service.Authorize(ctx, &gen.AuthorizePayload{
		CodeChallenge:       challenge,
		CodeChallengeMethod: "S256",
		CallbackURL:         "http://127.0.0.1:5555/callback",
		OrganizationID:      nil,
		ProjectSlug:         nil,
		KeyScope:            "agent_user",
		SessionToken:        nil,
	})
	requireOopsCode(t, err, oops.CodeForbidden)
	require.ErrorContains(t, err, "requires membership")
}

func TestAuthorize_CallbackURLValidation(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	_, challenge := pkcePair(t)

	t.Run("accepts loopback http and https callbacks", func(t *testing.T) {
		t.Parallel()

		for _, callback := range []string{
			"http://127.0.0.1:5555/callback?state=tok",
			"http://localhost:3000/callback",
			"http://[::1]:5555/callback",
			"https://127.0.0.1:8443/callback",
		} {
			res, err := ti.service.Authorize(ctx, &gen.AuthorizePayload{
				CodeChallenge:       challenge,
				CodeChallengeMethod: "S256",
				CallbackURL:         callback,
				OrganizationID:      nil,
				ProjectSlug:         nil,
				KeyScope:            "agent_user",
				SessionToken:        nil,
			})
			require.NoError(t, err, "callback=%s", callback)
			require.NotEmpty(t, res.Code)
			require.Contains(t, res.RedirectURL, "code="+res.Code)
		}
	})

	for _, tc := range []struct {
		name     string
		callback string
	}{
		{"empty callback", ""},
		{"remote https host", "https://attacker.example/callback"},
		{"remote http host", "http://127.0.0.1.attacker.example/callback"},
		{"userinfo spoofing", "http://evil@127.0.0.1:5555/callback"},
		{"fragment disallowed", "http://127.0.0.1:5555/callback#frag"},
		{"javascript scheme", "javascript:alert(1)"},
		{"non-loopback 0.0.0.0", "http://0.0.0.0:5555/callback"},
		{"zero port", "http://127.0.0.1:0/callback"},
		{"port out of range", "http://127.0.0.1:70000/callback"},
		{"semicolon query separator", "http://127.0.0.1:5555/callback?state=first;second"},
	} {
		t.Run("rejects "+tc.name, func(t *testing.T) {
			t.Parallel()

			_, err := ti.service.Authorize(ctx, &gen.AuthorizePayload{
				CodeChallenge:       challenge,
				CodeChallengeMethod: "S256",
				CallbackURL:         tc.callback,
				OrganizationID:      nil,
				ProjectSlug:         nil,
				KeyScope:            "agent_user",
				SessionToken:        nil,
			})
			requireOopsCode(t, err, oops.CodeBadRequest)
		})
	}
}

func TestAuthorize_RejectsConfirmedOrganizationMismatch(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	_, challenge := pkcePair(t)

	for _, tc := range []struct {
		name  string
		orgID string
	}{
		{"different organization", "other-organization"},
		{"explicitly empty organization", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			res, err := ti.service.Authorize(ctx, &gen.AuthorizePayload{
				CodeChallenge:       challenge,
				CodeChallengeMethod: "S256",
				CallbackURL:         "http://127.0.0.1:5555/callback",
				OrganizationID:      new(tc.orgID),
				ProjectSlug:         nil,
				KeyScope:            "agent_user",
				SessionToken:        nil,
			})
			require.Nil(t, res)
			requireOopsCode(t, err, oops.CodeConflict)
		})
	}
}

func TestRedeem_RequiresMatchingPKCEVerifierAndSingleUse(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)

	t.Run("missing code_verifier refused", func(t *testing.T) {
		t.Parallel()

		_, challenge := pkcePair(t)
		authorized, err := ti.service.Authorize(ctx, &gen.AuthorizePayload{
			CodeChallenge:       challenge,
			CodeChallengeMethod: "S256",
			CallbackURL:         "http://127.0.0.1:5555/callback",
			OrganizationID:      nil,
			ProjectSlug:         nil,
			KeyScope:            "agent_user",
			SessionToken:        nil,
		})
		require.NoError(t, err)

		_, err = ti.service.Redeem(ctx, &gen.RedeemPayload{
			Code:         authorized.Code,
			CodeVerifier: "",
		})
		requireOopsCode(t, err, oops.CodeUnauthorized)
	})

	t.Run("wrong code_verifier refused and burns code", func(t *testing.T) {
		t.Parallel()

		verifier, challenge := pkcePair(t)
		otherVerifier, _ := pkcePair(t)

		authorized, err := ti.service.Authorize(ctx, &gen.AuthorizePayload{
			CodeChallenge:       challenge,
			CodeChallengeMethod: "S256",
			CallbackURL:         "http://127.0.0.1:5555/callback",
			OrganizationID:      nil,
			ProjectSlug:         nil,
			KeyScope:            "agent_user",
			SessionToken:        nil,
		})
		require.NoError(t, err)

		_, err = ti.service.Redeem(ctx, &gen.RedeemPayload{
			Code:         authorized.Code,
			CodeVerifier: otherVerifier,
		})
		requireOopsCode(t, err, oops.CodeUnauthorized)

		// Even the genuine verifier cannot redeem a code burned by a failed attempt.
		_, err = ti.service.Redeem(ctx, &gen.RedeemPayload{
			Code:         authorized.Code,
			CodeVerifier: verifier,
		})
		requireOopsCode(t, err, oops.CodeUnauthorized)
	})
}

func TestAuthorizeHTTP_RejectsNonLoopbackCallbackAndMissingPKCE(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	require.NotNil(t, authCtx.SessionID)

	_, challenge := pkcePair(t)

	tests := []struct {
		name       string
		body       map[string]any
		wantStatus int
	}{
		{
			name: "non-loopback https callback refused",
			body: map[string]any{
				"code_challenge":        challenge,
				"code_challenge_method": "S256",
				"callback_url":          "https://attacker.example/callback",
			},
			wantStatus: http.StatusBadRequest,
		},
		{
			name: "missing callback_url refused",
			body: map[string]any{
				"code_challenge":        challenge,
				"code_challenge_method": "S256",
			},
			wantStatus: http.StatusBadRequest,
		},
		{
			name: "missing code_challenge refused",
			body: map[string]any{
				"code_challenge_method": "S256",
				"callback_url":          "http://127.0.0.1:5555/callback",
			},
			wantStatus: http.StatusBadRequest,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			// Each subtest attaches its own muxer: goa's generated error
			// encoder is not safe for concurrent use across requests.
			mux := goahttp.NewMuxer()
			cliauth.Attach(mux, ti.service)

			raw, err := json.Marshal(tc.body)
			require.NoError(t, err)

			req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/rpc/cliAuth.authorize", bytes.NewReader(raw))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Gram-Session", *authCtx.SessionID)
			w := httptest.NewRecorder()
			mux.ServeHTTP(w, req)

			require.Equal(t, tc.wantStatus, w.Code, "body=%s", w.Body.String())
		})
	}
}
