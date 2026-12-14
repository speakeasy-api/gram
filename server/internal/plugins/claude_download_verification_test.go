package plugins_test

import (
	"encoding/json"
	"errors"
	"maps"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	agentrepo "github.com/speakeasy-api/gram/server/internal/agent/repo"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/mv"
	"github.com/speakeasy-api/gram/server/internal/plugins/naming"
	pluginsrepo "github.com/speakeasy-api/gram/server/internal/plugins/repo"
	"github.com/speakeasy-api/gram/server/internal/testenv/testrepo"
)

func TestVerifyClaudeObservabilityDownload(t *testing.T) {
	t.Parallel()
	for _, state := range []string{"intact", "read-error", "partial-claude", "absent", "opted-out", "verified-absent", "unauthorized-project", "wrong-org"} {
		t.Run(state, func(t *testing.T) {
			t.Parallel()
			ctx, f := newAutoSyncFixture(t, "member-verification")
			ac, ok := contextvalues.GetAuthContext(ctx)
			require.True(t, ok)
			q := pluginsrepo.New(f.ti.conn)
			original, err := q.GetGitHubConnection(ctx, f.projectID)
			require.NoError(t, err)
			snapshot, err := json.Marshal(map[string]string{"published_marketplace_name": naming.PublishedMarketplaceName(original.PublishedHooksConfig)})
			require.NoError(t, err)
			if state == "verified-absent" {
				snapshot = []byte(`{"hooks_verified_absent":true}`)
			}
			require.NoError(t, q.SetPublicationMetadataFixture(ctx, pluginsrepo.SetPublicationMetadataFixtureParams{ProjectID: f.projectID, McpFingerprints: original.PublishedMcpFingerprints, HooksVersion: pgtype.Text{Valid: true}, HooksConfig: snapshot}))
			require.NoError(t, q.DeleteMarketplaceSettingsFixture(ctx, f.projectID))
			f.mock.repoFiles = maps.Clone(f.mock.lastPushedFiles)
			f.mock.getRepoFilesCalled = false
			f.mock.pushFilesCalled = false
			switch state {
			case "read-error":
				f.mock.getRepoFilesErr = errors.New("repository unavailable")
			case "partial-claude":
				delete(f.mock.repoFiles, naming.ObservabilitySlug(naming.PublishedHooksOrgName(original.PublishedHooksConfig))+"/hooks/hooks.json")
			case "absent":
				f.mock.repoFiles = map[string][]byte{".claude-plugin/marketplace.json": []byte(`{"name":"member-verification","plugins":[]}`)}
			case "opted-out":
				_, err = q.UpsertMarketplaceSettings(ctx, pluginsrepo.UpsertMarketplaceSettingsParams{
					ProjectID: f.projectID, SetObservabilityEnabled: true, ObservabilityEnabled: pgtype.Bool{Bool: false, Valid: true},
				})
				require.NoError(t, err)

			}
			projectID := f.projectID
			if state == "unauthorized-project" {
				projectID = uuid.New()
			}
			fixtures := testrepo.New(f.ti.conn)
			before, err := fixtures.CountDemoSeedAPIKeysFixture(ctx, ac.ActiveOrganizationID)
			require.NoError(t, err)
			orgID := ac.ActiveOrganizationID
			if state == "wrong-org" {
				orgID = "org_other"
			}
			err = f.ti.service.VerifyClaudeObservabilityDownload(ctx, orgID, projectID, nil)
			if state == "intact" {
				require.NoError(t, err, "explicit verification needs no unrelated marketplace/status read")
				rows, err := agentrepo.New(f.ti.conn).GetAgentPluginSet(ctx, agentrepo.GetAgentPluginSetParams{OrganizationID: ac.ActiveOrganizationID})
				require.NoError(t, err)
				require.NotNil(t, mv.ObservabilityPluginRow(rows))
			} else {
				require.Error(t, err)
			}
			if state == "opted-out" || state == "verified-absent" || state == "unauthorized-project" || state == "wrong-org" {
				require.False(t, f.mock.getRepoFilesCalled)
			}
			require.False(t, f.mock.pushFilesCalled)
			after, err := fixtures.CountDemoSeedAPIKeysFixture(ctx, ac.ActiveOrganizationID)
			require.NoError(t, err)
			require.Equal(t, before, after, "proof classification never mints keys")
		})
	}
}
