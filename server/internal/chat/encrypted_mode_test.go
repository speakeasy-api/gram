package chat_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/chat"
	"github.com/speakeasy-api/gram/server/internal/authztest"
	"github.com/speakeasy-api/gram/server/internal/chat"
	"github.com/speakeasy-api/gram/server/internal/chat/transcriptstore"
	"github.com/speakeasy-api/gram/server/internal/chat/transcriptstore/transcriptstoretest"
	"github.com/speakeasy-api/gram/server/internal/thirdparty/openrouter"
)

// conversationMessage is one message of the conversation every mode writes.
type conversationMessage struct {
	role, content, toolCalls, toolCallID string
}

var encryptedModeConversation = []conversationMessage{
	{role: "user", content: "Please list the files in /tmp"},
	{role: "assistant", toolCalls: `[{"id":"call_ls","type":"function","function":{"name":"ls","arguments":"{\"path\":\"/tmp\"}"}}]`},
	{role: "tool", content: "a.txt\nb.txt", toolCallID: "call_ls"},
	{role: "assistant", content: "Here are the files: a.txt and b.txt"},
	{role: "user", content: "find the needle"},
	{role: "assistant", content: "The needle is in b.txt"},
}

var uuidPattern = regexp.MustCompile(`[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`)

// capturingCompletion records every prompt the model sees.
type capturingCompletion struct {
	mockCompletionClient
	mu      sync.Mutex
	prompts []string
}

func newCapturingCompletion() *capturingCompletion {
	c := &capturingCompletion{mockCompletionClient: mockCompletionClient{}, mu: sync.Mutex{}, prompts: nil}
	c.On("GetCompletion", mock.Anything, mock.Anything).Run(func(args mock.Arguments) {
		request, ok := args.Get(1).(openrouter.CompletionRequest)
		if !ok {
			return
		}
		encoded, err := json.Marshal(request.Messages)
		if err != nil {
			return
		}
		c.mu.Lock()
		defer c.mu.Unlock()
		c.prompts = append(c.prompts, string(encoded))
	}).Return(assistantTextResponse(`{"summary":"Listed the files.","impact":"read_only"}`), nil)
	return c
}

func (c *capturingCompletion) all() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return strings.Join(c.prompts, "\n")
}

// newModeChatService is a chat service whose project keeps no transcripts
// (plaintext) or keeps them in encrypted mode.
func newModeChatService(t *testing.T, completion openrouter.CompletionClient, encrypted bool) *chatTestInstance {
	t.Helper()
	ti := newTestChatServiceWithCompletion(t, completion)
	store := newTranscriptStore(t, ti)
	transcripts := transcriptstore.NewTranscripts(store)
	if encrypted {
		transcripts = transcriptstoretest.Encrypted(t, ti.conn, store, ti.projectID)
	}
	ti.writer.WithTranscripts(transcripts)
	return ti
}

// writeConversation stores the conversation through the chat message
// writer, as capture does.
func writeConversation(t *testing.T, ctx context.Context, ti *chatTestInstance, chatID uuid.UUID) []uuid.UUID {
	t.Helper()
	base := time.Now().Add(-time.Hour)
	writes := make([]chat.MessageWrite, len(encryptedModeConversation))
	ids := make([]uuid.UUID, len(encryptedModeConversation))
	for i, m := range encryptedModeConversation {
		ids[i] = uuid.New()
		params := minimalChatMessageParams(chatID, ti.projectID)
		params.ID = ids[i]
		params.Role = m.role
		params.Content = m.content
		params.CreatedAt = pgtype.Timestamptz{Time: base.Add(time.Duration(i) * time.Second), InfinityModifier: pgtype.Finite, Valid: true}
		if m.toolCalls != "" {
			params.ToolCalls = []byte(m.toolCalls)
		}
		if m.toolCallID != "" {
			params.ToolCallID = pgtype.Text{String: m.toolCallID, Valid: true}
		}
		writes[i] = chat.MessageWrite{}
		writes[i].Params = params
	}
	n, err := ti.writer.Write(ctx, ti.projectID, writes)
	require.NoError(t, err)
	require.Equal(t, int64(len(writes)), n)
	return ids
}

// renderMessages turns loaded messages into comparable lines, with message
// IDs replaced by their position in the conversation and JSON compared by
// value.
func renderMessages(t *testing.T, ids []uuid.UUID, messages []*gen.ChatMessage) []string {
	t.Helper()
	position := make(map[string]int, len(ids))
	for i, id := range ids {
		position[id.String()] = i
	}
	lines := make([]string, len(messages))
	for i, m := range messages {
		toolCalls := ""
		if m.ToolCalls != nil {
			toolCalls = compactJSON(t, []byte(*m.ToolCalls))
		}
		risk := m.IsRisk != nil && *m.IsRisk
		lines[i] = fmt.Sprintf("%d|%s|%s|%s|risk=%t", position[m.ID], m.Role, compactJSON(t, m.Content), toolCalls, risk)
	}
	return lines
}

func compactJSON(t *testing.T, raw []byte) string {
	t.Helper()
	if len(raw) == 0 {
		return ""
	}
	var value any
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	require.NoError(t, decoder.Decode(&value))
	out, err := json.Marshal(value)
	require.NoError(t, err)
	return string(out)
}

// chatFlows is what the chat service serves for the conversation, in a form
// that compares across modes.
type chatFlows struct {
	latestPage, olderPage []string
	search                []string
	matchSegments         int
	riskOnly              []string
	riskSegments          int
	totals                gen.ChatTotals
	numMessages           int
	summary               string
	toolCallSummary       string
	prompts               string
}

func runChatFlows(t *testing.T, encrypted bool) chatFlows {
	t.Helper()
	completion := newCapturingCompletion()
	ti := newModeChatService(t, completion, encrypted)
	ctx := grantOrgAdminWithChatRead(t, authztest.WithAdminGrants(initSessionCtx(t, ti)))
	chatID := seedChat(t, ctx, ti, "", "ext-user", "Encrypted mode")
	ids := writeConversation(t, ctx, ti, chatID)
	attachRiskTo(t, ctx, ti, chatID, ids[2])

	if encrypted {
		transcriptstoretest.RequireEmptyColumns(t, ti.conn, ti.projectID, ids...)
	}

	var flows chatFlows
	page := loadPayload(chatID.String())
	page.Limit = 3
	latest, err := ti.service.LoadChat(ctx, page)
	require.NoError(t, err)
	flows.latestPage = renderMessages(t, ids, latest.Messages)
	require.NotNil(t, latest.Totals)
	flows.totals = *latest.Totals
	older := loadPayload(chatID.String())
	older.Limit = 3
	older.BeforeSeq = &latest.Messages[0].Seq
	olderPage, err := ti.service.LoadChat(ctx, older)
	require.NoError(t, err)
	flows.olderPage = renderMessages(t, ids, olderPage.Messages)

	query := "needle"
	search := loadPayload(chatID.String())
	search.Query = &query
	found, err := ti.service.LoadChat(ctx, search)
	require.NoError(t, err)
	require.NotNil(t, found.ScanHasMore)
	require.False(t, *found.ScanHasMore, "a short conversation is scanned in one call")
	flows.search = renderMessages(t, ids, found.Messages)
	flows.matchSegments = len(found.MatchSegments)

	risky := loadPayload(chatID.String())
	risky.RiskOnly = true
	riskOnly, err := ti.service.LoadChat(ctx, risky)
	require.NoError(t, err)
	flows.riskOnly = renderMessages(t, ids, riskOnly.Messages)
	flows.riskSegments = len(riskOnly.RiskSegments)

	chats, err := ti.service.ListChats(ctx, defaultPayload())
	require.NoError(t, err)
	for _, c := range chats.Chats {
		if c.ID == chatID.String() {
			flows.numMessages = c.NumMessages
		}
	}

	summary, err := ti.service.Summarize(ctx, &gen.SummarizePayload{ID: chatID.String()})
	require.NoError(t, err)
	flows.summary = summary.Summary
	toolCallSummary, err := ti.service.SummarizeToolCall(ctx, &gen.SummarizeToolCallPayload{ID: chatID.String(), MessageID: ids[1].String(), ToolCallID: "call_ls"})
	require.NoError(t, err)
	flows.toolCallSummary = toolCallSummary.Summary
	flows.prompts = uuidPattern.ReplaceAllString(completion.all(), "<id>")
	return flows
}

// Every chat flow serves an encrypted project the same as a plaintext one:
// pagination, search, the risky-only view, entry totals, session list counts,
// the session summary and the tool-call summary, whose prompts must carry the
// conversation although its plaintext columns are empty.
func TestEncryptedMode_ChatFlowsMatchPlaintext(t *testing.T) {
	t.Parallel()
	plain := runChatFlows(t, false)
	encrypted := runChatFlows(t, true)

	require.Equal(t, plain, encrypted)
	require.Len(t, encrypted.latestPage, 3)
	require.Len(t, encrypted.olderPage, 3)
	require.Equal(t, 1, encrypted.matchSegments, "the two adjacent needle messages share one segment")
	require.Equal(t, gen.ChatTotals{Total: 6, UserMessages: 2, AssistantMessages: 2, ToolCalls: 1, ToolResults: 1, RiskOnly: 1}, encrypted.totals)
	require.Equal(t, 6, encrypted.numMessages)
	require.Contains(t, encrypted.prompts, "Please list the files in /tmp", "the session summary reads the opened transcript")
	require.Contains(t, encrypted.prompts, "ls", "the tool-call summary reads the opened tool call")
	require.Contains(t, encrypted.riskOnly, "2|tool|\"a.txt\\nb.txt\"||risk=true")
}
