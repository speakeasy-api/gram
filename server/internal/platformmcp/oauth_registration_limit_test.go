package platformmcp

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/ratelimit"
	"github.com/speakeasy-api/gram/server/internal/requestip"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/usersessions/dcr"
)

const limitTestRegistrationBody = `{"client_name":"test client","redirect_uris":["http://127.0.0.1:3000/callback"],"token_endpoint_auth_method":"none"}`

// newRegistrationLimiter builds the client registration limiter the way the
// server does, so it addresses the same Redis buckets as every other
// registration endpoint's limiter.
func newRegistrationLimiter(t *testing.T) *ratelimit.Limiter {
	t.Helper()
	redisClient, err := platformMCPInfra.NewRedisClient(t, 0)
	require.NoError(t, err)
	return ratelimit.NewEntryPoints(redisClient, testenv.NewMeterProvider(t), testenv.NewLogger(t)).ClientRegistration
}

// limitTestCallers hands out caller addresses so parallel tests sharing
// Redis never share a bucket.
var limitTestCallers atomic.Uint32

// nextCaller returns a caller address in 198.18.0.0/15 no other test uses.
func nextCaller(t *testing.T) netip.Addr {
	t.Helper()
	n := limitTestCallers.Add(1)
	require.Less(t, n, uint32(1<<17))
	return netip.AddrFrom4([4]byte{198, 18 + byte(n>>16), byte(n >> 8), byte(n)})
}

// newLimitedRegistrationTestOAuthHTTP builds an authorization server whose
// registration limiter is injected through its config, as the server does.
func newLimitedRegistrationTestOAuthHTTP(t *testing.T, mode dcr.Mode, limiter *ratelimit.Limiter) (*OAuthHTTP, *testOAuthTelemetry) {
	t.Helper()
	telemetry := &testOAuthTelemetry{}
	config := newTestOAuthHTTPConfig(t)
	config.Telemetry = telemetry
	config.RegistrationLimiter = limiter
	service, err := NewOAuthHTTP(config)
	require.NoError(t, err)
	service.dcrAdmissionMode = mode
	return service, telemetry
}

func callerContext(t *testing.T, caller netip.Addr) context.Context {
	t.Helper()
	return requestip.WithContext(t.Context(), requestip.Result{Addr: caller, Source: requestip.SourceHeader})
}

func serveLimitedRegistration(t *testing.T, service *OAuthHTTP, caller netip.Addr, body io.Reader) *httptest.ResponseRecorder {
	t.Helper()
	request := httptest.NewRequestWithContext(callerContext(t, caller), http.MethodPost, "/platform-mcp/register", body)
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	service.RegisterHandler().ServeHTTP(response, request)
	return response
}

// resultHeader returns the headers the response was sent with.
func resultHeader(t *testing.T, recorder *httptest.ResponseRecorder) http.Header {
	t.Helper()
	result := recorder.Result()
	require.NoError(t, result.Body.Close())
	return result.Header
}

func TestOAuthHTTPRegisterRateLimitsCallerAddress(t *testing.T) {
	t.Parallel()

	service, telemetry := newLimitedRegistrationTestOAuthHTTP(t, dcr.ModeEnabled, newRegistrationLimiter(t))
	caller := nextCaller(t)

	for i := range ratelimit.ClientRegistrationRate.Burst {
		response := serveLimitedRegistration(t, service, caller, strings.NewReader(limitTestRegistrationBody))
		require.Equal(t, http.StatusCreated, response.Code, "registration %d: %s", i, response.Body.String())
	}

	telemetry.registrations = nil
	response := serveLimitedRegistration(t, service, caller, unreadBody{t: t})

	require.Equal(t, http.StatusTooManyRequests, response.Code)
	requireOAuthErrorCode(t, response, "temporarily_unavailable")
	header := resultHeader(t, response)
	require.Equal(t, "close", header.Get("Connection"))
	retryAfter, err := strconv.Atoi(header.Get("Retry-After"))
	require.NoError(t, err)
	require.Positive(t, retryAfter)
	require.Equal(t, []ClientRegistration{{Outcome: dcr.OutcomeRateLimited, Reason: dcr.ReasonNone, AuthMethod: ""}}, telemetry.registrations)

	other := serveLimitedRegistration(t, service, nextCaller(t), strings.NewReader(limitTestRegistrationBody))
	require.Equal(t, http.StatusCreated, other.Code, other.Body.String())
}

func TestOAuthHTTPRegisterSharesTheClientRegistrationBucket(t *testing.T) {
	t.Parallel()

	service, _ := newLimitedRegistrationTestOAuthHTTP(t, dcr.ModeEnabled, newRegistrationLimiter(t))
	otherEndpoint := newRegistrationLimiter(t)
	caller := nextCaller(t)

	for range ratelimit.ClientRegistrationRate.Burst - 1 {
		_, err := otherEndpoint.Check(callerContext(t, caller))
		require.NoError(t, err)
	}
	response := serveLimitedRegistration(t, service, caller, strings.NewReader(limitTestRegistrationBody))
	require.Equal(t, http.StatusCreated, response.Code, response.Body.String())

	_, err := otherEndpoint.Check(callerContext(t, caller))
	limited, ok := errors.AsType[*ratelimit.LimitedError](err)
	require.True(t, ok, "the other endpoint must see the registration this one charged: %v", err)
	require.Equal(t, ratelimit.ClientRegistrationName, limited.Name)

	response = serveLimitedRegistration(t, service, caller, unreadBody{t: t})
	require.Equal(t, http.StatusTooManyRequests, response.Code)
}

func TestOAuthHTTPRegisterDisabledRefusalIsNotCharged(t *testing.T) {
	t.Parallel()

	limiter := newRegistrationLimiter(t)
	service, _ := newLimitedRegistrationTestOAuthHTTP(t, dcr.ModeDisabled, limiter)
	caller := nextCaller(t)

	for range ratelimit.ClientRegistrationRate.Burst + 1 {
		response := serveLimitedRegistration(t, service, caller, unreadBody{t: t})
		require.Equal(t, http.StatusForbidden, response.Code)
	}
	_, err := limiter.Check(callerContext(t, caller))
	require.NoError(t, err)
}

func TestOAuthHTTPRegisterWithoutLimiterAllowsEveryRequest(t *testing.T) {
	t.Parallel()

	service, _ := newLimitedRegistrationTestOAuthHTTP(t, dcr.ModeEnabled, nil)
	caller := nextCaller(t)

	for range ratelimit.ClientRegistrationRate.Burst + 1 {
		response := serveLimitedRegistration(t, service, caller, strings.NewReader(limitTestRegistrationBody))
		require.Equal(t, http.StatusCreated, response.Code, response.Body.String())
	}
}
