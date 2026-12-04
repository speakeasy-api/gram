package workos_test

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"path"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/guardian"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/thirdparty/workos"
)

func TestRoleURLsStayUnderAuthorizationPrefix(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name           string
		orgID          string
		roleSlug       string
		expectRejected bool
	}{
		{name: "orgID parent dot segment", orgID: "..", roleSlug: "member", expectRejected: true},
		{name: "orgID dot segment with slash", orgID: "../other", roleSlug: "member", expectRejected: true},
		{name: "orgID current dot segment", orgID: ".", roleSlug: "member", expectRejected: true},
		{name: "orgID percent encoded dot segment", orgID: "%2e%2e", roleSlug: "member", expectRejected: true},
		{name: "orgID empty", orgID: "", roleSlug: "member", expectRejected: true},
		{name: "orgID slash", orgID: "org_1/extra", roleSlug: "member", expectRejected: false},
		{name: "orgID query delimiter", orgID: "org_1?admin=true", roleSlug: "member", expectRejected: false},
		{name: "orgID fragment delimiter", orgID: "org_1#frag", roleSlug: "member", expectRejected: false},
		{name: "roleSlug parent dot segment", orgID: "org_1", roleSlug: "..", expectRejected: true},
		{name: "roleSlug dot segment with slash", orgID: "org_1", roleSlug: "../other", expectRejected: true},
		{name: "roleSlug current dot segment", orgID: "org_1", roleSlug: ".", expectRejected: true},
		{name: "roleSlug percent encoded dot segment", orgID: "org_1", roleSlug: "%2e%2e", expectRejected: true},
		{name: "roleSlug empty", orgID: "org_1", roleSlug: "", expectRejected: true},
		{name: "roleSlug slash", orgID: "org_1", roleSlug: "role/extra", expectRejected: false},
		{name: "roleSlug query delimiter", orgID: "org_1", roleSlug: "role?admin=true", expectRejected: false},
		{name: "roleSlug fragment delimiter", orgID: "org_1", roleSlug: "role#frag", expectRejected: false},
	}

	assertRoleRequest := func(t *testing.T, expectRejected bool, reqURL *url.URL, err error, wantSuffix string, wantSegments int) {
		t.Helper()
		if expectRejected {
			require.Error(t, err)
			require.Nil(t, reqURL, "rejected input must not send an outbound request")
			return
		}
		require.NoError(t, err)
		require.NotNil(t, reqURL)
		escaped := reqURL.EscapedPath()
		require.True(t, strings.HasPrefix(escaped, "/authorization/organizations/"), "escaped path %q must stay under /authorization/organizations/", escaped)
		if wantSuffix != "" {
			require.True(t, strings.HasSuffix(escaped, wantSuffix), "escaped path %q must end with %q", escaped, wantSuffix)
		}
		parts := strings.Split(strings.TrimPrefix(escaped, "/"), "/")
		require.Len(t, parts, wantSegments, "escaped path %q must have %d segments", escaped, wantSegments)
		require.Empty(t, reqURL.RawQuery, "segment must not inject query string")
		require.Empty(t, reqURL.Fragment, "segment must not inject fragment")
		cleaned := path.Clean(reqURL.Path)
		require.True(t, strings.HasPrefix(cleaned, "/authorization/organizations/"), "cleaned path %q must stay under /authorization/organizations/", cleaned)
	}

	for _, tc := range cases {
		t.Run("CreateRole/"+tc.name, func(t *testing.T) {
			t.Parallel()
			if tc.orgID == "org_1" {
				return
			}
			var captured atomic.Pointer[url.URL]
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				u := *r.URL
				captured.Store(&u)
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"id":"role_1","slug":"member"}`))
			}))
			t.Cleanup(srv.Close)

			policy, err := guardian.NewUnsafePolicy(testenv.NewTracerProvider(t), nil)
			require.NoError(t, err)
			client := workos.NewClient(policy, "sk_test", workos.ClientOpts{Endpoint: srv.URL})

			_, err = client.CreateRole(t.Context(), tc.orgID, workos.CreateRoleOpts{Name: "Member", Slug: "member"})
			assertRoleRequest(t, tc.expectRejected, captured.Load(), err, "/roles", 4)
		})

		t.Run("UpdateRole/"+tc.name, func(t *testing.T) {
			t.Parallel()
			var captured atomic.Pointer[url.URL]
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				u := *r.URL
				captured.Store(&u)
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"id":"role_1","slug":"member"}`))
			}))
			t.Cleanup(srv.Close)

			policy, err := guardian.NewUnsafePolicy(testenv.NewTracerProvider(t), nil)
			require.NoError(t, err)
			client := workos.NewClient(policy, "sk_test", workos.ClientOpts{Endpoint: srv.URL})

			_, err = client.UpdateRole(t.Context(), tc.orgID, tc.roleSlug, workos.UpdateRoleOpts{Name: new("Updated")})
			assertRoleRequest(t, tc.expectRejected, captured.Load(), err, "", 5)
		})

		t.Run("DeleteRole/"+tc.name, func(t *testing.T) {
			t.Parallel()
			var captured atomic.Pointer[url.URL]
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				u := *r.URL
				captured.Store(&u)
				w.WriteHeader(http.StatusNoContent)
			}))
			t.Cleanup(srv.Close)

			policy, err := guardian.NewUnsafePolicy(testenv.NewTracerProvider(t), nil)
			require.NoError(t, err)
			client := workos.NewClient(policy, "sk_test", workos.ClientOpts{Endpoint: srv.URL})

			err = client.DeleteRole(t.Context(), tc.orgID, tc.roleSlug)
			assertRoleRequest(t, tc.expectRejected, captured.Load(), err, "", 5)
		})
	}
}
