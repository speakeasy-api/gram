package openrouter

import (
	"net/http"
	"net/url"
	urlpath "path"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestContextWindowResolverPathStaysUnderModelsPrefix(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name           string
		modelID        string
		expectRejected bool
	}{
		{name: "parent dot segment author", modelID: "../keys", expectRejected: true},
		{name: "parent dot segment slug", modelID: "openai/..", expectRejected: true},
		{name: "double parent dot segments", modelID: "../..", expectRejected: true},
		{name: "current dot segment author", modelID: "./gpt", expectRejected: true},
		{name: "percent encoded dot segment author", modelID: "%2e%2e/gpt", expectRejected: true},
		{name: "percent encoded dot segment slug", modelID: "openai/%2e%2e", expectRejected: true},
		{name: "nested slash in slug", modelID: "openai/gpt/extra", expectRejected: false},
		{name: "query delimiter in slug", modelID: "openai/gpt?admin=true", expectRejected: false},
		{name: "fragment delimiter in slug", modelID: "openai/gpt#frag", expectRejected: false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			var captured atomic.Pointer[url.URL]
			r := newTestResolver(t, http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				u := *req.URL
				captured.Store(&u)
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"data":{"endpoints":[{"provider_name":"A","context_length":128000}]}}`))
			}))

			_, err := r.fetchMin(t.Context(), tc.modelID)
			reqURL := captured.Load()
			if tc.expectRejected {
				require.Error(t, err)
				require.Nil(t, reqURL, "rejected model id must not send an outbound request")
				return
			}
			require.NoError(t, err)
			require.NotNil(t, reqURL)
			escaped := reqURL.EscapedPath()
			require.True(t, strings.HasPrefix(escaped, "/v1/models/"), "escaped path %q must stay under /v1/models/", escaped)
			require.True(t, strings.HasSuffix(escaped, "/endpoints"), "escaped path %q must end with /endpoints", escaped)
			parts := strings.Split(strings.TrimPrefix(escaped, "/"), "/")
			require.Len(t, parts, 5)
			require.Empty(t, reqURL.RawQuery)
			require.Empty(t, reqURL.Fragment)
			cleaned := urlpath.Clean(reqURL.Path)
			require.True(t, strings.HasPrefix(cleaned, "/v1/models/"))
		})
	}
}
