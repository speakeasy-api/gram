package authz

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

func TestCoveredByBlock_NewServer(t *testing.T) {
	t.Parallel()

	project := uuid.NewString()
	newServer := MCPServer(MCPServerIDOf(uuid.New()), ProjectIDFrom(project)).Write()
	projectRow := func(scope Scope, projectID string) Grant {
		selector := NewSelector(scope, WildcardResource)
		selector[SelectorKeyProjectID] = projectID
		return NewGrantWithSelector(scope, selector)
	}
	root := NewGrant(ScopeRoot, WildcardResource)

	cases := map[string]struct {
		grants []Grant
		want   bool
	}{
		"root alone is not a block":            {grants: []Grant{root}, want: false},
		"block on every server in the project": {grants: []Grant{root, projectRow(ScopeMCPBlockedWrite, project)}, want: true},
		"read block takes write away":          {grants: []Grant{projectRow(ScopeMCPBlockedRead, project)}, want: true},
		"block on every server everywhere":     {grants: []Grant{NewGrant(ScopeMCPBlockedWrite, WildcardResource)}, want: true},
		"block in another project":             {grants: []Grant{projectRow(ScopeMCPBlockedWrite, uuid.NewString())}, want: false},
		"block on one existing server":         {grants: []Grant{NewGrant(ScopeMCPBlockedWrite, uuid.NewString())}, want: false},
		"connect block does not stop managing": {grants: []Grant{projectRow(ScopeMCPBlockedConnect, project)}, want: false},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, tc.want, CoveredByBlock(tc.grants, newServer))
		})
	}
}
