package identitychaining

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"sync"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/mcp/tunnelrouting"
	"github.com/speakeasy-api/gram/server/internal/oauthwire"
	"github.com/speakeasy-api/gram/server/internal/remotesessions"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/usersessions/jwks"
)

const (
	testIdPIssuer       = "https://idp.example.test/tenant"
	testResourceIssuer  = "https://as.resource.example.test"
	testAudience        = "https://app.resource.example.test"
	testResource        = "https://api.resource.example.test/"
	testResourceClient  = "resource-client"
	testUpstreamSubject = "00u-upstream-subject"
)

func testSelection() selection {
	return selection{
		bindingID:        uuid.New(),
		generation:       1,
		remoteIssuerID:   uuid.New(),
		clientID:         uuid.New(),
		externalClientID: testResourceClient,
		issuer:           testResourceIssuer,
		resource:         testResource,
		scopes:           []string{"read", "write"},
		trustedIssuerID:  uuid.New(),
		trustedClientID:  uuid.New(),
		audience:         testAudience,
	}
}

// recordingPoster answers every grant with one response and records the forms.
type recordingPoster struct {
	mu    sync.Mutex
	body  map[string]any
	err   error
	forms []url.Values
}

func (p *recordingPoster) Post(_ context.Context, form url.Values) (remotesessions.TokenResponse, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.forms = append(p.forms, form)
	if p.err != nil {
		return remotesessions.TokenResponse{}, p.err
	}
	raw, err := json.Marshal(p.body)
	if err != nil {
		return remotesessions.TokenResponse{}, fmt.Errorf("encode fake token response: %w", err)
	}
	tok, err := remotesessions.DecodeTokenResponse(raw)
	if err != nil {
		return remotesessions.TokenResponse{}, fmt.Errorf("decode fake token response: %w", err)
	}
	return tok, nil
}

func (p *recordingPoster) form(t *testing.T) url.Values {
	t.Helper()
	p.mu.Lock()
	defer p.mu.Unlock()
	require.Len(t, p.forms, 1)
	return p.forms[0]
}

func testChainer(t *testing.T) (*Chainer, time.Time) {
	t.Helper()
	now := time.Now().UTC().Truncate(time.Second)
	return &Chainer{Governor: Governor{logger: testenv.NewLogger(t), db: nil, tokens: nil, delegation: nil, now: func() time.Time { return now }}, challenges: nil, keys: nil, locks: nil}, now
}

func TestExchange_RequestsIDJAGForTheResource(t *testing.T) {
	t.Parallel()
	idp := &recordingPoster{body: map[string]any{"access_token": "id-jag-value", "issued_token_type": oauthwire.TokenTypeIDJAG, "token_type": "N_A", "expires_in": 300}}
	grant, outcome := exchange(t.Context(), idp, "id-token-value", testSelection())
	require.True(t, outcome.Succeeded(), "outcome: %+v", outcome)
	require.Equal(t, "id-jag-value", grant)

	form := idp.form(t)
	require.Equal(t, oauthwire.GrantTypeTokenExchange, form.Get("grant_type"))
	require.Equal(t, "id-token-value", form.Get("subject_token"))
	require.Equal(t, oauthwire.TokenTypeIDToken, form.Get("subject_token_type"))
	require.Equal(t, oauthwire.TokenTypeIDJAG, form.Get("requested_token_type"))
	require.Equal(t, testAudience, form.Get("audience"), "audience is the selected ID-JAG audience, not the resource issuer")
	require.Equal(t, testResource, form.Get("resource"), "the canonical resource keeps its trailing slash")
	require.Equal(t, "read write", form.Get("scope"))
	require.NotContains(t, form.Encode(), testResourceClient, "the resource client is never sent to the identity provider")
}

func TestExchange_RejectsOtherIssuedTokenType(t *testing.T) {
	t.Parallel()
	idp := &recordingPoster{body: map[string]any{"access_token": "not-an-id-jag", "issued_token_type": "urn:ietf:params:oauth:token-type:access_token"}}
	_, outcome := exchange(t.Context(), idp, "id-token-value", testSelection())
	require.Equal(t, ReasonMalformedResponse, outcome.Reason)
	require.Equal(t, StageExchange, outcome.Stage)
}

func TestExchange_ClassifiesProviderRejection(t *testing.T) {
	t.Parallel()
	idp := &recordingPoster{err: &remotesessions.TokenEndpointError{StatusCode: http.StatusBadRequest, Code: "invalid_target", Transport: false, Signing: false}}
	_, outcome := exchange(t.Context(), idp, "id-token-value", testSelection())
	require.Equal(t, Outcome{Stage: StageExchange, Reason: ReasonInvalidTarget, Confidence: ConfidenceInferred, Retryable: false, Cached: false, Provider: ""}, outcome)
}

func TestRedeem_PresentsGrantAndDiscardsRefreshToken(t *testing.T) {
	t.Parallel()
	resourceAS := &recordingPoster{body: map[string]any{"access_token": "downstream-token", "token_type": "Bearer", "expires_in": 3600, "refresh_token": "downstream-refresh", "scope": "read write extra"}}
	c, now := testChainer(t)
	cred, outcome := c.redeem(t.Context(), testenv.NewLogger(t), resourceAS, "id-jag-value", testSelection())
	require.True(t, outcome.Succeeded(), "outcome: %+v", outcome)

	form := resourceAS.form(t)
	require.Equal(t, oauthwire.GrantTypeJWTBearer, form.Get("grant_type"))
	require.Equal(t, "id-jag-value", form.Get("assertion"))
	require.Empty(t, form.Get("subject_token"), "the ID token never reaches the resource authorization server")

	require.Equal(t, "downstream-token", cred.accessToken)
	require.Equal(t, now.Add(time.Hour), cred.expiresAt)
	require.True(t, cred.refreshObserved, "a returned refresh token is recorded as observed")
	require.Equal(t, []string{"read", "write", "extra"}, cred.grantedScopes)
}

func TestRedeem_RejectsUnusableResponses(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		body   map[string]any
		reason Reason
	}{
		{"narrowed scope", map[string]any{"access_token": "t", "token_type": "Bearer", "expires_in": 3600, "scope": "read"}, ReasonInsufficientScope},
		{"proof of possession token", map[string]any{"access_token": "t", "token_type": "DPoP", "expires_in": 3600}, ReasonMalformedResponse},
		{"no access token", map[string]any{"token_type": "Bearer", "expires_in": 3600}, ReasonMalformedResponse},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c, _ := testChainer(t)
			_, outcome := c.redeem(t.Context(), testenv.NewLogger(t), &recordingPoster{body: tc.body}, "id-jag-value", testSelection())
			require.Equal(t, tc.reason, outcome.Reason)
			require.Equal(t, StageRedemption, outcome.Stage)
		})
	}
}

func TestRedeem_BoundsReportedLifetime(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		body map[string]any
		want time.Duration
	}{
		{"unknown expiry is capped", map[string]any{"access_token": "opaque-token", "token_type": "Bearer"}, unknownExpiryLifetime},
		{"short-lived token is usable once", map[string]any{"access_token": "t", "token_type": "Bearer", "expires_in": 30}, 30 * time.Second},
		{"long-lived token is capped", map[string]any{"access_token": "t", "token_type": "Bearer", "expires_in": 86400}, maxAccessLifetime},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c, now := testChainer(t)
			cred, outcome := c.redeem(t.Context(), testenv.NewLogger(t), &recordingPoster{body: tc.body}, "id-jag-value", testSelection())
			require.True(t, outcome.Succeeded(), "outcome: %+v", outcome)
			require.Equal(t, now.Add(tc.want), cred.expiresAt)
		})
	}
}

func TestRedeem_OmittedScopeGrantsRequested(t *testing.T) {
	t.Parallel()
	c, _ := testChainer(t)
	cred, outcome := c.redeem(t.Context(), testenv.NewLogger(t), &recordingPoster{body: map[string]any{"access_token": "t", "token_type": "Bearer", "expires_in": 3600}}, "id-jag-value", testSelection())
	require.True(t, outcome.Succeeded(), "outcome: %+v", outcome)
	require.False(t, cred.refreshObserved)
	require.Equal(t, []string{"read", "write"}, cred.grantedScopes)
}

func TestClassifyEndpointError(t *testing.T) {
	t.Parallel()
	rejection := func(status int, code string) error {
		return &remotesessions.TokenEndpointError{StatusCode: status, Code: code, Transport: false, Signing: false}
	}
	for _, tc := range []struct {
		name       string
		err        error
		reason     Reason
		confidence Confidence
		retryable  bool
	}{
		{"transport", &remotesessions.TokenEndpointError{StatusCode: 0, Code: "", Transport: true, Signing: false}, ReasonTransientFailure, ConfidenceUnknown, true},
		{"signing", &remotesessions.TokenEndpointError{StatusCode: 0, Code: "", Transport: false, Signing: true}, ReasonTransientFailure, ConfidenceUnknown, true},
		{"server error", rejection(http.StatusBadGateway, ""), ReasonTransientFailure, ConfidenceInferred, true},
		{"rate limited", rejection(http.StatusTooManyRequests, ""), ReasonTransientFailure, ConfidenceInferred, true},
		{"invalid target", rejection(http.StatusBadRequest, "invalid_target"), ReasonInvalidTarget, ConfidenceInferred, false},
		{"unauthorized client", rejection(http.StatusBadRequest, "unauthorized_client"), ReasonScopePolicyDenied, ConfidenceInferred, false},
		{"access denied", rejection(http.StatusBadRequest, "access_denied"), ReasonAccessDenied, ConfidenceInferred, false},
		{"invalid client", rejection(http.StatusUnauthorized, "invalid_client"), ReasonInvalidClient, ConfidenceInferred, false},
		{"invalid grant stays ambiguous", rejection(http.StatusBadRequest, "invalid_grant"), ReasonInvalidGrant, ConfidenceUnknown, false},
		{"unknown code", rejection(http.StatusBadRequest, "something_else"), ReasonUnknownRejection, ConfidenceUnknown, false},
		{"undecodable success", errors.New("decode token response"), ReasonMalformedResponse, ConfidenceVerified, false},
		{"client assertion key missing", fmt.Errorf("sign client assertion: %w", remotesessions.ErrTokenEndpointConfiguration), ReasonConfigurationRequired, ConfidenceVerified, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, Outcome{Stage: StageRedemption, Reason: tc.reason, Confidence: tc.confidence, Retryable: tc.retryable, Cached: false, Provider: "", Submitted: tc.reason == ReasonTransientFailure}, classifyEndpointError(StageRedemption, tc.err))
		})
	}
}

func TestOutcome_CacheableAndApplicable(t *testing.T) {
	t.Parallel()
	require.True(t, newOutcome(StageExchange, ReasonInvalidTarget, ConfidenceInferred, false).cacheable())
	require.True(t, newOutcome(StageValidation, ReasonMalformedAssertion, ConfidenceVerified, false).cacheable())
	require.False(t, newOutcome(StageExchange, ReasonTransientFailure, ConfidenceInferred, true).cacheable(), "transient failures retry immediately")
	require.False(t, newOutcome(StageDelegation, ReasonReauthenticationRequired, ConfidenceVerified, false).cacheable(), "a fresh sign-in must take effect immediately")
	require.False(t, notApplicable.Applicable())
	require.False(t, bindingNotReady.Applicable())
	require.True(t, success.Applicable())
}

// claimsVerifier stands in for the identity provider's signature check: it
// decodes fixed claims under a fixed typ header, or fails with err.
type claimsVerifier struct {
	typ    string
	claims map[string]any
	err    error
}

func (v claimsVerifier) VerifyAssertion(_ context.Context, _ string, dest ...any) (jose.Header, error) {
	if v.err != nil {
		return jose.Header{}, v.err
	}
	raw, err := json.Marshal(v.claims)
	if err != nil {
		return jose.Header{}, fmt.Errorf("encode fake claims: %w", err)
	}
	for _, d := range dest {
		if err := json.Unmarshal(raw, d); err != nil {
			return jose.Header{}, fmt.Errorf("decode fake claims: %w", err)
		}
	}
	return jose.Header{ExtraHeaders: map[jose.HeaderKey]any{jose.HeaderType: v.typ}}, nil
}

func validGrantClaims(sel selection, now time.Time) map[string]any {
	return map[string]any{
		"iss": testIdPIssuer, "sub": testUpstreamSubject, "aud": sel.audience,
		"client_id": sel.externalClientID, "resource": sel.resource, "scope": "read write",
		"iat": now.Unix(), "exp": now.Add(5 * time.Minute).Unix(), "jti": uuid.NewString(),
	}
}

func TestValidateGrant_AcceptsBoundGrant(t *testing.T) {
	t.Parallel()
	c, now := testChainer(t)
	sel := testSelection()
	for _, typ := range []string{"oauth-id-jag+jwt", "application/oauth-id-jag+jwt"} {
		outcome := c.validateGrant(t.Context(), testenv.NewLogger(t), claimsVerifier{typ: typ, claims: validGrantClaims(sel, now), err: nil}, testIdPIssuer, "raw", testUpstreamSubject, sel)
		require.True(t, outcome.Succeeded(), "typ %q: %+v", typ, outcome)
	}
	arrayResource := validGrantClaims(sel, now)
	arrayResource["resource"] = []string{testResource}
	outcome := c.validateGrant(t.Context(), testenv.NewLogger(t), claimsVerifier{typ: "oauth-id-jag+jwt", claims: arrayResource, err: nil}, testIdPIssuer, "raw", testUpstreamSubject, sel)
	require.True(t, outcome.Succeeded(), "a single-element resource array names the same resource: %+v", outcome)

	issuerAudience := validGrantClaims(sel, now)
	issuerAudience["aud"] = testResourceIssuer
	outcome = c.validateGrant(t.Context(), testenv.NewLogger(t), claimsVerifier{typ: "oauth-id-jag+jwt", claims: issuerAudience, err: nil}, testIdPIssuer, "raw", testUpstreamSubject, sel)
	require.True(t, outcome.Succeeded(), "the resource authorization server's issuer is an accepted audience alongside a confirmed one: %+v", outcome)
}

func TestValidateGrant_RejectsUnboundClaims(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		typ    string
		mutate func(claims map[string]any, now time.Time)
	}{
		{"plain jwt type", "JWT", func(map[string]any, time.Time) {}},
		{"other issuer", "oauth-id-jag+jwt", func(c map[string]any, _ time.Time) { c["iss"] = "https://attacker.example.test" }},
		{"other audience", "oauth-id-jag+jwt", func(c map[string]any, _ time.Time) { c["aud"] = "https://other-as.example.test" }},
		{"several audiences", "oauth-id-jag+jwt", func(c map[string]any, _ time.Time) {
			c["aud"] = []string{testResourceIssuer, "https://other-as.example.test"}
		}},
		{"confirmed audience and issuer together", "oauth-id-jag+jwt", func(c map[string]any, _ time.Time) {
			c["aud"] = []string{testAudience, testResourceIssuer}
		}},
		{"other client", "oauth-id-jag+jwt", func(c map[string]any, _ time.Time) { c["client_id"] = "other-client" }},
		{"other resource", "oauth-id-jag+jwt", func(c map[string]any, _ time.Time) { c["resource"] = "https://api.resource.example.test" }},
		{"another human", "oauth-id-jag+jwt", func(c map[string]any, _ time.Time) { c["sub"] = "00u-someone-else" }},
		{"scope escalation", "oauth-id-jag+jwt", func(c map[string]any, _ time.Time) { c["scope"] = "read admin" }},
		{"expired", "oauth-id-jag+jwt", func(c map[string]any, now time.Time) { c["exp"] = now.Add(-5 * time.Minute).Unix() }},
		{"missing iat", "oauth-id-jag+jwt", func(c map[string]any, _ time.Time) { delete(c, "iat") }},
		{"excessive lifetime", "oauth-id-jag+jwt", func(c map[string]any, now time.Time) { c["exp"] = now.Add(time.Hour).Unix() }},
		{"issued long before expiry", "oauth-id-jag+jwt", func(c map[string]any, now time.Time) { c["iat"] = now.Add(-2 * time.Hour).Unix() }},
		{"null resource", "oauth-id-jag+jwt", func(c map[string]any, _ time.Time) { c["resource"] = nil }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c, now := testChainer(t)
			sel := testSelection()
			claims := validGrantClaims(sel, now)
			tc.mutate(claims, now)
			outcome := c.validateGrant(t.Context(), testenv.NewLogger(t), claimsVerifier{typ: tc.typ, claims: claims, err: nil}, testIdPIssuer, "raw", testUpstreamSubject, sel)
			require.Equal(t, Outcome{Stage: StageValidation, Reason: ReasonMalformedAssertion, Confidence: ConfidenceVerified, Retryable: false, Cached: false, Provider: ""}, outcome)
		})
	}
}

func TestValidateGrant_ClassifiesVerificationFailures(t *testing.T) {
	t.Parallel()
	c, _ := testChainer(t)
	sel := testSelection()
	forged := c.validateGrant(t.Context(), testenv.NewLogger(t), claimsVerifier{typ: "", claims: nil, err: errors.New("verify jwt signature")}, testIdPIssuer, "raw", testUpstreamSubject, sel)
	require.Equal(t, ReasonMalformedAssertion, forged.Reason)
	require.False(t, forged.Retryable)

	unavailable := c.validateGrant(t.Context(), testenv.NewLogger(t), claimsVerifier{typ: "", claims: nil, err: remotesessions.ErrJWTKeySetUnavailable}, testIdPIssuer, "raw", testUpstreamSubject, sel)
	require.Equal(t, ReasonTransientFailure, unavailable.Reason, "an unreadable key set says nothing about the grant")
	require.True(t, unavailable.Retryable)

	for _, fault := range []error{jwks.ErrKeyResolverFault, remotesessions.ErrIssuerKeySetMisconfigured} {
		local := c.validateGrant(t.Context(), testenv.NewLogger(t), claimsVerifier{typ: "", claims: nil, err: fault}, testIdPIssuer, "raw", testUpstreamSubject, sel)
		require.Equal(t, ReasonTransientFailure, local.Reason, "a fault inside Speakeasy says nothing about the grant")
		require.True(t, local.Retryable)
		require.True(t, local.Submitted, "the provider already issued this grant; it is not replayed")
	}
}

func TestGrantScopes_DropsOIDCReservedScopes(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		in   []string
		want []string
	}{
		{"discovery defaults", []string{"openid", "offline_access", "email", "profile"}, nil},
		{"mixed", []string{"openid", "read", "phone", "address", "write"}, []string{"read", "write"}},
		{"resource only", []string{"read"}, []string{"read"}},
		{"empty", nil, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, tc.want, remotesessions.GrantScopes(tc.in))
		})
	}
}

func TestExchange_OmitsScopeWhenOnlyOIDCScopesConfigured(t *testing.T) {
	t.Parallel()
	idp := &recordingPoster{body: map[string]any{"access_token": "id-jag-value", "issued_token_type": oauthwire.TokenTypeIDJAG, "token_type": "N_A", "expires_in": 300}}
	sel := testSelection()
	sel.scopes = remotesessions.GrantScopes([]string{"openid", "offline_access", "email", "profile"})
	_, outcome := exchange(t.Context(), idp, "id-token-value", sel)
	require.True(t, outcome.Succeeded(), "outcome: %+v", outcome)
	require.False(t, idp.form(t).Has("scope"))
}

func TestExchange_SendsOnlyResourceScopes(t *testing.T) {
	t.Parallel()
	idp := &recordingPoster{body: map[string]any{"access_token": "id-jag-value", "issued_token_type": oauthwire.TokenTypeIDJAG, "token_type": "N_A", "expires_in": 300}}
	sel := testSelection()
	sel.scopes = remotesessions.GrantScopes([]string{"openid", "read", "offline_access"})
	_, outcome := exchange(t.Context(), idp, "id-token-value", sel)
	require.True(t, outcome.Succeeded(), "outcome: %+v", outcome)
	require.Equal(t, "read", idp.form(t).Get("scope"))
}

func TestFilteredScopes_AcceptGrantAndRedemption(t *testing.T) {
	t.Parallel()
	c, now := testChainer(t)
	sel := testSelection()
	sel.scopes = remotesessions.GrantScopes([]string{"openid", "read", "offline_access"})

	claims := validGrantClaims(sel, now)
	claims["scope"] = "read"
	outcome := c.validateGrant(t.Context(), testenv.NewLogger(t), claimsVerifier{typ: "oauth-id-jag+jwt", claims: claims, err: nil}, testIdPIssuer, "raw", testUpstreamSubject, sel)
	require.True(t, outcome.Succeeded(), "grant: %+v", outcome)

	resourceAS := &recordingPoster{body: map[string]any{"access_token": "downstream-token", "token_type": "Bearer", "expires_in": 3600, "scope": "read"}}
	cred, outcome := c.redeem(t.Context(), testenv.NewLogger(t), resourceAS, "grant", sel)
	require.True(t, outcome.Succeeded(), "redeem: %+v", outcome)
	require.Equal(t, []string{"read"}, cred.grantedScopes)
	require.False(t, resourceAS.form(t).Has("scope"))
}

func TestFilteredScopes_EmptySetKeepsConfiguredCeiling(t *testing.T) {
	t.Parallel()
	c, now := testChainer(t)
	sel := testSelection()
	sel.configuredScopes = []string{"openid", "email"}
	sel.scopes = remotesessions.GrantScopes(sel.configuredScopes)

	for _, tc := range []struct {
		scope any
		ok    bool
	}{{nil, true}, {"openid", true}, {"openid email", true}, {"read", false}, {"openid admin", false}} {
		claims := validGrantClaims(sel, now)
		delete(claims, "scope")
		if tc.scope != nil {
			claims["scope"] = tc.scope
		}
		outcome := c.validateGrant(t.Context(), testenv.NewLogger(t), claimsVerifier{typ: "oauth-id-jag+jwt", claims: claims, err: nil}, testIdPIssuer, "raw", testUpstreamSubject, sel)
		if tc.ok {
			require.True(t, outcome.Succeeded(), "scope %v: %+v", tc.scope, outcome)
			continue
		}
		require.Equal(t, ReasonMalformedAssertion, outcome.Reason, "scope %v exceeds the configured set", tc.scope)
	}

	resourceAS := &recordingPoster{body: map[string]any{"access_token": "downstream-token", "token_type": "Bearer", "expires_in": 3600}}
	cred, outcome := c.redeem(t.Context(), testenv.NewLogger(t), resourceAS, "grant", sel)
	require.True(t, outcome.Succeeded(), "redeem: %+v", outcome)
	require.Empty(t, cred.grantedScopes)
}

func TestValidateGrant_ScopeMismatchIsAScopeFailure(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		scope  any
		reason Reason
	}{
		{"omitted", nil, ReasonInsufficientScope},
		{"empty", "", ReasonInsufficientScope},
		{"narrowed", "read", ReasonInsufficientScope},
		{"escalated", "read write admin", ReasonMalformedAssertion},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c, now := testChainer(t)
			sel := testSelection()
			claims := validGrantClaims(sel, now)
			delete(claims, "scope")
			if tc.scope != nil {
				claims["scope"] = tc.scope
			}
			outcome := c.validateGrant(t.Context(), testenv.NewLogger(t), claimsVerifier{typ: "oauth-id-jag+jwt", claims: claims, err: nil}, testIdPIssuer, "raw", testUpstreamSubject, sel)
			require.Equal(t, Outcome{Stage: StageValidation, Reason: tc.reason, Confidence: ConfidenceVerified, Retryable: false, Cached: false, Provider: ""}, outcome)
			require.True(t, outcome.cacheable())
		})
	}
}

func TestRedeem_LogsScopesWhenTokenLacksRequestedScope(t *testing.T) {
	t.Parallel()
	c, _ := testChainer(t)
	var buf bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&buf, nil))
	resourceAS := &recordingPoster{body: map[string]any{"access_token": "downstream-token", "token_type": "Bearer", "expires_in": 3600, "scope": "profile other"}}
	_, outcome := c.redeem(t.Context(), logger, resourceAS, "grant", testSelection())
	require.Equal(t, ReasonInsufficientScope, outcome.Reason)

	var entry map[string]any
	require.NoError(t, json.Unmarshal(buf.Bytes(), &entry))
	require.Equal(t, "WARN", entry["level"])
	require.Equal(t, "read write", entry[string(attr.OAuthScopeKey)])
	require.Equal(t, []any{"profile", "other"}, entry[string(attr.OAuthScopeGrantedKey)])
	require.Equal(t, testResource, entry[string(attr.OAuthResourceKey)])
	require.NotContains(t, buf.String(), "downstream-token")
}

func TestAcquisitionFailure_LogsProviderDescriptionOnly(t *testing.T) {
	t.Parallel()
	outcome := classifyEndpointError(StageRedemption, &remotesessions.TokenEndpointError{StatusCode: http.StatusBadRequest, Code: "invalid_grant", Description: "No seat was found for this user", Transport: false, Signing: false})
	require.Equal(t, ReasonInvalidGrant, outcome.Reason)
	require.Equal(t, "No seat was found for this user", outcome.providerDescription)

	var buf bytes.Buffer
	logAcquisitionFailure(t.Context(), slog.New(slog.NewJSONHandler(&buf, nil)), outcome, selection{scopes: []string{"read", "write"}})
	var entry map[string]any
	require.NoError(t, json.Unmarshal(buf.Bytes(), &entry))
	require.Equal(t, "WARN", entry["level"])
	require.Equal(t, "No seat was found for this user", entry[string(attr.OAuthErrorDescriptionKey)])
	require.Equal(t, "read write", entry[string(attr.OAuthScopeKey)])
	require.Equal(t, "ema_binding", entry[string(attr.OAuthScopeSourceKey)])

	wire, err := json.Marshal(attemptResult{Outcome: outcome, FinishedAt: time.Time{}})
	require.NoError(t, err)
	require.NotContains(t, string(wire), "No seat", "serialized outcomes never carry provider text")
}

// A refusal that links a page logs its description without the link.
func TestAcquisitionFailure_LogsProviderDescriptionWithoutLinks(t *testing.T) {
	t.Parallel()
	description := "Your account for Docs isn't connected, or its connection has expired. Open https://mcp.example.test/mcp/docs/connect/first-party to connect it, then try again."
	outcome := classifyEndpointError(StageRedemption, &remotesessions.TokenEndpointError{StatusCode: http.StatusBadRequest, Code: "setup_required", Description: description, Transport: false, Signing: false})

	var buf bytes.Buffer
	logAcquisitionFailure(t.Context(), slog.New(slog.NewJSONHandler(&buf, nil)), outcome, selection{scopes: []string{"read"}})
	require.NotContains(t, buf.String(), "example.test")
	var entry map[string]any
	require.NoError(t, json.Unmarshal(buf.Bytes(), &entry))
	require.Equal(t, "Your account for Docs isn't connected, or its connection has expired. Open [link] to connect it, then try again.", entry[string(attr.OAuthErrorDescriptionKey)])
}

// A route store outage stays retryable here, and isn't read as a bad provider answer.
func TestClassifyEndpointError_RouteStoreOutageIsRetryable(t *testing.T) {
	t.Parallel()

	outcome := classifyEndpointError(StageRedemption, fmt.Errorf("post token: %w: %w", tunnelrouting.ErrRouteStoreUnavailable, errors.New("redis down")))
	require.Equal(t, ReasonTransientFailure, outcome.Reason)
	require.True(t, outcome.Retryable)
	require.False(t, outcome.Submitted, "nothing reached the provider")
}

func TestIdentityProviderLoadOutcome_SignerOutageIsRetryable(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		err       error
		reason    Reason
		retryable bool
	}{
		"signer outage":  {err: errors.Join(remotesessions.ErrFederatedUnavailable, remotesessions.ErrFederatedSigning), reason: ReasonTransientFailure, retryable: true},
		"signing failed": {err: remotesessions.ErrFederatedSigning, reason: ReasonConfigurationRequired, retryable: false},
		"configuration":  {err: remotesessions.ErrFederatedConfiguration, reason: ReasonConfigurationRequired, retryable: false},
		"other":          {err: errors.New("read failed"), reason: ReasonTransientFailure, retryable: true},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			outcome := identityProviderLoadOutcome(tc.err)
			require.Equal(t, tc.reason, outcome.Reason)
			require.Equal(t, tc.retryable, outcome.Retryable)
		})
	}
}

func TestWithoutLinks(t *testing.T) {
	t.Parallel()

	for in, want := range map[string]string{
		"Open https://app.example.test/connect?state=abc to connect it.": "Open [link] to connect it.",
		"See (https://example.test/x).":                                  "See ([link]).",
		"Visit www.example.test/x now":                                   "Visit [link] now",
		"Go to example.test/path, then retry.":                           "Go to [link], then retry.",
		"Contact support.example.test.":                                  "Contact [link].",
		"Email mailto:someone@example.test or call tel:+15550100.":       "Email [link] or call [link].",
		"Use v1.2, e.g. the default.":                                    "Use v1.2, e.g. the default.",
		"invalid_grant. No seat was found for this user":                 "invalid_grant. No seat was found for this user",
		"Retry at 10:30. Note: scope is missing.":                        "Retry at 10:30. Note: scope is missing.",
	} {
		require.Equal(t, want, withoutLinks(in), in)
	}
}
