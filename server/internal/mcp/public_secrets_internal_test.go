package mcp

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/remotemcp/proxy"
)

// Only headers that send a credential the organization stored are named, and
// a resolved upstream token replaces the configured Authorization, which is
// then not sent.
func TestStoredCredentialHeaderNames(t *testing.T) {
	t.Parallel()

	headers := []proxy.ConfiguredHeader{
		{Name: "X-Api-Key", StaticValue: "stored", IsSecret: true},
		{Name: " authorization ", StaticValue: "Bearer stored"},
		{Name: "X-Region", StaticValue: "eu"},
		{Name: "X-Caller-Key", ValueFromRequestHeader: "X-Caller-Key", IsSecret: true},
		{Name: "X-Empty-Secret", StaticValue: "", IsSecret: true},
	}

	require.Equal(t, []string{"X-Api-Key", " authorization "}, storedCredentialHeaderNames(headers, false))
	require.Equal(t, []string{"X-Api-Key"}, storedCredentialHeaderNames(headers, true))
	require.Empty(t, storedCredentialHeaderNames(nil, false))
}
