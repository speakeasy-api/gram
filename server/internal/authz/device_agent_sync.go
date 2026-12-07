package authz

import "maps"

// org:admin covered device agent sync before sync moved to the device_agent
// type, and it still does for people. A device agent resource is its
// organization, so org:admin on org "o1" covers device_agent:sync on "o1":
// Check.expand accepts it, and GrantSelectorFor lets delegation compare the two.
// Agents never hold org:admin, so they still need sync granted to them directly.

// GrantSelectorFor returns grant's selector as it applies to scope. For
// example, an org:admin grant on org "o1" applies to device_agent:sync as the
// device_agent resource "o1". Every other grant keeps its own selector.
func GrantSelectorFor(grant Grant, scope Scope) Selector {
	if grant.Scope != ScopeOrgAdmin || scope != ScopeDeviceAgentSync || grant.Selector[SelectorKeyResourceKind] != ResourceKindOrg {
		return grant.Selector
	}
	selector := maps.Clone(grant.Selector)
	selector[SelectorKeyResourceKind] = ResourceKindForScope(ScopeDeviceAgentSync)
	return selector
}
