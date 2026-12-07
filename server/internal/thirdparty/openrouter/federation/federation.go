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
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/guardian"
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

	// failureBackoff is how long a failed exchange is reused for an identity
	// before another is attempted. Callers that arrive while the token
	// endpoint is failing get the failure, or a still-valid cached token,
	// without each presenting the subject token again.
	failureBackoff = 5 * time.Second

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

	// Logger receives a warning whenever a cached token is served because
	// its refresh failed. Nil discards it.
	Logger *slog.Logger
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
	logger           *slog.Logger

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

	// mu guards the fields below. It is never held across an exchange.
	mu sync.Mutex

	// token is the cached access token, empty before the first exchange.
	token string

	// refreshAt is when a fresh token is sought; until then token is handed
	// out without one.
	refreshAt time.Time

	// expiresAt is when token stops being accepted. Between refreshAt and
	// expiresAt it is still served if a refresh fails.
	expiresAt time.Time

	// inflight is the exchange in progress, shared by every caller that
	// needs a fresh token while it runs. Nil when none is.
	inflight *exchangeCall

	// failure is the most recent failed exchange, reused until failedUntil
	// instead of starting another.
	failure     error
	failedUntil time.Time
}

// exchangeCall is one exchange shared by every caller waiting on it. done is
// closed once token or err is set.
type exchangeCall struct {
	done  chan struct{}
	token string
	err   error
}

// Disabled returns a Source with no configured identity. Every Token call
// fails with ErrNotConfigured.
func Disabled() *Source {
	return &Source{
		client:           refusingDoer{},
		subjectTokenFile: "",
		now:              time.Now,
		logger:           discardLogger(),
		identities:       make(map[Identity]*identityState),
	}
}

// refusingDoer is the client of a Source with no identity. Such a Source
// never exchanges a token, so any request it would send is refused.
type refusingDoer struct{}

func (refusingDoer) Do(*http.Request) (*http.Response, error) {
	return nil, ErrNotConfigured
}

// New returns a Source for the identities named in cfg. A Config without any
// policy id yields a Source equivalent to Disabled. Configuring a policy
// without a readable, nonblank subject token file is an error: the exchange
// could never succeed, and failing here stops a process with a missing token
// mount from starting. The file is still read again on every exchange, so
// rotation is picked up.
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

		identities[identity] = &identityState{policyID: policyID, tokenURL: tokenURL, mu: sync.Mutex{}, token: "", refreshAt: time.Time{}, expiresAt: time.Time{}, inflight: nil, failure: nil, failedUntil: time.Time{}}
	}
	configure(IdentityInference, cfg.PolicyIDs.Inference, inferenceTokenURL)
	configure(IdentityInferenceInternal, cfg.PolicyIDs.InferenceInternal, inferenceTokenURL)
	configure(IdentityManagementRead, cfg.PolicyIDs.ManagementRead, managementTokenURL)

	if len(identities) > 0 {
		if cfg.SubjectTokenFile == "" {
			return nil, errors.New("openrouter federation: a federation policy is configured without a subject token file")
		}
		subjectToken, err := os.ReadFile(cfg.SubjectTokenFile)
		if err != nil {
			return nil, fmt.Errorf("openrouter federation: read subject token file: %w", err)
		}
		if strings.TrimSpace(string(subjectToken)) == "" {
			return nil, errors.New("openrouter federation: the subject token file is empty")
		}
	}

	logger := cfg.Logger
	if logger == nil {
		logger = discardLogger()
	}

	return &Source{
		client:           client,
		subjectTokenFile: cfg.SubjectTokenFile,
		now:              now,
		logger:           logger,
		identities:       identities,
	}, nil
}

// tokenURLOrDefault returns tokenURL, or TokenURL when it is empty, after
// checking that it is an absolute HTTP(S) URL with a host.
func tokenURLOrDefault(tokenURL string) (string, error) {
	if tokenURL == "" {
		tokenURL = TokenURL
	}
	parsed, err := url.ParseRequestURI(tokenURL)
	if err != nil {
		return "", fmt.Errorf("parse %q: %w", tokenURL, err)
	}
	if (parsed.Scheme != "https" && parsed.Scheme != "http") || parsed.Hostname() == "" {
		return "", fmt.Errorf("parse %q: an HTTP(S) URL with a host is required", tokenURL)
	}

	return tokenURL, nil
}

func discardLogger() *slog.Logger {
	return slog.New(slog.DiscardHandler)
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
//
// Concurrent callers share one exchange, and each waits only as long as its
// own ctx allows. A failed exchange is shared too, and reused for
// failureBackoff. While a refresh fails, a cached token that has not yet
// expired is served instead of the failure.
func (s *Source) Token(ctx context.Context, identity Identity) (string, error) {
	state, ok := s.identities[identity]
	if !ok {
		return "", fmt.Errorf("%w: %s", ErrNotConfigured, identity)
	}

	state.mu.Lock()
	now := s.now()
	if state.token != "" && now.Before(state.refreshAt) {
		token := state.token
		state.mu.Unlock()
		return token, nil
	}
	if state.inflight == nil && state.failure != nil && now.Before(state.failedUntil) {
		token, err := fallback(state, now, state.failure)
		state.mu.Unlock()
		return token, err
	}
	call := state.inflight
	if call == nil {
		call = &exchangeCall{done: make(chan struct{}), token: "", err: nil}
		state.inflight = call
		// The exchange outlives any one caller, so it runs detached from
		// ctx; exchangeTimeout bounds it.
		go s.runExchange(context.WithoutCancel(ctx), identity, state, call)
	}
	state.mu.Unlock()

	select {
	case <-ctx.Done():
		return "", fmt.Errorf("wait for OpenRouter %s token: %w", identity, ctx.Err())
	case <-call.done:
	}

	if call.err == nil {
		return call.token, nil
	}
	state.mu.Lock()
	defer state.mu.Unlock()
	return fallback(state, s.now(), call.err)
}

// fallback returns the cached token if it has not expired, and err otherwise.
// state.mu must be held. runExchange logs the failure once, so serving the
// fallback logs nothing.
func fallback(state *identityState, now time.Time, err error) (string, error) {
	if state.token != "" && now.Before(state.expiresAt) {
		return state.token, nil
	}
	return "", err
}

// runExchange performs call's exchange and publishes its result to the state
// and to every caller waiting on call.
func (s *Source) runExchange(ctx context.Context, identity Identity, state *identityState, call *exchangeCall) {
	// The issuer's expires_in counts from when it answered, which is after
	// the request was sent. Counting from the send time keeps the cached
	// expiry no later than the issuer's.
	sentAt := s.now()
	token, lifetime, err := s.exchange(ctx, state.tokenURL, state.policyID)

	state.mu.Lock()
	state.inflight = nil
	now := s.now()
	cachedValid := state.token != "" && now.Before(state.expiresAt)
	// An exchange slower than the token's lifetime returns a token that has
	// already expired: publishing it would replace a cached token that may
	// still be usable, so it counts as a failure.
	if err == nil && !now.Before(sentAt.Add(lifetime)) {
		err = errors.New("the issued token expired before the exchange completed")
	}
	if err != nil {
		call.err = fmt.Errorf("exchange OpenRouter %s token: %w", identity, err)
		state.failure = call.err
		state.failedUntil = now.Add(failureBackoff)
	} else {
		call.token = token
		state.token = token
		state.expiresAt = sentAt.Add(lifetime)
		state.refreshAt = sentAt.Add(lifetime - refreshMargin(lifetime))
		state.failure = nil
		state.failedUntil = time.Time{}
	}
	close(call.done)
	state.mu.Unlock()

	// Logged once per failed exchange, outside the lock, however many
	// callers are then served the cached token.
	if err != nil && cachedValid {
		s.logger.WarnContext(ctx, "OpenRouter access token refresh failed; serving the cached token until it expires",
			attr.SlogOpenRouterFederationIdentity(string(identity)), attr.SlogError(err))
	}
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
		// Exhausted retries carry a snippet of the final response body, which
		// is upstream text: keep only the attempt count and status.
		if exhausted, ok := errors.AsType[*guardian.RetriesExhaustedError](err); ok {
			return "", 0, fmt.Errorf("send request: giving up after %d attempt(s), final status %d", exhausted.Attempts, exhausted.StatusCode)
		}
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
		// Only the status code and a registered OAuth error code are kept:
		// descriptions, URIs, unregistered codes and the reason phrase are
		// upstream text that could echo something sensitive into logs.
		if tokenErr, ok := oautherr.ParseTokenError(body); ok {
			if code := oautherr.RegisteredCodeLabel(tokenErr.Code); code != "" {
				return "", 0, fmt.Errorf("token endpoint returned HTTP %d: %w", resp.StatusCode, oautherr.RFC6749Error{Code: code, Description: "", URI: ""})
			}
		}
		return "", 0, fmt.Errorf("token endpoint returned HTTP %d", resp.StatusCode)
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
