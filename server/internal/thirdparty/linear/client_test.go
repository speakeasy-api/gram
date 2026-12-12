package linear

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/guardian"
	"github.com/speakeasy-api/gram/server/internal/testenv"
)

type fakeLinear struct {
	mu       sync.Mutex
	issues   map[string]issueNode
	requests []map[string]any
	status   int
	errors   string
}

func (f *fakeLinear) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r.Header.Get("Authorization") != "test-key" {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	var req struct {
		Query     string         `json:"query"`
		Variables map[string]any `json:"variables"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	f.requests = append(f.requests, req.Variables)
	if f.status != 0 {
		w.WriteHeader(f.status)
		_, _ = w.Write([]byte(f.errors))
		return
	}
	w.Header().Set("Content-Type", "application/json")
	if strings.Contains(req.Query, "issueCreate") {
		input, _ := req.Variables["input"].(map[string]any)
		id, _ := input["id"].(string)
		node := issueNode{Identifier: "GRW-1", URL: "https://linear.app/x/issue/GRW-1"}
		f.issues[id] = node
		_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"issueCreate": map[string]any{"success": true, "issue": node}}})
		return
	}
	id, _ := req.Variables["id"].(string)
	nodes := []issueNode{}
	if node, ok := f.issues[id]; ok {
		nodes = append(nodes, node)
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"issues": map[string]any{"nodes": nodes}}})
}

func newTestClient(t *testing.T, config Config) (*Client, *fakeLinear) {
	t.Helper()
	fake := &fakeLinear{mu: sync.Mutex{}, issues: map[string]issueNode{}, requests: nil, status: 0, errors: ""}
	server := httptest.NewServer(fake)
	t.Cleanup(server.Close)
	policy, err := guardian.NewUnsafePolicy(testenv.NewTracerProvider(t), nil)
	require.NoError(t, err)
	c := New(policy, config)
	c.baseURL = server.URL
	return c, fake
}

func TestEnsureIssueFilesOnce(t *testing.T) {
	t.Parallel()
	c, fake := newTestClient(t, Config{APIKey: "test-key", TeamID: "team", ProjectID: "project", DelegateID: "factory"})
	issue := Issue{ID: uuid.New(), Title: "Add Example to the MCP catalogue", Description: "body"}

	filed, err := c.EnsureIssue(t.Context(), issue)
	require.NoError(t, err)
	require.Equal(t, "GRW-1", filed.Identifier)
	require.Len(t, fake.requests, 2, "a lookup, then a create")
	input, _ := fake.requests[1]["input"].(map[string]any)
	require.Equal(t, issue.ID.String(), input["id"])
	require.Equal(t, "team", input["teamId"])
	require.Equal(t, "project", input["projectId"])
	require.Equal(t, "factory", input["delegateId"])

	// A retry after an unrecorded success finds the issue and files nothing.
	again, err := c.EnsureIssue(t.Context(), issue)
	require.NoError(t, err)
	require.Equal(t, filed, again)
	require.Len(t, fake.requests, 3)
}

func TestNewTrimsConfig(t *testing.T) {
	t.Parallel()
	c, fake := newTestClient(t, Config{APIKey: " test-key \n", TeamID: " team ", ProjectID: " project ", DelegateID: " factory "})
	_, err := c.EnsureIssue(t.Context(), Issue{ID: uuid.New(), Title: "t", Description: ""})
	require.NoError(t, err)
	input, _ := fake.requests[1]["input"].(map[string]any)
	require.Equal(t, "team", input["teamId"])
	require.Equal(t, "project", input["projectId"])
	require.Equal(t, "factory", input["delegateId"])
}

func TestEnsureIssueOmitsOptionalFields(t *testing.T) {
	t.Parallel()
	c, fake := newTestClient(t, Config{APIKey: "test-key", TeamID: "team", ProjectID: "", DelegateID: ""})
	_, err := c.EnsureIssue(t.Context(), Issue{ID: uuid.New(), Title: "t", Description: ""})
	require.NoError(t, err)
	input, _ := fake.requests[1]["input"].(map[string]any)
	require.NotContains(t, input, "projectId")
	require.NotContains(t, input, "delegateId")
}

func TestEnsureIssueClassifiesFailures(t *testing.T) {
	t.Parallel()
	issue := Issue{ID: uuid.New(), Title: "t", Description: ""}

	var unconfigured *Client
	_, err := unconfigured.EnsureIssue(t.Context(), issue)
	require.ErrorIs(t, err, ErrNotConfigured)
	c, _ := newTestClient(t, Config{APIKey: "", TeamID: "team", ProjectID: "", DelegateID: ""})
	require.False(t, c.Configured())
	_, err = c.EnsureIssue(t.Context(), issue)
	require.ErrorIs(t, err, ErrNotConfigured)

	c, _ = newTestClient(t, Config{APIKey: "wrong", TeamID: "team", ProjectID: "", DelegateID: ""})
	_, err = c.EnsureIssue(t.Context(), issue)
	kind, _ := Classify(err)
	require.Equal(t, KindConfiguration, kind)

	for name, tc := range map[string]struct {
		status int
		body   string
		kind   Kind
		code   string
	}{
		"server error":         {status: http.StatusBadGateway, body: "", kind: KindTransient, code: "unavailable"},
		"rate limited":         {status: http.StatusBadRequest, body: `{"errors":[{"message":"slow down","extensions":{"code":"RATELIMITED"}}]}`, kind: KindTransient, code: "rate_limited"},
		"rate limited type":    {status: http.StatusBadRequest, body: `{"errors":[{"message":"slow down","extensions":{"type":"ratelimited"}}]}`, kind: KindTransient, code: "rate_limited"},
		"invalid input":        {status: http.StatusBadRequest, body: `{"errors":[{"message":"bad","extensions":{"code":"INVALID_INPUT","type":"invalid input"}}]}`, kind: KindPermanent, code: "rejected"},
		"auth via graphql":     {status: http.StatusBadRequest, body: `{"errors":[{"message":"no","extensions":{"code":"AUTHENTICATION_ERROR"}}]}`, kind: KindConfiguration, code: "unauthorized"},
		"configuration type":   {status: http.StatusBadRequest, body: `{"errors":[{"message":"invalid config","extensions":{"type":"configuration error"}}]}`, kind: KindConfiguration, code: "unauthorized"},
		"lock timeout":         {status: http.StatusBadRequest, body: `{"errors":[{"message":"busy","extensions":{"type":"lock timeout"}}]}`, kind: KindTransient, code: "unavailable"},
		"unknown graphql type": {status: http.StatusBadRequest, body: `{"errors":[{"message":"unknown","extensions":{"type":"something new"}}]}`, kind: KindTransient, code: "unavailable"},
	} {
		c, fake := newTestClient(t, Config{APIKey: "test-key", TeamID: "team", ProjectID: "", DelegateID: ""})
		fake.status, fake.errors = tc.status, tc.body
		_, err := c.EnsureIssue(t.Context(), issue)
		kind, _ := Classify(err)
		require.Equal(t, tc.kind, kind, name)
		require.Equal(t, tc.code, Code(err), name)
		require.NotContains(t, err.Error(), "test-key", name)
	}

	c, _ = newTestClient(t, Config{APIKey: "test-key", TeamID: "team", ProjectID: "", DelegateID: ""})
	_, err = c.EnsureIssue(t.Context(), Issue{ID: uuid.Nil, Title: "t", Description: ""})
	kind, _ = Classify(err)
	require.Equal(t, KindPermanent, kind)

	c, _ = newTestClient(t, Config{APIKey: "test-key\nsecret", TeamID: "team"})
	_, err = c.EnsureIssue(t.Context(), issue)
	kind, _ = Classify(err)
	require.Equal(t, KindConfiguration, kind)
	require.Equal(t, "invalid_configuration", Code(err))
	require.NotContains(t, err.Error(), "test-key")

	c, _ = newTestClient(t, Config{APIKey: "test-key", TeamID: "team"})
	_, err = c.EnsureIssue(t.Context(), Issue{ID: uuid.New(), Title: strings.Repeat("界", maxTitleLength+1)})
	kind, _ = Classify(err)
	require.Equal(t, KindPermanent, kind)
}
