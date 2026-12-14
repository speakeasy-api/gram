package agent_test

import (
	"encoding/json"
	"testing"

	"github.com/google/uuid"

	"github.com/jackc/pgx/v5/pgtype"
	mockidp "github.com/speakeasy-api/gram/dev-idp/pkg/testidp"
	gen "github.com/speakeasy-api/gram/server/gen/agent"
	agenthttp "github.com/speakeasy-api/gram/server/gen/http/agent/server"
	keysrepo "github.com/speakeasy-api/gram/server/internal/keys/repo"
	"github.com/speakeasy-api/gram/server/internal/oops"
	pluginsrepo "github.com/speakeasy-api/gram/server/internal/plugins/repo"
	"github.com/stretchr/testify/require"
)

func TestObservabilityDeliveryPolicy(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                string
		metadata            pluginsrepo.SetPublicationMetadataFixtureParams
		setting             pgtype.Bool
		enabled             bool
		policyOnly          bool
		unpublished         bool
		token               string
		keyPurpose          string
		keyAfterPublication bool
	}{
		{name: "fresh"},
		{name: "pre-fingerprint", token: "historical-token", enabled: true},
		{name: "explicit-false-overrides-pre-fingerprint", token: "historical-token", setting: pgtype.Bool{Valid: true}},
		{name: "pre-split", metadata: pluginsrepo.SetPublicationMetadataFixtureParams{Fingerprint: pgtype.Text{String: "legacy", Valid: true}}, enabled: true},
		{name: "explicit-false-overrides-legacy", metadata: pluginsrepo.SetPublicationMetadataFixtureParams{Fingerprint: pgtype.Text{String: "legacy", Valid: true}}, setting: pgtype.Bool{Valid: true}},
		{name: "modern-mcp-only", token: "modern-token", metadata: pluginsrepo.SetPublicationMetadataFixtureParams{Fingerprint: pgtype.Text{String: "modern", Valid: true}, McpFingerprints: []byte(`{}`), HooksConfig: []byte(`{"hooks_verified_absent":true}`)}},
		{name: "explicit-opt-in-with-publication", metadata: pluginsrepo.SetPublicationMetadataFixtureParams{HooksVersion: pgtype.Text{String: "v1", Valid: true}}, setting: pgtype.Bool{Bool: true, Valid: true}, enabled: true},
		{name: "explicit-false-overrides-published-hooks", metadata: pluginsrepo.SetPublicationMetadataFixtureParams{HooksVersion: pgtype.Text{String: "v1", Valid: true}}, setting: pgtype.Bool{Valid: true}},
		{name: "mcp-only-with-unpublished-rotation", keyPurpose: "hooks", keyAfterPublication: true, metadata: pluginsrepo.SetPublicationMetadataFixtureParams{McpFingerprints: []byte(`{}`), HooksConfig: []byte(`{"published_marketplace_name":"mcp-only","hooks_verified_absent":true}`)}},
		{name: "verified-legacy-carry", metadata: pluginsrepo.SetPublicationMetadataFixtureParams{McpFingerprints: []byte(`{}`), HooksVersion: pgtype.Text{String: "legacy", Valid: true}, HooksConfig: []byte(`{"published_marketplace_name":"carried"}`)}, enabled: true},
		{name: "modern-hooks", metadata: pluginsrepo.SetPublicationMetadataFixtureParams{HooksVersion: pgtype.Text{String: "v1", Valid: true}}, enabled: true},
		{name: "explicit-opt-in-without-publication", metadata: pluginsrepo.SetPublicationMetadataFixtureParams{McpFingerprints: []byte(`{}`), HooksConfig: []byte(`{"published_marketplace_name":"mcp-only","hooks_verified_absent":true}`)}, setting: pgtype.Bool{Bool: true, Valid: true}},
		{name: "ambiguous-historical-carried", enabled: true, policyOnly: true, keyPurpose: "hooks", metadata: pluginsrepo.SetPublicationMetadataFixtureParams{McpFingerprints: []byte(`{}`), HooksVersion: pgtype.Text{Valid: true}, HooksConfig: []byte(`{"published_marketplace_name":"carried"}`)}},
		{name: "unmarked-split-default", enabled: true, policyOnly: true, metadata: pluginsrepo.SetPublicationMetadataFixtureParams{McpFingerprints: []byte(`{}`), HooksConfig: []byte(`{"published_marketplace_name":"legacy"}`)}},
		{name: "inherited-false", metadata: pluginsrepo.SetPublicationMetadataFixtureParams{McpFingerprints: []byte(`{}`), HooksConfig: []byte(`{"observability_desired":false}`)}},
		{name: "explicit-true-overrides-inherited-false", enabled: true, policyOnly: true, setting: pgtype.Bool{Bool: true, Valid: true}, metadata: pluginsrepo.SetPublicationMetadataFixtureParams{McpFingerprints: []byte(`{}`), HooksConfig: []byte(`{"observability_desired":false}`)}},
		{name: "verified-absence-overrides-stale-version", metadata: pluginsrepo.SetPublicationMetadataFixtureParams{HooksVersion: pgtype.Text{String: "v1", Valid: true}, HooksConfig: []byte(`{"hooks_verified_absent":true}`)}},
		{name: "failed-first-opt-in", unpublished: true, keyPurpose: "hooks", setting: pgtype.Bool{Bool: true, Valid: true}},
		{name: "historical-carried-explicit-false", keyPurpose: "hooks", metadata: pluginsrepo.SetPublicationMetadataFixtureParams{McpFingerprints: []byte(`{}`), HooksVersion: pgtype.Text{Valid: true}, HooksConfig: []byte(`{"published_marketplace_name":"carried"}`)}, setting: pgtype.Bool{Valid: true}},
		{name: "mcp-only-with-download-key", keyPurpose: "hooks-download", metadata: pluginsrepo.SetPublicationMetadataFixtureParams{McpFingerprints: []byte(`{}`), HooksConfig: []byte(`{"published_marketplace_name":"mcp-only","hooks_verified_absent":true}`)}},
		{name: "mcp-only-with-name-snapshot", metadata: pluginsrepo.SetPublicationMetadataFixtureParams{McpFingerprints: []byte(`{}`), HooksConfig: []byte(`{"published_marketplace_name":"mcp-only","hooks_verified_absent":true}`)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx, ti := newTestAgentService(t)
			token := tc.token
			if token == "" && tc.name != "fresh" && !tc.unpublished {
				token = "published-token"
			}
			if tc.keyAfterPublication {
				publishMarketplace(t, ctx, ti.conn, ti.projectID, token)
			}
			if tc.keyPurpose != "" {
				_, err := keysrepo.New(ti.conn).CreateAPIKey(ctx, keysrepo.CreateAPIKeyParams{
					OrganizationID: ti.orgID, ProjectID: uuid.NullUUID{UUID: ti.projectID, Valid: true}, CreatedByUserID: mockidp.MockUserID,
					Name: "plugins-" + tc.keyPurpose + "-20260601-120000-abcdef", KeyHash: "historical-key-hash", KeyPrefix: "testabcde", Scopes: []string{"hooks"},
				})
				require.NoError(t, err)
			}
			if !tc.keyAfterPublication {
				publishMarketplace(t, ctx, ti.conn, ti.projectID, token)
			}
			q := pluginsrepo.New(ti.conn)
			require.NoError(t, q.DeleteMarketplaceSettingsFixture(ctx, ti.projectID))
			tc.metadata.ProjectID = ti.projectID
			require.NoError(t, q.SetPublicationMetadataFixture(ctx, tc.metadata))
			if tc.setting.Valid {
				_, err := q.UpsertMarketplaceSettings(ctx, pluginsrepo.UpsertMarketplaceSettingsParams{ProjectID: ti.projectID, SetObservabilityEnabled: true, ObservabilityEnabled: tc.setting})
				require.NoError(t, err)
			}
			result, err := ti.service.GetPlugins(ctx, &gen.GetPluginsPayload{Email: new(mockidp.MockUserEmail)})
			require.NoError(t, err)
			if tc.name == "fresh" || tc.unpublished {
				require.Empty(t, result.Marketplaces)
			} else {
				require.Len(t, result.Marketplaces, 1)
			}
			require.Equal(t, tc.enabled, len(result.Plugins) > 0)
			wire, err := json.Marshal(agenthttp.NewGetPluginsResponseBody(result))
			require.NoError(t, err)
			require.NotContains(t, string(wire), "observability_download_enabled")
			stub := &stubClaudePlugins{}
			ti.service.WithClaudeObservabilityPlugins(stub)
			memberCtx := withPerUserKeyAuth(t, ctx, mockidp.MockUserEmail)
			_, body, err := ti.service.GetClaudeObservabilityPlugin(memberCtx, &gen.GetClaudeObservabilityPluginPayload{})
			if tc.enabled && !tc.policyOnly {
				require.NoError(t, err)
				require.NoError(t, body.Close())
				require.NotEmpty(t, stub.userID)
			} else {
				requireCode(t, err, oops.CodeNotFound)
				require.Empty(t, stub.userID, "MCP-only downloads must not mint scoped hooks keys")
			}
		})
	}
}
