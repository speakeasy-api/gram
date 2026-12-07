package okta

import (
	"net/http"
	"net/url"
	"path"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestAppEndpointsStayUnderAppsPrefix(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name           string
		appID          string
		expectRejected bool
	}{
		{name: "parent dot segment", appID: "..", expectRejected: true},
		{name: "current dot segment", appID: ".", expectRejected: true},
		{name: "slash", appID: "app/extra", expectRejected: true},
		{name: "percent encoded dot segment", appID: "%2e%2e", expectRejected: true},
		{name: "empty", appID: "", expectRejected: true},
		{name: "query delimiter", appID: "0oa1?admin=true", expectRejected: false},
		{name: "fragment delimiter", appID: "0oa1#frag", expectRejected: false},
	}

	for _, tc := range cases {
		t.Run("GetApp/"+tc.name, func(t *testing.T) {
			t.Parallel()
			tcClient := newDefaultTestClient(t)
			var captured atomic.Pointer[url.URL]
			baseTransport := tcClient.client.httpClient.Transport
			tcClient.client.httpClient.Transport = reviewTransport(func(r *http.Request) (*http.Response, error) {
				if strings.HasPrefix(r.URL.Path, "/oauth2/") {
					return baseTransport.RoundTrip(r)
				}
				u := *r.URL
				captured.Store(&u)
				return reviewResponse(http.StatusOK, `{"id":"0oa1","label":"App","status":"ACTIVE"}`), nil
			})

			_, err := tcClient.client.GetApp(t.Context(), tc.appID)
			reqURL := captured.Load()
			if tc.expectRejected {
				require.Error(t, err)
				require.Nil(t, reqURL)
				return
			}
			require.NoError(t, err)
			require.NotNil(t, reqURL)
			escaped := reqURL.EscapedPath()
			require.True(t, strings.HasPrefix(escaped, "/api/v1/apps/"))
			parts := strings.Split(strings.TrimPrefix(escaped, "/"), "/")
			require.Len(t, parts, 4)
			require.Empty(t, reqURL.RawQuery)
			require.Empty(t, reqURL.Fragment)
			require.True(t, strings.HasPrefix(path.Clean(reqURL.Path), "/api/v1/apps/"))
		})

		t.Run("ListAppUsers/"+tc.name, func(t *testing.T) {
			t.Parallel()
			tcClient := newDefaultTestClient(t)
			var captured atomic.Pointer[url.URL]
			baseTransport := tcClient.client.httpClient.Transport
			tcClient.client.httpClient.Transport = reviewTransport(func(r *http.Request) (*http.Response, error) {
				if strings.HasPrefix(r.URL.Path, "/oauth2/") {
					return baseTransport.RoundTrip(r)
				}
				u := *r.URL
				captured.Store(&u)
				return reviewResponse(http.StatusOK, `[]`), nil
			})

			_, err := tcClient.client.ListAppUsers(t.Context(), ListAppUsersRequest{AppID: tc.appID})
			reqURL := captured.Load()
			if tc.expectRejected {
				require.Error(t, err)
				require.Nil(t, reqURL)
				return
			}
			require.NoError(t, err)
			require.NotNil(t, reqURL)
			escaped := reqURL.EscapedPath()
			require.True(t, strings.HasPrefix(escaped, "/api/v1/apps/"))
			require.True(t, strings.HasSuffix(escaped, "/users"))
			parts := strings.Split(strings.TrimPrefix(escaped, "/"), "/")
			require.Len(t, parts, 5)
			require.Empty(t, reqURL.RawQuery)
			require.Empty(t, reqURL.Fragment)
			require.True(t, strings.HasPrefix(path.Clean(reqURL.Path), "/api/v1/apps/"))
		})

		t.Run("ListAppGroups/"+tc.name, func(t *testing.T) {
			t.Parallel()
			tcClient := newDefaultTestClient(t)
			var captured atomic.Pointer[url.URL]
			baseTransport := tcClient.client.httpClient.Transport
			tcClient.client.httpClient.Transport = reviewTransport(func(r *http.Request) (*http.Response, error) {
				if strings.HasPrefix(r.URL.Path, "/oauth2/") {
					return baseTransport.RoundTrip(r)
				}
				u := *r.URL
				captured.Store(&u)
				return reviewResponse(http.StatusOK, `[]`), nil
			})

			_, err := tcClient.client.ListAppGroups(t.Context(), ListAppGroupsRequest{AppID: tc.appID})
			reqURL := captured.Load()
			if tc.expectRejected {
				require.Error(t, err)
				require.Nil(t, reqURL)
				return
			}
			require.NoError(t, err)
			require.NotNil(t, reqURL)
			escaped := reqURL.EscapedPath()
			require.True(t, strings.HasPrefix(escaped, "/api/v1/apps/"))
			require.True(t, strings.HasSuffix(escaped, "/groups"))
			parts := strings.Split(strings.TrimPrefix(escaped, "/"), "/")
			require.Len(t, parts, 5)
			require.Empty(t, reqURL.RawQuery)
			require.Empty(t, reqURL.Fragment)
			require.True(t, strings.HasPrefix(path.Clean(reqURL.Path), "/api/v1/apps/"))
		})
	}
}
