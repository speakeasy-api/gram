package authz

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

func TestAPIKeyPresetGrants_OrganizationWide(t *testing.T) {
	t.Parallel()

	cases := map[string][]Grant{
		APIKeyPresetHooks: {
			NewGrant(ScopeOrgHooksIngest, WildcardResource),
		},
		APIKeyPresetConsumer: {
			NewGrant(ScopeOrgRead, WildcardResource),
			NewGrant(ScopeProjectRead, WildcardResource),
			NewGrant(ScopeMCPRead, WildcardResource),
			NewGrant(ScopeMCPConnect, WildcardResource),
			NewGrant(ScopeMCPAuth, WildcardResource),
		},
		APIKeyPresetProducer: {
			NewGrant(ScopeOrgRead, WildcardResource),
			NewGrant(ScopeProjectRead, WildcardResource),
			NewGrant(ScopeProjectWrite, WildcardResource),
			NewGrant(ScopeMCPRead, WildcardResource),
			NewGrant(ScopeMCPWrite, WildcardResource),
			NewGrant(ScopeMCPCreate, WildcardResource),
			NewGrant(ScopeMCPConnect, WildcardResource),
			NewGrant(ScopeMCPAuth, WildcardResource),
			NewGrant(ScopeEnvironmentRead, WildcardResource),
			NewGrant(ScopeSkillRead, WildcardResource),
			NewGrant(ScopeSkillWrite, WildcardResource),
			NewGrant(ScopeAssistantRead, WildcardResource),
		},
	}
	require.Len(t, cases, len(apiKeyPresetScopes), "every preset is pinned")
	for preset, want := range cases {
		got, err := APIKeyPresetGrants(preset, uuid.NullUUID{})
		require.NoError(t, err, preset)
		require.Equal(t, want, got, preset)
	}
}

func TestAPIKeyPresetGrants_ProjectBound(t *testing.T) {
	t.Parallel()

	project := uuid.New()
	p := project.String()
	cases := map[string][]Grant{
		APIKeyPresetHooks: {
			grantInProject(ScopeOrgHooksIngest, p),
		},
		APIKeyPresetConsumer: {
			NewGrant(ScopeOrgRead, WildcardResource),
			NewGrant(ScopeProjectRead, p),
			grantInProject(ScopeMCPRead, p),
			grantInProject(ScopeMCPConnect, p),
			grantInProject(ScopeMCPAuth, p),
		},
		APIKeyPresetProducer: {
			NewGrant(ScopeOrgRead, WildcardResource),
			NewGrant(ScopeProjectRead, p),
			NewGrant(ScopeProjectWrite, p),
			grantInProject(ScopeMCPRead, p),
			grantInProject(ScopeMCPWrite, p),
			grantInProject(ScopeMCPCreate, p),
			grantInProject(ScopeMCPConnect, p),
			grantInProject(ScopeMCPAuth, p),
			grantInProject(ScopeEnvironmentRead, p),
			NewGrant(ScopeSkillRead, p),
			NewGrant(ScopeSkillWrite, p),
			grantInProject(ScopeAssistantRead, p),
		},
	}
	require.Len(t, cases, len(apiKeyPresetScopes), "every preset is pinned")
	for preset, want := range cases {
		got, err := APIKeyPresetGrants(preset, uuid.NullUUID{UUID: project, Valid: true})
		require.NoError(t, err, preset)
		require.Equal(t, want, got, preset)
	}
}

func TestAPIKeyPresetGrants_AreValidKeyGrants(t *testing.T) {
	t.Parallel()

	bound := uuid.NullUUID{UUID: uuid.New(), Valid: true}
	for preset := range apiKeyPresetScopes {
		for _, projectID := range []uuid.NullUUID{{}, bound} {
			grants, err := APIKeyPresetGrants(preset, projectID)
			require.NoError(t, err, preset)
			for _, grant := range grants {
				require.NoError(t, ValidateAPIKeyPolicyGrant(grant.Scope, grant.Selector), "%s: %s", preset, grant.Scope)
			}
		}
	}
}

func TestAPIKeyPresetGrants_ProjectBoundStayInProject(t *testing.T) {
	t.Parallel()

	project := uuid.New()
	for preset := range apiKeyPresetScopes {
		grants, err := APIKeyPresetGrants(preset, uuid.NullUUID{UUID: project, Valid: true})
		require.NoError(t, err, preset)
		for _, grant := range grants {
			if ResourceKindForScope(grant.Scope) == ResourceKindOrg {
				continue
			}
			inProject := grant.Selector[SelectorKeyProjectID] == project.String() || grant.Selector[SelectorKeyResourceID] == project.String()
			require.True(t, inProject, "%s: %s reaches beyond the key's project", preset, grant.Scope)
		}
	}
}

func TestAPIKeyPresetGrants_UnknownPreset(t *testing.T) {
	t.Parallel()

	_, err := APIKeyPresetGrants("producer-plus", uuid.NullUUID{})
	require.ErrorIs(t, err, ErrInvalidAPIKeyGrant)
}

func grantInProject(scope Scope, projectID string) Grant {
	selector := NewSelector(scope, WildcardResource)
	selector[SelectorKeyProjectID] = projectID
	return NewGrantWithSelector(scope, selector)
}
