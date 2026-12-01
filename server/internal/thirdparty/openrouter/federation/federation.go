// Package federation obtains short-lived OpenRouter access tokens through
// workload identity federation, so a process holds no long-lived OpenRouter
// API key.
//
// The workload presents the JWT its identity provider signed for it (in
// Kubernetes, a projected service account token) to OpenRouter's RFC 8693
// token exchange endpoint, together with the id of a federation policy.
// OpenRouter admits the workload when the JWT satisfies that policy, and
// issues an access token that acts as the API key the policy targets.
package federation

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/speakeasy-api/gram/server/internal/o11y"
	"github.com/speakeasy-api/gram/server/internal/oautherr"
	"github.com/speakeasy-api/gram/server/internal/oauthwire"
)

// TokenURL is OpenRouter's token exchange endpoint on its global host.
const TokenURL = "https://openrouter.ai/api/v1/oauth/token" //nolint:gosec // public endpoint URL, not a credential

// TokenURLFor returns the token exchange endpoint on the OpenRouter host whose
// API base URL is baseURL, such as "https://eu.openrouter.ai/api". Every
// OpenRouter host serves the exchange, so a workload can obtain its token
// from the host it will present it to.
func TokenURLFor(baseURL string) string {
	return strings.TrimSuffix(baseURL, "/") + "/v1/oauth/token"
}

// paramFederationPolicyID names the federation policy OpenRouter evaluates.
// It is an OpenRouter extension to the RFC 8693 request and binds the
// exchange to one OpenRouter organization.
const paramFederationPolicyID = "federation_policy_id"

const (
	// exchangeTimeout bounds one token exchange. Callers wait on the exchange
	// before sending inference, so it must fail well inside their own
	// deadlines; a healthy exchange takes a few hundred milliseconds.
	exchangeTimeout = 10 * time.Second

	// maxRefreshMargin is how long before expiry a cached token stops being
	// handed out. A request that starts with a token must still be accepted
	// when it reaches OpenRouter, so the margin covers connection setup and
	// retries. OpenRouter access tokens live for at most 15 minutes.
	maxRefreshMargin = time.Minute

	// maxResponseBytes bounds a token endpoint response. An access token is a
	// JWT of a few kilobytes; 64 KiB is far above any valid response.
	maxResponseBytes = 64 << 10 // 64 KiB
)

// Identity names one function a workload performs against OpenRouter. Each
// identity has its own federation policy, and so its own target API key and
// scope, which keeps a compromised workload's reach to the functions it was
// admitted for.
type Identity string

const (
	// IdentityInference pays for customer-facing inference.
	IdentityInference Identity = "inference"

	// IdentityInferenceInternal pays for platform-initiated inference, such
	// as risk judges and chat title generation.
	IdentityInferenceInternal Identity = "inference-internal"

	// IdentityManagementRead reads usage and spend through OpenRouter's
	// management API. Its policy targets a read-only management key.
	IdentityManagementRead Identity = "management-read"
)

// ErrNotConfigured is returned when a token is requested for an identity
// that has no federation policy configured.
var ErrNotConfigured = errors.New("openrouter federation: identity is not configured")

// Doer sends an HTTP request. *guardian.HTTPClient and *http.Client both
// satisfy it.
type Doer interface {
	Do(req *http.Request) (*http.Response, error)
}

// Config selects the workload's subject token and its federation policies.
type Config struct {
	// InferenceTokenURL is the token exchange endpoint for IdentityInference
	// and IdentityInferenceInternal. It belongs on the host inference is sent
	// to, which is in-region for a regional partition. Empty selects TokenURL.
	InferenceTokenURL string

	// ManagementTokenURL is the token exchange endpoint for
	// IdentityManagementRead. It belongs on the host management requests are
	// sent to, which is the global host. Empty selects TokenURL.
	ManagementTokenURL string

	// SubjectTokenFile is the path of the JWT the workload's identity
	// provider issued. It is read again on every exchange, because the
	// kubelet rotates a projected service account token in place.
	SubjectTokenFile string

	// PolicyIDs names the federation policy for each identity this workload
	// performs.
	PolicyIDs PolicyIDs
}

// PolicyIDs holds the id of the OpenRouter federation policy for each
// identity. An identity with an empty id is not configured.
type PolicyIDs struct {
	// Inference is the policy for IdentityInference.
	Inference string

	// InferenceInternal is the policy for IdentityInferenceInternal.
	InferenceInternal string

	// ManagementRead is the policy for IdentityManagementRead.
	ManagementRead string
}

// Source exchanges the workload's subject token for OpenRouter access tokens
// and caches each one until shortly before it expires.
type Source struct {
	client           Doer
	subjectTokenFile string
	now              func() time.Time

	// identities holds one entry per configured identity. The map is
	// immutable after New, so reads need no lock.
	identities map[Identity]*identityState
}

// identityState is the cached access token for one identity.
type identityState struct {
	// policyID is the OpenRouter federation policy this identity exchanges
	// against.
	policyID string

	// tokenURL is the token exchange endpoint this identity exchanges at.
	tokenURL string

	// mu serializes exchanges, so concurrent callers that find the token
	// stale share a single exchange instead of each presenting the subject
	// token.
	mu sync.Mutex

	// token is the cached access token, empty before the first exchange.
	token string

	// refreshAt is when token stops being handed out.
	refreshAt time.Time
}

// Disabled returns a Source with no configured identity. Every Token call
// fails with ErrNotConfigured.
func Disabled() *Source {
	return &Source{
		client:           http.DefaultClient,
		subjectTokenFile: "",
		now:              time.Now,
		identities:       make(map[Identity]*identityState),
	}
}

// New returns a Source for the identities named in cfg. A Config without any
// policy id yields a Source equivalent to Disabled. Configuring a policy
// without a subject token file is an error: the exchange could never succeed.
func New(client Doer, cfg Config, now func() time.Time) (*Source, error) {
	inferenceTokenURL, err := tokenURLOrDefault(cfg.InferenceTokenURL)
	if err != nil {
		return nil, fmt.Errorf("openrouter federation: parse inference token URL: %w", err)
	}
	managementTokenURL, err := tokenURLOrDefault(cfg.ManagementTokenURL)
	if err != nil {
		return nil, fmt.Errorf("openrouter federation: parse management token URL: %w", err)
	}

	identities := make(map[Identity]*identityState)
	configure := func(identity Identity, policyID, tokenURL string) {
		policyID = strings.TrimSpace(policyID)
		if policyID == "" {
			return
		}

		identities[identity] = &identityState{policyID: policyID, tokenURL: tokenURL, mu: sync.Mutex{}, token: "", refreshAt: time.Time{}}
	}
	configure(IdentityInference, cfg.PolicyIDs.Inference, inferenceTokenURL)
	configure(IdentityInferenceInternal, cfg.PolicyIDs.InferenceInternal, inferenceTokenURL)
	configure(IdentityManagementRead, cfg.PolicyIDs.ManagementRead, managementTokenURL)

	if len(identities) > 0 && cfg.SubjectTokenFile == "" {
		return nil, errors.New("openrouter federation: a federation policy is configured without a subject token file")
	}

	return &Source{
		client:           client,
		subjectTokenFile: cfg.SubjectTokenFile,
		now:              now,
		identities:       identities,
	}, nil
}

// tokenURLOrDefault returns tokenURL, or TokenURL when it is empty, after
// checking that it parses as an absolute URL.
func tokenURLOrDefault(tokenURL string) (string, error) {
	if tokenURL == "" {
		tokenURL = TokenURL
	}
	if _, err := url.ParseRequestURI(tokenURL); err != nil {
		return "", fmt.Errorf("parse %q: %w", tokenURL, err)
	}

	return tokenURL, nil
}

// Configured reports whether identity has a federation policy.
func (s *Source) Configured(identity Identity) bool {
	_, ok := s.identities[identity]
	return ok
}

// Token returns an access token for identity that remains valid for at least
// a short margin, exchanging the subject token when the cached one is absent
// or about to expire. It fails with ErrNotConfigured when identity has no
// federation policy.
func (s *Source) Token(ctx context.Context, identity Identity) (string, error) {
	state, ok := s.identities[identity]
	if !ok {
		return "", fmt.Errorf("%w: %s", ErrNotConfigured, identity)
	}

	state.mu.Lock()
	defer state.mu.Unlock()

	if state.token != "" && s.now().Before(state.refreshAt) {
		return state.token, nil
	}

	token, lifetime, err := s.exchange(ctx, state.tokenURL, state.policyID)
	if err != nil {
		return "", fmt.Errorf("exchange OpenRouter %s token: %w", identity, err)
	}

	state.token = token
	state.refreshAt = s.now().Add(lifetime - refreshMargin(lifetime))

	return token, nil
}

// refreshMargin is how long before expiry a token of the given lifetime is
// replaced. A token shorter than twice maxRefreshMargin is replaced halfway
// through its life, so it is still cached for some of it.
func refreshMargin(lifetime time.Duration) time.Duration {
	return min(maxRefreshMargin, lifetime/2)
}

// tokenResponse is the RFC 8693 §2.2.1 successful token exchange response.
type tokenResponse struct {
	// AccessToken is the issued OpenRouter access token.
	AccessToken string `json:"access_token"`

	// TokenType is how the token is presented; OpenRouter issues Bearer.
	TokenType string `json:"token_type"`

	// ExpiresIn is the token's lifetime in seconds.
	ExpiresIn int64 `json:"expires_in"`
}

func (s *Source) exchange(ctx context.Context, tokenURL, policyID string) (string, time.Duration, error) {
	subjectToken, err := os.ReadFile(s.subjectTokenFile)
	if err != nil {
		return "", 0, fmt.Errorf("read subject token file: %w", err)
	}

	form := url.Values{}
	form.Set(oauthwire.ParamGrantType, oauthwire.GrantTypeTokenExchange)
	form.Set(oauthwire.ParamSubjectTokenType, oauthwire.TokenTypeJWT)
	form.Set(oauthwire.ParamSubjectToken, strings.TrimSpace(string(subjectToken)))
	form.Set(paramFederationPolicyID, policyID)

	ctx, cancel := context.WithTimeout(ctx, exchangeTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, tokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return "", 0, fmt.Errorf("build request: %w", err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")

	resp, err := s.client.Do(req)
	if err != nil {
		return "", 0, fmt.Errorf("send request: %w", err)
	}
	defer o11y.NoLogDefer(func() error { return resp.Body.Close() })

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil {
		return "", 0, fmt.Errorf("read response: %w", err)
	}
	if len(body) > maxResponseBytes {
		return "", 0, errors.New("response exceeded size limit")
	}

	if resp.StatusCode != http.StatusOK {
		// OpenRouter answers every rejected subject token with one generic
		// invalid_grant, so the code and description carry no secret.
		if tokenErr, ok := oautherr.ParseTokenError(body); ok {
			return "", 0, fmt.Errorf("token endpoint returned %s: %w", resp.Status, tokenErr)
		}
		return "", 0, fmt.Errorf("token endpoint returned %s", resp.Status)
	}

	var parsed tokenResponse
	if err := json.Unmarshal(body, &parsed); err != nil {
		return "", 0, fmt.Errorf("decode response: %w", err)
	}
	if parsed.AccessToken == "" {
		return "", 0, errors.New("response omitted the access token")
	}
	if !strings.EqualFold(parsed.TokenType, oauthwire.TokenTypeBearer) {
		return "", 0, fmt.Errorf("response issued unsupported token type %q", parsed.TokenType)
	}
	if parsed.ExpiresIn <= 0 {
		return "", 0, errors.New("response omitted the token lifetime")
	}

	return parsed.AccessToken, time.Duration(parsed.ExpiresIn) * time.Second, nil
}
