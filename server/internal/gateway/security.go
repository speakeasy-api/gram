package gateway

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
	"go.opentelemetry.io/otel/propagation"

	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/cache"
	"github.com/speakeasy-api/gram/server/internal/guardian"
	tm "github.com/speakeasy-api/gram/server/internal/telemetry"
	"github.com/speakeasy-api/gram/server/internal/toolconfig"
)

func processSecurity(
	ctx context.Context,
	logger *slog.Logger,
	guardianPolicy *guardian.Policy,
	req *http.Request,
	w http.ResponseWriter,
	responseStatusCodeCapture *int,
	tool *ToolDescriptor,
	plan *HTTPToolCallPlan,
	cacheImpl cache.Cache,
	env toolconfig.ToolCallEnv,
	serverURL string,
	attrRecorder tm.HTTPLogAttributes,
) bool {
	mergedEnv := env.Merged()

	securityHeadersProcessed := make(map[string]string)
	// applied keeps the credential behind each header or query parameter the request ends up carrying.
	applied := make(map[string]toolconfig.AppliedCredential)
	credentialFrom := func(variable string, grant bool) toolconfig.AppliedCredential {
		return toolconfig.AppliedCredential{
			Variable:    variable,
			System:      env.UserConfig.Get(variable) == "" && env.SavedConfig.Get(variable) == "",
			ClientGrant: grant,
			Carrier:     "",
		}
	}
	// A grant that failed without the proxy answering 401 counts only if nothing else sent an Authorization.
	var grantFailure toolconfig.ClientGrantFailure
	var grantCredential toolconfig.AppliedCredential
	setHeader := func(key, value, variable string) {
		req.Header.Set(key, value)
		securityHeadersProcessed[http.CanonicalHeaderKey(key)] = value
		applied[http.CanonicalHeaderKey(key)] = credentialFrom(variable, false)
	}
	defer func() {
		// if tool calling logging is enabled this will record the headers that were set with redaction
		attrRecorder.RecordRequestHeaders(securityHeadersProcessed, true)
		if env.Credentials != nil {
			if _, sent := applied[http.CanonicalHeaderKey("Authorization")]; grantFailure != "" && !sent {
				applied[http.CanonicalHeaderKey("Authorization")] = grantCredential
				env.Credentials.GrantFailure = grantFailure
			}
			for carrier, credential := range applied {
				credential.Carrier = carrier
				env.Credentials.Sent = append(env.Credentials.Sent, credential)
			}
		}
	}()
	// Each tool declares one or more security schemes derived from its OpenAPI
	// definition, and Speakeasy maps every scheme to the environment variable(s) that
	// are expected to hold the credential. When a credential is missing or empty we
	// log at info and continue WITHOUT setting that scheme's header rather than
	// failing the request: the credential may still reach the upstream by another
	// path (for example a system environment variable applied as a raw header in the
	// loop below), and if it genuinely doesn't, the upstream API returns its own
	// 401/403 which is surfaced to the caller. These are expected configuration
	// states, not server errors, so they must not be logged at error severity.
	// Malformed tool definitions (unsupported scheme/placement/type) remain errors.
	for _, security := range plan.Security {
		if !security.Type.Valid {
			logger.ErrorContext(ctx, "invalid security type in tool definition")
			continue
		}

		switch security.Type.Value {
		case "apiKey":
			if len(security.EnvVariables) == 0 {
				logger.InfoContext(ctx, "tool defines api key auth but no env var is configured, proceeding without api key", attr.SlogSecurityScheme(security.Scheme.Value))
			} else if mergedEnv.Get(security.EnvVariables[0]) == "" {
				logger.InfoContext(ctx, "tool defines api key auth but its env var is empty, proceeding without api key", attr.SlogEnvVarName(security.EnvVariables[0]), attr.SlogSecurityScheme(security.Scheme.Value))
			} else if !security.Name.Valid || security.Name.Value == "" {
				logger.InfoContext(ctx, "tool defines api key auth but no parameter name is configured, proceeding without api key", attr.SlogSecurityScheme(security.Scheme.Value))
			} else {
				key := security.EnvVariables[0]
				switch security.Placement.Value {
				case "header":
					setHeader(security.Name.Value, mergedEnv.Get(key), key)
				case "query":
					values := req.URL.Query()
					values.Set(security.Name.Value, mergedEnv.Get(key))
					req.URL.RawQuery = values.Encode()
					applied["?"+security.Name.Value] = credentialFrom(key, false)
				default:
					logger.ErrorContext(ctx, "unsupported api key placement", attr.SlogSecurityPlacement(security.Placement.Value))
				}
			}
		case "http":
			switch security.Scheme.Value {
			case "bearer":
				if len(security.EnvVariables) == 0 {
					logger.InfoContext(ctx, "tool defines bearer auth but no env var is configured, proceeding without Authorization header", attr.SlogSecurityScheme(security.Scheme.Value))
				} else if mergedEnv.Get(security.EnvVariables[0]) == "" {
					logger.InfoContext(ctx, "tool defines bearer auth but its env var is empty, proceeding without Authorization header", attr.SlogEnvVarName(security.EnvVariables[0]), attr.SlogSecurityScheme(security.Scheme.Value))
				} else {
					token := mergedEnv.Get(security.EnvVariables[0])
					setHeader("Authorization", formatForBearer(token), security.EnvVariables[0])
				}
			case "basic":
				if len(security.EnvVariables) < 2 {
					logger.InfoContext(ctx, "tool defines basic auth but its env vars are not fully configured, proceeding without Authorization header", attr.SlogSecurityScheme(security.Scheme.Value))
				} else {
					var username, password, passwordVar string
					for _, envVar := range security.EnvVariables {
						if strings.Contains(envVar, "USERNAME") {
							username = mergedEnv.Get(envVar)
						} else if strings.Contains(envVar, "PASSWORD") {
							password = mergedEnv.Get(envVar)
							passwordVar = envVar
						}
					}

					if username == "" || password == "" {
						logger.InfoContext(ctx, "tool defines basic auth but its username or password env var is empty, proceeding without Authorization header",
							attr.SlogValueString(fmt.Sprintf("env_username_present=%t env_password_present=%t", username != "", password != "")),
							attr.SlogSecurityScheme(security.Scheme.Value))
					} else {
						req.SetBasicAuth(username, password)
						// special case doesn't go through normal setHeader function
						securityHeadersProcessed[http.CanonicalHeaderKey("Authorization")] = req.Header.Get("Authorization")
						applied[http.CanonicalHeaderKey("Authorization")] = credentialFrom(passwordVar, false)
					}
				}
			default:
				logger.ErrorContext(ctx, "unsupported http security scheme", attr.SlogSecurityScheme(security.Scheme.Value))
				continue
			}
		case "openIdConnect":
			for _, envVar := range security.EnvVariables {
				if strings.Contains(envVar, "ACCESS_TOKEN") {
					if token := mergedEnv.Get(envVar); token == "" {
						logger.InfoContext(ctx, "tool defines openid connect auth but its access token env var is empty, proceeding without Authorization header", attr.SlogEnvVarName(envVar))
					} else {
						setHeader("Authorization", formatForBearer(token), envVar)
					}
				}
			}
		case "oauth2":
			if security.OAuthTypes == nil {
				logger.InfoContext(ctx, "tool defines oauth2 auth but no oauth flow types are configured, proceeding without oauth2 credentials", attr.SlogSecurityScheme(security.Scheme.Value))
			}

			for _, oauthType := range security.OAuthTypes {
				switch oauthType {
				case "authorization_code", "implicit":
					for _, envVar := range security.EnvVariables {
						if strings.Contains(envVar, "ACCESS_TOKEN") {
							if token := mergedEnv.Get(envVar); token == "" {
								logger.InfoContext(ctx, "tool defines oauth2 auth but its access token env var is empty, proceeding without Authorization header", attr.SlogEnvVarName(envVar))
							} else {
								setHeader("Authorization", formatForBearer(token), envVar)
							}
						}
					}
				case "client_credentials":
					token, variable, grant, err := processClientCredentials(ctx, logger, guardianPolicy, req, cacheImpl, tool, plan.SecurityScopes, security, env, mergedEnv, serverURL)
					if err != nil {
						logger.ErrorContext(ctx, "could not process client credentials", attr.SlogError(err))
						if failure, ok := errors.AsType[*clientCredentialsError](err); ok && failure.tokenRequest {
							message := clientGrantFailureMessage(failure.failure)
							if env.Credentials != nil {
								applied[http.CanonicalHeaderKey("Authorization")] = credentialFrom(variable, grant)
								env.Credentials.GrantFailure = failure.failure
							}
							w.Header().Set("Content-Type", "application/json")
							w.WriteHeader(http.StatusUnauthorized)
							if responseStatusCodeCapture != nil {
								*responseStatusCodeCapture = http.StatusUnauthorized
							}
							if err := json.NewEncoder(w).Encode(toolcallErrorSchema{
								Error: message,
							}); err != nil {
								logger.ErrorContext(ctx, "failed to encode tool call error", attr.SlogError(err))
							}
							return false
						}
						if failure, ok := errors.AsType[*clientCredentialsError](err); ok {
							grantFailure = failure.failure
							grantCredential = credentialFrom(variable, grant)
						}
					}
					if token != "" {
						setHeader("Authorization", formatForBearer(token), variable)
						applied[http.CanonicalHeaderKey("Authorization")] = credentialFrom(variable, grant)
					}
				}
			}
		default:
			logger.ErrorContext(ctx, "unsupported security scheme type", attr.SlogSecurityType(security.Type.Value))
			continue
		}
	}

	for key, value := range env.SystemEnv.All() {
		headerKey := toolconfig.ToHTTPHeader(key)
		canonicalKey := http.CanonicalHeaderKey(headerKey)
		if _, alreadyProcessed := securityHeadersProcessed[canonicalKey]; !alreadyProcessed {
			req.Header.Set(headerKey, value)
			if canonicalKey == "Authorization" && value != "" {
				applied[canonicalKey] = toolconfig.AppliedCredential{Variable: key, System: true, ClientGrant: false, Carrier: ""}
			}
		}
	}

	return true
}

// envLayer is the layer of a ToolCallEnv a variable takes its value from, lowest first.
type envLayer int

const (
	layerSystem envLayer = iota
	layerSaved
	layerRequest
)

// layerOf reports the layer that supplies key: the highest one holding a
// non-empty value for it. A key no layer sets counts as system environment.
func layerOf(env toolconfig.ToolCallEnv, key string) envLayer {
	switch {
	case env.HasUserValue(key):
		return layerRequest
	case key != "" && env.SavedConfig.Get(key) != "":
		return layerSaved
	default:
		return layerSystem
	}
}

type oAuthFlows struct {
	ClientCredentials *oAuthFlow `json:"clientCredentials,omitempty" yaml:"clientCredentials,omitempty"`
	AuthorizationCode *oAuthFlow `json:"authorizationCode,omitempty" yaml:"authorizationCode,omitempty"`
}

type oAuthFlow struct {
	AuthorizationUrl string `json:"authorizationUrl,omitempty" yaml:"authorizationUrl,omitempty"`
	TokenUrl         string `json:"tokenUrl,omitempty" yaml:"tokenUrl,omitempty"`
	RefreshUrl       string `json:"refreshUrl,omitempty" yaml:"refreshUrl,omitempty"`
}

var _ cache.CacheableObject[clientCredentialsTokenCache] = (*clientCredentialsTokenCache)(nil)

type clientCredentialsTokenCache struct {
	ProjectID string
	ClientID  string
	// SecretHash is clientSecretHash of the secret the token was obtained with.
	SecretHash  string
	TokenURL    string
	AccessToken string
	Scopes      []string
	ExpiresIn   time.Duration
	CreatedAt   time.Time
}

func normalizeScopes(scopes []string) string {
	if len(scopes) == 0 {
		return ""
	}

	normalized := make([]string, len(scopes))
	copy(normalized, scopes)
	slices.Sort(normalized)

	return strings.Join(normalized, ",")
}

// clientSecretHash identifies a client secret in a cache key without storing
// it. A token is cached under the secret that obtained it, so only a call
// holding the same client ID and secret reuses it.
func clientSecretHash(projectID, clientID, clientSecret string) string {
	sum := sha256.Sum256([]byte(projectID + "\x00" + clientID + "\x00" + clientSecret))
	return hex.EncodeToString(sum[:])
}

func clientCredentialsTokenCacheCacheKey(projectID, clientID, secretHash, tokenURL string, scopes []string) string {
	return "clientCredentialsTokenCache:projectID-" + projectID + "-clientID-" + clientID + "-secret-" + secretHash + "-tokenURL-" + url.QueryEscape(tokenURL) + "-scopes-" + normalizeScopes(scopes)
}

func (c clientCredentialsTokenCache) CacheKey() string {
	return clientCredentialsTokenCacheCacheKey(c.ProjectID, c.ClientID, c.SecretHash, c.TokenURL, c.Scopes)
}

func (c clientCredentialsTokenCache) TTL() time.Duration {
	return c.ExpiresIn
}

type clientCredentialsTokenResponse struct {
	AccessToken string `json:"access_token"`
	ExpiresIn   int    `json:"expires_in"`
}

type clientCredentialsTokenResponseCamelCase struct {
	AccessToken string `json:"accessToken"`
	ExpiresIn   int    `json:"expiresIn"`
}

func processClientCredentials(ctx context.Context, logger *slog.Logger, guardianPolicy *guardian.Policy, req *http.Request, cacheImpl cache.Cache, tool *ToolDescriptor, planScopes map[string][]string, security *HTTPToolSecurity, env toolconfig.ToolCallEnv, mergedEnv *toolconfig.CaseInsensitiveEnv, serverURL string) (string, string, bool, error) {
	// To discuss, currently we are taking the approach of exact scope match for reused tokens
	// We could look into enabling a prefix match feature for caches where we return multiple entries matching the projectID, clientID, tokenURL and then check scopes against all returned values
	// We would want to make sure any underlying cache implementation supports this feature
	tokenCache := cache.NewTypedObjectCache[clientCredentialsTokenCache](logger.With(attr.SlogCacheNamespace("client_credentials_token_cache")), cacheImpl, cache.SuffixNone)
	var clientSecret, clientID, tokenURLOverride, accessToken, secretVar, clientIDVar, tokenURLVar, accessTokenVar string
	for _, v := range security.EnvVariables {
		if strings.Contains(v, "CLIENT_SECRET") {
			clientSecret = mergedEnv.Get(v)
			secretVar = v
		} else if strings.Contains(v, "CLIENT_ID") {
			clientID = mergedEnv.Get(v)
			clientIDVar = v
		} else if strings.Contains(v, "TOKEN_URL") {
			tokenURLOverride = mergedEnv.Get(v)
			tokenURLVar = v
		} else if strings.Contains(v, "ACCESS_TOKEN") {
			accessToken = mergedEnv.Get(v)
			accessTokenVar = v
		}
	}

	if accessToken != "" {
		return accessToken, accessTokenVar, false, nil
	}

	// A token URL override applies only from the layer the client ID and
	// secret come from, or one below it: a request-level override needs both
	// in the request, and a saved one needs neither in system environment.
	// Otherwise fall back to the layers at or below the client's, or the
	// tool's default tokenUrl.
	clientLayer := min(layerOf(env, clientIDVar), layerOf(env, secretVar))
	if layerOf(env, tokenURLVar) > clientLayer {
		logger.WarnContext(ctx, "token url override not used: client id and client secret come from a lower configuration layer", attr.SlogEnvVarName(tokenURLVar), attr.SlogSecurityScheme(security.Key))
		if clientLayer == layerSaved {
			tokenURLOverride = env.ConfiguredGet(tokenURLVar)
		} else {
			tokenURLOverride = env.SystemEnv.Get(tokenURLVar)
		}
	}

	if clientSecret == "" {
		return "", "", false, fmt.Errorf("missing client secret for client credentials")
	}

	if clientID == "" {
		return "", "", false, fmt.Errorf("missing client id for client credentials")
	}

	var requestedScopes []string
	if scopes, ok := planScopes[security.Key]; ok {
		requestedScopes = scopes
	}

	var oauthFlows oAuthFlows
	if err := json.Unmarshal(security.OAuthFlows, &oauthFlows); err != nil {
		return "", secretVar, true, &clientCredentialsError{failure: toolconfig.ClientGrantMisconfigured, err: fmt.Errorf("failed to unmarshal oauth flows for client credentials: %w", err), tokenRequest: false}
	}

	if oauthFlows.ClientCredentials == nil {
		return "", secretVar, true, &clientCredentialsError{failure: toolconfig.ClientGrantMisconfigured, err: fmt.Errorf("no client credentials flow found"), tokenRequest: false}
	}

	tokenURL := oauthFlows.ClientCredentials.TokenUrl
	if strings.HasPrefix(tokenURL, "/") {
		tokenURL = strings.TrimRight(serverURL, "/") + tokenURL
	}

	if tokenURLOverride != "" {
		tokenURL = tokenURLOverride
	}

	if tokenURL == "" {
		return "", secretVar, true, &clientCredentialsError{failure: toolconfig.ClientGrantMisconfigured, err: fmt.Errorf("no client credentials token url found"), tokenRequest: false}
	}

	secretHash := clientSecretHash(tool.ProjectID, clientID, clientSecret)
	cacheKey := clientCredentialsTokenCacheCacheKey(tool.ProjectID, clientID, secretHash, tokenURL, requestedScopes)
	if token := getTokenFromCache(ctx, logger, tokenCache, cacheKey); token != "" {
		req.Header.Set("Authorization", formatForBearer(token))
		return token, secretVar, true, nil
	}

	// Prepare the token request
	values := url.Values{}
	values.Set("grant_type", "client_credentials")
	values.Set("client_id", clientID)
	values.Set("client_secret", clientSecret)
	if len(requestedScopes) > 0 {
		values.Set("scope", strings.Join(requestedScopes, " "))
	}

	data := strings.NewReader(values.Encode())

	tokenReq, err := http.NewRequestWithContext(ctx, "POST", tokenURL, data)
	if err != nil {
		return "", secretVar, true, &clientCredentialsError{failure: toolconfig.ClientGrantMisconfigured, err: fmt.Errorf("failed to create client credentials token request: %w", err), tokenRequest: false}
	}

	tokenReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	// Make the token request
	client := guardianPolicy.Client(guardian.WithOTelHTTPOptions(otelhttp.WithPropagators(propagation.TraceContext{})), guardian.WithoutRedirects())
	client.Timeout = 10 * time.Second
	resp, err := client.Do(tokenReq)
	if err != nil {
		return "", secretVar, true, &clientCredentialsError{failure: clientCredentialsTransportFailure(err), err: fmt.Errorf("failed to make client credentials token request: %w", err), tokenRequest: true}
	}
	defer func() {
		if closeErr := resp.Body.Close(); closeErr != nil {
			logger.ErrorContext(ctx, "failed to close response body", attr.SlogError(closeErr))
		}
	}()

	if resp.StatusCode != http.StatusOK {
		// Retry with basic auth if we get 401, 403, or 400
		if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusBadRequest {
			logger.InfoContext(ctx, "retrying client credentials token request with basic auth")

			// Close the original response since we're done with it
			if closeErr := resp.Body.Close(); closeErr != nil {
				logger.ErrorContext(ctx, "failed to close original response body", attr.SlogError(closeErr))
			}

			retryResp, retryErr := retryTokenRequestWithBasicAuth(ctx, client, tokenURL, clientID, clientSecret, requestedScopes)
			if retryErr != nil {
				return "", secretVar, true, &clientCredentialsError{failure: clientCredentialsTransportFailure(retryErr), err: fmt.Errorf("failed to make client credentials token request: %w", retryErr), tokenRequest: true}
			}

			resp = retryResp
		}

		// Check final response status (either original or retry)
		if resp.StatusCode != http.StatusOK {
			bodyBytes, err := io.ReadAll(resp.Body)
			if err != nil {
				return "", secretVar, true, &clientCredentialsError{failure: toolconfig.ClientGrantUnavailable, err: fmt.Errorf("failed to make client credentials token request: status %d, failed to read response body: %w", resp.StatusCode, err), tokenRequest: true}
			}

			return "", secretVar, true, &clientCredentialsError{failure: clientCredentialsStatusFailure(resp.StatusCode), err: fmt.Errorf("failed to make client credentials token request: status %d, response: %s", resp.StatusCode, string(bodyBytes)), tokenRequest: true}
		}
	}

	bodyBytes, err := io.ReadAll(resp.Body)
	if err != nil {
		return "", secretVar, true, &clientCredentialsError{failure: toolconfig.ClientGrantUnavailable, err: fmt.Errorf("failed to read client credentials token response body: %w", err), tokenRequest: false}
	}

	accessToken, expiresIn, err := parseClientCredentialsTokenResponse(bodyBytes)
	if err != nil {
		return "", secretVar, true, &clientCredentialsError{failure: toolconfig.ClientGrantMisconfigured, err: fmt.Errorf("failed to parse client credentials token response: %w", err), tokenRequest: false}
	}

	// If we are passed an expiry value we will use the cache
	if expiresIn > 0 {
		if err := tokenCache.Store(ctx, clientCredentialsTokenCache{
			ProjectID:   tool.ProjectID,
			ClientID:    clientID,
			SecretHash:  secretHash,
			TokenURL:    tokenURL,
			AccessToken: accessToken,
			Scopes:      requestedScopes,
			ExpiresIn:   time.Duration(expiresIn) * time.Second,
			CreatedAt:   time.Now(),
		}); err != nil {
			logger.ErrorContext(ctx, "failed to store client credentials token in cache", attr.SlogError(err))
		}
	}

	return accessToken, secretVar, true, nil
}

// clientCredentialsError carries why a token request failed without changing its message.
type clientCredentialsError struct {
	failure toolconfig.ClientGrantFailure
	err     error

	// tokenRequest: the token request itself failed, so the caller gets a 401 and a message.
	tokenRequest bool
}

func (e *clientCredentialsError) Error() string { return e.err.Error() }

func (e *clientCredentialsError) Unwrap() error { return e.err }

func clientCredentialsTransportFailure(err error) toolconfig.ClientGrantFailure {
	switch guardian.AddressFailureOf(err, false) {
	case guardian.AddressNotAllowed:
		return toolconfig.ClientGrantBlocked
	case guardian.AddressNotFound:
		return toolconfig.ClientGrantAddressNotFound
	case guardian.AddressFine:
	}
	if errors.Is(err, guardian.ErrBlockedIP) {
		// A redirect to a refused address keeps the reading it had before address codes.
		return toolconfig.ClientGrantMisconfigured
	}
	return toolconfig.ClientGrantUnavailable
}

const (
	clientGrantUnavailableMessage   = "This tool couldn't sign in: its sign-in service didn't answer or had an error. If it keeps happening, check its sign-in address if you set it yourself, or ask your administrator."
	clientGrantRejectedMessage      = "This tool couldn't sign in: its sign-in service refused the request. If you didn't set its sign-in details yourself, ask your administrator to check the tool's sign-in setup."
	clientGrantAddressMessage       = "This tool couldn't sign in: its sign-in address can't be used. If you didn't set it yourself, ask your administrator to check it."
	clientGrantMisconfiguredMessage = "This tool couldn't sign in: its sign-in service answered in a way Speakeasy didn't expect. If you didn't set its sign-in address yourself, ask your administrator to check it."
)

// clientGrantFailureMessage names what failed in everyday words; both address failures read the same.
func clientGrantFailureMessage(failure toolconfig.ClientGrantFailure) string {
	switch failure {
	case toolconfig.ClientGrantUnavailable:
		return clientGrantUnavailableMessage
	case toolconfig.ClientGrantRejected:
		return clientGrantRejectedMessage
	case toolconfig.ClientGrantBlocked, toolconfig.ClientGrantAddressNotFound:
		return clientGrantAddressMessage
	case toolconfig.ClientGrantMisconfigured:
		return clientGrantMisconfiguredMessage
	default:
		return clientGrantMisconfiguredMessage
	}
}

func clientCredentialsStatusFailure(status int) toolconfig.ClientGrantFailure {
	switch {
	case status == http.StatusBadRequest || status == http.StatusUnauthorized || status == http.StatusForbidden:
		return toolconfig.ClientGrantRejected
	case status == http.StatusTooManyRequests || status >= http.StatusInternalServerError:
		return toolconfig.ClientGrantUnavailable
	}
	return toolconfig.ClientGrantMisconfigured
}

// Technically the OAuth spec does expect snake_case field names in the response but we will be generous to mistakes and try with camelCase
func parseClientCredentialsTokenResponse(body []byte) (string, int, error) {
	accessToken := ""
	expiresIn := 0
	var tokenResponse clientCredentialsTokenResponse
	if err := json.Unmarshal(body, &tokenResponse); err != nil {
		return "", 0, fmt.Errorf("failed to decode client credentials token response: %w", err)
	}

	accessToken = tokenResponse.AccessToken
	expiresIn = tokenResponse.ExpiresIn

	if accessToken == "" {
		var tokenResponseCamelCase clientCredentialsTokenResponseCamelCase
		if err := json.Unmarshal(body, &tokenResponseCamelCase); err != nil {
			return "", 0, fmt.Errorf("failed to decode client credentials token response: %w", err)
		}
		accessToken = tokenResponseCamelCase.AccessToken
		expiresIn = tokenResponseCamelCase.ExpiresIn
	}

	if accessToken == "" {
		return "", 0, fmt.Errorf("no access token in client credentials token response")
	}

	return accessToken, expiresIn, nil
}

func retryTokenRequestWithBasicAuth(ctx context.Context, client *guardian.HTTPClient, tokenURL, clientID, clientSecret string, requestedScopes []string) (*http.Response, error) {
	values := url.Values{}
	values.Set("grant_type", "client_credentials")
	if len(requestedScopes) > 0 {
		values.Set("scope", strings.Join(requestedScopes, " "))
	}

	data := strings.NewReader(values.Encode())

	retryReq, err := http.NewRequestWithContext(ctx, "POST", tokenURL, data)
	if err != nil {
		return nil, fmt.Errorf("failed to create retry token request: %w", err)
	}

	retryReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	// RFC 6749 §2.3.1: client credentials must be form-urlencoded before
	// going into the Basic authorization header. Upstreams that decode per
	// spec (e.g. Snowflake) reject raw credentials containing '+' or '%'.
	retryReq.SetBasicAuth(url.QueryEscape(clientID), url.QueryEscape(clientSecret))

	resp, err := client.Do(retryReq)
	if err != nil {
		return nil, fmt.Errorf("failed to make retry token request: %w", err)
	}

	return resp, nil
}

func getTokenFromCache(ctx context.Context, logger *slog.Logger, tokenCache cache.TypedCacheObject[clientCredentialsTokenCache], cacheKey string) string {
	token := ""
	cachedToken, err := tokenCache.Get(ctx, cacheKey)
	if err != nil {
		return ""
	}

	token = cachedToken.AccessToken
	// we do this in case the underlying cache implementation does not support TTL
	if time.Since(cachedToken.CreatedAt) > cachedToken.ExpiresIn {
		if err := tokenCache.Delete(ctx, clientCredentialsTokenCache{
			ProjectID:   cachedToken.ProjectID,
			ClientID:    cachedToken.ClientID,
			SecretHash:  cachedToken.SecretHash,
			TokenURL:    cachedToken.TokenURL,
			AccessToken: cachedToken.AccessToken,
			Scopes:      cachedToken.Scopes,
			ExpiresIn:   cachedToken.ExpiresIn,
			CreatedAt:   cachedToken.CreatedAt,
		}); err != nil {
			logger.ErrorContext(ctx, "failed to delete expired client credentials token from cache", attr.SlogError(err))
		}

		return ""
	}

	return token
}

func formatForBearer(token string) string {
	if !strings.HasPrefix(strings.ToLower(token), "bearer ") {
		token = "Bearer " + token
	}
	return token
}
