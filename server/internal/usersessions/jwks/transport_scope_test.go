package jwks

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestVerificationKey_RefusesUnscopedTransportSource(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name  string
		scope func(Source) Source
	}{
		{name: "unscoped", scope: func(s Source) Source { return s }},
		{name: "cache key only", scope: func(s Source) Source { return s.WithCacheKey("issuer-a|" + s.uri) }},
		{name: "refresh namespace only", scope: func(s Source) Source { return s.WithRefreshNamespace("issuer-a") }},
		{name: "no cache key", scope: func(s Source) Source {
			return s.WithRefreshNamespace("issuer-a").WithFetchScope("issuer-a")
		}},
		{name: "no refresh namespace", scope: func(s Source) Source {
			return s.WithCacheKey("issuer-a|" + s.uri).WithFetchScope("issuer-a")
		}},
		{name: "no fetch scope", scope: func(s Source) Source {
			return s.WithCacheKey("issuer-a|" + s.uri).WithRefreshNamespace("issuer-a")
		}},
		{name: "cache key is the bare URL", scope: func(s Source) Source {
			return s.WithCacheKey(s.uri).WithRefreshNamespace("issuer-a").WithFetchScope("issuer-a")
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			server := newKeySetServer(t, keySetJSON(t, testKey(t, "a")))
			kr, cache := newTestKeyResolver(t, server, generousRate())
			doer := &recordingDoer{inner: server.server.Client(), calls: 0}
			source := remoteSourceFor(t, server)
			primeRotatable(t, cache, source, keySetJSON(t, testKey(t, "a")))

			_, err := kr.VerificationKey(t.Context(), tc.scope(source.WithTransport(doer)), "a")
			require.ErrorIs(t, err, ErrTransportSourceUnscoped)
			require.Zero(t, doer.calls)
			require.Zero(t, server.Fetches())
		})
	}
}

func TestVerificationKey_ScopedTransportSourceUsesItsOwnEntry(t *testing.T) {
	t.Parallel()

	server := newKeySetServer(t, keySetJSON(t, testKey(t, "a")))
	kr, cache := newTestKeyResolver(t, server, generousRate())
	doer := &recordingDoer{inner: server.server.Client(), calls: 0}
	plain := remoteSourceFor(t, server)
	scoped := plain.WithTransport(doer).WithRefreshNamespace("issuer-a").WithFetchScope("issuer-a").WithCacheKey("issuer-a|" + plain.uri)

	key, err := kr.VerificationKey(t.Context(), scoped, "a")
	require.NoError(t, err)
	require.Equal(t, "a", key.KeyID)
	require.Equal(t, 1, doer.calls)

	stored, err := cache.Get(t.Context(), scoped.CacheKey())
	require.NoError(t, err)
	require.NotEmpty(t, stored.Document)
	shared, err := cache.Get(t.Context(), plain.CacheKey())
	require.NoError(t, err)
	require.Empty(t, shared.Document, "a transport-bound key set must not land under its bare URL")
}

func TestVerificationKey_DirectSourceKeepsURLKey(t *testing.T) {
	t.Parallel()

	server := newKeySetServer(t, keySetJSON(t, testKey(t, "a")))
	kr, cache := newTestKeyResolver(t, server, generousRate())
	source := remoteSourceFor(t, server)

	_, err := kr.VerificationKey(t.Context(), source, "a")
	require.NoError(t, err)
	stored, err := cache.Get(t.Context(), server.URL())
	require.NoError(t, err)
	require.NotEmpty(t, stored.Document)
}
