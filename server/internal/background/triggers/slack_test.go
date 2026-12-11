package triggers

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestSlackConfigSchemaConstrainsEventTypeItems(t *testing.T) {
	t.Parallel()

	definition, ok := GetDefinition("slack")
	require.True(t, ok)

	var schema map[string]any
	require.NoError(t, json.Unmarshal(definition.ConfigSchema, &schema))

	properties, ok := schema["properties"].(map[string]any)
	require.True(t, ok)

	eventTypes, ok := properties["event_types"].(map[string]any)
	require.True(t, ok)

	items, ok := eventTypes["items"].(map[string]any)
	require.True(t, ok)

	enumValues, ok := items["enum"].([]any)
	require.True(t, ok)
	require.Len(t, enumValues, len(supportedSlackEventTypes))
	for _, evt := range supportedSlackEventTypes {
		require.Contains(t, enumValues, evt)
	}
}

func TestSlackDecodeConfigRejectsInvalidFilter(t *testing.T) {
	t.Parallel()

	definition, ok := GetDefinition("slack")
	require.True(t, ok)

	_, err := definition.DecodeConfig(map[string]any{
		"filter": "event.text",
	})
	require.Error(t, err)
	require.Contains(t, err.Error(), "filter must evaluate to bool")
}

func TestSlackDecodeConfigAcceptsEventTypesList(t *testing.T) {
	t.Parallel()

	definition, ok := GetDefinition("slack")
	require.True(t, ok)

	config, err := definition.DecodeConfig(map[string]any{
		"event_types": []any{"message"},
	})
	require.NoError(t, err)

	slackConfig, ok := config.(slackTriggerConfig)
	require.True(t, ok)
	require.Equal(t, []string{"message"}, slackConfig.EventTypes)
}

func TestSlackHandleWebhookChallenge(t *testing.T) {
	t.Parallel()

	definition, ok := GetDefinition("slack")
	require.True(t, ok)

	config, err := definition.DecodeConfig(nil)
	require.NoError(t, err)

	body := []byte(`{"type":"url_verification","challenge":"abc123"}`)
	headers := signedSlackHeaders(t, body, "secret")

	err = definition.AuthenticateWebhook(t.Context(), body, headers, map[string]string{
		"SLACK_SIGNING_SECRET": "secret",
	}, config)
	require.NoError(t, err)

	result, err := definition.HandleWebhook(body, headers, config)
	require.NoError(t, err)
	require.NotNil(t, result)
	require.NotNil(t, result.Response)
	require.Nil(t, result.Event)
	require.Equal(t, http.StatusOK, result.Response.Status)
	require.Equal(t, []byte("abc123"), result.Response.Body)
}

// smuggledSlackInteractionBody is valid JSON for a url_verification handshake
// whose challenge string also form-decodes into a block_actions `payload`
// field, with a trailing field absorbing the JSON suffix.
func smuggledSlackInteractionBody() []byte {
	payload := `{"type":"block_actions","api_app_id":"A1","team":{"id":"T1"},"user":{"id":"U_IMPERSONATED"},"channel":{"id":"C1"},"message":{"ts":"1700000001.000200","thread_ts":"1700000000.000100"},"actions":[{"action_id":"approve","block_id":"b1","value":"injected turn","type":"button"}]}`
	return []byte(`{"type":"url_verification","challenge":"x&payload=` + url.QueryEscape(payload) + `&pad="}`)
}

func TestSlackSmuggledInteractionBodyDecodesAsInteraction(t *testing.T) {
	t.Parallel()

	body := smuggledSlackInteractionBody()

	var probe slackEventRequest
	require.NoError(t, json.Unmarshal(body, &probe))
	require.Equal(t, "url_verification", probe.Type)
	require.NotEmpty(t, probe.Challenge)

	ingest, err := handleSlackInteraction(body)
	require.NoError(t, err)
	require.NotNil(t, ingest.Event)
}

func TestSlackRejectsUnsignedHandshakeWithFormContentType(t *testing.T) {
	t.Parallel()

	definition, ok := GetDefinition("slack")
	require.True(t, ok)

	config, err := definition.DecodeConfig(nil)
	require.NoError(t, err)

	body := smuggledSlackInteractionBody()

	cases := []struct {
		name    string
		headers http.Header
		env     map[string]string
	}{
		{
			name:    "unsigned without signing secret",
			headers: http.Header{"Content-Type": []string{"application/x-www-form-urlencoded"}},
			env:     map[string]string{},
		},
		{
			name:    "unsigned with signing secret",
			headers: http.Header{"Content-Type": []string{"application/x-www-form-urlencoded"}},
			env:     map[string]string{"SLACK_SIGNING_SECRET": "secret"},
		},
		{
			name: "signed with wrong secret",
			headers: func() http.Header {
				headers := signedSlackHeaders(t, body, "attacker-secret")
				headers.Set("Content-Type", "application/x-www-form-urlencoded; charset=utf-8")
				return headers
			}(),
			env: map[string]string{"SLACK_SIGNING_SECRET": "secret"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			err := definition.AuthenticateWebhook(t.Context(), body, tc.headers, tc.env, config)
			require.Error(t, err)
		})
	}
}

func TestSlackHandshakeWithSmuggledInteractionAnswersChallengeOnly(t *testing.T) {
	t.Parallel()

	definition, ok := GetDefinition("slack")
	require.True(t, ok)

	config, err := definition.DecodeConfig(nil)
	require.NoError(t, err)

	body := smuggledSlackInteractionBody()
	headers := http.Header{"Content-Type": []string{"application/json"}}

	require.NoError(t, definition.AuthenticateWebhook(t.Context(), body, headers, map[string]string{}, config))

	var probe slackEventRequest
	require.NoError(t, json.Unmarshal(body, &probe))

	result, err := definition.HandleWebhook(body, headers, config)
	require.NoError(t, err)
	require.NotNil(t, result)
	require.Nil(t, result.Event)
	require.Nil(t, result.Task)
	require.NotNil(t, result.Response)
	require.Equal(t, []byte(probe.Challenge), result.Response.Body)
}

func TestSlackHandshakeRequiresJSONContentType(t *testing.T) {
	t.Parallel()

	definition, ok := GetDefinition("slack")
	require.True(t, ok)

	config, err := definition.DecodeConfig(nil)
	require.NoError(t, err)

	body := []byte(`{"type":"url_verification","challenge":"abc123"}`)

	cases := []struct {
		name        string
		contentType string
	}{
		{name: "missing", contentType: ""},
		{name: "text plain", contentType: "text/plain"},
		{name: "form", contentType: "application/x-www-form-urlencoded"},
		{name: "malformed", contentType: "application/json;;"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			headers := http.Header{}
			if tc.contentType != "" {
				headers.Set("Content-Type", tc.contentType)
			}

			err := definition.AuthenticateWebhook(t.Context(), body, headers, map[string]string{
				"SLACK_SIGNING_SECRET": "secret",
			}, config)
			require.Error(t, err)
		})
	}
}

func TestSlackHandleWebhookUnsignedChallengeWithCharset(t *testing.T) {
	t.Parallel()

	definition, ok := GetDefinition("slack")
	require.True(t, ok)

	config, err := definition.DecodeConfig(nil)
	require.NoError(t, err)

	body := []byte(`{"token":"t","type":"url_verification","challenge":"abc123"}`)
	headers := http.Header{"Content-Type": []string{"Application/JSON; charset=utf-8"}}

	require.NoError(t, definition.AuthenticateWebhook(t.Context(), body, headers, map[string]string{}, config))

	result, err := definition.HandleWebhook(body, headers, config)
	require.NoError(t, err)
	require.NotNil(t, result)
	require.Nil(t, result.Event)
	require.NotNil(t, result.Response)
	require.Equal(t, http.StatusOK, result.Response.Status)
	require.Equal(t, []byte("abc123"), result.Response.Body)
}

func TestSlackHandleWebhookRejectsUnsupportedContentType(t *testing.T) {
	t.Parallel()

	definition, ok := GetDefinition("slack")
	require.True(t, ok)

	config, err := definition.DecodeConfig(nil)
	require.NoError(t, err)

	body := []byte(`{"type":"event_callback","event_id":"Ev1","event":{"type":"message","channel":"C1","user":"U1","ts":"1.0","text":"hi"}}`)

	for _, contentType := range []string{"", "text/plain"} {
		t.Run(contentType, func(t *testing.T) {
			t.Parallel()

			headers := signedSlackHeaders(t, body, "secret")
			headers.Del("Content-Type")
			if contentType != "" {
				headers.Set("Content-Type", contentType)
			}

			require.NoError(t, definition.AuthenticateWebhook(t.Context(), body, headers, map[string]string{
				"SLACK_SIGNING_SECRET": "secret",
			}, config))

			result, err := definition.HandleWebhook(body, headers, config)
			require.ErrorIs(t, err, ErrBadRequest)
			require.Nil(t, result)
		})
	}
}

func TestSlackFilterMatchesEventTypeAndCEL(t *testing.T) {
	t.Parallel()

	definition, ok := GetDefinition("slack")
	require.True(t, ok)

	config, err := definition.DecodeConfig(map[string]any{
		"event_types": []any{"message"},
		"filter":      `event.event_type == "message"`,
	})
	require.NoError(t, err)

	match, err := config.Filter(t.Context(), slackTriggerEvent{
		EnvelopeType: "event_callback",
		EventType:    "message",
	})
	require.NoError(t, err)
	require.True(t, match)
}

func TestSlackFilterRejectsDisabledEventType(t *testing.T) {
	t.Parallel()

	definition, ok := GetDefinition("slack")
	require.True(t, ok)

	config, err := definition.DecodeConfig(map[string]any{
		"event_types": []any{"app_mention"},
	})
	require.NoError(t, err)

	match, err := config.Filter(t.Context(), slackTriggerEvent{
		EnvelopeType: "event_callback",
		EventType:    "message",
	})
	require.NoError(t, err)
	require.False(t, match)
}

func TestDecodeSlackEventStringUser(t *testing.T) {
	t.Parallel()

	raw := json.RawMessage(`{"type":"app_mention","user":"U123","channel":"C1","ts":"1.0","text":"hi"}`)
	got, err := decodeSlackEvent(raw)
	require.NoError(t, err)
	require.Equal(t, "app_mention", got.Type)
	require.Equal(t, "U123", got.User)
	require.Equal(t, "C1", got.Channel)
	require.Equal(t, "hi", got.Text)
}

func TestDecodeSlackEventUserObject(t *testing.T) {
	t.Parallel()

	for _, eventType := range []string{"team_join", "user_change"} {
		t.Run(eventType, func(t *testing.T) {
			t.Parallel()

			raw := json.RawMessage(fmt.Sprintf(
				`{"type":%q,"user":{"id":"U999","team_id":"T1","name":"alice","real_name":"Alice","is_bot":false}}`,
				eventType,
			))
			got, err := decodeSlackEvent(raw)
			require.NoError(t, err)
			require.Equal(t, eventType, got.Type)
			require.Equal(t, "U999", got.User)
		})
	}
}

func TestDecodeSlackEventChannelObject(t *testing.T) {
	t.Parallel()

	for _, eventType := range []string{"channel_rename", "group_rename"} {
		t.Run(eventType, func(t *testing.T) {
			t.Parallel()

			raw := json.RawMessage(fmt.Sprintf(
				`{"type":%q,"channel":{"id":"C123","name":"new-name","created":1360782804}}`,
				eventType,
			))
			got, err := decodeSlackEvent(raw)
			require.NoError(t, err)
			require.Equal(t, eventType, got.Type)
			require.Equal(t, "C123", got.Channel)
			require.Empty(t, got.User)
		})
	}
}

func TestDecodeSlackEventChannelCreated(t *testing.T) {
	t.Parallel()

	raw := json.RawMessage(`{"type":"channel_created","channel":{"id":"C024BE91L","name":"fun","created":1360782804,"creator":"U024BE7LH"}}`)
	got, err := decodeSlackEvent(raw)
	require.NoError(t, err)
	require.Equal(t, "channel_created", got.Type)
	require.Equal(t, "C024BE91L", got.Channel)
	require.Equal(t, "U024BE7LH", got.User)
}

func TestDecodeSlackEventChannelIDChanged(t *testing.T) {
	t.Parallel()

	raw := json.RawMessage(`{"type":"channel_id_changed","old_channel_id":"G012Y48650T","new_channel_id":"C012Y48650T","event_ts":"1612206778.000000"}`)
	got, err := decodeSlackEvent(raw)
	require.NoError(t, err)
	require.Equal(t, "channel_id_changed", got.Type)
	require.Equal(t, "C012Y48650T", got.Channel)
}

func TestDecodeSlackEventFileShared(t *testing.T) {
	t.Parallel()

	raw := json.RawMessage(`{"type":"file_shared","file_id":"F2147483862","user_id":"U0Z7K8SRH","channel_id":"C0Z7K8SRH","file":{"id":"F2147483862"},"event_ts":"1361482916.000004"}`)
	got, err := decodeSlackEvent(raw)
	require.NoError(t, err)
	require.Equal(t, "file_shared", got.Type)
	require.Equal(t, "U0Z7K8SRH", got.User)
	require.Equal(t, "C0Z7K8SRH", got.Channel)
}

func TestDecodeSlackEventLinkShared(t *testing.T) {
	t.Parallel()

	raw := json.RawMessage(`{"type":"link_shared","channel":"C024BE91L","is_bot_user_member":true,"user":"U0Z7K8SRH","message_ts":"1593189506.000200","thread_ts":"1593189505.000100","unfurl_id":"C024BE91L.1593189506.000200.9dcb1","source":"conversations_history","links":[{"domain":"app.getgram.ai","url":"https://app.getgram.ai/acme/projects/default/toolsets/my-tools"}]}`)
	got, err := decodeSlackEvent(raw)
	require.NoError(t, err)
	require.Equal(t, "link_shared", got.Type)
	require.Equal(t, "U0Z7K8SRH", got.User)
	require.Equal(t, "C024BE91L", got.Channel)
	require.Equal(t, "1593189506.000200", got.Ts)
	require.Equal(t, "1593189505.000100", got.ThreadTs)
}

func TestDecodeSlackEventMemberJoinedChannel(t *testing.T) {
	t.Parallel()

	raw := json.RawMessage(`{"type":"member_joined_channel","user":"W123ABC456","channel":"C0698JE0H","channel_type":"C","team":"T0E2GE343","inviter":"U123456789"}`)
	got, err := decodeSlackEvent(raw)
	require.NoError(t, err)
	require.Equal(t, "member_joined_channel", got.Type)
	require.Equal(t, "W123ABC456", got.User)
	require.Equal(t, "C0698JE0H", got.Channel)
	require.Equal(t, "U123456789", got.Inviter)
}

func TestSlackHandleWebhookBlockActionsRoutesToThread(t *testing.T) {
	t.Parallel()

	definition, ok := GetDefinition("slack")
	require.True(t, ok)

	config, err := definition.DecodeConfig(nil)
	require.NoError(t, err)

	payload := `{"type":"block_actions","api_app_id":"A1","team":{"id":"T1"},"user":{"id":"U1"},"channel":{"id":"C1"},"message":{"ts":"1700000001.000200","thread_ts":"1700000000.000100"},"actions":[{"action_id":"approve","block_id":"b1","value":"approved","type":"button"}]}`
	body := []byte("payload=" + url.QueryEscape(payload))
	headers := signedSlackHeaders(t, body, "secret")
	headers.Set("Content-Type", "application/x-www-form-urlencoded")

	require.NoError(t, definition.AuthenticateWebhook(t.Context(), body, headers, map[string]string{
		"SLACK_SIGNING_SECRET": "secret",
	}, config))

	result, err := definition.HandleWebhook(body, headers, config)
	require.NoError(t, err)
	require.NotNil(t, result)
	require.Nil(t, result.Response)
	require.NotNil(t, result.Event)

	require.Equal(t, "C1:1700000000.000100", result.Event.CorrelationID)

	normalized, ok := result.Event.Event.(slackTriggerEvent)
	require.True(t, ok)
	require.Equal(t, "interactive", normalized.EnvelopeType)
	require.Equal(t, "block_actions", normalized.EventType)
	require.Equal(t, "T1", normalized.TeamID)
	require.Equal(t, "C1", normalized.ChannelID)
	require.Equal(t, "1700000000.000100", normalized.ThreadID)
	require.Equal(t, "U1", normalized.UserID)
	require.Equal(t, "approve", normalized.ActionID)
	require.Equal(t, "approved", normalized.ActionValue)
	require.Equal(t, "b1", normalized.BlockID)
	require.Equal(t, "approved", normalized.Text)
}

func TestSlackHandleWebhookBlockActionsAnchorlessKeysOnUser(t *testing.T) {
	t.Parallel()

	definition, ok := GetDefinition("slack")
	require.True(t, ok)

	config, err := definition.DecodeConfig(nil)
	require.NoError(t, err)

	// An App Home / modal button click carries no channel or message anchor.
	// Without per-user scoping it would fall back to a single team-level
	// correlation id and merge every user's unrelated clicks into one
	// conversation; correlation must instead key on the acting user.
	payloadA := `{"type":"block_actions","team":{"id":"T1"},"user":{"id":"U1"},"actions":[{"action_id":"x","block_id":"b","value":"v","type":"button"}]}`
	bodyA := []byte("payload=" + url.QueryEscape(payloadA))
	headersA := signedSlackHeaders(t, bodyA, "secret")
	headersA.Set("Content-Type", "application/x-www-form-urlencoded")

	resultA, err := definition.HandleWebhook(bodyA, headersA, config)
	require.NoError(t, err)
	require.NotNil(t, resultA.Event)
	require.Equal(t, "slack:T1:user:U1", resultA.Event.CorrelationID)

	// A different user's anchorless click in the same workspace must not share
	// the conversation.
	payloadB := `{"type":"block_actions","team":{"id":"T1"},"user":{"id":"U2"},"actions":[{"action_id":"x","block_id":"b","value":"v","type":"button"}]}`
	bodyB := []byte("payload=" + url.QueryEscape(payloadB))
	headersB := signedSlackHeaders(t, bodyB, "secret")
	headersB.Set("Content-Type", "application/x-www-form-urlencoded")

	resultB, err := definition.HandleWebhook(bodyB, headersB, config)
	require.NoError(t, err)
	require.NotNil(t, resultB.Event)
	require.Equal(t, "slack:T1:user:U2", resultB.Event.CorrelationID)
	require.NotEqual(t, resultA.Event.CorrelationID, resultB.Event.CorrelationID)
}

func TestSlackHandleWebhookBlockActionsTopLevelMessageKeysOnMessageTs(t *testing.T) {
	t.Parallel()

	definition, ok := GetDefinition("slack")
	require.True(t, ok)

	config, err := definition.DecodeConfig(nil)
	require.NoError(t, err)

	// Click on a top-level (non-threaded) message: message.thread_ts is
	// empty. Correlation keys on the message's own ts so each top-level
	// message maps to its own assistant thread.
	payload := `{"type":"block_actions","team":{"id":"T1"},"user":{"id":"U1"},"channel":{"id":"C1"},"message":{"ts":"1700000001.000200"},"actions":[{"action_id":"x","block_id":"b","value":"v","type":"button"}]}`
	body := []byte("payload=" + url.QueryEscape(payload))
	headers := signedSlackHeaders(t, body, "secret")
	headers.Set("Content-Type", "application/x-www-form-urlencoded")

	result, err := definition.HandleWebhook(body, headers, config)
	require.NoError(t, err)
	require.NotNil(t, result.Event)

	require.Equal(t, "C1:1700000001.000200", result.Event.CorrelationID)
	normalized, ok := result.Event.Event.(slackTriggerEvent)
	require.True(t, ok)
	require.Empty(t, normalized.ThreadID)
	require.Equal(t, "1700000001.000200", normalized.Timestamp)
}

func TestSlackHandleWebhookEventTopLevelMessageKeysOnEventTs(t *testing.T) {
	t.Parallel()

	definition, ok := GetDefinition("slack")
	require.True(t, ok)

	config, err := definition.DecodeConfig(nil)
	require.NoError(t, err)

	// Top-level Slack message has no thread_ts; correlation must fold the
	// event ts in so distinct top-level messages route to distinct
	// assistant threads instead of collapsing onto a channel-only key.
	body := []byte(`{"type":"event_callback","team_id":"T1","event_id":"Ev1","event":{"type":"message","channel":"C1","user":"U1","text":"hello","ts":"1700000050.000900"}}`)
	headers := signedSlackHeaders(t, body, "secret")

	require.NoError(t, definition.AuthenticateWebhook(t.Context(), body, headers, map[string]string{
		"SLACK_SIGNING_SECRET": "secret",
	}, config))

	result, err := definition.HandleWebhook(body, headers, config)
	require.NoError(t, err)
	require.NotNil(t, result.Event)

	require.Equal(t, "C1:1700000050.000900", result.Event.CorrelationID)
	normalized, ok := result.Event.Event.(slackTriggerEvent)
	require.True(t, ok)
	require.Empty(t, normalized.ThreadID)
	require.Equal(t, "1700000050.000900", normalized.Timestamp)
}

func TestSlackHandleWebhookMessageCarriesFileMetadata(t *testing.T) {
	t.Parallel()

	definition, ok := GetDefinition("slack")
	require.True(t, ok)

	config, err := definition.DecodeConfig(nil)
	require.NoError(t, err)

	// A message with the file_share subtype carries the shared files inline.
	// The attachment metadata must survive normalization so the assistant
	// turn can surface it without extra Slack API calls.
	body := []byte(`{"type":"event_callback","team_id":"T1","event_id":"Ev1","event":{"type":"message","subtype":"file_share","channel":"C1","user":"U1","text":"see attached","ts":"1700000060.000100","files":[{"id":"F123","name":"report.pdf","title":"Q2 report","mimetype":"application/pdf","size":204800,"url_private_download":"https://files.slack.com/files-pri/T1-F123/download/report.pdf"}]}}`)
	headers := signedSlackHeaders(t, body, "secret")

	require.NoError(t, definition.AuthenticateWebhook(t.Context(), body, headers, map[string]string{
		"SLACK_SIGNING_SECRET": "secret",
	}, config))

	result, err := definition.HandleWebhook(body, headers, config)
	require.NoError(t, err)
	require.NotNil(t, result.Event)

	normalized, ok := result.Event.Event.(slackTriggerEvent)
	require.True(t, ok)
	require.Equal(t, "message", normalized.EventType)
	require.Equal(t, "file_share", normalized.Subtype)
	require.Len(t, normalized.Files, 1)
	require.Equal(t, slackEventFile{
		ID:                 "F123",
		Name:               "report.pdf",
		Title:              "Q2 report",
		Mimetype:           "application/pdf",
		Size:               204800,
		URLPrivateDownload: "https://files.slack.com/files-pri/T1-F123/download/report.pdf",
	}, normalized.Files[0])

	// The normalized event is what gets marshaled into the assistant turn
	// payload; the files must survive that round trip.
	encoded, err := json.Marshal(normalized)
	require.NoError(t, err)
	require.Contains(t, string(encoded), `"files":[{"id":"F123"`)

	// The attachment metadata must also be addressable from CEL filters.
	filtered, err := definition.DecodeConfig(map[string]any{
		"filter": `size(event.files) > 0 && event.files[0].mimetype == "application/pdf"`,
	})
	require.NoError(t, err)
	match, err := filtered.Filter(t.Context(), normalized)
	require.NoError(t, err)
	require.True(t, match)
}

func TestSlackHandleWebhookIgnoresUnsupportedInteractionType(t *testing.T) {
	t.Parallel()

	definition, ok := GetDefinition("slack")
	require.True(t, ok)

	config, err := definition.DecodeConfig(nil)
	require.NoError(t, err)

	payload := `{"type":"view_submission","team":{"id":"T1"},"user":{"id":"U1"}}`
	body := []byte("payload=" + url.QueryEscape(payload))
	headers := signedSlackHeaders(t, body, "secret")
	headers.Set("Content-Type", "application/x-www-form-urlencoded")

	result, err := definition.HandleWebhook(body, headers, config)
	require.NoError(t, err)
	require.NotNil(t, result)
	require.Nil(t, result.Event)
	require.Nil(t, result.Response)
}

func TestSlackEventExpectsReply(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name  string
		event any
		want  bool
	}{
		{"app mention", slackTriggerEvent{EnvelopeType: "event_callback", EventType: "app_mention", ChannelID: "C123"}, true},
		{"direct message", slackTriggerEvent{EnvelopeType: "event_callback", EventType: "message", ChannelID: "D123"}, true},
		{"block kit interaction", slackTriggerEvent{EnvelopeType: "interactive", EventType: "block_actions", ChannelID: "C123"}, true},
		{"ambient channel message", slackTriggerEvent{EnvelopeType: "event_callback", EventType: "message", ChannelID: "C123"}, false},
		{"reaction", slackTriggerEvent{EnvelopeType: "event_callback", EventType: "reaction_added", ChannelID: "C123"}, false},
		{"non-slack event", cronTriggerEvent{Schedule: "* * * * *"}, false},
	}

	for _, tc := range cases {
		got := slackEventExpectsReply(EventEnvelope{Event: tc.event})
		require.Equal(t, tc.want, got, tc.name)
	}
}

func TestSlackSignatureRejectionOnBadSecret(t *testing.T) {
	t.Parallel()

	definition, ok := GetDefinition("slack")
	require.True(t, ok)

	config, err := definition.DecodeConfig(nil)
	require.NoError(t, err)

	body := []byte(`{"type":"event_callback","event":{"type":"message","channel":"C1","user":"U1","ts":"1.0"}}`)
	headers := signedSlackHeaders(t, body, "correct-secret")

	err = definition.AuthenticateWebhook(t.Context(), body, headers, map[string]string{
		"SLACK_SIGNING_SECRET": "wrong-secret",
	}, config)
	require.Error(t, err)
}

func signedSlackHeaders(t *testing.T, body []byte, signingSecret string) http.Header {
	t.Helper()

	timestamp := fmt.Sprintf("%d", time.Now().Unix())
	base := "v0:" + timestamp + ":" + string(body)
	mac := hmac.New(sha256.New, []byte(signingSecret))
	_, err := mac.Write([]byte(base))
	require.NoError(t, err)

	headers := http.Header{}
	headers.Set("Content-Type", "application/json")
	headers.Set("X-Slack-Request-Timestamp", timestamp)
	headers.Set("X-Slack-Signature", "v0="+hex.EncodeToString(mac.Sum(nil)))
	return headers
}

func TestSlackInitialLoadingMessage(t *testing.T) {
	t.Parallel()
	require.Equal(t, []string{"Thinking…"}, slackInitialLoadingMessages)
}
