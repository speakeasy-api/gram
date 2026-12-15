package mcp_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/requestip"
)

// TestHandleRegister_RateLimitedPerCallerAddress pins that one caller address
// can register at most the burst of ratelimit.ClientRegistrationRate clients
// at once. A refusal carries Retry-After and does not touch other addresses.
func TestHandleRegister_RateLimitedPerCallerAddress(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestMCPService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	issuerID := createUserSessionIssuer(t, ctx, ti.conn, *authCtx.ProjectID)
	slug := "dcr-limit-" + uuid.NewString()[:8]
	createRemoteMcpEndpoint(t, ctx, ti.conn, *authCtx.ProjectID, "https://upstream.invalid/mcp", slug, "public", issuerID)

	registerFrom := func(callerCtx context.Context) (*httptest.ResponseRecorder, error) {
		req := newRegisterRequest(t, slug, dcrPublicClientBody)
		req = req.WithContext(context.WithValue(callerCtx, chi.RouteCtxKey, chi.RouteContext(req.Context())))
		w := httptest.NewRecorder()
		return w, ti.service.HandleRegister(w, req)
	}
	fromAddr := func(addr netip.Addr) context.Context {
		return requestip.WithContext(t.Context(), requestip.Result{Addr: addr, Source: requestip.SourceHeader})
	}
	requireRegistered := func(w *httptest.ResponseRecorder, err error) {
		require.NoError(t, err)
		require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	}
	requireLimited := func(w *httptest.ResponseRecorder, err error) {
		var shareable *oops.ShareableError
		require.ErrorAs(t, err, &shareable)
		require.Equal(t, oops.CodeRateLimitExceeded, shareable.Code)
		require.NotEmpty(t, w.Header().Get("Retry-After"))
	}

	caller := randomCallerAddr(t)
	for range 30 {
		requireRegistered(registerFrom(fromAddr(caller)))
	}
	requireLimited(registerFrom(fromAddr(caller)))

	// Another address in the same /64 shares the bucket.
	sibling := caller.As16()
	sibling[15] ^= 0xff
	requireLimited(registerFrom(fromAddr(netip.AddrFrom16(sibling))))

	// Another address has its own bucket.
	requireRegistered(registerFrom(fromAddr(randomCallerAddr(t))))
}
