package proxy

import (
	"net/http"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/stretchr/testify/require"
)

func TestRetryAfterSeconds(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	for _, tc := range []struct {
		value   string
		seconds int64
		ok      bool
	}{
		{value: "", ok: false},
		{value: "0", seconds: 0, ok: true},
		{value: " 120 ", seconds: 120, ok: true},
		{value: "-1", ok: false},
		{value: "+5", ok: false},
		{value: "99999999999999999999", ok: false},
		{value: "1.5", ok: false},
		{value: "soon", ok: false},
		{value: now.Add(90 * time.Second).Format(http.TimeFormat), seconds: 90, ok: true},
		{value: now.Add(1500 * time.Millisecond).Format(http.TimeFormat), seconds: 1, ok: true},
		{value: now.Add(-time.Hour).Format(http.TimeFormat), seconds: 0, ok: true},
		{value: now.Add(90 * time.Second).Format(time.RFC850), ok: false},
		{value: now.Add(90 * time.Second).Format(time.ANSIC), ok: false},
		{value: now.AddDate(44, 0, 0).Format(http.TimeFormat), ok: false},
		{value: now.AddDate(300, 0, 0).Format(http.TimeFormat), ok: false},
		{value: now.Add(maxRetryAfterWait).Format(http.TimeFormat), seconds: int64(maxRetryAfterWait / time.Second), ok: true},
	} {
		seconds, ok := retryAfterSeconds(tc.value, now)
		require.Equal(t, tc.ok, ok, tc.value)
		require.Equal(t, tc.seconds, seconds, tc.value)
	}
}

func TestRateLimitedMessage(t *testing.T) {
	t.Parallel()

	require.Equal(t, "The server is rate limiting requests. Try again shortly.", rateLimitedMessage(0, false))
	require.Equal(t, "The server is rate limiting requests. Try again shortly.", rateLimitedMessage(0, true))
	require.Equal(t, "The server is rate limiting requests. Try again in 1 second.", rateLimitedMessage(1, true))
	require.Equal(t, "The server is rate limiting requests. Try again in 30 seconds.", rateLimitedMessage(30, true))
}

func TestUpstreamReason(t *testing.T) {
	t.Parallel()

	require.Equal(t, "rate limit exceeded", upstreamReason("", []byte("  rate limit exceeded \r\nsecond line")))
	require.Equal(t, "a b c", upstreamReason("", []byte("a\tb\x00\x1b c")))
	require.Empty(t, upstreamReason("", nil))
	require.Empty(t, upstreamReason("", []byte("<html><body>busy</body></html>")))
	require.Empty(t, upstreamReason("", []byte(`{"error":"busy"}`)))
	require.Empty(t, upstreamReason("", []byte(`"quota exceeded"`)))
	require.Empty(t, upstreamReason("", []byte(`null`)))
	require.Empty(t, upstreamReason("", []byte(`[1]`)))
	require.Empty(t, upstreamReason("", []byte{0xff, 0xfe, 'x'}))

	require.Empty(t, upstreamReason("", []byte("\nsecond line")), "a blank first line gives nothing")
	require.Equal(t, "busy", upstreamReason("", []byte("busy\rsecond line")))
	require.Equal(t, "busy", upstreamReason("text/plain; charset=utf-8", []byte("busy")))
	require.Equal(t, "busy", upstreamReason("TEXT/PLAIN", []byte("busy")))
	require.Empty(t, upstreamReason("text/html", []byte("busy <b>now</b>")))
	require.Empty(t, upstreamReason("application/problem+json", []byte(`{"detail":"quota exceeded"`)))
	require.Empty(t, upstreamReason("not a media type;;", []byte("busy")))

	exact := strings.Repeat("x", maxUpstreamReasonRunes)
	require.Equal(t, exact, upstreamReason("", []byte(exact)))
	long := upstreamReason("", []byte(strings.Repeat("é", maxUpstreamReasonRunes+50)))
	require.Equal(t, strings.Repeat("é", maxUpstreamReasonRunes-1)+"…", long)
	require.Equal(t, maxUpstreamReasonRunes, utf8.RuneCountInString(long))
}

func TestRateLimitedAnswer(t *testing.T) {
	t.Parallel()

	body := []byte("rate limit exceeded")
	_, _, undecodable := readJSONRPCBody(strings.NewReader(string(body)), 1<<20)
	require.True(t, rateLimitedAnswer(http.StatusTooManyRequests, body, nil, undecodable))
	require.True(t, rateLimitedAnswer(http.StatusTooManyRequests, nil, nil, nil), "an empty 429")
	require.False(t, rateLimitedAnswer(http.StatusServiceUnavailable, body, nil, undecodable))
	require.False(t, rateLimitedAnswer(http.StatusOK, body, nil, undecodable))
	require.False(t, rateLimitedAnswer(http.StatusTooManyRequests, nil, nil, ErrBodyTooLarge))
	nullID := []byte(`{"jsonrpc":"2.0","id":null,"error":{"code":-32000,"message":"slow down"}}`)
	require.False(t, rateLimitedAnswer(http.StatusTooManyRequests, nullID, nil, undecodable))
}

func TestIsRateLimitHeader(t *testing.T) {
	t.Parallel()

	for _, name := range []string{"Retry-After", "RateLimit", "RateLimit-Policy", "Ratelimit-Reset", "X-RateLimit-Remaining", "X-Ratelimit-Reset"} {
		require.True(t, isRateLimitHeader(name), name)
	}
	for _, name := range []string{"Mcp-Session-Id", "Content-Type", "Set-Cookie", "WWW-Authenticate"} {
		require.False(t, isRateLimitHeader(name), name)
	}
}

func TestNewRateLimitedAnswerSkipsDeclaredNonText(t *testing.T) {
	t.Parallel()

	resp := &http.Response{StatusCode: http.StatusTooManyRequests, Header: make(http.Header)}
	resp.Header.Set("Content-Type", "application/problem+json")
	answer := newRateLimitedAnswer(resp, []byte(`{"detail":"quota exceeded"`))
	require.NotContains(t, answer.Data, "upstream_reason")
	require.Equal(t, "application/problem+json", answer.Data["upstream_content_type"])
}

func TestRateLimitedStatus(t *testing.T) {
	t.Parallel()

	require.Equal(t, http.StatusOK, (&Proxy{}).rateLimitedStatus(), "apps read a JSON-RPC error only on a 2xx")
	require.Equal(t, http.StatusTooManyRequests, (&Proxy{KeepRateLimitStatus: true}).rateLimitedStatus(), "a gateway retrying a member keeps the 429")
}
