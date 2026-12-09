package secretscanning_test

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/asn1"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"log/slog"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/metric"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	goahttp "goa.design/goa/v3/http"

	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/auth"
	"github.com/speakeasy-api/gram/server/internal/cache"
	"github.com/speakeasy-api/gram/server/internal/external"
	"github.com/speakeasy-api/gram/server/internal/keys"
	"github.com/speakeasy-api/gram/server/internal/secretscanning"
	"github.com/speakeasy-api/gram/server/internal/testenv"
)

const (
	testKeyID = "test-key-1"

	// The alert route as the external service mounts it.
	alertRoute                = "/rpc/external.receiveGitHubSecretScanningAlert"
	headerPublicKeyIdentifier = "Github-Public-Key-Identifier"
	headerPublicKeySignature  = "Github-Public-Key-Signature"
)

// alertMatch is one item of a GitHub alert body.
type alertMatch struct {
	Token  string `json:"token"`
	Type   string `json:"type"`
	URL    string `json:"url"`
	Source string `json:"source"`
}

type fakeKeySource struct {
	mu    sync.Mutex
	keys  []secretscanning.PublicKey
	err   error
	calls int
	// during runs inside each fetch, for example to move the clock.
	during func()
}

func (s *fakeKeySource) FetchPublicKeys(context.Context) ([]secretscanning.PublicKey, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls++
	if s.during != nil {
		s.during()
	}
	if s.err != nil {
		return nil, s.err
	}
	return append([]secretscanning.PublicKey(nil), s.keys...), nil
}

func (s *fakeKeySource) set(keys ...secretscanning.PublicKey) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.keys = keys
}

func (s *fakeKeySource) fail(err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.err = err
}

func (s *fakeKeySource) callCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.calls
}

type fakeRevoker struct {
	mu      sync.Mutex
	calls   [][]string
	revoke  map[string]keys.RevokedLeakedAPIKey
	failErr error
}

func (r *fakeRevoker) Revoke(_ context.Context, keyHashes []string) ([]keys.RevokedLeakedAPIKey, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, append([]string(nil), keyHashes...))
	var out []keys.RevokedLeakedAPIKey
	for _, hash := range keyHashes {
		if key, ok := r.revoke[hash]; ok {
			out = append(out, key)
			delete(r.revoke, hash)
		}
	}
	return out, r.failErr
}

type fakeEmailScheduler struct {
	mu      sync.Mutex
	inputs  []keys.LeakedAPIKeyEmail
	failErr error
}

func (s *fakeEmailScheduler) ScheduleLeakedAPIKeyEmail(_ context.Context, input keys.LeakedAPIKeyEmail) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.inputs = append(s.inputs, input)
	return s.failErr
}

func (s *fakeEmailScheduler) scheduled() []keys.LeakedAPIKeyEmail {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]keys.LeakedAPIKeyEmail(nil), s.inputs...)
}

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	n, err := b.buf.Write(p)
	return n, err //nolint:wrapcheck // test buffer
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// testClock is a settable clock shared by a verifier and the Redis server
// behind its cache, so cache TTLs and the fetch lease move with it.
type testClock struct {
	mu    sync.Mutex
	now   time.Time
	redis *miniredis.Miniredis
}

func (c *testClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *testClock) advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
	c.redis.FastForward(d)
}

// newSharedCache starts a Redis server for one test and returns a cache on it.
func newSharedCache(t *testing.T) (*miniredis.Miniredis, cache.Cache) {
	t.Helper()
	server := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: server.Addr()})
	t.Cleanup(func() { _ = client.Close() })
	return server, cache.NewRedisCacheAdapter(client)
}

// failingWrites is a shared Redis cache whose writes fail: the first
// failures of them, or all of them when failures is negative.
type failingWrites struct {
	*cache.RedisCacheAdapter
	mu       sync.Mutex
	failures int
	writes   int
}

func (f *failingWrites) Set(ctx context.Context, key string, value any, ttl time.Duration) error {
	f.mu.Lock()
	f.writes++
	fail := f.failures < 0 || f.writes <= f.failures
	f.mu.Unlock()
	if fail {
		return errors.New("redis write refused")
	}
	return f.RedisCacheAdapter.Set(ctx, key, value, ttl) //nolint:wrapcheck // test double
}

func (f *failingWrites) writeCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.writes
}

func newFailingWrites(t *testing.T, server *miniredis.Miniredis, failures int) *failingWrites {
	t.Helper()
	client := redis.NewClient(&redis.Options{Addr: server.Addr()})
	t.Cleanup(func() { _ = client.Close() })
	return &failingWrites{RedisCacheAdapter: cache.NewRedisCacheAdapter(client), mu: sync.Mutex{}, failures: failures, writes: 0}
}

func newTestVerifier(t *testing.T, logger *slog.Logger, meters metric.MeterProvider, source secretscanning.KeySource, store cache.Cache, clock *testClock) *secretscanning.Verifier {
	t.Helper()
	verifier := secretscanning.NewVerifier(logger, meters, source, store)
	secretscanning.SetClock(verifier, clock.Now)
	return verifier
}

type harness struct {
	signer   *ecdsa.PrivateKey
	source   *fakeKeySource
	revoker  *fakeRevoker
	emails   *fakeEmailScheduler
	logs     *syncBuffer
	logger   *slog.Logger
	clock    *testClock
	store    cache.Cache
	verifier *secretscanning.Verifier
	meters   *sdkmetric.MeterProvider
	metrics  *sdkmetric.ManualReader
	mux      goahttp.Muxer
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	signer, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	source := &fakeKeySource{keys: []secretscanning.PublicKey{{ID: testKeyID, Key: &signer.PublicKey}}}
	revoker := &fakeRevoker{revoke: map[string]keys.RevokedLeakedAPIKey{}}
	emails := &fakeEmailScheduler{}
	logs := &syncBuffer{}
	logger := slog.New(slog.NewJSONHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	server, store := newSharedCache(t)
	clock := &testClock{mu: sync.Mutex{}, now: time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC), redis: server}
	metrics := sdkmetric.NewManualReader()
	meters := sdkmetric.NewMeterProvider(sdkmetric.WithReader(metrics))
	t.Cleanup(func() { require.NoError(t, meters.Shutdown(context.Background())) })
	verifier := newTestVerifier(t, logger, meters, source, store, clock)
	// Requests go through the mounted Goa route, with its error mapping.
	mux := goahttp.NewMuxer()
	external.AttachWebhookHandler(mux, external.NewWebhookHandler(logger, testenv.NewTracerProvider(t), nil, nil,
		secretscanning.NewHandler(logger, verifier, revoker, emails)))
	return &harness{
		signer:   signer,
		source:   source,
		revoker:  revoker,
		emails:   emails,
		logs:     logs,
		logger:   logger,
		clock:    clock,
		store:    store,
		verifier: verifier,
		meters:   meters,
		metrics:  metrics,
		mux:      mux,
	}
}

func (h *harness) sign(t *testing.T, body []byte) string {
	t.Helper()
	digest := sha256.Sum256(body)
	sig, err := ecdsa.SignASN1(rand.Reader, h.signer, digest[:])
	require.NoError(t, err)
	return base64.StdEncoding.EncodeToString(sig)
}

func (h *harness) post(t *testing.T, body []byte, keyID, signature string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, alertRoute, bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if keyID != "" {
		req.Header.Set(headerPublicKeyIdentifier, keyID)
	}
	if signature != "" {
		req.Header.Set(headerPublicKeySignature, signature)
	}
	rec := httptest.NewRecorder()
	h.mux.ServeHTTP(rec, req)
	return rec
}

func (h *harness) postSigned(t *testing.T, body []byte) *httptest.ResponseRecorder {
	t.Helper()
	return h.post(t, body, testKeyID, h.sign(t, body))
}

func alertBody(t *testing.T, tokens ...string) []byte {
	t.Helper()
	matches := make([]alertMatch, 0, len(tokens))
	for _, token := range tokens {
		matches = append(matches, alertMatch{
			Token:  token,
			Type:   "speakeasy_api_key",
			URL:    "https://github.com/example/repo/blob/0000000/config.env",
			Source: "content",
		})
	}
	body, err := json.Marshal(matches)
	require.NoError(t, err)
	return body
}

func legacyToken() string {
	return auth.APIKeyPrefix("prod") + strings.Repeat("0123456789abcdef", 4)
}

func mintedToken(t *testing.T) string {
	t.Helper()
	token, _, _, err := auth.GenerateAPIKeyMaterial(auth.APIKeyPrefix("prod"))
	require.NoError(t, err)
	return token
}

func badChecksumToken(t *testing.T) string {
	t.Helper()
	token := mintedToken(t)
	last := byte('0')
	if token[len(token)-1] == '0' {
		last = '1'
	}
	return token[:len(token)-1] + string(last)
}

func hashOf(t *testing.T, token string) string {
	t.Helper()
	hash, err := auth.GetAPIKeyHash(token)
	require.NoError(t, err)
	return hash
}

func TestHandler_ValidSignatureIsAccepted(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	token := mintedToken(t)

	rec := h.postSigned(t, alertBody(t, token))
	require.Equal(t, http.StatusOK, rec.Code)
	require.Equal(t, [][]string{{hashOf(t, token)}}, h.revoker.calls, "a valid checksummed key is looked up by its hash")
	require.NotContains(t, h.logs.String(), token)
}

func TestHandler_BadOrMissingSignatureIsRejected(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	token := legacyToken()
	body := alertBody(t, token)
	otherBody := alertBody(t, mintedToken(t))

	cases := map[string]struct{ keyID, signature string }{
		"no headers":         {keyID: "", signature: ""},
		"no signature":       {keyID: testKeyID, signature: ""},
		"no key identifier":  {keyID: "", signature: h.sign(t, body)},
		"not base64":         {keyID: testKeyID, signature: "%%%not-base64%%%"},
		"not a signature":    {keyID: testKeyID, signature: base64.StdEncoding.EncodeToString([]byte("garbage"))},
		"signs another body": {keyID: testKeyID, signature: h.sign(t, otherBody)},
	}
	for name, tc := range cases {
		rec := h.post(t, body, tc.keyID, tc.signature)
		require.Equal(t, http.StatusUnauthorized, rec.Code, name)
	}

	// A signature from a different key pair under our key identifier.
	impostor, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	digest := sha256.Sum256(body)
	forged, err := ecdsa.SignASN1(rand.Reader, impostor, digest[:])
	require.NoError(t, err)
	rec := h.post(t, body, testKeyID, base64.StdEncoding.EncodeToString(forged))
	require.Equal(t, http.StatusUnauthorized, rec.Code)
	// The body is Goa's standard error response, not just a status.
	var errBody struct {
		Name    string `json:"name"`
		ID      string `json:"id"`
		Message string `json:"message"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &errBody))
	require.Equal(t, "unauthorized", errBody.Name)
	require.NotEmpty(t, errBody.ID)
	require.NotEmpty(t, errBody.Message)

	require.Empty(t, h.revoker.calls, "nothing is looked up before the signature checks out")
	require.NotContains(t, h.logs.String(), token)
}

func TestHandler_VerifiesTheRawBodyBytes(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	token := legacyToken()

	// Spacing and key order that json.Marshal would not reproduce.
	raw := []byte("[\n  { \"url\" : \"https://github.com/example/repo\",\n    \"token\":\"" + token + "\", \"source\":\"commit\" , \"type\":\"speakeasy_api_key\" }\n]\n")
	signature := h.sign(t, raw)

	var decoded []alertMatch
	require.NoError(t, json.Unmarshal(raw, &decoded))
	reserialized, err := json.Marshal(decoded)
	require.NoError(t, err)
	require.NotEqual(t, raw, reserialized)

	rec := h.post(t, reserialized, testKeyID, signature)
	require.Equal(t, http.StatusUnauthorized, rec.Code, "the signature covers the raw bytes, not the parsed JSON")
	require.Empty(t, h.revoker.calls)

	rec = h.post(t, raw, testKeyID, signature)
	require.Equal(t, http.StatusOK, rec.Code)
	require.Equal(t, [][]string{{hashOf(t, token)}}, h.revoker.calls)
}

func TestHandler_PublicKeysUnavailable(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.source.fail(errors.New("github is down"))

	rec := h.postSigned(t, alertBody(t, legacyToken()))
	require.Equal(t, http.StatusServiceUnavailable, rec.Code, "a retryable status when we cannot check the signature")
	require.Empty(t, h.revoker.calls)
}

func signWith(t *testing.T, key *ecdsa.PrivateKey, body []byte) string {
	t.Helper()
	digest := sha256.Sum256(body)
	sig, err := ecdsa.SignASN1(rand.Reader, key, digest[:])
	require.NoError(t, err)
	return base64.StdEncoding.EncodeToString(sig)
}

func TestVerifier_FreshKeysComeFromRedis(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	body := alertBody(t, legacyToken())
	require.Equal(t, http.StatusOK, h.postSigned(t, body).Code)
	require.Equal(t, http.StatusOK, h.postSigned(t, body).Code)
	require.Equal(t, 1, h.source.callCount(), "a fresh set is not fetched again")

	// Another pod on the same Redis uses the stored set without fetching.
	other := &fakeKeySource{}
	pod := newTestVerifier(t, h.logger, h.meters, other, h.store, h.clock)
	require.NoError(t, pod.Verify(t.Context(), testKeyID, h.sign(t, body), body))
	require.Equal(t, 0, other.callCount())

	// Once the set is an hour old, the next alert fetches.
	h.clock.advance(secretscanning.DefaultKeysMaxAge)
	require.Equal(t, http.StatusOK, h.postSigned(t, body).Code)
	require.Equal(t, 2, h.source.callCount())
}

func TestVerifier_StaleKeysAreUsedWhenAFetchFails(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	body := alertBody(t, legacyToken())
	require.Equal(t, http.StatusOK, h.postSigned(t, body).Code)

	h.source.fail(errors.New("github is down"))
	h.clock.advance(2 * secretscanning.DefaultKeysMaxAge)
	require.Equal(t, http.StatusOK, h.postSigned(t, body).Code, "a set under 24 hours old is still used")
	require.Equal(t, 2, h.source.callCount())
}

func TestVerifier_LeaseHeldByAnotherPod(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	body := alertBody(t, legacyToken())
	require.Equal(t, http.StatusOK, h.postSigned(t, body).Code)
	h.clock.advance(secretscanning.DefaultKeysMaxAge)

	// Another pod takes the lease and its fetch fails.
	other := &fakeKeySource{err: errors.New("github is down")}
	pod := newTestVerifier(t, h.logger, h.meters, other, h.store, h.clock)
	require.NoError(t, pod.Verify(t.Context(), testKeyID, h.sign(t, body), body), "the stale set covers the failed fetch")
	require.Equal(t, 1, other.callCount())

	// While the lease is held, this pod does not fetch: a known key uses the
	// stale set, and an unknown key cannot be confirmed.
	require.Equal(t, http.StatusOK, h.postSigned(t, body).Code)
	require.Equal(t, http.StatusServiceUnavailable, h.post(t, body, "test-key-unknown", h.sign(t, body)).Code)
	require.Equal(t, 1, h.source.callCount())

	// The lease expires after the refetch interval.
	h.clock.advance(secretscanning.DefaultRefetchInterval)
	require.Equal(t, http.StatusOK, h.postSigned(t, body).Code)
	require.Equal(t, 2, h.source.callCount())
}

func TestVerifier_MetricsShowFetchReasonsAndLeaseHeldRejections(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	body := alertBody(t, legacyToken())

	// No cached set: the first alert fetches.
	require.Equal(t, http.StatusOK, h.postSigned(t, body).Code)
	// A made-up key ID while the lease is held: 503, and no fetch.
	require.Equal(t, http.StatusServiceUnavailable, h.post(t, body, "test-key-unknown", h.sign(t, body)).Code)
	// Once the lease is free, the made-up key ID triggers a fetch.
	h.clock.advance(secretscanning.DefaultRefetchInterval)
	require.Equal(t, http.StatusUnauthorized, h.post(t, body, "test-key-unknown", h.sign(t, body)).Code)
	// An old set triggers a fetch even for a known key.
	h.clock.advance(secretscanning.DefaultKeysMaxAge)
	require.Equal(t, http.StatusOK, h.postSigned(t, body).Code)

	require.Equal(t, map[string]int64{"missing": 1, "unknown_key_id": 1, "expired": 1},
		countsByFetchReason(t, h.metrics, "secret_scanning.signing_keys.fetches"))
	require.Equal(t, map[string]int64{"unknown_key_id": 1},
		countsByFetchReason(t, h.metrics, "secret_scanning.signing_keys.lease_held_unavailable"))
}

func countsByFetchReason(t *testing.T, reader *sdkmetric.ManualReader, name string) map[string]int64 {
	t.Helper()
	var metrics metricdata.ResourceMetrics
	require.NoError(t, reader.Collect(t.Context(), &metrics))
	counts := map[string]int64{}
	for _, scope := range metrics.ScopeMetrics {
		for _, m := range scope.Metrics {
			if m.Name != name {
				continue
			}
			sum, ok := m.Data.(metricdata.Sum[int64])
			require.True(t, ok)
			for _, point := range sum.DataPoints {
				require.Equal(t, 1, point.Attributes.Len(), "the counter carries only the fetch reason")
				reason, _ := point.Attributes.Value(attr.SecretScanningFetchReasonKey)
				counts[reason.AsString()] += point.Value
			}
		}
	}
	return counts
}

func TestVerifier_UnknownKeyAfterAFetchIsRefused(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	body := alertBody(t, legacyToken())
	require.Equal(t, http.StatusOK, h.postSigned(t, body).Code)
	h.clock.advance(secretscanning.DefaultRefetchInterval)

	// GitHub rotates in a new key: an unknown identifier triggers a fetch.
	rotated, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	h.source.set(secretscanning.PublicKey{ID: testKeyID, Key: &h.signer.PublicKey}, secretscanning.PublicKey{ID: "test-key-2", Key: &rotated.PublicKey})
	require.Equal(t, http.StatusOK, h.post(t, body, "test-key-2", signWith(t, rotated, body)).Code)
	require.Equal(t, 2, h.source.callCount())

	// An identifier GitHub's set lacks is refused once a fetch confirms it.
	h.clock.advance(secretscanning.DefaultRefetchInterval)
	require.Equal(t, http.StatusUnauthorized, h.post(t, body, "test-key-3", h.sign(t, body)).Code)
	require.Equal(t, 3, h.source.callCount())

	// Right after, the lease holds fetches back, so it cannot be confirmed.
	require.Equal(t, http.StatusServiceUnavailable, h.post(t, body, "test-key-3", h.sign(t, body)).Code)
	require.Equal(t, 3, h.source.callCount(), "fetches are bounded by the lease")
}

func TestVerifier_RedisDownIsRetryable(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	// A client that fails at once, without retries, against a stopped server.
	down := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: down.Addr(), MaxRetries: -1, DialerRetries: 1})
	t.Cleanup(func() { _ = client.Close() })
	down.Close()
	pod := newTestVerifier(t, h.logger, h.meters, h.source, cache.NewRedisCacheAdapter(client), h.clock)

	body := alertBody(t, legacyToken())
	err := pod.Verify(t.Context(), testKeyID, h.sign(t, body), body)
	require.ErrorIs(t, err, secretscanning.ErrPublicKeysUnavailable)
	require.Equal(t, 0, h.source.callCount(), "nothing is fetched without the lease")
	require.Contains(t, h.logs.String(), "redis read failed")
}

func TestVerifier_MalformedSignatureIsRefusedWithRedisDown(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	down := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: down.Addr(), MaxRetries: -1, DialerRetries: 1})
	t.Cleanup(func() { _ = client.Close() })
	down.Close()
	pod := newTestVerifier(t, h.logger, h.meters, h.source, cache.NewRedisCacheAdapter(client), h.clock)

	body := alertBody(t, legacyToken())
	notASN1 := base64.StdEncoding.EncodeToString([]byte("not a signature"))
	require.ErrorIs(t, pod.Verify(t.Context(), testKeyID, notASN1, body), secretscanning.ErrInvalidSignature)
	// A SEQUENCE with a third INTEGER is not an ECDSA signature either.
	threeInts, err := asn1.Marshal(struct{ R, S, T *big.Int }{big.NewInt(1), big.NewInt(2), big.NewInt(3)})
	require.NoError(t, err)
	require.ErrorIs(t, pod.Verify(t.Context(), testKeyID, base64.StdEncoding.EncodeToString(threeInts), body), secretscanning.ErrInvalidSignature)
	require.NotContains(t, h.logs.String(), "redis read failed", "a malformed signature is refused before Redis")
}

// slowWrites is a shared Redis cache whose writes hang until release is
// closed, whatever the context says, like a client that does not honor
// context deadlines during socket I/O.
type slowWrites struct {
	*cache.RedisCacheAdapter
	release chan struct{}
}

func (s *slowWrites) Set(context.Context, string, any, time.Duration) error {
	<-s.release
	return errors.New("redis write timed out")
}

func TestVerifier_SlowWriteDoesNotHoldUpTheAlert(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	client := redis.NewClient(&redis.Options{Addr: h.clock.redis.Addr()})
	t.Cleanup(func() { _ = client.Close() })
	store := &slowWrites{RedisCacheAdapter: cache.NewRedisCacheAdapter(client), release: make(chan struct{})}
	t.Cleanup(func() { close(store.release) })
	pod := newTestVerifier(t, h.logger, h.meters, h.source, store, h.clock)
	secretscanning.SetStoreDeadline(pod, 50*time.Millisecond)

	body := alertBody(t, legacyToken())
	started := time.Now()
	require.NoError(t, pod.Verify(t.Context(), testKeyID, h.sign(t, body), body), "the set just fetched checks this alert")
	require.Less(t, time.Since(started), time.Second, "the write deadline bounds the wait")
	require.Contains(t, h.logs.String(), "redis write failed")
}

func TestVerifier_FailedWriteIsRetried(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	store := newFailingWrites(t, h.clock.redis, 1)
	pod := newTestVerifier(t, h.logger, h.meters, h.source, store, h.clock)

	body := alertBody(t, legacyToken())
	require.NoError(t, pod.Verify(t.Context(), testKeyID, h.sign(t, body), body))
	require.Equal(t, 2, store.writeCount(), "the second try stores the set")
	require.NotContains(t, h.logs.String(), "redis write failed")

	// Other pods read the stored set without fetching again.
	require.Equal(t, http.StatusOK, h.postSigned(t, body).Code)
	require.Equal(t, 1, h.source.callCount())
}

func TestVerifier_FailedWritesStillVerifyTheAlert(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	store := newFailingWrites(t, h.clock.redis, -1)
	pod := newTestVerifier(t, h.logger, h.meters, h.source, store, h.clock)

	body := alertBody(t, legacyToken())
	require.NoError(t, pod.Verify(t.Context(), testKeyID, h.sign(t, body), body), "the set just fetched checks this alert")
	require.Equal(t, 3, store.writeCount(), "a bounded number of tries")
	require.Contains(t, h.logs.String(), "redis write failed")
}

func TestVerifier_StaleCutoffIsCheckedAfterTheFetch(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	body := alertBody(t, legacyToken())
	require.Equal(t, http.StatusOK, h.postSigned(t, body).Code)

	// The set is just under a day old when read, and over a day old by the
	// time the failed fetch returns.
	h.clock.advance(secretscanning.DefaultKeysMaxStale - time.Second)
	h.source.mu.Lock()
	h.source.err = errors.New("github is down")
	h.source.during = func() { h.clock.advance(2 * time.Second) }
	h.source.mu.Unlock()

	require.Equal(t, http.StatusServiceUnavailable, h.postSigned(t, body).Code)
	require.Equal(t, 2, h.source.callCount())
}

func TestVerifier_KeysOlderThanADayAreNotTrusted(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	body := alertBody(t, legacyToken())
	require.Equal(t, http.StatusOK, h.postSigned(t, body).Code)

	h.source.fail(errors.New("github is down"))
	h.clock.advance(secretscanning.DefaultKeysMaxStale)
	require.Equal(t, http.StatusServiceUnavailable, h.postSigned(t, body).Code)
	require.Equal(t, 2, h.source.callCount())
}

func TestHandler_BadChecksumIsDroppedWithoutLookup(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	bad := badChecksumToken(t)
	notOurs := "gram_live_" + uuid.NewString()

	rec := h.postSigned(t, alertBody(t, bad, notOurs))
	require.Equal(t, http.StatusOK, rec.Code)
	require.Empty(t, h.revoker.calls, "no database call for a checksum mismatch or a foreign shape")
	logs := h.logs.String()
	require.NotContains(t, logs, bad)
	require.NotContains(t, logs, notOurs)
}

func TestHandler_MatchesAreReadWithTheRegisteredPattern(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	token := mintedToken(t)
	cutOff := legacyToken() + "abcd"

	rec := h.postSigned(t, alertBody(t, token+`"`, cutOff))
	require.Equal(t, http.StatusOK, rec.Code)
	require.Len(t, h.revoker.calls, 1)
	require.Equal(t, []string{hashOf(t, token)}, h.revoker.calls[0],
		"a trailing boundary character is not part of the key, and a longer hex run is not a key")
}

func TestHandler_ExtractedKeyIsRedactedFromTheLocation(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	token := mintedToken(t)
	h.revoker.revoke[hashOf(t, token)] = keys.RevokedLeakedAPIKey{ID: uuid.New(), OrganizationID: "org-under-test", KeyHash: hashOf(t, token)}

	// The match field carries a trailing boundary character, and the key is
	// also a repository segment that the location keeps.
	body, err := json.Marshal([]alertMatch{{
		Token:  token + `"`,
		Type:   "speakeasy_api_key",
		URL:    "https://github.com/example/" + token + "/blob/0000000/config.env",
		Source: "content",
	}})
	require.NoError(t, err)

	require.Equal(t, http.StatusOK, h.postSigned(t, body).Code)
	logs := h.logs.String()
	require.Contains(t, logs, "revoked api key found in public by secret scanning")
	require.Contains(t, logs, `"gram.secret_scanning.location":"https://github.com/example/[redacted]"`)
	require.NotContains(t, logs, token)

	// The email gets the same key removed from its URL.
	emails := h.emails.scheduled()
	require.Len(t, emails, 1)
	require.Equal(t, "https://github.com/example/[redacted]/blob/0000000/config.env", emails[0].FoundURL)
}

func TestHandler_LegacyKeyIsLookedUpAndRevoked(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	token := legacyToken()
	keyID := uuid.New()
	h.revoker.revoke[hashOf(t, token)] = keys.RevokedLeakedAPIKey{ID: keyID, OrganizationID: "org-under-test", KeyHash: hashOf(t, token)}
	unknown := auth.APIKeyPrefix("prod") + strings.Repeat("f", 64)

	rec := h.postSigned(t, alertBody(t, token, unknown, token))
	require.Equal(t, http.StatusOK, rec.Code)
	require.Len(t, h.revoker.calls, 1, "one batched lookup per alert")
	require.ElementsMatch(t, []string{hashOf(t, token), hashOf(t, unknown)}, h.revoker.calls[0], "legacy keys go straight to the hash lookup, deduplicated")

	logs := h.logs.String()
	require.Contains(t, logs, keyID.String())
	require.Contains(t, logs, "org-under-test")
	require.Contains(t, logs, "speakeasy_api_key")
	require.Contains(t, logs, `"gram.secret_scanning.location":"https://github.com/example/repo"`)
	require.Contains(t, logs, `"content"`)
	require.NotContains(t, logs, token, "the token is never logged")
	require.NotContains(t, logs, unknown)

	// One line per place the key was found.
	revokedLines := strings.Count(logs, keyID.String())
	require.Equal(t, 2, revokedLines)

	// The same alert again: the key is already revoked, so nothing changes.
	rec = h.postSigned(t, alertBody(t, token))
	require.Equal(t, http.StatusOK, rec.Code)
	require.Len(t, h.revoker.calls, 2)
	require.Equal(t, revokedLines, strings.Count(h.logs.String(), keyID.String()), "no second revocation is logged")

	// One email request for the revoked key, naming the first place it was
	// found. The retry above asked for none.
	require.Equal(t, []keys.LeakedAPIKeyEmail{{
		OrganizationID: "org-under-test",
		KeyID:          keyID.String(),
		FoundURL:       "https://github.com/example/repo/blob/0000000/config.env",
	}}, h.emails.scheduled())
}

func TestHandler_EmailURLHasTheTokenRemoved(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	token := legacyToken()
	h.revoker.revoke[hashOf(t, token)] = keys.RevokedLeakedAPIKey{ID: uuid.New(), OrganizationID: "org-under-test", KeyHash: hashOf(t, token)}
	body, err := json.Marshal([]alertMatch{{Token: token, Type: "speakeasy_api_key", URL: "https://github.com/example/repo/blob/0000000/" + token + ".txt", Source: "content"}})
	require.NoError(t, err)

	require.Equal(t, http.StatusOK, h.postSigned(t, body).Code)
	scheduled := h.emails.scheduled()
	require.Len(t, scheduled, 1)
	require.Equal(t, "https://github.com/example/repo/blob/0000000/[redacted].txt", scheduled[0].FoundURL)
	require.NotContains(t, scheduled[0].FoundURL, token)
}

func TestHandler_LocationsHaveEveryKeyRemoved(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	token := legacyToken()
	h.revoker.revoke[hashOf(t, token)] = keys.RevokedLeakedAPIKey{ID: uuid.New(), OrganizationID: "org-under-test", KeyHash: hashOf(t, token)}
	other := mintedToken(t)
	encoded := mintedToken(t)
	var percent strings.Builder
	for i := range len(encoded) {
		fmt.Fprintf(&percent, "%%%02X", encoded[i])
	}
	// Another key in the repository segments and the file name, and a third
	// key with every character percent-encoded.
	matchURL := "https://github.com/" + percent.String() + "/" + other + "%2Frepo/blob/0000000/" + other + ".txt"
	body, err := json.Marshal([]alertMatch{{Token: token, Type: "speakeasy_api_key", URL: matchURL, Source: "content"}})
	require.NoError(t, err)

	require.Equal(t, http.StatusOK, h.postSigned(t, body).Code)
	scheduled := h.emails.scheduled()
	require.Len(t, scheduled, 1)
	// The encoded slash stays inside the second segment.
	require.Equal(t, "https://github.com/[redacted]/[redacted]%2Frepo/blob/0000000/[redacted].txt", scheduled[0].FoundURL)
	logs := h.logs.String()
	require.Contains(t, logs, `"gram.secret_scanning.location":"https://github.com/[redacted]/[redacted]%2Frepo"`)
	for _, key := range []string{other, encoded, percent.String()} {
		require.NotContains(t, logs, key)
	}
}

func TestHandler_EmailURLKeepsOnlySchemeHostAndPath(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	token := legacyToken()
	h.revoker.revoke[hashOf(t, token)] = keys.RevokedLeakedAPIKey{ID: uuid.New(), OrganizationID: "org-under-test", KeyHash: hashOf(t, token)}
	matchURL := "https://user:pass@github.com/example/repo/blob/0000000/" + token + ".txt?access=query-secret&k=" + token + "#frag-secret"
	body, err := json.Marshal([]alertMatch{{Token: token, Type: "speakeasy_api_key", URL: matchURL, Source: "content"}})
	require.NoError(t, err)

	require.Equal(t, http.StatusOK, h.postSigned(t, body).Code)
	scheduled := h.emails.scheduled()
	require.Len(t, scheduled, 1)
	require.Equal(t, "https://github.com/example/repo/blob/0000000/[redacted].txt", scheduled[0].FoundURL)
}

func TestHandler_EmailURLIsEmptyForNonWebURLs(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	token := legacyToken()
	h.revoker.revoke[hashOf(t, token)] = keys.RevokedLeakedAPIKey{ID: uuid.New(), OrganizationID: "org-under-test", KeyHash: hashOf(t, token)}
	body, err := json.Marshal([]alertMatch{{Token: token, Type: "speakeasy_api_key", URL: "javascript:alert(1)", Source: "content"}})
	require.NoError(t, err)

	require.Equal(t, http.StatusOK, h.postSigned(t, body).Code)
	scheduled := h.emails.scheduled()
	require.Len(t, scheduled, 1)
	require.Empty(t, scheduled[0].FoundURL)
}

func TestHandler_EmailFailureDoesNotFailTheAlert(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.emails.failErr = errors.New("temporal is down")
	token := legacyToken()
	keyID := uuid.New()
	h.revoker.revoke[hashOf(t, token)] = keys.RevokedLeakedAPIKey{ID: keyID, OrganizationID: "org-under-test", KeyHash: hashOf(t, token)}

	require.Equal(t, http.StatusOK, h.postSigned(t, alertBody(t, token)).Code)
	require.Len(t, h.emails.scheduled(), 1)
	require.Contains(t, h.logs.String(), "could not queue the email about a revoked leaked api key")
	require.NotContains(t, h.logs.String(), token)
}

func TestHandler_InvalidJSONAfterValidSignature(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	token := legacyToken()
	body := []byte(`{"token":"` + token + `"}`)

	rec := h.postSigned(t, body)
	require.Equal(t, http.StatusBadRequest, rec.Code)
	require.Empty(t, h.revoker.calls)
	require.NotContains(t, h.logs.String(), token)
}

func TestHandler_RevocationFailureIsRetryableAndLogsCommittedKeys(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.revoker.failErr = errors.New("database unavailable")
	token := legacyToken()
	keyID := uuid.New()
	h.revoker.revoke[hashOf(t, token)] = keys.RevokedLeakedAPIKey{ID: keyID, OrganizationID: "org-under-test", KeyHash: hashOf(t, token)}

	rec := h.postSigned(t, alertBody(t, token))
	require.Equal(t, http.StatusInternalServerError, rec.Code)
	logs := h.logs.String()
	require.Contains(t, logs, keyID.String(), "a key committed before the failure is still logged")
	require.NotContains(t, logs, token)
}

func TestHandler_LogsOnlyTheRepositoryOfAMatch(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	token := legacyToken()
	h.revoker.revoke[hashOf(t, token)] = keys.RevokedLeakedAPIKey{ID: uuid.New(), OrganizationID: "org-under-test", KeyHash: hashOf(t, token)}
	matchURL := "https://user:pass@github.com/example/repo/blob/0000000/" + token + "-other-secret.txt?access=query-secret#frag-secret"
	body, err := json.Marshal([]alertMatch{{Token: token, Type: "speakeasy_api_key", URL: matchURL, Source: "content"}})
	require.NoError(t, err)

	require.Equal(t, http.StatusOK, h.postSigned(t, body).Code)
	logs := h.logs.String()
	require.Contains(t, logs, `"gram.secret_scanning.location":"https://github.com/example/repo"`)
	for _, secret := range []string{token, "other-secret", "query-secret", "frag-secret", "user:pass", "/blob/"} {
		require.NotContains(t, logs, secret)
	}
}

func TestHandler_BodyTooLarge(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	body := bytes.Repeat([]byte(" "), secretscanning.MaxBodyBytes+1)

	rec := h.post(t, body, testKeyID, h.sign(t, body))
	require.Equal(t, http.StatusRequestEntityTooLarge, rec.Code)
	require.Zero(t, h.source.callCount(), "an oversized body is refused before any key fetch")
}

func TestHandler_LargeBatchIsOneLookup(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	tokens := make([]string, 0, 2000)
	for range 2000 {
		tokens = append(tokens, mintedToken(t))
	}

	rec := h.postSigned(t, alertBody(t, tokens...))
	require.Equal(t, http.StatusOK, rec.Code)
	require.Len(t, h.revoker.calls, 1)
	require.Len(t, h.revoker.calls[0], len(tokens))
}

func TestParsePublicKeys(t *testing.T) {
	t.Parallel()
	p256, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	p384, err := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	require.NoError(t, err)

	encode := func(key *ecdsa.PublicKey) string {
		der, err := x509.MarshalPKIXPublicKey(key)
		require.NoError(t, err)
		return string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der}))
	}
	body, err := json.Marshal(map[string]any{"public_keys": []map[string]any{
		{"key_identifier": "good", "key": encode(&p256.PublicKey), "is_current": true},
		{"key_identifier": "wrong-curve", "key": encode(&p384.PublicKey), "is_current": false},
		{"key_identifier": "not-pem", "key": "nope", "is_current": false},
	}})
	require.NoError(t, err)

	parsed, err := secretscanning.ParsePublicKeys(body)
	require.NoError(t, err)
	require.Len(t, parsed, 1)
	require.Equal(t, "good", parsed[0].ID)
	require.True(t, parsed[0].Key.Equal(&p256.PublicKey))

	_, err = secretscanning.ParsePublicKeys([]byte(`{"public_keys":[]}`))
	require.Error(t, err)
}

func TestGitHubKeySourceFetchesAndParses(t *testing.T) {
	t.Parallel()
	signer, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	der, err := x509.MarshalPKIXPublicKey(&signer.PublicKey)
	require.NoError(t, err)
	body, err := json.Marshal(map[string]any{"public_keys": []map[string]any{
		{"key_identifier": testKeyID, "key": string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der})), "is_current": true},
	}})
	require.NoError(t, err)

	var method string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		method = r.Method
		_, _ = w.Write(body)
	}))
	t.Cleanup(server.Close)

	source := &secretscanning.GitHubKeySource{Client: server.Client(), URL: server.URL}
	fetched, err := source.FetchPublicKeys(t.Context())
	require.NoError(t, err)
	require.Equal(t, http.MethodGet, method)
	require.Len(t, fetched, 1)
	require.Equal(t, testKeyID, fetched[0].ID)
}

func TestHandler_EmailUsesTheFirstUsableLocation(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	token := legacyToken()
	h.revoker.revoke[hashOf(t, token)] = keys.RevokedLeakedAPIKey{ID: uuid.New(), OrganizationID: "org-under-test", KeyHash: hashOf(t, token)}
	body, err := json.Marshal([]alertMatch{
		{Token: token, Type: "speakeasy_api_key", URL: "not a url", Source: "content"},
		{Token: token, Type: "speakeasy_api_key", URL: "https://github.com/example/repo/blob/0000000/config.env", Source: "content"},
	})
	require.NoError(t, err)

	require.Equal(t, http.StatusOK, h.postSigned(t, body).Code)
	scheduled := h.emails.scheduled()
	require.Len(t, scheduled, 1)
	require.Equal(t, "https://github.com/example/repo/blob/0000000/config.env", scheduled[0].FoundURL)
}
