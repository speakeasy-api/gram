package middleware

import (
	"bufio"
	"fmt"
	"net"
	"net/http"
	"slices"
	"strings"

	"github.com/speakeasy-api/gram/server/internal/constants"
)

const (
	// headerContentType names the response's media type header.
	headerContentType = "Content-Type"

	// unlabelledContentType labels a body whose handler gave it no type. A
	// browser downloads it rather than rendering it.
	unlabelledContentType = "application/octet-stream"
)

// htmlMediaTypes are the media types a handler sets on a page it means to
// render. Such a page keeps whatever Content-Security-Policy it sets itself.
var htmlMediaTypes = []string{"text/html", "application/xhtml+xml"}

// SafeResponseHeaders keeps a response from becoming an HTML page by accident.
// Every response gets X-Content-Type-Options: nosniff. A body written without
// a Content-Type is labelled application/octet-stream, so neither net/http nor
// the browser sniffs it as HTML. A response that carries a body, sets no
// Content-Security-Policy of its own, and is not labelled HTML gets
// constants.SandboxContentSecurityPolicy, so a browser that opens it as a
// document runs no script on the Speakeasy origin.
//
// It must wrap ResponseCompression and every handler: the headers are decided
// when the status is sent, which a compressing writer can defer until it has
// seen the body. The status a handler chooses is held until the first body
// write, flush, or the handler's return, which is when net/http itself sends
// it, so the default type is set only on responses that write a body. The
// headers sent are those set before the handler chose its status, as with
// net/http.
func SafeResponseHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set(constants.HeaderContentTypeOptions, "nosniff")

		writer := &safeHeadersWriter{
			ResponseWriter: w,
			http1:          r.ProtoMajor == 1,
			status:         0,
			sent:           nil,
			committed:      false,
		}
		next.ServeHTTP(writer, r)
		writer.commit(false)
	})
}

// safeHeadersWriter holds the handler's status until the response's headers
// are final, then adds the safe defaults.
type safeHeadersWriter struct {
	http.ResponseWriter

	// http1 is true when the request came over HTTP/1.x.
	http1 bool

	// status is the final status the handler chose, or 0 before it chose one.
	status int

	// sent is the header map as it stood when the handler chose its final
	// status. As with net/http, later changes other than trailers do not
	// reach the client. It is nil when no status was chosen.
	sent http.Header

	// committed is true once the status went to the wrapped writer or the
	// connection was hijacked.
	committed bool
}

func (w *safeHeadersWriter) WriteHeader(code int) {
	// Once a final status is chosen, net/http ignores every later status,
	// informational ones included.
	if w.committed || w.status != 0 {
		return
	}
	// 1xx other than 101 is informational: net/http sends it and leaves the
	// final status open.
	if code >= 100 && code < 200 && code != http.StatusSwitchingProtocols {
		w.ResponseWriter.WriteHeader(code)
		return
	}

	w.status = code
	w.sent = w.Header().Clone()
	if code == http.StatusSwitchingProtocols {
		w.commit(false)
	}
}

// commit sends the held status with the safe headers added. hasBody reports
// whether the handler is writing or flushing a body, which is when an
// unlabelled response needs a type.
func (w *safeHeadersWriter) commit(hasBody bool) {
	if w.committed {
		return
	}
	w.committed = true
	if w.status == 0 {
		w.status = http.StatusOK
	}

	header := w.Header()
	var late http.Header
	if w.sent != nil {
		late = header.Clone()
		replaceHeader(header, w.sent, func(string) bool { return true })
	}

	applySafeHeaders(header, w.status, hasBody)
	// net/http closes an HTTP/1 connection after http.MaxBytesReader cuts a
	// body off, rather than drain the rest of a slow upload before replying.
	// It learns of the cut through a method this wrapper cannot forward, so a
	// 413 asks for the close itself. HTTP/2 resets only the stream.
	if w.http1 && w.status == http.StatusRequestEntityTooLarge {
		header.Set("Connection", "close")
	}
	w.ResponseWriter.WriteHeader(w.status)

	// Trailer values set after the status still reach the client.
	if late != nil {
		replaceHeader(header, late, func(name string) bool { return isTrailer(name, w.sent) })
	}
}

// replaceHeader makes the keys of dst that match keep equal to those of src.
func replaceHeader(dst, src http.Header, keep func(string) bool) {
	for name := range dst {
		if _, ok := src[name]; !ok && keep(name) {
			delete(dst, name)
		}
	}
	for name, values := range src {
		if keep(name) {
			dst[name] = values
		}
	}
}

// isTrailer reports whether name is a trailer of a response whose headers
// are sent: either declared in its Trailer header or named with
// http.TrailerPrefix.
func isTrailer(name string, sent http.Header) bool {
	if strings.HasPrefix(name, http.TrailerPrefix) {
		return true
	}
	for _, declared := range sent.Values("Trailer") {
		for field := range strings.SplitSeq(declared, ",") {
			if http.CanonicalHeaderKey(strings.TrimSpace(field)) == name {
				return true
			}
		}
	}
	return false
}

// applySafeHeaders adds the default type and sandbox policy to a response with
// the given status. Statuses that carry no body are left alone: a 304 in
// particular refreshes the headers of the cached response it revalidates.
func applySafeHeaders(header http.Header, status int, hasBody bool) {
	if status < http.StatusOK || status == http.StatusNoContent || status == http.StatusNotModified {
		return
	}

	if hasBody && header.Get(headerContentType) == "" {
		header.Set(headerContentType, unlabelledContentType)
	}
	if header.Get(constants.HeaderContentSecurityPolicy) != "" || isHTMLContentType(header.Get(headerContentType)) {
		return
	}
	header.Set(constants.HeaderContentSecurityPolicy, constants.SandboxContentSecurityPolicy)
}

func isHTMLContentType(contentType string) bool {
	mediaType, _, _ := strings.Cut(contentType, ";")
	mediaType = strings.ToLower(strings.TrimSpace(mediaType))
	return slices.Contains(htmlMediaTypes, mediaType)
}

func (w *safeHeadersWriter) Write(p []byte) (int, error) {
	w.commit(true)
	n, err := w.ResponseWriter.Write(p)
	if err != nil {
		return n, fmt.Errorf("safeHeadersWriter.Write: %w", err)
	}
	return n, nil
}

// Flush is forwarded explicitly so streaming handlers behind this middleware
// keep working: embedding http.ResponseWriter hides the wrapped writer's Flush
// from type asserts. A flush sends the headers, so it commits them first.
func (w *safeHeadersWriter) Flush() {
	_ = w.FlushError()
}

// FlushError is the form of Flush that http.ResponseController prefers.
func (w *safeHeadersWriter) FlushError() error {
	w.commit(true)
	if err := http.NewResponseController(w.ResponseWriter).Flush(); err != nil {
		return fmt.Errorf("flush response: %w", err)
	}
	return nil
}

// Hijack hands the connection to the handler. A status the handler already
// chose goes to the wrapped writer first, which net/http sends before it
// hands over the connection. With no status chosen, nothing is sent, so the
// handler writes its own response.
func (w *safeHeadersWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	// Follow the same unwrap chain as ResponseController before sending a
	// pending status. An unsupported hijack must leave a fallback body free
	// to receive the default media type on its first write.
	for writer := w.ResponseWriter; ; {
		switch target := writer.(type) {
		case http.Hijacker:
			if w.status != 0 {
				w.commit(false)
			}
			conn, rw, err := target.Hijack()
			if err != nil {
				return nil, nil, fmt.Errorf("hijack connection: %w", err)
			}
			w.committed = true
			return conn, rw, nil
		case interface{ Unwrap() http.ResponseWriter }:
			writer = target.Unwrap()
		default:
			return nil, nil, fmt.Errorf("hijack connection: %w", http.ErrNotSupported)
		}
	}
}

// Unwrap lets http.ResponseController reach the underlying writer.
func (w *safeHeadersWriter) Unwrap() http.ResponseWriter {
	return w.ResponseWriter
}
