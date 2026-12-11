package audit_test

import (
	"encoding/json"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"

	webhooksv1 "github.com/speakeasy-api/gram/infra/gen/gram/webhooks/v1"

	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/audit/audittest"
	auditrepo "github.com/speakeasy-api/gram/server/internal/audit/audittest/repo"
	writerrepo "github.com/speakeasy-api/gram/server/internal/audit/repo"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	orgrepo "github.com/speakeasy-api/gram/server/internal/organizations/repo"
	"github.com/speakeasy-api/gram/server/internal/outbox/events"
	testrepo "github.com/speakeasy-api/gram/server/internal/testenv/testrepo"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

func TestLogger_OutboxEntrySnapshotsAreInlineJSON(t *testing.T) {
	t.Parallel()

	ctx := t.Context()

	conn, err := infra.CloneTestDatabase(t, "testdb")
	require.NoError(t, err)

	orgID := uuid.New().String()
	_, err = orgrepo.New(conn).UpsertOrganizationMetadata(ctx, orgrepo.UpsertOrganizationMetadataParams{
		ID:          orgID,
		Name:        "Test Org",
		Slug:        "test-org-" + orgID[:8],
		WorkosID:    pgtype.Text{},
		Whitelisted: pgtype.Bool{},
	})
	require.NoError(t, err)

	assetID, err := uuid.NewV7()
	require.NoError(t, err)

	logger := audit.NewLogger()
	err = logger.LogAssetCreate(ctx, conn, audit.LogAssetCreateEvent{
		OrganizationID: orgID,
		ProjectID:      uuid.NullUUID{},
		Actor:          urn.NewPrincipal(urn.PrincipalTypeUser, "user_test01"),
		AssetURN:       urn.NewAsset(urn.AssetKindImage, assetID),
		AssetName:      "Test Asset",
	})
	require.NoError(t, err)

	internal, err := auditrepo.New(conn).GetAuditLogInternalBySubject(ctx, assetID.String())
	require.NoError(t, err)
	require.False(t, internal)

	envelope, err := auditrepo.New(conn).GetLatestOutboxPayloadByOrg(ctx, auditrepo.GetLatestOutboxPayloadByOrgParams{
		OrganizationID: orgID,
		EventType:      string(events.AssetV1.EventType()),
	})
	require.NoError(t, err)

	// The outbox stores the marshaled transport envelope; the customer-facing
	// JSON payload is inside it.
	var event webhooksv1.Event
	require.NoError(t, proto.Unmarshal(envelope, &event))
	payload := event.GetPayload()

	var decoded map[string]any
	require.NoError(t, json.Unmarshal(payload, &decoded))

	// metadata must be a JSON object inlined into the payload, not a base64-encoded string.
	_, ok := decoded["metadata"].(map[string]any)
	require.True(t, ok, "metadata should be a JSON object, not a base64 string; payload=%s", string(payload))
}

func TestLogger_OutboxActorIdentity(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name               string
		actingSurface      string
		wantWebhookActorID string
		wantWebhookDisplay string
		wantWebhookSlug    string
		actingClientID     string
		wantWebhookClient  string
	}{
		{
			name:               "admin surface masks the actor identity",
			actingClientID:     "staff-client-secret",
			wantWebhookActorID: "",
			wantWebhookClient:  "",
			actingSurface:      string(audit.SurfaceAdmin),
			wantWebhookDisplay: audit.SpeakeasyTeamActorLabel,
			wantWebhookSlug:    "",
		},
		{
			name:               "admin MCP surface masks the actor identity and client id",
			actingSurface:      string(audit.SurfaceAdminMCP),
			actingClientID:     "staff-client-secret",
			wantWebhookActorID: "",
			wantWebhookDisplay: audit.SpeakeasyTeamActorLabel,
			wantWebhookSlug:    "",
			wantWebhookClient:  "",
		},
		{
			name:               "non-admin surface preserves the actor identity",
			actingClientID:     "customer-client",
			wantWebhookActorID: "user_test01",
			wantWebhookClient:  "customer-client",
			actingSurface:      string(audit.SurfaceDashboard),
			wantWebhookDisplay: "Private Actor Name",
			wantWebhookSlug:    "private-actor",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			ctx := contextvalues.SetOAuthClientID(contextvalues.SetActingSurface(t.Context(), tt.actingSurface), tt.actingClientID)
			conn, err := infra.CloneTestDatabase(t, "testdb")
			require.NoError(t, err)

			orgID := uuid.New().String()
			_, err = orgrepo.New(conn).UpsertOrganizationMetadata(ctx, orgrepo.UpsertOrganizationMetadataParams{
				ID:          orgID,
				Name:        "Test Org",
				Slug:        "test-org-" + orgID[:8],
				WorkosID:    pgtype.Text{},
				Whitelisted: pgtype.Bool{},
			})
			require.NoError(t, err)

			displayName := "Private Actor Name"
			slug := "private-actor"
			err = audit.NewLogger().LogOrganizationWebhooksToggled(ctx, conn, audit.LogOrganizationWebhooksToggledEvent{
				OrganizationID:   orgID,
				Actor:            urn.NewPrincipal(urn.PrincipalTypeUser, "user_test01"),
				ActorDisplayName: &displayName,
				ActorSlug:        &slug,
				OrganizationName: "Test Org",
				OrganizationSlug: "test-org-" + orgID[:8],
				WebhooksEnabled:  true,
			})
			require.NoError(t, err)

			record, err := audittest.LatestAuditLogByAction(ctx, conn, audit.ActionOrganizationWebhooksEnabled)
			require.NoError(t, err)
			require.Equal(t, displayName, record.ActorDisplay)
			require.Equal(t, slug, record.ActorSlug)

			envelope, err := auditrepo.New(conn).GetLatestOutboxPayloadByOrg(ctx, auditrepo.GetLatestOutboxPayloadByOrgParams{
				OrganizationID: orgID,
				EventType:      string(events.OrganizationWebhooksV1.EventType()),
			})
			require.NoError(t, err)

			var event webhooksv1.Event
			require.NoError(t, proto.Unmarshal(envelope, &event))
			var payload events.AuditLogCreatedPayloadV1
			require.NoError(t, json.Unmarshal(event.GetPayload(), &payload))
			require.Equal(t, tt.wantWebhookActorID, payload.ActorID)
			require.Equal(t, tt.wantWebhookDisplay, payload.ActorDisplayName)
			require.Equal(t, tt.wantWebhookSlug, payload.ActorSlug)
			require.Equal(t, tt.wantWebhookClient, payload.ActingClientID)
		})
	}
}

func TestLogger_WritesAuditLogAndOutboxEntry(t *testing.T) {
	t.Parallel()

	ctx := t.Context()

	conn, err := infra.CloneTestDatabase(t, "testdb")
	require.NoError(t, err)

	orgID := uuid.New().String()
	_, err = orgrepo.New(conn).UpsertOrganizationMetadata(ctx, orgrepo.UpsertOrganizationMetadataParams{
		ID:          orgID,
		Name:        "Test Org",
		Slug:        "test-org-" + orgID[:8],
		WorkosID:    pgtype.Text{},
		Whitelisted: pgtype.Bool{},
	})
	require.NoError(t, err)

	logger := audit.NewLogger()
	displayName := "Test User"
	slug := "test-user"

	auditCountBefore, err := audittest.AuditLogCountByAction(ctx, conn, audit.ActionOrganizationWebhooksEnabled)
	require.NoError(t, err)
	outboxCountBefore, err := testrepo.New(conn).CountOutboxEntriesByEventType(ctx, string(events.OrganizationWebhooksV1.EventType()))
	require.NoError(t, err)

	err = logger.LogOrganizationWebhooksToggled(ctx, conn, audit.LogOrganizationWebhooksToggledEvent{
		OrganizationID:   orgID,
		Actor:            urn.NewPrincipal(urn.PrincipalTypeUser, "user_test01"),
		ActorDisplayName: &displayName,
		ActorSlug:        &slug,
		OrganizationName: "Test Org",
		OrganizationSlug: "test-org-" + orgID[:8],
		WebhooksEnabled:  true,
	})
	require.NoError(t, err)

	auditCountAfter, err := audittest.AuditLogCountByAction(ctx, conn, audit.ActionOrganizationWebhooksEnabled)
	require.NoError(t, err)
	require.Equal(t, auditCountBefore+1, auditCountAfter)

	outboxCountAfter, err := testrepo.New(conn).CountOutboxEntriesByEventType(ctx, string(events.OrganizationWebhooksV1.EventType()))
	require.NoError(t, err)
	require.Equal(t, outboxCountBefore+1, outboxCountAfter)
}

func TestLogger_WithoutOutboxRecordsAuditRowOnly(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	conn, err := infra.CloneTestDatabase(t, "testdb")
	require.NoError(t, err)

	orgID := uuid.New().String()
	_, err = orgrepo.New(conn).UpsertOrganizationMetadata(ctx, orgrepo.UpsertOrganizationMetadataParams{
		ID:          orgID,
		Name:        "Test Org",
		Slug:        "test-org-" + orgID[:8],
		WorkosID:    pgtype.Text{},
		Whitelisted: pgtype.Bool{},
	})
	require.NoError(t, err)

	assetID, err := uuid.NewV7()
	require.NoError(t, err)
	err = audit.NewLogger(audit.WithoutOutbox()).LogAssetCreate(ctx, conn, audit.LogAssetCreateEvent{
		OrganizationID: orgID,
		ProjectID:      uuid.NullUUID{},
		Actor:          urn.NewSystemPrincipal("audit-test-backfill"),
		AssetURN:       urn.NewAsset(urn.AssetKindImage, assetID),
		AssetName:      "Test Asset",
	})
	require.NoError(t, err)

	record, err := audittest.LatestAuditLogByAction(ctx, conn, audit.ActionAssetCreate)
	require.NoError(t, err)
	require.Equal(t, assetID.String(), record.SubjectID)
	internal, err := auditrepo.New(conn).GetAuditLogInternalBySubject(ctx, assetID.String())
	require.NoError(t, err)
	require.False(t, internal)

	_, err = auditrepo.New(conn).GetLatestOutboxPayloadByOrg(ctx, auditrepo.GetLatestOutboxPayloadByOrgParams{
		OrganizationID: orgID,
		EventType:      string(events.AssetV1.EventType()),
	})
	require.ErrorIs(t, err, pgx.ErrNoRows)
}

func TestLogger_InternalEvents(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	orgID := uuid.NewString()
	actor := urn.NewSystemPrincipal("audit-test")
	promotion := urn.NewCatalogPromotion(uuid.New())
	logger := audit.NewLogger()
	actions := []struct {
		name string
		log  func(conn *pgxpool.Pool) error
	}{
		{"Archive", func(conn *pgxpool.Pool) error {
			return logger.LogCatalogPromotionArchive(ctx, conn, audit.LogCatalogPromotionArchiveEvent{OrganizationID: orgID, Actor: actor, CatalogPromotionURN: promotion})
		}},
		{"Reject", func(conn *pgxpool.Pool) error {
			return logger.LogCatalogPromotionReject(ctx, conn, audit.LogCatalogPromotionRejectEvent{OrganizationID: orgID, Actor: actor, CatalogPromotionURN: promotion})
		}},
		{"Restore", func(conn *pgxpool.Pool) error {
			return logger.LogCatalogPromotionRestore(ctx, conn, audit.LogCatalogPromotionRestoreEvent{OrganizationID: orgID, Actor: actor, CatalogPromotionURN: promotion})
		}},
		{"RetryDocs", func(conn *pgxpool.Pool) error {
			return logger.LogCatalogPromotionRetryDocs(ctx, conn, audit.LogCatalogPromotionRetryDocsEvent{OrganizationID: orgID, Actor: actor, CatalogPromotionURN: promotion})
		}},
		{"PromoteCatalogue", func(conn *pgxpool.Pool) error {
			return logger.LogMcpServerPromoteCatalogue(ctx, conn, audit.LogMcpServerPromoteCatalogueEvent{OrganizationID: orgID, Actor: actor, McpServerURN: urn.NewMcpServer(uuid.New())})
		}},
	}
	for _, action := range actions {
		t.Run(action.name, func(t *testing.T) {
			t.Parallel()
			conn, err := infra.CloneTestDatabase(t, "testdb")
			require.NoError(t, err)
			require.NoError(t, action.log(conn))
			rows, err := writerrepo.New(conn).ListAuditLogs(ctx, writerrepo.ListAuditLogsParams{OrganizationID: orgID, IncludeInternalEvents: true})
			require.NoError(t, err)
			require.Len(t, rows, 1)
			require.True(t, rows[0].IsInternal)
			count, err := auditrepo.New(conn).CountPublishOutboxByOrg(ctx, orgID)
			require.NoError(t, err)
			require.Zero(t, count)
		})
	}
}

func TestLogger_AssistantToolCallOmitsParamsInAuditAndWebhook(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	conn, err := infra.CloneTestDatabase(t, "testdb")
	require.NoError(t, err)

	orgID := uuid.NewString()
	projectID := uuid.New()
	threadID := uuid.New()
	chatID := uuid.NewString()
	authorizer := urn.NewPrincipal(urn.PrincipalTypeUser, "user-authorizer")
	toolURN := urn.NewTool(urn.ToolKindExternalMCP, "analytics", "run_query")
	err = audit.NewLogger().LogAssistantToolCall(ctx, conn, audit.LogAssistantToolCallEvent{
		OrganizationID: orgID,
		ProjectID:      projectID,
		Actor:          urn.NewPrincipal(urn.PrincipalTypeUser, "user-1"),
		AssistantURN:   urn.NewAssistant(uuid.New()),
		Thread:         threadID,
		Chat:           chatID,
		ToolsetSlug:    "analytics",
		ToolName:       "run_query",
		ToolURN:        toolURN,
		Authorizer:     &authorizer,
	})
	require.NoError(t, err)

	rows, err := writerrepo.New(conn).ListAuditLogs(ctx, writerrepo.ListAuditLogsParams{
		OrganizationID:         orgID,
		IncludeAssistantEvents: true,
	})
	require.NoError(t, err)
	require.Len(t, rows, 1)

	var storedMeta map[string]any
	require.NoError(t, json.Unmarshal(rows[0].Metadata, &storedMeta))
	require.Equal(t, "run_query", storedMeta["tool_name"])
	require.Equal(t, "analytics", storedMeta["toolset_slug"])
	require.Equal(t, toolURN.String(), storedMeta["tool_urn"])
	require.Equal(t, threadID.String(), storedMeta["thread_id"])
	require.Equal(t, chatID, storedMeta["chat_id"])
	require.Equal(t, authorizer.String(), storedMeta["authorizer_urn"])
	require.NotContains(t, storedMeta, "params")
	require.NotContains(t, storedMeta, "params_truncated")

	envelope, err := auditrepo.New(conn).GetLatestOutboxPayloadByOrg(ctx, auditrepo.GetLatestOutboxPayloadByOrgParams{
		OrganizationID: orgID,
		EventType:      string(events.AssistantToolCallV1.EventType()),
	})
	require.NoError(t, err)

	var event webhooksv1.Event
	require.NoError(t, proto.Unmarshal(envelope, &event))

	var webhookPayload map[string]any
	require.NoError(t, json.Unmarshal(event.GetPayload(), &webhookPayload))
	webhookMeta, ok := webhookPayload["metadata"].(map[string]any)
	require.True(t, ok)
	require.Equal(t, "run_query", webhookMeta["tool_name"])
	require.Equal(t, "analytics", webhookMeta["toolset_slug"])
	require.Equal(t, toolURN.String(), webhookMeta["tool_urn"])
	require.Equal(t, threadID.String(), webhookMeta["thread_id"])
	require.Equal(t, chatID, webhookMeta["chat_id"])
	require.Equal(t, authorizer.String(), webhookMeta["authorizer_urn"])
	require.NotContains(t, webhookMeta, "params")
	require.NotContains(t, webhookMeta, "params_truncated")
}
