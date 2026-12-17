package triggers_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/google/uuid"
	"github.com/speakeasy-api/gram/server/internal/background/triggers"
	"github.com/speakeasy-api/gram/server/internal/cache"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	slackclient "github.com/speakeasy-api/gram/server/internal/thirdparty/slack/client"
	triggerrepo "github.com/speakeasy-api/gram/server/internal/triggers/repo"
	"github.com/stretchr/testify/require"
)

type droppedDispatcher struct{}

func (droppedDispatcher) Kind() string { return triggers.TargetKindAssistant }
func (droppedDispatcher) Dispatch(context.Context, triggers.Task) error {
	return triggers.ErrDispatchDropped
}

type dropSlackTokens struct{}

func (dropSlackTokens) ProjectBotToken(context.Context, string, uuid.UUID) (string, error) {
	return "xoxb-fixture", nil
}

type dropDeliveryLogger struct{ statuses []triggers.DeliveryStatus }

func (l *dropDeliveryLogger) LogTriggerDelivery(_ context.Context, _ triggerrepo.TriggerInstance, _ triggers.EventEnvelope, status triggers.DeliveryStatus, _ string, _ error) {
	l.statuses = append(l.statuses, status)
}

func TestDroppedDispatchClearsSlackStatusAndRecordsSkip(t *testing.T) {
	t.Parallel()
	for _, deleted := range []bool{false, true} {
		name := "suspended"
		if deleted {
			name = "deleted"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newIdentityFixture(t)
			item := f.seedTrigger(t, triggers.DefinitionSlugSpeakeasySlack, triggers.StatusSuspended, `{}`)
			if deleted {
				_, err := triggerrepo.New(f.db).DeleteTriggerInstance(t.Context(), triggerrepo.DeleteTriggerInstanceParams{ID: item.ID, ProjectID: item.ProjectID})
				require.NoError(t, err)
			}
			forms := make(chan url.Values, 1)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if err := r.ParseForm(); err != nil {
					t.Error(err)
				}
				forms <- r.PostForm
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"ok":true}`))
			}))
			defer server.Close()
			deliveries := &dropDeliveryLogger{}
			baseURL, err := url.Parse("https://example.invalid")
			require.NoError(t, err)
			app := triggers.NewApp(testenv.NewLogger(t), f.db, nil, nil, deliveries, nil, baseURL, baseURL, nil, slackclient.NewSlackClientWithBaseURL(server.URL, server.Client()), cache.NoopCache, testIdentityService, droppedDispatcher{})
			app.SetSpeakeasySlackTokens(dropSlackTokens{})
			err = app.Dispatch(t.Context(), triggers.Task{TriggerInstanceID: item.ID.String(), DefinitionSlug: item.DefinitionSlug, TargetKind: item.TargetKind, TargetRef: item.TargetRef, EventID: "drop-event", EventJSON: []byte(`{"channel_id":"D123","timestamp":"123.456"}`)})
			require.NoError(t, err, "terminal drop must not retry the Temporal activity")
			require.Equal(t, []triggers.DeliveryStatus{triggers.DeliveryStatusSkipped}, deliveries.statuses)
			select {
			case form := <-forms:
				require.Equal(t, "D123", form.Get("channel_id"))
				require.Equal(t, "123.456", form.Get("thread_ts"))
				require.Contains(t, form, "status")
				require.Empty(t, form.Get("status"))
			default:
				t.Fatal("Slack loading indicator was not cleared")
			}
		})
	}
}
