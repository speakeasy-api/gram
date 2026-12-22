package gram

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/url"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/urfave/cli/v2"
	"github.com/urfave/cli/v2/altsrc"
	"go.opentelemetry.io/otel"
	"go.temporal.io/sdk/client"
	"go.temporal.io/sdk/worker"

	"github.com/speakeasy-api/gram/server/internal/admin"
	"github.com/speakeasy-api/gram/server/internal/agents/runtimepolicy"
	"github.com/speakeasy-api/gram/server/internal/assets"
	"github.com/speakeasy-api/gram/server/internal/assistants"
	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/auth/assistanttokens"
	"github.com/speakeasy-api/gram/server/internal/auth/identity"
	"github.com/speakeasy-api/gram/server/internal/auth/principalcredential"
	"github.com/speakeasy-api/gram/server/internal/auth/sessions"
	"github.com/speakeasy-api/gram/server/internal/authclients"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/background"
	"github.com/speakeasy-api/gram/server/internal/background/activities"
	"github.com/speakeasy-api/gram/server/internal/cache"
	"github.com/speakeasy-api/gram/server/internal/catalogpromotion"
	"github.com/speakeasy-api/gram/server/internal/chat"
	"github.com/speakeasy-api/gram/server/internal/chat/analysis"
	"github.com/speakeasy-api/gram/server/internal/control"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/deviceagentversions"
	"github.com/speakeasy-api/gram/server/internal/email"
	"github.com/speakeasy-api/gram/server/internal/encryption"
	"github.com/speakeasy-api/gram/server/internal/environments"
	"github.com/speakeasy-api/gram/server/internal/feature"
	"github.com/speakeasy-api/gram/server/internal/functions"
	"github.com/speakeasy-api/gram/server/internal/identityproviderconnections"
	"github.com/speakeasy-api/gram/server/internal/internalsessionissuers"
	"github.com/speakeasy-api/gram/server/internal/k8s"
	"github.com/speakeasy-api/gram/server/internal/mcp"
	"github.com/speakeasy-api/gram/server/internal/mcp/tunnelrouting"
	"github.com/speakeasy-api/gram/server/internal/mcpauthz"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionattempts"
	mcpmetadata_repo "github.com/speakeasy-api/gram/server/internal/mcpmetadata/repo"
	"github.com/speakeasy-api/gram/server/internal/mcpregistry"
	"github.com/speakeasy-api/gram/server/internal/mcpregistry/catalogreader"
	"github.com/speakeasy-api/gram/server/internal/mcpregistry/catalogue"
	"github.com/speakeasy-api/gram/server/internal/metering"
	"github.com/speakeasy-api/gram/server/internal/o11y"
	"github.com/speakeasy-api/gram/server/internal/organizations/orgprovision"
	orgRepo "github.com/speakeasy-api/gram/server/internal/organizations/repo"
	"github.com/speakeasy-api/gram/server/internal/platformmcp/memoryeval/evalrun"
	"github.com/speakeasy-api/gram/server/internal/plugins"
	"github.com/speakeasy-api/gram/server/internal/productfeatures"
	"github.com/speakeasy-api/gram/server/internal/rag"
	"github.com/speakeasy-api/gram/server/internal/ratelimit"
	"github.com/speakeasy-api/gram/server/internal/remotesessions"
	"github.com/speakeasy-api/gram/server/internal/risk"
	"github.com/speakeasy-api/gram/server/internal/risk/analysisstatus"
	"github.com/speakeasy-api/gram/server/internal/scanners"
	"github.com/speakeasy-api/gram/server/internal/scanners/promptinjection"
	"github.com/speakeasy-api/gram/server/internal/shadowmcp/admission"
	"github.com/speakeasy-api/gram/server/internal/skills/efficacy"
	"github.com/speakeasy-api/gram/server/internal/slackdirectoryconnections"
	"github.com/speakeasy-api/gram/server/internal/spendrules"
	"github.com/speakeasy-api/gram/server/internal/telemetry"
	telemetryrepo "github.com/speakeasy-api/gram/server/internal/telemetry/repo"
	"github.com/speakeasy-api/gram/server/internal/thirdparty/loops"
	"github.com/speakeasy-api/gram/server/internal/thirdparty/openrouter"
	"github.com/speakeasy-api/gram/server/internal/thirdparty/posthog"
	"github.com/speakeasy-api/gram/server/internal/thirdparty/pylon"
	slackapi "github.com/speakeasy-api/gram/server/internal/thirdparty/slack/api"
	slack_client "github.com/speakeasy-api/gram/server/internal/thirdparty/slack/client"
	"github.com/speakeasy-api/gram/server/internal/thirdparty/workos"
	"github.com/speakeasy-api/gram/server/internal/trialemails"
	userRepo "github.com/speakeasy-api/gram/server/internal/users/repo"
	"github.com/speakeasy-api/gram/server/internal/usersessions"
	"github.com/speakeasy-api/gram/server/internal/usersessions/authserver"
	"github.com/speakeasy-api/gram/tunnel/route"
)

func workerRuntimeFlags() []cli.Flag {
	return []cli.Flag{
		&cli.StringFlag{
			Name:     "environment",
			Usage:    "The current server environment", // local, dev, prod
			Required: true,
			EnvVars:  []string{"GRAM_ENVIRONMENT"},
		},
		&cli.StringFlag{
			Name:    "temporal-address",
			Usage:   "The address of the temporal server",
			EnvVars: []string{"TEMPORAL_ADDRESS"},
			Value:   "localhost:7233",
		},
		&cli.StringFlag{
			Name:    "temporal-namespace",
			Usage:   "The temporal namespace to use",
			EnvVars: []string{"TEMPORAL_NAMESPACE"},
			Value:   "default",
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
	}
}

func newWorkerCommand() *cli.Command {
	var shutdownFuncs []func(context.Context) error

	flags := append(workerRuntimeFlags(),
		&cli.StringFlag{Name: "authz-issuer-url", EnvVars: []string{"GRAM_AUTHZ_ISSUER_URL"}, Usage: "Speakeasy platform signing issuer origin"},
		&cli.StringFlag{Name: "authz-private-key", EnvVars: []string{"GRAM_AUTHZ_PRIVATE_KEY"}, Usage: "Speakeasy platform signing key for principal credentials"},
		&cli.StringFlag{Name: "authz-public-keys", EnvVars: []string{"GRAM_AUTHZ_PUBLIC_KEYS"}, Usage: "Speakeasy platform verification keys for principal credentials"},
		&cli.StringFlag{
			Name:    "authentication-host-url",
			Usage:   "Alternate MCP OAuth authentication host used by Kit workload issuer validation.",
			EnvVars: []string{"GRAM_AUTHENTICATION_HOST_URL"},
		},
		&cli.StringFlag{
			Name:     "server-url",
			Usage:    "The public URL of the server",
			EnvVars:  []string{"GRAM_SERVER_URL"},
			Required: true,
		},
		&cli.StringFlag{
			Name:    "temporal-task-queue",
			Usage:   "Task queue of the Temporal server",
			EnvVars: []string{"TEMPORAL_TASK_QUEUE"},
			Value:   "main",
		},
		&cli.StringFlag{
			Name:    "control-address",
			Value:   ":8081",
			Usage:   "HTTP address to listen on",
			EnvVars: []string{"GRAM_WORKER_CONTROL_ADDRESS"},
		},
		controlDebugEndpointsCLIFlag(),
		&cli.StringFlag{
			Name:     "assets-backend",
			Usage:    "The backend to use for managing assets",
			EnvVars:  []string{"GRAM_ASSETS_BACKEND"},
			Required: true,
			Action: func(c *cli.Context, val string) error {
				if val != "fs" && val != "gcs" {
					return fmt.Errorf("invalid assets backend: %s", val)
				}
				return nil
			},
		},
		&cli.StringFlag{
			Name:     "assets-uri",
			Usage:    "The location of the assets backend to connect to",
			EnvVars:  []string{"GRAM_ASSETS_URI"},
			Required: true,
		},
		&cli.StringFlag{
			Name:     "encryption-key",
			Usage:    "Key for App level AES encryption/decyryption",
			Required: true,
			EnvVars:  []string{"GRAM_ENCRYPTION_KEY"},
		},
		&cli.StringFlag{Name: "slack-client-id", EnvVars: []string{"SLACK_CLIENT_ID"}, Usage: "OAuth client ID for the Slack directory app, used to refresh workspace tokens"},
		&cli.StringFlag{Name: "slack-client-secret", EnvVars: []string{"SLACK_CLIENT_SECRET"}, Usage: "OAuth client secret for the Slack directory app, used to refresh workspace tokens"},
		&cli.StringFlag{
			Name:    "openrouter-dev-key",
			Usage:   "Dev API key for OpenRouter (primarily for local development) - https://openrouter.ai/settings/keys",
			EnvVars: []string{"OPENROUTER_DEV_KEY"},
		},
		&cli.StringFlag{
			Name:    "github-evidence-token",
			Usage:   "GitHub API token for MCP evidence repository lookups; unset falls back to the small unauthenticated per-IP budget, after which lookups land in evidence gaps",
			EnvVars: []string{"GRAM_GITHUB_EVIDENCE_TOKEN"},
		},
		&cli.StringSliceFlag{
			Name:     "disallowed-cidr-blocks",
			Usage:    "List of CIDR blocks to block for SSRF protection",
			EnvVars:  []string{"GRAM_DISALLOWED_CIDR_BLOCKS"},
			Required: false,
		},
		internalCatalogFlag(),
		internalCatalogDomainFlag(),
		&cli.StringFlag{
			Name:     "tunnel-forward-token",
			Usage:    "Shared secret presented to the tunnel gateway forward listener to authenticate gram-worker",
			Required: true,
			EnvVars:  []string{"GRAM_TUNNEL_FORWARD_TOKEN"},
		},
		&cli.StringSliceFlag{
			Name:    "tunnel-gateway-cidr-blocks",
			Usage:   "CIDR blocks the tunnel gateway advertise addresses live in (cluster pod range). Allowlisted past the guardian egress policy for tunnel forwards only; unset means tunnels to private addresses fail closed",
			EnvVars: []string{"GRAM_TUNNEL_GATEWAY_CIDR_BLOCKS"},
		},
		&cli.StringFlag{
			Name:     "polar-api-key",
			Usage:    "The polar API key",
			EnvVars:  []string{"POLAR_API_KEY"},
			Required: false,
		},
		altsrc.NewStringFlag(&cli.StringFlag{
			Name:     "polar-product-id-free",
			Aliases:  []string{"polar.product_id_basic"},
			Usage:    "The product ID of the free tier in Polar",
			EnvVars:  []string{"POLAR_PRODUCT_ID_FREE"},
			Required: false,
		}),
		altsrc.NewStringFlag(&cli.StringFlag{
			Name:     "polar-product-id-pro",
			Aliases:  []string{"polar.product_id_pro"},
			Usage:    "The product ID of the pro tier in Polar",
			EnvVars:  []string{"POLAR_PRODUCT_ID_PRO"},
			Required: false,
		}),
		altsrc.NewStringFlag(&cli.StringFlag{
			Name:     "polar-meter-id-tool-calls",
			Aliases:  []string{"polar.meter_id_tool_calls"},
			Usage:    "The ID of the tool calls meter in Polar",
			EnvVars:  []string{"POLAR_METER_ID_TOOL_CALLS"},
			Required: false,
		}),
		altsrc.NewStringFlag(&cli.StringFlag{
			Name:     "polar-meter-id-servers",
			Aliases:  []string{"polar.meter_id_servers"},
			Usage:    "The ID of the servers meter in Polar",
			EnvVars:  []string{"POLAR_METER_ID_SERVERS"},
			Required: false,
		}),
		altsrc.NewStringFlag(&cli.StringFlag{
			Name:     "polar-meter-id-credits",
			Aliases:  []string{"polar.meter_id_credits"},
			Usage:    "The ID of the credits meter in Polar",
			EnvVars:  []string{"POLAR_METER_ID_CREDITS"},
			Required: false,
		}),
		altsrc.NewStringFlag(&cli.StringFlag{
			Name:     "polar-product-id-assistants",
			Aliases:  []string{"polar.product_id_assistants"},
			Usage:    "The product ID granting the assistants benefit in Polar (auto-attached on assistants-disposition signup)",
			EnvVars:  []string{"POLAR_PRODUCT_ID_ASSISTANTS"},
			Required: false,
		}),
		&cli.StringSliceFlag{
			Name:     "polar-product-ids-topup",
			Usage:    "Product IDs of one-time credit top-up packs in Polar",
			EnvVars:  []string{"POLAR_PRODUCT_IDS_TOPUP"},
			Required: false,
		},
		&cli.StringFlag{
			Name:     "site-url",
			Required: true,
			Usage:    "The URL of the dashboard site, used to link from notification emails",
			EnvVars:  []string{"GRAM_SITE_URL"},
		},
		&cli.StringFlag{
			Name:     "pylon-verification-secret",
			Usage:    "The identity verification secret for pylon",
			EnvVars:  []string{"PYLON_VERIFICATION_SECRET"},
			Required: false,
		},
		&cli.StringFlag{
			Name:     "idp-base-url",
			Usage:    "OIDC identity provider base URL (e.g. http://localhost:35291/oauth2-1)",
			EnvVars:  []string{"GRAM_IDP_BASE_URL"},
			Required: true,
		},
		&cli.StringFlag{
			Name:     "idp-client-id",
			Usage:    "OIDC client ID for the identity provider",
			EnvVars:  []string{"GRAM_IDP_CLIENT_ID"},
			Required: true,
		},
		&cli.StringFlag{
			Name:    "idp-client-secret",
			Usage:   "Client secret for identity-provider API calls",
			EnvVars: []string{"GRAM_IDP_CLIENT_SECRET"},
		},
		&cli.StringFlag{
			Name:    "devidp-backend",
			Usage:   "Local dev-idp backend",
			EnvVars: []string{"GRAM_DEVIDP_BACKEND"},
			Hidden:  true,
		},
		&cli.StringFlag{
			Name:     usersessions.JWTSigningKeyFlag,
			Usage:    "Key for JWT signing",
			Required: true,
			EnvVars:  []string{"GRAM_JWT_SIGNING_KEY"},
		},
		&cli.PathFlag{
			Name:     "config-file",
			Usage:    "Path to a config file to load. Supported formats are JSON, TOML and YAML.",
			EnvVars:  []string{"GRAM_CONFIG_FILE"},
			Required: false,
		},
		&cli.StringFlag{
			Name:     "workos-endpoint",
			Usage:    "Base URL for WorkOS API calls. Leave unset for production (defaults to https://api.workos.com); set to the dev-idp's /workos surface for local development.",
			EnvVars:  []string{"WORKOS_API_URL"},
			Required: false,
		},
		&cli.StringFlag{
			Name:     "loops-api-key",
			Usage:    "Loops API key for transactional emails (billing usage alerts). Empty or 'unset' disables email sending.",
			EnvVars:  []string{"LOOPS_API_KEY"},
			Required: false,
		},
		&cli.StringFlag{Name: "email-provider", Usage: "Transactional email provider: loops or resend", EnvVars: []string{"GRAM_EMAIL_PROVIDER"}, Value: "loops"},
		&cli.StringFlag{Name: "resend-api-key", Usage: "Resend API key for transactional email delivery", EnvVars: []string{"RESEND_API_KEY"}},
		&cli.StringFlag{Name: "email-from", Usage: "Explicit transactional sender address (required for Resend)", EnvVars: []string{"GRAM_EMAIL_FROM"}},
		&cli.StringFlag{Name: "email-reply-to", Usage: "Transactional reply-to address (required for Resend)", EnvVars: []string{"GRAM_EMAIL_REPLY_TO"}},
		&cli.StringFlag{
			Name:     "email-template-ids",
			Usage:    "JSON mapping of application email template keys to environment-specific Loops IDs",
			EnvVars:  []string{"GRAM_EMAIL_TEMPLATE_IDS"},
			Required: false,
		},
	)

	flags = append(flags, staffFlags()...)
	flags = append(flags, openRouterFederationFlags()...)
	flags = append(flags, catalogPromotionFlags()...)
	flags = append(flags, stripeFlags()...)
	flags = append(flags, customDomainFlags()...)
	flags = append(flags, redisFlags()...)
	flags = append(flags, clickHouseFlags()...)
	flags = append(flags, clickHouseReadFlags()...)
	flags = append(flags, functionsFlags()...)
	flags = append(flags, assistantRuntimeFlags()...)
	flags = append(flags, identityProviderConnectionFlags()...)
	flags = append(flags, orgEncryptionFlags()...)
	flags = append(flags, transcriptShadowSeedFlag())
	flags = append(flags, pluginsFlags()...)
	flags = append(flags, pluginPublicationEmitFlag())
	flags = append(flags, posthogFlags()...)
	flags = append(flags, riskReconcileFlags()...)
	flags = append(flags, riskLLMFlags()...)
	flags = append(flags, gcpFlags()...)
	flags = append(flags, platformHostsCLIFlag())
	flags = append(flags, callbackOriginFlags()...)
	flags = append(flags, orgDefaultHostFlags()...)

	return &cli.Command{
		Name:  "worker",
		Usage: "Start the temporal worker",
		Flags: flags,
		Action: func(c *cli.Context) error {
			siteURL, err := parseSiteURL(c.String("site-url"))
			if err != nil {
				return fmt.Errorf("worker site-url: %w", err)
			}
			customDomainARecords, err := customDomainARecordsFromCLI(c)
			if err != nil {
				return err
			}
			customDomainTargetSuffix, err := customDomainTargetSuffixFromCLI(c)
			if err != nil {
				return err
			}
			staffOrg, err := staffOrganizationFromCLI(c)
			if err != nil {
				return err
			}

			serviceName := "gram-worker"
			serviceEnv := c.String("environment")
			appinfo := o11y.PullAppInfo(c.Context)
			appinfo.Command = "worker"
			logger := PullLogger(c.Context).With(
				attr.SlogComponent("worker"),
				attr.SlogServiceName(serviceName),
				attr.SlogServiceVersion(shortGitSHA()),
				attr.SlogServiceEnv(serviceEnv),
			)
			slog.SetDefault(logger)

			if serviceEnv == "local" {
				scanners.EnableRuleIDFormatEnforcement()
			}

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
				return fmt.Errorf("failed to setup opentelemetry sdk: %w", err)
			}
			shutdownFuncs = append(shutdownFuncs, shutdown)

			tracerProvider := otel.GetTracerProvider()
			meterProvider := otel.GetMeterProvider()

			temporalEnv, shutdown, err := newTemporalClient(logger, meterProvider, temporalClientOptions{
				address:      c.String("temporal-address"),
				namespace:    c.String("temporal-namespace"),
				taskQueue:    c.String("temporal-task-queue"),
				certPEMBlock: []byte(c.String("temporal-client-cert")),
				keyPEMBlock:  []byte(c.String("temporal-client-key")),
			})
			if err != nil {
				return err
			}
			if temporalEnv == nil {
				return errors.New("insufficient options to create temporal client")
			}
			shutdownFuncs = append(shutdownFuncs, shutdown)

			db, err := newDBClient(ctx, logger, meterProvider, c.String("database-url"), dbClientOptions{
				enableUnsafeLogging: c.Bool("unsafe-db-log"),
			})
			if err != nil {
				return err
			}
			defer db.Close()
			if err := verifyStaffOrganization(ctx, logger, db, staffOrg); err != nil {
				return err
			}

			redisClient, err := newRedisClient(ctx, redisClientOptions{
				redisAddr:     c.String("redis-cache-addr"),
				redisPassword: c.String("redis-cache-password"),
				redisCA:       redisCacheCA(c),
				enableTracing: c.Bool("redis-enable-tracing"),
			})
			if err != nil {
				return fmt.Errorf("failed to connect to redis: %w", err)
			}

			guardianPolicy, err := newGuardianPolicy(c, logger, tracerProvider, meterProvider, redisClient)
			if err != nil {
				return err
			}

			encryptionClient, err := encryption.New(c.String("encryption-key"))
			if err != nil {
				return fmt.Errorf("failed to create encryption client: %w", err)
			}
			logger.InfoContext(ctx, "encryption key loaded", attr.SlogEncryptionKeyFingerprint(encryptionClient.Fingerprint()))

			auditLogger := newAuditLogger()

			gcpIdentity := newGCPIdentity(ctx, logger, c)
			// Unconfigured or disabled, Service and Provisioner are nil
			// without an error. A configuration error stops the worker: a silently
			// disabled sweep would leave organizations whose key was revoked
			// unsuspended.
			orgEncryption, err := newOrgEncryption(ctx, logger, c, db, gcpIdentity, auditLogger, meterProvider)
			if err != nil {
				return err
			}
			aiProviderKeys := orgEncryption.AIProviderKeys(logger, encryptionClient)

			pluginsGitHub, _, localPublisher, err := newPluginGitHubConfig(c, guardianPolicy.Client(), tracerProvider)
			if err != nil {
				return err
			}
			if localPublisher != nil {
				logger.InfoContext(ctx, "GitHub publishing for plugins: using local fixture publisher")
			}
			posthogClient := posthog.New(ctx, logger, c.String("posthog-api-key"), c.String("posthog-endpoint"), c.String("posthog-personal-api-key"))
			featureFlags := newFeatureFlags(ctx, c, logger, posthogClient)
			authz.SetUpstreamSelectorWriteGate(feature.UpstreamSelectorWrites(featureFlags))

			productFeatures := productfeatures.NewClient(logger, tracerProvider, db, redisClient)
			var pluginPublisher *plugins.Service
			if pluginsGitHub != nil {
				logger.InfoContext(ctx, "GitHub publishing for plugins: enabled")
				pluginPublisher = plugins.NewPublisher(logger, db, auditLogger, pluginsGitHub, c.String("environment"), c.String("server-url"), featureFlags, staffOrg, orgEncryption.MarketplaceTokens(logger, encryptionClient)).
					WithDistributionAdmission(admission.NewGuard())
			} else {
				logger.InfoContext(ctx, "GitHub publishing for plugins: disabled")
			}

			mcpMetadataRepo := mcpmetadata_repo.New(db)
			env := environments.NewEnvironmentEntries(logger, db, encryptionClient, mcpMetadataRepo)

			k8sClient, err := k8s.InitializeK8sClient(ctx, logger, c.String("environment"), c.String("custom-domain-k8s-namespace"), c.String("custom-domain-backend-service"), c.String("custom-domain-server-backend-service"))
			if err != nil {
				return fmt.Errorf("failed to create k8s client: %w", err)
			}

			assetStorage, shutdown, err := newAssetStorage(ctx, logger, assetStorageOptions{
				assetsBackend: c.String("assets-backend"),
				assetsURI:     c.String("assets-uri"),
			})
			if err != nil {
				return fmt.Errorf("failed to create asset storage: %w", err)
			}
			shutdownFuncs = append(shutdownFuncs, shutdown)

			emailService, err := newEmailService(ctx, c, logger, guardianPolicy, redisClient, email.WithEligibility(email.NewDatabaseEligibility(db)))
			if err != nil {
				return err
			}

			_, psbroker, pubsubShutdown, err := newPubSubClient(ctx, c, logger)
			if err != nil {
				shutdownFuncs = append(shutdownFuncs, pubsubShutdown)
				return fmt.Errorf("failed to create pubsub client: %w", err)
			}

			publishers, shutdown, err := newPublishers(ctx, psbroker)
			// Make sure topics are stopped and flushed before the pubsub client
			// is stopped.
			shutdownFuncs = append(shutdownFuncs, shutdown, pubsubShutdown)
			if err != nil {
				return fmt.Errorf("failed to create publishers: %w", err)
			}

			{
				controlServer := control.Server{
					Address:              c.String("control-address"),
					Logger:               logger.With(attr.SlogComponent("control")),
					EnableDebugEndpoints: c.Bool(controlDebugEndpointsFlag),
				}

				shutdown, err := controlServer.Start(c.Context, o11y.NewHealthCheckHandler(
					[]*o11y.NamedResource[*o11y.HTTPEndpoint]{},
					[]*o11y.NamedResource[*pgxpool.Pool]{{Name: "default", Resource: db}},
					nil,
					[]*o11y.NamedResource[client.Client]{{Name: "default", Resource: temporalEnv.Client()}},
				))
				if err != nil {
					return fmt.Errorf("failed to start control server: %w", err)
				}

				shutdownFuncs = append(shutdownFuncs, shutdown)
			}

			stripeClient, err := newStripeClient(ctx, logger, guardianPolicy, c)
			if err != nil {
				return fmt.Errorf("failed to create Stripe client: %w", err)
			}

			billingRepo, billingTracker, err := newBillingProvider(ctx, logger, tracerProvider, guardianPolicy, redisClient, posthogClient, stripeClient, db, c)
			if err != nil {
				return fmt.Errorf("failed to create billing provider: %w", err)
			}

			orEndpoints := openrouter.EndpointsFor(PullPartition(ctx))
			var openRouter interface {
				openrouter.Provisioner
				openrouter.SpendClient
			}
			if c.String("environment") == "local" {
				openRouter = openrouter.NewDevelopment(c.String("openrouter-dev-key"))
			} else {
				openRouterFederation, err := newOpenRouterFederation(c, logger, guardianPolicy, orEndpoints)
				if err != nil {
					return err
				}

				openRouter = openrouter.New(logger, tracerProvider, guardianPolicy, db, c.String("environment"), PullPartition(ctx), productFeatures, billingTracker, staffOrg, openRouterFederation)
			}

			tigrisStore, shutdown, err := newTigrisStore(ctx, c, logger)
			if err != nil {
				return fmt.Errorf("failed to create tigris asset store: %w", err)
			}
			shutdownFuncs = append(shutdownFuncs, shutdown)

			runnerKeys := orgEncryption.RunnerKeys(logger, encryptionClient)
			functionsOrchestrator, shutdown, err := newFunctionOrchestrator(c, logger, tracerProvider, guardianPolicy, db, assetStorage, tigrisStore, runnerKeys)
			if err != nil {
				return fmt.Errorf("failed to create functions orchestrator: %w", err)
			}
			shutdownFuncs = append(shutdownFuncs, shutdown)

			runnerVersion := functions.RunnerVersion(conv.Default(strings.TrimPrefix(c.String("functions-runner-version"), "sha-"), GitSHA))

			slackClient := slack_client.NewSlackClient(guardianPolicy)

			logsEnabled := newFeatureChecker(logger, productFeatures, productfeatures.FeatureLogs)
			toolIOLogsEnabled := newFeatureChecker(logger, productFeatures, productfeatures.FeatureToolIOLogs)
			challengeLoggingEnabled := authz.ChallengeLoggingEnabled(newFeatureChecker(logger, productFeatures, productfeatures.FeatureAuthzChallengeLogging))

			// Create ClickHouse client and telemetry service for resolution events
			chDB, chShutdown, err := newClickhouseClient(ctx, logger, c)
			if err != nil {
				return fmt.Errorf("failed to connect to clickhouse database: %w", err)
			}
			shutdownFuncs = append(shutdownFuncs, chShutdown)
			connectionRecorder := mcpconnectionattempts.NewRecorder(logger, meterProvider, chDB, logsEnabled, newConnectionLogExport(publishers.OTELLogs))

			meterReadConn, meterReadShutdown, err := newClickhouseReadClient(ctx, logger, c)
			if err != nil {
				return fmt.Errorf("failed to connect to clickhouse read replica: %w", err)
			}
			shutdownFuncs = append(shutdownFuncs, meterReadShutdown)

			riskFingerprinter, err := parseOptionalPepperKeyRing(ctx, logger, c.String("risk-fingerprint-pepper-keyring"))
			if err != nil {
				return err
			}

			// we don't require a real workOS client for workers as they bypass RBAC
			authzEngine := authz.NewEngine(
				logger,
				db,
				challengeLoggingEnabled,
				workos.NewStubClient(),
				authz.EngineOpts{
					AdmitPrincipalCredential:         runtimepolicy.AdmitPrincipalCredential,
					AdmitPrincipalCredentialWithDBTX: runtimepolicy.AdmitPrincipalCredentialWithDBTX,
					AdmitWorkloadSession:             runtimepolicy.AdmitWorkloadSession,
					AdmitWorkloadSessionInTx:         runtimepolicy.AdmitWorkloadSessionInTx,
					DevMode:                          c.String("environment") == "local",
					LoadUserPolicy:                   nil,
				})

			workosClient, workosAvailable, err := newWorkOSClient(guardianPolicy, c)
			if err != nil {
				return fmt.Errorf("failed to create WorkOS client: %w", err)
			}
			var backgroundWorkOSClient activities.WorkOSClient = workosClient
			if !workosAvailable {
				backgroundWorkOSClient = workos.NewStubClient()
			}

			telemetryLogPublisher := telemetry.NewLogPublisher(logger, tracerProvider, meterProvider, publishers.TelemetryLogs)

			telemetryLogger, shutdown := newTelemetryLogger(ctx, logger, tracerProvider, meterProvider, db, cache.NewRedisCacheAdapter(redisClient), chDB, logsEnabled, toolIOLogsEnabled, telemetryLogPublisher)
			shutdownFuncs = append(shutdownFuncs, shutdown)

			chatWriter, chatWriterShutdown := chat.NewChatMessageWriter(logger, db, assetStorage)
			transcripts, stopTranscripts, err := configureTranscripts(ctx, c, db, chatWriter, orgEncryption, logger, tracerProvider, meterProvider)
			if err != nil {
				return err
			}
			// The pool closes when this Action returns, before After runs the
			// shutdown funcs, so stop the key refresh here. Deferred after the
			// pool close, it runs before it, once the worker has drained.
			defer func() {
				stopCtx, cancelStop := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
				defer cancelStop()
				if serr := stopTranscripts(stopCtx); serr != nil {
					logger.ErrorContext(ctx, "stop chat transcript key refresh", attr.SlogError(serr))
				}
			}()
			shutdownFuncs = append(shutdownFuncs, chatWriterShutdown)

			captureStrategy := chat.NewChatMessageCaptureStrategy(logger, meterProvider, db, chatWriter)

			riskSignaler := background.NewThrottledSignaler(
				&background.TemporalRiskAnalysisSignaler{TemporalEnv: temporalEnv, Logger: logger},
				analysisstatus.SignalCooldown,
				logger,
			)
			// riskSignaler.Shutdown is flushed synchronously after temporalWorker.Run
			// returns (below), not via shutdownFuncs, to avoid racing the concurrent
			// temporalClient.Close() over the same gRPC connection.
			chatWriter.AddObserver(risk.NewObserver(logger, tracerProvider, db, riskSignaler, auditLogger, metering.NewRiskRecorder(publishers.MeterReadings)))

			// Throttled for the same reason riskSignaler is: the writer emits one
			// wake per durable message write and a wake carries no payload, so a
			// burst of them coalesces into the single pass they all ask for. Its
			// flush shares the deferred drain below.
			efficacySignaler := background.NewThrottledSignaler(
				&background.TemporalSkillEfficacySignaler{TemporalEnv: temporalEnv, Logger: logger},
				background.SkillEfficacySignalCooldown,
				logger.With(attr.SlogComponent("skill-efficacy")),
			)
			chatWriter.AddObserver(efficacy.NewObserver(logger, efficacySignaler))

			// Chat analysis rides the same durable-write event as efficacy, with
			// its own coordinator and the same throttle/flush rationale.
			chatAnalysisSignaler := background.NewThrottledSignaler(
				&background.TemporalChatAnalysisSignaler{TemporalEnv: temporalEnv, Logger: logger},
				background.ChatAnalysisSignalCooldown,
				logger.With(attr.SlogComponent("chat-analysis")),
			)
			chatWriter.AddObserver(analysis.NewObserver(logger, chatAnalysisSignaler))

			// Spend-relevant telemetry written by worker-side pollers
			// (Cursor usage polling, Codex cost import) triggers a throttled
			// per-org spend rule evaluation, mirroring the server-side
			// trigger on the hooks ingest path. Its flush shares the
			// deferred drain below.
			spendUsageTrigger := spendrules.NewUsageTrigger(
				logger,
				cache.NewRedisCacheAdapter(redisClient),
				&background.TemporalSpendRuleEvaluator{TemporalEnv: temporalEnv},
				spendrules.UsageSignalCooldown,
			)
			telemetryLogger.AddObserver(spendUsageTrigger)

			completionsClient := openrouter.NewUnifiedClient(
				logger,
				guardianPolicy,
				orEndpoints,
				openRouter,
				captureStrategy,
				chat.NewDefaultUsageTrackingStrategy(db, logger, billingTracker),
				&background.TemporalChatTitleGenerator{TemporalEnv: temporalEnv},
				telemetryLogger,
			)

			ragService := rag.NewToolsetVectorStore(logger, tracerProvider, db, completionsClient)

			if err := catalogreader.EnsureNativeCatalogSource(ctx, db); err != nil {
				return fmt.Errorf("ensure native catalog source: %w", err)
			}
			catalogValidator, err := mcpregistry.LoadValidator()
			if err != nil {
				return fmt.Errorf("catalog validator: %w", err)
			}
			catalogueSecrets, err := catalogue.CodeSecretSlots()
			if err != nil {
				return fmt.Errorf("load mcp catalogue secret slots: %w", err)
			}
			mcpCatalog := catalogreader.New(db, catalogreader.NewNativeReader(mcpregistry.New(db, catalogValidator).WithSecretSlots(catalogueSecrets)))

			serverURL, err := url.Parse(c.String("server-url"))
			if err != nil {
				return fmt.Errorf("failed to parse server url: %w", err)
			}

			pylonClient, err := pylon.NewPylon(logger, c.String("pylon-verification-secret"))
			if err != nil {
				return fmt.Errorf("failed to create pylon client: %w", err)
			}

			idpClientSecret := c.String("idp-client-secret")

			umClient := newIDPUserManagementClient(guardianPolicy, idpClientSecret, c)
			if umClient == nil {
				return fmt.Errorf("failed to create IDP user management client: idp-client-secret is required")
			}

			idpClient := identity.NewWorkOSAdapter(umClient)

			identityResolver := identity.NewResolver(
				logger,
				tracerProvider,
				cache.NewRedisCacheAdapter(redisClient),
				c.String("idp-base-url"),
				c.String("idp-client-id"),
				idpClient,
				nil, // no WorkOS client in worker
				orgRepo.New(db),
				userRepo.New(db),
				pylonClient,
				posthogClient,
				nil,
				cache.SuffixNone,
			)
			identityResolver.SetNewOrganizationProvisioning(identity.NewOrganizationProvisioning{
				SeedFeatures: productfeatures.SeedNewOrganizationDefaultsTx,
				SeedAuthClientDefaults: func(ctx context.Context, tx pgx.Tx, organizationID string) error {
					return authz.SeedPersonalAuthClientDefaultTx(ctx, tx, organizationID)
				},
				ProvisionIssuer: usersessions.NewOrganizationIssuerProvisioner(auditLogger, authserver.Hosts{ServerURL: serverURL.String(), AuthenticationHostBaseURL: "", PlatformHosts: nil}),
			})

			sessionManager := sessions.NewManager(logger, tracerProvider, db, redisClient, cache.SuffixNone, idpClient, billingRepo, identityResolver)
			sessionManager.SetFlags(featureFlags)

			// The worker never serves webhook ingress (ProcessWebhook lives in
			// the HTTP server), so the dashboard site URL used for Slack link
			// unfurls is not needed here.
			assistantIdentities := newAssistantIdentities(c, auditLogger)
			triggerApp := newTriggersApp(logger, db, encryptionClient, temporalEnv, telemetryLogger, auditLogger, serverURL, nil, nil, slackClient, cache.NewRedisCacheAdapter(redisClient), assistantIdentities, ratelimit.NewRedisStore(redisClient), meterProvider)
			speakeasySlackDirectory := newSpeakeasySlackDirectory(c, db, orgEncryption.SlackDirectoryCredentials(logger, encryptionClient), guardianPolicy, auditLogger)
			triggerApp.SetSpeakeasySlackTokens(speakeasySlackDirectory)
			slackAppCredentials := authclients.NewSlackAppCredentialStore(db, authzEngine, encryptionClient)
			triggerApp.SetSlackAppAuthClientLoader(slackAppCredentials)

			platformSigner, err := mcpauthz.New(c.String("authz-private-key"), c.String("authz-public-keys"), c.String("authz-issuer-url"), c.String("environment") == "local")
			if err != nil {
				return fmt.Errorf("configure principal credential signer: %w", err)
			}
			principalCredentials := principalcredential.New(platformSigner, db)
			redisCache := cache.NewRedisCacheAdapter(redisClient)
			assistantTokenManager := assistanttokens.New(c.String(usersessions.JWTSigningKeyFlag), db, authzEngine, principalCredentials, redisCache)

			chatClient := chat.NewAgenticChatClient(completionsClient)

			// guardian.WithAllowedCIDRBlocks silently drops invalid CIDRs, so a
			// typo here would strand tunnels fail-closed with no signal. Reject
			// misconfiguration at startup instead.
			tunnelGatewayCIDRs := c.StringSlice("tunnel-gateway-cidr-blocks")
			for _, cidr := range tunnelGatewayCIDRs {
				if _, _, err := net.ParseCIDR(cidr); err != nil {
					return fmt.Errorf("invalid tunnel gateway CIDR block %q: %w", cidr, err)
				}
			}

			// Back-channel OAuth calls (token refresh, revocation) for
			// tunnel-bound outbound session clients ride this transport instead
			// of dialing from cloud egress. The refresh sweep runs here, so
			// the worker needs the same tunnel reach as the HTTP server.
			tunnelHTTPClient := tunnelrouting.NewHTTPClient(
				route.NewRedis(redisClient),
				c.String("tunnel-forward-token"),
				guardianPolicy,
				tunnelGatewayCIDRs,
			)

			assistantRuntime, err := newAssistantRuntime(ctx, logger, tracerProvider, c, guardianPolicy, db, serverURL)
			if err != nil {
				return err
			}
			contextWindowResolver := openrouter.NewContextWindowResolver(logger, guardianPolicy, cache.NewRedisCacheAdapter(redisClient), orEndpoints)
			assistantsCore := assistants.NewServiceCore(logger, tracerProvider, meterProvider, db, guardianPolicy, encryptionClient, assistantRuntime, slackClient, assistantTokenManager, serverURL, telemetryLogger, contextWindowResolver, auditLogger, assistantIdentities, authzEngine)
			assistantsCore.SetWakeCanceller(triggerApp)
			assistantsCore.SetDashboardIngestor(triggerApp)
			assistantsCore.SetChatMessageWriter(chatWriter)
			assistantsCore.SetTurnStream(chat.NewTurnStream(redisClient))
			assistantsCore.SetAssetStorage(assetStorage)
			assistantsCore.SetAssetSigningKey(c.String(usersessions.JWTSigningKeyFlag))
			assistantsCore.SetSlackImageInlining(env, slackapi.NewClient("", guardianPolicy.PooledClient()))
			assistantsCore.SetSpeakeasySlackTokens(speakeasySlackDirectory)
			assistantsCore.SetSlackAppCredentials(slackAppCredentials)
			assistantsCore.SetFeatureProvider(featureFlags)
			mcpAuthenticationHost, err := mcp.NewAuthenticationHost(c.String("authentication-host-url"), serverURL, c.String("environment"))
			if err != nil {
				return fmt.Errorf("invalid authentication host: %w", err)
			}
			platformHosts, err := parsePlatformHosts(c, mcpAuthenticationHost)
			if err != nil {
				return err
			}
			orgHosts, err := orgHostResolverFromCLI(c, serverURL, siteURL, c.String("environment"), platformHosts)
			if err != nil {
				return err
			}
			if err := installKitLocalRuntimeFromCLI(logger, c, assistantsCore, db, auditLogger, redisClient, serverURL, orgHosts); err != nil {
				return err
			}
			assistantsCore.SetProjectGatewayEvaluator(mcp.NewProjectGatewayEvaluator(mcp.ProjectGatewayEvaluatorConfig{
				Logger:                    logger,
				MeterProvider:             meterProvider,
				DB:                        db,
				Environment:               env,
				Encryption:                encryptionClient,
				Cache:                     redisCache,
				Authz:                     authzEngine,
				Features:                  featureFlags,
				PrincipalCredentials:      principalCredentials,
				AssistantTokens:           assistantTokenManager,
				ServerURL:                 serverURL,
				AuthenticationHostBaseURL: mcpAuthenticationHost.BaseURL(),
				PlatformHosts:             platformHosts,
				PlatformExtras:            nil,
			}))
			// Turns this worker runs relay the connection links the MCP service
			// issues on the dashboard origin, as the server's turns do.
			assistantsCore.SetSiteURL(siteURL)
			assistantsSvc := assistants.NewService(logger, tracerProvider, meterProvider, db, sessionManager, authzEngine, assistantsCore, &background.AssistantWorkflowSignaler{TemporalEnv: temporalEnv}, ratelimit.NewRedisStore(redisClient))
			triggerApp.RegisterDispatcher(assistantsSvc)

			/**
			 * END -- Agent client
			 */

			piScanner := promptinjection.NewScanner(logger, newPICascade(ctx, logger, tracerProvider, meterProvider, completionsClient, guardianPolicy, openRouter, orEndpoints, db, transcripts).Classify)

			identityResolver.SetNewOrganizationDefaultHost(orgHosts.NewOrganizationDefaultHost())
			identityResolver.SetOrganizationCreationRecorder(orgprovision.NewCreationRecorder(meterProvider))
			pluginPublisher.WithOrganizationHosts(orgHosts)
			loopsWorkflowClient := loops.NewWorkflowClient(ctx, logger, guardianPolicy, c.String("loops-api-key"))
			trialEmailsService := trialemails.NewService(db, loopsWorkflowClient, logger, orgHosts)

			remoteSessionsCache := cache.NewRedisCacheAdapter(redisClient)
			issuerMetadataRefresher := remotesessions.NewIssuerMetadataRefresher(logger, meterProvider, db, guardianPolicy, tunnelHTTPClient, auditLogger, orgEncryption.ClientSecrets(logger, encryptionClient))
			kmsSigningClients, err := newKMSSigningClients(ctx, logger, c)
			if err != nil {
				return fmt.Errorf("build kms signing client factory: %w", err)
			}
			guideDelivery, err := catalogPromotionDelivery(c, guardianPolicy, tracerProvider)
			if err != nil {
				return fmt.Errorf("configure catalogue guide delivery: %w", err)
			}
			clientAssertionSigner := remotesessions.NewKMSClientAssertionSigner(logger, db, gcpIdentity, kmsSigningClients)
			clientAssertionSigner.PinManagedSigner(c.String(identityProviderSigningServiceAccount))
			assistantsCore.SetTranscripts(transcripts)
			orgEncryptionMigrator, err := orgEncryption.Migrator(logger, db, encryptionClient, meterProvider)
			if err != nil {
				return err
			}
			// Issuer URLs are pinned to the outbound origin, as on the server.
			// The worker only sweeps issuer keys, so a bad issuer setting turns
			// the sweep off with an error log instead of stopping every
			// workflow; issuers fail closed meanwhile.
			outboundOrigin, err := outboundCallbackOriginFromCLI(c, serverURL, c.String("environment"), platformHosts)
			var issuerProvisioner *identityproviderconnections.Provisioner
			if err != nil {
				logger.ErrorContext(ctx, "invalid outbound callback origin; internal session issuer key sweep is off", attr.SlogError(err))
			} else if issuerProvisioner, err = newIdentityProviderConnectionsProvisioner(ctx, logger, c, db, gcpIdentity, kmsSigningClients, auditLogger, orgEncryption.ClientSecrets(logger, encryptionClient), outboundOrigin); err != nil {
				// Nil where KMS provisioning is unconfigured, too.
				logger.ErrorContext(ctx, "identity provider provisioner unavailable; internal session issuer key sweep is off", attr.SlogError(err))
				issuerProvisioner = nil
			}
			// No signer authority without a valid outbound origin.
			if issuerProvisioner != nil {
				issuerGate := newInternalSessionIssuerGate(c, db, featureFlags, true)
				issuerSigner := internalsessionissuers.NewSigner(logger, tracerProvider, meterProvider, db, issuerGate, gcpIdentity, kmsSigningClients, internalIssuerSignerConfig(c, outboundOrigin))
				issuerGate.SetSigningAuthority(issuerSigner.CheckAuthority)
				enableIssuerKeyAutoActivation(issuerProvisioner, issuerSigner)
			}

			var slackDirectoryRefresher slackdirectoryconnections.TokenRefresher
			if id, secret := c.String("slack-client-id"), c.String("slack-client-secret"); id != "" && id != "unset" && secret != "" && secret != "unset" {
				slackDirectoryRefresher = slackdirectoryconnections.NewOAuthProvider(slackapi.NewClient("", guardianPolicy.PooledClient()), id, secret, "")
			}

			temporalWorker := background.NewTemporalWorker(temporalEnv, logger, tracerProvider, meterProvider, &background.WorkerOptions{
				FleetHealthCache:               admin.NewHookClientsCache(logger, cache.NewRedisCacheAdapter(redisClient), telemetry.NewHookClients(chDB), deviceagentversions.NewStore(redisClient)),
				Transcripts:                    transcripts,
				ChannelsMessageBodies:          newChannelsMessageBodies(orgEncryption),
				HookFleetMetrics:               newHookFleetMetrics(ctx, logger, meterProvider, db, meterReadConn),
				CatalogPromotions:              catalogpromotion.New(logger, db, mcpregistry.New(db, catalogValidator).WithAssetBaseURL(siteURL), productFeatures, telemetry.NewMCPServerHealth(db, chDB), guideDelivery, guardianPolicy).WithIntake(catalogPromotionIntake(c, guardianPolicy)),
				MemoryEvals:                    evalrun.NewRunner(logger, db, chatClient),
				CatalogPromotionDeliveryPaused: c.Bool("catalog-promotion-delivery-paused"),
				GuardianPolicy:                 guardianPolicy,
				TunnelHTTPClient:               tunnelHTTPClient,
				DB:                             db,
				EncryptionClient:               encryptionClient,
				ClientSecrets:                  orgEncryption.ClientSecrets(logger, encryptionClient),
				UpstreamTokens:                 orgEncryption.UpstreamTokens(logger, encryptionClient),
				AIProviderKeys:                 aiProviderKeys,
				RunnerKeys:                     runnerKeys,
				DeviceIntegrationCredentials:   orgEncryption.DeviceIntegrationCredentials(logger, encryptionClient),
				SlackDirectoryCredentials:      orgEncryption.SlackDirectoryCredentials(logger, encryptionClient),
				FeatureProvider:                featureFlags,
				AssetStorage:                   assetStorage,
				SlackClient:                    slackClient,
				SlackDirectoryTokenRefresher:   slackDirectoryRefresher,
				ChatMessageWriter:              chatWriter,
				ChatClient:                     chatClient,
				OpenRouter:                     openRouter,
				OpenRouterSpend:                openRouter,
				K8sClient:                      k8sClient,
				ExpectedTargetCNAME:            customDomainCNAMEFromCLI(c),
				ExpectedARecords:               customDomainARecords,
				CustomDomainTargetSuffix:       customDomainTargetSuffix,
				GitHubEvidenceToken:            c.String("github-evidence-token"),
				RemoteSessionRefreshPolicy:     remotesessions.NewFlagBackgroundRefreshPolicy(logger, featureFlags),
				SiteURL:                        siteURL,
				ServerURL:                      serverURL,
				OrgHosts:                       orgHosts,
				OrganizationIssuerHosts:        authserver.Hosts{ServerURL: serverURL.String(), AuthenticationHostBaseURL: mcpAuthenticationHost.BaseURL(), PlatformHosts: platformHosts},
				StaffOrganization:              staffOrg,
				BillingTracker:                 billingTracker,
				BillingRepository:              billingRepo,
				StripeClient:                   stripeClient,
				RedisClient:                    redisClient,
				PosthogClient:                  posthogClient,
				EmailService:                   emailService,
				FunctionsDeployer:              functionsOrchestrator,
				FunctionsVersion:               runnerVersion,
				RagService:                     ragService,
				MCPCatalog:                     mcpCatalog,
				TelemetryLogger:                telemetryLogger,
				ClickhouseConn:                 chDB,
				MeterReadConn:                  meterReadConn,
				TelemetryRepo:                  telemetryrepo.New(chDB),
				TriggersApp:                    triggerApp,
				CacheAdapter:                   remoteSessionsCache,
				IssuerMetadataRefresher:        issuerMetadataRefresher,
				RemoteSessionAssertionSigner:   clientAssertionSigner,
				Connections:                    connectionRecorder,
				IssuerKeySweeper:               issuerKeySweeper(issuerProvisioner),
				OrganizationEncryptionSweeper:  orgEncryptionSweeper(orgEncryption.Provisioner),
				OrganizationEncryptionMigrator: orgEncryptionMigrator,
				StartupSeeds:                   startupSeeds(logger, db, siteURL, catalogue.NewPlatformIconStore(assets.NewPlatformService(logger, tracerProvider, guardianPolicy, db, assetStorage), siteURL, logger), outboundOrigin),
				AssistantsCore:                 assistantsCore,
				TemporalEnv:                    temporalEnv,
				PIScanner:                      piScanner,
				AuditLogger:                    auditLogger,
				WorkOSClient:                   backgroundWorkOSClient,
				ProductFeatures:                productFeatures,
				PluginPublisher:                pluginPublisher,
				PublicationRequests:            plugins.PublicationRequests{Enabled: c.Bool(pluginPublicationEmitFlagName)},
				Publishers:                     publishers,
				TrialEmailsService:             trialEmailsService,
				TrialFixtureHandler:            newTrialFixtureHandler(c.String("environment"), db, productFeatures),
				RiskFingerprinter:              riskFingerprinter,
				DisableRiskRetroReconcile:      c.Bool("disable-clickhouse-risk-retro-reconcile"),
				LLMAnalyzerEnabled:             llmAnalyzerConfigFromCLI(c).Enabled(),
			})

			// Flush the throttle's queued trailing risk signals before this Action
			// returns, while the Temporal client is still open. The cli After hook runs
			// runShutdown, which closes the client concurrently across shutdownFuncs and
			// would otherwise race the flush ("grpc: the client connection is closing").
			// riskSignaler.Shutdown is deliberately not registered as a shutdownFunc.
			defer func() {
				if ferr := riskSignaler.Shutdown(ctx); ferr != nil {
					logger.ErrorContext(ctx, "flush pending risk signals", attr.SlogError(ferr))
				}
				if ferr := efficacySignaler.Shutdown(ctx); ferr != nil {
					logger.ErrorContext(ctx, "flush pending skill efficacy signals", attr.SlogError(ferr))
				}
				if ferr := chatAnalysisSignaler.Shutdown(ctx); ferr != nil {
					logger.ErrorContext(ctx, "flush pending chat analysis signals", attr.SlogError(ferr))
				}
				if ferr := spendUsageTrigger.Shutdown(ctx); ferr != nil {
					logger.ErrorContext(ctx, "flush pending spend rule usage signals", attr.SlogError(ferr))
				}
				// Bound draining, then cancel outstanding I/O and join the writer
				// before After closes ClickHouse.
				drainCtx, cancelDrain := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
				defer cancelDrain()
				if ferr := connectionRecorder.ShutdownAndWait(drainCtx); ferr != nil {
					logger.ErrorContext(ctx, "flush pending connection attempts", attr.SlogError(ferr))
				}
			}()

			err = temporalWorker.Run(worker.InterruptCh())
			// Temporal can return before a cancelled activity's goroutine has, so
			// close admission and drain the detached work before the DB closes.
			issuerMetadataRefresher.Shutdown()
			if err != nil {
				return fmt.Errorf("run temporal worker: %w", err)
			}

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
