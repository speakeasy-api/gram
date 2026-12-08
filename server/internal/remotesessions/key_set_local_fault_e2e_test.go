package remotesessions_test

import (
	"context"
	"encoding/json"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/remotesessions"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/remotesessionmetrics"
	"github.com/speakeasy-api/gram/server/internal/usersessions/jwks"
)

// faultOnNextKeyLookup makes the next key set read fail inside Speakeasy,
// which the key resolver reports as jwks.ErrKeyResolverFault.
func faultOnNextKeyLookup(cache *hookJWKSCache) {
	cache.hook = func(context.Context) { panic("simulated key store fault") }
	cache.armed.Store(true)
}

func TestRemoteLoginKeySetFaultRecordsNoVerdictOnIDToken(t *testing.T) {
	t.Parallel()
	issuer := newIDTokenIssuer(t)
	const clientID = "synthetic-cid-idtoken-local-fault"
	var nonce atomic.Pointer[string]
	cache := &hookJWKSCache{inner: jwks.NewMemoryCache()}
	faultOnNextKeyLookup(cache)
	_, env := newSyntheticExpiryEnv(t, "idtoken-local-fault", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"access_token":"access","token_type":"Bearer","expires_in":3600,"id_token":"` +
			issuer.mint(t, issuer.claims(clientID, loadString(&nonce))) + `"}`))
	}, withIDTokenIssuer(issuer), observeNonce(&nonce), withIDTokenKeyCache(cache))

	require.False(t, cache.armed.Load(), "the exchange's id token lookup hit the fault")
	require.False(t, env.session.IdentitySource.Valid, "an unverified id token yields no identity")
	if len(env.session.Enrichment) > 0 {
		require.NotEqual(t, "rejected", decodeEnrichment(t, env.session.Enrichment).Interfaces["id_token"].Status, "a fault inside Speakeasy is no verdict on the token")
	}
}

func TestRefreshKeySetFaultDoesNotRejectIDToken(t *testing.T) {
	t.Parallel()
	issuer := newIDTokenIssuer(t)
	const slug = "idtoken-refresh-local-fault"
	const clientID = "synthetic-cid-" + slug
	var nonce atomic.Pointer[string]
	access := func(scope string) string {
		claims := accessTokenClaims(issuer.issuerURL, clientID)
		claims["client_id"] = clientID
		claims["scope"] = scope
		return mintAccessToken(t, issuer, new("at+jwt"), claims)
	}
	cache := &hookJWKSCache{inner: jwks.NewMemoryCache()}
	ctx, env := newSyntheticExpiryEnv(t, slug, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		body := map[string]any{"refresh_token": "example-refresh", "token_type": "Bearer", "expires_in": 3600}
		if r.FormValue("grant_type") == "refresh_token" {
			body["access_token"] = access("jwt:new")
			body["id_token"] = issuer.mint(t, issuer.claims(clientID, ""))
		} else {
			body["access_token"] = access("jwt:initial")
			body["id_token"] = issuer.mint(t, issuer.claims(clientID, loadString(&nonce)))
		}
		raw, err := json.Marshal(body)
		if err != nil {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		_, _ = w.Write(raw)
	}, withIDTokenIssuer(issuer), observeNonce(&nonce), withIDTokenKeyCache(cache))
	require.Equal(t, remotesessions.IdentitySourceIDToken, env.session.IdentitySource.String)

	faultOnNextKeyLookup(cache)
	_, err := env.refresher.RefreshNow(ctx, env.session, "", remotesessionmetrics.RefreshTriggerScheduled, remotesessions.RefreshAttribution{})
	require.NoError(t, err)
	require.False(t, cache.armed.Load(), "the refresh's id token lookup hit the fault")

	sess := reloadSession(t, env)
	require.Equal(t, remotesessions.IdentitySourceIDToken, sess.IdentitySource.String, "the stored identity stands")
	require.Equal(t, "user-123", sess.UpstreamSubject.String)
	require.NotEqual(t, "rejected", decodeEnrichment(t, sess.Enrichment).Interfaces["id_token"].Status)
	require.Contains(t, sess.Scopes, "jwt:new", "a fault inside Speakeasy does not suppress the access token step")
}

func TestEnrichRemoteSessionIntrospectionKeySetFaultKeepsStoredAnswer(t *testing.T) {
	t.Parallel()
	issuer := newIDTokenIssuer(t)
	as := newEnrichmentAS(t)
	const clientID = "synthetic-cid-introspect-local-fault"
	cache := &hookJWKSCache{inner: jwks.NewMemoryCache()}
	ctx, env := newSyntheticExpiryEnv(t, "introspect-local-fault", plainTokenHandler(false), withIDTokenIssuer(issuer), withEnrichmentAS(as), withIDTokenKeyCache(cache))
	as.drain()

	signer, err := jose.NewSigner(
		jose.SigningKey{Algorithm: jose.ES256, Key: issuer.key},
		(&jose.SignerOptions{}).WithType("token-introspection+jwt").WithHeader(jose.HeaderKey("kid"), "synthetic-kid"),
	)
	require.NoError(t, err)
	signed := func() http.HandlerFunc {
		raw, err := jwt.Signed(signer).Claims(map[string]any{
			"iss":                 issuer.issuerURL,
			"aud":                 clientID,
			"iat":                 time.Now().Unix(),
			"token_introspection": map[string]any{"active": false, "sub": "user-123"},
		}).Serialize()
		require.NoError(t, err)
		return func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/token-introspection+jwt")
			_, _ = w.Write([]byte(raw))
		}
	}

	as.script(nil, signed())
	_, err = env.mgr.EnrichRemoteSession(ctx, env.ref(env.session))
	require.NoError(t, err)
	require.Equal(t, "ok", decodeEnrichment(t, reloadSession(t, env).Enrichment).Interfaces["introspection"].Status)

	faultOnNextKeyLookup(cache)
	as.script(nil, signed())
	_, err = env.mgr.EnrichRemoteSession(ctx, env.ref(env.session))
	require.NoError(t, err)
	require.False(t, cache.armed.Load(), "the introspection response's key lookup hit the fault")
	doc := decodeEnrichment(t, reloadSession(t, env).Enrichment)
	require.Equal(t, "ok", doc.Interfaces["introspection"].Status, "a fault inside Speakeasy is not recorded as an unverifiable response")
	require.JSONEq(t, `false`, string(doc.Introspection["active"]), "the stored answer is kept")
}

func TestEnrichRemoteSessionRefreshIntrospectionKeySetFaultRecordsNothing(t *testing.T) {
	t.Parallel()
	issuer := newIDTokenIssuer(t)
	as := newEnrichmentAS(t)
	const slug = "refresh-introspect-local-fault"
	const clientID = "synthetic-cid-" + slug
	signer, err := jose.NewSigner(
		jose.SigningKey{Algorithm: jose.ES256, Key: issuer.key},
		(&jose.SignerOptions{}).WithType("token-introspection+jwt").WithHeader(jose.HeaderKey("kid"), "synthetic-kid"),
	)
	require.NoError(t, err)
	as.script(nil, func(w http.ResponseWriter, r *http.Request) {
		if r.PostForm.Get("token_type_hint") != "refresh_token" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"active":true,"sub":"user-123"}`))
			return
		}
		raw, err := jwt.Signed(signer).Claims(map[string]any{
			"iss":                 issuer.issuerURL,
			"aud":                 clientID,
			"iat":                 time.Now().Unix(),
			"token_introspection": map[string]any{"active": true, "exp": time.Now().Add(time.Hour).Unix()},
		}).Serialize()
		if err != nil {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/token-introspection+jwt")
		_, _ = w.Write([]byte(raw))
	})
	cache := &hookJWKSCache{inner: jwks.NewMemoryCache()}
	ctx, env := newSyntheticExpiryEnv(t, slug, plainTokenHandler(true), withIDTokenIssuer(issuer), withEnrichmentAS(as), withIDTokenKeyCache(cache))
	as.drain()
	require.False(t, env.session.RefreshExpiresAt.Valid)

	faultOnNextKeyLookup(cache)
	_, err = env.mgr.EnrichRemoteSession(ctx, env.ref(env.session))
	require.NoError(t, err)
	require.False(t, cache.armed.Load(), "the refresh introspection response's key lookup hit the fault")
	require.ElementsMatch(t, []string{"access_token", "refresh_token"}, introspectionHints(as.drain()))
	sess := reloadSession(t, env)
	require.False(t, sess.RefreshExpiresAt.Valid)
	require.NotContains(t, decodeEnrichment(t, sess.Enrichment).Interfaces, "refresh_introspection", "an answer Speakeasy could not check is not recorded")

	_, err = env.mgr.EnrichRemoteSession(ctx, env.ref(sess))
	require.NoError(t, err)
	require.ElementsMatch(t, []string{"access_token", "refresh_token"}, introspectionHints(as.drain()), "the refresh token is asked again once keys resolve")
	sess = reloadSession(t, env)
	require.True(t, sess.RefreshExpiresAt.Valid, "the refresh deadline is filled once the response verifies")
	require.Equal(t, "ok", decodeEnrichment(t, sess.Enrichment).Interfaces["refresh_introspection"].Status)
}
