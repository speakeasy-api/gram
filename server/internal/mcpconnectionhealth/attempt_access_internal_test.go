package mcpconnectionhealth

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// A detail read after the check is shown only if every server and member it
// names was authorized; one added since makes it not found.
func TestOnlyAuthorized(t *testing.T) {
	t.Parallel()
	authorized := map[string]bool{"gateway": true, "issuer": true}
	require.True(t, onlyAuthorized([]string{"gateway", "issuer"}, authorized))
	require.True(t, onlyAuthorized(nil, authorized))
	require.False(t, onlyAuthorized([]string{"gateway", "new-member"}, authorized))
	require.False(t, onlyAuthorized([]string{"gateway"}, nil))
}
