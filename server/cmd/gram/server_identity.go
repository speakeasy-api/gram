package gram

import (
	"context"
	"fmt"
	"log/slog"
	"net/url"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"
	"github.com/speakeasy-api/gram/server/internal/auth/chatsessions"
	"github.com/speakeasy-api/gram/server/internal/auth/identity"
	"github.com/speakeasy-api/gram/server/internal/auth/sessions"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/billing"
	"github.com/speakeasy-api/gram/server/internal/cache"
	"github.com/speakeasy-api/gram/server/internal/feature"
	"github.com/speakeasy-api/gram/server/internal/growthsignals"
	"github.com/speakeasy-api/gram/server/internal/guardian"
	"github.com/speakeasy-api/gram/server/internal/mcpregistry"
	orgrepo "github.com/speakeasy-api/gram/server/internal/organizations/repo"
	"github.com/speakeasy-api/gram/server/internal/productfeatures"
	"github.com/speakeasy-api/gram/server/internal/signins"
	"github.com/speakeasy-api/gram/server/internal/thirdparty/posthog"
	"github.com/speakeasy-api/gram/server/internal/thirdparty/pylon"
	stripeclient "github.com/speakeasy-api/gram/server/internal/thirdparty/stripe"
	"github.com/speakeasy-api/gram/server/internal/thirdparty/workos"
	"github.com/speakeasy-api/gram/server/internal/urls"
	userrepo "github.com/speakeasy-api/gram/server/internal/users/repo"
	"github.com/speakeasy-api/gram/server/internal/usersessions"
	"github.com/speakeasy-api/gram/server/internal/usersessions/authserver"
	"github.com/urfave/cli/v2"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/trace"
)

type serverIdentity struct {
	Posthog         *posthog.Posthog
	Features        feature.Provider
	WorkOS          *workos.Client
	WorkOSAvailable bool
	Stripe          stripeclient.Client
	Billing         billing.Repository
	BillingTracker  billing.Tracker
	ProductFeatures *productfeatures.Client
	SiteURL         *url.URL
	Growth          *growthsignals.Emitter
	Identity        *identity.Resolver
	Sessions        *sessions.Manager
	ChatSessions    *chatsessions.Manager
}

func parseSiteURL(raw string) (*url.URL, error) {
	siteURL, err := mcpregistry.ParseAssetBaseURL(raw)
	if err != nil {
		return nil, fmt.Errorf("invalid site URL: %w", err)
	}
	return siteURL, nil
}

func newServerIdentity(ctx context.Context, c *cli.Context, logger *slog.Logger, tracerProvider trace.TracerProvider, db *pgxpool.Pool, redisClient *redis.Client, guardianPolicy *guardian.Policy) (*serverIdentity, error) {
	siteURL, err := parseSiteURL(c.String("site-url"))
	if err != nil {
		return nil, err
	}
	pylonClient, err := pylon.NewPylon(logger, c.String("pylon-verification-secret"))
	if err != nil {
		return nil, fmt.Errorf("failed to create pylon client: %w", err)
	}
	posthogClient := posthog.New(ctx, logger, c.String("posthog-api-key"), c.String("posthog-endpoint"), c.String("posthog-personal-api-key"))
	featureFlags := newFeatureFlags(ctx, c, logger, posthogClient)
	workosClient, available, err := newWorkOSClient(guardianPolicy, c)
	if err != nil {
		return nil, fmt.Errorf("failed to create WorkOS client: %w", err)
	}
	stripeClient, err := newStripeClient(ctx, logger, guardianPolicy, c)
	if err != nil {
		return nil, err
	}
	billingRepo, billingTracker, err := newBillingProvider(ctx, logger, tracerProvider, guardianPolicy, redisClient, posthogClient, stripeClient, db, c)
	if err != nil {
		return nil, err
	}
	umClient := newIDPUserManagementClient(guardianPolicy, c.String("idp-client-secret"), c)
	if umClient == nil {
		return nil, fmt.Errorf("failed to create IDP user management client: idp-client-secret is required")
	}
	// The URL receives Google bearer tokens: HTTPS only, plain loopback locally.
	googleUserInfoURL := c.String("google-userinfo-url")
	if googleUserInfoURL != "" && !urls.IsAbsoluteHTTPS(googleUserInfoURL) && (c.String("environment") != "local" || !urls.IsAbsoluteHTTPSOrLoopback(googleUserInfoURL)) {
		return nil, fmt.Errorf("google-userinfo-url must be an absolute HTTPS URL")
	}
	idpClient := identity.NewWorkOSAdapter(umClient).WithGoogleUserInfoURL(googleUserInfoURL).WithEvidence(identity.EvidenceConfig{
		Logger:        logger,
		MeterProvider: otel.GetMeterProvider(),
		Enabled:       signins.EvidenceGate(db, featureFlags),
	})
	productFeatures := productfeatures.NewClient(logger, tracerProvider, db, redisClient)

	growth := growthsignals.NewEmitter(logger, posthogClient, growthsignals.NewDatabaseEnricher(db), siteURL)
	resolver := identity.NewResolver(logger, tracerProvider, cache.NewRedisCacheAdapter(redisClient), c.String("idp-base-url"), c.String("idp-client-id"), idpClient, workosClient, orgrepo.New(db), userrepo.New(db), pylonClient, posthogClient, growth, cache.SuffixNone)
	resolver.SetNewOrganizationProvisioning(identity.NewOrganizationProvisioning{
		SeedFeatures: productfeatures.SeedNewOrganizationDefaultsTx,
		SeedAuthClientDefaults: func(ctx context.Context, tx pgx.Tx, organizationID string) error {
			return authz.SeedPersonalAuthClientDefaultTx(ctx, tx, organizationID)
		},
		// A new organization's MCP sign-in is served on the server URL, which
		// every caller validates at startup.
		ProvisionIssuer: usersessions.NewOrganizationIssuerProvisioner(newAuditLogger(), authserver.Hosts{ServerURL: c.String("server-url"), AuthenticationHostBaseURL: "", PlatformHosts: nil}),
	})
	manager := sessions.NewManager(logger, tracerProvider, db, redisClient, cache.SuffixNone, idpClient, billingRepo, resolver)
	manager.SetFlags(featureFlags)
	return &serverIdentity{Posthog: posthogClient, Features: featureFlags, WorkOS: workosClient, WorkOSAvailable: available, Stripe: stripeClient, Billing: billingRepo, BillingTracker: billingTracker, ProductFeatures: productFeatures, SiteURL: siteURL, Growth: growth, Identity: resolver, Sessions: manager, ChatSessions: chatsessions.NewManager(logger, db, redisClient, c.String(usersessions.JWTSigningKeyFlag), manager)}, nil
}
