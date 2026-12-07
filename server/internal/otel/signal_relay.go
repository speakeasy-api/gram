package otel

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/hashicorp/go-retryablehttp"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"golang.org/x/sync/singleflight"
	"google.golang.org/protobuf/proto"

	otelv1 "github.com/speakeasy-api/gram/infra/gen/gram/otel/v1"
	"github.com/speakeasy-api/gram/server/internal/dataexports"
	dataexportsrepo "github.com/speakeasy-api/gram/server/internal/dataexports/repo"
	"github.com/speakeasy-api/gram/server/internal/encryption"
	"github.com/speakeasy-api/gram/server/internal/guardian"
	"github.com/speakeasy-api/gram/server/internal/o11y"
)

const (
	relayNonSensitiveDestinationCacheTTL = 60 * time.Second
	relayDestinationCacheMaxEntries      = 1024
	maxRelayErrorBodyBytes               = 4 * 1024
	relayMaxRetries                      = 1
	relayRequestTimeout                  = 10 * time.Second
)

type relayReason string

const (
	relayReasonInvalid            relayReason = "invalid"
	relayReasonNoDestination      relayReason = "no-destination"
	relayReasonConfigError        relayReason = "config-error"
	relayReasonNetworkError       relayReason = "network-error"
	relayReasonHTTP4xx            relayReason = "http-4xx"
	relayReasonHTTP5xx            relayReason = "http-5xx"
	relayReasonPermanentHTTPError relayReason = "permanent-http-error"
	relayReasonExcluded           relayReason = "excluded"
	relayReasonBelowSeverity      relayReason = "below-severity"
	relayReasonDeadLetter         relayReason = "dead-letter"
	relayReasonStateChange        relayReason = "state-change"
	relayReasonShadow             relayReason = "shadow"
)

// signalRelay resolves and caches customer-defined OTLP destinations, then
// delivers one signal's protobuf export requests to its configured endpoint.
type signalRelay struct {
	db               *pgxpool.Pool
	encryptionClient *encryption.Client
	policy           *guardian.Policy
	dataSource       string
	endpointPath     string
	signalName       string
	now              func() time.Time
	maxRetries       int
	timeout          time.Duration

	cacheMu          sync.RWMutex
	destinationCache map[relayRouteKey]cachedRelayDestination
	destinationLoads singleflight.Group
}

type relayRouteKey struct {
	organizationID string
	projectID      uuid.UUID
}

type cachedRelayDestination struct {
	destination *relayDestination
	expiresAt   time.Time
}

// relayDestination sends protobuf exports to one project's configured OTLP
// endpoint using its destination headers and HTTP policy.
type relayDestination struct {
	organizationID       string
	projectID            uuid.UUID
	endpoint             string
	headers              http.Header
	httpClient           *guardian.HTTPClient
	signalName           string
	includeSensitiveData bool
	// minSeverity drops log records below it. Unspecified keeps every record.
	minSeverity otelv1.LogRecord_SeverityNumber
}

type relayExportError struct {
	reason    relayReason
	retryable bool
	err       error
}

func (e *relayExportError) Error() string {
	return e.err.Error()
}

func (e *relayExportError) Unwrap() error {
	return e.err
}

func newSignalRelay(
	db *pgxpool.Pool,
	encryptionClient *encryption.Client,
	policy *guardian.Policy,
	dataSource string,
	endpointPath string,
	signalName string,
) *signalRelay {
	return &signalRelay{
		db:               db,
		encryptionClient: encryptionClient,
		policy:           policy,
		dataSource:       dataSource,
		endpointPath:     endpointPath,
		signalName:       signalName,
		now:              time.Now,
		maxRetries:       relayMaxRetries,
		timeout:          relayRequestTimeout,
		cacheMu:          sync.RWMutex{},
		destinationCache: make(map[relayRouteKey]cachedRelayDestination),
		destinationLoads: singleflight.Group{},
	}
}

func (r *signalRelay) destinationForRoute(ctx context.Context, key relayRouteKey) (*relayDestination, error) {
	now := r.now()
	if cached, ok := r.cachedDestination(key, now); ok {
		return r.validateCachedDestination(ctx, key, cached)
	}

	value, err, _ := r.destinationLoads.Do(relayRouteLoadKey(key), func() (any, error) {
		now := r.now()
		if cached, ok := r.cachedDestination(key, now); ok {
			validated, validateErr := r.validateCachedDestination(ctx, key, cached)
			if validateErr != nil {
				return nil, validateErr
			}
			return cachedRelayDestination{destination: validated, expiresAt: time.Time{}}, nil
		}

		destination, err := r.loadDestination(ctx, key)
		if err != nil {
			return nil, err
		}

		cached := cachedRelayDestination{destination: destination, expiresAt: time.Time{}}
		// Only exclude and missing destinations are safe to reuse: stale include
		// policy could disclose data after an include-to-exclude change.
		if destination == nil || !destination.includeSensitiveData {
			cached.expiresAt = now.Add(relayNonSensitiveDestinationCacheTTL)
			r.cacheDestination(key, cached, now)
		}
		return cached, nil
	})
	if err != nil {
		return nil, err
	}

	cached, ok := value.(cachedRelayDestination)
	if !ok {
		return nil, fmt.Errorf("unexpected cached relay destination type %T", value)
	}
	return cached.destination, nil
}

func (r *signalRelay) validateCachedDestination(
	ctx context.Context,
	key relayRouteKey,
	cached *relayDestination,
) (*relayDestination, error) {
	if cached == nil || r.db == nil {
		return cached, nil
	}
	active, err := dataexportsrepo.New(r.db).IsDataExportProjectActive(ctx, dataexportsrepo.IsDataExportProjectActiveParams{
		ProjectID:      key.projectID,
		OrganizationID: key.organizationID,
	})
	if err != nil {
		return nil, fmt.Errorf("check data export project active: %w", err)
	}
	if !active {
		r.evictCachedDestination(key)
		return nil, nil
	}
	return cached, nil
}

func (r *signalRelay) evictCachedDestination(key relayRouteKey) {
	r.cacheMu.Lock()
	cached, ok := r.destinationCache[key]
	if ok {
		delete(r.destinationCache, key)
	}
	r.cacheMu.Unlock()
	if ok {
		closeIdleRelayDestination(cached.destination)
	}
}

// relayRouteLoadKey converts a structured route key into the string required
// by singleflight.Group. The NUL byte delimits the organization ID from the
// fixed-format project UUID so distinct component pairs cannot concatenate to
// the same key.
func relayRouteLoadKey(key relayRouteKey) string {
	return key.organizationID + "\x00" + key.projectID.String()
}

func (r *signalRelay) loadDestination(ctx context.Context, key relayRouteKey) (*relayDestination, error) {
	config, err := dataexportsrepo.New(r.db).GetActiveOtelRouteDestination(ctx, dataexportsrepo.GetActiveOtelRouteDestinationParams{
		DefaultMinSeverity: dataexports.DefaultMCPConnectionLogMinSeverity,
		OrganizationID:     key.organizationID,
		ProjectID:          key.projectID,
		DataSource:         r.dataSource,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("get active OTEL route destination: %w", err)
	}

	headers := make(map[string]string)
	if config.HeadersEncrypted.Valid && config.HeadersEncrypted.String != "" {
		plaintext, err := r.encryptionClient.Decrypt(config.HeadersEncrypted.String)
		if err != nil {
			return nil, fmt.Errorf("decrypt destination headers: %w", err)
		}
		if err := json.Unmarshal([]byte(plaintext), &headers); err != nil {
			return nil, fmt.Errorf("decode destination headers: %w", err)
		}
	}

	destination, err := r.newDestination(key, config.EndpointUrl, headers, config.IncludeSensitiveData)
	if err != nil {
		return nil, err
	}
	if r.dataSource == dataexports.DataSourceMCPConnectionLogs {
		destination.minSeverity = connectionLogMinSeverity(config.MinSeverity)
	}
	return destination, nil
}

// connectionLogMinSeverity maps a route's level to the lowest severity it receives.
// An unknown level gets the most restrictive one.
func connectionLogMinSeverity(level string) otelv1.LogRecord_SeverityNumber {
	switch level {
	case dataexports.MinSeverityInfo:
		return otelv1.LogRecord_SEVERITY_NUMBER_INFO
	case dataexports.MinSeverityWarn:
		return otelv1.LogRecord_SEVERITY_NUMBER_WARN
	default:
		return otelv1.LogRecord_SEVERITY_NUMBER_ERROR
	}
}

func (r *signalRelay) newDestination(
	key relayRouteKey,
	baseURL string,
	headerValues map[string]string,
	includeSensitiveData bool,
) (*relayDestination, error) {
	endpoint, err := url.JoinPath(baseURL, r.endpointPath)
	if err != nil {
		return nil, fmt.Errorf("build forwarding endpoint: %w", err)
	}

	headers := make(http.Header, len(headerValues))
	for key, headerValue := range headerValues {
		headers.Set(key, headerValue)
	}
	// Include destinations are deliberately reloaded for every delivery so an
	// include-to-exclude policy change takes effect immediately. Their clients
	// are therefore short-lived and must not retain idle connections. Exclude
	// destinations live in the cache and use pooled connections across exports.
	var baseClient *guardian.HTTPClient
	if includeSensitiveData {
		baseClient = r.policy.Client()
	} else {
		baseClient = r.policy.PooledClient()
	}
	baseTransport := baseClient.Transport
	closeIdle := func() {
		if closer, ok := baseTransport.(interface{ CloseIdleConnections() }); ok {
			closer.CloseIdleConnections()
		}
	}
	// Strip Location on 3xx responses inside the transport so net/http.Client
	// never parses or follows redirects, preserving 3xx statuses even when
	// Location is malformed.
	baseClient.Transport = noRedirectRoundTripper{
		next:      baseTransport,
		closeIdle: closeIdle,
	}
	baseClient.CheckRedirect = func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}
	baseClient.Timeout = r.timeout

	httpClient := baseClient
	if r.maxRetries > 0 {
		retryConfig := guardian.DefaultRetryConfig()
		defaultCheckRetry := retryConfig.CheckRetry
		retryClient := retryablehttp.NewClient()
		retryClient.Logger = nil
		retryClient.HTTPClient = baseClient
		retryClient.RetryWaitMin = 100 * time.Millisecond
		retryClient.RetryWaitMax = time.Second
		retryClient.RetryMax = r.maxRetries
		retryClient.CheckRetry = func(ctx context.Context, response *http.Response, err error) (bool, error) {
			if response != nil && isRedirectStatus(response.StatusCode) {
				return false, nil
			}
			retry, retryErr := defaultCheckRetry(ctx, response, err)
			if retry || retryErr != nil {
				return retry, retryErr
			}
			return response != nil && response.StatusCode == http.StatusRequestTimeout, nil
		}
		retryClient.ErrorHandler = func(response *http.Response, err error, _ int) (*http.Response, error) {
			return response, err
		}
		httpClient = retryClient.StandardClient()
		httpClient.CheckRedirect = func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		}
		httpClient.Transport = noRedirectRoundTripper{
			next:      httpClient.Transport,
			closeIdle: closeIdle,
		}
		httpClient.Timeout = r.timeout
	}

	return &relayDestination{
		organizationID:       key.organizationID,
		projectID:            key.projectID,
		endpoint:             endpoint,
		headers:              headers,
		httpClient:           httpClient,
		signalName:           r.signalName,
		includeSensitiveData: includeSensitiveData,
		minSeverity:          otelv1.LogRecord_SEVERITY_NUMBER_UNSPECIFIED,
	}, nil
}

func (r *signalRelay) cacheDestination(key relayRouteKey, cached cachedRelayDestination, now time.Time) {
	var evicted []*relayDestination

	r.cacheMu.Lock()
	if replaced, ok := r.destinationCache[key]; ok {
		delete(r.destinationCache, key)
		if replaced.destination != nil && replaced.destination != cached.destination {
			evicted = append(evicted, replaced.destination)
		}
	}
	for cachedKey, candidate := range r.destinationCache {
		if now.Before(candidate.expiresAt) {
			continue
		}
		delete(r.destinationCache, cachedKey)
		if candidate.destination != nil {
			evicted = append(evicted, candidate.destination)
		}
	}
	for len(r.destinationCache) >= relayDestinationCacheMaxEntries {
		var evictKey relayRouteKey
		var evictCandidate cachedRelayDestination
		evictSet := false
		for cachedKey, candidate := range r.destinationCache {
			if !evictSet ||
				candidate.expiresAt.Before(evictCandidate.expiresAt) ||
				(candidate.expiresAt.Equal(evictCandidate.expiresAt) && relayRouteKeyLess(cachedKey, evictKey)) {
				evictKey = cachedKey
				evictCandidate = candidate
				evictSet = true
			}
		}
		delete(r.destinationCache, evictKey)
		if evictCandidate.destination != nil {
			evicted = append(evicted, evictCandidate.destination)
		}
	}
	r.destinationCache[key] = cached
	r.cacheMu.Unlock()

	for _, destination := range evicted {
		closeIdleRelayDestination(destination)
	}
}

func relayRouteKeyLess(left, right relayRouteKey) bool {
	if left.organizationID != right.organizationID {
		return left.organizationID < right.organizationID
	}
	return bytes.Compare(left.projectID[:], right.projectID[:]) < 0
}

func closeIdleRelayDestination(destination *relayDestination) {
	if destination == nil || destination.httpClient == nil {
		return
	}
	destination.httpClient.CloseIdleConnections()
}

func (r *signalRelay) cachedDestination(key relayRouteKey, now time.Time) (*relayDestination, bool) {
	r.cacheMu.RLock()
	cached, ok := r.destinationCache[key]
	if !ok {
		r.cacheMu.RUnlock()
		return nil, false
	}
	if now.Before(cached.expiresAt) {
		r.cacheMu.RUnlock()
		return cached.destination, true
	}
	r.cacheMu.RUnlock()

	// Recheck under the write lock: another goroutine may have refreshed this
	// project route after the expired read above.
	r.cacheMu.Lock()
	cached, ok = r.destinationCache[key]
	if !ok {
		r.cacheMu.Unlock()
		return nil, false
	}
	if now.Before(cached.expiresAt) {
		r.cacheMu.Unlock()
		return cached.destination, true
	}
	delete(r.destinationCache, key)
	r.cacheMu.Unlock()

	closeIdleRelayDestination(cached.destination)
	return nil, false
}

// export marshals and sends one OTLP export, returning the destination's HTTP
// status, zero when no response arrived. maxBytes of zero means no limit.
func (d *relayDestination) export(ctx context.Context, message proto.Message, maxBytes int) (int, error) {
	body, err := d.marshalExport(message, maxBytes)
	if err != nil {
		return 0, err
	}
	return d.sendExport(ctx, body)
}

// marshalExport encodes an export and checks it against maxBytes, zero meaning no limit.
func (d *relayDestination) marshalExport(message proto.Message, maxBytes int) ([]byte, error) {
	body, err := proto.Marshal(message)
	if err != nil {
		return nil, &relayExportError{
			reason:    relayReasonInvalid,
			retryable: false,
			err:       fmt.Errorf("marshal OTLP %s export: %w", d.signalName, err),
		}
	}
	if maxBytes > 0 && len(body) > maxBytes {
		return nil, &relayExportError{
			reason:    relayReasonInvalid,
			retryable: false,
			err:       fmt.Errorf("OTLP %s export is %d bytes, limit is %d", d.signalName, len(body), maxBytes),
		}
	}
	return body, nil
}

// sendExport posts an encoded export and returns the destination's HTTP status, zero when no response arrived.
func (d *relayDestination) sendExport(ctx context.Context, body []byte) (int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, d.endpoint, bytes.NewReader(body))
	if err != nil {
		return 0, &relayExportError{
			reason:    relayReasonPermanentHTTPError,
			retryable: false,
			err:       fmt.Errorf("create OTLP %s export request: %w", d.signalName, err),
		}
	}
	for key, values := range d.headers {
		for _, value := range values {
			req.Header.Add(key, value)
		}
	}
	req.Header.Set("Content-Type", "application/x-protobuf")

	response, err := d.httpClient.Do(req)
	if err != nil {
		return 0, &relayExportError{
			reason:    relayReasonNetworkError,
			retryable: true,
			err:       fmt.Errorf("send OTLP %s export: %w", d.signalName, err),
		}
	}
	defer o11y.NoLogDefer(func() error { return response.Body.Close() })

	if response.StatusCode >= http.StatusOK && response.StatusCode < http.StatusMultipleChoices {
		_, _ = io.Copy(io.Discard, response.Body)
		return response.StatusCode, nil
	}

	responseBody, _ := io.ReadAll(io.LimitReader(response.Body, maxRelayErrorBodyBytes))
	_, _ = io.Copy(io.Discard, response.Body)
	responseSnippet := guardian.PrintableBodySnippet(responseBody)
	reason, retryable := classifyRelayStatus(response.StatusCode)
	responseErr := fmt.Errorf("OTLP %s export returned %s", d.signalName, response.Status)
	if !retryable && responseSnippet != "" {
		responseErr = fmt.Errorf("OTLP %s export returned %s: %s", d.signalName, response.Status, responseSnippet)
	}
	return response.StatusCode, &relayExportError{
		reason:    reason,
		retryable: retryable,
		err:       responseErr,
	}
}

type noRedirectRoundTripper struct {
	next      http.RoundTripper
	closeIdle func()
}

func (t noRedirectRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := t.next.RoundTrip(req)
	if err != nil {
		return nil, fmt.Errorf("execute single-hop export request: %w", err)
	}
	if resp != nil && isRedirectStatus(resp.StatusCode) {
		resp.Header.Del("Location")
	}
	return resp, nil
}

func (t noRedirectRoundTripper) CloseIdleConnections() {
	if t.closeIdle != nil {
		t.closeIdle()
	}
}

func isRedirectStatus(statusCode int) bool {
	return statusCode >= http.StatusMultipleChoices && statusCode < http.StatusBadRequest
}

func classifyRelayStatus(statusCode int) (relayReason, bool) {
	switch {
	case statusCode >= http.StatusInternalServerError:
		return relayReasonHTTP5xx, true
	case statusCode == http.StatusRequestTimeout || statusCode == http.StatusTooManyRequests:
		return relayReasonHTTP4xx, true
	default:
		return relayReasonPermanentHTTPError, false
	}
}
