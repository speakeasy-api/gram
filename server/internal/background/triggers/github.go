package triggers

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"hash"
	"net/http"
	"net/url"
	"reflect"
	"strconv"
	"strings"
	"time"

	"github.com/google/cel-go/cel"
	"slices"
)

// githubTriggerConfig is the instance config for the GitHub trigger. It
// exposes the shared webhook filter knobs — a CEL filter expression and an
// event-type allowlist that narrows the default-deny supportedGitHubEventTypes
// set. No vendor-specific configuration is required: the GitHub webhook shape
// is fixed, so everything realistically expressible is reachable through CEL
// over the typed event.
type githubTriggerConfig struct {
	FilterExpr string   `json:"filter,omitempty"`
	EventTypes []string `json:"event_types,omitempty"`

	compiledFilter cel.Program
}

func (c githubTriggerConfig) Filter(ctx context.Context, event any) (bool, error) {
	githubEvent, ok := event.(githubTriggerEvent)
	if !ok {
		return false, fmt.Errorf("expected githubTriggerEvent, got %T", event)
	}
	return evalWebhookFilter(ctx, c.compiledFilter, c.EventTypes, event, githubEvent.EventType, supportedGitHubEventTypes)
}

// githubWebhookPayload is the shape GitHub delivers for every event. The
// fields surfaced here are the ones the trigger uses to derive correlation id
// and routing metadata; the rest of the payload is carried verbatim as Payload
// on the event so CEL filters and the assistant can navigate vendor-specific
// shapes.
type githubWebhookPayload struct {
	Action      string             `json:"action,omitempty"`
	Number      int                `json:"number,omitempty"`
	Issue       *githubIssue       `json:"issue,omitempty"`
	PullRequest *githubPullRequest `json:"pull_request,omitempty"`
	Comment     *githubComment     `json:"comment,omitempty"`
	Review      *githubReview      `json:"review,omitempty"`
	Ref         string             `json:"ref,omitempty"`
	Repository  githubRepository   `json:"repository"`
}

type githubIssue struct {
	Number int `json:"number"`
	// PullRequest is present on the issue object only when the issue is
	// actually a pull request. GitHub attaches it to issue_comment payloads so
	// a PR comment can be told apart from a plain issue comment; presence is
	// the only signal we need, so the body is intentionally empty.
	PullRequest *githubIssuePullRequestRef `json:"pull_request,omitempty"`
}

type githubIssuePullRequestRef struct{}

type githubPullRequest struct {
	Number int `json:"number"`
}

type githubComment struct {
	CommitID string `json:"commit_id,omitempty"`
}

// UnmarshalJSON accepts the comment object carried by comment events and
// ignores the plain-string comment that deployment_review payloads carry.
func (c *githubComment) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		*c = githubComment{CommitID: ""}
		return nil
	}
	type plain githubComment
	var decoded plain
	if err := json.Unmarshal(trimmed, &decoded); err != nil {
		return fmt.Errorf("decode github comment: %w", err)
	}
	*c = githubComment(decoded)
	return nil
}

type githubReview struct {
	// Reviews on a PR don't repeat the PR number at the top level; the
	// pull_request sibling field carries it for review events.
}

type githubRepository struct {
	FullName string `json:"full_name"`
}

// githubTriggerEvent is the normalized event surfaced to CEL filters and
// downstream consumers. EventType is the value of the X-GitHub-Event header
// (e.g. push, pull_request, issues); Action is the verb GitHub attaches to
// action-bearing events (opened, closed, …). Repo carries the full_name of
// the repository the event originated from, and Ref/Number surface the
// event-specific routing key so correlation can route to the right assistant
// conversation without CEL re-parsing the raw payload.
type githubTriggerEvent struct {
	EventType  string          `json:"event_type" cel:"event_type"`
	Action     string          `json:"action,omitempty" cel:"action"`
	Repo       string          `json:"repo" cel:"repo"`
	Ref        string          `json:"ref,omitempty" cel:"ref"`
	Number     int             `json:"number,omitempty" cel:"number"`
	Payload    json.RawMessage `json:"payload,omitempty" cel:"payload"`
	ReceivedAt string          `json:"received_at,omitempty" cel:"received_at"`
}

// supportedGitHubEventTypes is the default-deny allowlist of X-GitHub-Event
// values the GitHub trigger accepts when an instance does not narrow
// `event_types`. It is the full set GitHub can deliver to a repository or
// organization webhook (see
// https://docs.github.com/webhooks/webhook-events-and-payloads) so any event a
// user subscribes to can be opted into; CEL filters narrow further on
// action/repo/number.
var supportedGitHubEventTypes = []string{
	"branch_protection_configuration",
	"branch_protection_rule",
	"check_run",
	"check_suite",
	"code_scanning_alert",
	"commit_comment",
	"create",
	"custom_property",
	"custom_property_values",
	"delete",
	"dependabot_alert",
	"deploy_key",
	"deployment",
	"deployment_protection_rule",
	"deployment_review",
	"deployment_status",
	"discussion",
	"discussion_comment",
	"fork",
	"github_app_authorization",
	"gollum",
	"installation",
	"installation_repositories",
	"installation_target",
	"issue_comment",
	"issue_dependencies",
	"issues",
	"label",
	"marketplace_purchase",
	"member",
	"membership",
	"merge_group",
	"meta",
	"milestone",
	"org_block",
	"organization",
	"package",
	"page_build",
	"personal_access_token_request",
	"ping",
	"project",
	"project_card",
	"project_column",
	"projects_v2",
	"projects_v2_item",
	"projects_v2_status_update",
	"public",
	"pull_request",
	"pull_request_review",
	"pull_request_review_comment",
	"pull_request_review_thread",
	"push",
	"registry_package",
	"release",
	"repository",
	"repository_advisory",
	"repository_dispatch",
	"repository_import",
	"repository_ruleset",
	"repository_vulnerability_alert",
	"secret_scanning_alert",
	"secret_scanning_alert_location",
	"secret_scanning_scan",
	"security_advisory",
	"security_and_analysis",
	"sponsorship",
	"star",
	"status",
	"sub_issues",
	"team",
	"team_add",
	"watch",
	"workflow_dispatch",
	"workflow_job",
	"workflow_run",
}

// githubWebhookSecretEnv is the environment variable holding the GitHub
// webhook secret. Declared as a constant so the name is referenced rather
// than inlined — gosec's G101 flags inline string literals containing
// "SECRET" as potential hardcoded credentials.
const githubWebhookSecretEnv = "GITHUB_WEBHOOK_SECRET" //nolint:gosec // env var name, not a credential

func newGitHubDefinition() Definition {
	schema := buildInputSchema[githubTriggerConfig](
		withArrayItemsEnum("event_types", toAnySlice(supportedGitHubEventTypes)...),
	)
	compiled := mustCompileSchema(schema)
	vendor := WebhookVendor{
		Slug:            DefinitionSlugGithub,
		Title:           "GitHub",
		Description:     "Receive GitHub webhooks and map them to Speakeasy trigger events.",
		EventType:       reflect.TypeFor[githubTriggerEvent](),
		EnvRequirements: []EnvRequirement{{Name: githubWebhookSecretEnv, Description: "GitHub webhook secret used to verify webhook signatures.", Required: true}},
		SecretEnv:       githubWebhookSecretEnv,
		Signature: HMACScheme{
			NewHash:         func(key []byte) hash.Hash { return hmac.New(sha256.New, key) },
			Header:          "X-Hub-Signature-256",
			Encoding:        "hex",
			Prefix:          "sha256=",
			Template:        "{body}",
			TimestampHeader: "",
			TimestampSkew:   0,
		},
		SupportedEventTypes: supportedGitHubEventTypes,
		Authenticate:        nil,
		Handshake:           nil,
		Ingest:              githubIngest,
	}
	return NewWebhookDefinition(vendor, schema, compiled, func(raw map[string]any) (Config, error) {
		cfg, err := decodeConfig[githubTriggerConfig](raw, compiled)
		if err != nil {
			return nil, err
		}
		for _, eventType := range cfg.EventTypes {
			if !slices.Contains(supportedGitHubEventTypes, eventType) {
				return nil, fmt.Errorf("unsupported github event type %q", eventType)
			}
		}
		prog, err := compileCELFilter(reflect.TypeFor[githubTriggerEvent](), cfg.FilterExpr)
		if err != nil {
			return nil, err
		}
		cfg.compiledFilter = prog
		return cfg, nil
	})
}

// webhookBodyDigest returns a SHA-256 content identifier over the raw signed
// webhook request body. Providers that sign only the body (GitHub, Linear)
// use this digest so unsigned delivery headers cannot alter deduplication.
func webhookBodyDigest(body []byte) string {
	sum := sha256.Sum256(body)
	return "sha256:" + hex.EncodeToString(sum[:])
}

func githubIngest(body []byte, headers http.Header) (*WebhookIngest, error) {
	eventType := headers.Get("X-GitHub-Event")
	if eventType == "" {
		return nil, fmt.Errorf("%w: missing X-GitHub-Event header", ErrBadRequest)
	}

	// A webhook configured with the application/x-www-form-urlencoded content
	// type delivers the JSON under a `payload` form field rather than as the
	// raw body. Unwrap it so both GitHub content types ingest. The signature
	// and deduplication digest are computed over the raw signed body.
	signedBody := body
	payloadBytes := signedBody
	if strings.HasPrefix(strings.ToLower(headers.Get("Content-Type")), "application/x-www-form-urlencoded") {
		values, err := url.ParseQuery(string(signedBody))
		if err != nil {
			return nil, fmt.Errorf("%w: decode github form body: %w", ErrBadRequest, err)
		}
		if !values.Has("payload") {
			return nil, fmt.Errorf("%w: decode github form body: missing payload", ErrBadRequest)
		}
		payloadBytes = []byte(values.Get("payload"))
	}

	// GitHub ping events may carry an empty body or a zen-only body; treat an
	// empty body as an empty payload rather than failing JSON unmarshaling.
	var payload githubWebhookPayload
	if len(payloadBytes) > 0 {
		if err := json.Unmarshal(payloadBytes, &payload); err != nil {
			return nil, fmt.Errorf("%w: decode github payload: %w", ErrBadRequest, err)
		}
	}

	if err := validateGitHubEventShape(eventType, payloadBytes); err != nil {
		return nil, err
	}

	// GitHub signs only the body, so the X-GitHub-Delivery and X-GitHub-Event
	// headers are not part of the deduplication id. The dispatcher scopes the
	// body digest to the trigger instance.
	eventID := webhookBodyDigest(signedBody)

	repo := payload.Repository.FullName
	correlationID := githubCorrelationID(eventType, payload, repo)
	number := githubEventNumber(eventType, payload)
	ref := githubEventRef(payload)

	return &WebhookIngest{
		Response:      nil,
		EventID:       eventID,
		CorrelationID: correlationID,
		Event: githubTriggerEvent{
			EventType:  eventType,
			Action:     payload.Action,
			Repo:       repo,
			Ref:        ref,
			Number:     number,
			Payload:    payloadBytes,
			ReceivedAt: time.Now().UTC().Format(time.RFC3339Nano),
		},
	}, nil
}

// githubShapeMarkerKeys are top-level payload keys that GitHub includes only
// for a known set of event types. A payload that carries one of these keys
// with a non-null value must arrive with an X-GitHub-Event value whose shape
// allows it.
var githubShapeMarkerKeys = []string{
	"pull_request", "issue", "comment", "review", "discussion", "forkee", "zen", "ref_type", "thread",
	"deployment", "deployment_status", "since", "deployment_callback_url", "master_branch", "scope", "location", "commit_oid",
}

// githubEventShape describes the signed payload for one X-GitHub-Event value.
// required lists keys the payload must contain; a dotted key such as
// "alert.dependency" names a key inside a top-level object. markers lists the
// githubShapeMarkerKeys the event may carry. forbidden lists keys the event
// never carries.
type githubEventShape struct {
	required  []string
	markers   []string
	forbidden []string
}

// githubEventShapes holds the payload shape for every event type in
// supportedGitHubEventTypes, taken from GitHub's webhook payload schemas and
// documentation. Together the required, marker and forbidden keys tell each
// documented payload apart from the other event types. Event types with no
// required keys (for example watch, public, repository, and ping, which may
// arrive with an empty body) carry only the common envelope fields, so their
// X-GitHub-Event value is checked against the marker keys only.
// Deduplication uses the signed body digest, so the header value never
// changes whether a delivery dispatches.
var githubEventShapes = map[string]githubEventShape{
	"branch_protection_configuration": {required: nil, markers: nil, forbidden: nil},
	"branch_protection_rule":          {required: []string{"rule"}, markers: nil, forbidden: nil},
	"check_run":                       {required: []string{"check_run"}, markers: nil, forbidden: nil},
	"check_suite":                     {required: []string{"check_suite"}, markers: nil, forbidden: nil},
	"code_scanning_alert":             {required: []string{"alert", "commit_oid", "alert.tool"}, markers: []string{"commit_oid"}, forbidden: nil},
	"commit_comment":                  {required: []string{"comment"}, markers: []string{"comment"}, forbidden: nil},
	"create":                          {required: []string{"ref", "ref_type", "master_branch"}, markers: []string{"master_branch", "ref_type"}, forbidden: nil},
	"custom_property":                 {required: []string{"definition"}, markers: nil, forbidden: nil},
	"custom_property_values":          {required: []string{"new_property_values"}, markers: nil, forbidden: nil},
	"delete":                          {required: []string{"ref", "ref_type"}, markers: []string{"ref_type"}, forbidden: nil},
	"dependabot_alert":                {required: []string{"alert.dependency"}, markers: nil, forbidden: nil},
	"deploy_key":                      {required: []string{"key"}, markers: nil, forbidden: nil},
	"deployment":                      {required: []string{"deployment", "workflow"}, markers: []string{"deployment"}, forbidden: nil},
	"deployment_protection_rule":      {required: []string{"deployment_callback_url"}, markers: []string{"deployment", "deployment_callback_url"}, forbidden: nil},
	"deployment_review":               {required: []string{"since", "workflow_run"}, markers: []string{"comment", "since"}, forbidden: nil},
	"deployment_status":               {required: []string{"deployment", "deployment_status"}, markers: []string{"deployment", "deployment_status"}, forbidden: nil},
	"discussion":                      {required: []string{"discussion"}, markers: []string{"discussion"}, forbidden: nil},
	"discussion_comment":              {required: []string{"discussion", "comment"}, markers: []string{"comment", "discussion"}, forbidden: nil},
	"fork":                            {required: []string{"forkee"}, markers: []string{"forkee"}, forbidden: nil},
	"github_app_authorization":        {required: nil, markers: nil, forbidden: nil},
	"gollum":                          {required: []string{"pages"}, markers: nil, forbidden: nil},
	"installation":                    {required: nil, markers: nil, forbidden: nil},
	"installation_repositories":       {required: []string{"repositories_added", "repositories_removed"}, markers: nil, forbidden: nil},
	"installation_target":             {required: []string{"target_type"}, markers: nil, forbidden: nil},
	"issue_comment":                   {required: []string{"issue", "comment"}, markers: []string{"comment", "issue"}, forbidden: nil},
	"issue_dependencies":              {required: []string{"blocked_issue", "blocking_issue"}, markers: nil, forbidden: nil},
	"issues":                          {required: []string{"issue"}, markers: []string{"issue"}, forbidden: nil},
	"label":                           {required: []string{"label"}, markers: nil, forbidden: nil},
	"marketplace_purchase":            {required: []string{"marketplace_purchase"}, markers: nil, forbidden: nil},
	"member":                          {required: []string{"member"}, markers: nil, forbidden: nil},
	"membership":                      {required: []string{"member", "team", "scope"}, markers: []string{"scope"}, forbidden: nil},
	"merge_group":                     {required: []string{"merge_group"}, markers: nil, forbidden: nil},
	"meta":                            {required: []string{"hook_id"}, markers: nil, forbidden: nil},
	"milestone":                       {required: []string{"milestone"}, markers: nil, forbidden: nil},
	"org_block":                       {required: []string{"blocked_user"}, markers: nil, forbidden: nil},
	"organization":                    {required: nil, markers: nil, forbidden: nil},
	"package":                         {required: []string{"package"}, markers: nil, forbidden: nil},
	"page_build":                      {required: []string{"build"}, markers: nil, forbidden: nil},
	"personal_access_token_request":   {required: []string{"personal_access_token_request"}, markers: nil, forbidden: nil},
	"ping":                            {required: nil, markers: []string{"zen"}, forbidden: nil},
	"project":                         {required: []string{"project"}, markers: nil, forbidden: nil},
	"project_card":                    {required: []string{"project_card"}, markers: nil, forbidden: nil},
	"project_column":                  {required: []string{"project_column"}, markers: nil, forbidden: nil},
	"projects_v2":                     {required: []string{"projects_v2"}, markers: nil, forbidden: nil},
	"projects_v2_item":                {required: []string{"projects_v2_item"}, markers: nil, forbidden: nil},
	"projects_v2_status_update":       {required: []string{"projects_v2_status_update"}, markers: nil, forbidden: nil},
	"public":                          {required: nil, markers: nil, forbidden: nil},
	"pull_request":                    {required: []string{"pull_request"}, markers: []string{"pull_request"}, forbidden: nil},
	"pull_request_review":             {required: []string{"pull_request", "review"}, markers: []string{"pull_request", "review"}, forbidden: nil},
	"pull_request_review_comment":     {required: []string{"pull_request", "comment"}, markers: []string{"comment", "pull_request"}, forbidden: nil},
	"pull_request_review_thread":      {required: []string{"pull_request", "thread"}, markers: []string{"pull_request", "thread"}, forbidden: nil},
	"push":                            {required: []string{"ref", "before", "after"}, markers: nil, forbidden: nil},
	"registry_package":                {required: []string{"registry_package"}, markers: nil, forbidden: nil},
	"release":                         {required: []string{"release"}, markers: nil, forbidden: nil},
	"repository":                      {required: nil, markers: nil, forbidden: nil},
	"repository_advisory":             {required: []string{"repository_advisory"}, markers: nil, forbidden: nil},
	"repository_dispatch":             {required: []string{"branch", "client_payload"}, markers: nil, forbidden: nil},
	"repository_import":               {required: []string{"status"}, markers: nil, forbidden: nil},
	"repository_ruleset":              {required: []string{"repository_ruleset"}, markers: nil, forbidden: nil},
	"repository_vulnerability_alert":  {required: []string{"alert.affected_package_name"}, markers: nil, forbidden: nil},
	"secret_scanning_alert":           {required: []string{"alert.secret_type"}, markers: nil, forbidden: nil},
	"secret_scanning_alert_location":  {required: []string{"alert", "location"}, markers: []string{"location"}, forbidden: nil},
	"secret_scanning_scan":            {required: []string{"type", "source"}, markers: nil, forbidden: nil},
	"security_advisory":               {required: []string{"security_advisory"}, markers: nil, forbidden: nil},
	"security_and_analysis":           {required: []string{"changes"}, markers: nil, forbidden: []string{"action"}},
	"sponsorship":                     {required: []string{"sponsorship"}, markers: nil, forbidden: nil},
	"star":                            {required: []string{"starred_at"}, markers: nil, forbidden: nil},
	"status":                          {required: []string{"sha", "state", "commit"}, markers: nil, forbidden: nil},
	"sub_issues":                      {required: []string{"parent_issue", "sub_issue"}, markers: nil, forbidden: nil},
	"team":                            {required: []string{"team", "action"}, markers: nil, forbidden: nil},
	"team_add":                        {required: []string{"team"}, markers: nil, forbidden: []string{"action"}},
	"watch":                           {required: nil, markers: nil, forbidden: nil},
	"workflow_dispatch":               {required: []string{"ref", "workflow"}, markers: nil, forbidden: nil},
	"workflow_job":                    {required: []string{"workflow_job"}, markers: []string{"deployment"}, forbidden: nil},
	"workflow_run":                    {required: []string{"workflow", "workflow_run"}, markers: nil, forbidden: nil},
}

// validateGitHubEventShape checks the unsigned X-GitHub-Event header against
// the signed payload: the payload must carry every key the event type
// requires, must not carry a key the event type never carries, and must not
// carry a marker key that belongs to a different event type. A mismatch is
// refused with ErrBadRequest. Event types outside githubEventShapes are not in
// supportedGitHubEventTypes, so the event-type allowlist drops them without
// dispatch.
func validateGitHubEventShape(eventType string, payloadBytes []byte) error {
	shape, ok := githubEventShapes[eventType]
	if !ok {
		return nil
	}

	keys := map[string]json.RawMessage{}
	if len(bytes.TrimSpace(payloadBytes)) > 0 {
		if err := json.Unmarshal(payloadBytes, &keys); err != nil {
			return fmt.Errorf("%w: decode github payload: %w", ErrBadRequest, err)
		}
	}

	for _, key := range shape.required {
		if !githubPayloadHasKey(keys, key) {
			return fmt.Errorf("%w: X-GitHub-Event %q requires payload field %q", ErrBadRequest, eventType, key)
		}
	}
	for _, key := range shape.forbidden {
		if _, ok := keys[key]; ok {
			return fmt.Errorf("%w: X-GitHub-Event %q does not carry payload field %q", ErrBadRequest, eventType, key)
		}
	}
	for _, key := range githubShapeMarkerKeys {
		raw, ok := keys[key]
		if !ok || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
			continue
		}
		if !slices.Contains(shape.markers, key) {
			return fmt.Errorf("%w: X-GitHub-Event %q does not match payload field %q", ErrBadRequest, eventType, key)
		}
	}
	return nil
}

// githubPayloadHasKey reports whether keys contains key. A dotted key
// ("alert.dependency") names a key inside a top-level JSON object.
func githubPayloadHasKey(keys map[string]json.RawMessage, key string) bool {
	parent, child, nested := strings.Cut(key, ".")
	raw, ok := keys[parent]
	if !ok {
		return false
	}
	if !nested {
		return true
	}
	var inner map[string]json.RawMessage
	if err := json.Unmarshal(raw, &inner); err != nil {
		return false
	}
	_, ok = inner[child]
	return ok
}

// githubEventNumber returns the integer routing key for the event when one
// applies (issue/PR/review number). 0 when the event has no number.
func githubEventNumber(eventType string, payload githubWebhookPayload) int {
	switch eventType {
	case "pull_request", "pull_request_review", "pull_request_review_comment", "pull_request_review_thread":
		if payload.PullRequest != nil {
			return payload.PullRequest.Number
		}
	case "issues", "issue_comment":
		if payload.Issue != nil {
			return payload.Issue.Number
		}
	}
	return payload.Number
}

// githubEventRef returns the branch ref for push events (e.g. "main" from
// "refs/heads/main") so correlation can route pushes to a per-branch
// conversation. Empty for non-push events.
func githubEventRef(payload githubWebhookPayload) string {
	if payload.Ref == "" {
		return ""
	}
	return strings.TrimPrefix(payload.Ref, "refs/heads/")
}

// githubCorrelationID routes each GitHub event to the assistant conversation
// that should own it. PRs fold all reviews/review comments onto the PR so the
// assistant sees the whole review thread as one context; issues fold comments
// onto the issue; pushes key on repo + branch so each branch is its own
// conversation; everything else keys on the repo so team-level events
// (stars, forks, members) don't fragment across per-event conversations.
func githubCorrelationID(eventType string, payload githubWebhookPayload, repo string) string {
	if repo == "" {
		repo = "unknown"
	}
	switch eventType {
	case "pull_request", "pull_request_review", "pull_request_review_comment", "pull_request_review_thread":
		if payload.PullRequest != nil {
			return "github:" + repo + "/pr:" + strconv.Itoa(payload.PullRequest.Number)
		}
	case "issues", "issue_comment":
		if payload.Issue != nil {
			// issue_comment fires for comments on both issues and pull requests.
			// When the issue carries a pull_request ref the comment is on a PR,
			// so fold it onto the PR's conversation instead of opening a separate
			// /issue: thread for the same number.
			if payload.Issue.PullRequest != nil {
				return "github:" + repo + "/pr:" + strconv.Itoa(payload.Issue.Number)
			}
			return "github:" + repo + "/issue:" + strconv.Itoa(payload.Issue.Number)
		}
	case "push":
		branch := githubEventRef(payload)
		if branch != "" {
			return "github:" + repo + "/branch:" + branch
		}
	case "commit_comment":
		if payload.Comment != nil && payload.Comment.CommitID != "" {
			return "github:" + repo + "/commit:" + payload.Comment.CommitID
		}
	}
	return "github:" + repo
}
