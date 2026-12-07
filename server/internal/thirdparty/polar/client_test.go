package polar

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	polarComponents "github.com/polarsource/polar-go/models/components"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/billing"
	"github.com/speakeasy-api/gram/server/internal/guardian"
	"github.com/speakeasy-api/gram/server/internal/testenv"
)

func TestNewClient_HTTPTimeoutAccommodatesSlowMeterQueries(t *testing.T) {
	t.Parallel()

	tracerProvider := testenv.NewTracerProvider(t)

	client := NewClient(
		guardian.NewDefaultPolicy(tracerProvider),
		nil,
		"test-token",
		testenv.NewLogger(t),
		tracerProvider,
		nil,
		&Catalog{
			ProductIDBase:       "prod_base",
			ProductIDPro:        "prod_pro",
			ProductIDsTopUp:     nil,
			ProductIDAssistants: "",
			MeterIDToolCalls:    "meter_tool_calls",
			MeterIDServers:      "meter_servers",
			MeterIDCredits:      "meter_credits",
		},
		"",
	)

	require.Equal(t, 2*time.Minute, client.httpClient.Timeout,
		"Polar /quantities meter queries are serialized per-meter on Polar's side and can exceed a minute during degraded periods")
}

func TestCatalog_IsTopUpProductID(t *testing.T) {
	t.Parallel()

	c := &Catalog{ProductIDsTopUp: []string{"prod_a", "prod_b"}}

	require.True(t, c.IsTopUpProductID("prod_a"))
	require.True(t, c.IsTopUpProductID("prod_b"))
	require.False(t, c.IsTopUpProductID("prod_unknown"))
	require.False(t, c.IsTopUpProductID(""))
}

func TestIsPolarMeteredModelUsageExcludesPlatformInference(t *testing.T) {
	t.Parallel()

	require.False(t, isPolarMeteredModelUsage(billing.ModelUsageSourceGram))
	require.False(t, isPolarMeteredModelUsage(billing.ModelUsageSourceRiskAnalysis))
	require.False(t, isPolarMeteredModelUsage(billing.ModelUsageSourceSkillEfficacy))
	require.False(t, isPolarMeteredModelUsage(billing.ModelUsageSourceSkillSuggestions))
	require.True(t, isPolarMeteredModelUsage(billing.ModelUsageSourcePlayground))
}

func TestToolCallUsageMetadata_OmitsEmptyOptionalStringDimensions(t *testing.T) {
	t.Parallel()

	event := billing.ToolCallUsageEvent{
		OrganizationID:        "org_123",
		RequestBytes:          10,
		OutputBytes:           20,
		ToolURN:               "",
		ToolName:              "",
		ResourceURI:           "",
		ProjectID:             "proj_123",
		ProjectSlug:           nil,
		OrganizationSlug:      nil,
		ToolsetSlug:           nil,
		ChatID:                nil,
		MCPURL:                nil,
		Type:                  billing.ToolCallTypeExternalMCP,
		ResponseStatusCode:    200,
		ToolsetID:             nil,
		MCPSessionID:          nil,
		FunctionCPUUsage:      nil,
		FunctionMemUsage:      nil,
		FunctionExecutionTime: nil,
	}

	metadata := toolCallUsageMetadata(event)

	require.NotContains(t, metadata, "tool_urn")
	require.NotContains(t, metadata, "tool_name")
	require.NotContains(t, metadata, "resource_uri")
	require.Equal(t, "proj_123", metadataString(t, metadata, "project_id"))
	require.Equal(t, "external-mcp", metadataString(t, metadata, "type"))
}

func TestToolCallUsageMetadata_IncludesNonEmptyStringDimensions(t *testing.T) {
	t.Parallel()

	event := billing.ToolCallUsageEvent{
		OrganizationID:        "org_123",
		RequestBytes:          10,
		OutputBytes:           20,
		ToolURN:               "gram://toolsets/ts_123/tools/search_tickets",
		ToolName:              "search_tickets",
		ResourceURI:           "ui://widget/ticket-list",
		ProjectID:             "proj_123",
		ProjectSlug:           nil,
		OrganizationSlug:      nil,
		ToolsetSlug:           nil,
		ChatID:                nil,
		MCPURL:                nil,
		Type:                  billing.ToolCallTypeExternalMCP,
		ResponseStatusCode:    200,
		ToolsetID:             nil,
		MCPSessionID:          nil,
		FunctionCPUUsage:      nil,
		FunctionMemUsage:      nil,
		FunctionExecutionTime: nil,
	}

	metadata := toolCallUsageMetadata(event)

	require.Equal(t, "gram://toolsets/ts_123/tools/search_tickets", metadataString(t, metadata, "tool_urn"))
	require.Equal(t, "search_tickets", metadataString(t, metadata, "tool_name"))
	require.Equal(t, "ui://widget/ticket-list", metadataString(t, metadata, "resource_uri"))
}

func metadataString(t *testing.T, metadata map[string]polarComponents.EventMetadataInput, key string) string {
	t.Helper()

	value, ok := metadata[key]
	require.True(t, ok)
	require.NotNil(t, value.Str)

	return *value.Str
}

func TestValidateAndParseWebhookEvent(t *testing.T) {
	t.Parallel()

	// Synthetic fixtures; both derivations use the same configured secret.
	secret := "whsec_" + base64.StdEncoding.EncodeToString([]byte("synthetic-current-signing-key"))
	retiredSecret := "whsec_" + base64.StdEncoding.EncodeToString([]byte("synthetic-retired-signing-key"))
	for _, mode := range []string{"standard", "legacy", "legacy unprefixed"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			secret, retiredSecret := secret, retiredSecret
			if mode == "legacy unprefixed" {
				secret = "synthetic-current-key!"
				retiredSecret = "synthetic-retired-key!"
			}
			for _, name := range []string{
				"valid", "multiple signatures", "tampered body", "retired key", "empty configured secret",
				"missing id", "missing timestamp", "missing signature",
				"expired timestamp", "future timestamp", "invalid timestamp",
				"unsupported version", "signed invalid JSON", "unverified invalid JSON",
			} {
				t.Run(name, func(t *testing.T) {
					t.Parallel()
					body := []byte(`{"type":"subscription.updated","data":{}}`)
					if strings.Contains(name, "invalid JSON") {
						body = []byte(`{"type":`)
					}
					signingSecret := secret
					if name == "retired key" || name == "unverified invalid JSON" {
						signingSecret = retiredSecret
					}
					if name == "empty configured secret" {
						signingSecret = ""
					}
					key := []byte(signingSecret)
					if mode == "standard" {
						var err error
						key, err = base64.StdEncoding.DecodeString(strings.TrimPrefix(signingSecret, "whsec_"))
						require.NoError(t, err)
					}
					timestamp := time.Now()
					switch name {
					case "expired timestamp":
						timestamp = timestamp.Add(-10 * time.Minute)
					case "future timestamp":
						timestamp = timestamp.Add(10 * time.Minute)
					}
					headers := http.Header{}
					headers.Set("webhook-id", "synthetic-event")
					headers.Set("webhook-timestamp", strconv.FormatInt(timestamp.Unix(), 10))
					mac := hmac.New(sha256.New, key)
					_, err := fmt.Fprintf(mac, "%s.%s.%s", headers.Get("webhook-id"), headers.Get("webhook-timestamp"), body)
					require.NoError(t, err)
					signature := "v1," + base64.StdEncoding.EncodeToString(mac.Sum(nil))
					headers.Set("webhook-signature", signature)
					switch name {
					case "multiple signatures":
						headers.Set("webhook-signature", "v1,invalid "+signature)
					case "tampered body":
						body = append([]byte(" "), body...)
					case "missing id":
						headers.Del("webhook-id")
					case "missing timestamp":
						headers.Del("webhook-timestamp")
					case "missing signature":
						headers.Del("webhook-signature")
					case "invalid timestamp":
						headers.Set("webhook-timestamp", "invalid")
					case "unsupported version":
						headers.Set("webhook-signature", strings.Replace(signature, "v1,", "v2,", 1))
					}

					client := &Client{webhookSecret: secret}
					if name == "empty configured secret" {
						client.webhookSecret = ""
					}
					event, err := client.ValidateAndParseWebhookEvent(t.Context(), body, headers)
					if name != "valid" && name != "multiple signatures" {
						require.Error(t, err)
						require.Nil(t, event)
						require.NotContains(t, err.Error(), secret)
						require.NotContains(t, err.Error(), retiredSecret)
						require.NotContains(t, err.Error(), "synthetic-current-signing-key")
						require.NotContains(t, err.Error(), "synthetic-retired-signing-key")
						switch name {
						case "unverified invalid JSON":
							require.Contains(t, err.Error(), "verify webhook")
						case "signed invalid JSON":
							require.Contains(t, err.Error(), "unmarshal webhook payload")
						}
						return
					}
					require.NoError(t, err)
					require.Equal(t, "subscription.updated", event.Type)
				})
			}
		})
	}
}
