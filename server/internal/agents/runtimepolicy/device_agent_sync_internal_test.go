package runtimepolicy

import (
	"testing"

	"github.com/stretchr/testify/require"

	accessrepo "github.com/speakeasy-api/gram/server/internal/access/repo"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

func TestAgentPolicy_AdminRoleDoesNotGiveDeviceAgentSync(t *testing.T) {
	t.Parallel()

	adminRow := accessrepo.GetPrincipalGrantsRow{
		PrincipalUrn: urn.NewPrincipal(urn.PrincipalTypeRole, "global:admin"),
		Scope:        string(authz.ScopeOrgAdmin),
		Selectors:    []byte(`{"resource_kind":"org","resource_id":"org_1"}`),
		Inferred:     false,
	}

	_, kept := normalizeAgentPolicyGrant(adminRow)
	require.False(t, kept, "agents never hold org:admin, so it cannot cover device agent sync for them")

	syncRow := adminRow
	syncRow.Scope = string(authz.ScopeDeviceAgentSync)
	syncRow.Selectors = []byte(`{"resource_kind":"device_agent","resource_id":"org_1"}`)
	grant, kept := normalizeAgentPolicyGrant(syncRow)
	require.True(t, kept)
	require.True(t, authz.GrantsSatisfy([]authz.Grant{grant}, authz.DeviceAgents(authz.OrgIDFrom("org_1")).Sync()))
}

func TestDelegableGrants_OwnerAndCallerWithOrgAdminCanPassOnDeviceAgentSync(t *testing.T) {
	t.Parallel()

	agent := []authz.Grant{authz.NewGrant(authz.ScopeDeviceAgentSync, "org_1")}
	admin := []authz.Grant{authz.NewGrant(authz.ScopeOrgAdmin, "org_1")}
	otherAdmin := []authz.Grant{authz.NewGrant(authz.ScopeOrgAdmin, "org_2")}

	grants, err := DelegableGrants(agent, admin, admin)
	require.NoError(t, err)
	require.Equal(t, agent, grants)

	grants, err = DelegableGrants(agent, otherAdmin, admin)
	require.NoError(t, err)
	require.Empty(t, grants)
}
