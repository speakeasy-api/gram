package proxy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"sync"
	"sync/atomic"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/speakeasy-api/gram/server/internal/mcp/mcpversions"
	"github.com/speakeasy-api/gram/server/internal/o11y"
)

const (
	// MaxUpstreamToolListSize bounds how many tools an upstream listing may
	// return across every page. Real servers list at most hundreds; 2,000 leaves
	// headroom while capping memory and catalog writes.
	MaxUpstreamToolListSize = 2_000

	// maxUpstreamToolListPages bounds pagination round-trips during one
	// upstream listing so empty pages with non-repeating cursors terminate.
	maxUpstreamToolListPages = 1_000

	// maxUpstreamListingResponseBytes caps each HTTP response body read during
	// an upstream listing, applied after transparent decompression.
	maxUpstreamListingResponseBytes int64 = 16 << 20 // 16 MiB

	// maxUpstreamListingTotalResponseBytes caps aggregate decompressed response
	// bytes across every HTTP request and page in one upstream listing, covering
	// descriptions, metadata, cursors, and schemas alike.
	maxUpstreamListingTotalResponseBytes int64 = 32 << 20 // 32 MiB

	// maxUpstreamToolSchemaBytes caps the serialized input and output schemas
	// accepted for a single tool in an upstream listing.
	maxUpstreamToolSchemaBytes = 1 << 20 // 1 MiB

	// maxUpstreamListingSchemaBytes caps the aggregate serialized schema bytes
	// accepted across all tools and pages in an upstream listing.
	maxUpstreamListingSchemaBytes = 16 << 20 // 16 MiB
)

// errSchemaSizeLimitExceeded signals that a tool schema crossed its byte cap
// while being measured.
var errSchemaSizeLimitExceeded = errors.New("tool schema exceeded byte limit")

// upstreamToolListHeaders are the caller's protocol headers, which describe the
// caller's own session rather than the separate one a listing opens.
var upstreamToolListHeaders = []string{
	"Accept",
	"Content-Type",
	"Last-Event-ID",
	"Mcp-Method",
	"Mcp-Name",
	"MCP-Protocol-Version",
	McpSessionIDHeader,
}

// UpstreamListingRefusalError is why a listing for a tools/call couldn't complete,
// answered to the caller the way a forwarded call failing the same way would be,
// so an expired credential still reaches its repair flow.
type UpstreamListingRefusalError struct {
	// Cause is the error forwarding or [Proxy.UpstreamResponseInterceptor]
	// returned. It is nil when the upstream answered with a refusal instead.
	Cause error

	// Response carries the status and headers of an outbound auth refusal, and
	// is nil when Cause is set. Its body is not retained.
	Response *http.Response

	// Answered is true when the MCP server answered before Cause stopped the listing.
	// A tunnel gateway's 502 that a retryer could not route around is not its answer.
	Answered bool
}

func (e *UpstreamListingRefusalError) Error() string {
	if e.Cause != nil {
		return fmt.Sprintf("upstream listing refused: %s", e.Cause)
	}
	return fmt.Sprintf("upstream listing refused: status %d", e.Response.StatusCode)
}

func (e *UpstreamListingRefusalError) Unwrap() error {
	return e.Cause
}

// ListUpstreamTools returns the upstream's whole tool list, across every page, in
// a separate MCP session using userReq's credentials. No tools/list interceptors
// run, so the result isn't narrowed by the caller's access. Requests travel the
// same path as forwarded traffic: same headers, credentials, target validation,
// redirect rules, credential replacement and response interception. A failure
// that path decides is returned as an [UpstreamListingRefusalError].
func (p *Proxy) ListUpstreamTools(ctx context.Context, userReq *http.Request) ([]*mcp.Tool, error) {
	client := mcp.NewClient(&mcp.Implementation{Name: "speakeasy-tool-catalog", Title: "", Version: "1.0.0", WebsiteURL: "", Description: "", Icons: nil}, nil)

	maxResponseBytes := maxUpstreamListingResponseBytes
	if p.MaxBufferedBodyBytes > 0 && p.MaxBufferedBodyBytes < maxResponseBytes {
		maxResponseBytes = p.MaxBufferedBodyBytes
	}
	maxTotalResponseBytes := maxUpstreamListingTotalResponseBytes
	if p.MaxBufferedBodyBytes > 0 && p.MaxBufferedBodyBytes < maxTotalResponseBytes {
		maxTotalResponseBytes = p.MaxBufferedBodyBytes
	}

	//nolint:exhaustruct_v5 // atomic fields must retain their zero values before Store.
	listing := &upstreamListingTransport{
		proxy:                 p,
		userReq:               userReq,
		maxResponseBytes:      maxResponseBytes,
		maxTotalResponseBytes: maxTotalResponseBytes,
		mu:                    sync.Mutex{},
		refusal:               nil,
	}
	listing.remainingTotalBytes.Store(maxTotalResponseBytes)

	// Only the transport is used: it forwards through a guardian client of its
	// own, which also decides redirects.
	httpClient := p.GuardianPolicy.Client()
	httpClient.Transport = listing
	httpClient.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

	transport := &mcp.StreamableClientTransport{
		Endpoint:             p.RemoteURL,
		HTTPClient:           httpClient,
		MaxRetries:           -1,
		DisableStandaloneSSE: true,
		OAuthHandler:         nil,
		// The listing transport already bounds the bytes it reads, so a
		// negative value disables the SDK's own SSE event cap.
		MaxEventSize: -1,
	}

	session, err := client.Connect(ctx, transport, nil)
	if err != nil {
		return nil, listing.failure(fmt.Errorf("connect to upstream: %w", err))
	}
	defer o11y.NoLogDefer(session.Close)

	var tools []*mcp.Tool
	seenCursors := make(map[string]bool)
	cursor := ""
	totalSchemaBytes := 0

	for page := 0; ; page++ {
		if page >= maxUpstreamToolListPages {
			return nil, fmt.Errorf("list tools: upstream exceeded the %d-page limit", maxUpstreamToolListPages)
		}
		if seenCursors[cursor] {
			return nil, errors.New("list tools: upstream pagination cursor repeated")
		}
		seenCursors[cursor] = true

		res, err := session.ListTools(ctx, &mcp.ListToolsParams{Meta: nil, Cursor: cursor})
		if err != nil {
			return nil, listing.failure(fmt.Errorf("list tools: %w", err))
		}
		if len(res.Tools) > MaxUpstreamToolListSize-len(tools) {
			return nil, fmt.Errorf("list tools: upstream exceeded the %d-tool limit", MaxUpstreamToolListSize)
		}

		for _, tool := range res.Tools {
			if tool == nil {
				return nil, errors.New("list tools: upstream listed a null tool")
			}

			schemaBytes, err := measureToolSchemaBytes(tool, maxUpstreamToolSchemaBytes)
			if err != nil {
				if errors.Is(err, errSchemaSizeLimitExceeded) {
					return nil, fmt.Errorf("list tools: tool %q schema exceeded the %d-byte limit", tool.Name, maxUpstreamToolSchemaBytes)
				}
				return nil, fmt.Errorf("list tools: measure schema for tool %q: %w", tool.Name, err)
			}
			if schemaBytes > maxUpstreamListingSchemaBytes-totalSchemaBytes {
				return nil, fmt.Errorf("list tools: aggregate tool schemas exceeded the %d-byte limit", maxUpstreamListingSchemaBytes)
			}
			totalSchemaBytes += schemaBytes

			tools = append(tools, tool)
		}

		if res.NextCursor == "" {
			break
		}
		cursor = res.NextCursor
	}
	return tools, nil
}

// boundedByteCounter counts bytes written to it and stops as soon as the
// cumulative total crosses limit, avoiding allocating a serialized buffer just
// to enforce a size cap.
type boundedByteCounter struct {
	written int
	limit   int
}

func (c *boundedByteCounter) Write(p []byte) (int, error) {
	if len(p) > c.limit-c.written {
		return 0, errSchemaSizeLimitExceeded
	}
	c.written += len(p)
	return len(p), nil
}

// measureToolSchemaBytes computes the combined JSON-encoded byte size of a
// tool's input and output schemas, aborting once the sum crosses limit.
func measureToolSchemaBytes(tool *mcp.Tool, limit int) (int, error) {
	counter := &boundedByteCounter{written: 0, limit: limit}
	enc := json.NewEncoder(counter)
	if tool.InputSchema != nil {
		if err := enc.Encode(tool.InputSchema); err != nil {
			return 0, fmt.Errorf("encode input schema: %w", err)
		}
	}
	if tool.OutputSchema != nil {
		if err := enc.Encode(tool.OutputSchema); err != nil {
			return 0, fmt.Errorf("encode output schema: %w", err)
		}
	}
	return counter.written, nil
}

// upstreamListingTransport sends an SDK client's requests through the proxy's
// forwarding path. It keeps the first refusal, because the SDK reduces transport
// failures to errors that hide it, and wraps every decompressed response body
// in a byte cap.
type upstreamListingTransport struct {
	proxy                 *Proxy
	userReq               *http.Request
	maxResponseBytes      int64
	maxTotalResponseBytes int64

	remainingTotalBytes atomic.Int64
	bodyLimitExceeded   atomic.Bool
	totalLimitExceeded  atomic.Bool

	mu      sync.Mutex
	refusal *UpstreamListingRefusalError
}

func (t *upstreamListingTransport) failure(err error) error {
	t.mu.Lock()
	refusal := t.refusal
	t.mu.Unlock()
	if refusal != nil {
		return refusal
	}
	if t.totalLimitExceeded.Load() {
		return fmt.Errorf("upstream listing aggregate responses exceeded %d-byte limit: %w", t.maxTotalResponseBytes, ErrBodyTooLarge)
	}
	if t.bodyLimitExceeded.Load() {
		return fmt.Errorf("upstream listing response exceeded %d-byte limit: %w", t.maxResponseBytes, ErrBodyTooLarge)
	}
	return err
}

func (t *upstreamListingTransport) refuse(refusal *UpstreamListingRefusalError) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.refusal == nil {
		t.refusal = refusal
	}
	return refusal
}

// listingLimitedBody tracks when http.MaxBytesReader or the listing-wide
// aggregate byte budget rejects an oversized upstream listing response body so
// the SDK's error translation cannot hide it.
type listingLimitedBody struct {
	io.ReadCloser
	exceeded       *atomic.Bool
	totalExceeded  *atomic.Bool
	remainingTotal *atomic.Int64
}

func (b *listingLimitedBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if n > 0 && b.remainingTotal != nil && b.remainingTotal.Add(-int64(n)) < 0 {
		b.exceeded.Store(true)
		if b.totalExceeded != nil {
			b.totalExceeded.Store(true)
		}
		return n, fmt.Errorf("%w: aggregate listing response budget exhausted", ErrBodyTooLarge)
	}
	if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
		b.exceeded.Store(true)
		if b.remainingTotal != nil && b.remainingTotal.Load() <= 0 && b.totalExceeded != nil {
			b.totalExceeded.Store(true)
		}
		return n, fmt.Errorf("%w: %w", ErrBodyTooLarge, err)
	}
	return n, err //nolint:wrapcheck // io.EOF must be returned as-is
}

func (t *upstreamListingTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	var body []byte
	if req.Body != nil {
		defer o11y.NoLogDefer(req.Body.Close)

		read, err := io.ReadAll(req.Body)
		if err != nil {
			return nil, fmt.Errorf("read upstream listing request: %w", err)
		}
		body = read
	}

	forwarded := t.userReq.Clone(req.Context())
	forwarded.Method = req.Method
	for _, name := range upstreamToolListHeaders {
		forwarded.Header.Del(name)
	}
	maps.Copy(forwarded.Header, req.Header)

	method, replyOwed := listingRequestMethod(body)
	_, resp, err := t.proxy.forwardRequestWithRetry(req.Context(), forwarded, method, func() io.Reader { return bytes.NewReader(body) }, nil)
	if err != nil {
		return nil, t.refuse(&UpstreamListingRefusalError{Cause: err, Response: nil, Answered: false})
	}

	// Bound the response body after forwardRequestWithRetry (and therefore after
	// Go's transport transparent gzip decompression), applying both the
	// per-response cap and the remaining listing-wide aggregate byte budget.
	if resp.Body != nil {
		limit := min(t.maxResponseBytes, max(0, t.remainingTotalBytes.Load()))
		resp.Body = &listingLimitedBody{
			ReadCloser:     http.MaxBytesReader(nil, resp.Body, limit),
			exceeded:       &t.bodyLimitExceeded,
			totalExceeded:  &t.totalLimitExceeded,
			remainingTotal: &t.remainingTotalBytes,
		}
	}

	if t.proxy.UpstreamResponseInterceptor != nil {
		if err := t.proxy.UpstreamResponseInterceptor(req.Context(), resp); err != nil {
			o11y.NoLogDefer(resp.Body.Close)
			return nil, t.refuse(&UpstreamListingRefusalError{Cause: err, Response: nil, Answered: true})
		}
	}

	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		o11y.NoLogDefer(resp.Body.Close)

		refused := new(http.Response)
		refused.StatusCode = resp.StatusCode
		refused.Header = resp.Header.Clone()
		return nil, t.refuse(&UpstreamListingRefusalError{Cause: nil, Response: refused, Answered: true})
	}

	if t.proxy.JudgeListingAnswers {
		if !replyOwed {
			method = ""
		}
		sent := req.Header
		if resp.Request != nil {
			sent = resp.Request.Header
		}
		answer, err := judgeListingAnswer(method, sent, resp, t.maxResponseBytes)
		if err != nil || answer != nil {
			o11y.NoLogDefer(resp.Body.Close)
		}
		switch {
		case err != nil:
			return nil, err
		case answer != nil && method == mcpversions.MethodServerDiscover:
			// Not kept: the SDK falls back to initialize, whose answer decides.
			return nil, answer
		case answer != nil:
			return nil, t.refuse(&UpstreamListingRefusalError{Cause: answer, Response: nil, Answered: true})
		}
	}
	return resp, nil
}

// listingRequestMethod is the method of a listing request, empty for anything else, and whether it is owed a reply.
func listingRequestMethod(body []byte) (string, bool) {
	msg, _ := jsonrpc.DecodeMessage(body)
	if request, ok := msg.(*jsonrpc.Request); ok {
		return request.Method, request.ID.IsValid()
	}
	return "", false
}

// judgeListingAnswer reads a listing's answer as a forwarded request's; a body found fine is put back.
func judgeListingAnswer(method string, sent http.Header, resp *http.Response, maxBytes int64) (*UpstreamAnswerError, error) {
	status := resp.StatusCode
	success := status >= 200 && status < 300
	switch method {
	case mcpversions.MethodInitialize, mcpversions.MethodToolsList:
	case mcpversions.MethodServerDiscover:
		// The SDK falls back to initialize from a discover refused with an error status.
		if !success {
			return nil, nil
		}
	default:
		return nil, nil
	}
	if status == http.StatusTooManyRequests || status >= http.StatusInternalServerError {
		// Decided by the status; the body may hold tools the caller may not see.
		data := map[string]any{"upstream_status": status}
		if ct := resp.Header.Get("Content-Type"); ct != "" {
			data["upstream_content_type"] = ct
		}
		return &UpstreamAnswerError{StatusCode: status, Header: resp.Header.Clone(), Data: data, Cause: nil}, nil
	}
	if (success && isEventStream(resp.Header)) || (!success && status != http.StatusNotFound && status != http.StatusMethodNotAllowed) ||
		(status == http.StatusNotFound && sent.Get(McpSessionIDHeader) != "") {
		return nil, nil
	}

	body, answer, err := readJSONRPCBody(resp.Body, maxBytes)
	if err != nil && !errors.Is(err, ErrUndecodableJSONRPCBody) {
		return nil, fmt.Errorf("read upstream listing response: %w", err)
	}
	if notMCPAnswer(status, sent, body, answer, err) {
		return newUpstreamAnswerError(resp, body, &NotMCPResponseError{StatusCode: status}), nil
	}
	o11y.NoLogDefer(resp.Body.Close)
	resp.Body = io.NopCloser(bytes.NewReader(body))
	return nil, nil
}
