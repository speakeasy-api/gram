// End-to-end coverage of the per-issuer request strategy: scopes, RFC 8707 resource, RFC 9207 iss.

package remotesessions_test

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/repo"
)

const syntheticIssuerURL = "https://idp.example.com"

// scopeOf returns the scope parameter on an authorize redirect.
func scopeOf(t *testing.T, authURL string) string {
	t.Helper()
	parsed, err := url.Parse(authURL)
	require.NoError(t, err)
	return parsed.Query().Get("scope")
}

// stateOf returns the state parameter on an authorize redirect.
func stateOf(t *testing.T, authURL string) string {
	t.Helper()
	parsed, err := url.Parse(authURL)
	require.NoError(t, err)
	state := parsed.Query().Get("state")
	require.NotEmpty(t, state)
	return state
}

// scopelessToken answers every exchange with a token response that omits
// scope, so the session records what was requested.
func scopelessToken(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write([]byte(`{"access_token":"access","refresh_token":"refresh","token_type":"Bearer","expires_in":3600}`))
}

// scopedToken answers every exchange with a token response that names the
// granted scope.
func scopedToken(scope string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"access_token":"access","token_type":"Bearer","expires_in":3600,"scope":"` + scope + `"}`))
	}
}

func TestRemoteLogin_ClientScopeIsSentAsSet(t *testing.T) {
	t.Parallel()

	// An operator's client scope is never widened, even with openid advertised.
	_, advertised := newSyntheticExpiryEnv(t, "openid-advertised", scopelessToken,
		withIssuerScopes("channels:history", "openid"),
		withClientScope("channels:history"),
	)
	require.Equal(t, "channels:history", scopeOf(t, advertised.authURL))
	// RFC 6749 §5.1: no scope in the response means the requested scope was
	// granted, and that is what the session carries for the consent page.
	require.Equal(t, []string{"channels:history"}, advertised.session.Scopes)

	_, chosen := newSyntheticExpiryEnv(t, "openid-chosen", scopelessToken,
		withIssuerScopes("channels:history", "openid"),
		withClientScope("channels:history", "openid"),
	)
	require.Equal(t, "channels:history openid", scopeOf(t, chosen.authURL))
}

func TestRemoteLogin_OfflineAccessRequestedOnlyWhenAdvertised(t *testing.T) {
	t.Parallel()

	_, advertised := newSyntheticExpiryEnv(t, "offline-advertised", scopelessToken,
		withIssuerScopes("read", "offline_access"),
	)
	require.Equal(t, "read offline_access", scopeOf(t, advertised.authURL))
	require.True(t, advertised.session.RefreshTokenOrgEncrypted.Valid, "the refresh token the offline grant returns is stored")

	_, silent := newSyntheticExpiryEnv(t, "offline-silent", scopelessToken,
		withIssuerScopes("read"),
	)
	require.Equal(t, "read", scopeOf(t, silent.authURL))
}

func TestRemoteLogin_ScopeOverrideIsRequestedVerbatim(t *testing.T) {
	t.Parallel()

	_, env := newSyntheticExpiryEnv(t, "scope-override", scopelessToken,
		withIssuerScopes("channels:history", "openid", "offline_access"),
		withScopeOverride("custom:one", "custom:two"),
	)
	require.Equal(t, "custom:one custom:two", scopeOf(t, env.authURL))
	require.Equal(t, []string{"custom:one", "custom:two"}, env.session.Scopes)

	// Without discovery the override still beats the client's own scope.
	_, legacy := newSyntheticExpiryEnv(t, "scope-override-client-legacy", scopelessToken,
		withIssuerScopes("channels:history", "openid", "offline_access"),
		withClientScope("channels:history"),
		withScopeOverride("custom:one", "custom:two"),
	)
	require.Equal(t, "custom:one custom:two", scopeOf(t, legacy.authURL))

	// With discovery a client with its own scope keeps it; the override is the issuer-wide fallback.
	_, scoped := newSyntheticExpiryEnv(t, "scope-override-client", scopelessToken,
		withIssuerScopes("channels:history", "openid", "offline_access"),
		withClientScope("channels:history"),
		withScopeOverride("custom:one", "custom:two"),
		withProber(),
	)
	require.Equal(t, "channels:history", scopeOf(t, scoped.authURL))
}

// Empty scopes_supported adds nothing; the NULL case exists only on Client (TestClientRequestedScopes).
func TestRemoteLogin_EmptyIssuerScopesAddNothing(t *testing.T) {
	t.Parallel()

	_, withClient := newSyntheticExpiryEnv(t, "issuer-scopes-empty-client", scopelessToken,
		withIssuerScopes([]string{}...),
		withClientScope("read"),
	)
	require.Equal(t, "read", scopeOf(t, withClient.authURL))
	require.Equal(t, []string{"read"}, withClient.session.Scopes)

	_, alone := newSyntheticExpiryEnv(t, "issuer-scopes-empty-alone", scopelessToken, withIssuerScopes([]string{}...))
	parsed, err := url.Parse(alone.authURL)
	require.NoError(t, err)
	require.False(t, parsed.Query().Has("scope"), "no scope parameter is sent when nothing is configured")
	require.Empty(t, alone.session.Scopes)
}

// RFC 6749 §5.1: a response scope wins; an omitted one means the request was granted as is.
func TestRemoteLoginCallback_StoresResponseScopeOverRequestedScope(t *testing.T) {
	t.Parallel()

	_, granted := newSyntheticExpiryEnv(t, "scope-response-differs", scopedToken("channels:history"),
		withIssuerScopes("channels:history", "openid"),
	)
	require.Equal(t, "channels:history openid", scopeOf(t, granted.authURL))
	require.Equal(t, []string{"channels:history"}, granted.session.Scopes, "the response's scope is what the session records")

	_, omitted := newSyntheticExpiryEnv(t, "scope-response-omitted", scopelessToken,
		withIssuerScopes("channels:history", "openid"),
	)
	require.Equal(t, []string{"channels:history", "openid"}, omitted.session.Scopes, "an omitted scope records the requested set")
}

// A token endpoint that answers invalid_target while the resource parameter
// is present, and succeeds without it.
func resourceRejectingToken(exchanges *atomic.Int64) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		exchanges.Add(1)
		w.Header().Set("Content-Type", "application/json")
		if r.PostForm.Get("resource") != "" {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":"invalid_target","error_description":"resource is not recognised"}`))
			return
		}
		_, _ = w.Write([]byte(`{"access_token":"access","token_type":"Bearer","expires_in":3600}`))
	}
}

// A token endpoint that answers invalid_target to every exchange, resource or
// not.
func alwaysInvalidTargetToken(exchanges *atomic.Int64) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		exchanges.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":"invalid_target","error_description":"no"}`))
	}
}

// retryLocation asserts the callback answered with a fresh authorize redirect
// that omits the resource parameter, and returns its state.
func retryLocation(t *testing.T, w interface{ Header() http.Header }) string {
	t.Helper()
	loc, err := url.Parse(w.Header().Get("Location"))
	require.NoError(t, err)
	require.Equal(t, syntheticIssuerURL+"/authorize", loc.Scheme+"://"+loc.Host+loc.Path)
	require.Empty(t, loc.Query().Get("resource"), "the retry leg must not send resource")
	state := loc.Query().Get("state")
	require.NotEmpty(t, state)
	return state
}

// resourceIndicatorFlag reads the issuer's stored resource_indicator_supported.
func resourceIndicatorFlag(t *testing.T, ctx context.Context, env syntheticExpiryEnv) pgtype.Bool {
	t.Helper()
	return issuerResourceIndicatorFlag(t, ctx, env.q, env.issuerID, env.projectID, env.organizationID)
}

func issuerResourceIndicatorFlag(t *testing.T, ctx context.Context, q *repo.Queries, issuerID, projectID uuid.UUID, organizationID string) pgtype.Bool {
	t.Helper()
	issuer, err := q.GetRemoteSessionIssuerByID(ctx, repo.GetRemoteSessionIssuerByIDParams{
		ID:                    issuerID,
		ProjectID:             conv.ToNullUUID(projectID),
		OrganizationID:        conv.ToPGText(organizationID),
		IncludeOrganizational: true,
		IncludeGlobal:         true,
	})
	require.NoError(t, err)
	return issuer.ResourceIndicatorSupported
}

func TestRemoteLoginCallback_InvalidTargetAtTokenEndpointRetriesWithoutResource(t *testing.T) {
	t.Parallel()

	const resource = "https://member.example.com/mcp"
	var exchanges atomic.Int64
	ctx, env, first, err := driveSyntheticLogin(t, "invalid-target-token", resourceRejectingToken(&exchanges), withResource(resource))
	require.NoError(t, err, "an invalid_target answer is recovered, not surfaced")
	require.Equal(t, http.StatusSeeOther, first.Code)
	require.Equal(t, int64(1), exchanges.Load())
	state := retryLocation(t, first)
	require.False(t, resourceIndicatorFlag(t, ctx, env).Valid)

	second, err := env.callback(t, "code=upstream-code-2&state="+url.QueryEscape(state))
	require.NoError(t, err)
	require.Equal(t, http.StatusSeeOther, second.Code)
	require.Contains(t, second.Header().Get("Location"), "/connect?state=", "the retry leg completes the login")
	require.Equal(t, int64(2), exchanges.Load())
	require.False(t, resourceIndicatorFlag(t, ctx, env).Valid, "invalid_target may reject this resource alone, so a login never writes the issuer's flag")

	session, err := env.q.GetActiveRemoteSession(ctx, repo.GetActiveRemoteSessionParams{
		SubjectUrn:            env.subject,
		RemoteSessionClientID: env.clientID,
	})
	require.NoError(t, err)
	require.Equal(t, resource, session.Resource.String, "the resource is still recorded so the grant stays routable")
}

// An issuer set to send no scope strips a scope baked into its authorization
// endpoint on both legs of an invalid_target retry.
func TestRemoteLoginCallback_InvalidTargetRetryKeepsScopeOmission(t *testing.T) {
	t.Parallel()

	var exchanges atomic.Int64
	_, env, first, err := driveSyntheticLogin(t, "invalid-target-omit", resourceRejectingToken(&exchanges),
		withResource("https://member.example.com/mcp"),
		withIssuerScopes("baked", "other"),
		withOmitScopeFallback(),
		withAuthorizeQuery("?scope=baked"),
	)
	require.NoError(t, err)
	firstLeg, err := url.Parse(env.authURL)
	require.NoError(t, err)
	require.False(t, firstLeg.Query().Has("scope"), "the first leg strips the endpoint's scope")

	retryLocation(t, first)
	retryLeg, err := url.Parse(first.Header().Get("Location"))
	require.NoError(t, err)
	require.False(t, retryLeg.Query().Has("scope"), "the retry leg keeps the omission")
}

// A second invalid_target fails the login rather than minting a third leg, and records nothing.
func TestRemoteLoginCallback_InvalidTargetOnRetryLegIsRefused(t *testing.T) {
	t.Parallel()

	const resource = "https://member.example.com/mcp"
	var exchanges atomic.Int64
	ctx, env, first, err := driveSyntheticLogin(t, "invalid-target-retry-leg", alwaysInvalidTargetToken(&exchanges), withResource(resource))
	require.NoError(t, err)
	require.Equal(t, http.StatusSeeOther, first.Code)
	require.Equal(t, int64(1), exchanges.Load())
	state := retryLocation(t, first)

	second, err := env.callback(t, "code=upstream-code-2&state="+url.QueryEscape(state))
	require.Error(t, err)
	require.Empty(t, second.Header().Get("Location"), "no second retry is minted")
	require.Equal(t, int64(2), exchanges.Load())
	require.False(t, resourceIndicatorFlag(t, ctx, env).Valid)

	_, err = env.q.GetActiveRemoteSession(ctx, repo.GetActiveRemoteSessionParams{
		SubjectUrn:            env.subject,
		RemoteSessionClientID: env.clientID,
	})
	require.Error(t, err, "no session is stored for a login that failed")
}

// A leg that never sent a resource has nothing to drop: invalid_target is then
// a denial like any other, from either endpoint.
func TestRemoteLoginCallback_InvalidTargetWithoutResourceIsDenied(t *testing.T) {
	t.Parallel()

	var exchanges atomic.Int64
	ctx, env, w, err := driveSyntheticLogin(t, "invalid-target-no-resource-token", alwaysInvalidTargetToken(&exchanges))
	require.Error(t, err)
	require.Empty(t, w.Header().Get("Location"))
	require.Equal(t, int64(1), exchanges.Load())
	require.False(t, resourceIndicatorFlag(t, ctx, env).Valid)

	ctx, env, w, err = driveSyntheticLogin(t, "invalid-target-no-resource-authorize", alwaysInvalidTargetToken(&exchanges),
		withCallbackQuery(func(q url.Values) {
			q.Del("code")
			q.Set("error", "invalid_target")
		}),
	)
	require.Error(t, err)
	require.Empty(t, w.Header().Get("Location"))
	require.Equal(t, int64(1), exchanges.Load(), "no code was exchanged")
	require.False(t, resourceIndicatorFlag(t, ctx, env).Valid)
}

func TestRemoteLoginCallback_InvalidTargetOnAuthorizeRedirectRetriesOnce(t *testing.T) {
	t.Parallel()

	const resource = "https://member.example.com/mcp"
	var exchanges atomic.Int64
	ctx, env, first, err := driveSyntheticLogin(t, "invalid-target-authorize", resourceRejectingToken(&exchanges),
		withResource(resource),
		withCallbackQuery(func(q url.Values) {
			q.Del("code")
			q.Set("error", "invalid_target")
		}),
	)
	require.NoError(t, err)
	require.Equal(t, http.StatusSeeOther, first.Code)
	require.Equal(t, int64(0), exchanges.Load(), "no code was exchanged")
	state := retryLocation(t, first)
	require.False(t, resourceIndicatorFlag(t, ctx, env).Valid)

	// The retry leg is refused too: that is a denial like any other, never a
	// second retry, and still nothing is recorded.
	second, err := env.callback(t, "error=invalid_target&state="+url.QueryEscape(state))
	require.Error(t, err)
	require.Empty(t, second.Header().Get("Location"))
	require.Equal(t, int64(0), exchanges.Load())
	require.False(t, resourceIndicatorFlag(t, ctx, env).Valid)
}

func TestRemoteLoginCallback_InvalidTargetRetryKeepsForwardedClientName(t *testing.T) {
	t.Parallel()

	var exchanges atomic.Int64
	_, _, first, err := driveSyntheticLogin(t, "invalid-target-client-name", resourceRejectingToken(&exchanges),
		withResource("https://member.example.com/mcp"),
		withForwardClientName(),
		withParentClientName("Example Client"),
	)
	require.NoError(t, err)
	retryLocation(t, first)
	loc, err := url.Parse(first.Header().Get("Location"))
	require.NoError(t, err)
	require.Equal(t, "Example Client", loc.Query().Get("speakeasy_client_name"))
}

// A successful retry after a redirect invalid_target completes the login and writes nothing.
func TestRemoteLoginCallback_InvalidTargetOnAuthorizeRedirectRetrySucceedsWithoutRecording(t *testing.T) {
	t.Parallel()

	const resource = "https://member.example.com/mcp"
	var exchanges atomic.Int64
	ctx, env, first, err := driveSyntheticLogin(t, "invalid-target-authorize-ok", resourceRejectingToken(&exchanges),
		withResource(resource),
		withCallbackQuery(func(q url.Values) {
			q.Del("code")
			q.Set("error", "invalid_target")
		}),
	)
	require.NoError(t, err)
	require.Equal(t, http.StatusSeeOther, first.Code)
	state := retryLocation(t, first)
	require.False(t, resourceIndicatorFlag(t, ctx, env).Valid)

	second, err := env.callback(t, "code=upstream-code-2&state="+url.QueryEscape(state))
	require.NoError(t, err)
	require.Equal(t, http.StatusSeeOther, second.Code)
	require.Contains(t, second.Header().Get("Location"), "/connect?state=", "the retry leg completes the login")
	require.Equal(t, int64(1), exchanges.Load())
	require.False(t, resourceIndicatorFlag(t, ctx, env).Valid, "a login never writes the issuer's flag")

	session, err := env.q.GetActiveRemoteSession(ctx, repo.GetActiveRemoteSessionParams{
		SubjectUrn:            env.subject,
		RemoteSessionClientID: env.clientID,
	})
	require.NoError(t, err)
	require.Equal(t, resource, session.Resource.String)
}

// A platform-catalog issuer retries the same way, and its shared row is never written either.
func TestRemoteLoginCallback_InvalidTargetOnCatalogIssuerRetriesWithoutRecording(t *testing.T) {
	t.Parallel()

	const resource = "https://member.example.com/mcp"
	var exchanges atomic.Int64
	ctx, env, first, err := driveSyntheticLogin(t, "invalid-target-global", resourceRejectingToken(&exchanges),
		withResource(resource),
		withGlobalIssuer(),
	)
	require.NoError(t, err)
	require.Equal(t, http.StatusSeeOther, first.Code)
	state := retryLocation(t, first)

	second, err := env.callback(t, "code=upstream-code-2&state="+url.QueryEscape(state))
	require.NoError(t, err)
	require.Equal(t, http.StatusSeeOther, second.Code)
	require.Contains(t, second.Header().Get("Location"), "/connect?state=")
	require.Equal(t, int64(2), exchanges.Load())
	require.False(t, resourceIndicatorFlag(t, ctx, env).Valid, "a login never writes the issuer's flag, catalog or tenant")

	session, err := env.q.GetActiveRemoteSession(ctx, repo.GetActiveRemoteSessionParams{
		SubjectUrn:            env.subject,
		RemoteSessionClientID: env.clientID,
	})
	require.NoError(t, err)
	require.Equal(t, resource, session.Resource.String)
}

func TestRemoteLogin_OperatorFalseOmitsResourceButRecordsIt(t *testing.T) {
	t.Parallel()

	const resource = "https://member.example.com/mcp"
	var exchanges atomic.Int64
	_, env := newSyntheticExpiryEnv(t, "resource-unsupported", resourceRejectingToken(&exchanges),
		withResource(resource),
		withResourceIndicatorSupported(false),
	)
	parsed, err := url.Parse(env.authURL)
	require.NoError(t, err)
	require.Empty(t, parsed.Query().Get("resource"))
	require.Equal(t, int64(1), exchanges.Load(), "the first exchange already succeeds without resource")
	require.Equal(t, resource, env.session.Resource.String)
}

func TestRemoteLoginCallback_IssRequiredWhenIssuerAdvertisesIt(t *testing.T) {
	t.Parallel()

	var exchanges atomic.Int64
	counting := func(w http.ResponseWriter, r *http.Request) {
		exchanges.Add(1)
		scopelessToken(w, r)
	}

	_, _, w, err := driveSyntheticLogin(t, "iss-absent", counting, withIssParameterSupported(true))
	require.Error(t, err)
	require.NotEqual(t, http.StatusSeeOther, w.Code)

	_, _, w, err = driveSyntheticLogin(t, "iss-mismatch", counting,
		withIssParameterSupported(true),
		withCallbackQuery(func(q url.Values) { q.Set("iss", "https://attacker.example.com") }),
	)
	require.Error(t, err)
	require.NotEqual(t, http.StatusSeeOther, w.Code)
	require.Equal(t, int64(0), exchanges.Load(), "a rejected callback never burns the code")

	_, env := newSyntheticExpiryEnv(t, "iss-match", counting,
		withIssParameterSupported(true),
		withCallbackQuery(func(q url.Values) { q.Set("iss", syntheticIssuerURL) }),
	)
	require.Equal(t, int64(1), exchanges.Load())
	require.NotEqual(t, uuid.Nil, env.session.ID)
}

// Retained legacy metadata cannot replace the configured issuer in RFC 9207 checks.
func TestRemoteLoginCallback_IssMetadataCannotOverrideStoredIdentifier(t *testing.T) {
	t.Parallel()
	advertised := withIssuerMetadata(`{"issuer":"` + syntheticIssuerURL + `/"}`)
	_, env := newSyntheticExpiryEnv(t, "iss-stored-match", scopelessToken,
		withIssParameterSupported(true), advertised,
		withCallbackQuery(func(q url.Values) { q.Set("iss", syntheticIssuerURL) }),
	)
	require.NotEqual(t, uuid.Nil, env.session.ID)
	_, _, w, err := driveSyntheticLogin(t, "iss-legacy-mismatch", scopelessToken,
		withIssParameterSupported(true), advertised,
		withCallbackQuery(func(q url.Values) { q.Set("iss", syntheticIssuerURL+"/") }),
	)
	require.Error(t, err, "a legacy document cannot override the configured identifier")
	require.NotEqual(t, http.StatusSeeOther, w.Code)
}

// Without metadata, the stored identifier is still exact, including trailing slashes.
func TestRemoteLoginCallback_IssPreservesTrailingSlashOnStoredURL(t *testing.T) {
	t.Parallel()
	_, env := newSyntheticExpiryEnv(t, "iss-stored-slash", scopelessToken,
		withIssuerURL(syntheticIssuerURL+"/"),
		withIssParameterSupported(true),
		withCallbackQuery(func(q url.Values) { q.Set("iss", syntheticIssuerURL+"/") }),
	)
	require.NotEqual(t, uuid.Nil, env.session.ID)
	for _, issuer := range []string{syntheticIssuerURL, "https://attacker.example.com"} {
		_, _, w, err := driveSyntheticLogin(t, "iss-stored-slash-mismatch", scopelessToken,
			withIssuerURL(syntheticIssuerURL+"/"),
			withIssParameterSupported(true),
			withCallbackQuery(func(q url.Values) { q.Set("iss", issuer) }),
		)
		require.Error(t, err)
		require.NotEqual(t, http.StatusSeeOther, w.Code)
	}
}

func TestRemoteLoginCallback_IssIgnoredWhenIssuerDoesNotAdvertiseIt(t *testing.T) {
	t.Parallel()

	wrongIss := withCallbackQuery(func(q url.Values) { q.Set("iss", "https://attacker.example.com") })

	_, unknown := newSyntheticExpiryEnv(t, "iss-unknown", scopelessToken, wrongIss)
	require.NotEqual(t, uuid.Nil, unknown.session.ID)

	_, unsupported := newSyntheticExpiryEnv(t, "iss-unsupported", scopelessToken, withIssParameterSupported(false), wrongIss)
	require.NotEqual(t, uuid.Nil, unsupported.session.ID)
}

func TestRemoteLoginCallback_RejectedIssLogsWhatArrived(t *testing.T) {
	t.Parallel()

	const wrongIssuer = "https://attacker.example.com"
	cases := []struct {
		name      string
		slug      string
		editQuery func(url.Values)
		wantLog   []string
	}{
		{
			name:      "absent",
			slug:      "iss-log-absent",
			editQuery: func(url.Values) {},
			wantLog:   []string{`"gram.oauth.failure_reason":"issuer_absent"`},
		},
		{
			name:      "different",
			slug:      "iss-log-different",
			editQuery: func(q url.Values) { q.Set("iss", wrongIssuer) },
			wantLog:   []string{`"gram.oauth.failure_reason":"issuer_mismatch"`, `"gram.oauth.response_issuer":"` + wrongIssuer + `"`},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			var logs bytes.Buffer
			_, env, _, err := driveSyntheticLogin(t, tc.slug, scopelessToken,
				withIssParameterSupported(true),
				withCallbackQuery(tc.editQuery),
				withLogger(slog.New(slog.NewJSONHandler(&logs, nil))),
			)
			require.ErrorContains(t, err, "expected issuer")
			env.mgr.WaitIdentityRestatements()

			for _, want := range tc.wantLog {
				require.Contains(t, logs.String(), want)
			}
		})
	}
}

func TestRemoteLoginCallback_UnadvertisedIssIsLoggedAndNotEnforced(t *testing.T) {
	t.Parallel()

	const unadvertisedIssuer = "https://other.example.com"
	var logs bytes.Buffer
	_, env := newSyntheticExpiryEnv(t, "iss-log-unadvertised", scopelessToken,
		withIssParameterSupported(false),
		withCallbackQuery(func(q url.Values) { q.Set("iss", unadvertisedIssuer) }),
		withLogger(slog.New(slog.NewJSONHandler(&logs, nil))),
	)
	env.mgr.WaitIdentityRestatements()

	require.NotEqual(t, uuid.Nil, env.session.ID)
	require.Contains(t, logs.String(), `"gram.oauth.response_issuer":"`+unadvertisedIssuer+`"`)
}

func TestRemoteLoginCallback_AbsentUnadvertisedIssIsNotLogged(t *testing.T) {
	t.Parallel()

	var logs bytes.Buffer
	_, env := newSyntheticExpiryEnv(t, "iss-log-silent", scopelessToken,
		withIssParameterSupported(false),
		withLogger(slog.New(slog.NewJSONHandler(&logs, nil))),
	)
	env.mgr.WaitIdentityRestatements()

	require.NotEqual(t, uuid.Nil, env.session.ID)
	require.NotContains(t, logs.String(), "gram.oauth.response_issuer")
}

func TestRemoteLoginCallback_OversizedIssIsTruncatedInLogs(t *testing.T) {
	t.Parallel()

	oversized := strings.Repeat("a", 4096)
	var logs bytes.Buffer
	_, env := newSyntheticExpiryEnv(t, "iss-log-oversized", scopelessToken,
		withIssParameterSupported(false),
		withCallbackQuery(func(q url.Values) { q.Set("iss", oversized) }),
		withLogger(slog.New(slog.NewJSONHandler(&logs, nil))),
	)
	env.mgr.WaitIdentityRestatements()

	require.Contains(t, logs.String(), `"gram.oauth.response_issuer":"aaaa`)
	require.NotContains(t, logs.String(), oversized)
}

func TestRemoteLoginCallback_UnadvertisedIssOnDenialIsLogged(t *testing.T) {
	t.Parallel()

	const unadvertisedIssuer = "https://other.example.com"
	var logs bytes.Buffer
	_, env, _, err := driveSyntheticLogin(t, "iss-log-denied", scopelessToken,
		withIssParameterSupported(false),
		withCallbackQuery(func(q url.Values) {
			q.Del("code")
			q.Set("error", "access_denied")
			q.Set("iss", unadvertisedIssuer)
		}),
		withLogger(slog.New(slog.NewJSONHandler(&logs, nil))),
	)
	require.NoError(t, err)
	env.mgr.WaitIdentityRestatements()

	require.Contains(t, logs.String(), `"gram.oauth.response_issuer":"`+unadvertisedIssuer+`"`)
}

// The error code on a denial redirect is browser-controlled text: only a code
// an IETF RFC registered is echoed into the public message.
func TestRemoteLoginCallback_DeniedEchoesOnlyRegisteredErrorCodes(t *testing.T) {
	t.Parallel()

	_, _, w, err := driveSyntheticLogin(t, "denied-registered", scopelessToken,
		withCallbackQuery(func(q url.Values) {
			q.Del("code")
			q.Set("error", "server_error")
		}),
	)
	require.Error(t, err)
	require.NotEqual(t, http.StatusSeeOther, w.Code)
	require.Contains(t, err.Error(), "The Authorization Server returned an error: server_error")

	_, _, w, err = driveSyntheticLogin(t, "denied-unregistered", scopelessToken,
		withCallbackQuery(func(q url.Values) {
			q.Del("code")
			q.Set("error", "vendor_custom_failure <script>")
		}),
	)
	require.Error(t, err)
	require.NotEqual(t, http.StatusSeeOther, w.Code)
	require.Contains(t, err.Error(), "remote authn challenge denied")
	require.NotContains(t, err.Error(), "vendor_custom_failure")
}

// A callback carrying neither code nor error is rejected before the login
// state is consumed, so a prefetch of the bare URL cannot burn a pending login.
func TestRemoteLoginCallback_BareStateDoesNotConsumeLogin(t *testing.T) {
	t.Parallel()

	var exchanges atomic.Int64
	counting := func(w http.ResponseWriter, r *http.Request) {
		exchanges.Add(1)
		scopelessToken(w, r)
	}

	ctx, env, w, err := driveSyntheticLogin(t, "bare-state", counting,
		withCallbackQuery(func(q url.Values) { q.Del("code") }),
	)
	require.Error(t, err)
	require.NotEqual(t, http.StatusSeeOther, w.Code)
	require.Equal(t, int64(0), exchanges.Load())

	second, err := env.callback(t, "code=upstream-code&state="+url.QueryEscape(stateOf(t, env.authURL)))
	require.NoError(t, err, "the login state survives the bare request")
	require.Equal(t, http.StatusSeeOther, second.Code)
	require.Equal(t, int64(1), exchanges.Load())

	session, err := env.q.GetActiveRemoteSession(ctx, repo.GetActiveRemoteSessionParams{
		SubjectUrn:            env.subject,
		RemoteSessionClientID: env.clientID,
	})
	require.NoError(t, err)
	require.NotEqual(t, uuid.Nil, session.ID)
}

func TestRemoteLoginCallback_CancellationRejectsWrongIssuer(t *testing.T) {
	t.Parallel()
	spy := &exchangeSpy{}
	_, _, response, err := driveSyntheticLogin(t, "cancel-wrong-issuer", spy.handler(),
		withIssParameterSupported(true),
		withCallbackQuery(func(q url.Values) {
			q.Del("code")
			q.Set("error", "access_denied")
			q.Set("iss", "https://untrusted.example")
		}),
	)
	require.ErrorContains(t, err, "expected issuer")
	require.Empty(t, response.Header().Get("Location"))
	require.Zero(t, spy.count())
}
