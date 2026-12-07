package authz

import "maps"

// oldDeviceAgentSync is the name device_agent:sync had before it moved to the
// device_agent type. Rows written before the rename keep it until a SQL script
// rewrites them after deploy.
const oldDeviceAgentSync Scope = "org:device_agent_sync"

// CurrentGrant returns grant under its permission's current name, keeping the
// resource id. For example, a stored org:device_agent_sync grant on org "o1"
// loads as device_agent:sync on the device_agent resource "o1".
func CurrentGrant(grant Grant) Grant {
	if grant.Scope != oldDeviceAgentSync {
		return grant
	}
	selector := maps.Clone(grant.Selector)
	if selector == nil {
		selector = Selector{}
	}
	selector[SelectorKeyResourceKind] = ResourceKindForScope(ScopeDeviceAgentSync)
	grant.Scope = ScopeDeviceAgentSync
	grant.Selector = selector
	return grant
}
