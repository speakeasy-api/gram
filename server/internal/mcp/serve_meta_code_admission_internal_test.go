package mcp

import (
	"context"
	"testing"

	"github.com/speakeasy-api/gram/server/internal/aivendors/aivendorstest"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/mcpjsonrpc"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

// TestCodeExecutionScopeNamesOneOfProjectOrOrganization pins the coordinator's
// scope rule for each gateway kind: exactly one of Project and
// OrganizationWide is set.
func TestCodeExecutionScopeNamesOneOfProjectOrOrganization(t *testing.T) {
	t.Parallel()
	projectID := uuid.New()
	for _, tc := range []struct {
		name    string
		kind    gatewayKind
		project uuid.UUID
	}{
		{name: "stored", kind: gatewayKindStored, project: projectID},
		{name: "project", kind: gatewayKindProject, project: projectID},
		{name: "organization", kind: gatewayKindOrganization, project: uuid.Nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			scope, err := codeExecutionScope(t.Context(), &metaGateContext{kind: tc.kind, projectID: tc.project, organizationID: "org"}, mcpjsonrpc.NumberID(1))
			require.NoError(t, err)
			require.Equal(t, scope.Project == uuid.Nil, scope.OrganizationWide)
		})
	}
}

func TestCodeBridgeAdmissionAllowsCallerOutsideOrganization(t *testing.T) {
	t.Parallel()
	backend, err := newMetaCodeBackend(t.Context(), &Service{aiCatalog: aivendorstest.NewStore()}, &metaGateContext{}, nil, nil, nil)
	require.NoError(t, err, "a caller outside the organization needs no user grant boundary")
	require.Empty(t, backend.admitted)
	require.False(t, backend.gate.authenticated)
}

func TestCodeMemberSessionPoolRequiresCallerScope(t *testing.T) {
	t.Parallel()
	pool := newCodeMemberSessions(nil, 0, 0, 0, 1)
	for _, scope := range []*codeSessionScope{nil, {}, {callerScope: nil}} {
		_, err := newCodeMemberSessionKey(scope, "server")
		require.ErrorContains(t, err, "requires caller scope and destination")
	}
	_, err := pool.acquire(t.Context(), codeMemberSessionKey{}, nil, nil)
	require.ErrorContains(t, err, "requires caller scope and destination")
	require.Empty(t, pool.entries, "an invalid scope never installs a destination-only entry")
}

func TestCodeMemberSessionCallerScopeIgnoresGrantOrder(t *testing.T) {
	t.Parallel()
	grants := []authz.Grant{{PrincipalUrn: "user:example", Scope: "mcp:connect", Selector: authz.Selector{"project": "a"}}, {PrincipalUrn: "user:example", Scope: "mcp:tool:call", Selector: authz.Selector{"project": "b"}}}
	makeBackend := func(grants []authz.Grant) *metaCodeBackend {
		ctx := authz.GrantsToContext(t.Context(), grants)
		ctx = context.WithValue(ctx, metaCodeCredentialKey{}, "credential")
		backend, err := newMetaCodeBackend(ctx, &Service{aiCatalog: aivendorstest.NewStore(), codeSessions: newCodeMemberSessions(nil, 0, 0, 0, 1)}, &metaGateContext{authenticated: true}, nil, nil, nil)
		require.NoError(t, err)
		return backend
	}
	first := makeBackend(grants)
	second := makeBackend([]authz.Grant{grants[1], grants[0]})
	require.Equal(t, first.sessions.callerScope, second.sessions.callerScope)
	key, err := newCodeMemberSessionKey(first.sessions, "server")
	require.NoError(t, err)
	require.NotEmpty(t, key.callerScope.key)
}
