package ratelimit

import (
	"log/slog"
	"time"

	"github.com/redis/go-redis/v9"
	"go.opentelemetry.io/otel/metric"
)

// Limiter names of the product entry points. They namespace the Redis buckets
// and tag the ratelimit.decisions metric, so renaming one resets its buckets
// and splits its metric history.
const (
	// ClientRegistrationName limits OAuth dynamic client registration.
	ClientRegistrationName = "dcr_registration"

	// AuthorizeName limits OAuth authorization requests.
	AuthorizeName = "authorize"

	// DashboardLoginName limits dashboard sign-in starts.
	DashboardLoginName = "dashboard_login"

	// OrganizationCreationName limits creating organizations.
	OrganizationCreationName = "organization_creation"

	// clientRegistrationRefusal is the public message of a client
	// registration refused for its caller address.
	clientRegistrationRefusal = "too many client registrations from this address"

	// OrganizationCreationRefusal is the public message of an organization
	// creation refused by the OrganizationCreation limiter. It does not say
	// what the limit is keyed on.
	OrganizationCreationRefusal = "Too many attempts to create an organization. Try again later."
)

// Each Rate is a GCRA bucket: a caller may spend Burst at once, then one
// request per Interval/Tokens.
var (
	// ClientRegistrationRate allows a burst of 30, then one a minute. It is
	// the client registration limit that predates this table, unchanged.
	ClientRegistrationRate = Rate{Tokens: 60, Interval: time.Hour, Burst: 30}

	// AuthorizeRate allows a burst of 60, then one every 2 seconds. The
	// busiest external caller over 15 days was a browser at 8 a minute; the
	// rest is headroom for offices sharing an address.
	AuthorizeRate = PerMinute(30).WithBurst(60)

	// DashboardLoginRate allows a burst of 40, then one every 3 seconds. The
	// busiest external caller, after one redirect loop, was at 18 a minute.
	DashboardLoginRate = PerMinute(20).WithBurst(40)

	// OrganizationCreationRate allows a burst of 3, then one every 2.4 hours.
	// There is no per-address data; one person creates one or two.
	OrganizationCreationRate = Rate{Tokens: 10, Interval: 24 * time.Hour, Burst: 3}
)

// EntryPoints are the per-caller-address limiters on unauthenticated product
// entry points. Each field is nil without Redis, and a nil Limiter's Check
// allows every request.
type EntryPoints struct {
	// ClientRegistration limits OAuth dynamic client registration.
	ClientRegistration *Limiter

	// Authorize limits OAuth authorization requests.
	Authorize *Limiter

	// DashboardLogin limits dashboard sign-in starts.
	DashboardLogin *Limiter

	// OrganizationCreation limits creating organizations.
	OrganizationCreation *Limiter
}

// NewEntryPoints builds every entry-point limiter on redisClient. Client
// registration keys by ByCallerIP, as it always has; the others key by
// ByResolvedCallerIP. Build them once per process and share the value, so a
// bucket always has one name and one rate.
func NewEntryPoints(redisClient *redis.Client, meterProvider metric.MeterProvider, logger *slog.Logger) EntryPoints {
	if redisClient == nil {
		return EntryPoints{ClientRegistration: nil, Authorize: nil, DashboardLogin: nil, OrganizationCreation: nil}
	}
	store := NewRedisStore(redisClient)
	limiter := func(name string, budget Rate, keyFunc KeyFunc, opts ...Option) *Limiter {
		return New(store, name, budget, append([]Option{WithKey(keyFunc), WithMetrics(meterProvider), WithLogger(logger)}, opts...)...)
	}
	return EntryPoints{
		ClientRegistration:   limiter(ClientRegistrationName, ClientRegistrationRate, ByCallerIP, WithRefusalMessage(clientRegistrationRefusal)),
		Authorize:            limiter(AuthorizeName, AuthorizeRate, ByResolvedCallerIP),
		DashboardLogin:       limiter(DashboardLoginName, DashboardLoginRate, ByResolvedCallerIP),
		OrganizationCreation: limiter(OrganizationCreationName, OrganizationCreationRate, ByResolvedCallerIP, WithRefusalMessage(OrganizationCreationRefusal)),
	}
}
