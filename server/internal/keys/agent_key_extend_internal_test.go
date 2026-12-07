package keys

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/agents/runtimepolicy"
	"github.com/speakeasy-api/gram/server/internal/authz"
)

// A key whose stored policy still names org:device_agent_sync can gain a
// server: the old name would be refused when the policy is rebuilt.
func TestWithGrants_RenamesTheOldDeviceAgentSyncName(t *testing.T) {
	t.Parallel()

	stored := []runtimepolicy.DelegatedPolicyGrant{{
		Scope:    "org:device_agent_sync",
		Selector: authz.Selector{authz.SelectorKeyResourceKind: authz.ResourceKindOrg, authz.SelectorKeyResourceID: authz.WildcardResource},
	}}
	addition := authz.NewGrant(authz.ScopeMCPConnect, "server_1")

	merged, added := withGrants(stored, []authz.Grant{addition})

	require.Equal(t, []authz.Grant{authz.NewGrant(authz.ScopeDeviceAgentSync, authz.WildcardResource), addition}, merged)
	require.Equal(t, []authz.Grant{addition}, added)
	_, err := runtimepolicy.NewDelegatedPolicy(runtimepolicy.CurrentDelegatedPolicyVersion, merged)
	require.NoError(t, err)
}
