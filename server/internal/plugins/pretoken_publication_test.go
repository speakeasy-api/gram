package plugins_test

import (
	"errors"
	"maps"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/plugins"
	"github.com/speakeasy-api/gram/server/internal/plugins"
	pluginsrepo "github.com/speakeasy-api/gram/server/internal/plugins/repo"
	ghclient "github.com/speakeasy-api/gram/server/internal/thirdparty/github"
)

func TestPreTokenMarketplacePublicationVerifiesExistingHooks(t *testing.T) {
	t.Parallel()
	for _, scenario := range []string{"intact", "read-error", "root-command", "root-manifest", "empty", "empty-sentinel"} {
		t.Run(scenario, func(t *testing.T) {
			t.Parallel()
			ctx, f := newAutoSyncFixture(t, "pre-token-evidence")
			q := pluginsrepo.New(f.ti.conn)
			old, err := q.GetGitHubConnection(ctx, f.projectID)
			require.NoError(t, err)
			before := maps.Clone(f.mock.lastPushedFiles)
			// Recreate the binding's connection without publication metadata or a
			// token, matching repositories published before either was recorded.
			require.NoError(t, q.DeleteGitHubConnection(ctx, f.projectID))
			_, err = q.UpsertGitHubConnection(ctx, pluginsrepo.UpsertGitHubConnectionParams{
				ProjectID: f.projectID, OrganizationID: old.OrganizationID,
				InstallationID: old.InstallationID, RepoOwner: old.RepoOwner, RepoName: old.RepoName,
			})
			require.NoError(t, err)
			require.NoError(t, q.DeleteMarketplaceSettingsFixture(ctx, f.projectID))
			switch scenario {
			case "read-error":
				f.mock.getRepoFilesErr = errors.New("repository unavailable")
			case "root-command", "root-manifest":
				// Historical root-level commands must not be mistaken for absence
				// just because the rest of the package is missing.
				f.mock.repoFiles = map[string][]byte{
					".claude-plugin/marketplace.json": []byte(`{"name":"example-marketplace","plugins":[]}`),
				}
				file := "hook.sh"
				if scenario == "root-manifest" {
					file = "hooks.json"
				}
				f.mock.repoFiles["example-observability/"+file] = []byte("historical executable asset")
			case "empty-sentinel":
				f.mock.getRepoFilesErr = ghclient.ErrRepoNotFound
			case "empty":
				f.mock.repoFiles = map[string][]byte{}
			}
			if strings.HasPrefix(scenario, "empty") {
				for poll := range 2 {
					f.mock.getRepoFilesCalled = false
					_, err := f.ti.service.GetPublishStatus(ctx, &gen.GetPublishStatusPayload{})
					require.NoError(t, err)
					require.Equal(t, poll == 0, f.mock.getRepoFilesCalled, "unchanged bindings must not refetch on each status poll")
				}
			}
			f.mock.getRepoFilesCalled = false
			f.mock.pushFilesCalled = false
			_, err = f.ti.service.PublishProject(ctx, plugins.PublishProjectInput{
				ProjectID: f.projectID, CreatedByUserID: f.userID, SkipIfUnchanged: false,
			})
			if !strings.HasPrefix(scenario, "empty") {
				require.True(t, f.mock.getRepoFilesCalled, "unrecorded does not prove a repository is new")
			}
			if scenario == "empty-sentinel" {
				require.ErrorContains(t, err, "main branch")
				_, renameErr := f.ti.service.UpdateMarketplaceSettings(ctx, &gen.UpdateMarketplaceSettingsPayload{MarketplaceName: new("renamed-marketplace")})
				require.ErrorContains(t, renameErr, "main branch")
				require.False(t, f.mock.pushFilesCalled)
				return
			}
			if scenario == "read-error" || strings.HasPrefix(scenario, "root-") {
				require.Error(t, err)
				require.False(t, f.mock.pushFilesCalled, "unknown historical assets must not be overwritten")
				return
			}
			require.NoError(t, err)
			require.True(t, f.mock.pushFilesCalled)
			if scenario == "intact" {
				for name, content := range before {
					if strings.Contains(name, "-observability") {
						require.Equal(t, content, f.mock.lastPushedFiles[name], name)
					}
				}
			}
		})
	}
}
