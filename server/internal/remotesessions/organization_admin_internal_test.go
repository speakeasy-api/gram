package remotesessions

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/authztest"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/thirdparty/workos"
)

// Decide evaluates no grants for a legacy API key, so a producer key would
// otherwise count as an organization admin and could change the bindings of
// every project on an organization inbound session issuer.
func TestActorIsOrganizationAdmin_FalseForLegacyAPIKey(t *testing.T) {
	t.Parallel()

	logger := testenv.NewLogger(t)
	s := &Service{authz: authz.NewEngine(logger, nil, authztest.ChallengeLoggingAlwaysDisabled, workos.NewStubClient())}
	ctx := contextvalues.WithLegacyAPIKeyAuthorization(t.Context(), &contextvalues.AuthContext{
		ActiveOrganizationID: "org_acme",
		UserID:               "user_key_creator",
		APIKeyID:             uuid.NewString(),
		APIKeyScopes:         []string{"producer"},
		AccountType:          "enterprise",
	})

	decision, err := s.authz.Decide(authz.WithoutChallenges(ctx), authz.Org(authz.OrgIDFrom("org_acme")).Admin())
	require.NoError(t, err)
	require.True(t, decision.AllAllowed, "Decide lets the key through, which is why the helper has to refuse it")

	isAdmin, err := s.actorIsOrganizationAdmin(ctx, "org_acme")
	require.NoError(t, err)
	require.False(t, isAdmin)
}
