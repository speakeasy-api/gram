package authgate_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	goahttp "goa.design/goa/v3/http"
	"goa.design/goa/v3/security"

	srvkeys "github.com/speakeasy-api/gram/server/gen/http/keys/server"
	genkeys "github.com/speakeasy-api/gram/server/gen/keys"
	"github.com/speakeasy-api/gram/server/internal/authgate"
	"github.com/speakeasy-api/gram/server/internal/middleware"
	"github.com/speakeasy-api/gram/server/internal/oops"
)

// refusingKeys is the keys service with an auth function that refuses every
// caller. Its methods are never reached.
type refusingKeys struct {
	genkeys.Service
}

func (refusingKeys) APIKeyAuth(ctx context.Context, _ string, _ *security.APIKeyScheme) (context.Context, error) {
	return ctx, oops.C(oops.CodeUnauthorized)
}

// mountKeys mounts the generated keys server the way keys.Attach does.
func mountKeys(t *testing.T, gated bool) http.Handler {
	t.Helper()
	mux := goahttp.NewMuxer()
	if gated {
		gate, err := authgate.New(mux)
		require.NoError(t, err)
		mux.Use(gate)
	}
	endpoints := genkeys.NewEndpoints(refusingKeys{})
	endpoints.Use(middleware.MapErrors())
	srvkeys.Mount(mux, srvkeys.New(endpoints, mux, goahttp.RequestDecoder, goahttp.ResponseEncoder, nil, nil))
	return mux
}

func createKey(t *testing.T, h http.Handler, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/rpc/keys.create", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

// On a real generated route, the gate's 401 is the same as the one the
// route's own auth function answers once the body decodes. Without the gate,
// a body that does not decode gets a 400 that describes the payload.
func TestGateMatchesTheRoutesOwn401(t *testing.T) {
	t.Parallel()

	ungated := mountKeys(t, false)
	ownRefusal := createKey(t, ungated, `{"name": "k"}`)
	require.Equal(t, http.StatusUnauthorized, ownRefusal.Code)
	require.Equal(t, http.StatusBadRequest, createKey(t, ungated, `{}`).Code, "Goa decodes the body before auth")

	gated := mountKeys(t, true)
	for _, body := range []string{`{"name": "k"}`, `{}`, `{`, `{"name": 1}`, ""} {
		rec := createKey(t, gated, body)
		require.Equal(t, http.StatusUnauthorized, rec.Code, body)
		require.Equal(t, uniform(t, ownRefusal), uniform(t, rec), body)
	}
}
