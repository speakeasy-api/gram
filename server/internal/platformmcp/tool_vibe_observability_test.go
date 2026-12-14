package platformmcp

import (
	"context"
	"encoding/json"
	"net/url"
	"strconv"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/plugins"
	"github.com/speakeasy-api/gram/server/internal/plugins/marketplacetokens/marketplacetokenstest"
	pluginsrepo "github.com/speakeasy-api/gram/server/internal/plugins/repo"
	"github.com/speakeasy-api/gram/server/internal/testenv"
)

func TestGetMyVibeObservabilityHonorsProjectOptIn(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"fresh", "mcp-only", "explicit-opt-in", "pre-fingerprint", "explicit-opt-out"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			conn, err := platformMCPInfra.CloneTestDatabase(t, "vibe_opt_in")
			require.NoError(t, err)
			principal, project := seedRegistrationLifecycle(t, ctx, conn)
			q := pluginsrepo.New(conn)
			require.NoError(t, q.DeleteMarketplaceSettingsFixture(ctx, project.ID))
			if name != "fresh" && name != "explicit-opt-in" {
				_, err = q.UpsertGitHubConnection(ctx, pluginsrepo.UpsertGitHubConnectionParams{ProjectID: project.ID, InstallationID: 1, RepoOwner: "example", RepoName: "plugins"})
				require.NoError(t, err)
				marketplacetokenstest.Plant(t, conn, project.ID, "vibe-test-marketplace-token")
				if name == "mcp-only" {
					require.NoError(t, q.SetPublicationMetadataFixture(ctx, pluginsrepo.SetPublicationMetadataFixtureParams{ProjectID: project.ID, McpFingerprints: []byte(`{}`), HooksConfig: []byte(`{"hooks_verified_absent":true}`)}))
				}
			}
			if name == "explicit-opt-in" || name == "explicit-opt-out" {
				_, err = q.UpsertMarketplaceSettings(ctx, pluginsrepo.UpsertMarketplaceSettingsParams{ProjectID: project.ID, SetObservabilityEnabled: true, ObservabilityEnabled: pgtype.Bool{Bool: name == "explicit-opt-in", Valid: true}})
				require.NoError(t, err)
			}
			serverURL, err := url.Parse(testCanonicalBaseURL)
			require.NoError(t, err)
			svc := NewPluginsService(conn, allowBudget(), "vibe-opt-in-key").
				WithAuthorization(authz.NewEngine(testenv.NewLogger(t), conn, func(context.Context, string) (bool, error) { return false, nil }, nil)).
				WithInstallLinks(serverURL, serverURL)
			out, err := svc.GetMyVibeObservability(ctx, principal, GetMyVibeObservabilityInput{ProjectID: project.ID.String()})
			require.NoError(t, err)
			require.Equal(t, project.Slug, out.ProjectSlug)
			optedIn := name == "explicit-opt-in" || name == "pre-fingerprint"
			require.Equal(t, optedIn && plugins.VibeProviderReleased(), out.Available)
			require.False(t, out.Published)
			if !optedIn {
				require.Empty(t, out.DownloadURL)
				require.Empty(t, out.Plugin)
				require.Contains(t, out.NextAction, "dashboard")
				require.Contains(t, out.NextAction, "opt in")
			}
			encoded, err := json.Marshal(out)
			require.NoError(t, err)
			require.NotContains(t, string(encoded), "vibe-test-marketplace-token")
		})
	}
}

func TestGetMyVibeObservabilityScopesDownloadToSelectedProject(t *testing.T) {
	t.Parallel()
	require.True(t, plugins.VibeProviderReleased(), "the pinned release must include Vibe to verify ZIP guidance")
	for _, published := range []bool{false, true} {
		t.Run(strconv.FormatBool(published), func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			conn, err := platformMCPInfra.CloneTestDatabase(t, "vibe_selected_project")
			require.NoError(t, err)
			principal, selected := seedRegistrationLifecycle(t, ctx, conn)
			defaultProject := addDefaultProject(t, ctx, conn, principal.OrganizationID)
			q := pluginsrepo.New(conn)
			_, err = q.UpsertMarketplaceSettings(ctx, pluginsrepo.UpsertMarketplaceSettingsParams{ProjectID: defaultProject.ID, SetObservabilityEnabled: true, ObservabilityEnabled: pgtype.Bool{Valid: true}})
			require.NoError(t, err)
			_, err = q.UpsertMarketplaceSettings(ctx, pluginsrepo.UpsertMarketplaceSettingsParams{ProjectID: selected.ID, SetObservabilityEnabled: true, ObservabilityEnabled: pgtype.Bool{Bool: true, Valid: true}})
			require.NoError(t, err)
			if published {
				version, err := plugins.CurrentHooksGeneratorVersion()
				require.NoError(t, err)
				_, err = q.UpsertGitHubConnection(ctx, pluginsrepo.UpsertGitHubConnectionParams{ProjectID: selected.ID, InstallationID: 1, RepoOwner: "example", RepoName: "selected-project", PublishedHooksVersion: pgtype.Text{String: strconv.Itoa(version), Valid: true}})
				require.NoError(t, err)
			}
			serverURL, err := url.Parse(testCanonicalBaseURL)
			require.NoError(t, err)
			svc := NewPluginsService(conn, allowBudget(), "vibe-project-header-key").
				WithAuthorization(authz.NewEngine(testenv.NewLogger(t), conn, func(context.Context, string) (bool, error) { return false, nil }, nil)).
				WithInstallLinks(serverURL, serverURL)
			out, err := svc.GetMyVibeObservability(ctx, principal, GetMyVibeObservabilityInput{ProjectID: selected.ID.String()})
			require.NoError(t, err)
			require.True(t, out.Available)
			require.Equal(t, published, out.Published)
			require.Equal(t, selected.Slug, out.ProjectSlug)
			require.Contains(t, out.DownloadURL, "platform=vibe")
			require.Contains(t, out.NextAction, "Gram-Project: "+selected.Slug)
			require.NotContains(t, out.NextAction, "Gram-Project: "+defaultProject.Slug)
		})
	}
}
