// Package guardian provides HTTP client construction with network security
// policy enforcement, OpenTelemetry instrumentation, resilience (rate
// limiting and circuit breaking), and optional retry logic.
//
// It addresses these concerns:
//
//   - SSRF prevention: outbound connections are checked at the dialer level
//     against a configurable blocklist of CIDR ranges (all RFC-defined private
//     and reserved ranges by default). Because the check runs inside
//     [net.Dialer.ControlContext] after DNS resolution, it cannot be bypassed
//     by DNS rebinding.
//
//   - Safe HTTP transports: [net/http.DefaultTransport] and
//     [net/http.DefaultClient] are package-level globals that any code can
//     mutate at runtime, making their behaviour unpredictable. Policy.Client
//     and Policy.PooledClient avoid this by constructing fresh, isolated
//     transports for every call via [github.com/hashicorp/go-cleanhttp].
//
//   - Observability: every returned [http.Client] has its transport wrapped
//     with [go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp] so
//     all outbound HTTP calls are traced without per-call-site boilerplate.
//
//   - Resilience: clients built with [WithResilience] rate limit and circuit
//     break requests per partition (upstream host by default) at the
//     transport layer, so every call — including those made inside
//     third-party SDKs holding a *http.Client — is guarded uniformly.
package guardian

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/hashicorp/go-cleanhttp"
	"github.com/hashicorp/go-retryablehttp"
	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
	metricnoop "go.opentelemetry.io/otel/metric/noop"
	"go.opentelemetry.io/otel/trace"

	"github.com/speakeasy-api/gram/server/internal/dns"
)

type HTTPClient = http.Client

type closeIdleRoundTripper struct {
	http.RoundTripper
	closeIdleConnections func()
}

func (t *closeIdleRoundTripper) CloseIdleConnections() {
	t.closeIdleConnections()
}

var (
	ErrBadHost   = fmt.Errorf("bad host")
	ErrBlockedIP = fmt.Errorf("blocked ip")
)

var defaultBlockedCIDRBlocks = []*net.IPNet{
	// Source: https://www.rfc-editor.org/rfc/rfc5735
	mustParseCIDR("10.0.0.0/8"),         /* Private network - RFC 1918 */
	mustParseCIDR("172.16.0.0/12"),      /* Private network - RFC 1918 */
	mustParseCIDR("192.168.0.0/16"),     /* Private network - RFC 1918 */
	mustParseCIDR("127.0.0.0/8"),        /* Loopback - RFC 1122, Section 3.2.1.3 */
	mustParseCIDR("0.0.0.0/8"),          /* Current network (only valid as source address) - RFC 1122, Section 3.2.1.3 */
	mustParseCIDR("169.254.0.0/16"),     /* Link-local - RFC 3927 */
	mustParseCIDR("192.0.0.0/24"),       /* IETF Protocol Assignments - RFC 5736 */
	mustParseCIDR("192.0.2.0/24"),       /* TEST-NET-1, documentation and examples - RFC 5737 */
	mustParseCIDR("198.51.100.0/24"),    /* TEST-NET-2, documentation and examples - RFC 5737 */
	mustParseCIDR("203.0.113.0/24"),     /* TEST-NET-3, documentation and examples - RFC 5737 */
	mustParseCIDR("192.88.99.0/24"),     /* IPv6 to IPv4 relay (includes 2002::/16) - RFC 3068 */
	mustParseCIDR("198.18.0.0/15"),      /* Network benchmark tests - RFC 2544 */
	mustParseCIDR("224.0.0.0/4"),        /* IP multicast (former Class D network) - RFC 3171 */
	mustParseCIDR("240.0.0.0/4"),        /* Reserved (former Class E network) - RFC 1112, Section 4 */
	mustParseCIDR("255.255.255.255/32"), /* Broadcast - RFC 919, Section 7 */
	mustParseCIDR("100.64.0.0/10"),      /* Shared Address Space - RFC 6598 */

	// Source: https://www.iana.org/assignments/iana-ipv6-special-registry/iana-ipv6-special-registry.xhtml
	mustParseCIDR("::/128"),        /* Unspecified Address - RFC 4291 */
	mustParseCIDR("::1/128"),       /* Loopback - RFC 4291 */
	mustParseCIDR("100::/64"),      /* Discard prefix - RFC 6666 */
	mustParseCIDR("2001::/23"),     /* IETF Protocol Assignments - RFC 2928 */
	mustParseCIDR("2001:2::/48"),   /* Benchmarking - RFC5180 */
	mustParseCIDR("2001:db8::/32"), /* Addresses used in documentation and example source code - RFC 3849 */
	mustParseCIDR("2001::/32"),     /* Teredo tunneling - RFC4380 - RFC8190 */
	mustParseCIDR("fc00::/7"),      /* Unique local address - RFC 4193 - RFC 8190 */
	mustParseCIDR("fe80::/10"),     /* Link-local address - RFC 4291 */
	mustParseCIDR("ff00::/8"),      /* Multicast - RFC 3513 */
	mustParseCIDR("2002::/16"),     /* 6to4 - RFC 3056 */
	mustParseCIDR("64:ff9b::/96"),  /* IPv4/IPv6 translation - RFC 6052 */
	mustParseCIDR("2001:10::/28"),  /* Deprecated (previously ORCHID) - RFC 4843 */
	mustParseCIDR("2001:20::/28"),  /* ORCHIDv2 - RFC7343 */
}

type RetryConfig struct {
	WaitMin     time.Duration // Minimum time to wait
	WaitMax     time.Duration // Maximum time to wait
	MaxAttempts int           // Maximum number of retries

	// CheckRetry specifies the policy for handling retries, and is called
	// after each request. The default policy is [retryablehttp.DefaultRetryPolicy].
	CheckRetry retryablehttp.CheckRetry

	// Backoff specifies the policy for how long to wait between retries
	Backoff retryablehttp.Backoff

	// ErrorHandler specifies the custom error handler to use, if any
	ErrorHandler retryablehttp.ErrorHandler

	// PrepareRetry can prepare the request for retry operation, for example re-sign it
	PrepareRetry retryablehttp.PrepareRetry
}

// DefaultRetryConfig returns a [RetryConfig] populated with the defaults from
// [github.com/hashicorp/go-retryablehttp]. Use it as a starting point when
// only a few fields need to be overridden.
func DefaultRetryConfig() *RetryConfig {
	return &RetryConfig{
		WaitMin:     1 * time.Second,
		WaitMax:     30 * time.Second,
		MaxAttempts: 4,
		CheckRetry:  retryablehttp.DefaultRetryPolicy,
		Backoff:     retryablehttp.DefaultBackoff,
		// Exhausted retries surface as *RetriesExhaustedError so callers
		// keep the final attempt's status and body instead of the opaque
		// "giving up" message that discards the response.
		ErrorHandler: retriesExhaustedErrorHandler,
		PrepareRetry: nil,
	}
}

type httpClientOptions struct {
	otelHTTPOptions   []otelhttp.Option
	retryConfig       *RetryConfig
	resolver          *net.Resolver
	allowedCIDRBlocks []*net.IPNet
	dialTimeout       *time.Duration
	resilience        *resilienceOptions
	checkRedirect     func(req *http.Request, via []*http.Request) error
	internalCatalog   bool
}

// ClientOption configures a single [Policy.Client] / [Policy.PooledClient]
// call. Values are produced by the With* helpers in this package (e.g.
// [WithAllowedCIDRBlocks]); callers outside the package hold and pass them
// but cannot construct new ones.
type ClientOption = func(*httpClientOptions)

// WithOTelHTTPOptions appends additional [otelhttp.Option] values to the
// OpenTelemetry transport instrumentation. Use this to configure trace
// propagation, filters, or span name formatters on a per-client basis.
func WithOTelHTTPOptions(options ...otelhttp.Option) func(*httpClientOptions) {
	return func(o *httpClientOptions) {
		o.otelHTTPOptions = options
	}
}

// WithDefaultRetryConfig enables retry behaviour using the defaults from
// [DefaultRetryConfig].
func WithDefaultRetryConfig() func(*httpClientOptions) {
	return func(o *httpClientOptions) {
		o.retryConfig = DefaultRetryConfig()
	}
}

// WithAllowedCIDRBlocks permits this client to dial IPs inside the given CIDR
// blocks even when the policy's blocklist would otherwise reject them. Use it
// only for clients whose destinations are trusted and not user-controlled —
// e.g. the assistant runtime client dialing GKE runner pods by the (RFC1918)
// pod IP it resolved from the Kubernetes API. The relaxation is scoped to this
// client; the policy's global enforcement is unchanged. Invalid CIDRs are
// ignored, so validate them at the configuration boundary.
func WithAllowedCIDRBlocks(cidrs ...string) func(*httpClientOptions) {
	return func(o *httpClientOptions) {
		for _, cidr := range cidrs {
			if cidr == "" {
				continue
			}
			if block, err := parseCIDR(cidr); err == nil {
				o.allowedCIDRBlocks = append(o.allowedCIDRBlocks, block)
			}
		}
	}
}

// WithDialTimeout bounds only the TCP connect phase for this client,
// replacing the policy dialer's default. A non-positive value disables the
// dial timeout, leaving connects bounded only by request contexts. A raw
// negative [net.Dialer.Timeout] would instead fail every dial with an
// already-expired deadline, so it is normalized to zero here.
func WithDialTimeout(timeout time.Duration) func(*httpClientOptions) {
	return func(o *httpClientOptions) {
		if timeout < 0 {
			timeout = 0
		}
		o.dialTimeout = &timeout
	}
}

// WithCheckRedirect installs the client's redirect policy, the same hook as
// [http.Client.CheckRedirect]. It is invoked once per redirect by the client
// that follows them, which sits inside the retry layer when
// [WithRetryConfig] is also set. Return [http.ErrUseLastResponse] to hand
// 3xx responses back to the caller untouched; any other error fails the
// request without a retry, since the refusal would repeat.
func WithCheckRedirect(fn func(req *http.Request, via []*http.Request) error) func(*httpClientOptions) {
	return func(o *httpClientOptions) {
		o.checkRedirect = fn
	}
}

// WithoutRedirects makes the client return every 3xx response to the caller
// instead of following it. Use it for requests that carry credentials or a
// body to a tenant-chosen endpoint, such as token and registration POSTs.
func WithoutRedirects() func(*httpClientOptions) {
	return WithCheckRedirect(func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	})
}

// redirectRefusedError marks a redirect the client's [WithCheckRedirect]
// policy rejected. The refusal is deterministic, so the retry layer never
// re-sends the request.
type redirectRefusedError struct{ err error }

func (e *redirectRefusedError) Error() string { return e.err.Error() }
func (e *redirectRefusedError) Unwrap() error { return e.err }

// markRedirectRefusals wraps a redirect policy so every refusal other than
// [http.ErrUseLastResponse] is recognisable to noRetryOnRedirectRefusal.
func markRedirectRefusals(fn func(req *http.Request, via []*http.Request) error) func(req *http.Request, via []*http.Request) error {
	return func(req *http.Request, via []*http.Request) error {
		err := fn(req, via)
		if err == nil || errors.Is(err, http.ErrUseLastResponse) {
			return err
		}
		return &redirectRefusedError{err: err}
	}
}

// noRetryOnRedirectRefusal stops the retry policy from re-sending a request
// whose redirect the client's policy refused.
func noRetryOnRedirectRefusal(next retryablehttp.CheckRetry) retryablehttp.CheckRetry {
	if next == nil {
		next = retryablehttp.DefaultRetryPolicy
	}
	return func(ctx context.Context, resp *http.Response, err error) (bool, error) {
		if _, ok := errors.AsType[*redirectRefusedError](err); ok {
			return false, err
		}
		return next(ctx, resp, err)
	}
}

// WithRetryConfig enables retry behaviour using the provided [RetryConfig].
func WithRetryConfig(config *RetryConfig) func(*httpClientOptions) {
	return func(o *httpClientOptions) {
		o.retryConfig = config
	}
}

type Policy struct {
	tracerProvider    trace.TracerProvider
	blockedCIDRBlocks []*net.IPNet
	resolver          dns.Resolver
	limiter           Limiter
	breaker           Breaker
	tlsRootCAs        *x509.CertPool
	internalCatalog   *catalogRule
}

// WithResolver is a functional option that sets the Policy's resolver.
// This is intended for tests that need to inject a [dns.MockResolver]; production
// code should use the default resolver supplied by the constructor.
func WithResolver(resolver dns.Resolver) func(*Policy) {
	return func(p *Policy) {
		p.resolver = resolver
	}
}

// WithExtraBlockedCIDRBlocks returns a policy option that refuses the given
// CIDR blocks in addition to the policy's existing blocklist. It never
// removes a block. It returns an error if any block cannot be parsed, so an
// operator typo fails startup instead of being ignored.
func WithExtraBlockedCIDRBlocks(cidrs ...string) (func(*Policy), error) {
	blocks := make([]*net.IPNet, 0, len(cidrs))
	for _, cidr := range cidrs {
		block, err := parseCIDR(strings.TrimSpace(cidr))
		if err != nil {
			return nil, fmt.Errorf("%s: parse cidr: %w", cidr, err)
		}
		blocks = append(blocks, block)
	}
	return func(p *Policy) {
		p.blockedCIDRBlocks = append(slices.Clone(p.blockedCIDRBlocks), blocks...)
	}, nil
}

// WithBlockedCIDRBlocks adds refused blocks for tests; invalid CIDRs are ignored.
func WithBlockedCIDRBlocks(cidrs ...string) func(*Policy) {
	return func(p *Policy) {
		blocks := slices.Clone(p.blockedCIDRBlocks)
		for _, cidr := range cidrs {
			if block, err := parseCIDR(cidr); err == nil {
				blocks = append(blocks, block)
			}
		}
		p.blockedCIDRBlocks = blocks
	}
}

// WithTLSRootCAs is a functional option that replaces the root CA pool used
// by clients built from this Policy. This is intended for tests that fetch
// from httptest.NewTLSServer instances (whose certificates are self-signed);
// production code should rely on the system pool by leaving this unset.
func WithTLSRootCAs(pool *x509.CertPool) func(*Policy) {
	return func(p *Policy) {
		p.tlsRootCAs = pool
	}
}

// WithLimiter sets the rate limiter backing clients built with
// [WithResilience]. Defaults to a [NoopLimiter] that admits everything: pass
// an [InProcLimiter] for per-process limits or a [RedisRateLimiter] when
// limits must hold across replicas. A [NewNoopLimiter]-built NoopLimiter
// still admits everything but reports the bucket-count gauge, previewing
// partition cardinality before enforcement is switched on.
func WithLimiter(limiter Limiter) func(*Policy) {
	return func(p *Policy) {
		p.limiter = limiter
	}
}

// WithBreaker sets the circuit breaker backing clients built with
// [WithResilience]. Defaults to a [NoopBreaker] that admits everything: pass
// an [InProcBreaker] to enforce breaker policies. A [NewNoopBreaker]-built
// NoopBreaker still admits everything but reports the instance-count gauge,
// previewing partition cardinality before enforcement is switched on.
func WithBreaker(breaker Breaker) func(*Policy) {
	return func(p *Policy) {
		p.breaker = breaker
	}
}

// NewDefaultPolicy creates a new Policy that blocks common private and reserved
// IP ranges.
func NewDefaultPolicy(tracerProvider trace.TracerProvider, options ...func(*Policy)) *Policy {
	return newPolicy(tracerProvider, defaultBlockedCIDRBlocks, options...)
}

func newPolicy(tracerProvider trace.TracerProvider, blockedCIDRBlocks []*net.IPNet, options ...func(*Policy)) *Policy {
	// Limiter and breaker state deliberately lives on the Policy: clients are
	// often constructed per call site or per request, and resilience state
	// must outlive them. Resilience names are the partition key namespace,
	// so one shared pair serves every named configuration. The
	// no-op defaults make resilience enforcement strictly opt-in via
	// WithLimiter/WithBreaker.
	policy := &Policy{
		tracerProvider:    tracerProvider,
		blockedCIDRBlocks: blockedCIDRBlocks,
		resolver:          dns.NewNetResolver(),
		limiter:           nil,
		breaker:           nil,
		tlsRootCAs:        nil,
		internalCatalog:   nil,
	}

	for _, option := range options {
		option(policy)
	}

	if policy.limiter == nil {
		policy.limiter = NewNoopLimiter(
			slog.New(slog.DiscardHandler),
			metricnoop.NewMeterProvider(),
		)
	}

	if policy.breaker == nil {
		policy.breaker = NewNoopBreaker(
			slog.New(slog.DiscardHandler),
			metricnoop.NewMeterProvider(),
		)
	}

	return policy
}

// NewUnsafePolicy creates a new Policy with the provided disallowed CIDR blocks.
// It returns an error if any of the CIDR blocks cannot be parsed.
// Use NewDefaultPolicy for a safe default that blocks common private and
// reserved IP ranges.
func NewUnsafePolicy(tracerProvider trace.TracerProvider, disallowedCIDRBlocks []string, options ...func(*Policy)) (*Policy, error) {
	var disallowedBlocks []*net.IPNet
	for _, cidr := range disallowedCIDRBlocks {
		block, err := parseCIDR(cidr)
		if err != nil {
			return nil, fmt.Errorf("%s: parse cidr: %w", cidr, err)
		}
		disallowedBlocks = append(disallowedBlocks, block)
	}

	return newPolicy(tracerProvider, disallowedBlocks, options...), nil
}

// PooledClient returns an [http.Client] backed by a pooled transport that
// keeps idle connections alive for reuse. It is appropriate for long-lived
// clients that make repeated requests to the same host(s). Do not use it for
// short-lived or one-off requests as idle connections hold open file
// descriptors until they time out.
func (p *Policy) PooledClient(options ...func(*httpClientOptions)) *HTTPClient {
	return p.clientWithBaseTransport(withoutProxy(cleanhttp.DefaultPooledTransport()), options...)
}

// Client returns an [http.Client] that opens a new connection for every
// request (keepalives disabled). Because connections are never held idle,
// the client cannot leak file descriptors, making it safe for short-lived
// or one-off requests where connection reuse is unnecessary.
func (p *Policy) Client(options ...func(*httpClientOptions)) *HTTPClient {
	return p.clientWithBaseTransport(withoutProxy(cleanhttp.DefaultTransport()), options...)
}

// withoutProxy clears the transport's proxy so every request dials its
// target directly. The dialer's address check sees only the address it
// connects to; through a proxy that would be the proxy, not the target.
func withoutProxy(transport *http.Transport) *http.Transport {
	transport.Proxy = nil
	return transport
}

func (p *Policy) clientWithBaseTransport(transport *http.Transport, options ...func(*httpClientOptions)) *HTTPClient {
	var opts httpClientOptions
	for _, option := range options {
		option(&opts)
	}

	dialer := p.clientDialer(opts, opts.allowedCIDRBlocks)
	transport.DialContext = dialer.DialContext

	// Merge into any existing transport TLS config rather than replacing
	// it, so a future option that sets client certificates or pinning is
	// not silently discarded when a root pool is also configured.
	if p.tlsRootCAs != nil {
		if transport.TLSClientConfig == nil {
			transport.TLSClientConfig = &tls.Config{RootCAs: p.tlsRootCAs, MinVersion: tls.VersionTLS12}
		} else {
			transport.TLSClientConfig.RootCAs = p.tlsRootCAs
		}
	}

	otelOpts := []otelhttp.Option{otelhttp.WithTracerProvider(p.tracerProvider)}
	otelOpts = append(otelOpts, opts.otelHTTPOptions...)

	// The annotator sits inside otelhttp, where the request context carries
	// the outbound HTTP span, and stamps the gram.resilience.* dimensions
	// derived per request by the resilience transport.
	// Requests the catalog rule permits get their own transport, whose dialer
	// admits the catalog address. Keeping the two connection pools apart means
	// no other request can reuse a connection opened to the catalog.
	var base http.RoundTripper = transport
	closeIdle := transport.CloseIdleConnections
	if opts.internalCatalog && p.internalCatalog != nil {
		catalog := p.internalCatalog
		catalogTransport := transport.Clone()
		catalogBlocks := append(slices.Clone(opts.allowedCIDRBlocks), catalog.block)
		catalogTransport.DialContext = catalogDialContext(catalog, dialer, p.clientDialer(opts, catalogBlocks))
		base = catalogRouter{rule: catalog, catalog: catalogTransport, other: transport}
		closeIdle = func() {
			transport.CloseIdleConnections()
			catalogTransport.CloseIdleConnections()
		}
	}
	base = redirectHopMarker{next: base}
	if opts.resilience != nil {
		base = &resilienceSpanAnnotator{next: base}
	}

	// Retries sit outside the resilience layer so every attempt is admitted
	// and counted individually, and resilience sits outside otelhttp so only
	// requests that actually go out produce HTTP spans.
	var roundTripper http.RoundTripper = otelhttp.NewTransport(base, otelOpts...)
	if opts.resilience != nil {
		roundTripper = &resilienceTransport{
			next:    roundTripper,
			name:    opts.resilience.name,
			config:  opts.resilience.config,
			limiter: p.limiter,
			breaker: p.breaker,
		}
	}
	roundTripper = &closeIdleRoundTripper{
		RoundTripper:         roundTripper,
		closeIdleConnections: closeIdle,
	}

	if opts.retryConfig == nil {
		return &http.Client{Transport: roundTripper, CheckRedirect: opts.checkRedirect}
	}

	retryClient := retryablehttp.NewClient()
	retryClient.Logger = nil // avoid noisy logs from retryablehttp
	retryClient.HTTPClient = &http.Client{
		Transport:     roundTripper,
		CheckRedirect: opts.checkRedirect,
	}

	checkRetry := opts.retryConfig.CheckRetry
	if opts.resilience != nil {
		checkRetry = noRetryOnResilienceDenial(checkRetry)
	}
	if opts.checkRedirect != nil {
		retryClient.HTTPClient.CheckRedirect = markRedirectRefusals(opts.checkRedirect)
		checkRetry = noRetryOnRedirectRefusal(checkRetry)
	}

	retryClient.RetryWaitMin = opts.retryConfig.WaitMin
	retryClient.RetryWaitMax = opts.retryConfig.WaitMax
	retryClient.RetryMax = opts.retryConfig.MaxAttempts
	retryClient.ErrorHandler = opts.retryConfig.ErrorHandler
	retryClient.PrepareRetry = opts.retryConfig.PrepareRetry

	// Nil CheckRetry/Backoff must keep retryablehttp's defaults: the client
	// invokes Backoff unconditionally and would panic on a nil value.
	if checkRetry != nil {
		retryClient.CheckRetry = checkRetry
	}
	if opts.retryConfig.Backoff != nil {
		retryClient.Backoff = opts.retryConfig.Backoff
	}

	client := retryClient.StandardClient()
	// The inner client owns the redirect policy, so the only 3xx that reaches
	// this layer is one the callback already chose to hand back; stop here
	// without invoking the callback a second time.
	if opts.checkRedirect != nil {
		client.CheckRedirect = func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		}
	}
	client.Transport = &closeIdleRoundTripper{
		RoundTripper:         client.Transport,
		closeIdleConnections: closeIdle,
	}
	return client
}

// clientDialer builds the policy dialer for one client, permitting
// allowedCIDRBlocks and applying the client's resolver and dial timeout.
func (p *Policy) clientDialer(opts httpClientOptions, allowedCIDRBlocks []*net.IPNet) *net.Dialer {
	dialOpts := []func(*dialerOptions){}
	if opts.resolver != nil {
		dialOpts = append(dialOpts, WithDialerResolver(opts.resolver))
	}
	if len(allowedCIDRBlocks) > 0 {
		dialOpts = append(dialOpts, WithDialerAllowedCIDRBlocks(allowedCIDRBlocks))
	}
	dialer := p.Dialer(dialOpts...)
	if opts.dialTimeout != nil {
		dialer.Timeout = *opts.dialTimeout
	}
	return dialer
}

type dialerOptions struct {
	resolver          *net.Resolver
	allowedCIDRBlocks []*net.IPNet
}

func WithDialerResolver(resolver *net.Resolver) func(*dialerOptions) {
	return func(o *dialerOptions) {
		o.resolver = resolver
	}
}

// WithDialerAllowedCIDRBlocks permits the dialer to connect to IPs inside the
// given blocks even when the policy blocklist covers them. See
// [WithAllowedCIDRBlocks] for when this is appropriate.
func WithDialerAllowedCIDRBlocks(blocks []*net.IPNet) func(*dialerOptions) {
	return func(o *dialerOptions) {
		o.allowedCIDRBlocks = blocks
	}
}

// Dialer returns a [net.Dialer] that enforces the policy's CIDR blocklist via
// [net.Dialer.ControlContext]. The check runs after DNS resolution on the
// raw IP address, so it cannot be bypassed by hostnames that resolve to
// blocked ranges. If the resolved IP falls within a blocked CIDR block the
// dial fails with [ErrBlockedIP]; malformed addresses fail with [ErrBadHost].
//
// Client and PooledClient use this dialer internally. Use Dialer directly only
// when you need to build a custom [http.Transport].
func (p *Policy) Dialer(options ...func(*dialerOptions)) *net.Dialer {
	var opts dialerOptions
	for _, option := range options {
		option(&opts)
	}

	resolver := opts.resolver
	if resolver == nil {
		resolver = p.resolver.Resolver()
	}

	return &net.Dialer{
		Timeout:   30 * time.Second,
		KeepAlive: 30 * time.Second,
		DualStack: true,
		Resolver:  resolver,
		ControlContext: func(ctx context.Context, network string, address string, conn syscall.RawConn) error {
			host, _, err := net.SplitHostPort(address)
			if err != nil {
				return fmt.Errorf("%s: split host port: %w: %w", address, ErrBadHost, err)
			}

			ip := net.ParseIP(host)
			if ip == nil {
				return fmt.Errorf("%s: %w: bad ip", address, ErrBadHost)
			}

			return p.checkIP(ip, opts.allowedCIDRBlocks...)
		},
	}
}

// ValidateHost checks whether the given host is permitted by the policy's
// CIDR blocklist. If host is an IP literal, it is checked directly; otherwise
// host is resolved via the policy's resolver and every returned address is
// checked. Returns [ErrBlockedIP] when any address falls within a blocked
// CIDR, and [ErrBadHost] when host is empty, fails to resolve, or resolves to
// no addresses.
// CIDR allowance options apply as they do to Client; other options are ignored.
// With [WithInternalCatalog], the catalog address is permitted only when host
// is the catalog domain or a subdomain of it; the scheme and port are checked
// by [Policy.ValidateHTTPSURL] and at dial time.
//
// ValidateHost is intended for management-time URL validation so that callers
// reject blocked hosts before persisting them. Runtime enforcement still
// happens via [Policy.Dialer] regardless.
//
// For hostnames with multiple resolved addresses, ValidateHost fails closed:
// any single blocked address rejects the host. This is stricter than the
// runtime [net.Dialer], which only fails when it actually attempts a blocked
// address. The asymmetry is intentional — validation should not persist a row
// whose host points anywhere blocked, even if a public address happens to be
// tried first at dial time.
func (p *Policy) ValidateHost(ctx context.Context, host string, options ...ClientOption) error {
	var opts httpClientOptions
	for _, option := range options {
		option(&opts)
	}
	allowed := opts.allowedCIDRBlocks
	if opts.internalCatalog && p.internalCatalog.matchesHost(host) {
		allowed = append(slices.Clone(allowed), p.internalCatalog.block)
	}

	return p.validateHost(ctx, host, allowed)
}

func (p *Policy) validateHost(ctx context.Context, host string, allowedCIDRBlocks []*net.IPNet) error {
	if host == "" {
		return fmt.Errorf("%w: empty host", ErrBadHost)
	}

	if ip := net.ParseIP(host); ip != nil {
		return p.checkIP(ip, allowedCIDRBlocks...)
	}

	ips, err := p.resolver.LookupIP(ctx, "ip", host)
	if err != nil {
		return fmt.Errorf("%s: lookup ip: %w: %w", host, ErrBadHost, err)
	}
	if len(ips) == 0 {
		return fmt.Errorf("%s: %w: no addresses", host, ErrBadHost)
	}

	for _, ip := range ips {
		if err := p.checkIP(ip, allowedCIDRBlocks...); err != nil {
			return err
		}
	}

	return nil
}

// ValidateHTTPURL checks that rawURL is an absolute http or https URL whose
// host is permitted by the policy's CIDR blocklist. It validates the URL
// string and resolves the host; it does not connect. Runtime enforcement still
// happens via [Policy.Dialer] on the subsequent request, including each
// redirect. Callers that fetch user-supplied content (OpenAPI specs, images)
// should use [Policy.ValidateHTTPSURL] instead so the body cannot travel in
// the clear. CIDR allowance options apply as they do to Client;
// other client options do not affect URL validation.
func (p *Policy) ValidateHTTPURL(ctx context.Context, rawURL string, options ...ClientOption) (*url.URL, error) {
	return p.validateAbsoluteURL(ctx, rawURL, []string{"http", "https"}, options...)
}

// ValidateHTTPSURL is [Policy.ValidateHTTPURL] restricted to https. Use it for
// user-supplied fetch URLs so the request cannot be MITM'd in transit.
func (p *Policy) ValidateHTTPSURL(ctx context.Context, rawURL string, options ...ClientOption) (*url.URL, error) {
	return p.validateAbsoluteURL(ctx, rawURL, []string{"https"}, options...)
}

func (p *Policy) validateAbsoluteURL(ctx context.Context, rawURL string, schemes []string, options ...ClientOption) (*url.URL, error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return nil, fmt.Errorf("parse url: %w", err)
	}

	if !slices.Contains(schemes, u.Scheme) {
		if len(schemes) == 1 {
			return nil, fmt.Errorf("url scheme must be %s", schemes[0])
		}
		return nil, fmt.Errorf("url scheme must be http or https")
	}

	if u.Host == "" {
		return nil, fmt.Errorf("url must include a host")
	}

	var opts httpClientOptions
	for _, option := range options {
		option(&opts)
	}
	allowed := opts.allowedCIDRBlocks
	if opts.internalCatalog && p.internalCatalog.permitsURL(u) {
		allowed = append(slices.Clone(allowed), p.internalCatalog.block)
	}

	if err := p.validateHost(ctx, u.Hostname(), allowed); err != nil {
		return nil, fmt.Errorf("validate host: %w", err)
	}

	return u, nil
}

// HTTPSRedirectPolicy returns a redirect policy for clients that fetch
// tenant-chosen URLs. It follows at most maxHops redirects, and each hop must
// be an absolute https URL without userinfo whose host passes
// [Policy.ValidateHTTPSURL] with options. The dialer also checks the resolved
// address of every hop.
func (p *Policy) HTTPSRedirectPolicy(maxHops int, options ...ClientOption) func(req *http.Request, via []*http.Request) error {
	return func(req *http.Request, via []*http.Request) error {
		if len(via) > maxHops {
			return fmt.Errorf("stopped after %d redirects", maxHops)
		}
		if req.URL.User != nil {
			return errors.New("redirect url must not contain userinfo")
		}
		if _, err := p.ValidateHTTPSURL(req.Context(), req.URL.String(), options...); err != nil {
			return fmt.Errorf("validate redirect url: %w", err)
		}
		return nil
	}
}

// checkIP applies explicit CIDR allowances before the policy's blocklist,
// returning [ErrBlockedIP] for blocked addresses. It is the shared CIDR-membership
// test used by both [Policy.Dialer]'s ControlContext callback and
// [Policy.ValidateHost], so that runtime and management-time enforcement stay
// in sync.
func (p *Policy) checkIP(ip net.IP, allowedCIDRBlocks ...*net.IPNet) error {
	for _, block := range allowedCIDRBlocks {
		if block.Contains(ip) {
			return nil
		}
	}
	for _, block := range p.blockedCIDRBlocks {
		if block.Contains(ip) {
			return fmt.Errorf("%s: %w", ip, ErrBlockedIP)
		}
	}
	return nil
}

func parseCIDR(cidr string) (*net.IPNet, error) {
	_, block, err := net.ParseCIDR(cidr)
	if err != nil {
		return nil, fmt.Errorf("parse CIDR %s: %w", cidr, err)
	}

	return block, nil
}

func mustParseCIDR(cidr string) *net.IPNet {
	v, err := parseCIDR(cidr)
	if err != nil {
		panic(err)
	}

	return v
}
