package geminivault

import (
	"net/http"
	"net/url"
	"path"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestExportAndDownloadPathsStayUnderPrefix(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name           string
		value          string
		expectRejected bool
	}{
		{name: "parent dot segment", value: "..", expectRejected: true},
		{name: "dot segment with slash", value: "../other", expectRejected: true},
		{name: "current dot segment", value: ".", expectRejected: true},
		{name: "percent encoded dot segment", value: "%2e%2e", expectRejected: true},
		{name: "empty", value: "", expectRejected: true},
		{name: "slash", value: "dir/file", expectRejected: false},
		{name: "query delimiter", value: "id?alt=other", expectRejected: false},
		{name: "fragment delimiter", value: "id#frag", expectRejected: false},
	}

	for _, tc := range cases {
		t.Run("GetExport/"+tc.name, func(t *testing.T) {
			t.Parallel()
			var captured atomic.Pointer[url.URL]
			client := testClient(t, func(w http.ResponseWriter, r *http.Request) {
				u := *r.URL
				captured.Store(&u)
				_, _ = w.Write([]byte(`{"id":"exp-1","status":"COMPLETED"}`))
			})
			_, err := client.GetExport(t.Context(), tc.value)
			reqURL := captured.Load()
			if tc.expectRejected {
				require.Error(t, err)
				require.Nil(t, reqURL)
				return
			}
			require.NoError(t, err)
			require.NotNil(t, reqURL)
			escaped := reqURL.EscapedPath()
			require.True(t, strings.HasPrefix(escaped, "/v1/matters/"))
			parts := strings.Split(strings.TrimPrefix(escaped, "/"), "/")
			require.Len(t, parts, 5)
			require.Empty(t, reqURL.RawQuery)
			require.Empty(t, reqURL.Fragment)
			require.True(t, strings.HasPrefix(path.Clean(reqURL.Path), "/v1/matters/"))
		})

		t.Run("Download/object/"+tc.name, func(t *testing.T) {
			t.Parallel()
			var captured atomic.Pointer[url.URL]
			client := testClient(t, func(w http.ResponseWriter, r *http.Request) {
				u := *r.URL
				captured.Store(&u)
				_, _ = w.Write([]byte("ok"))
			})
			_, err := client.Download(t.Context(), File{BucketName: "bucket-1", ObjectName: tc.value})
			reqURL := captured.Load()
			if tc.expectRejected {
				require.Error(t, err)
				require.Nil(t, reqURL)
				return
			}
			require.NoError(t, err)
			require.NotNil(t, reqURL)
			escaped := reqURL.EscapedPath()
			require.True(t, strings.HasPrefix(escaped, "/storage/v1/b/bucket-1/o/"))
			parts := strings.Split(strings.TrimPrefix(escaped, "/"), "/")
			require.Len(t, parts, 6)
			require.Equal(t, "alt=media", reqURL.RawQuery)
			require.Empty(t, reqURL.Fragment)
			require.True(t, strings.HasPrefix(path.Clean(reqURL.Path), "/storage/v1/b/bucket-1/o/"))
		})
	}
}
