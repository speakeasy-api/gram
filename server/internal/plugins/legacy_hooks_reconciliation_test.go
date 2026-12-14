package plugins_test

import (
	"encoding/json"
	"errors"
	"maps"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/plugins"
	agentrepo "github.com/speakeasy-api/gram/server/internal/agent/repo"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/plugins"
	"github.com/speakeasy-api/gram/server/internal/plugins/naming"
	pluginsrepo "github.com/speakeasy-api/gram/server/internal/plugins/repo"
)

func TestLegacyHooksReconciliationPreservesUnsetPublishedArtifacts(t *testing.T) {
	t.Parallel()
	for _, action := range []string{"automatic", "status", "read-error", "partial", "partial-claude", "partial-codex", "partial-cursor", "malformed"} {
		t.Run(action, func(t *testing.T) {
			t.Parallel()
			ctx, f := newAutoSyncFixture(t, "legacy-evidence")
			ac, ok := contextvalues.GetAuthContext(ctx)
			require.True(t, ok)
			q := pluginsrepo.New(f.ti.conn)
			original, err := q.GetGitHubConnection(ctx, f.projectID)
			require.NoError(t, err)
			snapshot, err := json.Marshal(map[string]string{"published_marketplace_name": naming.PublishedMarketplaceName(original.PublishedHooksConfig)})
			require.NoError(t, err)
			require.NoError(t, q.SetPublicationMetadataFixture(ctx, pluginsrepo.SetPublicationMetadataFixtureParams{ProjectID: f.projectID, McpFingerprints: original.PublishedMcpFingerprints, HooksVersion: pgtype.Text{Valid: true}, HooksConfig: snapshot}))
			require.NoError(t, q.DeleteMarketplaceSettingsFixture(ctx, f.projectID))
			before := maps.Clone(f.mock.lastPushedFiles)
			delivery := agentrepo.New(f.ti.conn)
			rows, err := delivery.GetAgentPluginSet(ctx, agentrepo.GetAgentPluginSetParams{OrganizationID: ac.ActiveOrganizationID})
			require.NoError(t, err)
			require.NotEmpty(t, rows)
			for _, row := range rows {
				require.True(t, row.ObservabilityEnabled, "unmarked legacy policy must not withdraw existing hooks")
				require.False(t, row.ObservabilityDownloadEnabled, "policy inheritance is not download evidence")
			}
			f.mock.pushFilesCalled = false
			if action == "read-error" {
				f.mock.getRepoFilesErr = errors.New("repository unavailable")
			}
			if action == "partial" || action == "malformed" {
				f.mock.repoFiles = maps.Clone(before)
				for path := range f.mock.repoFiles {
					if strings.HasSuffix(path, "/hooks/hooks.json") {
						if action == "partial" {
							delete(f.mock.repoFiles, path)
						} else {
							f.mock.repoFiles[path] = []byte("invalid hooks JSON")
						}
					}
				}
			}
			if action == "partial-claude" || action == "partial-codex" || action == "partial-cursor" {
				f.mock.repoFiles = maps.Clone(before)
				slug := naming.ObservabilitySlug(naming.PublishedHooksOrgName(original.PublishedHooksConfig))
				root := slug
				if action == "partial-codex" {
					root += "-codex"
				}
				if action == "partial-cursor" {
					root = "cursor-plugins/" + slug + "-cursor"
				}
				// Delete only the executable hooks manifest; leave plugin metadata and
				// every other platform intact, reproducing the review's broken package.
				require.Contains(t, f.mock.repoFiles, root+"/hooks/hooks.json")
				delete(f.mock.repoFiles, root+"/hooks/hooks.json")
			}
			if action == "status" {
				_, err = f.ti.service.GetPublishStatus(ctx, &gen.GetPublishStatusPayload{})
			} else {
				_, err = f.ti.service.PublishProject(ctx, plugins.PublishProjectInput{ProjectID: f.projectID, CreatedByUserID: f.userID, CommitMessage: "Update plugin packages", SkipIfUnchanged: true})
			}
			if action == "read-error" || strings.HasPrefix(action, "partial") || action == "malformed" {
				require.Error(t, err)
				require.False(t, f.mock.pushFilesCalled, "unknown or partial evidence must block publishing, never remove hooks")
			} else {
				require.NoError(t, err)
			}
			recorded, err := q.GetGitHubConnection(ctx, f.projectID)
			require.NoError(t, err)
			if !f.mock.pushFilesCalled {
				require.Equal(t, original.UpdatedAt, recorded.UpdatedAt, "verification does not rewrite last-published time")
			}
			if action == "automatic" || action == "status" {
				require.Equal(t, "legacy", recorded.PublishedHooksVersion.String)
				settings, err := f.ti.service.GetMarketplaceSettings(ctx, &gen.GetMarketplaceSettingsPayload{})
				require.NoError(t, err)
				require.True(t, settings.ObservabilityEnabled, "still-existing integration needs no new opt-in")
				rows, err = delivery.GetAgentPluginSet(ctx, agentrepo.GetAgentPluginSetParams{OrganizationID: ac.ActiveOrganizationID})
				require.NoError(t, err)
				for _, row := range rows {
					require.True(t, row.ObservabilityEnabled, "verification preserves the legacy policy")
					require.True(t, row.ObservabilityDownloadEnabled, "verified marker enables strict downloads")
				}
			} else {
				require.Empty(t, recorded.PublishedHooksVersion.String)
				rows, err = delivery.GetAgentPluginSet(ctx, agentrepo.GetAgentPluginSetParams{OrganizationID: ac.ActiveOrganizationID})
				require.NoError(t, err)
				for _, row := range rows {
					require.True(t, row.ObservabilityEnabled, "failed verification must not withdraw legacy policy")
					require.False(t, row.ObservabilityDownloadEnabled, "failed verification cannot authorize downloads")
				}
			}
			for path, content := range before {
				if strings.Contains(path, "-observability") {
					require.Equal(t, content, f.mock.lastPushedFiles[path])
				}
			}
		})
	}
}
