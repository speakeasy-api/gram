package toolparams_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/toolparams"
)

func TestGatewayOwnedHeaders(t *testing.T) {
	t.Parallel()

	owned := toolparams.NewGatewayOwned()
	owned.AddAPIKey("header", "X-API-KEY")
	owned.AddAPIKey("query", "api_key")
	owned.AddAPIKey("cookie", "session")

	for _, name := range []string{"Authorization", "cookie", "x-forwarded-for", "Proxy-Authorization", "X-Real-Ip", "Content-Type", "x-api-key"} {
		require.True(t, owned.Header(name), "header %s must belong to the gateway", name)
	}
	for _, name := range []string{"X-Request-Id", "Accept", "session", "api_key"} {
		require.False(t, owned.Header(name), "header %s must not belong to the gateway", name)
	}

	require.True(t, owned.Query("api_key"))
	require.False(t, owned.Query("API_KEY"))
	require.False(t, owned.Query("session"))
	require.False(t, owned.Query("X-API-KEY"))
}
