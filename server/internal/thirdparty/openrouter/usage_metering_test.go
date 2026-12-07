package openrouter

import (
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	or "github.com/OpenRouterTeam/go-sdk/models/components"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/billing"
	"github.com/speakeasy-api/gram/server/internal/guardian"
	"github.com/speakeasy-api/gram/server/internal/partition"
	"github.com/speakeasy-api/gram/server/internal/testenv"
)

func newMeteringClient(t *testing.T, server *httptest.Server, provisioner *mockProvisioner) *ChatClient {
	t.Helper()

	tracerProvider := testenv.NewTracerProvider(t)
	guardianPolicy, err := guardian.NewUnsafePolicy(tracerProvider, []string{})
	require.NoError(t, err)

	client := NewUnifiedClient(
		testenv.NewLogger(t),
		guardianPolicy,
		EndpointsFor(partition.US),
		provisioner,
		&mockMessageCaptureStrategy{},
		nil,
		&mockChatTitleGenerator{},
		&mockTelemetryLogger{},
	)
	client.httpClient = &http.Client{Transport: &testTransport{server: server}}
	client.inferenceURL = server.URL + "/api"
	return client
}

// awaitRecord waits for one background ledger write.
func awaitRecord(t *testing.T, provisioner *mockProvisioner) {
	t.Helper()

	select {
	case <-provisioner.recorded:
	case <-time.After(5 * time.Second):
		t.Fatal("usage was not metered")
	}
}

func completionServer(t *testing.T) *httptest.Server {
	t.Helper()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"id": "gen-completion-1",
			"model": "openai/gpt-5.4",
			"choices": [{"message": {"role": "assistant", "content": "Hello"}, "finish_reason": "stop"}],
			"usage": {"prompt_tokens": 10, "completion_tokens": 5, "total_tokens": 15, "cost": 0.0021}
		}`))
	}))
	t.Cleanup(server.Close)
	return server
}

func meteredCompletionRequest(keyType KeyType) CompletionRequest {
	return CompletionRequest{
		OrgID:       "test-org",
		ProjectID:   uuid.New().String(),
		Messages:    []or.ChatMessages{CreateMessageUser("Hello")},
		ChatID:      uuid.Nil,
		UsageSource: billing.ModelUsageSourcePlayground,
		KeyType:     keyType,
	}
}

func TestChatClient_GetCompletion_MetersPlatformKeyUsage(t *testing.T) {
	t.Parallel()

	provisioner := &mockProvisioner{apiKey: "platform-key", recorded: make(chan struct{}, 1)}
	client := newMeteringClient(t, completionServer(t), provisioner)

	_, err := client.GetCompletion(t.Context(), meteredCompletionRequest(KeyTypeInternal))
	require.NoError(t, err)

	select {
	case <-provisioner.recorded:
	case <-time.After(5 * time.Second):
		t.Fatal("completion was not metered")
	}
	records := provisioner.getUsageRecords()
	require.Len(t, records, 1)
	require.Equal(t, "gen-completion-1", records[0].GenerationID)
	require.Equal(t, "test-org", records[0].OrgID)
	require.Equal(t, KeyTypeInternal, records[0].KeyType)
	require.Equal(t, UsageAPICompletion, records[0].API)
	require.Equal(t, string(billing.ModelUsageSourcePlayground), records[0].UsageSource)
	require.InDelta(t, 0.0021, records[0].CostUSD, 1e-12)
	require.False(t, records[0].CompletedAt.IsZero())
}

func TestChatClient_GetCompletion_DefaultKeyTypeIsMeteredAsChat(t *testing.T) {
	t.Parallel()

	provisioner := &mockProvisioner{apiKey: "platform-key", recorded: make(chan struct{}, 1)}
	client := newMeteringClient(t, completionServer(t), provisioner)

	_, err := client.GetCompletion(t.Context(), meteredCompletionRequest(""))
	require.NoError(t, err)

	select {
	case <-provisioner.recorded:
	case <-time.After(5 * time.Second):
		t.Fatal("completion was not metered")
	}
	require.Equal(t, KeyTypeChat, provisioner.getUsageRecords()[0].KeyType)
}

func embeddingServer(t *testing.T, body string) *httptest.Server {
	t.Helper()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(server.Close)
	return server
}

func TestChatClient_CreateEmbeddings_MetersPlatformKeyUsage(t *testing.T) {
	t.Parallel()

	server := embeddingServer(t, `{"id":"gen-embedding-1","object":"list","model":"openai/text-embedding-3-small","data":[{"object":"embedding","index":0,"embedding":[0.1,0.2]}],"usage":{"prompt_tokens":3,"total_tokens":3,"cost":0.0000006}}`)
	provisioner := &mockProvisioner{apiKey: "platform-key", recorded: make(chan struct{}, 1)}
	client := newMeteringClient(t, server, provisioner)

	_, err := client.CreateEmbeddings(t.Context(), "test-org", "openai/text-embedding-3-small", []string{"hello"}, WithEmbeddingKeyType(KeyTypeInternal))
	require.NoError(t, err)
	awaitRecord(t, provisioner)

	records := provisioner.getUsageRecords()
	require.Len(t, records, 1)
	require.Equal(t, "gen-embedding-1", records[0].GenerationID)
	require.Equal(t, KeyTypeInternal, records[0].KeyType)
	require.Equal(t, UsageAPIEmbedding, records[0].API)
	require.InDelta(t, 0.0000006, records[0].CostUSD, 1e-15)
}

func TestChatClient_CreateEmbeddings_WithoutCostIsNotMetered(t *testing.T) {
	t.Parallel()

	server := embeddingServer(t, `{"id":"gen-embedding-2","object":"list","model":"openai/text-embedding-3-small","data":[{"object":"embedding","index":0,"embedding":[0.1,0.2]}],"usage":{"prompt_tokens":3,"total_tokens":3}}`)
	provisioner := &mockProvisioner{apiKey: "platform-key", recorded: nil}
	client := newMeteringClient(t, server, provisioner)

	_, err := client.CreateEmbeddings(t.Context(), "test-org", "openai/text-embedding-3-small", []string{"hello"})
	require.NoError(t, err)
	require.Never(t, func() bool { return len(provisioner.getUsageRecords()) > 0 }, 200*time.Millisecond, 10*time.Millisecond)
}

func TestChatClient_CreateEmbeddings_MetersIncompleteBatches(t *testing.T) {
	t.Parallel()

	// Two inputs, one vector: the batch fails validation but was billed.
	server := embeddingServer(t, `{"id":"gen-embedding-4","object":"list","model":"openai/text-embedding-3-small","data":[{"object":"embedding","index":0,"embedding":[0.1,0.2]}],"usage":{"prompt_tokens":6,"total_tokens":6,"cost":0.0000012}}`)
	provisioner := &mockProvisioner{apiKey: "platform-key", recorded: make(chan struct{}, 1)}
	client := newMeteringClient(t, server, provisioner)

	_, err := client.CreateEmbeddings(t.Context(), "test-org", "openai/text-embedding-3-small", []string{"hello", "world"})
	require.Error(t, err)
	awaitRecord(t, provisioner)
	require.Equal(t, "gen-embedding-4", provisioner.getUsageRecords()[0].GenerationID)
}

func TestChatClient_GetCompletion_MetersDiscardedAttempts(t *testing.T) {
	t.Parallel()

	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if calls.Add(1) == 1 {
			_, _ = w.Write([]byte(`{"id":"gen-empty","model":"openai/gpt-5.4","choices":[],"usage":{"prompt_tokens":10,"completion_tokens":0,"total_tokens":10,"cost":0.0004}}`))
			return
		}
		_, _ = w.Write([]byte(`{"id":"gen-ok","model":"openai/gpt-5.4","choices":[{"message":{"role":"assistant","content":"Hello"},"finish_reason":"stop"}],"usage":{"prompt_tokens":10,"completion_tokens":5,"total_tokens":15,"cost":0.0021}}`))
	}))
	t.Cleanup(server.Close)
	provisioner := &mockProvisioner{apiKey: "platform-key", recorded: make(chan struct{}, 2)}
	client := newMeteringClient(t, server, provisioner)

	_, err := client.GetCompletion(t.Context(), meteredCompletionRequest(KeyTypeChat))
	require.NoError(t, err)
	awaitRecord(t, provisioner)
	awaitRecord(t, provisioner)

	ids := []string{}
	for _, record := range provisioner.getUsageRecords() {
		ids = append(ids, record.GenerationID)
	}
	require.ElementsMatch(t, []string{"gen-empty", "gen-ok"}, ids)
}

func TestChatClient_GetCompletion_LooksUpCostOfDiscardedAttempts(t *testing.T) {
	t.Parallel()

	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if calls.Add(1) == 1 {
			_, _ = w.Write([]byte(`{"id":"gen-empty","model":"openai/gpt-5.4","choices":[]}`))
			return
		}
		_, _ = w.Write([]byte(`{"id":"gen-ok","model":"openai/gpt-5.4","choices":[{"message":{"role":"assistant","content":"Hello"},"finish_reason":"stop"}],"usage":{"prompt_tokens":10,"completion_tokens":5,"total_tokens":15,"cost":0.0021}}`))
	}))
	t.Cleanup(server.Close)
	lookedUp := 0.0007
	provisioner := &mockProvisioner{apiKey: "platform-key", recorded: make(chan struct{}, 2), modelUsage: &ModelUsage{TotalCost: &lookedUp, CacheDiscount: 0, UpstreamInferenceCost: 0, Model: "openai/gpt-5.4", TokensPrompt: 0, TokensCompletion: 0, NativeTokensCached: 0, NativeTokensReasoning: 0}}
	client := newMeteringClient(t, server, provisioner)

	_, err := client.GetCompletion(t.Context(), meteredCompletionRequest(KeyTypeChat))
	require.NoError(t, err)
	awaitRecord(t, provisioner)
	awaitRecord(t, provisioner)

	costs := map[string]float64{}
	for _, record := range provisioner.getUsageRecords() {
		costs[record.GenerationID] = record.CostUSD
	}
	require.InDelta(t, 0.0007, costs["gen-empty"], 1e-12, "the discarded attempt's cost is looked up")
	require.InDelta(t, 0.0021, costs["gen-ok"], 1e-12)
}
