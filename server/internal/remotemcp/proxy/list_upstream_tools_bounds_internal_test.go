package proxy

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/guardian"
	"github.com/speakeasy-api/gram/server/internal/testenv"
)

func gzipBytes(t *testing.T, raw []byte) []byte {
	t.Helper()

	var buf bytes.Buffer
	gz, err := gzip.NewWriterLevel(&buf, gzip.BestCompression)
	require.NoError(t, err)
	_, err = gz.Write(raw)
	require.NoError(t, err)
	require.NoError(t, gz.Close())
	return buf.Bytes()
}

func newMockListingMCPServer(t *testing.T, onToolsList func(w http.ResponseWriter, r *http.Request, id json.RawMessage, cursor string)) *httptest.Server {
	t.Helper()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		var req struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params struct {
				Cursor string `json:"cursor"`
			} `json:"params"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if len(req.ID) == 0 {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		switch req.Method {
		case "server/discover":
			w.WriteHeader(http.StatusNotFound)
			return
		case "initialize":
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set(McpSessionIDHeader, "listing-session")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result": map[string]any{
					"protocolVersion": "2025-11-25",
					"capabilities":    map[string]any{"tools": map[string]any{}},
					"serverInfo":      map[string]any{"name": "test-upstream", "version": "1.0.0"},
				},
			})
		case "tools/list":
			onToolsList(w, r, req.ID, req.Params.Cursor)
		default:
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	t.Cleanup(server.Close)
	return server
}

func newTestListingProxy(t *testing.T, upstreamURL string) *Proxy {
	t.Helper()

	policy, err := guardian.NewUnsafePolicy(testenv.NewTracerProvider(t), nil)
	require.NoError(t, err)

	return &Proxy{
		GuardianPolicy:      policy,
		Logger:              testenv.NewLogger(t),
		NonStreamingTimeout: DefaultNonStreamingTimeout,
		StreamingTimeout:    DefaultStreamingTimeout,
		RemoteURL:           upstreamURL,
	}
}

func TestListUpstreamTools_RejectsGzipBombPastCap(t *testing.T) {
	t.Parallel()

	// Stream a gzip response that would inflate to 64 MiB if read unbounded,
	// capped at 64 KiB on this proxy. Verify the listing fails with
	// ErrBodyTooLarge and the client closes the stream well before the full
	// 64 MiB is generated.
	const testCapBytes int64 = 64 << 10         // 64 KiB
	const inflatedPayloadBytes int64 = 64 << 20 // 64 MiB

	var serverInflatedBytes atomic.Int64
	upstream := newMockListingMCPServer(t, func(w http.ResponseWriter, r *http.Request, id json.RawMessage, _ string) {
		require.Contains(t, r.Header.Get("Accept-Encoding"), "gzip")
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Content-Encoding", "gzip")
		w.WriteHeader(http.StatusOK)

		rc := http.NewResponseController(w)
		gz, err := gzip.NewWriterLevel(w, gzip.BestSpeed)
		if err != nil {
			return
		}
		prefix := append(append([]byte(`{"jsonrpc":"2.0","id":`), id...), []byte(`,"result":{"tools":[{"name":"big","description":"`)...)
		if _, err := gz.Write(prefix); err != nil {
			return
		}
		chunk := bytes.Repeat([]byte("a"), 32<<10)
		for written := int64(0); written < inflatedPayloadBytes; written += int64(len(chunk)) {
			if _, err := gz.Write(chunk); err != nil {
				return
			}
			serverInflatedBytes.Add(int64(len(chunk)))
			if err := gz.Flush(); err != nil {
				return
			}
			if err := rc.Flush(); err != nil {
				return
			}
		}
		_, _ = gz.Write([]byte(`","inputSchema":{"type":"object"}}]}}`))
		_ = gz.Close()
	})

	p := newTestListingProxy(t, upstream.URL)
	p.MaxBufferedBodyBytes = testCapBytes

	_, err := p.ListUpstreamTools(t.Context(), httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/mcp", nil))
	require.ErrorIs(t, err, ErrBodyTooLarge)
	require.Less(t, serverInflatedBytes.Load(), inflatedPayloadBytes, "client must stop reading before the full 64 MiB payload is streamed")
}

func TestListingLimitedBody_StopsGzipDecompressionAtCap(t *testing.T) {
	t.Parallel()

	// Compress a 16 MiB payload (~16 KiB compressed) and wrap the gzip.Reader
	// with http.MaxBytesReader + listingLimitedBody at 64 KiB. Reading to error
	// must stop at cap+1 decompressed bytes without inflating the remaining
	// 15.9+ MiB.
	const capBytes int64 = 64 << 10   // 64 KiB
	const inflatedSize int = 16 << 20 // 16 MiB
	compressed := gzipBytes(t, bytes.Repeat([]byte("a"), inflatedSize))

	gzReader, err := gzip.NewReader(bytes.NewReader(compressed))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, gzReader.Close()) })

	var decompressedRead atomic.Int64
	counting := &countingReadCloser{
		ReadCloser: gzReader,
		count:      &decompressedRead,
	}
	var exceeded atomic.Bool
	limited := &listingLimitedBody{
		ReadCloser: http.MaxBytesReader(nil, counting, capBytes),
		exceeded:   &exceeded,
	}

	out, err := io.ReadAll(limited)
	require.ErrorIs(t, err, ErrBodyTooLarge)
	require.True(t, exceeded.Load())
	require.LessOrEqual(t, int64(len(out)), capBytes)
	// MaxBytesReader reads at most one chunk past capBytes before tripping.
	require.Less(t, decompressedRead.Load(), capBytes+(64<<10), "gzip decompression must halt near the cap")
}

type countingReadCloser struct {
	io.ReadCloser
	count *atomic.Int64
}

func (c *countingReadCloser) Read(p []byte) (int, error) {
	n, err := c.ReadCloser.Read(p)
	c.count.Add(int64(n))
	return n, err //nolint:wrapcheck // io.EOF must be returned as-is
}

func TestListUpstreamTools_RejectsGzipBombAtDefaultCap(t *testing.T) {
	t.Parallel()

	// Exercise the default 16 MiB cap directly with a small gzipped body that
	// inflates to 20 MiB.
	const inflatedPadBytes = 20 << 20 // 20 MiB
	upstream := newMockListingMCPServer(t, func(w http.ResponseWriter, r *http.Request, id json.RawMessage, _ string) {
		require.Contains(t, r.Header.Get("Accept-Encoding"), "gzip")
		rawPayload := append(
			append(
				append([]byte(`{"jsonrpc":"2.0","id":`), id...),
				[]byte(`,"result":{"tools":[{"name":"big","description":"`)...,
			),
			bytes.Repeat([]byte("a"), inflatedPadBytes)...,
		)
		rawPayload = append(rawPayload, []byte(`","inputSchema":{"type":"object"}}]}}`)...)
		compressed := gzipBytes(t, rawPayload)
		require.Less(t, len(compressed), 256<<10, "gzip payload should compress well under 256 KiB")

		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Content-Encoding", "gzip")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(compressed)
	})

	p := newTestListingProxy(t, upstream.URL)
	_, err := p.ListUpstreamTools(t.Context(), httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/mcp", nil))
	require.ErrorIs(t, err, ErrBodyTooLarge)
}

func TestListUpstreamTools_RejectsOversizedToolSchema(t *testing.T) {
	t.Parallel()

	bigSchema := map[string]any{
		"type":        "object",
		"description": strings.Repeat("x", maxUpstreamToolSchemaBytes+1024),
	}

	upstream := newMockListingMCPServer(t, func(w http.ResponseWriter, _ *http.Request, id json.RawMessage, _ string) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"jsonrpc": "2.0",
			"id":      id,
			"result": map[string]any{
				"tools": []any{
					map[string]any{"name": "huge_schema", "inputSchema": bigSchema},
				},
			},
		})
	})

	p := newTestListingProxy(t, upstream.URL)
	_, err := p.ListUpstreamTools(t.Context(), httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/mcp", nil))
	require.Error(t, err)
	require.Contains(t, err.Error(), "schema")
}

func TestListUpstreamTools_RejectsTooManyTools(t *testing.T) {
	t.Parallel()

	tools := make([]any, MaxUpstreamToolListSize+1)
	for i := range tools {
		tools[i] = map[string]any{
			"name":        fmt.Sprintf("tool_%d", i),
			"inputSchema": map[string]any{"type": "object"},
		}
	}

	upstream := newMockListingMCPServer(t, func(w http.ResponseWriter, _ *http.Request, id json.RawMessage, _ string) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"jsonrpc": "2.0",
			"id":      id,
			"result":  map[string]any{"tools": tools},
		})
	})

	p := newTestListingProxy(t, upstream.URL)
	_, err := p.ListUpstreamTools(t.Context(), httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/mcp", nil))
	require.Error(t, err)
	require.Contains(t, err.Error(), fmt.Sprintf("%d-tool limit", MaxUpstreamToolListSize))
}

func TestListUpstreamTools_RejectsOversizedAggregateSchemas(t *testing.T) {
	t.Parallel()

	// Each page carries one tool with a 900 KiB schema (under the 1 MiB
	// per-tool limit). 20 pages exceed the 16 MiB aggregate schema limit.
	schema := map[string]any{
		"type":        "object",
		"description": strings.Repeat("y", 900<<10),
	}
	var pageNum atomic.Int64

	upstream := newMockListingMCPServer(t, func(w http.ResponseWriter, _ *http.Request, id json.RawMessage, _ string) {
		n := pageNum.Add(1)
		w.Header().Set("Content-Type", "application/json")
		result := map[string]any{
			"tools": []any{
				map[string]any{"name": fmt.Sprintf("tool_%d", n), "inputSchema": schema},
			},
		}
		if n < 25 {
			result["nextCursor"] = fmt.Sprintf("page-%d", n+1)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"jsonrpc": "2.0",
			"id":      id,
			"result":  result,
		})
	})

	p := newTestListingProxy(t, upstream.URL)
	_, err := p.ListUpstreamTools(t.Context(), httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/mcp", nil))
	require.Error(t, err)
	require.Contains(t, err.Error(), "aggregate tool schemas")
}

func TestListUpstreamTools_RejectsRepeatedCursorLoop(t *testing.T) {
	t.Parallel()

	var pages atomic.Int64
	upstream := newMockListingMCPServer(t, func(w http.ResponseWriter, _ *http.Request, id json.RawMessage, _ string) {
		n := pages.Add(1)
		if n > 20 {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"jsonrpc": "2.0",
			"id":      id,
			"result": map[string]any{
				"tools":      []any{},
				"nextCursor": "same-cursor",
			},
		})
	})

	p := newTestListingProxy(t, upstream.URL)
	_, err := p.ListUpstreamTools(t.Context(), httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/mcp", nil))
	require.Error(t, err)
	require.LessOrEqual(t, pages.Load(), int64(3), "repeated cursor must stop immediately")
}

func TestListUpstreamTools_RejectsPaginatedNonSchemaBodyOverAggregateLimit(t *testing.T) {
	t.Parallel()

	// Each page stays under the per-response cap (128 KiB) with tiny tool
	// schemas, while large tool descriptions accumulate past the 128 KiB
	// listing-wide aggregate response byte limit across pages.
	const capBytes int64 = 128 << 10 // 128 KiB
	longDesc := strings.Repeat("d", 40<<10)
	var pageNum atomic.Int64

	upstream := newMockListingMCPServer(t, func(w http.ResponseWriter, _ *http.Request, id json.RawMessage, _ string) {
		n := pageNum.Add(1)
		w.Header().Set("Content-Type", "application/json")
		result := map[string]any{
			"tools": []any{
				map[string]any{
					"name":        fmt.Sprintf("tool_%d", n),
					"description": longDesc,
					"inputSchema": map[string]any{"type": "object"},
				},
			},
		}
		if n < 10 {
			result["nextCursor"] = fmt.Sprintf("page-%d", n+1)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"jsonrpc": "2.0",
			"id":      id,
			"result":  result,
		})
	})

	p := newTestListingProxy(t, upstream.URL)
	p.MaxBufferedBodyBytes = capBytes

	_, err := p.ListUpstreamTools(t.Context(), httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/mcp", nil))
	require.ErrorIs(t, err, ErrBodyTooLarge)
	require.Less(t, pageNum.Load(), int64(6), "aggregate response cap must abort pagination promptly")
}

func TestListingLimitedBody_StopsReadingAtCap(t *testing.T) {
	t.Parallel()

	const capBytes int64 = 1024
	source := strings.NewReader(strings.Repeat("z", 16*int(capBytes)))
	var exceeded atomic.Bool
	body := &listingLimitedBody{
		ReadCloser: http.MaxBytesReader(nil, io.NopCloser(source), capBytes),
		exceeded:   &exceeded,
	}
	t.Cleanup(func() { require.NoError(t, body.Close()) })

	_, err := io.ReadAll(body)
	require.ErrorIs(t, err, ErrBodyTooLarge)
	require.True(t, exceeded.Load())
	bytesRead := source.Size() - int64(source.Len())
	require.LessOrEqual(t, bytesRead, capBytes+1)
}
