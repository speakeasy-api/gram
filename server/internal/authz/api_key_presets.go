package authz

import (
	"fmt"

	"github.com/google/uuid"
)

// APIKeyPresetGrants returns the grants a key made from preset starts with. A
// key bound to a project gets each grant limited to that project where the
// scope can be limited to one; the rest stay organization-wide.
func APIKeyPresetGrants(preset string, projectID uuid.NullUUID) ([]Grant, error) {
	scopes, ok := apiKeyPresetScopes[preset]
	if !ok {
		return nil, fmt.Errorf("%w: unknown preset %q", ErrInvalidAPIKeyGrant, preset)
	}
	grants := make([]Grant, 0, len(scopes))
	for _, scope := range scopes {
		grants = append(grants, NewGrantWithSelector(scope, presetSelector(scope, projectID)))
	}
	return grants, nil
}

func presetSelector(scope Scope, projectID uuid.NullUUID) Selector {
	selector := NewSelector(scope, WildcardResource)
	kind := ResourceKindForScope(scope)
	switch {
	case !projectID.Valid:
	case kind == ResourceKindProject, kind == ResourceKindSkill:
		// Skill grants carry no project dimension: the project-wide skill check
		// names the project as its resource.
		selector[SelectorKeyResourceID] = projectID.UUID.String()
	case allowedSelectorKeys[kind][SelectorKeyProjectID] || scopeAllowsSelectorKey(scope, SelectorKeyProjectID):
		selector[SelectorKeyProjectID] = projectID.UUID.String()
	}
	return selector
}
