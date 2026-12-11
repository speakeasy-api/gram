package usersessions_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	sessionsgen "github.com/speakeasy-api/gram/server/gen/user_sessions"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/oops"
)

func TestMintUserSession_RefusesLegacyImpersonatedSession(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	gateway, _ := createIssuerGatedMintMetaServer(t, ctx, ti, "mint-impersonated")
	ctx = withExactAuthzGrants(t, ctx, ti.conn, authz.NewGrant(authz.ScopeMCPConnect, gateway.ID.String()))
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	legacyCtx := contextvalues.WithValidatedGramSession(ctx, authCtx, true)

	got, err := ti.service.MintUserSession(legacyCtx, &sessionsgen.MintUserSessionPayload{MetaMcpServerID: conv.PtrEmpty(gateway.ID.String())})
	require.Nil(t, got)
	requireOopsCode(t, err, oops.CodeForbidden)

	_, err = ti.service.MintUserSession(ctx, &sessionsgen.MintUserSessionPayload{MetaMcpServerID: conv.PtrEmpty(gateway.ID.String())})
	require.NoError(t, err, "the member's own session still mints")
}
