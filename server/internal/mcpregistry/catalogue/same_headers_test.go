package catalogue_test

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/mcpregistry/catalogue"
)

func TestSameHeadersTreatsEmptyListsAsNoHeaders(t *testing.T) {
	t.Parallel()

	remote := func(headers string) catalogue.Remote {
		r := catalogue.Remote{Type: "streamable-http", URL: "https://mcp.example.com/mcp", Headers: nil}
		if headers != "" {
			r.Headers = json.RawMessage(headers)
		}
		return r
	}
	key := `[{"name":"X-Key","isRequired":true}]`

	require.True(t, remote("").SameHeaders(remote("[]")))
	require.True(t, remote("null").SameHeaders(remote("")))
	require.True(t, remote(key).SameHeaders(remote(`[ {"isRequired":true, "name":"X-Key"} ]`)))
	require.False(t, remote("").SameHeaders(remote(key)))
	require.False(t, remote("[]").SameHeaders(remote(key)))
}
