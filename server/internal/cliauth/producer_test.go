package cliauth_test

import (
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	mockidp "github.com/speakeasy-api/gram/dev-idp/pkg/testidp"
	gen "github.com/speakeasy-api/gram/server/gen/cli_auth"
	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/audit/audittest"
	"github.com/speakeasy-api/gram/server/internal/auth"
	"github.com/speakeasy-api/gram/server/internal/auth/sessions"
	"github.com/speakeasy-api/gram/server/internal/authztest"
	"github.com/speakeasy-api/gram/server/internal/constants"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	keysrepo "github.com/speakeasy-api/gram/server/internal/keys/repo"
	"github.com/speakeasy-api/gram/server/internal/oops"
)

// An org admin's producer code redeems for an organization-wide producer key,
// stored and audited the way keys.create stores one for the dashboard.
func TestAuthorize_ProducerKeyForAdmin(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	ctx = authztest.WithAdminGrants(ctx)
	verifier, challenge := pkcePair(t)

	authorized, err := ti.service.Authorize(ctx, &gen.AuthorizePayload{
		CodeChallenge:       challenge,
		CodeChallengeMethod: "S256",
		CallbackURL:         "http://127.0.0.1:5555/callback?state=cli-state",
		OrganizationID:      nil,
		ProjectSlug:         nil,
		KeyScope:            "producer",
		SessionToken:        nil,
	})
	require.NoError(t, err)
	require.Contains(t, authorized.RedirectURL, "http://127.0.0.1:5555/callback?")
	require.Contains(t, authorized.RedirectURL, "code="+authorized.Code)
	require.Contains(t, authorized.RedirectURL, "state=cli-state")

	redeemed, err := ti.service.Redeem(ctx, &gen.RedeemPayload{
		Code:         authorized.Code,
		CodeVerifier: verifier,
	})
	require.NoError(t, err)
	require.True(t, strings.HasPrefix(redeemed.AccessToken, "gram_local_"))
	require.NotEmpty(t, redeemed.ProjectSlug)

	keyHash, err := auth.GetAPIKeyHash(redeemed.AccessToken)
	require.NoError(t, err)

	key, err := keysrepo.New(ti.conn).GetAPIKeyByKeyHash(ctx, keyHash)
	require.NoError(t, err)
	require.False(t, key.ProjectID.Valid, "a CLI producer key is organization-wide")
	require.Equal(t, []string{auth.APIKeyScopeProducer.String()}, key.Scopes)
	require.True(t, strings.HasPrefix(key.Name, "CLI Key (Generated) - "))

	record, err := audittest.LatestAuditLogByActionAndSubject(ctx, ti.conn, audit.ActionKeyCreate, key.ID.String())
	require.NoError(t, err)
	require.Equal(t, key.ID.String(), record.SubjectID)
	created, err := audittest.AuditLogCountByAction(ctx, ti.conn, audit.ActionKeyCreate)
	require.NoError(t, err)
	require.Equal(t, int64(1), created, "minting the key writes exactly one key.create audit row")
}

// Producer keys take org:admin, so a member without it cannot get a producer
// code through the CLI flow any more than through the dashboard.
func TestAuthorize_ProducerKeyRequiresOrgAdmin(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	ctx = authztest.WithExactGrants(t, ctx)
	_, challenge := pkcePair(t)

	_, err := ti.service.Authorize(ctx, &gen.AuthorizePayload{
		CodeChallenge:       challenge,
		CodeChallengeMethod: "S256",
		CallbackURL:         "http://127.0.0.1:5555/callback",
		OrganizationID:      nil,
		ProjectSlug:         nil,
		KeyScope:            "producer",
		SessionToken:        nil,
	})
	requireOopsCode(t, err, oops.CodeForbidden)
}

func TestAuthorize_UnknownKeyScopeRejected(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	_, challenge := pkcePair(t)

	_, err := ti.service.Authorize(ctx, &gen.AuthorizePayload{
		CodeChallenge:       challenge,
		CodeChallengeMethod: "S256",
		CallbackURL:         "http://127.0.0.1:5555/callback",
		OrganizationID:      nil,
		ProjectSlug:         nil,
		KeyScope:            "consumer",
		SessionToken:        nil,
	})
	requireOopsCode(t, err, oops.CodeBadRequest)
}

// Any member of the active organization (without org:admin) can authorize a
// hooks key code and redeem it with the matching PKCE verifier.
func TestAuthorize_HooksKeyForMemberWithoutAdminGrants(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	ctx = authztest.WithExactGrants(t, ctx)
	verifier, challenge := pkcePair(t)

	authorized, err := ti.service.Authorize(ctx, &gen.AuthorizePayload{
		CodeChallenge:       challenge,
		CodeChallengeMethod: "S256",
		CallbackURL:         "http://127.0.0.1:5555/callback?state=hooks-state",
		OrganizationID:      nil,
		ProjectSlug:         nil,
		KeyScope:            "hooks",
		SessionToken:        nil,
	})
	require.NoError(t, err)
	require.Contains(t, authorized.RedirectURL, "http://127.0.0.1:5555/callback?")
	require.Contains(t, authorized.RedirectURL, "code="+authorized.Code)
	require.Contains(t, authorized.RedirectURL, "state=hooks-state")

	redeemed, err := ti.service.Redeem(ctx, &gen.RedeemPayload{
		Code:         authorized.Code,
		CodeVerifier: verifier,
	})
	require.NoError(t, err)
	require.True(t, strings.HasPrefix(redeemed.AccessToken, "gram_local_"))
	require.NotEmpty(t, redeemed.ProjectSlug)
	require.NotNil(t, redeemed.OrganizationID)
	require.NotEmpty(t, *redeemed.OrganizationID)

	keyHash, err := auth.GetAPIKeyHash(redeemed.AccessToken)
	require.NoError(t, err)

	key, err := keysrepo.New(ti.conn).GetAPIKeyByKeyHash(ctx, keyHash)
	require.NoError(t, err)
	require.False(t, key.ProjectID.Valid, "a hooks key is organization-wide")
	require.Equal(t, []string{auth.APIKeyScopeHooks.String()}, key.Scopes)
	require.True(t, strings.HasPrefix(key.Name, "Hooks Key (Generated) - "))
	require.Equal(t, key.OrganizationID, *redeemed.OrganizationID)

	record, err := audittest.LatestAuditLogByActionAndSubject(ctx, ti.conn, audit.ActionKeyCreate, key.ID.String())
	require.NoError(t, err)
	require.Equal(t, key.ID.String(), record.SubjectID)
}

func TestAuthorize_HooksAndProducerRefuseImpersonatedAndNonMemberSessions(t *testing.T) {
	t.Parallel()

	for _, keyScope := range []string{"hooks", "producer"} {
		t.Run(keyScope+"/support session refused", func(t *testing.T) {
			t.Parallel()
			ctx, ti := newTestService(t)
			ctx = authztest.WithAdminGrants(ctx)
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
				KeyScope:            keyScope,
				SessionToken:        nil,
			})
			requireOopsCode(t, err, oops.CodeForbidden)
			require.ErrorContains(t, err, "impersonating an organization")
		})

		t.Run(keyScope+"/impersonated user session refused", func(t *testing.T) {
			t.Parallel()
			ctx, ti := newTestService(t)
			ctx = authenticateSession(t, ctx, ti, sessions.Session{
				SessionID:            uuid.NewString(),
				UserID:               mockidp.MockUserID,
				ActiveOrganizationID: mockidp.MockOrgID,
				WorkOSSessionID:      "",
				ImpersonatorEmail:    "support-admin@speakeasy.com",
			})
			ctx = authztest.WithAdminGrants(ctx)

			_, challenge := pkcePair(t)
			_, err := ti.service.Authorize(ctx, &gen.AuthorizePayload{
				CodeChallenge:       challenge,
				CodeChallengeMethod: "S256",
				CallbackURL:         "http://127.0.0.1:5555/callback",
				OrganizationID:      nil,
				ProjectSlug:         nil,
				KeyScope:            keyScope,
				SessionToken:        nil,
			})
			requireOopsCode(t, err, oops.CodeForbidden)
			require.ErrorContains(t, err, "impersonating a user")
		})

		t.Run(keyScope+"/demo org without membership refused", func(t *testing.T) {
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
			ctx = authztest.WithAdminGrants(ctx)

			_, challenge := pkcePair(t)
			_, err := ti.service.Authorize(ctx, &gen.AuthorizePayload{
				CodeChallenge:       challenge,
				CodeChallengeMethod: "S256",
				CallbackURL:         "http://127.0.0.1:5555/callback",
				OrganizationID:      nil,
				ProjectSlug:         nil,
				KeyScope:            keyScope,
				SessionToken:        nil,
			})
			requireOopsCode(t, err, oops.CodeForbidden)
			require.ErrorContains(t, err, "requires membership")
		})
	}
}
