package risk_test

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	goa "goa.design/goa/v3/pkg"
	"goa.design/goa/v3/security"

	"github.com/speakeasy-api/gram/server/internal/auth"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	keysrepo "github.com/speakeasy-api/gram/server/internal/keys/repo"
)

func TestAPIKeyAuth_MemberDeviceAgentKeyFilesBypassRequest(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestRiskService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)

	key, keyHash, keyPrefix, err := auth.GenerateAPIKeyMaterial(auth.APIKeyPrefix("local"))
	require.NoError(t, err)
	_, err = keysrepo.New(ti.conn).CreateAPIKey(ctx, keysrepo.CreateAPIKeyParams{
		OrganizationID:  authCtx.ActiveOrganizationID,
		ProjectID:       uuid.NullUUID{UUID: uuid.Nil, Valid: false},
		CreatedByUserID: authCtx.UserID,
		Name:            "device-agent-key",
		KeyPrefix:       keyPrefix,
		KeyHash:         keyHash,
		Scopes:          []string{"agent_user"},
	})
	require.NoError(t, err)

	scheme := &security.APIKeyScheme{Name: "apikey", Scopes: []string{"agent_user"}, RequiredScopes: []string{"agent_user"}}
	_, err = ti.service.APIKeyAuth(context.WithValue(t.Context(), goa.MethodKey, "createRiskPolicyBypassRequest"), key, scheme)
	require.NoError(t, err)
}
