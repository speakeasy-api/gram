package authn

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/ratelimit"
	"github.com/speakeasy-api/gram/server/internal/requestip"
	"github.com/speakeasy-api/gram/server/internal/testenv"
)

const limitTestRegistrationBody = `{"client_name":"Test client","redirect_uris":["https://client.example.com/callback"],"token_endpoint_auth_method":"none"}`

func registrationCallerContext(t *testing.T, caller string) context.Context {
	t.Helper()
	return requestip.WithContext(t.Context(), requestip.Result{Addr: netip.MustParseAddr(caller), Source: requestip.SourceHeader})
}

// unreadBody fails the test if the handler reads the request body.
type unreadBody struct{ t *testing.T }

func (b unreadBody) Read([]byte) (int, error) {
	b.t.Error("the registration request body was read")
	return 0, io.EOF
}

func (f *oauthFixture) registerFrom(t *testing.T, caller string) *httptest.ResponseRecorder {
	t.Helper()
	return f.registerBodyFrom(t, caller, strings.NewReader(limitTestRegistrationBody))
}

func (f *oauthFixture) registerBodyFrom(t *testing.T, caller string, body io.Reader) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequestWithContext(registrationCallerContext(t, caller), http.MethodPost, testOrigin+"/channels/oauth/register", body)
	req.Header.Set("Content-Type", "application/json")
	res := httptest.NewRecorder()
	f.mux.ServeHTTP(res, req)
	return res
}

// resultHeader returns the headers the response was sent with.
func resultHeader(t *testing.T, recorder *httptest.ResponseRecorder) http.Header {
	t.Helper()
	result := recorder.Result()
	require.NoError(t, result.Body.Close())
	return result.Header
}

func TestRegistrationRateLimit(t *testing.T) {
	t.Parallel()
	pgContainer, clone, err := testenv.NewTestPostgres(t.Context())
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, pgContainer.Terminate(context.Background())) })
	redisContainer, newRedis, err := testenv.NewTestRedis(t.Context())
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, redisContainer.Terminate(context.Background())) })

	// newLimiter builds the limiter the way the server does, so it shares
	// buckets with every other registration endpoint's limiter.
	newLimiter := func(t *testing.T) *ratelimit.Limiter {
		t.Helper()
		client, err := newRedis(t, 0)
		require.NoError(t, err)
		return ratelimit.NewEntryPoints(client, testenv.NewMeterProvider(t), testenv.NewLogger(t)).ClientRegistration
	}
	fixture := func(t *testing.T, limiter *ratelimit.Limiter) *oauthFixture {
		t.Helper()
		db, err := clone(t, "channels_registration_limit")
		require.NoError(t, err)
		return newOAuthFixture(t, db, func(c *Config) { c.RegistrationLimiter = limiter })
	}

	t.Run("refuses a caller over budget with 429 and Retry-After", func(t *testing.T) {
		t.Parallel()
		f := fixture(t, newLimiter(t))
		for i := range ratelimit.ClientRegistrationRate.Burst {
			res := f.registerFrom(t, "198.51.100.10")
			require.Equal(t, http.StatusCreated, res.Code, "registration %d: %s", i, res.Body.String())
		}

		res := f.registerBodyFrom(t, "198.51.100.10", unreadBody{t: t})
		require.Equal(t, http.StatusTooManyRequests, res.Code)
		header := resultHeader(t, res)
		require.Equal(t, "close", header.Get("Connection"))
		var body map[string]string
		require.NoError(t, json.Unmarshal(res.Body.Bytes(), &body))
		require.Equal(t, map[string]string{"error": "temporarily_unavailable"}, body)
		retryAfter, err := strconv.Atoi(header.Get("Retry-After"))
		require.NoError(t, err)
		require.Positive(t, retryAfter)
		require.Equal(t, "no-store", header.Get("Cache-Control"))

		require.Equal(t, http.StatusCreated, f.registerFrom(t, "198.51.100.11").Code)
	})

	t.Run("shares the bucket with other registration endpoints", func(t *testing.T) {
		t.Parallel()
		f := fixture(t, newLimiter(t))
		otherEndpoint := newLimiter(t)
		ctx := registrationCallerContext(t, "198.51.100.20")
		for range ratelimit.ClientRegistrationRate.Burst - 1 {
			_, err := otherEndpoint.Check(ctx)
			require.NoError(t, err)
		}
		require.Equal(t, http.StatusCreated, f.registerFrom(t, "198.51.100.20").Code)

		_, err := otherEndpoint.Check(ctx)
		limited, ok := errors.AsType[*ratelimit.LimitedError](err)
		require.True(t, ok, "the other endpoint must see the registration this one charged: %v", err)
		require.Equal(t, ratelimit.ClientRegistrationName, limited.Name)
		require.Equal(t, http.StatusTooManyRequests, f.registerFrom(t, "198.51.100.20").Code)
	})

	t.Run("allows every request without a limiter", func(t *testing.T) {
		t.Parallel()
		f := fixture(t, nil)
		for range ratelimit.ClientRegistrationRate.Burst + 1 {
			res := f.registerFrom(t, "198.51.100.30")
			require.Equal(t, http.StatusCreated, res.Code, res.Body.String())
		}
	})
}
