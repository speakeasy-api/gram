package triggers_test

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/background/triggers"
	"github.com/speakeasy-api/gram/server/internal/cache"
	"github.com/speakeasy-api/gram/server/internal/celeval"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	triggerrepo "github.com/speakeasy-api/gram/server/internal/triggers/repo"
)

func TestTriggerFilterRejectsDeeplyNestedComprehension(t *testing.T) {
	t.Parallel()

	def, ok := triggers.GetDefinition(triggers.DefinitionSlugGithub)
	require.True(t, ok)

	expr := `[1,2,3].exists(a, [1,2,3].exists(b, [1,2,3].exists(c, [1,2,3].exists(d, a + b + c + d == -1))))`
	_, err := def.DecodeConfig(map[string]any{"filter": expr})
	require.Error(t, err, "deeply nested comprehension must be rejected at config decode / save time")
}

func TestTriggerFilterRejectsOversizedExpression(t *testing.T) {
	t.Parallel()

	def, ok := triggers.GetDefinition(triggers.DefinitionSlugGithub)
	require.True(t, ok)

	expr := `event.action == "` + strings.Repeat("a", 5000) + `"`
	_, err := def.DecodeConfig(map[string]any{"filter": expr})
	require.ErrorIs(t, err, celeval.ErrExpressionSize)
}

func TestTriggerCreateRejectsDeeplyNestedFilter(t *testing.T) {
	t.Parallel()

	fixture := newIdentityFixture(t)
	params := fixture.createParams()
	params.Config = map[string]any{
		"filter": `[1,2,3].exists(a, [1,2,3].exists(b, [1,2,3].exists(c, [1,2,3].exists(d, a + b + c + d == -1))))`,
	}

	_, err := fixture.app.Create(t.Context(), params)
	require.ErrorIs(t, err, triggers.ErrBadRequest)
	require.ErrorContains(t, err, "comprehension exceeds nesting limit")
}

func TestWebhookUnauthenticatedRequestNeverCompilesFilter(t *testing.T) {
	t.Parallel()

	fixture := newIdentityFixture(t)
	ctx := t.Context()

	// Persist a trigger instance directly in the database with a costly deeply
	// nested filter expression that fails DecodeConfig if reached.
	instance, err := triggerrepo.New(fixture.db).CreateTriggerInstance(ctx, triggerrepo.CreateTriggerInstanceParams{
		OrganizationID: "org-trigger-test",
		ProjectID:      fixture.projectID,
		DefinitionSlug: triggers.DefinitionSlugGithub,
		Name:           "Webhook auth order test",
		EnvironmentID:  fixture.createParams().EnvironmentID,
		TargetKind:     triggers.TargetKindAssistant,
		TargetRef:      fixture.assistantID.String(),
		TargetDisplay:  "Identity assistant",
		ConfigJson:     []byte(`{"filter":"[1,2,3].exists(a, [1,2,3].exists(b, [1,2,3].exists(c, [1,2,3].exists(d, a + b + c + d == -1))))"}`),
		Status:         triggers.StatusActive,
	})
	require.NoError(t, err)

	// Send an unauthenticated webhook (no signature header). Authentication must
	// fail before config decoding or CEL filter compilation runs.
	_, err = fixture.app.ProcessWebhook(ctx, instance.ID, []byte(`{"action":"opened"}`), http.Header{
		"X-Github-Event": []string{"pull_request"},
	})
	require.ErrorIs(t, err, triggers.ErrAuthFailed)
}

func TestSlackURLVerificationHandshakeNeverCompilesFilter(t *testing.T) {
	t.Parallel()

	fixture := newIdentityFixture(t)
	ctx := t.Context()

	instance, err := triggerrepo.New(fixture.db).CreateTriggerInstance(ctx, triggerrepo.CreateTriggerInstanceParams{
		OrganizationID: "org-trigger-test",
		ProjectID:      fixture.projectID,
		DefinitionSlug: triggers.DefinitionSlugSlack,
		Name:           "Slack handshake test",
		EnvironmentID:  fixture.createParams().EnvironmentID,
		TargetKind:     triggers.TargetKindAssistant,
		TargetRef:      fixture.assistantID.String(),
		TargetDisplay:  "Identity assistant",
		ConfigJson:     []byte(`{"filter":"[1,2,3].exists(a, [1,2,3].exists(b, [1,2,3].exists(c, a + b + c == -1)))"}`),
		Status:         triggers.StatusActive,
	})
	require.NoError(t, err)

	result, err := fixture.app.ProcessWebhook(ctx, instance.ID, []byte(`{"type":"url_verification","challenge":"challenge-token"}`), http.Header{
		"Content-Type": []string{"application/json"},
	})
	require.NoError(t, err)
	require.NotNil(t, result)
	require.NotNil(t, result.Response)
	require.Nil(t, result.Event)
	require.Equal(t, "challenge-token", string(result.Response.Body))
}

func TestWebhookRejectedSavedConfigRecordsFailedDelivery(t *testing.T) {
	t.Parallel()

	fixture := newIdentityFixture(t)
	ctx := t.Context()

	var deliveries []triggers.TriggerDeliveryLog
	baseURL, err := url.Parse("https://example.invalid")
	require.NoError(t, err)
	app := triggers.NewApp(testenv.NewLogger(t), fixture.db, nil, identityEnvironmentLoader{}, triggers.NewTriggerDeliveryLogger(func(_ context.Context, entry triggers.TriggerDeliveryLog) {
		deliveries = append(deliveries, entry)
	}), nil, baseURL, baseURL, nil, nil, cache.NoopCache, testIdentityService)

	instance, err := triggerrepo.New(fixture.db).CreateTriggerInstance(ctx, triggerrepo.CreateTriggerInstanceParams{
		OrganizationID: "org-trigger-test",
		ProjectID:      fixture.projectID,
		DefinitionSlug: triggers.DefinitionSlugGithub,
		Name:           "Rejected config test",
		EnvironmentID:  fixture.createParams().EnvironmentID,
		TargetKind:     triggers.TargetKindAssistant,
		TargetRef:      fixture.assistantID.String(),
		TargetDisplay:  "Identity assistant",
		ConfigJson:     []byte(`{"filter":"[1,2,3].exists(a, [1,2,3].exists(b, [1,2,3].exists(c, event.action == \"tenant-literal\")))"}`),
		Status:         triggers.StatusActive,
	})
	require.NoError(t, err)

	body := []byte(`{"action":"opened","number":1,"pull_request":{"number":1},"repository":{"full_name":"octocat/Hello-World"}}`)
	mac := hmac.New(sha256.New, []byte("test-secret"))
	mac.Write(body)
	headers := http.Header{}
	headers.Set("X-Hub-Signature-256", "sha256="+hex.EncodeToString(mac.Sum(nil)))
	headers.Set("X-GitHub-Event", "pull_request")
	headers.Set("X-GitHub-Delivery", "del-1")

	_, err = app.ProcessWebhook(ctx, instance.ID, body, headers)
	require.Error(t, err)
	require.NotContains(t, err.Error(), "tenant-literal")
	require.NotContains(t, err.Error(), "exists")

	require.Len(t, deliveries, 1)
	bodySum := sha256.Sum256(body)
	attrs := deliveries[0].Attributes
	require.Equal(t, string(triggers.DeliveryStatusFailed), attrs[attr.TriggerDeliveryStatusKey])
	require.Equal(t, "invalid trigger config", attrs[attr.ReasonKey])
	require.Equal(t, instance.ID.String()+":sha256:"+hex.EncodeToString(bodySum[:]), attrs[attr.TriggerEventIDKey])
	require.NotContains(t, attrs, attr.ErrorMessageKey)
}
