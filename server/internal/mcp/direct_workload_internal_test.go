package mcp

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/dev-idp/pkg/devidptest"
	"github.com/speakeasy-api/gram/server/internal/oauthtest"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/ratelimit"
)

func TestDirectInferenceBoundsUnsignedRouting(t *testing.T) {
	t.Parallel()
	issuer := devidptest.Launch(t, devidptest.LaunchOpts{EnableWorkOS: false, Key: nil, TLS: true})
	s := new(Service)
	var err error
	s.serverURL, err = url.Parse("https://service.example")
	require.NoError(t, err)
	s.workloadGrant = new(workloadGrant)
	var scopes []string
	s.directIssuers = newWorkloadIssuerAdmission(nil, func(_ context.Context, key string) (ratelimit.Result, error) {
		scopes = append(scopes, key)
		return ratelimit.Result{Allowed: false, Remaining: 0, RetryAfter: 3 * time.Second}, nil
	})
	for range 2 {
		audience := s.serverURL.String() + "/chat/completions?project_id=" + uuid.NewString()
		token := oauthtest.MintWorkloadAssertion(t, issuer, "JWT", oauthtest.WorkloadClaims(issuer, "runtime", audience))
		w := httptest.NewRecorder()
		var handled bool
		ratelimit.WithRetryAfterHeader(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
			_, handled, err = s.AuthorizeWorkloadInference(r.Context(), token)
		})).ServeHTTP(w, httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/chat/completions", nil))
		require.True(t, handled)
		require.ErrorIs(t, err, errWorkloadIssuerLookupRateLimited)
		failure, ok := errors.AsType[*oops.ShareableError](err)
		require.True(t, ok)
		require.Equal(t, oops.CodeRateLimitExceeded, failure.Code)
		require.Equal(t, "3", w.Header().Get("Retry-After"))
	}
	require.Len(t, scopes, 2)
	require.Equal(t, scopes[0], scopes[1])
}
