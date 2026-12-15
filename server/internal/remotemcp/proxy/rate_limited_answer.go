package proxy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"go.opentelemetry.io/otel/trace"

	"github.com/speakeasy-api/gram/server/internal/constants"
)

// maxUpstreamReasonRunes bounds the upstream's own words echoed in a rate-limited answer.
const maxUpstreamReasonRunes = 200

// maxRetryAfterWait bounds a wait derived from an HTTP-date; a later date is left to the raw header.
const maxRetryAfterWait = 365 * 24 * time.Hour

// rateLimitedAnswerStatus is the HTTP status of the app's answer to a rate-limited request.
// SDK clients only read a JSON-RPC error on a 2xx: on the upstream's 429 the TypeScript SDK
// shows the whole error envelope as raw text. The upstream's 429 is still what metrics, traces
// and the connection log record. A gateway calling a member keeps the 429 ([Proxy.KeepRateLimitStatus]).
const rateLimitedAnswerStatus = http.StatusOK

// rateLimitedAnswer reports whether a 429 carries no MCP message the app could read: an
// empty or undecodable body that is not a JSON-RPC error with no id. body, msg and readErr
// are what [readJSONRPCBody] returned.
func rateLimitedAnswer(status int, body []byte, msg jsonrpc.Message, readErr error) bool {
	if status != http.StatusTooManyRequests || msg != nil {
		return false
	}
	if readErr != nil && !errors.Is(readErr, ErrUndecodableJSONRPCBody) {
		return false
	}
	_, mcpError := uncorrelatedJSONRPCError(body)
	return !mcpError
}

// newRateLimitedAnswer is a 429 that failed the request, with a short, cleaned excerpt of its body.
func newRateLimitedAnswer(resp *http.Response, body []byte) *UpstreamAnswerError {
	data := map[string]any{"upstream_status": resp.StatusCode}
	if ct := resp.Header.Get("Content-Type"); ct != "" {
		data["upstream_content_type"] = ct
	}
	if reason := upstreamReason(resp.Header.Get("Content-Type"), body); reason != "" {
		data["upstream_reason"] = reason
	}
	return &UpstreamAnswerError{StatusCode: resp.StatusCode, Header: resp.Header.Clone(), Data: data, Cause: nil}
}

// writeRateLimitedAnswer answers the app's request with a JSON-RPC error that keeps the
// server's rate-limit headers and its session id, so the app can tell it to wait.
func (p *Proxy) writeRateLimitedAnswer(ctx context.Context, w http.ResponseWriter, span trace.Span, id jsonrpc.ID, answer *UpstreamAnswerError) int64 {
	w.Header().Set(constants.HeaderProxiedResponse, "1")
	for name, values := range answer.Header {
		if isRateLimitHeader(name) || strings.EqualFold(name, McpSessionIDHeader) {
			w.Header()[name] = append([]string(nil), values...)
		}
	}
	data := make(map[string]any, len(answer.Data)+1)
	for k, v := range answer.Data {
		data[k] = v
	}
	seconds, ok := retryAfterSeconds(answer.Header.Get("Retry-After"), time.Now())
	if ok {
		data["retry_after_seconds"] = seconds
	}
	return p.writeRejectionStatus(ctx, w, span, id, &RejectError{Code: RejectCodeInternalError, Message: rateLimitedMessage(seconds, ok), Data: data}, p.rateLimitedStatus())
}

// rateLimitedStatus is the HTTP status of the app's answer to a rate-limited request.
func (p *Proxy) rateLimitedStatus() int {
	if p.KeepRateLimitStatus {
		return http.StatusTooManyRequests
	}
	return rateLimitedAnswerStatus
}

// isRateLimitHeader reports whether a response header tells the app when to retry: Retry-After,
// and the RateLimit and X-RateLimit families.
func isRateLimitHeader(name string) bool {
	lower := strings.ToLower(name)
	return lower == "retry-after" || strings.HasPrefix(lower, "ratelimit") || strings.HasPrefix(lower, "x-ratelimit")
}

// rateLimitedMessage is what the app is told about a 429, with the wait when it is known.
func rateLimitedMessage(seconds int64, known bool) string {
	switch {
	case !known || seconds <= 0:
		return "The server is rate limiting requests. Try again shortly."
	case seconds == 1:
		return "The server is rate limiting requests. Try again in 1 second."
	default:
		return fmt.Sprintf("The server is rate limiting requests. Try again in %d seconds.", seconds)
	}
}

// retryAfterSeconds reads a Retry-After value as delay-seconds or an IMF-fixdate (RFC 9110
// section 10.2.3), as whole seconds from now; a date already past is zero. Obsolete date
// formats and dates more than [maxRetryAfterWait] away give no value.
func retryAfterSeconds(value string, now time.Time) (int64, bool) {
	value = strings.TrimSpace(value)
	if value == "" {
		return 0, false
	}
	if strings.Trim(value, "0123456789") == "" {
		seconds, err := strconv.ParseInt(value, 10, 64)
		if err != nil {
			return 0, false
		}
		return seconds, true
	}
	at, err := time.Parse(http.TimeFormat, value)
	if err != nil {
		return 0, false
	}
	wait := at.Sub(now)
	if wait <= 0 {
		return 0, true
	}
	if wait > maxRetryAfterWait {
		return 0, false
	}
	return int64(math.Ceil(wait.Seconds())), true
}

// upstreamReason is the first line of a plain-text body, without control characters and cut
// to [maxUpstreamReasonRunes]; empty for a declared type other than text/plain, and for markup,
// JSON or a body that is not UTF-8.
func upstreamReason(contentType string, body []byte) string {
	if contentType != "" {
		mediaType, _, err := mime.ParseMediaType(contentType)
		if err != nil || mediaType != "text/plain" {
			return ""
		}
	}
	if !utf8.Valid(body) || json.Valid(body) {
		return ""
	}
	line := string(body)
	if i := strings.IndexAny(line, "\r\n"); i >= 0 {
		line = line[:i]
	}
	line = strings.TrimSpace(line)
	if line == "" || strings.HasPrefix(line, "<") {
		return ""
	}
	cleaned := make([]rune, 0, len(line))
	space := false
	for _, r := range line {
		if !unicode.IsPrint(r) || unicode.IsSpace(r) {
			if space {
				continue
			}
			space = true
			r = ' '
		} else {
			space = false
		}
		cleaned = append(cleaned, r)
	}
	if len(cleaned) > maxUpstreamReasonRunes {
		cleaned = append(cleaned[:maxUpstreamReasonRunes-1], '…')
	}
	return strings.TrimSpace(string(cleaned))
}
