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

func TestRemoveFromSchemaLeavesOutGatewayOwnedParameters(t *testing.T) {
	t.Parallel()

	owned := toolparams.NewGatewayOwned()
	owned.AddAPIKey("query", "api_key")
	schema := []byte(`{"type":"object","required":["headerParameters","queryParameters"],"properties":{
		"headerParameters":{"type":"object","required":["Authorization"],"properties":{"Authorization":{"type":"string"},"X-Trace":{"type":"string"}}},
		"queryParameters":{"type":"object","required":["api_key","page"],"properties":{"api_key":{"type":"string"},"page":{"type":"integer","maximum":9007199254740993}}}
	}}`)

	out, err := owned.RemoveFromSchema(schema)
	require.NoError(t, err)
	require.JSONEq(t, `{"type":"object","required":["queryParameters"],"properties":{
		"headerParameters":{"type":"object","properties":{"X-Trace":{"type":"string"}}},
		"queryParameters":{"type":"object","required":["page"],"properties":{"page":{"type":"integer","maximum":9007199254740993}}}
	}}`, string(out))
	require.Contains(t, string(out), "9007199254740993")
}

func TestRemoveFromSchemaReturnsSchemaUnchanged(t *testing.T) {
	t.Parallel()

	schema := []byte(`{"type":"object","properties":{"body":{"type":"object"}}}`)
	out, err := toolparams.NewGatewayOwned().RemoveFromSchema(schema)
	require.NoError(t, err)
	require.Equal(t, string(schema), string(out))

	_, err = toolparams.NewGatewayOwned().RemoveFromSchema([]byte(`{} {}`))
	require.Error(t, err)
	_, err = toolparams.NewGatewayOwned().RemoveFromSchema([]byte(`[]`))
	require.Error(t, err)
}
