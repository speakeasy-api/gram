package remotemcp

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/mcpservers"
	"github.com/speakeasy-api/gram/server/internal/remotemcp/proxy"
	remotemcprepo "github.com/speakeasy-api/gram/server/internal/remotemcp/repo"
	"github.com/speakeasy-api/gram/server/internal/testenv"
)

// The proxy names its owner by the slugs the request resolved for that owner, never another's.
func TestProxyManagerNamesTheServerOwner(t *testing.T) {
	t.Parallel()

	logger := testenv.NewLogger(t)
	manager := NewProxyManager(logger, testenv.NewTracerProvider(t), testenv.NewMeterProvider(t), nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
	server := &remotemcprepo.RemoteMcpServer{ID: uuid.New(), Url: "https://example.com/mcp"}
	projectID, otherProjectID := uuid.New(), uuid.New()
	resolved := WithServerContext(t.Context(), ServerContext{OrganizationID: "org-1", OrganizationSlug: "acme", ProjectID: projectID, ProjectSlug: "default", AccountType: ""})

	for _, tc := range []struct {
		name        string
		resolved    bool
		org         string
		project     uuid.UUID
		projectSlug string
		want        proxy.ServerOwner
	}{
		{name: "resolved owner", resolved: true, org: "org-1", project: projectID, want: proxy.ServerOwner{OrganizationID: "org-1", OrganizationSlug: "acme", ProjectID: projectID.String(), ProjectSlug: "default", McpServerSlug: "tickets"}},
		{name: "member in another project", resolved: true, org: "org-1", project: otherProjectID, projectSlug: "ops", want: proxy.ServerOwner{OrganizationID: "org-1", OrganizationSlug: "acme", ProjectID: otherProjectID.String(), ProjectSlug: "ops", McpServerSlug: "tickets"}},
		{name: "unnamed project", resolved: true, org: "org-1", project: otherProjectID, want: proxy.ServerOwner{OrganizationID: "org-1", OrganizationSlug: "acme", ProjectID: otherProjectID.String(), ProjectSlug: "", McpServerSlug: "tickets"}},
		{name: "another organization", resolved: true, org: "org-2", project: projectID, want: proxy.ServerOwner{OrganizationID: "org-2", OrganizationSlug: "", ProjectID: projectID.String(), ProjectSlug: "", McpServerSlug: "tickets"}},
		{name: "nothing resolved", org: "org-1", project: projectID, want: proxy.ServerOwner{OrganizationID: "org-1", OrganizationSlug: "", ProjectID: projectID.String(), ProjectSlug: "", McpServerSlug: "tickets"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			ctx := t.Context()
			if tc.resolved {
				ctx = resolved
			}
			built := manager.Build(logger, server, uuid.NewString(), nil, mcpservers.VisibilityPublic, tc.org, tc.project.String(), "", "", nil, WithOwnerSlugs(ctx, tc.org, tc.project, tc.projectSlug, "tickets"))
			require.Equal(t, tc.want, built.Owner)
		})
	}

	// With no server context, the caller's own authentication names the owner when the ids match.
	signedIn := contextvalues.SetAuthContext(t.Context(), &contextvalues.AuthContext{ActiveOrganizationID: "org-1", OrganizationSlug: "acme", ProjectID: &projectID, ProjectSlug: new("default")})
	built := manager.Build(logger, server, uuid.NewString(), nil, mcpservers.VisibilityPublic, "org-1", projectID.String(), "", "", nil, WithOwnerSlugs(signedIn, "org-1", projectID, "", "tickets"))
	require.Equal(t, proxy.ServerOwner{OrganizationID: "org-1", OrganizationSlug: "acme", ProjectID: projectID.String(), ProjectSlug: "default", McpServerSlug: "tickets"}, built.Owner)
	built = manager.Build(logger, server, uuid.NewString(), nil, mcpservers.VisibilityPublic, "org-1", otherProjectID.String(), "", "", nil, WithOwnerSlugs(signedIn, "org-1", otherProjectID, "", "tickets"))
	require.Equal(t, proxy.ServerOwner{OrganizationID: "org-1", OrganizationSlug: "acme", ProjectID: otherProjectID.String(), ProjectSlug: "", McpServerSlug: "tickets"}, built.Owner)

	built = manager.Build(logger, server, uuid.NewString(), nil, mcpservers.VisibilityPublic, "org-1", projectID.String(), "", "", nil)
	require.Equal(t, proxy.ServerOwner{OrganizationID: "org-1", OrganizationSlug: "", ProjectID: projectID.String(), ProjectSlug: "", McpServerSlug: ""}, built.Owner)
}
