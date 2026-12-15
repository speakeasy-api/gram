package remotesessions_test

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/remote_sessions"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/authztest"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/mcpservers/upstreamclients/authclientbackfill"
	"github.com/speakeasy-api/gram/server/internal/oops"
)

// Listing a hosted server's registrations takes mcp:read on the server or on
// the toolset that backs it, so a writer of the toolset sees them.
func TestListServerClientAssociationsAcceptsTheBackingToolsetGrant(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	organizationID := activeOrganizationID(t, ctx)
	projectID := projectIDFromContext(t, ctx)
	q := authclientbackfill.New(ti.conn)
	toolset, server := uuid.New(), uuid.New()
	require.NoError(t, q.SeedToolsetFixture(ctx, authclientbackfill.SeedToolsetFixtureParams{ID: toolset, OrganizationID: organizationID, ProjectID: projectID, Name: "hosted-list", Slug: "hosted-list"}))
	require.NoError(t, q.SeedHostedMCPServerFixture(ctx, authclientbackfill.SeedHostedMCPServerFixtureParams{ID: server, ProjectID: projectID, Slug: conv.ToPGText("hosted-list"), ToolsetID: conv.ToNullUUID(toolset)}))
	payload := &gen.ListServerClientAssociationsPayload{McpServerID: server.String()}

	for name, tc := range map[string]struct {
		grants []authz.Grant
		code   oops.Code
	}{
		"write on the backing toolset": {
			grants: []authz.Grant{authz.NewGrant(authz.ScopeMCPWrite, toolset.String())},
		},
		"read on the server": {
			grants: []authz.Grant{authz.NewGrant(authz.ScopeMCPRead, server.String())},
		},
		"read on another toolset": {
			grants: []authz.Grant{authz.NewGrant(authz.ScopeMCPRead, uuid.NewString())},
			code:   oops.CodeForbidden,
		},
		"toolset grant with a block on the server": {
			grants: []authz.Grant{
				authz.NewGrant(authz.ScopeMCPWrite, toolset.String()),
				authz.NewGrant(authz.ScopeMCPBlockedRead, server.String()),
			},
			code: oops.CodeForbidden,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got, err := ti.service.ListServerClientAssociations(authztest.WithExactGrants(t, ctx, tc.grants...), payload)
			if tc.code != "" {
				requireOopsCode(t, err, tc.code)
				return
			}
			require.NoError(t, err)
			require.Empty(t, got.Associations)
		})
	}
}

// A server id that names no server in the project is refused before it is
// looked up, as it was before the toolset rule.
func TestListServerClientAssociationsRefusesAnUnknownServerWithoutAGrant(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	reader := authztest.WithExactGrants(t, ctx, authz.NewGrant(authz.ScopeMCPRead, uuid.NewString()))
	_, err := ti.service.ListServerClientAssociations(reader, &gen.ListServerClientAssociationsPayload{McpServerID: uuid.NewString()})
	requireOopsCode(t, err, oops.CodeForbidden)
}
