package anthropic

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/speakeasy-api/gram/server/internal/guardian"
	"github.com/speakeasy-api/gram/server/internal/urls"
)

const (
	defaultBaseURL = "https://api.anthropic.com"
	// apiVersion pins the Anthropic API version header sent on every request,
	// as required by the Admin API (compliance and analytics endpoints alike).
	apiVersion = "2023-06-01"
)

type Client struct {
	httpClient *guardian.HTTPClient
	baseURL    string
	apiKey     string
}

type Option func(*Client)

func WithHTTPClient(httpClient *guardian.HTTPClient) Option {
	return func(c *Client) {
		if httpClient != nil {
			c.httpClient = httpClient
		}
	}
}

func WithBaseURL(baseURL string) Option {
	return func(c *Client) {
		if baseURL != "" {
			c.baseURL = baseURL
		}
	}
}

func WithAPIKey(apiKey string) Option {
	return func(c *Client) {
		c.apiKey = apiKey
	}
}

func New(guardianPolicy *guardian.Policy, opts ...Option) *Client {
	if guardianPolicy == nil {
		panic("anthropic client requires guardian policy")
	}
	c := &Client{
		httpClient: guardianPolicy.PooledClient(guardian.WithDefaultRetryConfig()),
		baseURL:    defaultBaseURL,
		apiKey:     "",
	}
	for _, opt := range opts {
		opt(c)
	}
	return c
}

// ListActivitiesParams filters and paginates the activities feed. The feed
// is always sorted newest first: AfterID pages toward OLDER activities while
// BeforeID pages toward NEWER activities. At most one of AfterID and BeforeID
// may be set. CreatedAtGTE and CreatedAtLT bound a time window (inclusive
// lower bound, exclusive upper bound) for window polling.
type ListActivitiesParams struct {
	ActivityTypes   []string
	OrganizationIDs []string
	CreatedAtGTE    time.Time
	CreatedAtLT     time.Time
	AfterID         string
	BeforeID        string
	Limit           int
}

type ActivitiesPage struct {
	Data    []Activity `json:"data"`
	HasMore bool       `json:"has_more"`
	FirstID string     `json:"first_id"`
	LastID  string     `json:"last_id"`
}

type Activity struct {
	ID               string `json:"id"`
	Type             string `json:"type"`
	CreatedAt        string `json:"created_at"`
	OrganizationID   string `json:"organization_id"`
	OrganizationUUID string `json:"organization_uuid"`
	Actor            Actor  `json:"actor"`
	ClaudeChatID     string `json:"claude_chat_id"`
	ClaudeProjectID  string `json:"claude_project_id"`
}

func (a Activity) CreatedAtTime() (time.Time, error) {
	if a.CreatedAt == "" {
		return time.Time{}, nil
	}
	t, err := time.Parse(time.RFC3339, a.CreatedAt)
	if err != nil {
		return time.Time{}, fmt.Errorf("parse activity created_at: %w", err)
	}
	return t.UTC(), nil
}

type Actor struct {
	Type         string `json:"type"`
	EmailAddress string `json:"email_address"`
	UserID       string `json:"user_id"`
	IPAddress    string `json:"ip_address"`
	UserAgent    string `json:"user_agent"`
}

func (c *Client) ListActivities(ctx context.Context, params ListActivitiesParams) (*ActivitiesPage, error) {
	endpoint, err := c.endpoint("v1", "compliance", "activities")
	if err != nil {
		return nil, err
	}
	q := endpoint.Query()
	for _, activityType := range params.ActivityTypes {
		q.Add("activity_types[]", activityType)
	}
	for _, organizationID := range params.OrganizationIDs {
		q.Add("organization_ids[]", organizationID)
	}
	if !params.CreatedAtGTE.IsZero() {
		q.Set("created_at.gte", params.CreatedAtGTE.UTC().Format(time.RFC3339))
	}
	if !params.CreatedAtLT.IsZero() {
		q.Set("created_at.lt", params.CreatedAtLT.UTC().Format(time.RFC3339))
	}
	if params.AfterID != "" {
		q.Set("after_id", params.AfterID)
	}
	if params.BeforeID != "" {
		q.Set("before_id", params.BeforeID)
	}
	if params.Limit > 0 {
		q.Set("limit", strconv.Itoa(params.Limit))
	}
	endpoint.RawQuery = q.Encode()

	var page ActivitiesPage
	if err := c.doJSON(ctx, http.MethodGet, endpoint, &page); err != nil {
		return nil, err
	}
	return &page, nil
}

// ChatOrderByUpdatedAt sorts the chat list by last update time. A chat's
// updated_at moves when it receives a new message, is moved into or out of a
// project, or is deleted in claude.ai, so a forward walk under this ordering
// returns new chats and changed chats in one stream; renames are not
// guaranteed to surface. It is only supported for org-wide queries, and
// updated_at.* bounds require it.
const ChatOrderByUpdatedAt = "updated_at"

// ListChatsParams filters and paginates the org-wide chat list. The list is
// sorted ascending by OrderBy with ties broken by id, so AfterID pages toward
// newer entries. Time bounds must match the sort key: UpdatedAtGTE requires
// ChatOrderByUpdatedAt. Cursors are bound to the sort key too, so an AfterID
// issued under one OrderBy is rejected under another.
type ListChatsParams struct {
	OrganizationIDs []string
	OrderBy         string
	UpdatedAtGTE    time.Time
	AfterID         string
	Limit           int
}

// ChatsPage is one page of the chat list.
type ChatsPage struct {
	// Data holds the page's chats in OrderBy order.
	Data []ChatSummary `json:"data"`

	// HasMore reports whether chats exist beyond this page.
	HasMore bool `json:"has_more"`

	// FirstID is the opaque cursor of the page's first chat.
	FirstID string `json:"first_id"`

	// LastID is the opaque cursor of the page's last chat; pass it back as
	// AfterID to continue the walk.
	LastID string `json:"last_id"`
}

// ChatSummary is the chat metadata the list endpoint returns. Message
// content comes from GetChatMessages.
type ChatSummary struct {
	// ID is the chat's tagged id, e.g. claude_chat_abc123.
	ID string `json:"id"`

	// Name is the chat title.
	Name string `json:"name"`

	// CreatedAt is the chat's creation time in RFC 3339.
	CreatedAt string `json:"created_at"`

	// UpdatedAt is the chat's last update time in RFC 3339.
	UpdatedAt string `json:"updated_at"`

	// DeletedAt is set when the user deleted the chat in claude.ai. The chat
	// is still listed, but its message content is gone.
	DeletedAt *string `json:"deleted_at"`

	// Href is the chat's claude.ai URL.
	Href string `json:"href"`

	// Model is the model selected for the chat; nil for chats that never had
	// one recorded.
	Model *string `json:"model"`

	// OrganizationUUID is the organization the chat belongs to.
	OrganizationUUID string `json:"organization_uuid"`

	// ProjectID is the Claude project the chat belongs to, if any.
	ProjectID string `json:"project_id"`

	// User is the chat's creator. It is empty when the key is restricted to
	// one organization and the creator is no longer a member of it.
	User ChatUser `json:"user"`
}

func (c *Client) ListChats(ctx context.Context, params ListChatsParams) (*ChatsPage, error) {
	endpoint, err := c.endpoint("v1", "compliance", "apps", "chats")
	if err != nil {
		return nil, err
	}
	q := endpoint.Query()
	for _, organizationID := range params.OrganizationIDs {
		q.Add("organization_ids[]", organizationID)
	}
	if params.OrderBy != "" {
		q.Set("order_by", params.OrderBy)
	}
	if !params.UpdatedAtGTE.IsZero() {
		q.Set("updated_at.gte", params.UpdatedAtGTE.UTC().Format(time.RFC3339))
	}
	if params.AfterID != "" {
		q.Set("after_id", params.AfterID)
	}
	if params.Limit > 0 {
		q.Set("limit", strconv.Itoa(params.Limit))
	}
	endpoint.RawQuery = q.Encode()

	var page ChatsPage
	if err := c.doJSON(ctx, http.MethodGet, endpoint, &page); err != nil {
		return nil, err
	}
	return &page, nil
}

type GetChatMessagesParams struct {
	ClaudeChatID string
	AfterID      string
	Limit        int
}

type ChatMessagesPage struct {
	ID               string        `json:"id"`
	Name             string        `json:"name"`
	CreatedAt        string        `json:"created_at"`
	UpdatedAt        string        `json:"updated_at"`
	DeletedAt        *string       `json:"deleted_at"`
	Href             string        `json:"href"`
	Model            *string       `json:"model"`
	OrganizationID   string        `json:"organization_id"`
	OrganizationUUID string        `json:"organization_uuid"`
	ProjectID        string        `json:"project_id"`
	User             ChatUser      `json:"user"`
	Messages         []ChatMessage `json:"chat_messages"`
	HasMore          bool          `json:"has_more"`
	FirstID          string        `json:"first_id"`
	LastID           string        `json:"last_id"`
}

type ChatUser struct {
	ID           string `json:"id"`
	EmailAddress string `json:"email_address"`
}

type ChatMessage struct {
	ID             string          `json:"id"`
	Role           string          `json:"role"`
	CreatedAt      string          `json:"created_at"`
	Content        json.RawMessage `json:"content"`
	Files          []FileRef       `json:"files"`
	GeneratedFiles []FileRef       `json:"generated_files"`
	Artifacts      []ArtifactRef   `json:"artifacts"`
}

func (m ChatMessage) CreatedAtTime() (time.Time, error) {
	if m.CreatedAt == "" {
		return time.Time{}, nil
	}
	t, err := time.Parse(time.RFC3339, m.CreatedAt)
	if err != nil {
		return time.Time{}, fmt.Errorf("parse message created_at: %w", err)
	}
	return t.UTC(), nil
}

type FileRef struct {
	ID       string `json:"id"`
	Filename string `json:"filename"`
	MIMEType string `json:"mime_type"`
}

type ArtifactRef struct {
	ID           string `json:"id"`
	VersionID    string `json:"version_id"`
	Title        string `json:"title"`
	ArtifactType string `json:"artifact_type"`
}

func (c *Client) GetChatMessages(ctx context.Context, params GetChatMessagesParams) (*ChatMessagesPage, error) {
	if params.ClaudeChatID == "" {
		return nil, fmt.Errorf("claude chat id is required")
	}
	endpoint, err := c.endpoint("v1", "compliance", "apps", "chats", params.ClaudeChatID, "messages")
	if err != nil {
		return nil, err
	}
	q := endpoint.Query()
	q.Set("order", "asc")
	q.Set("tool_result_max_chars", "-1")
	q.Set("tool_use_input_max_chars", "-1")
	if params.AfterID != "" {
		q.Set("after_id", params.AfterID)
	}
	if params.Limit > 0 {
		q.Set("limit", strconv.Itoa(params.Limit))
	}
	endpoint.RawQuery = q.Encode()

	var page ChatMessagesPage
	if err := c.doJSON(ctx, http.MethodGet, endpoint, &page); err != nil {
		return nil, err
	}
	return &page, nil
}

type DownloadedContent struct {
	Body          io.ReadCloser
	ContentType   string
	ContentLength int64
	Filename      string
	ContentMD5    string
}

func (c *Client) DownloadChatFile(ctx context.Context, id string) (*DownloadedContent, error) {
	return c.download(ctx, "v1", "compliance", "apps", "chats", "files", id, "content")
}

func (c *Client) DownloadGeneratedFile(ctx context.Context, id string) (*DownloadedContent, error) {
	return c.download(ctx, "v1", "compliance", "apps", "chats", "generated-files", id, "content")
}

func (c *Client) DownloadArtifact(ctx context.Context, versionID string) (*DownloadedContent, error) {
	return c.download(ctx, "v1", "compliance", "apps", "artifacts", versionID, "content")
}

func (c *Client) download(ctx context.Context, segments ...string) (*DownloadedContent, error) {
	endpoint, err := c.endpoint(segments...)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint.String(), nil)
	if err != nil {
		return nil, fmt.Errorf("create anthropic compliance download request: %w", err)
	}
	c.setHeaders(req)

	res, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("anthropic compliance download request failed: %w", err)
	}
	if res.StatusCode < http.StatusOK || res.StatusCode >= http.StatusMultipleChoices {
		defer func() { _ = res.Body.Close() }()
		return nil, newHTTPError(res)
	}
	return &DownloadedContent{
		Body:          res.Body,
		ContentType:   res.Header.Get("Content-Type"),
		ContentLength: res.ContentLength,
		Filename:      filenameFromContentDisposition(res.Header.Get("Content-Disposition")),
		ContentMD5:    res.Header.Get("Content-MD5"),
	}, nil
}

func (c *Client) doJSON(ctx context.Context, method string, endpoint *url.URL, out any) error {
	req, err := http.NewRequestWithContext(ctx, method, endpoint.String(), nil)
	if err != nil {
		return fmt.Errorf("create anthropic compliance request: %w", err)
	}
	c.setHeaders(req)

	res, err := c.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("anthropic compliance request failed: %w", err)
	}
	defer func() {
		_ = res.Body.Close()
	}()
	if res.StatusCode < http.StatusOK || res.StatusCode >= http.StatusMultipleChoices {
		return newHTTPError(res)
	}
	if err := json.NewDecoder(res.Body).Decode(out); err != nil {
		return fmt.Errorf("decode anthropic compliance response: %w", err)
	}
	return nil
}

func (c *Client) endpoint(segments ...string) (*url.URL, error) {
	endpoint, err := urls.JoinPath(c.baseURL, segments...)
	if err != nil {
		return nil, fmt.Errorf("build anthropic endpoint url: %w", err)
	}
	return endpoint, nil
}

func (c *Client) setHeaders(req *http.Request) {
	req.Header.Set("Accept", "application/json")
	req.Header.Set("x-api-key", c.apiKey)
	req.Header.Set("anthropic-version", apiVersion)
}

func filenameFromContentDisposition(value string) string {
	_, params, err := mime.ParseMediaType(value)
	if err != nil {
		return ""
	}
	return params["filename"]
}

type HTTPError struct {
	StatusCode int
	Status     string
	// Body is the leading, printable part of the response body: Anthropic
	// explains a rejected request there, and the status alone does not say why.
	Body string
}

func (e *HTTPError) Error() string {
	if e.Body == "" {
		return fmt.Sprintf("anthropic compliance API returned %s", e.Status)
	}
	return fmt.Sprintf("anthropic compliance API returned %s: %s", e.Status, e.Body)
}

// maxHTTPErrorBody bounds how much of an error response is kept for the
// error message.
const maxHTTPErrorBody = 512

func newHTTPError(res *http.Response) *HTTPError {
	body, _ := io.ReadAll(io.LimitReader(res.Body, maxHTTPErrorBody))
	return &HTTPError{StatusCode: res.StatusCode, Status: res.Status, Body: strings.TrimSpace(guardian.PrintableBodySnippet(body))}
}
