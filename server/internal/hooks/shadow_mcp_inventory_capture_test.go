package hooks

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/hooks"
	telemetryrepo "github.com/speakeasy-api/gram/server/internal/telemetry/repo"
)

func TestCanonicalClaudeSessionStartUpsertsShadowMCPInventoryURLs(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestHooksService(t)
	chClient := enableHookTelemetryLogger(t, ctx, ti)
	authCtx := hookAuthContext(t, ctx)

	payload := canonicalIngestPayload("claude", "session.started", uuid.NewString())
	payload.Data = &gen.HookIngestData{
		McpInventory: []*gen.HookMCPData{
			{ServerName: new("external"), URL: new("https://external.example.com/mcp?token=redacted")},
			{ServerName: new("gram"), URL: new("https://app.getgram.ai/mcp/hosted")},
			{ServerName: new("local"), Command: new("local-mcp --token ***")},
		},
	}

	result, err := ti.service.Ingest(ctx, payload)
	require.NoError(t, err)
	require.Equal(t, "allow", result.Decision)

	rows := requireShadowMCPInventoryURLsFromHooks(ctx, t, ti, chClient, authCtx.ProjectID.String(), 1)
	require.Equal(t, "https://external.example.com/mcp", rows[0].CanonicalServerURL)
	require.Equal(t, "external.example.com", rows[0].URLHost)
	require.Equal(t, "external", rows[0].ServerName)
}

func requireShadowMCPInventoryURLsFromHooks(
	ctx context.Context,
	t *testing.T,
	ti *testInstance,
	chClient *telemetryrepo.Queries,
	projectID string,
	wantLen int,
) []telemetryrepo.ShadowMCPInventoryURLRow {
	t.Helper()

	// The inventory upsert runs detached from the hook request (DNO-606), so
	// poll until the background write lands. Rows from one capture arrive in a
	// single insert, so a matching length means the batch is complete.
	var rows []telemetryrepo.ShadowMCPInventoryURLRow
	require.EventuallyWithT(t, func(c *assert.CollectT) {
		var err error
		rows, err = chClient.ListShadowMCPInventoryURLs(ctx, telemetryrepo.ListShadowMCPInventoryURLsParams{
			GramProjectID: projectID,
			Limit:         50,
		})
		assert.NoError(c, err)
		assert.Len(c, rows, wantLen)
	}, 10*time.Second, 50*time.Millisecond)

	return rows
}
