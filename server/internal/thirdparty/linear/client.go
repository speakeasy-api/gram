// Package linear files Linear issues through Linear's GraphQL API.
package linear

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/speakeasy-api/gram/server/internal/guardian"
	"github.com/speakeasy-api/gram/server/internal/o11y"
	"github.com/speakeasy-api/gram/server/internal/oautherr"
)

const (
	// defaultBaseURL is Linear's GraphQL endpoint.
	defaultBaseURL = "https://api.linear.app/graphql"
	// requestTimeout bounds each request; callers own retries.
	requestTimeout = 30 * time.Second
	// responseLimit bounds a response body. Replies here are a few hundred bytes.
	responseLimit = 1 << 20 // 1 MiB
	// maxTitleLength keeps titles readable and inside Linear's limits.
	maxTitleLength = 250
	// maxDescriptionLength bounds the Markdown description.
	maxDescriptionLength = 50_000
)

// Kind tells the caller whether a failed request is worth retrying.
type Kind int

const (
	// KindTransient failures (network, 5xx, rate limits) are retried.
	KindTransient Kind = iota
	// KindPermanent failures (an invalid request) will fail the same way again.
	KindPermanent
	// KindConfiguration failures (missing or rejected credentials, unknown
	// team) need an operator.
	KindConfiguration
)

// Error is a classified Linear failure. Messages never include the API key.
type Error struct {
	Kind Kind
	// Code is a short stable reason suitable for storing.
	Code string
	// RetryAfter is the delay Linear asked for, or zero.
	RetryAfter time.Duration
	message    string
	cause      error
}

func (e *Error) Error() string { return "linear: " + e.message }
func (e *Error) Unwrap() error { return e.cause }

// PermanentError reports a request the caller knows cannot succeed, such as
// one built from invalid data.
func PermanentError(code string) error {
	return &Error{Kind: KindPermanent, Code: code, RetryAfter: 0, message: code, cause: nil}
}

// ErrNotConfigured is returned when the API key or team ID is missing.
var ErrNotConfigured = &Error{Kind: KindConfiguration, Code: "not_configured", RetryAfter: 0, message: "Linear is not configured", cause: nil}

// Config holds operator credentials and where issues are filed.
type Config struct {
	// APIKey is a Linear API key with permission to read issues and create
	// issues in TeamID. EnsureIssue reads existing issues before creating one.
	APIKey string
	// TeamID is the team issues are filed in.
	TeamID string
	// ProjectID optionally adds issues to a project.
	ProjectID string
	// DelegateID optionally delegates issues to an agent user.
	DelegateID string
}

// Issue is an issue to file. ID is chosen by the caller so that retries
// after an unrecorded success find the issue instead of filing it again.
type Issue struct {
	ID          uuid.UUID
	Title       string
	Description string
}

// Filed identifies a filed issue.
type Filed struct {
	// Identifier is the human key, such as GRW-123.
	Identifier string
	URL        string
}

// Client files issues.
type Client struct {
	config     Config
	httpClient *guardian.HTTPClient
	baseURL    string
}

// New returns a client. It works without credentials, but every call then
// returns ErrNotConfigured; use Configured to check first.
func New(policy *guardian.Policy, config Config) *Client {
	config.APIKey = strings.TrimSpace(config.APIKey)
	config.TeamID = strings.TrimSpace(config.TeamID)
	config.ProjectID = strings.TrimSpace(config.ProjectID)
	config.DelegateID = strings.TrimSpace(config.DelegateID)
	httpClient := policy.PooledClient(guardian.WithCheckRedirect(func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }))
	httpClient.Timeout = requestTimeout
	return &Client{config: config, httpClient: httpClient, baseURL: defaultBaseURL}
}

// Configured reports whether the API key and team ID are set.
func (c *Client) Configured() bool {
	return c != nil && c.config.APIKey != "" && c.config.TeamID != ""
}

// EnsureIssue files issue unless an issue with its ID already exists, and
// returns the issue either way.
func (c *Client) EnsureIssue(ctx context.Context, issue Issue) (Filed, error) {
	if !c.Configured() {
		return Filed{}, ErrNotConfigured
	}
	if issue.ID == uuid.Nil || strings.TrimSpace(issue.Title) == "" || utf8.RuneCountInString(issue.Title) > maxTitleLength || len(issue.Description) > maxDescriptionLength {
		return Filed{}, &Error{Kind: KindPermanent, Code: "invalid_issue", RetryAfter: 0, message: "invalid issue", cause: nil}
	}
	existing, err := c.findIssue(ctx, issue.ID)
	if err != nil || existing != nil {
		return derefFiled(existing), err
	}
	return c.createIssue(ctx, issue)
}

// LookupIssue reconciles an earlier creation without creating another issue.
func (c *Client) LookupIssue(ctx context.Context, id uuid.UUID) (*Filed, error) {
	if !c.Configured() {
		return nil, ErrNotConfigured
	}
	return c.findIssue(ctx, id)
}

func derefFiled(f *Filed) Filed {
	if f == nil {
		return Filed{Identifier: "", URL: ""}
	}
	return *f
}

type issueNode struct {
	Identifier string `json:"identifier"`
	URL        string `json:"url"`
}

func (c *Client) findIssue(ctx context.Context, id uuid.UUID) (*Filed, error) {
	var data struct {
		Issues struct {
			Nodes []issueNode `json:"nodes"`
		} `json:"issues"`
	}
	query := `query($id: ID!) { issues(filter: { id: { eq: $id } }, includeArchived: true) { nodes { identifier url } } }`
	if err := c.do(ctx, query, map[string]any{"id": id.String()}, &data); err != nil {
		return nil, err
	}
	// Only an explicit empty result confirms that no ticket was filed.
	if data.Issues.Nodes == nil || (len(data.Issues.Nodes) > 0 && data.Issues.Nodes[0].URL == "") {
		return nil, &Error{Kind: KindTransient, Code: "invalid_response", RetryAfter: 0, message: "incomplete issue lookup", cause: nil}
	}
	if len(data.Issues.Nodes) == 0 {
		return nil, nil
	}
	n := data.Issues.Nodes[0]
	return &Filed{Identifier: n.Identifier, URL: n.URL}, nil
}

func (c *Client) createIssue(ctx context.Context, issue Issue) (Filed, error) {
	input := map[string]any{
		"id":          issue.ID.String(),
		"teamId":      c.config.TeamID,
		"title":       issue.Title,
		"description": issue.Description,
	}
	if c.config.ProjectID != "" {
		input["projectId"] = c.config.ProjectID
	}
	if c.config.DelegateID != "" {
		input["delegateId"] = c.config.DelegateID
	}
	var data struct {
		IssueCreate struct {
			Success bool       `json:"success"`
			Issue   *issueNode `json:"issue"`
		} `json:"issueCreate"`
	}
	mutation := `mutation($input: IssueCreateInput!) { issueCreate(input: $input) { success issue { identifier url } } }`
	if err := c.do(ctx, mutation, map[string]any{"input": input}, &data); err != nil {
		return Filed{}, err
	}
	if !data.IssueCreate.Success || data.IssueCreate.Issue == nil {
		return Filed{}, &Error{Kind: KindTransient, Code: "not_created", RetryAfter: 0, message: "issue was not created", cause: nil}
	}
	return Filed{Identifier: data.IssueCreate.Issue.Identifier, URL: data.IssueCreate.Issue.URL}, nil
}

type graphQLError struct {
	Message    string `json:"message"`
	Extensions struct {
		Code string `json:"code"`
		Type string `json:"type"`
	} `json:"extensions"`
}

// do sends one GraphQL request and decodes data into out.
func (c *Client) do(ctx context.Context, query string, variables map[string]any, out any) error {
	body, err := json.Marshal(map[string]any{"query": query, "variables": variables})
	if err != nil {
		return &Error{Kind: KindPermanent, Code: "invalid_request", RetryAfter: 0, message: "encode request", cause: err}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL, bytes.NewReader(body))
	if err != nil {
		return &Error{Kind: KindPermanent, Code: "invalid_request", RetryAfter: 0, message: "build request", cause: err}
	}
	req.Header.Set("Content-Type", "application/json")
	// Linear API keys are sent as-is, without a Bearer prefix. Reject invalid
	// header values as configuration errors without retaining or exposing them.
	if !validHeaderValue(c.config.APIKey) {
		return &Error{Kind: KindConfiguration, Code: "invalid_configuration", RetryAfter: 0, message: "API key cannot be used in an authorization header", cause: nil}
	}
	req.Header.Set("Authorization", c.config.APIKey)
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return &Error{Kind: KindTransient, Code: "unavailable", RetryAfter: 0, message: "request failed", cause: err}
	}
	defer o11y.NoLogDefer(func() error { return resp.Body.Close() })
	raw, err := io.ReadAll(io.LimitReader(resp.Body, responseLimit))
	if err != nil {
		return &Error{Kind: KindTransient, Code: "unavailable", RetryAfter: 0, message: "read response", cause: err}
	}
	retryAfter := oautherr.ParseRetryAfter(resp.Header.Get("Retry-After"), time.Now())
	switch {
	case resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden:
		return &Error{Kind: KindConfiguration, Code: "unauthorized", RetryAfter: 0, message: "credentials were rejected", cause: nil}
	case resp.StatusCode == http.StatusTooManyRequests:
		return &Error{Kind: KindTransient, Code: "rate_limited", RetryAfter: retryAfter, message: "rate limited", cause: nil}
	case resp.StatusCode >= 500:
		return &Error{Kind: KindTransient, Code: "unavailable", RetryAfter: retryAfter, message: "status " + strconv.Itoa(resp.StatusCode), cause: nil}
	}
	var envelope struct {
		Data   json.RawMessage `json:"data"`
		Errors []graphQLError  `json:"errors"`
	}
	if err := json.Unmarshal(raw, &envelope); err != nil {
		return &Error{Kind: KindTransient, Code: "invalid_response", RetryAfter: 0, message: "decode response", cause: err}
	}
	if len(envelope.Errors) > 0 {
		return classifyGraphQLError(envelope.Errors[0], retryAfter)
	}
	if resp.StatusCode != http.StatusOK {
		return &Error{Kind: KindPermanent, Code: "rejected", RetryAfter: 0, message: "status " + strconv.Itoa(resp.StatusCode), cause: nil}
	}
	if err := json.Unmarshal(envelope.Data, out); err != nil {
		return &Error{Kind: KindTransient, Code: "invalid_response", RetryAfter: 0, message: "decode response data", cause: err}
	}
	return nil
}

func classifyGraphQLError(e graphQLError, retryAfter time.Duration) error {
	code := strings.ToUpper(e.Extensions.Code)
	kind := strings.ToLower(strings.TrimSpace(e.Extensions.Type))
	msg := fmt.Sprintf("graphql error (%s)", strings.ToLower(code))
	switch {
	case code == "RATELIMITED" || kind == "ratelimited":
		return &Error{Kind: KindTransient, Code: "rate_limited", RetryAfter: retryAfter, message: msg, cause: nil}
	case code == "AUTHENTICATION_ERROR" || code == "FORBIDDEN" || code == "CONFIGURATION_ERROR" || kind == "authentication error" || kind == "forbidden" || kind == "configuration error":
		return &Error{Kind: KindConfiguration, Code: "unauthorized", RetryAfter: 0, message: msg, cause: nil}
	case code == "INVALID_INPUT" || kind == "invalid input":
		return &Error{Kind: KindPermanent, Code: "rejected", RetryAfter: 0, message: msg, cause: nil}
	case code == "INTERNAL_SERVER_ERROR" || kind == "internal error" || kind == "network error" || kind == "lock timeout":
		return &Error{Kind: KindTransient, Code: "unavailable", RetryAfter: retryAfter, message: msg, cause: nil}
	default:
		// Unknown GraphQL error types may be temporary, so leave them retryable.
		return &Error{Kind: KindTransient, Code: "unavailable", RetryAfter: retryAfter, message: msg, cause: nil}
	}
}

func validHeaderValue(value string) bool {
	for i := 0; i < len(value); i++ {
		if (value[i] < 0x20 && value[i] != '\t') || value[i] == 0x7f {
			return false
		}
	}
	return true
}

// Classify returns err's kind and requested delay. Unclassified errors are
// treated as transient.
func Classify(err error) (Kind, time.Duration) {
	if e, ok := errors.AsType[*Error](err); ok {
		return e.Kind, e.RetryAfter
	}
	return KindTransient, 0
}

// Code returns err's stored reason.
func Code(err error) string {
	if e, ok := errors.AsType[*Error](err); ok {
		return e.Code
	}
	return "unavailable"
}
