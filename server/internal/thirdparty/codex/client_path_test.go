package codex

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"path"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestDownloadLogPathStaysUnderLogsPrefix(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name           string
		logID          string
		expectRejected bool
	}{
		{name: "parent dot segment", logID: "..", expectRejected: true},
		{name: "current dot segment", logID: ".", expectRejected: true},
		{name: "slash", logID: "eclf_1/extra", expectRejected: true},
		{name: "percent encoded dot segment", logID: "%2e%2e", expectRejected: true},
		{name: "empty", logID: "", expectRejected: true},
		{name: "query delimiter", logID: "eclf_1?admin=true", expectRejected: false},
		{name: "fragment delimiter", logID: "eclf_1#frag", expectRejected: false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			var captured atomic.Pointer[url.URL]
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				u := *r.URL
				captured.Store(&u)
				_, _ = w.Write([]byte(`{"ok":true}`))
			}))
			t.Cleanup(srv.Close)

			client := New(testGuardianPolicy(t), "org-123", WithBaseURL(srv.URL), WithAPIKey("codex-key"))
			_, err := client.DownloadLog(t.Context(), tc.logID)
			reqURL := captured.Load()
			if tc.expectRejected {
				require.Error(t, err)
				require.Nil(t, reqURL, "rejected log id must not send an outbound request")
				return
			}
			require.NoError(t, err)
			require.NotNil(t, reqURL)
			escaped := reqURL.EscapedPath()
			require.True(t, strings.HasPrefix(escaped, "/organizations/org-123/logs/"), "escaped path %q must stay under /organizations/org-123/logs/", escaped)
			parts := strings.Split(strings.TrimPrefix(escaped, "/"), "/")
			require.Len(t, parts, 4)
			require.Empty(t, reqURL.RawQuery)
			require.Empty(t, reqURL.Fragment)
			cleaned := path.Clean(reqURL.Path)
			require.True(t, strings.HasPrefix(cleaned, "/organizations/org-123/logs/"))
		})
	}
}
