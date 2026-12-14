package gram

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/speakeasy-api/gram/server/internal/assets"
	"github.com/speakeasy-api/gram/server/internal/organizations"
	"github.com/speakeasy-api/gram/server/internal/remotemcp"
	"github.com/speakeasy-api/gram/server/internal/remotesessions"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"
	"github.com/sourcegraph/conc/pool"
	"github.com/urfave/cli/v2"
	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
	"go.opentelemetry.io/otel"
	"go.temporal.io/sdk/client"
	goahttp "goa.design/goa/v3/http"

	"github.com/speakeasy-api/gram/server/internal/admin"
	"github.com/speakeasy-api/gram/server/internal/adminmcp"
	"github.com/speakeasy-api/gram/server/internal/assistantidentity"
	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/background"
	"github.com/speakeasy-api/gram/server/internal/cache"
	"github.com/speakeasy-api/gram/server/internal/catalogpromotion"
	"github.com/speakeasy-api/gram/server/internal/chat/analysis"
	"github.com/speakeasy-api/gram/server/internal/control"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/customdomains"
	"github.com/speakeasy-api/gram/server/internal/deployments"
	"github.com/speakeasy-api/gram/server/internal/deviceagentversions"
	"github.com/speakeasy-api/gram/server/internal/encryption"
	"github.com/speakeasy-api/gram/server/internal/feature"
	"github.com/speakeasy-api/gram/server/internal/guardian"
	"github.com/speakeasy-api/gram/server/internal/keys"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionattempts"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionattempts/problemalerts"
	"github.com/speakeasy-api/gram/server/internal/mcpregistry"
	"github.com/speakeasy-api/gram/server/internal/mcpregistry/catalogue"
	"github.com/speakeasy-api/gram/server/internal/middleware"
	"github.com/speakeasy-api/gram/server/internal/networkingress/ingresscredentials"
	"github.com/speakeasy-api/gram/server/internal/o11y"
	"github.com/speakeasy-api/gram/server/internal/organizations/orgprovision"
	"github.com/speakeasy-api/gram/server/internal/orgencryption"
	"github.com/speakeasy-api/gram/server/internal/plugins"
	"github.com/speakeasy-api/gram/server/internal/plugins/marketplacetokens"
	"github.com/speakeasy-api/gram/server/internal/productfeatures"
	"github.com/speakeasy-api/gram/server/internal/sessiontokens"
	"github.com/speakeasy-api/gram/server/internal/telemetry"
	telemetryrepo "github.com/speakeasy-api/gram/server/internal/telemetry/repo"
	"github.com/speakeasy-api/gram/server/internal/thirdparty/loops"
	"github.com/speakeasy-api/gram/server/internal/thirdparty/posthog"
	stripeclient "github.com/speakeasy-api/gram/server/internal/thirdparty/stripe"
	"github.com/speakeasy-api/gram/server/internal/trialemails"
	"github.com/speakeasy-api/gram/server/internal/usage"
	"github.com/speakeasy-api/gram/server/internal/usersessions"
	"github.com/speakeasy-api/gram/server/internal/usersessions/authserver"
	"github.com/speakeasy-api/gram/server/internal/usersessions/cimd"
)

func newAdminStripeClient(
	ctx context.Context,
	logger *slog.Logger,
	guardianPolicy *guardian.Policy,
	c *cli.Context,
) stripeclient.Client {
	client, err := newStripeClient(ctx, logger, guardianPolicy, c)
	if err != nil {
		logger.WarnContext(ctx, "Stripe billing unavailable; continuing without Stripe", attr.SlogError(err))
		return nil
	}
	return client
}

// resolveAdminAssetStorage never guesses a filesystem location. A gs URI is
// self-describing; other locations require an explicit backend.
func resolveAdminAssetStorage(backend, uri string) (assetStorageOptions, error) {
	if uri == "" {
		return assetStorageOptions{}, errors.New("assets URI is not configured")
	}
	if backend == "fs" {
		return assetStorageOptions{assetsBackend: backend, assetsURI: uri}, nil
	}
	if backend != "" && backend != "gcs" {
		return assetStorageOptions{}, errors.New("unsupported explicit assets backend")
	}
	parsed, err := url.Parse(uri)
	if err != nil || parsed.Scheme != "gs" || parsed.Hostname() == "" || parsed.Host != parsed.Hostname() || parsed.User != nil || parsed.RawQuery != "" || parsed.ForceQuery || parsed.Fragment != "" {
		return assetStorageOptions{}, errors.New("assets backend unresolved: GCS requires a valid gs URI with a bucket")
	}
	return assetStorageOptions{assetsBackend: "gcs", assetsURI: uri}, nil
}

func newAdminCommand() *cli.Command {
	var shutdownFuncs []func(context.Context) error

	flags := []cli.Flag{
		&cli.StringFlag{
			Name:    "address",
			Value:   ":8084",
			Usage:   "HTTP address to listen on",
			EnvVars: []string{"GRAM_ADMIN_SERVER_ADDRESS"},
		},
		&cli.StringFlag{
			Name:    "control-address",
			Value:   ":8085",
			Usage:   "HTTP address to listen on",
			EnvVars: []string{"GRAM_ADMIN_CONTROL_ADDRESS"},
		},
		controlDebugEndpointsCLIFlag(),
		pluginPublicationEmitFlag(),
		&cli.StringFlag{
			Name:     "admin-server-url",
			Usage:    "The URL of the admin server",
			EnvVars:  []string{"GRAM_ADMIN_SERVER_URL"},
			Required: true,
		},
		&cli.BoolFlag{
			Name:    "admin-mcp-enabled",
			Usage:   "Enable the staff Admin MCP on the private admin ingress",
			EnvVars: []string{"GRAM_ADMIN_MCP_ENABLED"},
		},
		&cli.StringFlag{
			Name:    "admin-mcp-signing-key",
			Usage:   "Independent signing key for staff Admin MCP access tokens",
			EnvVars: []string{"GRAM_ADMIN_MCP_SIGNING_KEY"},
		},
		&cli.BoolFlag{
			Name:    "admin-mcp-writes-enabled",
			Usage:   "Switch for staff Admin MCP writes. Off by default",
			EnvVars: []string{"GRAM_ADMIN_MCP_WRITES_ENABLED"},
		},
		&cli.StringFlag{
			Name:     "environment",
			Usage:    "The current server environment", // local, dev, prod
			Required: true,
			EnvVars:  []string{"GRAM_ENVIRONMENT"},
		},
		&cli.StringFlag{
			Name:    "temporal-address",
			Usage:   "Address of the Temporal server",
			EnvVars: []string{"TEMPORAL_ADDRESS"},
		},
		&cli.StringFlag{
			Name:    "temporal-namespace",
			Usage:   "Namespace of the Temporal server",
			EnvVars: []string{"TEMPORAL_NAMESPACE"},
		},
		&cli.StringFlag{
			Name:    "temporal-task-queue",
			Usage:   "Task queue of the Temporal server",
			EnvVars: []string{"TEMPORAL_TASK_QUEUE"},
			Value:   "main",
		},
		&cli.StringFlag{
			Name:    "temporal-client-cert",
			Usage:   "Client cert of the Temporal server",
			EnvVars: []string{"TEMPORAL_CLIENT_CERT"},
		},
		&cli.StringFlag{
			Name:    "temporal-client-key",
			Usage:   "Client key of the Temporal server",
			EnvVars: []string{"TEMPORAL_CLIENT_KEY"},
		},
		&cli.StringFlag{
			Name:     "ssl-key-file",
			Usage:    "The SSL key file path to use for the server",
			Required: false,
			EnvVars:  []string{"GRAM_SSL_KEY_FILE"},
		},
		&cli.StringFlag{
			Name:     "ssl-cert-file",
			Usage:    "The SSL certifate file path to use for the server",
			Required: false,
			EnvVars:  []string{"GRAM_SSL_CERT_FILE"},
		},
		&cli.StringFlag{
			Name:     "site-url",
			Usage:    "The URL of the site",
			EnvVars:  []string{"GRAM_SITE_URL"},
			Required: true,
		},
		&cli.StringFlag{
			Name:    "server-url",
			Usage:   "The public URL of the Speakeasy server, used to build MCP server URLs. Defaults to site-url.",
			EnvVars: []string{"GRAM_SERVER_URL"},
		},
		&cli.StringFlag{
			Name:    "authz-issuer-url",
			Usage:   "Speakeasy platform signing issuer origin. Without it the assistant identity migration is unavailable.",
			EnvVars: []string{"GRAM_AUTHZ_ISSUER_URL"},
		},
		&cli.StringFlag{
			Name:     "database-url",
			Usage:    "Database URL",
			EnvVars:  []string{"GRAM_DATABASE_URL"},
			Required: true,
		},
		&cli.BoolFlag{
			Name:    "unsafe-db-log",
			Usage:   "Turn on unsafe database logging. WARNING: This will log all database queries and data to the console.",
			EnvVars: []string{"GRAM_UNSAFE_DB_LOG"},
			Value:   false,
		},
		&cli.BoolFlag{
			Name:    "with-otel-tracing",
			Usage:   "Enable OpenTelemetry traces",
			EnvVars: []string{"GRAM_ENABLE_OTEL_TRACES"},
		},
		&cli.BoolFlag{
			Name:    "with-otel-metrics",
			Usage:   "Enable OpenTelemetry metrics",
			EnvVars: []string{"GRAM_ENABLE_OTEL_METRICS"},
		},
		&cli.StringFlag{
			Name:    "redis-cache-addr",
			Usage:   "Address of the redis cache server",
			EnvVars: []string{"GRAM_REDIS_CACHE_ADDR"},
		},
		&cli.StringFlag{
			Name:    "redis-cache-password",
			Usage:   "Password for the redis cache server",
			EnvVars: []string{"GRAM_REDIS_CACHE_PASSWORD"},
		},
		&cli.StringFlag{
			Name:     "admin-encryption-key",
			Usage:    "Key for App level AES encryption/decyryption",
			Required: true,
			EnvVars:  []string{"GRAM_ADMIN_ENCRYPTION_KEY"},
		},
		&cli.StringFlag{
			Name:    "admin-oidc-client-id",
			Usage:   "OAuth 2.0 client ID for the admin login flow",
			EnvVars: []string{"GRAM_ADMIN_OIDC_CLIENT_ID"},
		},
		&cli.StringFlag{
			Name:    "admin-oidc-client-secret",
			Usage:   "OAuth 2.0 client secret for the admin login flow",
			EnvVars: []string{"GRAM_ADMIN_OIDC_CLIENT_SECRET"},
		},
		&cli.StringSliceFlag{
			Name:    "admin-allowed-hds",
			Usage:   "Comma-separated Google Workspace hosted domains allowed to authenticate against the admin service",
			Value:   cli.NewStringSlice("speakeasyapi.dev", "speakeasy.com"),
			EnvVars: []string{"GRAM_ADMIN_ALLOWED_HDS"},
		},
		&cli.StringSliceFlag{
			Name:    "admin-allowed-origins",
			Usage:   "Comma-separated browser origins permitted to make credentialed cross-origin requests to the admin API (e.g. https://admin.speakeasy.com).",
			EnvVars: []string{"GRAM_ADMIN_ALLOWED_ORIGINS"},
		},
		&cli.BoolFlag{
			Name:    "admin-cross-origin-cookies",
			Usage:   "When true, rewrite admin session cookies to SameSite=None; Secure so browsers send them on cross-origin fetches from the admin web UI. Required whenever the SPA origin differs from the admin API origin (local dev with separate Vite + admin ports, prod with admin.* SPA hitting gram-admin.*).",
			EnvVars: []string{"GRAM_ADMIN_CROSS_ORIGIN_COOKIES"},
		},
		&cli.StringFlag{
			Name:    "admin-cookie-domain",
			Usage:   "Optional Domain attribute applied to admin session cookies when admin-cross-origin-cookies is enabled (e.g. .speakeasy.com). Leave empty for localhost-only setups.",
			EnvVars: []string{"GRAM_ADMIN_COOKIE_DOMAIN"},
		},
		&cli.StringFlag{
			Name:    "admin-oidc-emulator-url",
			Usage:   "Base URL for the OAuth 2.0 and OIDC emulator",
			EnvVars: []string{"GRAM_ADMIN_OIDC_EMULATOR_URL"},
		},
		&cli.StringSliceFlag{
			Name:     "disallowed-cidr-blocks",
			Usage:    "List of CIDR blocks to block for SSRF protection",
			EnvVars:  []string{"GRAM_DISALLOWED_CIDR_BLOCKS"},
			Required: false,
		},
		internalCatalogFlag(),
		internalCatalogDomainFlag(),
		&cli.PathFlag{
			Name:     "config-file",
			Usage:    "Path to a config file to load. Supported formats are JSON, TOML and YAML.",
			EnvVars:  []string{"GRAM_CONFIG_FILE"},
			Required: false,
		},
		&cli.StringFlag{
			Name:     "workos-api-key",
			Usage:    "WorkOS API key for user identity lookups and organization creation.",
			EnvVars:  []string{"WORKOS_API_KEY"},
			Required: false,
		},
		&cli.StringFlag{
			Name:     "workos-environment-id",
			Usage:    "WorkOS environment ID used to link organizations to the WorkOS dashboard. Leave unset to hide those links.",
			EnvVars:  []string{"WORKOS_ENVIRONMENT_ID"},
			Required: false,
		},
		&cli.StringFlag{
			Name:     "workos-endpoint",
			Usage:    "Base URL for WorkOS API calls. Leave unset for production (defaults to https://api.workos.com); set to the dev-idp's mock-workos mode for fully-local development.",
			EnvVars:  []string{"WORKOS_API_URL"},
			Required: false,
		},
		&cli.StringFlag{
			Name:     "idp-client-id",
			Usage:    "OIDC client ID for the identity provider",
			EnvVars:  []string{"GRAM_IDP_CLIENT_ID"},
			Required: false,
		},
		&cli.StringFlag{
			Name:     "idp-client-secret",
			Usage:    "Client secret for local admin API calls through dev-idp",
			EnvVars:  []string{"GRAM_IDP_CLIENT_SECRET"},
			Required: false,
		},
		&cli.StringFlag{Name: "assets-backend", EnvVars: []string{"GRAM_ASSETS_BACKEND"}, Usage: "Asset backend (fs or gcs); inferred only from a gs:// URI when omitted"},
		&cli.StringFlag{Name: "assets-uri", EnvVars: []string{"GRAM_ASSETS_URI"}, Usage: "Shared asset storage location; logos are unavailable when unresolved"},
		// The server's own flag names and environment variables, so a deployment
		// already running gram-server needs no new secrets. The encryption key
		// is the application-wide one, not admin-encryption-key.
		&cli.StringFlag{
			Name:     "encryption-key",
			Usage:    "Key for App level AES encryption/decryption",
			EnvVars:  []string{"GRAM_ENCRYPTION_KEY"},
			Required: false,
		},
		&cli.StringFlag{
			Name:    "openrouter-dev-key",
			Usage:   "Dev API key for OpenRouter (primarily for local development) - https://openrouter.ai/settings/keys",
			EnvVars: []string{"OPENROUTER_DEV_KEY"},
		},
		&cli.StringFlag{
			Name:     "loops-api-key",
			Usage:    "Loops API key for trial lifecycle contact updates. Empty or 'unset' disables Loops writes.",
			EnvVars:  []string{"LOOPS_API_KEY"},
			Required: false,
		},
	}
	flags = append(flags, stripeFlags()...)
	flags = append(flags, clickHouseFlags()...)
	flags = append(flags, clickHouseReadFlags()...)
	flags = append(flags, platformHostsCLIFlag())
	flags = append(flags, orgDefaultHostFlags()...)
	flags = append(flags, posthogFlags()...)
	flags = append(flags, customDomainTargetSuffixFlag())
	flags = append(flags, orgEncryptionFlags()...)
	flags = append(flags, staffFlags()...)
	flags = append(flags, pluginsFlags()...)
	flags = append(flags, openRouterFederationFlags()...)

	return &cli.Command{
		Name:  "admin",
		Usage: "Start the Speakeasy admin server",
		Flags: flags,
		Action: func(c *cli.Context) error {
			siteURL, err := parseSiteURL(c.String("site-url"))
			if err != nil {
				return fmt.Errorf("invalid site-url: %w", err)
			}
			if c.String("environment") == "prod" && siteURL.Scheme != "https" {
				return fmt.Errorf("invalid site-url: HTTPS is required in production")
			}
			staffOrg, err := staffOrganizationFromCLI(c)
			if err != nil {
				return err
			}

			serviceName := "gram-admin"
			serviceEnv := c.String("environment")
			appinfo := o11y.PullAppInfo(c.Context)
			appinfo.Command = "admin"
			logger := PullLogger(c.Context).With(
				attr.SlogComponent("admin"),
				attr.SlogServiceName(serviceName),
				attr.SlogServiceVersion(shortGitSHA()),
				attr.SlogServiceEnv(serviceEnv),
			)

			ctx, cancel := context.WithCancel(c.Context)
			defer cancel()

			shutdown, err := o11y.SetupOTelSDK(ctx, logger, o11y.SetupOTelSDKOptions{
				ServiceName:    serviceName,
				ServiceVersion: shortGitSHA(),
				GitSHA:         GitSHA,
				Partition:      PullPartition(ctx),
				EnableTracing:  c.Bool("with-otel-tracing"),
				EnableMetrics:  c.Bool("with-otel-metrics"),
			})
			if err != nil {
				return fmt.Errorf("setup opentelemetry sdk: %w", err)
			}
			shutdownFuncs = append(shutdownFuncs, shutdown)

			tracerProvider := otel.GetTracerProvider()
			meterProvider := otel.GetMeterProvider()
			slog.SetDefault(logger)

			temporalEnv, temporalShutdown, err := newTemporalClient(logger, meterProvider, temporalClientOptions{
				address:      c.String("temporal-address"),
				namespace:    c.String("temporal-namespace"),
				taskQueue:    c.String("temporal-task-queue"),
				certPEMBlock: []byte(c.String("temporal-client-cert")),
				keyPEMBlock:  []byte(c.String("temporal-client-key")),
			})
			if err != nil {
				return fmt.Errorf("failed to create temporal client: %w", err)
			}
			chatAnalysisSignaler := analysis.Signaler(admin.ChatAnalysisTriggerUnavailable{})
			var openRouterSpendCap admin.OpenRouterSpendCapScheduler
			temporalHealth := []*o11y.NamedResource[client.Client]{}
			if temporalEnv != nil {
				shutdownFuncs = append(shutdownFuncs, temporalShutdown)
				chatAnalysisSignaler = &background.TemporalChatAnalysisSignaler{TemporalEnv: temporalEnv, Logger: logger}
				openRouterSpendCap = &background.OpenRouterKeyRefresher{TemporalEnv: temporalEnv}
				temporalHealth = append(temporalHealth, &o11y.NamedResource[client.Client]{Name: "default", Resource: temporalEnv.Client()})
			}

			db, err := newDBClient(ctx, logger, meterProvider, c.String("database-url"), dbClientOptions{
				enableUnsafeLogging: c.Bool("unsafe-db-log"),
			})
			if err != nil {
				return fmt.Errorf("failed to connect to database: %w", err)
			}
			defer db.Close()
			if err := verifyStaffOrganization(ctx, logger, db, staffOrg); err != nil {
				return err
			}

			err = o11y.StartObservers(meterProvider, db)
			if err != nil {
				return fmt.Errorf("failed to create observers: %w", err)
			}

			redisClient, err := newRedisClient(ctx, redisClientOptions{
				redisAddr:     c.String("redis-cache-addr"),
				redisPassword: c.String("redis-cache-password"),
				enableTracing: false,
			})
			if err != nil {
				return fmt.Errorf("failed to connect to redis: %w", err)
			}

			guardianPolicy, err := newGuardianPolicy(c, logger, tracerProvider, meterProvider, redisClient)
			if err != nil {
				return err
			}

			stripeClient := newAdminStripeClient(ctx, logger, guardianPolicy, c)
			chDB, chShutdown, err := newClickhouseClient(ctx, logger, c)
			if err != nil {
				return fmt.Errorf("connect to clickhouse database: %w", err)
			}
			defer o11y.LogDefer(ctx, logger, "failed to shut down clickhouse client", func() error { return chShutdown(ctx) })
			// Admin reads run on the read replica. chDB stays for the migration
			// tools, which write.
			chReadDB, chReadShutdown, err := newClickhouseReadClient(ctx, logger, c)
			if err != nil {
				return fmt.Errorf("connect to clickhouse read replica: %w", err)
			}
			defer o11y.LogDefer(ctx, logger, "failed to shut down clickhouse read client", func() error { return chReadShutdown(ctx) })
			billingTelemetry := telemetryrepo.New(chReadDB)

			adminEncryption, err := encryption.New(c.String("admin-encryption-key"))
			if err != nil {
				return fmt.Errorf("failed to create admin encryption client: %w", err)
			}

			adminServerURL, err := url.Parse(c.String("admin-server-url"))
			if err != nil {
				return fmt.Errorf("failed to parse admin server url: %w", err)
			}

			adminOIDCClient, err := newAdminOIDCClient(ctx, c, tracerProvider, guardianPolicy, adminServerURL)
			if err != nil {
				return fmt.Errorf("failed to create admin OIDC client: %w", err)
			}

			mux := goahttp.NewMuxer()
			// Outermost, so every admin response gets the safe defaults.
			mux.Use(middleware.SafeResponseHeaders)
			mux.Use(func(h http.Handler) http.Handler {
				return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.Method == http.MethodGet && r.URL.Path == "/healthz" {
						w.WriteHeader(http.StatusOK)
						return
					}

					h.ServeHTTP(w, r)
				})
			})
			adminAllowedOrigins := c.StringSlice("admin-allowed-origins")
			adminCookieDomain := c.String("admin-cookie-domain")
			adminCrossOriginCookies := c.Bool("admin-cross-origin-cookies")

			if len(adminAllowedOrigins) == 0 {
				logger.WarnContext(ctx, "no admin allowed origins configured, so only same-host writes are accepted")
			}

			mux.Use(middleware.AdminCORS(adminAllowedOrigins))
			mux.Use(middleware.AdminOriginCheck(adminAllowedOrigins))
			mux.Use(func(h http.Handler) http.Handler {
				return otelhttp.NewHandler(h, "http", otelhttp.WithServerName("gram"))
			})
			mux.Use(middleware.RouteLabelerMiddleware)
			mux.Use(middleware.NewHTTPLoggingMiddleware(logger))
			mux.Use(middleware.NewRecovery(logger))
			mux.Use(middleware.AdminCookieAttributes(adminCrossOriginCookies, adminCookieDomain))
			mux.Use(admin.SessionMiddleware)

			adminWorkOSClient := newAdminWorkOSOrganizationCreator(ctx, logger, guardianPolicy, c)
			applicationEncryption, err := newAdminIssuerEncryption(c.String("encryption-key"))
			if err != nil {
				return err
			}
			gcpIdentity := newGCPIdentity(ctx, logger, c)
			// Built whether or not the application key is set: the remote
			// session service and the Tailscale OAuth client migration need
			// both, but the organization encryption transition methods need only
			// organization encryption. Building it here stops admin at
			// startup when it is misconfigured.
			orgEncryption, err := newOrgEncryption(ctx, logger, c, db, gcpIdentity, audit.NewLogger(), meterProvider)
			if err != nil {
				return err
			}
			adminOpenRouter, err := newAdminOpenRouter(ctx, logger, tracerProvider, guardianPolicy, db, redisClient, c, staffOrg)
			if err != nil {
				return fmt.Errorf("configure admin OpenRouter client: %w", err)
			}
			productFeatures := productfeatures.NewClient(logger, tracerProvider, db, redisClient)
			posthogClient := posthog.New(ctx, logger, c.String("posthog-api-key"), c.String("posthog-endpoint"), c.String("posthog-personal-api-key"))
			authz.SetUpstreamSelectorWriteGate(newAdminUpstreamSelectorWriteGate(ctx, c, logger, posthogClient))
			mcpServerURL := siteURL
			if raw := c.String("server-url"); raw != "" {
				mcpServerURL, err = url.Parse(raw)
				if err != nil {
					return fmt.Errorf("invalid server-url: %w", err)
				}
				if err := validateServerURL(mcpServerURL, c.String("environment")); err != nil {
					return fmt.Errorf("invalid server-url: %w", err)
				}
			}
			platformHosts, err := customdomains.ParsePlatformHosts(c.StringSlice(platformHostsFlag))
			if err != nil {
				return fmt.Errorf("invalid platform hosts: %w", err)
			}
			orgHosts, err := orgHostResolverFromCLI(c, mcpServerURL, siteURL, c.String("environment"), platformHosts)
			if err != nil {
				return err
			}
			loopsWorkflowClient := loops.NewWorkflowClient(ctx, logger, guardianPolicy, c.String("loops-api-key"))
			trialNotifier := trialemails.NewService(db, loopsWorkflowClient, logger, orgHosts)

			billingOperations := usage.NewBillingOperations(logger, db, stripeClient, billingTelemetry, audit.NewLogger(), chReadDB, staffOrg)
			if err := admin.SeedSupportMatrix(ctx, db); err != nil {
				return fmt.Errorf("initialize support matrix: %w", err)
			}
			registryValidator, err := mcpregistry.LoadValidator()
			if err != nil {
				return fmt.Errorf("load registry validator: %w", err)
			}
			codeOwned, err := catalogue.CodeOwned()
			if err != nil {
				return fmt.Errorf("load mcp catalogue: %w", err)
			}
			// Entries the code catalogue owns are edited in the repository;
			// every deploy replaces them, including the icons they ship.
			catalogueSecrets, err := catalogue.CodeSecretSlots()
			if err != nil {
				return fmt.Errorf("load mcp catalogue secret slots: %w", err)
			}
			registryService := mcpregistry.New(db, registryValidator).WithAssetBaseURL(siteURL).WithCodeOwned(codeOwned).WithSecretSlots(catalogueSecrets)
			if err := registryService.Ready(ctx); err != nil {
				return fmt.Errorf("registry readiness: %w", err)
			}
			if err := organizations.SyncOnboardingSteps(ctx, db); err != nil {
				return fmt.Errorf("sync onboarding steps: %w", err)
			}
			adminService := admin.NewService(logger, tracerProvider, db, redisClient, adminOIDCClient, adminEncryption, adminAllowedOrigins, adminWorkOSClient, adminOpenRouter, trialNotifier, productFeatures, chatAnalysisSignaler, openRouterSpendCap, billingOperations, telemetry.NewSupportCoverage(db, chReadDB), telemetry.NewMCPServerHealth(db, chReadDB), siteURL, registryService, staffOrg)
			// The admin server's assets location is optional. Without it, a local
			// stack has no fixture publisher, so repository migration is
			// unavailable while the rest of the admin server starts.
			pluginGitHub, _, _, err := newPluginGitHubConfig(c, guardianPolicy.Client(), tracerProvider)
			switch {
			case errors.Is(err, errLocalPluginAssetsUnset):
				logger.InfoContext(ctx, "plugin repository migration unavailable: no GitHub App credentials or assets-uri configured")
				pluginGitHub = nil
			case err != nil:
				return err
			}
			adminService.SetPluginRepositoryGitHub(pluginGitHub)

			publicationRequests := plugins.PublicationRequests{Enabled: c.Bool(pluginPublicationEmitFlagName)}
			adminService.SetPublicationRequests(publicationRequests)
			adminService.SetProviderHealth(mcpconnectionattempts.NewProviderHealth(logger, chDB, staffOrg))
			adminService.SetConnectionProblems(problemalerts.NewReader(logger.With(attr.SlogComponent("admin_connection_problems")), chReadDB, db, newFeatureChecker(logger, productFeatures, productfeatures.FeatureLogs)), newFeatureFlags(ctx, c, logger, posthogClient))
			adminService.SetOrganizationGroupIdentifier(posthogClient)
			// Staff preview and run the idle API key revocation with the job the
			// daily run uses: the same flag provider and audit log.
			adminService.SetIdleAPIKeyRevocation(keys.IdleAPIKeyRevocation{
				DB:                   db,
				Audit:                audit.NewLogger(),
				Flags:                newFeatureFlags(ctx, c, logger, posthogClient),
				Logger:               logger,
				InternalOrganization: staffOrg,
				PageSize:             1000,
				// A run on demand holds its request open, so it gets less
				// time than a scheduled one; out_of_time tells staff to run
				// again.
				TimeBudget:      2 * time.Minute,
				ReportBudget:    30 * time.Second,
				Now:             time.Now,
				ListRevokedKeys: false,
			})
			var projectRedeployer admin.ProjectRedeployer
			var customDomainLifecycle admin.CustomDomainLifecycle
			if temporalEnv != nil {
				projectRedeployer = deployments.NewStaffRedeployer(logger, tracerProvider, db, temporalEnv, audit.NewLogger())
				adminService.SetProjectRedeployer(projectRedeployer)
				adminService.SetMemoryEvalRunStarter(&background.TemporalMemoryEvalRunStarter{TemporalEnv: temporalEnv})
				customDomainLifecycle = &background.CustomDomainRegistrationClient{TemporalEnv: temporalEnv}
				adminService.SetCustomDomainLifecycle(customDomainLifecycle)
			}
			var assistantIdentities *assistantidentity.Service
			if c.String("authz-issuer-url") != "" {
				assistantIdentities = newAssistantIdentities(c, audit.NewLogger())
				adminService.SetAssistantIdentities(assistantIdentities)
			}
			adminService.SetCatalogPromotionService(catalogpromotion.New(db, registryService, productFeatures, telemetry.NewMCPServerHealth(db, chDB), nil, guardianPolicy))
			adminService.SetRemoteMCPStaffService(remotemcp.NewStaffService(logger, db, guardianPolicy, audit.NewLogger()))
			adminService.SetMCPServerURL(mcpServerURL)
			adminService.SetCIMDInspector(cimd.NewResolver(guardianPolicy, meterProvider, logger))
			adminService.SetHookClients(telemetry.NewHookClients(chReadDB))
			adminService.SetDeviceAgentVersions(deviceagentversions.NewStore(redisClient))
			hooksVersionPolicy, err := plugins.HooksVersionPolicy()
			if err != nil {
				return fmt.Errorf("hooks version policy: %w", err)
			}
			adminService.SetHookFleet(telemetry.NewHookFleet(chDB), hooksVersionPolicy)
			adminService.SetNewOrganizationDefaultHost(orgHosts.NewOrganizationDefaultHost())
			adminService.SetOrganizationCreationRecorder(orgprovision.NewCreationRecorder(meterProvider))
			adminService.SetWorkOSEnvironmentID(c.String("workos-environment-id"))
			adminService.SetStripeDashboardMode(c.String("stripe-api-key"))
			customDomainTargetSuffix, err := customDomainTargetSuffixFromCLI(c)
			if err != nil {
				return err
			}
			adminService.SetCustomDomainTargetSuffix(customDomainTargetSuffix)
			if applicationEncryption != nil {
				adminService.SetApplicationEncryption(applicationEncryption)
				adminService.SetRemoteSessionService(remotesessions.NewGlobalService(logger, tracerProvider, meterProvider, db, applicationEncryption, orgEncryption.ClientSecrets(logger, applicationEncryption), guardianPolicy))
				// The temporary marketplace token backfill seals with the
				// same cipher and platform key the servers build their
				// marketplace tokens over.
				adminService.SetSecretBackfillPlatformKey(&admin.SecretBackfillPlatformKey{
					Platform: applicationEncryption,
					Tokens:   marketplacetokens.New(logger, orgEncryption.Cipher(logger, applicationEncryption), applicationEncryption),
				})
				if orgEncryption.Provisioner != nil {
					adminService.SetTailscaleOAuthMigration(&admin.TailscaleOAuthMigration{
						Transitions: orgEncryption.Transitions,
						Runner:      orgencryption.NewRunner(logger, db, orgEncryption.Cipher(logger, applicationEncryption), meterProvider),
						Store:       ingresscredentials.NewCopyStore(db),
					})
				}
			} else {
				logger.WarnContext(ctx, "Admin issuers unavailable; no application encryption key configured")
			}
			// Transitions change only where keys can be provisioned.
			// Without Temporal, runs are unavailable and the hourly
			// background run finishes the clear after finalize.
			if orgEncryption.Service != nil && orgEncryption.Provisioner != nil {
				var runs admin.OrganizationEncryptionRunStarter
				if temporalEnv != nil {
					runs = &background.TemporalOrganizationEncryptionRunStarter{TemporalEnv: temporalEnv}
				}
				adminService.SetOrganizationEncryption(admin.OrganizationEncryption{
					Transitions: orgEncryption.Transitions,
					UseCases:    orgEncryptionUseCaseStores(db),
					Runs:        runs,
				})
			} else {
				logger.WarnContext(ctx, "Admin organization encryption transitions unavailable; organization encryption is not configured")
			}
			var platformAssets *assets.Service
			assetOptions, err := resolveAdminAssetStorage(c.String("assets-backend"), c.String("assets-uri"))
			if err != nil {
				logger.WarnContext(ctx, "Admin logos unavailable; continuing without asset storage", attr.SlogError(err))
			} else {
				assetStorage, assetShutdown, err := newAssetStorage(ctx, logger, assetOptions)
				if err != nil {
					return fmt.Errorf("initialize admin asset storage: %w", err)
				}
				defer o11y.LogDefer(ctx, logger, "shut down admin asset storage", func() error { return assetShutdown(ctx) })
				platformAssets = assets.NewPlatformService(logger, tracerProvider, guardianPolicy, db, assetStorage)
				adminService.SetAssetService(platformAssets)
				adminService.SetMCPSourceStorage(assetStorage)
			}
			adminService.SetGCPIdentity(gcpIdentity)
			// Consolidation Station: temporary, prod/us only.
			consolidationHosts, consolidationUnavailable := admin.ConsolidationHosts(c.String("environment"), PullPartition(ctx), platformHosts)
			// A new organization's MCP sign-in is served on the server URL, which
			// is all the provisioner's shared authorization server check needs.
			organizationIssuerHosts := consolidationHosts
			if consolidationUnavailable != nil {
				organizationIssuerHosts = authserver.Hosts{ServerURL: mcpServerURL.String(), AuthenticationHostBaseURL: "", PlatformHosts: platformHosts}
			}
			adminService.SetOrganizationIssuerService(usersessions.NewOrganizationIssuerService(logger, tracerProvider, db, audit.NewLogger(), consolidationHosts), organizationIssuerHosts, consolidationUnavailable)
			admin.Attach(mux, adminService)
			if c.Bool("admin-mcp-enabled") {
				key := c.String("admin-mcp-signing-key")
				if err := validateAdminMCPSigningKey(key, c.String("admin-encryption-key"), c.String("encryption-key")); err != nil {
					return err
				}
				writes := adminmcp.WriteConfig{Enabled: c.Bool("admin-mcp-writes-enabled")}
				signer := sessiontokens.NewSigner(key)
				staffCache := cache.NewRedisCacheAdapter(redisClient)
				staffOAuth, err := adminmcp.NewStaffOAuth(adminServerURL, db, staffCache, adminService.Verifier(), adminEncryption, signer, writes, logger)
				if err != nil {
					return fmt.Errorf("initialize staff Admin MCP OAuth: %w", err)
				}
				staffOAuth.Attach(mux)
				staffAuth := adminmcp.NewStaffAuthenticator(signer, db, adminEncryption, adminService.Verifier(), staffOAuth.Issuer(), staffOAuth.Resource())
				writeDeps := adminmcp.WriteDependencies{Features: productFeatures, Registry: registryService, ImageUploads: nil, ProjectRedeployer: projectRedeployer, CustomDomainLifecycle: customDomainLifecycle, PublicationRequests: publicationRequests, AssistantIdentities: assistantIdentities, ApplicationEncryption: applicationEncryption, AICatalog: adminService}
				if platformAssets != nil {
					imageUploads, err := assets.NewPlatformImageUploads(platformAssets, staffCache, adminServerURL, siteURL, logger)
					if err != nil {
						return fmt.Errorf("configure staff Admin MCP image uploads: %w", err)
					}
					writeDeps.ImageUploads = imageUploads
					mux.Handle(http.MethodPut, assets.PlatformImageUploadPath, imageUploads.Handler().ServeHTTP)
				}
				staffRuntime := adminmcp.NewRuntime(staffAuth, staffOAuth.ProtectedResourceURL(), adminService)
				if err := adminmcp.AttachWrites(staffRuntime, staffOAuth, writeDeps, writes); err != nil {
					return fmt.Errorf("configure staff Admin MCP write tools: %w", err)
				}
				mux.Handle(http.MethodPost, adminmcp.Path, staffRuntime.Handler().ServeHTTP)
				mux.Handle(http.MethodGet, adminmcp.Path+"/tools", staffRuntime.ToolDirectoryHandler(staffOAuth.Authorization, logger).ServeHTTP)
			}

			srv := &http.Server{
				Addr:              c.String("address"),
				Handler:           mux,
				ReadHeaderTimeout: 10 * time.Second,
				BaseContext: func(net.Listener) context.Context {
					return ctx
				},
			}

			sigctx, sigcancel := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
			defer sigcancel()

			group := pool.New()

			group.Go(func() {
				<-sigctx.Done()

				logger.InfoContext(ctx, "shutting down server")

				graceCtx, graceCancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
				defer graceCancel()

				if err := srv.Shutdown(graceCtx); err != nil {
					logger.ErrorContext(ctx, "failed to shutdown development server", attr.SlogError(err))
				}
			})

			tlsEnabled := c.String("ssl-key-file") != "" && c.String("ssl-cert-file") != ""

			{
				controlServer := control.Server{
					Address:              c.String("control-address"),
					Logger:               logger.With(attr.SlogComponent("control")),
					EnableDebugEndpoints: c.Bool(controlDebugEndpointsFlag),
				}

				listenAddr := srv.Addr
				if listenAddr == "" {
					listenAddr = c.String("address")
				}
				host, port, _ := net.SplitHostPort(listenAddr)
				if host == "" {
					host = "localhost"
				}
				healthzEndpoint := &o11y.HTTPEndpoint{
					URL: &url.URL{
						Scheme: conv.Ternary(tlsEnabled, "https", "http"),
						Host:   net.JoinHostPort(host, port),
						Path:   "/healthz",
					},
					TLSCertificate: nil,
				}
				if tlsEnabled {
					cert, err := os.ReadFile(c.String("ssl-cert-file"))
					if err != nil {
						return fmt.Errorf("failed to read TLS certificate for health check: %w", err)
					}
					healthzEndpoint.TLSCertificate = cert
				}
				shutdown, err := controlServer.Start(c.Context, o11y.NewHealthCheckHandler(
					[]*o11y.NamedResource[*o11y.HTTPEndpoint]{{Name: "api", Resource: healthzEndpoint}},
					[]*o11y.NamedResource[*pgxpool.Pool]{{Name: "default", Resource: db}},
					[]*o11y.NamedResource[*redis.Client]{{Name: "default", Resource: redisClient}},
					temporalHealth,
				))
				if err != nil {
					return fmt.Errorf("failed to start control server: %w", err)
				}
				shutdownFuncs = append(shutdownFuncs, shutdown)
			}

			if tlsEnabled {
				logger.InfoContext(ctx, "server started with tls", attr.SlogServerAddress(c.String("address")))
				if err := srv.ListenAndServeTLS(c.String("ssl-cert-file"), c.String("ssl-key-file")); err != nil && !errors.Is(err, http.ErrServerClosed) {
					logger.ErrorContext(ctx, "server error", attr.SlogError(err))
				}
			} else {
				logger.InfoContext(ctx, "server started", attr.SlogServerAddress(c.String("address")))
				if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
					logger.ErrorContext(ctx, "server error", attr.SlogError(err))
				}
			}

			cancel()
			group.Wait()

			return nil
		},
		Before: func(ctx *cli.Context) error {
			return loadConfigFromFile(ctx, flags)
		},
		After: func(c *cli.Context) error {
			return runShutdown(PullLogger(c.Context), c.Context, shutdownFuncs)
		},
	}
}

func validateAdminMCPSigningKey(key, adminEncryptionKey, applicationEncryptionKey string) error {
	if len(key) < 32 || key == adminEncryptionKey || key == applicationEncryptionKey {
		return errors.New("staff Admin MCP requires an independent signing key of at least 32 bytes")
	}
	return nil
}

// newAdminIssuerEncryption preserves optional issuer setup without accepting a malformed configured key.
func newAdminIssuerEncryption(key string) (*encryption.Client, error) {
	if key == "" {
		return nil, nil
	}
	client, err := encryption.New(key)
	if err != nil {
		return nil, fmt.Errorf("create remote session encryption client: %w", err)
	}
	return client, nil
}

// newAdminUpstreamSelectorWriteGate builds the upstream_client selector write
// gate from the same feature flag provider the server and worker use. Without
// it, admin writes that name upstream_client always fail closed.
func newAdminUpstreamSelectorWriteGate(ctx context.Context, c *cli.Context, logger *slog.Logger, posthogClient feature.Provider) authz.UpstreamSelectorWriteGate {
	return feature.UpstreamSelectorWrites(newFeatureFlags(ctx, c, logger, posthogClient))
}
