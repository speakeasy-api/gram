package middleware

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"net/textproto"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/constants"
)

// clientWait bounds how long a test waits on a real server's response.
const clientWait = 10 * time.Second

// htmlLookingBody is markup that net/http's sniffer would label text/html.
const htmlLookingBody = "<html><body><script>alert(document.cookie)</script></body></html>"

func serveSafe(t *testing.T, handler http.HandlerFunc) *httptest.ResponseRecorder {
	t.Helper()

	rec := httptest.NewRecorder()
	SafeResponseHeaders(handler).ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", nil))
	return rec
}

func TestSafeResponseHeadersLabelsUnlabelledBody(t *testing.T) {
	t.Parallel()

	rec := serveSafe(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, htmlLookingBody)
	})

	require.Equal(t, http.StatusOK, rec.Code)
	require.Equal(t, "application/octet-stream", rec.Header().Get("Content-Type"))
	require.Equal(t, "nosniff", rec.Header().Get("X-Content-Type-Options"))
	require.Equal(t, constants.SandboxContentSecurityPolicy, rec.Header().Get(constants.HeaderContentSecurityPolicy))
	require.Equal(t, htmlLookingBody, rec.Body.String())
}

func TestSafeResponseHeadersLabelsBodyAfterExplicitStatus(t *testing.T) {
	t.Parallel()

	rec := serveSafe(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, htmlLookingBody)
	})

	require.Equal(t, http.StatusBadRequest, rec.Code)
	require.Equal(t, "application/octet-stream", rec.Header().Get("Content-Type"))
	require.Equal(t, constants.SandboxContentSecurityPolicy, rec.Header().Get(constants.HeaderContentSecurityPolicy))
}

func TestSafeResponseHeadersKeepsHandlerTypeAndSandboxesIt(t *testing.T) {
	t.Parallel()

	rec := serveSafe(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"ok":true}`)
	})

	require.Equal(t, "application/json", rec.Header().Get("Content-Type"))
	require.Equal(t, "nosniff", rec.Header().Get("X-Content-Type-Options"))
	require.Equal(t, constants.SandboxContentSecurityPolicy, rec.Header().Get(constants.HeaderContentSecurityPolicy))
}

func TestSafeResponseHeadersLeavesHTMLPagePolicyToHandler(t *testing.T) {
	t.Parallel()

	for _, contentType := range []string{"text/html; charset=utf-8", "TEXT/HTML", "application/xhtml+xml"} {
		t.Run(contentType, func(t *testing.T) {
			t.Parallel()

			rec := serveSafe(t, func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", contentType)
				_, _ = io.WriteString(w, htmlLookingBody)
			})

			require.Equal(t, contentType, rec.Header().Get("Content-Type"))
			require.Equal(t, "nosniff", rec.Header().Get("X-Content-Type-Options"))
			require.Empty(t, rec.Header().Values(constants.HeaderContentSecurityPolicy))
		})
	}
}

func TestSafeResponseHeadersKeepsHandlerPolicy(t *testing.T) {
	t.Parallel()

	const ownPolicy = "default-src 'none'; style-src 'unsafe-inline'; sandbox"
	rec := serveSafe(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		w.Header().Set(constants.HeaderContentSecurityPolicy, ownPolicy)
		_, _ = w.Write([]byte{0x89, 'P', 'N', 'G'})
	})

	require.Equal(t, []string{ownPolicy}, rec.Header().Values(constants.HeaderContentSecurityPolicy))
}

func TestSafeResponseHeadersLeavesBodilessResponsesUnlabelled(t *testing.T) {
	t.Parallel()

	for _, status := range []int{http.StatusNoContent, http.StatusNotModified} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			t.Parallel()

			rec := serveSafe(t, func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(status)
			})

			require.Equal(t, status, rec.Code)
			require.Equal(t, "nosniff", rec.Header().Get("X-Content-Type-Options"))
			require.Empty(t, rec.Header().Get("Content-Type"))
			require.Empty(t, rec.Header().Values(constants.HeaderContentSecurityPolicy))
		})
	}
}

func TestSafeResponseHeadersDoesNotLabelEmptyRedirect(t *testing.T) {
	t.Parallel()

	rec := serveSafe(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Location", "https://example.com/next")
		w.WriteHeader(http.StatusFound)
	})

	require.Equal(t, http.StatusFound, rec.Code)
	require.Empty(t, rec.Header().Get("Content-Type"))
	require.Equal(t, constants.SandboxContentSecurityPolicy, rec.Header().Get(constants.HeaderContentSecurityPolicy))
}

func TestSafeResponseHeadersPassesInformationalStatus(t *testing.T) {
	t.Parallel()

	var statuses []int
	server := httptest.NewServer(SafeResponseHeaders(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Link", "</style.css>; rel=preload; as=style")
		w.WriteHeader(http.StatusEarlyHints)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{}`)
	})))
	t.Cleanup(server.Close)

	request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, server.URL, nil)
	require.NoError(t, err)
	request = request.WithContext(httptrace.WithClientTrace(request.Context(), &httptrace.ClientTrace{
		Got1xxResponse: func(code int, _ textproto.MIMEHeader) error {
			statuses = append(statuses, code)
			return nil
		},
	}))

	response, err := server.Client().Do(request)
	require.NoError(t, err)
	t.Cleanup(func() { _ = response.Body.Close() })

	require.Equal(t, []int{http.StatusEarlyHints}, statuses)
	require.Equal(t, http.StatusOK, response.StatusCode)
	require.Equal(t, "application/json", response.Header.Get("Content-Type"))
}

func TestSafeResponseHeadersStreamsFlushedEvents(t *testing.T) {
	t.Parallel()

	release := make(chan struct{})
	server := httptest.NewServer(SafeResponseHeaders(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: first\n\n")
		// The client reads the event before release closes, so it can only
		// arrive through this flush.
		_ = http.NewResponseController(w).Flush()
		<-release
	})))
	t.Cleanup(server.Close)
	t.Cleanup(func() { close(release) })

	// The deadline covers the headers and the first event, so a lost flush
	// fails the test instead of blocking it until release closes.
	ctx, cancel := context.WithTimeout(t.Context(), clientWait)
	t.Cleanup(cancel)
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, server.URL, nil)
	require.NoError(t, err)
	response, err := server.Client().Do(request)
	require.NoError(t, err)
	t.Cleanup(func() { _ = response.Body.Close() })

	require.Equal(t, "text/event-stream", response.Header.Get("Content-Type"))
	line, err := bufio.NewReader(response.Body).ReadString('\n')
	require.NoError(t, err)
	require.Equal(t, "data: first\n", line)
}

func TestSafeResponseHeadersAllowsHijack(t *testing.T) {
	t.Parallel()

	server := httptest.NewServer(SafeResponseHeaders(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		conn, rw, err := http.NewResponseController(w).Hijack()
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		defer func() { _ = conn.Close() }()
		_, _ = rw.WriteString("HTTP/1.1 200 OK\r\nContent-Length: 8\r\nConnection: close\r\n\r\nhijacked")
		_ = rw.Flush()
	})))
	t.Cleanup(server.Close)

	request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, server.URL, nil)
	require.NoError(t, err)
	response, err := server.Client().Do(request)
	require.NoError(t, err)
	t.Cleanup(func() { _ = response.Body.Close() })

	body, err := io.ReadAll(response.Body)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, response.StatusCode)
	require.Equal(t, "hijacked", string(body))
}

// getWithInformational sends a GET to handler through a real server and
// returns the final response and the informational statuses before it. The
// caller closes the response body.
func getWithInformational(t *testing.T, handler http.HandlerFunc) (*http.Response, []int) {
	t.Helper()

	server := httptest.NewServer(SafeResponseHeaders(handler))
	t.Cleanup(server.Close)

	var statuses []int
	ctx, cancel := context.WithTimeout(t.Context(), clientWait)
	t.Cleanup(cancel)
	ctx = httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
		Got1xxResponse: func(code int, _ textproto.MIMEHeader) error {
			statuses = append(statuses, code)
			return nil
		},
	})
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, server.URL, nil)
	require.NoError(t, err)
	response, err := server.Client().Do(request)
	require.NoError(t, err)
	return response, statuses
}

func TestSafeResponseHeadersIgnoresChangesAfterStatus(t *testing.T) {
	t.Parallel()

	response, statuses := getWithInformational(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.Header().Set("Content-Type", "text/html")
		w.WriteHeader(http.StatusEarlyHints)
		_, _ = io.WriteString(w, htmlLookingBody)
	})
	defer func() { _ = response.Body.Close() }()

	require.Empty(t, statuses)
	require.Equal(t, http.StatusOK, response.StatusCode)
	require.Equal(t, "application/octet-stream", response.Header.Get("Content-Type"))
	require.Equal(t, constants.SandboxContentSecurityPolicy, response.Header.Get(constants.HeaderContentSecurityPolicy))
}

func TestSafeResponseHeadersSendsTrailersSetAfterStatus(t *testing.T) {
	t.Parallel()

	response, _ := getWithInformational(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		w.Header().Set("Trailer", "X-Checksum")
		w.WriteHeader(http.StatusOK)
		w.Header().Set("X-Checksum", "declared")
		w.Header().Set(http.TrailerPrefix+"X-Late", "undeclared")
		_, _ = io.WriteString(w, "body")
	})
	defer func() { _ = response.Body.Close() }()

	body, err := io.ReadAll(response.Body)
	require.NoError(t, err)
	require.Equal(t, "body", string(body))
	require.Empty(t, response.Header.Get("X-Checksum"))
	require.Equal(t, "declared", response.Trailer.Get("X-Checksum"))
	require.Equal(t, "undeclared", response.Trailer.Get("X-Late"))
}

// net/http closes an HTTP/1 connection once http.MaxBytesReader cuts a body
// off, instead of reading the rest of the upload before it replies. The 413
// must not wait for a client that has stopped sending.
func TestSafeResponseHeadersAnswersOversizedUploadWithoutDraining(t *testing.T) {
	t.Parallel()

	const limit = 1024
	server := httptest.NewServer(SafeResponseHeaders(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, err := io.ReadAll(http.MaxBytesReader(w, r.Body, limit))
		if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
			http.Error(w, "request body too large", http.StatusRequestEntityTooLarge)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})))
	t.Cleanup(server.Close)
	// Runs first, so a handler still draining the upload cannot hold up Close.
	t.Cleanup(server.CloseClientConnections)

	// A chunked upload that sends just over the limit, then stalls.
	upload, uploader := io.Pipe()
	t.Cleanup(func() { _ = uploader.Close() })
	go func() { _, _ = uploader.Write(bytes.Repeat([]byte("x"), limit+1)) }()

	ctx, cancel := context.WithTimeout(t.Context(), clientWait)
	t.Cleanup(cancel)
	// The transport waits for the body it is sending, so the deadline must
	// end the upload too.
	context.AfterFunc(ctx, func() { _ = uploader.CloseWithError(ctx.Err()) })
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, server.URL, upload)
	require.NoError(t, err)
	response, err := server.Client().Do(request)
	require.NoError(t, err)
	t.Cleanup(func() { _ = response.Body.Close() })

	require.Equal(t, http.StatusRequestEntityTooLarge, response.StatusCode)
	require.True(t, response.Close)
}

// net/http sends a status the handler chose before it hands over the
// connection, so a handler that hijacks after WriteHeader still answers.
func TestSafeResponseHeadersSendsChosenStatusBeforeHijack(t *testing.T) {
	t.Parallel()

	hijackErr := make(chan error, 1)
	response, _ := getWithInformational(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("X-Test-Response", "selected")
		w.WriteHeader(http.StatusNoContent)
		conn, _, err := http.NewResponseController(w).Hijack()
		hijackErr <- err
		if err == nil {
			_ = conn.Close()
		}
	})
	defer func() { _ = response.Body.Close() }()

	require.Equal(t, http.StatusNoContent, response.StatusCode)
	require.Equal(t, "selected", response.Header.Get("X-Test-Response"))
	require.Equal(t, "nosniff", response.Header.Get(constants.HeaderContentTypeOptions))
	select {
	case err := <-hijackErr:
		require.NoError(t, err)
	case <-time.After(clientWait):
		t.Fatal("handler did not report its hijack result")
	}
}

func TestSafeResponseHeadersKeepsFallbackBodyAfterUnsupportedHijack(t *testing.T) {
	t.Parallel()

	hijackErr := make(chan error, 1)
	server := httptest.NewUnstartedServer(SafeResponseHeaders(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _, err := http.NewResponseController(w).Hijack()
		hijackErr <- err
		_, _ = io.WriteString(w, htmlLookingBody)
	})))
	server.EnableHTTP2 = true
	server.StartTLS()
	t.Cleanup(server.Close)

	ctx, cancel := context.WithTimeout(t.Context(), clientWait)
	t.Cleanup(cancel)
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, server.URL, nil)
	require.NoError(t, err)
	response, err := server.Client().Do(request)
	require.NoError(t, err)
	defer func() { _ = response.Body.Close() }()

	require.Equal(t, 2, response.ProtoMajor)
	require.Equal(t, http.StatusBadRequest, response.StatusCode)
	require.Equal(t, "application/octet-stream", response.Header.Get("Content-Type"))
	require.Equal(t, constants.SandboxContentSecurityPolicy, response.Header.Get(constants.HeaderContentSecurityPolicy))
	body, err := io.ReadAll(response.Body)
	require.NoError(t, err)
	require.Equal(t, htmlLookingBody, string(body))
	select {
	case err := <-hijackErr:
		require.ErrorIs(t, err, http.ErrNotSupported)
	case <-ctx.Done():
		t.Fatal("handler did not report its hijack result")
	}
}
