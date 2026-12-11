package proxy

import (
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/mcp/mcpversions"
)

// A 404 is judged against the headers that reached the server, which a configured session header can add to.
func TestJudgeListingAnswer_404ReadsTheHeadersSent(t *testing.T) {
	t.Parallel()

	answer := func(sent http.Header) *UpstreamAnswerError {
		resp := &http.Response{StatusCode: http.StatusNotFound, Header: http.Header{"Content-Type": {"text/html"}}, Body: io.NopCloser(strings.NewReader("<html></html>"))}
		judged, err := judgeListingAnswer(mcpversions.MethodInitialize, sent, resp, 1<<20)
		require.NoError(t, err)
		return judged
	}
	require.NotNil(t, answer(http.Header{}), "a session-less 404 page is not MCP")
	require.Nil(t, answer(http.Header{McpSessionIDHeader: {"expired"}}), "a 404 to a request with a session is a lost session")
}

type readSpy struct{ reads int }

func (r *readSpy) Read([]byte) (int, error) { r.reads++; return 0, io.ErrUnexpectedEOF }

// A 429, a 5xx and a lost session are judged from the headers, without waiting on the body.
func TestJudgeListingAnswer_StatusOnlyAnswersLeaveTheBodyUnread(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		status int
		sent   http.Header
		judged bool
	}{
		{status: http.StatusServiceUnavailable, sent: http.Header{}, judged: true},
		{status: http.StatusTooManyRequests, sent: http.Header{}, judged: true},
		{status: http.StatusNotFound, sent: http.Header{McpSessionIDHeader: {"expired"}}, judged: false},
	} {
		spy := &readSpy{}
		resp := &http.Response{StatusCode: tc.status, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(spy)}
		answer, err := judgeListingAnswer(mcpversions.MethodToolsList, tc.sent, resp, 1<<20)
		require.NoError(t, err)
		require.Zero(t, spy.reads, "status %d", tc.status)
		if !tc.judged {
			require.Nil(t, answer)
			continue
		}
		require.NotNil(t, answer)
		require.NotContains(t, answer.Data, "upstream_body", "the listing's body is not handed to the app")
	}
}

func TestListingAnswerStatus(t *testing.T) {
	t.Parallel()

	call, err := jsonrpc.MakeID(float64(7))
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, listingAnswerStatus(http.StatusNotFound, call))
	require.Equal(t, http.StatusOK, listingAnswerStatus(http.StatusOK, call))
	require.Equal(t, http.StatusServiceUnavailable, listingAnswerStatus(http.StatusServiceUnavailable, call))
	require.Equal(t, http.StatusTooManyRequests, listingAnswerStatus(http.StatusTooManyRequests, jsonrpc.ID{}))
	require.Equal(t, http.StatusBadRequest, listingAnswerStatus(http.StatusOK, jsonrpc.ID{}), "a notification is refused with a 4xx")
}
