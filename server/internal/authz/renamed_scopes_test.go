package authz

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/access/repo"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

func TestCurrentGrant_OldDeviceAgentSyncNameStillAuthorizes(t *testing.T) {
	t.Parallel()

	stored := NewGrantWithSelector("org:device_agent_sync", Selector{
		SelectorKeyResourceKind: ResourceKindOrg,
		SelectorKeyResourceID:   "org_1",
	})

	current := CurrentGrant(stored)

	require.Equal(t, NewGrant(ScopeDeviceAgentSync, "org_1"), current)
	require.True(t, GrantsSatisfy([]Grant{current}, DeviceAgents(OrgIDFrom("org_1")).Sync()))
	require.False(t, GrantsSatisfy([]Grant{current}, DeviceAgents(OrgIDFrom("org_2")).Sync()))
	require.Equal(t, ResourceKindOrg, stored.Selector[SelectorKeyResourceKind], "the stored grant must not change")
}

func TestCurrentGrant_LeavesOtherGrantsAlone(t *testing.T) {
	t.Parallel()

	grant := NewGrant(ScopeOrgHooksIngest, "org_1")

	require.Equal(t, grant, CurrentGrant(grant))
}

func TestScopedGrantsFromGrantRows_ShowsTheOldDeviceAgentSyncNameAsTheNewOne(t *testing.T) {
	t.Parallel()

	scoped, err := scopedGrantsFromGrantRows([]repo.GetPrincipalGrantsRow{{
		PrincipalUrn: urn.NewPrincipal(urn.PrincipalTypeRole, "global:admin"),
		Scope:        "org:device_agent_sync",
		Selectors:    []byte(`{"resource_kind":"org","resource_id":"org_1"}`),
		Inferred:     false,
	}})
	require.NoError(t, err)

	require.Len(t, scoped, 1)
	require.Equal(t, string(ScopeDeviceAgentSync), scoped[0].Scope)
	require.Equal(t, []Selector{{SelectorKeyResourceKind: ResourceKindForScope(ScopeDeviceAgentSync), SelectorKeyResourceID: "org_1"}}, scoped[0].Selectors)
}
