package triggers

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/url"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestGitHubConfigSchemaConstrainsEventTypeItems(t *testing.T) {
	t.Parallel()

	definition, ok := GetDefinition("github")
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
	require.Len(t, enumValues, len(supportedGitHubEventTypes))
	for _, evt := range supportedGitHubEventTypes {
		require.Contains(t, enumValues, evt)
	}
}

func TestGitHubDecodeConfigRejectsUnsupportedEventType(t *testing.T) {
	t.Parallel()

	definition, ok := GetDefinition("github")
	require.True(t, ok)

	_, err := definition.DecodeConfig(map[string]any{
		"event_types": []any{"bogus"},
	})
	require.Error(t, err)
}

func TestGitHubSignatureVerification(t *testing.T) {
	t.Parallel()

	definition, ok := GetDefinition("github")
	require.True(t, ok)

	config, err := definition.DecodeConfig(nil)
	require.NoError(t, err)

	body := []byte(`{"action":"opened","repository":{"full_name":"octocat/Hello-World"}}`)
	mac := hmac.New(sha256.New, []byte("shh"))
	mac.Write(body)
	headers := http.Header{}
	headers.Set("X-Hub-Signature-256", "sha256="+hex.EncodeToString(mac.Sum(nil)))
	headers.Set("X-GitHub-Event", "pull_request")
	headers.Set("X-GitHub-Delivery", "del-1")

	require.NoError(t, definition.AuthenticateWebhook(t.Context(), body, headers, map[string]string{
		"GITHUB_WEBHOOK_SECRET": "shh",
	}, config))
}

func TestGitHubSignatureRejectsBadSecret(t *testing.T) {
	t.Parallel()

	definition, ok := GetDefinition("github")
	require.True(t, ok)

	config, err := definition.DecodeConfig(nil)
	require.NoError(t, err)

	body := []byte(`{}`)
	mac := hmac.New(sha256.New, []byte("correct"))
	mac.Write(body)
	headers := http.Header{}
	headers.Set("X-Hub-Signature-256", "sha256="+hex.EncodeToString(mac.Sum(nil)))

	err = definition.AuthenticateWebhook(t.Context(), body, headers, map[string]string{
		"GITHUB_WEBHOOK_SECRET": "wrong",
	}, config)
	require.Error(t, err)
}

func TestGitHubIngestPullRequest(t *testing.T) {
	t.Parallel()

	definition, ok := GetDefinition("github")
	require.True(t, ok)

	config, err := definition.DecodeConfig(nil)
	require.NoError(t, err)

	body := []byte(`{"action":"opened","number":42,"pull_request":{"number":42},"repository":{"full_name":"octocat/Hello-World"}}`)
	headers := http.Header{}
	headers.Set("X-GitHub-Event", "pull_request")
	headers.Set("X-GitHub-Delivery", "del-pr-1")

	result, err := definition.HandleWebhook(body, headers, config)
	require.NoError(t, err)
	require.NotNil(t, result.Event)

	require.Equal(t, webhookBodyDigest(body), result.Event.EventID)
	require.Equal(t, "github:octocat/Hello-World/pr:42", result.Event.CorrelationID)

	otherDelivery := headers.Clone()
	otherDelivery.Set("X-GitHub-Delivery", "del-pr-2")
	second, err := definition.HandleWebhook(body, otherDelivery, config)
	require.NoError(t, err)
	require.Equal(t, result.Event.EventID, second.Event.EventID)

	event, ok := result.Event.Event.(githubTriggerEvent)
	require.True(t, ok)
	require.Equal(t, "pull_request", event.EventType)
	require.Equal(t, "opened", event.Action)
	require.Equal(t, "octocat/Hello-World", event.Repo)
	require.Equal(t, 42, event.Number)
}

func TestGitHubIngestPullRequestReviewFoldsOntoPR(t *testing.T) {
	t.Parallel()

	definition, ok := GetDefinition("github")
	require.True(t, ok)

	config, err := definition.DecodeConfig(nil)
	require.NoError(t, err)

	// A review event carries the PR number under pull_request; correlation
	// must route to the PR's conversation so the assistant sees the whole
	// review thread as one context.
	body := []byte(`{"action":"submitted","pull_request":{"number":42},"review":{"id":1},"repository":{"full_name":"octocat/Hello-World"}}`)
	headers := http.Header{}
	headers.Set("X-GitHub-Event", "pull_request_review")
	headers.Set("X-GitHub-Delivery", "del-review-1")

	result, err := definition.HandleWebhook(body, headers, config)
	require.NoError(t, err)
	require.NotNil(t, result.Event)
	require.Equal(t, webhookBodyDigest(body), result.Event.EventID)
	require.Equal(t, "github:octocat/Hello-World/pr:42", result.Event.CorrelationID)
}

func TestGitHubIngestIssueCommentFoldsOntoIssue(t *testing.T) {
	t.Parallel()

	definition, ok := GetDefinition("github")
	require.True(t, ok)

	config, err := definition.DecodeConfig(nil)
	require.NoError(t, err)

	body := []byte(`{"action":"created","issue":{"number":7},"comment":{"id":1},"repository":{"full_name":"octocat/Hello-World"}}`)
	headers := http.Header{}
	headers.Set("X-GitHub-Event", "issue_comment")
	headers.Set("X-GitHub-Delivery", "del-comment-1")

	result, err := definition.HandleWebhook(body, headers, config)
	require.NoError(t, err)
	require.NotNil(t, result.Event)
	require.Equal(t, "github:octocat/Hello-World/issue:7", result.Event.CorrelationID)
}

func TestGitHubIngestIssueCommentOnPRFoldsOntoPR(t *testing.T) {
	t.Parallel()

	definition, ok := GetDefinition("github")
	require.True(t, ok)

	config, err := definition.DecodeConfig(nil)
	require.NoError(t, err)

	// issue_comment fires for comments on both issues and PRs. GitHub marks a
	// PR comment by attaching a pull_request ref to the issue object; the
	// comment must fold onto the PR's conversation, not a separate /issue:
	// thread that splits the discussion for the same number.
	body := []byte(`{"action":"created","issue":{"number":42,"pull_request":{"url":"https://api.github.com/repos/octocat/Hello-World/pulls/42"}},"comment":{"id":2},"repository":{"full_name":"octocat/Hello-World"}}`)
	headers := http.Header{}
	headers.Set("X-GitHub-Event", "issue_comment")
	headers.Set("X-GitHub-Delivery", "del-pr-comment-1")

	result, err := definition.HandleWebhook(body, headers, config)
	require.NoError(t, err)
	require.NotNil(t, result.Event)
	require.Equal(t, webhookBodyDigest(body), result.Event.EventID)
	require.Equal(t, "github:octocat/Hello-World/pr:42", result.Event.CorrelationID)

	event, ok := result.Event.Event.(githubTriggerEvent)
	require.True(t, ok)
	require.Equal(t, 42, event.Number)
}

func TestGitHubIngestPushKeysOnBranch(t *testing.T) {
	t.Parallel()

	definition, ok := GetDefinition("github")
	require.True(t, ok)

	config, err := definition.DecodeConfig(nil)
	require.NoError(t, err)

	body := []byte(`{"ref":"refs/heads/main","before":"0000000","after":"1111111","repository":{"full_name":"octocat/Hello-World"}}`)
	headers := http.Header{}
	headers.Set("X-GitHub-Event", "push")
	headers.Set("X-GitHub-Delivery", "del-push-1")

	result, err := definition.HandleWebhook(body, headers, config)
	require.NoError(t, err)
	require.NotNil(t, result.Event)
	require.Equal(t, "github:octocat/Hello-World/branch:main", result.Event.CorrelationID)

	event, ok := result.Event.Event.(githubTriggerEvent)
	require.True(t, ok)
	require.Equal(t, "main", event.Ref)
}

func TestGitHubIngestDefaultFallsBackToRepo(t *testing.T) {
	t.Parallel()

	definition, ok := GetDefinition("github")
	require.True(t, ok)

	config, err := definition.DecodeConfig(nil)
	require.NoError(t, err)

	body := []byte(`{"action":"created","starred_at":"2026-01-01T00:00:00Z","repository":{"full_name":"octocat/Hello-World"}}`)
	headers := http.Header{}
	headers.Set("X-GitHub-Event", "star")
	headers.Set("X-GitHub-Delivery", "del-star-1")

	result, err := definition.HandleWebhook(body, headers, config)
	require.NoError(t, err)
	require.NotNil(t, result.Event)
	require.Equal(t, "github:octocat/Hello-World", result.Event.CorrelationID)
}

func TestGitHubIngestFormURLEncodedBody(t *testing.T) {
	t.Parallel()

	definition, ok := GetDefinition("github")
	require.True(t, ok)

	config, err := definition.DecodeConfig(nil)
	require.NoError(t, err)

	// A webhook configured with the x-www-form-urlencoded content type delivers
	// the JSON under a `payload` form field; it must ingest the same as a raw
	// JSON body.
	jsonBody := `{"action":"opened","pull_request":{"number":42},"repository":{"full_name":"octocat/Hello-World"}}`
	body := []byte("payload=" + url.QueryEscape(jsonBody))
	headers := http.Header{}
	headers.Set("Content-Type", "application/x-www-form-urlencoded")
	headers.Set("X-GitHub-Event", "pull_request")
	headers.Set("X-GitHub-Delivery", "del-form-1")

	result, err := definition.HandleWebhook(body, headers, config)
	require.NoError(t, err)
	require.NotNil(t, result.Event)
	require.Equal(t, webhookBodyDigest(body), result.Event.EventID)
	require.Equal(t, "github:octocat/Hello-World/pr:42", result.Event.CorrelationID)

	event, ok := result.Event.Event.(githubTriggerEvent)
	require.True(t, ok)
	require.Equal(t, "pull_request", event.EventType)
	require.Equal(t, 42, event.Number)
}

func TestGitHubIngestEmptyPingBodyMarshalsCleanly(t *testing.T) {
	t.Parallel()

	// GitHub ping events may carry an empty body. The normalized event's raw
	// payload field is omitempty, so marshalling it (as ProcessEvent does) must
	// not fail on a zero-length payload.
	headers := http.Header{}
	headers.Set("X-GitHub-Event", "ping")

	ingest, err := githubIngest([]byte{}, headers)
	require.NoError(t, err)
	require.NotNil(t, ingest.Event)

	encoded, err := json.Marshal(ingest.Event)
	require.NoError(t, err)
	require.NotContains(t, string(encoded), `"payload"`)
}

func TestGitHubIngestRejectsMissingEventHeader(t *testing.T) {
	t.Parallel()

	definition, ok := GetDefinition("github")
	require.True(t, ok)

	config, err := definition.DecodeConfig(nil)
	require.NoError(t, err)

	_, err = definition.HandleWebhook([]byte(`{}`), http.Header{}, config)
	require.ErrorIs(t, err, ErrBadRequest)
	require.Contains(t, err.Error(), "missing X-GitHub-Event")
}

func TestGitHubIngestRejectsEventHeaderBodyMismatch(t *testing.T) {
	t.Parallel()

	definition, ok := GetDefinition("github")
	require.True(t, ok)

	config, err := definition.DecodeConfig(nil)
	require.NoError(t, err)

	cases := []struct {
		name      string
		eventType string
		body      string
	}{
		{
			name:      "pull request body with issues header",
			eventType: "issues",
			body:      `{"action":"opened","pull_request":{"number":42},"repository":{"full_name":"octocat/Hello-World"}}`,
		},
		{
			name:      "pull request body with review header",
			eventType: "pull_request_review",
			body:      `{"action":"opened","pull_request":{"number":42},"repository":{"full_name":"octocat/Hello-World"}}`,
		},
		{
			name:      "pull request review body with pull_request header",
			eventType: "pull_request",
			body:      `{"action":"submitted","pull_request":{"number":42},"review":{"id":1},"repository":{"full_name":"octocat/Hello-World"}}`,
		},
		{
			name:      "issue body with issue_comment header",
			eventType: "issue_comment",
			body:      `{"action":"opened","issue":{"number":7},"repository":{"full_name":"octocat/Hello-World"}}`,
		},
		{
			name:      "issue comment body with issues header",
			eventType: "issues",
			body:      `{"action":"created","issue":{"number":7},"comment":{"id":1},"repository":{"full_name":"octocat/Hello-World"}}`,
		},
		{
			name:      "repo body with pull_request header",
			eventType: "pull_request",
			body:      `{"action":"created","repository":{"full_name":"octocat/Hello-World"}}`,
		},
		{
			name:      "pull request body with star header",
			eventType: "star",
			body:      `{"action":"opened","pull_request":{"number":42},"repository":{"full_name":"octocat/Hello-World"}}`,
		},
		{
			name:      "ref body with push header",
			eventType: "push",
			body:      `{"ref":"refs/heads/main","repository":{"full_name":"octocat/Hello-World"}}`,
		},
		{
			name:      "create body with push header",
			eventType: "push",
			body:      `{"ref":"main","ref_type":"branch","repository":{"full_name":"octocat/Hello-World"}}`,
		},
		{
			name:      "repo body with create header",
			eventType: "create",
			body:      `{"action":"created","repository":{"full_name":"octocat/Hello-World"}}`,
		},
		{
			name:      "repo body with label header",
			eventType: "label",
			body:      `{"action":"created","repository":{"full_name":"octocat/Hello-World"}}`,
		},
		{
			name:      "label body with repository_dispatch header",
			eventType: "repository_dispatch",
			body:      `{"action":"created","label":{"id":1},"repository":{"full_name":"octocat/Hello-World"}}`,
		},
		{
			name:      "workflow run body with deployment_review header",
			eventType: "deployment_review",
			body:      `{"action":"completed","workflow":{"id":1},"workflow_run":{"id":2},"repository":{"full_name":"octocat/Hello-World"}}`,
		},
		{
			name:      "deployment status body with check_run header",
			eventType: "check_run",
			body:      `{"action":"created","deployment":{"id":1},"deployment_status":{"id":2},"check_run":{"id":3},"repository":{"full_name":"octocat/Hello-World"}}`,
		},
		{
			name:      "deployment body with workflow_run header",
			eventType: "workflow_run",
			body:      `{"action":"created","deployment":{"id":1},"workflow":{"id":1},"workflow_run":{"id":2},"repository":{"full_name":"octocat/Hello-World"}}`,
		},
		{
			name:      "deployment protection rule without callback",
			eventType: "deployment_protection_rule",
			body:      `{"action":"requested","deployment":{"id":1},"repository":{"full_name":"octocat/Hello-World"}}`,
		},
		{
			name:      "delete body with create header",
			eventType: "create",
			body:      `{"ref":"main","ref_type":"branch","pusher_type":"user","repository":{"full_name":"octocat/Hello-World"}}`,
		},
		{
			name:      "dependabot alert body with secret_scanning_alert header",
			eventType: "secret_scanning_alert",
			body:      `{"action":"created","alert":{"number":1,"dependency":{}},"repository":{"full_name":"octocat/Hello-World"}}`,
		},
		{
			name:      "secret scanning location body with secret_scanning_alert header",
			eventType: "secret_scanning_alert",
			body:      `{"action":"created","alert":{"number":1,"secret_type":"token"},"location":{},"repository":{"full_name":"octocat/Hello-World"}}`,
		},
		{
			name:      "team add body with team header",
			eventType: "team",
			body:      `{"team":{"id":1},"repository":{"full_name":"octocat/Hello-World"}}`,
		},
		{
			name:      "team body with team_add header",
			eventType: "team_add",
			body:      `{"action":"created","team":{"id":1},"repository":{"full_name":"octocat/Hello-World"}}`,
		},
		{
			name:      "membership body with member header",
			eventType: "member",
			body:      `{"action":"added","member":{"id":1},"scope":"team","team":{"id":1}}`,
		},
		{
			name:      "ping body with star header",
			eventType: "star",
			body:      `{"zen":"Keep it logically awesome.","hook_id":1}`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			headers := http.Header{}
			headers.Set("X-GitHub-Event", tc.eventType)

			_, err := definition.HandleWebhook([]byte(tc.body), headers, config)
			require.ErrorIs(t, err, ErrBadRequest)
		})
	}
}

func TestGitHubIngestAcceptsEventHeaderMatchingPayloadShape(t *testing.T) {
	t.Parallel()

	definition, ok := GetDefinition("github")
	require.True(t, ok)

	config, err := definition.DecodeConfig(nil)
	require.NoError(t, err)

	cases := []struct {
		name      string
		eventType string
		body      string
	}{
		{name: "ping", eventType: "ping", body: `{"zen":"Keep it logically awesome.","hook_id":1,"hook":{"id":1}}`},
		{name: "empty ping", eventType: "ping", body: ``},
		{name: "meta", eventType: "meta", body: `{"action":"deleted","hook_id":1,"hook":{"id":1},"repository":{"full_name":"octocat/Hello-World"}}`},
		{name: "workflow run", eventType: "workflow_run", body: `{"action":"completed","workflow":{"id":1,"path":".github/workflows/ci.yml"},"workflow_run":{"id":2},"repository":{"full_name":"octocat/Hello-World"}}`},
		{name: "workflow dispatch", eventType: "workflow_dispatch", body: `{"ref":"refs/heads/main","workflow":".github/workflows/ci.yml","inputs":null,"repository":{"full_name":"octocat/Hello-World"}}`},
		{name: "deployment", eventType: "deployment", body: `{"action":"created","deployment":{"id":1},"workflow":{"id":1},"workflow_run":{"id":2},"repository":{"full_name":"octocat/Hello-World"}}`},
		{name: "deployment status", eventType: "deployment_status", body: `{"action":"created","deployment":{"id":1},"deployment_status":{"id":2},"check_run":{"id":3},"workflow_run":{"id":4},"repository":{"full_name":"octocat/Hello-World"}}`},
		{name: "deployment review", eventType: "deployment_review", body: `{"action":"approved","comment":"ship it","since":"2026-01-01T00:00:00Z","workflow_run":{"id":1},"repository":{"full_name":"octocat/Hello-World"}}`},
		{name: "deployment protection rule", eventType: "deployment_protection_rule", body: `{"action":"requested","ref":"refs/heads/main","sha":"abc","deployment":{"id":1},"deployment_callback_url":"https://api.github.com/example","repository":{"full_name":"octocat/Hello-World"}}`},
		{name: "code scanning alert", eventType: "code_scanning_alert", body: `{"action":"created","alert":{"number":1,"tool":{"name":"CodeQL"}},"ref":"refs/heads/main","commit_oid":"abc","repository":{"full_name":"octocat/Hello-World"}}`},
		{name: "create", eventType: "create", body: `{"ref":"main","ref_type":"branch","master_branch":"main","description":null,"pusher_type":"user","repository":{"full_name":"octocat/Hello-World"}}`},
		{name: "delete", eventType: "delete", body: `{"ref":"main","ref_type":"branch","pusher_type":"user","repository":{"full_name":"octocat/Hello-World"}}`},
		{name: "dependabot alert", eventType: "dependabot_alert", body: `{"action":"created","alert":{"number":1,"dependency":{}},"repository":{"full_name":"octocat/Hello-World"}}`},
		{name: "secret scanning alert", eventType: "secret_scanning_alert", body: `{"action":"created","alert":{"number":1,"secret_type":"token"},"repository":{"full_name":"octocat/Hello-World"}}`},
		{name: "secret scanning alert location", eventType: "secret_scanning_alert_location", body: `{"action":"created","alert":{"number":1,"secret_type":"token"},"location":{},"repository":{"full_name":"octocat/Hello-World"}}`},
		{name: "team add", eventType: "team_add", body: `{"team":{"id":1},"repository":{"full_name":"octocat/Hello-World"}}`},
		{name: "membership", eventType: "membership", body: `{"action":"added","member":{"id":1},"scope":"team","team":{"id":1}}`},
		{name: "pull request review comment", eventType: "pull_request_review_comment", body: `{"action":"created","pull_request":{"number":42},"comment":{"id":1,"commit_id":"abc"},"repository":{"full_name":"octocat/Hello-World"}}`},
		{name: "issue comment on pull request", eventType: "issue_comment", body: `{"action":"created","issue":{"number":7,"pull_request":{}},"comment":{"id":1},"repository":{"full_name":"octocat/Hello-World"}}`},
		{name: "sub issues", eventType: "sub_issues", body: `{"action":"sub_issue_added","parent_issue":{"number":1},"sub_issue":{"number":2},"repository":{"full_name":"octocat/Hello-World"}}`},
		{name: "star", eventType: "star", body: `{"action":"created","starred_at":"2026-01-01T00:00:00Z","repository":{"full_name":"octocat/Hello-World"}}`},
		{name: "watch", eventType: "watch", body: `{"action":"started","repository":{"full_name":"octocat/Hello-World"}}`},
		{name: "repository dispatch", eventType: "repository_dispatch", body: `{"action":"deploy","branch":"main","client_payload":null,"repository":{"full_name":"octocat/Hello-World"}}`},
		{name: "label", eventType: "label", body: `{"action":"created","label":{"id":1},"repository":{"full_name":"octocat/Hello-World"}}`},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			headers := http.Header{}
			headers.Set("X-GitHub-Event", tc.eventType)

			result, err := definition.HandleWebhook([]byte(tc.body), headers, config)
			require.NoError(t, err)
			require.NotNil(t, result.Event)
			event, ok := result.Event.Event.(githubTriggerEvent)
			require.True(t, ok)
			require.Equal(t, tc.eventType, event.EventType)
		})
	}
}

func TestGitHubEventShapesCoverSupportedEventTypes(t *testing.T) {
	t.Parallel()

	for _, eventType := range supportedGitHubEventTypes {
		_, ok := githubEventShapes[eventType]
		require.True(t, ok, "missing payload shape for %s", eventType)
	}
	require.Len(t, githubEventShapes, len(supportedGitHubEventTypes))
}

func TestGitHubIngestRejectsFormBodyWithoutPayloadField(t *testing.T) {
	t.Parallel()

	definition, ok := GetDefinition("github")
	require.True(t, ok)

	config, err := definition.DecodeConfig(nil)
	require.NoError(t, err)

	headers := http.Header{}
	headers.Set("Content-Type", "application/x-www-form-urlencoded")
	headers.Set("X-GitHub-Event", "ping")

	_, err = definition.HandleWebhook([]byte(`{"action":"opened"}`), headers, config)
	require.ErrorIs(t, err, ErrBadRequest)
}

func TestGitHubFilterDefaultDeny(t *testing.T) {
	t.Parallel()

	definition, ok := GetDefinition("github")
	require.True(t, ok)

	config, err := definition.DecodeConfig(nil)
	require.NoError(t, err)

	match, err := config.Filter(t.Context(), githubTriggerEvent{EventType: "push"})
	require.NoError(t, err)
	require.True(t, match)

	match, err = config.Filter(t.Context(), githubTriggerEvent{EventType: "bogus"})
	require.NoError(t, err)
	require.False(t, match)
}

func TestGitHubFilterCEL(t *testing.T) {
	t.Parallel()

	definition, ok := GetDefinition("github")
	require.True(t, ok)

	config, err := definition.DecodeConfig(map[string]any{
		"filter": `event.action == "opened"`,
	})
	require.NoError(t, err)

	match, err := config.Filter(t.Context(), githubTriggerEvent{EventType: "pull_request", Action: "opened"})
	require.NoError(t, err)
	require.True(t, match)

	match, err = config.Filter(t.Context(), githubTriggerEvent{EventType: "pull_request", Action: "closed"})
	require.NoError(t, err)
	require.False(t, match)
}
