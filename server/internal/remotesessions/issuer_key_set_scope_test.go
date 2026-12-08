package remotesessions

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/guardian"
	"github.com/speakeasy-api/gram/server/internal/mcp/tunnelrouting"
	"github.com/speakeasy-api/gram/server/internal/ratelimit"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/usersessions/jwks"
)

// IssuerKeySetTestRedis shares the package TestMain Redis with internal tests.
var IssuerKeySetTestRedis func(t *testing.T, db int) (*redis.Client, error)

const (
	sharedKeySetURI = "https://keys.example.test/jwks.json"
	sharedKeyID     = "signing-key"

	// sharedKeySetMaxAge keeps a fetched key set fresh for the whole test.
	sharedKeySetMaxAge = "max-age=3600"

	// coalesceProbeTimeout bounds a lookup that waits for its peer's fetch; a
	// coalesced lookup never sees one and fails at this deadline.
	coalesceProbeTimeout = 5 * time.Second
)

// keySetHost is a transport that serves one key set document from memory.
type keySetHost struct {
	document []byte
	fetches  atomic.Int32

	// arrived, when set, is closed by the first fetch, which then waits for peer.
	arrived    chan struct{}
	arriveOnce sync.Once
	peer       <-chan struct{}
}

func (h *keySetHost) Do(req *http.Request) (*http.Response, error) {
	h.fetches.Add(1)
	if h.arrived != nil {
		h.arriveOnce.Do(func() { close(h.arrived) })
		select {
		case <-h.peer:
		case <-req.Context().Done():
			return nil, fmt.Errorf("await peer fetch: %w", req.Context().Err())
		}
	}
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": {"application/json"}, "Cache-Control": {sharedKeySetMaxAge}},
		Body:       io.NopCloser(bytes.NewReader(h.document)),
		Request:    req,
	}, nil
}

// tunnelKeySetHost is a keySetHost reached over one tunnel.
type tunnelKeySetHost struct {
	*keySetHost
	tunnelID string
}

func (h tunnelKeySetHost) keySetRoute() string {
	return tunnelDoer{client: nil, tunnelID: h.tunnelID}.keySetRoute()
}

func newTunnelKeySetHost(document []byte) tunnelKeySetHost {
	return tunnelKeySetHost{keySetHost: &keySetHost{document: document}, tunnelID: uuid.NewString()}
}

type issuerSigningKey struct {
	private  *ecdsa.PrivateKey
	document []byte
}

func newIssuerSigningKey(t *testing.T, kid string) issuerSigningKey {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	document, err := json.Marshal(jose.JSONWebKeySet{Keys: []jose.JSONWebKey{{Key: key.Public(), KeyID: kid, Algorithm: string(jose.ES256), Use: "sig"}}})
	require.NoError(t, err)
	return issuerSigningKey{private: key, document: document}
}

func (k issuerSigningKey) sign(t *testing.T, kid string) string {
	t.Helper()
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.ES256, Key: k.private}, (&jose.SignerOptions{}).WithHeader("kid", kid))
	require.NoError(t, err)
	raw, err := jwt.Signed(signer).Claims(jwt.Claims{Issuer: "https://issuer.example.test", Subject: "example-subject"}).Serialize()
	require.NoError(t, err)
	return raw
}

func newIssuerKeyResolver(t *testing.T, refreshRate ratelimit.Rate) (*jwks.KeyResolver, *jwks.MemoryCache) {
	t.Helper()
	require.NotNil(t, IssuerKeySetTestRedis, "TestMain must provide the shared Redis client factory")
	client, err := IssuerKeySetTestRedis(t, 0)
	require.NoError(t, err)
	limiter := ratelimit.New(ratelimit.NewRedisStore(client), string(testenv.NewCacheSuffix(t, "issuer-key-set")), refreshRate)
	logger := testenv.NewLogger(t)
	cache := jwks.NewMemoryCache()
	// Every lookup here carries its own transport, so the default policy's client is never dialed.
	keys, err := jwks.NewKeyResolver(jwks.NewResolver(guardian.NewDefaultPolicy(testenv.NewTracerProvider(t)), testenv.NewMeterProvider(t), logger), cache, limiter, nil, logger)
	require.NoError(t, err)
	return keys, cache
}

// sharedKeySet names the issuer's key set at sharedKeySetURI, bound to the
// fake tunnel when transport is one.
func sharedKeySet(issuerID uuid.UUID, transport httpDoer) issuerKeySet {
	binding := uuid.NullUUID{}
	if tunnel, ok := transport.(tunnelKeySetHost); ok {
		binding = uuid.NullUUID{UUID: uuid.MustParse(tunnel.tunnelID), Valid: true}
	}
	return issuerKeySet{jwksURI: sharedKeySetURI, issuerID: issuerID, tunneledMcpServerID: binding, transport: transport}
}

func verifyWithIssuerKeySet(ctx context.Context, keys *jwks.KeyResolver, issuerID uuid.UUID, transport httpDoer, raw string) error {
	var claims jwt.Claims
	_, err := verifyIssuerSignedJWT(ctx, keys, sharedKeySet(issuerID, transport), raw, jwks.AllowedSignatureAlgorithms(), &claims)
	return err
}

// primeStaleRefresh stores a key set that is fresh but was last refreshed
// outside the refresh cooldown, so an unknown kid charges the refresh budget.
func primeStaleRefresh(t *testing.T, cache *jwks.MemoryCache, issuerID uuid.UUID, transport httpDoer, document []byte) {
	t.Helper()
	source, err := issuerKeySetSource(sharedKeySet(issuerID, transport))
	require.NoError(t, err)
	now := time.Now()
	require.NoError(t, cache.Put(t.Context(), source.CacheKey(), jwks.CacheState{Document: document, ETag: "", ExpiresAt: now.Add(time.Hour), RefreshedAt: now.Add(-time.Hour), LastErrorAt: time.Time{}, LastError: "", Revision: ""}))
}

func TestIssuerKeySetsAreCachedPerIssuer(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name        string
		secondFirst bool
	}{
		{name: "first issuer looks up first", secondFirst: false},
		{name: "second issuer looks up first", secondFirst: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			keys, _ := newIssuerKeyResolver(t, ratelimit.PerMinute(10))
			type issuer struct {
				id   uuid.UUID
				key  issuerSigningKey
				host tunnelKeySetHost
			}
			issuers := make([]issuer, 2)
			for i := range issuers {
				key := newIssuerSigningKey(t, sharedKeyID)
				issuers[i] = issuer{id: uuid.New(), key: key, host: newTunnelKeySetHost(key.document)}
			}
			if tc.secondFirst {
				issuers[0], issuers[1] = issuers[1], issuers[0]
			}

			for _, iss := range issuers {
				require.NoError(t, verifyWithIssuerKeySet(t.Context(), keys, iss.id, iss.host, iss.key.sign(t, sharedKeyID)))
			}
			for _, iss := range issuers {
				require.Equal(t, int32(1), iss.host.fetches.Load(), "each issuer reads its key set over its own transport once")
			}
		})
	}
}

func TestIssuerKeySetLookupsDoNotCoalesceAcrossIssuers(t *testing.T) {
	t.Parallel()
	keys, _ := newIssuerKeyResolver(t, ratelimit.PerMinute(10))
	firstArrived, secondArrived := make(chan struct{}), make(chan struct{})
	firstKey, secondKey := newIssuerSigningKey(t, sharedKeyID), newIssuerSigningKey(t, sharedKeyID)
	first := tunnelKeySetHost{keySetHost: &keySetHost{document: firstKey.document, arrived: firstArrived, peer: secondArrived}, tunnelID: uuid.NewString()}
	second := tunnelKeySetHost{keySetHost: &keySetHost{document: secondKey.document, arrived: secondArrived, peer: firstArrived}, tunnelID: uuid.NewString()}

	ctx, cancel := context.WithTimeout(t.Context(), coalesceProbeTimeout)
	defer cancel()
	errs := make([]error, 2)
	var wg sync.WaitGroup
	wg.Go(func() { errs[0] = verifyWithIssuerKeySet(ctx, keys, uuid.New(), first, firstKey.sign(t, sharedKeyID)) })
	wg.Go(func() {
		errs[1] = verifyWithIssuerKeySet(ctx, keys, uuid.New(), second, secondKey.sign(t, sharedKeyID))
	})
	wg.Wait()

	require.NoError(t, errs[0])
	require.NoError(t, errs[1])
	require.Equal(t, int32(1), first.fetches.Load())
	require.Equal(t, int32(1), second.fetches.Load())
}

func TestIssuerKeySetRoutesAreNotShared(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name        string
		tunnelFirst bool
	}{
		{name: "direct route first", tunnelFirst: false},
		{name: "tunnel route first", tunnelFirst: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			keys, _ := newIssuerKeyResolver(t, ratelimit.PerMinute(10))
			issuerID := uuid.New()
			directKey, tunnelKey := newIssuerSigningKey(t, sharedKeyID), newIssuerSigningKey(t, sharedKeyID)
			direct := &keySetHost{document: directKey.document}
			tunnel := newTunnelKeySetHost(tunnelKey.document)
			type lookup struct {
				transport httpDoer
				key       issuerSigningKey
			}
			lookups := []lookup{{transport: direct, key: directKey}, {transport: tunnel, key: tunnelKey}}
			if tc.tunnelFirst {
				lookups[0], lookups[1] = lookups[1], lookups[0]
			}

			for _, l := range lookups {
				require.NoError(t, verifyWithIssuerKeySet(t.Context(), keys, issuerID, l.transport, l.key.sign(t, sharedKeyID)))
			}
			require.Equal(t, int32(1), direct.fetches.Load())
			require.Equal(t, int32(1), tunnel.fetches.Load())
		})
	}
}

// spendRefresh primes a stale entry and verifies a token signed with a key
// missing from it, which costs one unit of that key set's refresh budget.
func spendRefresh(t *testing.T, keys *jwks.KeyResolver, cache *jwks.MemoryCache, issuerID uuid.UUID, transport httpDoer, key issuerSigningKey) error {
	t.Helper()
	primeStaleRefresh(t, cache, issuerID, transport, newIssuerSigningKey(t, "retired-key").document)
	return verifyWithIssuerKeySet(t.Context(), keys, issuerID, transport, key.sign(t, sharedKeyID))
}

func TestIssuerKeySetRefreshBudgetIsPerIssuer(t *testing.T) {
	t.Parallel()
	keys, cache := newIssuerKeyResolver(t, ratelimit.PerMinute(1))
	key := newIssuerSigningKey(t, sharedKeyID)
	tunnel := newTunnelKeySetHost(key.document)
	first, second := uuid.New(), uuid.New()

	require.NoError(t, spendRefresh(t, keys, cache, first, tunnel, key))
	require.NoError(t, spendRefresh(t, keys, cache, second, tunnel, key), "the same route under another issuer has its own budget")
	require.ErrorIs(t, spendRefresh(t, keys, cache, first, tunnel, key), jwks.ErrRefreshRateLimited, "the first issuer's own budget is spent")
}

func TestIssuerKeySetRefreshBudgetIsPerRoute(t *testing.T) {
	t.Parallel()
	keys, cache := newIssuerKeyResolver(t, ratelimit.PerMinute(1))
	key := newIssuerSigningKey(t, sharedKeyID)
	direct := &keySetHost{document: key.document}
	tunnel := newTunnelKeySetHost(key.document)
	issuerID := uuid.New()

	require.NoError(t, spendRefresh(t, keys, cache, issuerID, direct, key))
	require.NoError(t, spendRefresh(t, keys, cache, issuerID, tunnel, key), "the same issuer over another route has its own budget")
	require.ErrorIs(t, spendRefresh(t, keys, cache, issuerID, direct, key), jwks.ErrRefreshRateLimited, "the direct route's own budget is spent")
}

func TestIssuerKeySetSecondLookupIsCached(t *testing.T) {
	t.Parallel()
	keys, _ := newIssuerKeyResolver(t, ratelimit.PerMinute(10))
	issuerID := uuid.New()
	key := newIssuerSigningKey(t, sharedKeyID)
	host := newTunnelKeySetHost(key.document)

	for range 2 {
		require.NoError(t, verifyWithIssuerKeySet(t.Context(), keys, issuerID, host, key.sign(t, sharedKeyID)))
	}
	require.Equal(t, int32(1), host.fetches.Load())
}

func TestIssuerKeySetSourceRequiresIssuer(t *testing.T) {
	t.Parallel()
	_, err := issuerKeySetSource(issuerKeySet{jwksURI: sharedKeySetURI})
	require.ErrorIs(t, err, ErrIssuerKeySetMisconfigured)
}

func TestIssuerKeySetSourceNamesTunnelRoute(t *testing.T) {
	t.Parallel()
	issuerID := uuid.New()
	binding := uuid.NullUUID{UUID: uuid.New(), Valid: true}
	transport, err := issuerTunnelTransport(new(tunnelrouting.HTTPClient), binding)
	require.NoError(t, err)

	source, err := issuerKeySetSource(issuerKeySet{jwksURI: sharedKeySetURI, issuerID: issuerID, tunneledMcpServerID: binding, transport: transport})
	require.NoError(t, err)
	require.Equal(t, "remote_session_issuer:"+issuerID.String()+"|tunnel:"+binding.UUID.String()+"|"+sharedKeySetURI, source.CacheKey())

	direct, err := issuerKeySetSource(issuerKeySet{jwksURI: sharedKeySetURI, issuerID: issuerID})
	require.NoError(t, err)
	require.Equal(t, "remote_session_issuer:"+issuerID.String()+"|direct|"+sharedKeySetURI, direct.CacheKey())
}

// wrappedTransport stands in for a decorator that hides the tunnel it wraps.
type wrappedTransport struct {
	httpDoer
}

func TestIssuerKeySetSourceRefusesUnprovenRoutes(t *testing.T) {
	t.Parallel()
	binding := uuid.NullUUID{UUID: uuid.New(), Valid: true}
	tunnel, err := issuerTunnelTransport(new(tunnelrouting.HTTPClient), binding)
	require.NoError(t, err)
	otherTunnel, err := issuerTunnelTransport(new(tunnelrouting.HTTPClient), uuid.NullUUID{UUID: uuid.New(), Valid: true})
	require.NoError(t, err)

	for _, tc := range []struct {
		name      string
		binding   uuid.NullUUID
		transport httpDoer
	}{
		{name: "wrapped tunnel transport", binding: binding, transport: wrappedTransport{httpDoer: tunnel}},
		{name: "tunnel binding without a transport", binding: binding, transport: nil},
		{name: "tunnel binding with a direct transport", binding: binding, transport: &keySetHost{}},
		{name: "another tunnel", binding: binding, transport: otherTunnel},
		{name: "tunnel transport without a binding", binding: uuid.NullUUID{}, transport: tunnel},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := issuerKeySetSource(issuerKeySet{jwksURI: sharedKeySetURI, issuerID: uuid.New(), tunneledMcpServerID: tc.binding, transport: tc.transport})
			require.ErrorIs(t, err, ErrIssuerKeySetMisconfigured)
		})
	}
}

func TestIssuerKeySetMisconfigurationIsAResolverFault(t *testing.T) {
	t.Parallel()
	require.ErrorIs(t, ErrIssuerKeySetMisconfigured, jwks.ErrKeyResolverFault)
}

func TestFederatedSignInKeySetMisconfigurationIsSpeakeasysFault(t *testing.T) {
	t.Parallel()
	key, keys, _ := newRSAKeyPolicyFixture(t, 2048)
	p := federatedFixture(t)
	p.metadata.JwksURI = rsaKeyPolicyJWKSURI
	p.issuer.ID = rsaKeyPolicyIssuerID
	p.issuer.TunneledMcpServerID = uuid.NullUUID{UUID: uuid.New(), Valid: true}
	m := &ChallengeManager{idTokens: NewIDTokenVerifier(keys)}
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.RS256, Key: key}, (&jose.SignerOptions{}).WithHeader("kid", "example-key"))
	require.NoError(t, err)
	payload, err := json.Marshal(federatedClaims(t, p, time.Now()))
	require.NoError(t, err)
	signed, err := signer.Sign(payload)
	require.NoError(t, err)
	raw, err := signed.CompactSerialize()
	require.NoError(t, err)

	_, err = m.verifyFederatedIdentity(t.Context(), p, tokenResponse{IDToken: raw}, "code", "nonce", nil)
	require.ErrorIs(t, err, jwks.ErrKeyResolverFault)
	require.NotErrorIs(t, err, ErrFederatedConfiguration, "not the customer's setup")
	require.NotErrorIs(t, err, ErrFederatedUnavailable)
	require.NotErrorIs(t, err, ErrFederatedIdentity)
}

func TestIssuerKeySetMisconfigurationIsNotReportedAsUnavailable(t *testing.T) {
	t.Parallel()
	keys, _ := newIssuerKeyResolver(t, ratelimit.PerMinute(10))
	key := newIssuerSigningKey(t, sharedKeyID)
	host := newTunnelKeySetHost(key.document)

	var claims jwt.Claims
	keySet := issuerKeySet{jwksURI: sharedKeySetURI, issuerID: uuid.New(), tunneledMcpServerID: uuid.NullUUID{UUID: uuid.New(), Valid: true}, transport: host}
	_, err := verifyIssuerSignedJWT(t.Context(), keys, keySet, key.sign(t, sharedKeyID), jwks.AllowedSignatureAlgorithms(), &claims)
	require.ErrorIs(t, err, ErrIssuerKeySetMisconfigured)
	require.NotErrorIs(t, err, ErrJWTKeySetUnavailable)
	require.Zero(t, host.fetches.Load())
}
