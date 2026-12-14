package proxy

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
)

// forEachSSEEvent scans an SSE stream from r, calling fn once per event with
// three views of the event:
//
//   - rawEvent: the event's bytes as received, including SSE framing and the
//     terminating blank-line separator. Callers that relay the upstream
//     stream verbatim write these bytes to the client unchanged.
//   - data: the event's concatenated "data:" field values, joined with "\n"
//     when the event carried multiple data: lines. The caller decodes this
//     as the event's payload (e.g. a JSON-RPC message).
//   - nonData: all other lines from the event ("event:", "id:", "retry:",
//     comment lines starting with ":") in their original order, each
//     terminated with "\n". Callers that need to re-emit the event with a
//     mutated payload pair this with [formatSSEEventWithData] so the
//     non-data fields survive the swap.
//
// maxEventBytes bounds the accepted size of a single event. If an event's
// raw bytes or concatenated data payload exceeds this, [ErrBodyTooLarge] is
// returned. This mirrors the buffered-body cap applied to non-streamed JSON
// bodies — each SSE event is an independent allocation bounded by the same
// rule.
//
// If an event ends without a trailing blank line (abrupt stream close), any
// pending buffered event is emitted before return.
func forEachSSEEvent(r io.Reader, maxEventBytes int64, fn func(rawEvent []byte, data []byte, nonData []byte) error) error {
	scanner := bufio.NewScanner(r)
	// Initial + max line buffer sizes. Max is set to maxEventBytes+1 so a
	// single oversized line (i.e. one gigantic data: value) trips the
	// scanner and we can surface ErrBodyTooLarge.
	scanner.Buffer(make([]byte, 0, 64*1024), int(maxEventBytes+1))

	var (
		eventBuf   bytes.Buffer // raw event bytes as received, for verbatim relay
		dataBuf    bytes.Buffer // concatenated data: fields for parsing
		nonDataBuf bytes.Buffer // non-data lines (event:, id:, retry:, comments), for re-emission with a mutated payload
	)

	emit := func() error {
		defer func() {
			eventBuf.Reset()
			dataBuf.Reset()
			nonDataBuf.Reset()
		}()
		if eventBuf.Len() == 0 {
			return nil
		}
		if err := fn(eventBuf.Bytes(), dataBuf.Bytes(), nonDataBuf.Bytes()); err != nil {
			return err
		}
		return nil
	}

	for scanner.Scan() {
		line := scanner.Bytes()

		// Early overflow check on the raw event buffer. The scanner caps
		// single-line size; we cap total event size (sum of all lines).
		if int64(eventBuf.Len())+int64(len(line))+1 > maxEventBytes {
			return ErrBodyTooLarge
		}

		eventBuf.Write(line)
		eventBuf.WriteByte('\n')

		if len(line) == 0 {
			if err := emit(); err != nil {
				return err
			}
			continue
		}

		if bytes.HasPrefix(line, []byte("data:")) {
			val := line[len("data:"):]
			if len(val) > 0 && val[0] == ' ' {
				val = val[1:]
			}
			if int64(dataBuf.Len())+int64(len(val))+1 > maxEventBytes {
				return ErrBodyTooLarge
			}
			if dataBuf.Len() > 0 {
				dataBuf.WriteByte('\n')
			}
			dataBuf.Write(val)
			continue
		}

		// Anything that isn't a data: line — event:, id:, retry:, and
		// comments (lines starting with ":") — is captured into nonDataBuf
		// so it can be re-emitted alongside a mutated payload via
		// formatSSEEventWithData. Capped against maxEventBytes alongside
		// the raw event buffer so a runaway non-data field also trips
		// ErrBodyTooLarge.
		if int64(nonDataBuf.Len())+int64(len(line))+1 > maxEventBytes {
			return ErrBodyTooLarge
		}
		nonDataBuf.Write(line)
		nonDataBuf.WriteByte('\n')
	}

	if err := scanner.Err(); err != nil {
		// bufio.Scanner returns bufio.ErrTooLong when a single line exceeds
		// the configured max. Surface as ErrBodyTooLarge for a consistent
		// caller signal.
		if errors.Is(err, bufio.ErrTooLong) {
			return ErrBodyTooLarge
		}
		return fmt.Errorf("scan sse stream: %w", &upstreamReadError{err: err})
	}

	// Flush any event that was left open because the stream ended without a
	// terminating blank line.
	return emit()
}

// sseEventHasID reports whether an event's non-data lines, as produced by
// [forEachSSEEvent], set a non-empty event id, the value a client resumes
// from with Last-Event-ID. An "id" field with no value, written "id" or
// "id:", clears the client's last event id instead, so it does not count.
func sseEventHasID(nonData []byte) bool {
	for line := range bytes.Lines(nonData) {
		value, ok := bytes.CutPrefix(bytes.TrimRight(line, "\n"), []byte("id:"))
		if !ok {
			continue
		}
		// The SSE format strips a single leading space from a field value.
		value = bytes.TrimPrefix(value, []byte(" "))
		if len(value) > 0 {
			return true
		}
	}
	return false
}

// formatSSEEventWithData rebuilds an SSE event by combining the original
// non-data lines from an upstream event (event:, id:, retry:, comments —
// each terminated with "\n", as produced by [forEachSSEEvent]) with a
// replacement payload that becomes the event's single "data:" field. The
// result has the form:
//
//	<nonData>data: <payload>\n\n
//
// payload must not contain literal newlines; the proxy only re-emits
// mutated events for JSON-RPC messages, whose marshaled bytes encode
// newlines as "\n" escape sequences inside strings. The terminating blank
// line is appended unconditionally so the event is well-framed even when
// nonData is empty.
func formatSSEEventWithData(nonData []byte, payload []byte) []byte {
	out := make([]byte, 0, len(nonData)+len(payload)+8)
	out = append(out, nonData...)
	out = append(out, "data: "...)
	out = append(out, payload...)
	out = append(out, '\n', '\n')
	return out
}

// isEventStream reports whether the given response headers indicate an MCP
// Streamable HTTP SSE response. Per MCP spec § Sending Messages to the Server
// (step 5), the upstream chooses between application/json and
// text/event-stream at response time.
func isEventStream(header http.Header) bool {
	ct := header.Get("Content-Type")
	if ct == "" {
		return false
	}
	// Header may include parameters like "text/event-stream; charset=utf-8".
	if idx := strings.Index(ct, ";"); idx >= 0 {
		ct = ct[:idx]
	}
	return strings.EqualFold(strings.TrimSpace(ct), "text/event-stream")
}
