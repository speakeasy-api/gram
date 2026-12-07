package openrouter

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/tiktoken-go/tokenizer"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"

	or_base "github.com/OpenRouterTeam/go-sdk"
	or "github.com/OpenRouterTeam/go-sdk/models/components"
	or_operations "github.com/OpenRouterTeam/go-sdk/models/operations"
	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/billing"
	"github.com/speakeasy-api/gram/server/internal/guardian"
	"github.com/speakeasy-api/gram/server/internal/o11y"
	"github.com/speakeasy-api/gram/server/internal/telemetry"
)

// ChatTitleGenerator schedules async chat title generation.
type ChatTitleGenerator interface {
	ScheduleChatTitleGeneration(ctx context.Context, chatID, orgID, projectID string) error
}

// TelemetryLogger emits telemetry events for observability.
type TelemetryLogger interface {
	Log(ctx context.Context, params telemetry.LogParams)
}

const (
	DefaultChatModel = "anthropic/claude-opus-5"

	openAITextEmbedding3Small     = "openai/text-embedding-3-small"
	maxOpenAIEmbeddingInputTokens = 8_000
	legacyMaxEmbeddingInputBytes  = 24_000
)

// ChatClient is the single HTTP client for all OpenRouter communication.
// It applies pluggable strategies for message capture and usage tracking.
type ChatClient struct {
	logger                 *slog.Logger
	httpClient             *guardian.HTTPClient
	provisioner            Provisioner
	messageCaptureStrategy MessageCaptureStrategy
	usageTrackingStrategy  UsageTrackingStrategy
	chatTitleGenerator     ChatTitleGenerator
	telemetryLogger        TelemetryLogger

	// inferenceURL is the partition's Endpoints.Inference, used for
	// completions, embeddings and model discovery.
	inferenceURL string

	// providerRouting, when set, limits which OpenRouter providers serve
	// every chat completion this client sends.
	providerRouting *ProviderRouting
}

// NewUnifiedClient creates a new UnifiedClient with the given strategies. It
// sends every request to endpoints.Inference.
func NewUnifiedClient(
	logger *slog.Logger,
	guardianPolicy *guardian.Policy,
	endpoints Endpoints,
	provisioner Provisioner,
	captureStrategy MessageCaptureStrategy,
	trackingStrategy UsageTrackingStrategy,
	chatTitleGenerator ChatTitleGenerator,
	telemetryLogger TelemetryLogger,
) *ChatClient {
	return &ChatClient{
		logger:                 logger.With(attr.SlogComponent("openrouter_completions")),
		httpClient:             guardianPolicy.PooledClient(),
		provisioner:            provisioner,
		messageCaptureStrategy: captureStrategy,
		usageTrackingStrategy:  trackingStrategy,
		chatTitleGenerator:     chatTitleGenerator,
		telemetryLogger:        telemetryLogger,
		inferenceURL:           endpoints.Inference,
		providerRouting:        nil,
	}
}

// WithProviderRouting makes every chat completion this client sends use only
// the given OpenRouter providers; embeddings are not affected. Evals use it so
// results do not shift with whichever provider OpenRouter picks. The client
// keeps its own copy, so later changes to routing do not reach it.
func (c *ChatClient) WithProviderRouting(routing *ProviderRouting) *ChatClient {
	if routing == nil {
		c.providerRouting = nil
		return c
	}
	c.providerRouting = &ProviderRouting{Order: slices.Clone(routing.Order), AllowFallbacks: routing.AllowFallbacks}
	return c
}

type initializeRequestResult struct {
	apiKey         string
	requestBody    OpenAIChatRequest
	captureSession CaptureSession
}

// initializeRequest creates the OpenAI-compatible request body with defaults applied.
func (c *ChatClient) initializeRequest(ctx context.Context, req CompletionRequest) (*initializeRequestResult, error) {
	// risk-analysis inference is always platform-initiated (the completions
	// proxy clamps client-supplied claims to a customer surface), so a
	// Other-inference-key pairing can only be a miswired caller — fail fast
	// instead of silently draining the customer's Other inference cap. The gram source cannot get
	// the same mechanical check: the proxy legitimately accepts it from
	// Elements on the chat key.
	if req.UsageSource == billing.ModelUsageSourceRiskAnalysis && req.KeyType.OrDefault() != KeyTypeInternal {
		return nil, fmt.Errorf("usage source %q requires KeyTypeInternal, got %q", req.UsageSource, req.KeyType.OrDefault())
	}

	var captureSession CaptureSession
	if c.messageCaptureStrategy != nil {
		sess, err := c.messageCaptureStrategy.StartOrResumeChat(ctx, req)
		if err != nil {
			return nil, fmt.Errorf("start or resume chat: %w", err)
		}
		captureSession = sess
	}

	if _, err := uuid.Parse(req.ProjectID); err != nil {
		return nil, fmt.Errorf("invalid project ID: %w", err)
	}

	apiKey, err := c.provisioner.ProvisionAPIKey(ctx, req.OrgID, req.KeyType.OrDefault())
	if err != nil {
		return nil, fmt.Errorf("resolve OpenRouter key: %w", err)
	}

	// Set defaults
	temp := float32(1.0)
	if req.Temperature != nil {
		temp = float32(*req.Temperature)
	}

	model := req.Model
	if model == "" {
		model = DefaultChatModel
	}

	// Resolve unsupported models to a supported model from the same provider
	if resolved := ResolveModel(model); resolved != "" {
		if resolved != model {
			c.logger.WarnContext(ctx, "requested model not in allowlist, falling back to supported model",
				attr.SlogGenAIRequestModel(model),
				attr.SlogGenAIResponseModel(resolved),
			)
			model = resolved
		}
	} else {
		return nil, fmt.Errorf("model %s is not allowed and no fallback is available for its provider", model)
	}

	outboundMessages := req.Messages
	if req.NormalizeOutboundMessages {
		outboundMessages = slices.Collect(NormalizeAssistantMessages(req.Messages))
	}

	// Build request body
	reqBody := OpenAIChatRequest{
		Model:          model,
		Messages:       outboundMessages,
		Stream:         req.Stream,
		Tools:          req.Tools,
		ToolChoice:     req.ToolChoice,
		Temperature:    temp,
		MaxTokens:      req.MaxTokens,
		ResponseFormat: nil,
		Reasoning:      req.Reasoning,
		CacheControl:   req.CacheControl,
		SessionID:      "",
		User:           req.OrgID,
		Metadata:       nil,
		Trace:          nil,
		Plugins:        nil,
		Provider:       c.providerRouting,
	}

	if req.WebSearch != nil {
		reqBody.Plugins = append(reqBody.Plugins, RequestPlugin{ID: "web", Enabled: nil, MaxResults: req.WebSearch.MaxResults})
	}

	if req.DisableResponseHealing {
		healingOff := false
		reqBody.Plugins = append(reqBody.Plugins, RequestPlugin{ID: "response-healing", Enabled: &healingOff, MaxResults: 0})
	}

	if req.ChatID != uuid.Nil {
		reqBody.SessionID = req.ChatID.String()
	}

	if req.UsageSource != "" {
		reqBody.Metadata = map[string]string{"source": string(req.UsageSource)}
	}

	if spanCtx := trace.SpanContextFromContext(ctx); spanCtx.HasTraceID() {
		var parentSpanID string
		if spanCtx.HasSpanID() {
			parentSpanID = spanCtx.SpanID().String()
		}
		reqBody.Trace = &TraceConfig{
			TraceID:        spanCtx.TraceID().String(),
			TraceName:      "",
			SpanName:       "",
			GenerationName: "",
			ParentSpanID:   parentSpanID,
		}
	}

	// Add JSON schema if provided
	if req.JSONSchema != nil {
		jsonSchemaConfig := or.ChatFormatJSONSchemaConfig{
			Type:       or.ChatFormatJSONSchemaConfigTypeJSONSchema,
			JSONSchema: *req.JSONSchema,
		}
		responseFormat := or.CreateResponseFormatJSONSchema(jsonSchemaConfig)
		reqBody.ResponseFormat = &responseFormat
	}

	return &initializeRequestResult{
		apiKey:         apiKey,
		requestBody:    reqBody,
		captureSession: captureSession,
	}, nil
}

// makeHTTPRequest creates and executes an HTTP request to OpenRouter.
func (c *ChatClient) makeHTTPRequest(ctx context.Context, apiKey string, reqBody OpenAIChatRequest) (*http.Response, error) {
	if !IsModelAllowed(reqBody.Model) {
		return nil, fmt.Errorf("model %s is not allowed", reqBody.Model)
	}

	// Marshal request
	data, err := json.Marshal(reqBody)
	if err != nil {
		return nil, fmt.Errorf("marshal request: %w", err)
	}

	// Create HTTP request
	httpReq, err := http.NewRequestWithContext(
		ctx,
		"POST",
		fmt.Sprintf("%s/v1/chat/completions", c.inferenceURL),
		bytes.NewReader(data),
	)
	if err != nil {
		return nil, fmt.Errorf("create HTTP request: %w", err)
	}

	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Authorization", "Bearer "+apiKey)

	// Make HTTP call
	httpResp, err := c.httpClient.Do(httpReq)
	if err != nil {
		return nil, fmt.Errorf("HTTP request failed: %w", err)
	}

	return httpResp, nil
}

// onMessageComplete applies message capture and usage tracking strategies.
func (c *ChatClient) onMessageComplete(ctx context.Context, session CaptureSession, req CompletionRequest, response CompletionResponse) {
	// Taken before transcript capture, which can be slow, so usage lands on
	// the UTC day the completion arrived.
	completedAt := time.Now()

	// Apply message capture strategy
	if c.messageCaptureStrategy != nil {
		if err := c.messageCaptureStrategy.CaptureMessage(ctx, session, req, response); err != nil {
			// Log error but don't fail the request
			c.logger.ErrorContext(ctx, "failed to capture message", attr.SlogError(err))
		}
	}

	// Apply usage tracking strategy and meter platform-billed usage (async).
	// OpenRouter ships the full usage payload (cost + cost_details + token
	// detail subobjects) inline on every completion, so we use the decoded
	// ModelUsage directly instead of polling /v1/generation.
	inlineUsage := response.Usage.ToModelUsage(response.Model)
	go func() {
		modelUsage := inlineUsage
		if response.MessageID != "" && (modelUsage == nil || modelUsage.TotalCost == nil) {
			lookupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), generationLookupTimeout)
			fallbackUsage, err := c.provisioner.GetModelUsage(lookupCtx, response.MessageID, req.OrgID, req.KeyType.OrDefault())
			cancel()
			if err != nil {
				c.logger.WarnContext(ctx, "failed to fetch fallback openrouter usage", attr.SlogError(err))
			} else if fallbackUsage != nil {
				modelUsage = fallbackUsage
			}
		}

		var cost *float64
		if modelUsage != nil {
			cost = modelUsage.TotalCost
		}
		c.recordPlatformUsage(context.WithoutCancel(ctx), response.MessageID, req.OrgID, req.KeyType.OrDefault(), UsageAPICompletion, string(req.UsageSource), cost, completedAt)

		if c.usageTrackingStrategy == nil {
			return
		}

		if err := c.usageTrackingStrategy.TrackUsage(
			context.WithoutCancel(ctx),
			modelUsage,
			req.OrgID,
			req.ProjectID,
			req.UsageSource,
			req.ChatID.String(),
		); err != nil {
			c.logger.ErrorContext(ctx, "failed to track usage", attr.SlogError(err))
		}
	}()

	projectID, err := uuid.Parse(req.ProjectID)
	if err != nil {
		c.logger.WarnContext(ctx, "failed to parse project ID for chat title generation", attr.SlogError(err))
		return
	}

	// Schedule chat title generation.
	// Use WithoutCancel to ensure the workflow is scheduled even if the HTTP request is cancelled.
	if c.chatTitleGenerator != nil && req.ChatID != uuid.Nil {
		if err := c.chatTitleGenerator.ScheduleChatTitleGeneration(
			context.WithoutCancel(ctx),
			req.ChatID.String(),
			req.OrgID,
			projectID.String(),
		); err != nil {
			c.logger.WarnContext(ctx, "failed to schedule chat title generation", attr.SlogError(err))
		}
	}

	// Emit telemetry
	c.emitGenAITelemetry(
		ctx,
		response.ToolCalls,
		req.OrgID,
		req.ProjectID,
		req.ChatID.String(),
		req.UserID,
		req.ExternalUserID,
		req.UserEmail,
		req.APIKeyID,
		string(req.UsageSource),
		response,
	)
}

// requestCompletion issues a single non-streaming completion request and
// returns the parsed response alongside the raw body (kept for diagnostics).
// The response body lifetime is fully contained here so callers can retry.
func (c *ChatClient) requestCompletion(ctx context.Context, apiKey string, reqBody OpenAIChatRequest) (OpenAIChatResponse, []byte, error) {
	httpResp, err := c.makeHTTPRequest(ctx, apiKey, reqBody)
	if err != nil {
		return OpenAIChatResponse{}, nil, err
	}
	defer o11y.NoLogDefer(func() error { return httpResp.Body.Close() })

	body, err := io.ReadAll(httpResp.Body)
	if err != nil {
		return OpenAIChatResponse{}, nil, fmt.Errorf("read response body: %w", err)
	}

	if httpResp.StatusCode != http.StatusOK {
		return OpenAIChatResponse{}, body, classifyHTTPError(ctx, httpResp.StatusCode, httpResp.Header, body)
	}

	var chatResp OpenAIChatResponse
	if err := json.Unmarshal(body, &chatResp); err != nil {
		return OpenAIChatResponse{}, body, fmt.Errorf("unmarshal response: %w", err)
	}

	return chatResp, body, nil
}

// GetCompletion makes a non-streaming completion request to OpenRouter and applies capture/tracking strategies.
func (c *ChatClient) GetCompletion(ctx context.Context, req CompletionRequest) (*CompletionResponse, error) {
	start := time.Now()

	// Build request body (non-streaming)
	initResult, err := c.initializeRequest(ctx, req)
	if err != nil {
		return nil, err
	}
	reqBody := initResult.requestBody
	reqBody.Stream = false

	// OpenRouter intermittently returns 200 OK with an empty choices array when
	// the upstream provider produces nothing. A fresh request usually re-routes
	// to a healthy provider, so retry a bounded number of times before failing.
	const maxAttempts = 2

	var (
		chatResp OpenAIChatResponse
		body     []byte
	)
	for attempt := 1; attempt <= maxAttempts; attempt++ {
		var err error
		chatResp, body, err = c.requestCompletion(ctx, initResult.apiKey, reqBody)
		if err != nil {
			return nil, err
		}
		if len(chatResp.Choices) > 0 {
			break
		}
		// An attempt without choices is discarded, but OpenRouter may still
		// have billed it. The accepted attempt is metered once it completes.
		if chatResp.ID != "" || chatResp.Usage != nil {
			c.meterDiscardedAttempt(ctx, req, chatResp)
		}
		if attempt < maxAttempts {
			c.logger.WarnContext(ctx, "openrouter completion returned no choices; retrying",
				attr.SlogGenAIResponseID(chatResp.ID),
				attr.SlogRetryAttempt(attempt),
			)
		}
	}

	// A well-formed completion's bulk is choices[0]; with it absent the body is
	// small and carries no generated content, so embed it whole — it holds the
	// generation id and any error envelope OpenRouter returned in lieu of
	// choices, which is otherwise discarded here.
	if len(chatResp.Choices) == 0 {
		snippet := diagnosticBody(body)
		trace.SpanFromContext(ctx).SetAttributes(
			attr.OpenRouterResponseBody(snippet),
			attr.GenAIResponseIDKey.String(chatResp.ID),
		)
		return nil, fmt.Errorf("no choices in response after %d attempts: generation_id=%q body=%s", maxAttempts, chatResp.ID, snippet)
	}

	// Extract response data
	message := chatResp.Choices[0].Message
	finishReason := chatResp.Choices[0].FinishReason
	usage := Usage{
		PromptTokens:            0,
		CompletionTokens:        0,
		TotalTokens:             0,
		Cost:                    nil,
		CostDetails:             nil,
		PromptTokensDetails:     nil,
		CompletionTokensDetails: nil,
	}
	if chatResp.Usage != nil {
		usage = *chatResp.Usage
	}
	recordCompletionSpanAttributes(ctx, chatResp.Provider, usage, 0)

	// Extract tool calls
	var toolCalls []ToolCall
	if message.Type == or.ChatMessagesTypeAssistant {
		if assistantMsg := message.ChatAssistantMessage; assistantMsg != nil {
			for idx, tc := range assistantMsg.ToolCalls {
				toolCalls = append(toolCalls, ToolCall{
					Index: idx,
					ID:    tc.ID,
					Type:  string(tc.GetType()),
					Function: ToolCallFunction{
						Name:      tc.Function.Name,
						Arguments: tc.Function.Arguments,
					},
				})
			}
		}
	}

	// Extract text content
	content := GetText(message)

	response := &CompletionResponse{
		StartTime:    start,
		Message:      &message,
		MessageID:    chatResp.ID,
		Model:        chatResp.Model,
		Provider:     chatResp.Provider,
		Usage:        usage,
		FinishReason: &finishReason,
		ToolCalls:    toolCalls,
		Content:      content,
		Annotations:  chatResp.Choices[0].Annotations,
	}

	// Apply message capture and usage tracking strategies
	c.onMessageComplete(context.WithoutCancel(ctx), initResult.captureSession, req, *response)

	return response, nil
}

// GetCompletionStream makes a streaming completion request to OpenRouter.
// It returns a StreamReader that:
// - Streams SSE events to the caller transparently
// - Parses SSE chunks internally to extract message metadata
// - Automatically triggers capture/tracking strategies when the stream closes
func (c *ChatClient) GetCompletionStream(ctx context.Context, req CompletionRequest) (StreamReader, error) {
	// The streaming reader accumulates content and tool calls but never
	// parses url_citation annotations, so a streamed web search would return
	// its prose with every citation silently missing — and a search whose
	// citations are gone is not a search result, it is unsourced text. Refuse
	// rather than answer with less than the caller asked for; the
	// non-streaming path carries annotations and is what search uses.
	if req.WebSearch != nil {
		return nil, fmt.Errorf("web search is not available on the streaming path: its citations would be dropped")
	}

	// Build request body (streaming)
	initResult, err := c.initializeRequest(ctx, req)
	if err != nil {
		return nil, err
	}
	reqBody := initResult.requestBody
	reqBody.Stream = true

	// Make HTTP request. The first-chunk wait is measured from here, so it
	// includes the connection and the wait for response headers.
	requestStartedAt := time.Now()
	httpResp, err := c.makeHTTPRequest(ctx, initResult.apiKey, reqBody)
	if err != nil {
		return nil, err
	}

	// Check status code
	if httpResp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(httpResp.Body)
		o11y.NoLogDefer(func() error { return httpResp.Body.Close() })
		return nil, classifyHTTPError(ctx, httpResp.StatusCode, httpResp.Header, body)
	}

	// Wrap the response body with SSE parser that accumulates metadata
	streamReader := &streamingResponseReader{
		ctx:                  ctx,
		body:                 httpResp.Body,
		request:              req,
		captureSession:       initResult.captureSession,
		logger:               c.logger,
		client:               c,
		telemetryService:     c.telemetryLogger,
		lineBuf:              &strings.Builder{},
		messageContent:       &strings.Builder{},
		accumulatedToolCalls: make(map[int]ToolCall),
		startTime:            time.Now(),
		requestStartedAt:     requestStartedAt,
		firstChunkAt:         time.Time{},
		messageID:            "",
		model:                "",
		provider:             "",
		finishReason:         nil,
		usage: Usage{
			PromptTokens:            0,
			CompletionTokens:        0,
			TotalTokens:             0,
			Cost:                    nil,
			CostDetails:             nil,
			PromptTokensDetails:     nil,
			CompletionTokensDetails: nil,
		},
		usageSet: false,
		isDone:   false,
	}

	return streamReader, nil
}

func (c *ChatClient) GetObjectCompletion(ctx context.Context, req ObjectCompletionRequest) (*CompletionResponse, error) {
	var messages []or.ChatMessages

	// Optional system prompt
	if req.SystemPrompt != "" {
		messages = append(messages, or.CreateChatMessagesSystem(or.ChatSystemMessage{
			ConfigurationUpdate: nil,
			Role:                or.ChatSystemMessageRoleSystem,
			Content:             or.CreateChatSystemMessageContentStr(req.SystemPrompt),
			Name:                nil,
		}))
	}

	// User message
	messages = append(messages, or.CreateChatMessagesUser(or.ChatUserMessage{
		Role:    or.ChatUserMessageRoleUser,
		Content: or.CreateChatUserMessageContentStr(req.Prompt),
		Name:    nil,
	}))

	reasoning := req.Reasoning
	if reasoning == nil {
		reasoning = &Reasoning{Effort: "none", MaxTokens: nil, Exclude: nil, Enabled: nil}
	}

	completionReq := CompletionRequest{
		OrgID:                     req.OrgID,
		ProjectID:                 req.ProjectID,
		Messages:                  messages,
		Tools:                     nil,
		ToolChoice:                nil,
		Temperature:               req.Temperature,
		MaxTokens:                 req.MaxTokens,
		Model:                     req.Model,
		Stream:                    false,
		UsageSource:               req.UsageSource,
		UserID:                    req.UserID,
		ExternalUserID:            req.ExternalUserID,
		UserEmail:                 req.UserEmail,
		KeyType:                   req.KeyType,
		HTTPMetadata:              req.HTTPMetadata,
		JSONSchema:                req.JSONSchema,
		CacheControl:              nil,
		ChatID:                    uuid.Nil,
		APIKeyID:                  "",
		Reasoning:                 reasoning,
		NormalizeOutboundMessages: false,
		WebSearch:                 nil,
		DisableResponseHealing:    req.DisableResponseHealing,
	}

	return c.GetCompletion(ctx, completionReq)
}

// streamingResponseReader wraps an HTTP response body and parses SSE chunks as they stream through.
// It implements io.ReadCloser and automatically triggers capture/tracking when closed.
type streamingResponseReader struct {
	ctx              context.Context //nolint:containedctx // Context needed for telemetry and async operations
	body             io.ReadCloser
	request          CompletionRequest
	captureSession   CaptureSession
	logger           *slog.Logger
	client           *ChatClient
	telemetryService TelemetryLogger

	// SSE parsing state
	lineBuf              *strings.Builder
	messageContent       *strings.Builder
	accumulatedToolCalls map[int]ToolCall
	isDone               bool

	messageID    string
	model        string
	provider     string
	finishReason *string
	usage        Usage
	usageSet     bool
	startTime    time.Time
	// requestStartedAt is when the HTTP request was sent, before the wait for
	// response headers.
	requestStartedAt time.Time
	// firstChunkAt is when the first parsed data chunk arrived: the wait for
	// the provider, before any streaming.
	firstChunkAt time.Time
}

// Read implements io.Reader, passing data through while parsing SSE chunks.
func (r *streamingResponseReader) Read(p []byte) (int, error) {
	n, err := r.body.Read(p)
	if n > 0 {
		// Parse SSE chunks from the data
		r.parseSSEChunks(p[:n])
	}
	// Return errors as-is (including io.EOF) - don't wrap them
	// io.Copy and other readers expect io.EOF to signal normal stream completion
	return n, err //nolint:wrapcheck // io.EOF must not be wrapped for io.Reader contract
}

// Close implements io.Closer and triggers capture/tracking strategies.
func (r *streamingResponseReader) Close() error {
	// Process any remaining buffered data
	if r.lineBuf.Len() > 0 {
		r.processSSELine(r.lineBuf.String())
	}

	// Close the underlying body
	err := r.body.Close()
	if err != nil {
		err = fmt.Errorf("close response body: %w", err)
	}

	var firstChunk time.Duration
	if !r.firstChunkAt.IsZero() {
		firstChunk = r.firstChunkAt.Sub(r.requestStartedAt)
	}
	recordCompletionSpanAttributes(r.ctx, r.provider, r.usage, firstChunk)

	// If we have accumulated message data, trigger strategies
	if r.messageID != "" {
		response := CompletionResponse{
			StartTime: r.startTime,
			Message:   nil, // Not available in streaming mode
			MessageID: r.messageID,
			Model:     r.model,
			Provider:  r.provider,
			Content:   r.messageContent.String(),
			// Never populated here: the reader does not parse annotations,
			// and GetCompletionStream refuses the web plugin for that
			// reason, so a stream has none to carry.
			Annotations:  nil,
			FinishReason: r.finishReason,
			Usage:        r.usage,
			ToolCalls:    make([]ToolCall, 0, len(r.accumulatedToolCalls)),
		}

		// Convert accumulated tool calls map to slice
		for _, tc := range r.accumulatedToolCalls {
			response.ToolCalls = append(response.ToolCalls, tc)
		}

		// Use WithoutCancel to ensure message capture completes even if the stream was killed
		r.client.onMessageComplete(context.WithoutCancel(r.ctx), r.captureSession, r.request, response)
	}

	return err
}

// parseSSEChunks parses Server-Sent Events from the byte stream.
func (r *streamingResponseReader) parseSSEChunks(data []byte) {
	// Accumulate data into line buffer
	r.lineBuf.Write(data)

	// Process complete lines (ending with \n)
	for {
		content := r.lineBuf.String()
		idx := strings.IndexByte(content, '\n')
		if idx == -1 {
			break // No complete line yet
		}

		// Extract line (including \n)
		line := content[:idx+1]
		r.lineBuf.Reset()
		r.lineBuf.WriteString(content[idx+1:])

		// Process the line
		r.processSSELine(line)
	}
}

// processSSELine processes a single SSE line (same logic as original responseCaptor).
func (r *streamingResponseReader) processSSELine(line string) {
	line = strings.TrimSpace(line)
	if line == "" || !strings.HasPrefix(line, "data: ") {
		return
	}

	// Extract JSON data after "data: "
	jsonData := strings.TrimPrefix(line, "data: ")
	if jsonData == "[DONE]" {
		r.isDone = true
		return
	}

	// Parse the chunk using existing StreamingChunk type
	var chunk StreamingChunk
	if err := json.Unmarshal([]byte(jsonData), &chunk); err != nil {
		r.logger.ErrorContext(r.ctx, "failed to parse SSE chunk", attr.SlogError(err))
		return
	}

	if r.firstChunkAt.IsZero() {
		r.firstChunkAt = time.Now()
	}

	// Extract message ID and model (sent in first chunk)
	if chunk.ID != "" {
		r.messageID = chunk.ID
	}
	if chunk.Model != "" {
		r.model = chunk.Model
	}
	if chunk.Provider != "" {
		r.provider = chunk.Provider
	}

	// Process choices
	if len(chunk.Choices) > 0 {
		choice := chunk.Choices[0]

		// Accumulate content
		if choice.Delta.Content != "" {
			r.messageContent.WriteString(choice.Delta.Content)
		}

		// Accumulate tool calls
		for _, tc := range choice.Delta.ToolCalls {
			existing := r.accumulatedToolCalls[tc.Index]
			existing.Index = tc.Index
			if tc.ID != "" {
				existing.ID = tc.ID
			}
			if tc.Type != "" {
				existing.Type = tc.Type
			}
			if tc.Function.Name != "" {
				existing.Function.Name = tc.Function.Name
			}
			if tc.Function.Arguments != "" {
				existing.Function.Arguments += tc.Function.Arguments
			}
			r.accumulatedToolCalls[tc.Index] = existing
		}

		// Capture finish reason
		if choice.FinishReason != nil {
			r.finishReason = choice.FinishReason
		}
	}

	// Capture usage (sent in final chunk)
	if chunk.Usage != nil {
		r.usage = *chunk.Usage
		r.usageSet = true
	}
}

// emitGenAITelemetry emits GenAI telemetry to ClickHouse for observability.
func (c *ChatClient) emitGenAITelemetry(
	ctx context.Context,
	toolCalls []ToolCall,
	orgID, projectID, chatID, userID, externalUserID, userEmail, apiKeyID string,
	usageSource string,
	result CompletionResponse,
) {
	// Skip telemetry if no telemetry service configured
	if c.telemetryLogger == nil {
		return
	}

	duration := float64(time.Since(result.StartTime).Seconds())
	resourceURN, normalizedSource := completionTelemetryIdentity(usageSource)

	// Build attributes map. Column-mapped keys are extracted to dedicated columns
	// but remain in the attributes JSON. Resource attributes are auto-partitioned
	// based on telemetry.ResourceAttributeKeys.
	attrs := map[attr.Key]any{
		attr.EventSourceKey: string(telemetry.EventSourceChatCompletion),
		attr.ResourceURNKey: resourceURN,
		attr.LogBodyKey: fmt.Sprintf("LLM chat completion: model=%s, input_tokens=%d, output_tokens=%d",
			result.Model, result.Usage.PromptTokens, result.Usage.CompletionTokens),

		// GenAI semantic convention attributes
		attr.GenAIOperationNameKey:     telemetry.GenAIOperationChat,
		attr.GenAIRequestModelKey:      result.Model,
		attr.GenAIResponseModelKey:     result.Model,
		attr.GenAIUsageInputTokensKey:  result.Usage.PromptTokens,
		attr.GenAIUsageOutputTokensKey: result.Usage.CompletionTokens,
		attr.GenAIUsageTotalTokensKey:  result.Usage.TotalTokens,
		attr.GenAIConversationIDKey:    chatID,
		attr.GenAIConversationDuration: duration,
		attr.APIKeyIDKey:               apiKeyID,
	}

	if normalizedSource != "" {
		attrs[attr.HookSourceKey] = normalizedSource
	}
	if result.MessageID != "" {
		attrs[attr.GenAIResponseIDKey] = result.MessageID
	}
	if result.Usage.Cost != nil {
		attrs[attr.GenAIUsageCostKey] = *result.Usage.Cost
	}
	if result.FinishReason != nil {
		attrs[attr.GenAIResponseFinishReasonsKey] = []string{*result.FinishReason}
	}
	if len(toolCalls) > 0 {
		toolCallsJSON, _ := json.Marshal(toolCalls)
		attrs[attr.GenAIToolCallsKey] = string(toolCallsJSON)
	}
	// Extract trace context from the request context
	spanCtx := trace.SpanContextFromContext(ctx)
	if spanCtx.HasTraceID() {
		attrs[attr.TraceIDKey] = spanCtx.TraceID().String()
	}
	if spanCtx.HasSpanID() {
		attrs[attr.SpanIDKey] = spanCtx.SpanID().String()
	}
	if externalUserID != "" {
		attrs[attr.ExternalUserIDKey] = externalUserID
	}

	toolInfo := telemetry.ToolInfo{
		ID:             chatID,
		URN:            resourceURN,
		Name:           "",
		ProjectID:      projectID,
		DeploymentID:   "",
		FunctionID:     nil,
		OrganizationID: orgID,
	}

	c.telemetryLogger.Log(ctx, telemetry.LogParams{
		Timestamp:  time.Now(),
		ToolInfo:   toolInfo,
		UserInfo:   telemetry.UserInfoByIDAndEmail(userID, userEmail),
		Attributes: attrs,
	})
}

// completionTelemetryIdentity resolves a completion's usage source into its
// telemetry identity. Every completion gets a non-empty hook source: the
// billing page scopes its reads to billing.ModelUsageSources, so an untagged
// completion would be billed yet invisible there. A NEW source value must be
// registered in that slice.
func completionTelemetryIdentity(source string) (resourceURN, normalizedSource string) {
	switch source {
	case "assistant", "assistants":
		return "assistants:chat:completion", "assistants"
	case "":
		return "chat:completion", "gram"
	default:
		return "chat:completion", source
	}
}

func limitEmbeddingInputs(model string, inputs []string) ([]string, int, error) {
	if model == openAITextEmbedding3Small {
		return limitOpenAIEmbeddingInputs(inputs)
	}

	var limited []string
	truncatedCount := 0
	for i, input := range inputs {
		if len(input) <= legacyMaxEmbeddingInputBytes {
			continue
		}
		if limited == nil {
			limited = slices.Clone(inputs)
		}
		limited[i] = input[:legacyMaxEmbeddingInputBytes]
		truncatedCount++
	}
	if limited == nil {
		return inputs, 0, nil
	}
	return limited, truncatedCount, nil
}

// EmbeddingInputFallbackSelection describes a fallback chosen for one
// embedding input.
type EmbeddingInputFallbackSelection struct {
	// InputIndex identifies the selected input in the request.
	InputIndex int

	// FallbackIndex is zero-based within the supplied fallback list, or -1 when
	// the primary input remains selected.
	FallbackIndex int

	// RequiresTruncation reports whether the selected representation still
	// exceeds the model's per-input token limit.
	RequiresTruncation bool
}

// SelectEmbeddingInputFallbacks selects the first representation for each
// input that fits the model's per-input token limit and reports inputs that
// required a fallback. Selection is currently supported only for
// openai/text-embedding-3-small; other models are returned unchanged because
// their tokenizer and token limit are not declared here. If every
// representation is oversized, the final fallback is returned for the client
// to truncate.
func SelectEmbeddingInputFallbacks(
	model string,
	inputs []string,
	inputFallbacks [][]string,
) ([]string, []EmbeddingInputFallbackSelection, error) {
	if model != openAITextEmbedding3Small || len(inputFallbacks) == 0 {
		return inputs, nil, nil
	}

	var (
		codec              tokenizer.Codec
		selected           []string
		fallbackSelections []EmbeddingInputFallbackSelection
	)
	for i, input := range inputs {
		candidate := input
		fallbackIndex := -1
		_, exceedsLimit, err := embeddingInputTokensOverLimit(&codec, candidate, i)
		if err != nil {
			return nil, nil, err
		}
		if !exceedsLimit {
			continue
		}

		if i < len(inputFallbacks) {
			for index, fallback := range inputFallbacks[i] {
				if fallback == "" || fallback == candidate {
					continue
				}
				candidate = fallback
				fallbackIndex = index
				_, exceedsLimit, err = embeddingInputTokensOverLimit(&codec, candidate, i)
				if err != nil {
					return nil, nil, err
				}
				if !exceedsLimit {
					break
				}
			}
		}

		if candidate != input {
			if selected == nil {
				selected = slices.Clone(inputs)
			}
			selected[i] = candidate
		}
		fallbackSelections = append(fallbackSelections, EmbeddingInputFallbackSelection{
			InputIndex:         i,
			FallbackIndex:      fallbackIndex,
			RequiresTruncation: exceedsLimit,
		})
	}

	if selected == nil {
		selected = inputs
	}
	return selected, fallbackSelections, nil
}

func limitOpenAIEmbeddingInputs(inputs []string) ([]string, int, error) {
	var (
		codec          tokenizer.Codec
		limited        []string
		truncatedCount int
	)

	for i, input := range inputs {
		tokenIDs, exceedsLimit, err := embeddingInputTokensOverLimit(&codec, input, i)
		if err != nil {
			return nil, 0, err
		}
		if !exceedsLimit {
			continue
		}

		truncated, err := codec.Decode(tokenIDs[:maxOpenAIEmbeddingInputTokens])
		if err != nil {
			return nil, 0, fmt.Errorf("decode truncated embedding input %d: %w", i, err)
		}
		if limited == nil {
			limited = slices.Clone(inputs)
		}
		limited[i] = trimPartialTrailingRune(truncated)
		truncatedCount++
	}

	if limited == nil {
		return inputs, 0, nil
	}
	return limited, truncatedCount, nil
}

// trimPartialTrailingRune drops a multi-byte character cut short at the end
// of s. Tokens hold raw bytes, so a token boundary can fall inside a character
// (cl100k splits 😀 into two tokens) and leave invalid UTF-8.
func trimPartialTrailingRune(s string) string {
	for i := 1; i < utf8.UTFMax && i <= len(s); i++ {
		start := len(s) - i
		if !utf8.RuneStart(s[start]) {
			continue
		}
		if !utf8.FullRuneInString(s[start:]) {
			return s[:start]
		}
		return s
	}
	return s
}

func embeddingInputTokensOverLimit(codec *tokenizer.Codec, input string, index int) ([]uint, bool, error) {
	// A tokenizer cannot emit more tokens than there are input bytes.
	if len(input) <= maxOpenAIEmbeddingInputTokens {
		return nil, false, nil
	}

	if *codec == nil {
		loaded, err := tokenizer.Get(tokenizer.Cl100kBase)
		if err != nil {
			return nil, false, fmt.Errorf("load OpenAI embedding tokenizer: %w", err)
		}
		*codec = loaded
	}

	tokenIDs, _, err := (*codec).Encode(input)
	if err != nil {
		return nil, false, fmt.Errorf("tokenize embedding input %d: %w", index, err)
	}
	return tokenIDs, len(tokenIDs) > maxOpenAIEmbeddingInputTokens, nil
}

func (c *ChatClient) CreateEmbeddings(ctx context.Context, orgID string, model string, inputs []string, opts ...EmbeddingOption) ([][]float32, error) {
	var resolved EmbeddingOptions
	for _, opt := range opts {
		opt(&resolved)
	}
	return c.createEmbeddings(ctx, orgID, model, inputs, resolved.Dimensions, resolved.KeyType.OrDefault())
}

func (c *ChatClient) createEmbeddings(ctx context.Context, orgID string, model string, inputs []string, dimensions *int64, keyType KeyType) ([][]float32, error) {
	openrouterKey, err := c.provisioner.ProvisionAPIKey(ctx, orgID, keyType)
	if err != nil {
		return nil, fmt.Errorf("resolving OpenRouter key: %w", err)
	}

	if model == "" {
		return nil, fmt.Errorf("model is required")
	}

	if len(inputs) == 0 {
		return nil, fmt.Errorf("at least one input is required")
	}

	inputs, truncatedCount, err := limitEmbeddingInputs(model, inputs)
	if err != nil {
		return nil, err
	}
	if truncatedCount > 0 {
		c.logger.WarnContext(
			ctx,
			"truncated oversized embedding inputs",
			attr.SlogGenAIRequestModel(model),
			attr.SlogEmbeddingInputCount(len(inputs)),
			attr.SlogEmbeddingTruncatedInputCount(truncatedCount),
		)
	}

	orClient := or_base.New(or_base.WithSecurity(openrouterKey), or_base.WithServerURL(c.inferenceURL+"/v1"))
	result, err := orClient.Embeddings.Generate(ctx, or_operations.CreateEmbeddingsRequest{
		SessionID:      nil,
		Trace:          nil,
		Model:          model,
		Input:          or_operations.CreateInputUnionArrayOfStr(inputs),
		EncodingFormat: nil,
		Dimensions:     dimensions,
		User:           &orgID,
		Provider:       nil,
		InputType:      nil,
	})
	if err != nil {
		return nil, fmt.Errorf("create embeddings error: %w", classifySDKError(ctx, err))
	}

	// The new SDK returns errors via err, not via HTTPMeta
	// Check if we got a response body
	if result == nil || result.CreateEmbeddingsResponseBody == nil {
		return nil, fmt.Errorf("embedding response body missing")
	}

	// The batch is billed once OpenRouter answers, whether or not its
	// vectors pass the checks below.
	var generationID string
	if body := result.CreateEmbeddingsResponseBody; body.ID != nil {
		generationID = *body.ID
	}
	var cost *float64
	if usage := result.CreateEmbeddingsResponseBody.Usage; usage != nil {
		cost = usage.Cost
	}
	c.recordPlatformUsage(context.WithoutCancel(ctx), generationID, orgID, keyType, UsageAPIEmbedding, "", cost, time.Now())

	embeddingsData := result.CreateEmbeddingsResponseBody.Data

	if len(embeddingsData) == 0 {
		return nil, fmt.Errorf("embedding data missing in response")
	}

	results := make([][]float32, len(inputs))
	for _, data := range embeddingsData {
		if data.Index == nil {
			return nil, fmt.Errorf("embedding data missing index")
		}
		index := int(*data.Index)
		if index < 0 || index >= len(results) {
			return nil, fmt.Errorf("embedding index out of range: %d", index)
		}

		embedding := data.GetEmbedding()
		if embedding.ArrayOfNumber == nil {
			return nil, fmt.Errorf("embedding vector missing for index %d", index)
		}

		vector := make([]float32, len(embedding.ArrayOfNumber))
		for i, v := range embedding.ArrayOfNumber {
			vector[i] = float32(v)
		}
		results[index] = vector
	}

	for i, vector := range results {
		if vector == nil {
			return nil, fmt.Errorf("missing embedding for input index %d", i)
		}
	}

	return results, nil
}

// generationLookupTimeout bounds one background generation-cost lookup,
// credential, HTTP reads and its whole polling schedule (about a minute)
// included. A lookup that runs out leaves the cost unknown, so the generation
// is counted as unmetered rather than waiting indefinitely.
const generationLookupTimeout = 2 * time.Minute

// meterDiscardedAttempt meters a platform-billed completion attempt that is
// discarded without choices. Without an inline cost, the cost is looked up by
// generation id in the background, as for an accepted completion whose usage
// chunk was lost; if it still cannot be found the generation is counted as
// unmetered.
func (c *ChatClient) meterDiscardedAttempt(ctx context.Context, req CompletionRequest, attempt OpenAIChatResponse) {
	completedAt := time.Now()
	var cost *float64
	if attempt.Usage != nil {
		cost = attempt.Usage.Cost
	}
	if cost != nil || attempt.ID == "" {
		c.recordPlatformUsage(ctx, attempt.ID, req.OrgID, req.KeyType.OrDefault(), UsageAPICompletion, string(req.UsageSource), cost, completedAt)
		return
	}

	go func() {
		lookupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), generationLookupTimeout)
		defer cancel()
		usage, err := c.provisioner.GetModelUsage(lookupCtx, attempt.ID, req.OrgID, req.KeyType.OrDefault())
		if err != nil {
			c.logger.WarnContext(lookupCtx, "failed to fetch usage of a discarded openrouter attempt", attr.SlogError(err), attr.SlogGenAIResponseID(attempt.ID))
		}
		var lookedUp *float64
		if usage != nil {
			lookedUp = usage.TotalCost
		}
		c.recordPlatformUsage(context.WithoutCancel(ctx), attempt.ID, req.OrgID, req.KeyType.OrDefault(), UsageAPICompletion, string(req.UsageSource), lookedUp, completedAt)
	}()
}

// recordPlatformUsage meters one platform-billed generation in the background;
// see MeterPlatformUsage.
func (c *ChatClient) recordPlatformUsage(ctx context.Context, generationID string, orgID string, keyType KeyType, api UsageAPI, usageSource string, cost *float64, completedAt time.Time) {
	MeterPlatformUsage(ctx, c.logger, c.provisioner, UsageRecord{
		GenerationID: generationID,
		OrgID:        orgID,
		KeyType:      keyType,
		API:          api,
		UsageSource:  usageSource,
		CostUSD:      0,
		CompletedAt:  completedAt,
	}, cost)
}

// recordCompletionSpanAttributes adds what a model call's latency and cost
// depend on to the span in ctx: the upstream provider OpenRouter routed to,
// the time to the first streamed chunk (zero when unknown, as for a
// non-streaming call), and the reasoning and prompt-cache token counts.
func recordCompletionSpanAttributes(ctx context.Context, provider string, usage Usage, firstChunk time.Duration) {
	span := trace.SpanFromContext(ctx)
	if !span.IsRecording() {
		return
	}
	attrs := make([]attribute.KeyValue, 0, 4)
	if provider != "" {
		attrs = append(attrs, attr.OpenRouterUpstreamProvider(provider))
	}
	if firstChunk > 0 {
		attrs = append(attrs, attr.OpenRouterTimeToFirstChunk(firstChunk.Milliseconds()))
	}
	if details := usage.CompletionTokensDetails; details != nil {
		attrs = append(attrs, attr.GenAIUsageReasoningTokens(details.ReasoningTokens))
	}
	if details := usage.PromptTokensDetails; details != nil {
		attrs = append(attrs, attr.GenAIUsageCacheReadInputTokens(details.CachedTokens))
	}
	span.SetAttributes(attrs...)
}
