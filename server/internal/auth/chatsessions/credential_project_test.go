package chatsessions_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/contextvalues"
)

func TestManagerAuthorize_RecordsCredentialProject(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	mgr, _, _ := newTestManager(t)

	claims := testClaims()
	token, _, err := mgr.GenerateToken(ctx, claims, "https://example.com", 3600)
	require.NoError(t, err)

	authorizedCtx, err := mgr.Authorize(ctx, token)
	require.NoError(t, err)

	bound, ok := contextvalues.CredentialProject(authorizedCtx)
	require.True(t, ok)
	require.Equal(t, claims.ProjectID, bound.String())
}
