package gram

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"cloud.google.com/go/pubsub/v2"
	cloudstorage "cloud.google.com/go/storage"
	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/coreos/go-oidc/v3/oidc"
	"github.com/exaring/otelpgx"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/multitracer"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/tracelog"
	"github.com/pgx-contrib/pgxotel"
	polargo "github.com/polarsource/polar-go"
	"github.com/polarsource/polar-go/retry"
	"github.com/redis/go-redis/extra/redisotel/v9"
	"github.com/redis/go-redis/v9"
	"github.com/superfly/fly-go/tokens"
	svix "github.com/svix/svix-webhooks/go"
	"github.com/urfave/cli/v2"
	"github.com/urfave/cli/v2/altsrc"
	"github.com/workos/workos-go/v6/pkg/usermanagement"
	"github.com/workos/workos-go/v6/pkg/webhooks"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/metric"
	semconv "go.opentelemetry.io/otel/semconv/v1.41.0"
	"go.opentelemetry.io/otel/trace"
	"go.temporal.io/sdk/client"
	"go.temporal.io/sdk/contrib/opentelemetry"
	"go.temporal.io/sdk/interceptor"
	"google.golang.org/api/option"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"

	jose "github.com/go-jose/go-jose/v4"
	"github.com/speakeasy-api/gram/infra/gen"
	intentpolicyv1 "github.com/speakeasy-api/gram/infra/gen/gram/intentpolicy/v1"
	meteringv1 "github.com/speakeasy-api/gram/infra/gen/gram/metering/v1"
	otelv1 "github.com/speakeasy-api/gram/infra/gen/gram/otel/v1"
	riskv1 "github.com/speakeasy-api/gram/infra/gen/gram/risk/v1"
	telemetryv1 "github.com/speakeasy-api/gram/infra/gen/gram/telemetry/v1"
	"github.com/speakeasy-api/gram/infra/pkg/gcp"
	"github.com/speakeasy-api/gram/infra/pkg/storage"
	"github.com/speakeasy-api/gram/infra/pkg/topics"
	"github.com/speakeasy-api/gram/server/internal/access"
	"github.com/speakeasy-api/gram/server/internal/admin"
	"github.com/speakeasy-api/gram/server/internal/aiproviderkeys"
	"github.com/speakeasy-api/gram/server/internal/assets"
	"github.com/speakeasy-api/gram/server/internal/assistantidentity"
	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/background"
	bgtriggers "github.com/speakeasy-api/gram/server/internal/background/triggers"
	"github.com/speakeasy-api/gram/server/internal/billing"
	"github.com/speakeasy-api/gram/server/internal/cache"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/email"
	"github.com/speakeasy-api/gram/server/internal/encryption"
	"github.com/speakeasy-api/gram/server/internal/environments"
	"github.com/speakeasy-api/gram/server/internal/feature"
	"github.com/speakeasy-api/gram/server/internal/functions"
	"github.com/speakeasy-api/gram/server/internal/functions/runnerkeys"
	"github.com/speakeasy-api/gram/server/internal/growthsignals"
	"github.com/speakeasy-api/gram/server/internal/guardian"
	"github.com/speakeasy-api/gram/server/internal/identityproviderconnections"
	"github.com/speakeasy-api/gram/server/internal/internalsessionissuers"
	"github.com/speakeasy-api/gram/server/internal/inv"
	"github.com/speakeasy-api/gram/server/internal/lake"
	"github.com/speakeasy-api/gram/server/internal/mcpauthz"
	"github.com/speakeasy-api/gram/server/internal/metering"
	"github.com/speakeasy-api/gram/server/internal/must"
	"github.com/speakeasy-api/gram/server/internal/networkingress/ingresscredentials"
	"github.com/speakeasy-api/gram/server/internal/o11y"
	"github.com/speakeasy-api/gram/server/internal/organizations/orgprovision"
	"github.com/speakeasy-api/gram/server/internal/orgencryption"
	"github.com/speakeasy-api/gram/server/internal/plugins"
	"github.com/speakeasy-api/gram/server/internal/plugins/marketplacetokens"
	"github.com/speakeasy-api/gram/server/internal/productfeatures"
	"github.com/speakeasy-api/gram/server/internal/ratelimit"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/clientsecrets"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/upstreamtokens"
	"github.com/speakeasy-api/gram/server/internal/telemetry"
	"github.com/speakeasy-api/gram/server/internal/temporal"
	"github.com/speakeasy-api/gram/server/internal/thirdparty/loops"
	"github.com/speakeasy-api/gram/server/internal/thirdparty/openrouter"
	"github.com/speakeasy-api/gram/server/internal/thirdparty/polar"
	"github.com/speakeasy-api/gram/server/internal/thirdparty/posthog"
	"github.com/speakeasy-api/gram/server/internal/thirdparty/resend"
	slack_client "github.com/speakeasy-api/gram/server/internal/thirdparty/slack/client"
	stripeclient "github.com/speakeasy-api/gram/server/internal/thirdparty/stripe"
	sv "github.com/speakeasy-api/gram/server/internal/thirdparty/svix"
	"github.com/speakeasy-api/gram/server/internal/thirdparty/tracking"
	"golang.org/x/oauth2"

	"github.com/speakeasy-api/gram/server/internal/deviceintegrations/devicecredentials"
	"github.com/speakeasy-api/gram/server/internal/slackdirectoryconnections/slackcredentials"
	"github.com/speakeasy-api/gram/server/internal/staff"
	"github.com/speakeasy-api/gram/server/internal/thirdparty/gcp/gcpauth"
	"github.com/speakeasy-api/gram/server/internal/thirdparty/gcp/gcpkms"
	"github.com/speakeasy-api/gram/server/internal/thirdparty/workos"
	"github.com/speakeasy-api/gram/server/internal/urn"
	"github.com/speakeasy-api/gram/tunnel/redisswitch"
	"github.com/speakeasy-api/gram/tunnel/redistls"
)

func noopShutdown(context.Context) error { return nil }

func newEmailService(ctx context.Context, c *cli.Context, logger *slog.Logger, guardianPolicy *guardian.Policy, redisClient *redis.Client, options ...email.Option) (*email.Service, error) {
	attachBudget := func(svc *email.Service) *email.Service {
		if redisClient != nil {
			svc.WithSendBudget(email.NewSendBudget(redisClient, email.DefaultSendBudgetConfig()))
		}
		return svc
	}

	provider := c.String("email-provider")
	switch provider {
	case "", "loops":
	case "resend":
		enabled := loops.IsConfigured(c.String("resend-api-key"))
		if !enabled && c.String("environment") != "local" {
			return nil, fmt.Errorf("RESEND_API_KEY is required when email provider is resend outside local development")
		}
		from, replyTo := c.String("email-from"), c.String("email-reply-to")
		if enabled && (from == "" || replyTo == "") {
			return nil, fmt.Errorf("email-from and email-reply-to are required for Resend delivery")
		}
		if !enabled {
			return attachBudget(email.NewResendService(logger, resend.NewNoop(), nil, from, replyTo, false, options...)), nil
		}
		sender := resend.New(guardianPolicy.PooledClient(), c.String("resend-api-key"))
		contacts := loops.NewWorkflowClient(ctx, logger, guardianPolicy, c.String("loops-api-key"))
		return attachBudget(email.NewResendService(logger, sender, contacts, from, replyTo, true, options...)), nil
	default:
		return nil, fmt.Errorf("unsupported email provider %q (expected loops or resend)", provider)
	}
	ids, err := email.ParseTemplateIDs(c.String("email-template-ids"))
	if err != nil {
		return nil, fmt.Errorf("load email template IDs: %w", err)
	}

	enabled := loops.IsConfigured(c.String("loops-api-key"))
	if enabled {
		if err := ids.ValidateRegistered(); err != nil {
			return nil, fmt.Errorf("validate email template IDs: %w", err)
		}
	}

	sender := loops.New(ctx, logger, guardianPolicy, c.String("loops-api-key"))
	contacts := loops.NewWorkflowClient(ctx, logger, guardianPolicy, c.String("loops-api-key"))
	return attachBudget(email.NewService(logger, sender, ids, enabled, options...).WithContacts(contacts)), nil
}

func loadConfigFromFile(c *cli.Context, flags []cli.Flag) error {
	var cfgLoader cli.BeforeFunc = func(ctx *cli.Context) error { return nil }
	switch filepath.Ext(c.Path("config-file")) {
	case ".yaml", ".yml":
		cfgLoader = altsrc.InitInputSourceWithContext(flags, altsrc.NewYamlSourceFromFlagFunc("config-file"))
	case ".json":
		cfgLoader = altsrc.InitInputSourceWithContext(flags, altsrc.NewJSONSourceFromFlagFunc("config-file"))
	case ".toml":
		cfgLoader = altsrc.InitInputSourceWithContext(flags, altsrc.NewTomlSourceFromFlagFunc("config-file"))
	}
	return cfgLoader(c)
}

func newGuardianPolicy(c *cli.Context, logger *slog.Logger, tracerProvider trace.TracerProvider, meterProvider metric.MeterProvider, redisClient redis.UniversalClient) (*guardian.Policy, error) {
	catalogOption, err := guardian.WithHostedMCPCatalog(c.String("remote-mcp-catalog-ilb-cidr"), c.String("remote-mcp-catalog-domain"))
	if err != nil {
		return nil, fmt.Errorf("configure remote MCP catalog: %w", err)
	}

	// The flag adds blocks to the policy's blocklist; it never removes the
	// default private, loopback and metadata ranges.
	extraBlocks, err := guardian.WithExtraBlockedCIDRBlocks(c.StringSlice("disallowed-cidr-blocks")...)
	if err != nil {
		return nil, fmt.Errorf("configure disallowed CIDR blocks: %w", err)
	}

	breaker := guardian.NewNoopBreaker(logger, meterProvider)
	limiter := guardian.NewRedisRateLimiter(logger, meterProvider, redisClient)
	options := []func(*guardian.Policy){
		guardian.WithBreaker(breaker),
		guardian.WithLimiter(limiter),
		extraBlocks,
		catalogOption,
	}

	// In local development, allow loopback addresses for internal tool-to-tool communication
	if c.String("environment") == "local" {
		policy, err := guardian.NewUnsafePolicy(
			tracerProvider,
			[]string{}, // Allow all traffic for local development
			options...,
		)
		if err != nil {
			return nil, fmt.Errorf("failed to create unsafe http guardian policy: %w", err)
		}
		return policy, nil
	}

	return guardian.NewDefaultPolicy(tracerProvider, options...), nil
}

const (
	// clickhousePoolMaxOpenConns bounds one ClickHouse pool. Ingest and
	// dashboard reads run on separate pools, so each gets the whole budget
	// the primary pool has always had rather than a share of one.
	clickhousePoolMaxOpenConns = 32

	// clickhousePoolMaxIdleConns keeps half the pool warm between bursts.
	clickhousePoolMaxIdleConns = 16
)

type clickhouseClientOptions struct {
	component    string
	host         string
	database     string
	username     string
	password     string
	nativePort   string
	insecure     bool
	rootCAFile   string
	maxOpenConns int
	maxIdleConns int
}

func newClickhouseClient(ctx context.Context, logger *slog.Logger, c *cli.Context) (clickhouse.Conn, func(context.Context) error, error) {
	return openClickhouseClient(ctx, logger, clickhouseClientOptions{
		component:    "clickhouse",
		host:         c.String("clickhouse-host"),
		database:     c.String("clickhouse-database"),
		username:     c.String("clickhouse-username"),
		password:     c.String("clickhouse-password"),
		nativePort:   c.String("clickhouse-native-port"),
		insecure:     c.Bool("clickhouse-insecure"),
		maxOpenConns: clickhousePoolMaxOpenConns,
		maxIdleConns: clickhousePoolMaxIdleConns,
		rootCAFile:   "",
	})
}

func newClickhouseReadClient(ctx context.Context, logger *slog.Logger, c *cli.Context) (clickhouse.Conn, func(context.Context) error, error) {
	return openClickhouseClient(ctx, logger, clickhouseClientOptions{
		component:    "clickhouse-reader",
		host:         c.String("clickhouse-read-host"),
		database:     c.String("clickhouse-read-database"),
		username:     c.String("clickhouse-read-username"),
		password:     c.String("clickhouse-read-password"),
		nativePort:   c.String("clickhouse-read-native-port"),
		rootCAFile:   c.Path("clickhouse-read-ca-file"),
		maxOpenConns: clickhousePoolMaxOpenConns,
		maxIdleConns: clickhousePoolMaxIdleConns,
		insecure:     false,
	})
}

func openClickhouseClient(ctx context.Context, logger *slog.Logger, opts clickhouseClientOptions) (clickhouse.Conn, func(context.Context) error, error) {
	logger = logger.With(attr.SlogComponent(opts.component))
	nilFunc := noopShutdown

	err := inv.Check("clickhouse config options",
		"clickhouse host must be set", opts.host != "",
		"clickhouse database must be set", opts.database != "",
		"clickhouse username must be set", opts.username != "",
		"clickhouse password must be set", opts.password != "",
		"clickhouse native port must be set", opts.nativePort != "",
		"clickhouse max open connections must be positive", opts.maxOpenConns > 0,
		"clickhouse max idle connections must not be negative", opts.maxIdleConns >= 0,
		"clickhouse max idle connections must not exceed max open connections", opts.maxIdleConns <= opts.maxOpenConns,
	)
	if err != nil {
		return nil, nilFunc, fmt.Errorf("invalid clickhouse config: %w", err)
	}

	var rootCAs *x509.CertPool
	if opts.rootCAFile != "" {
		rootCAs, err = x509.SystemCertPool()
		if err != nil {
			return nil, nilFunc, fmt.Errorf("load system certificate pool: %w", err)
		}
		caPEM, err := os.ReadFile(opts.rootCAFile)
		if err != nil {
			return nil, nilFunc, fmt.Errorf("read clickhouse CA file: %w", err)
		}
		if ok := rootCAs.AppendCertsFromPEM(caPEM); !ok {
			return nil, nilFunc, errors.New("clickhouse CA file contains no certificates")
		}
	}

	driverOpts := &clickhouse.Options{
		Protocol: clickhouse.Native,
		Addr:     []string{fmt.Sprintf("%s:%s", opts.host, opts.nativePort)},
		Auth: clickhouse.Auth{
			Database: opts.database,
			Username: opts.username,
			Password: opts.password,
		},
		Settings: clickhouse.Settings{
			"max_execution_time": 60, // query timeout
			// Async inserts that leave the wait to the connection are
			// fire-and-forget: they ack once queued rather than once
			// committed. Tests set 1 on their connection to read their own
			// writes. ClickHouse defaults async_insert to 1 since 26.2, so an
			// insert that sends no async settings is fire-and-forget here too:
			// every insert must state its posture (async_insert=0, or
			// async_insert=1 with an explicit wait_for_async_insert=1 when it
			// must read its own writes).
			"wait_for_async_insert": 0,
		},
		MaxOpenConns: opts.maxOpenConns,
		MaxIdleConns: opts.maxIdleConns,
		DialTimeout:  10 * time.Second,
		TLS: &tls.Config{
			RootCAs: rootCAs,
			// #nosec G402 -- only the existing writer flag can enable this.
			InsecureSkipVerify: opts.insecure,
		},
	}

	conn, err := clickhouse.Open(driverOpts)
	if err != nil {
		return nil, nilFunc, fmt.Errorf("failed to open clickhouse connection: %w", err)
	}

	// Retry ping with exponential backoff
	const (
		maxRetries = 5
		minWait    = 1 * time.Second
		maxWait    = 10 * time.Second
	)

	var pingErr error
	for attempt := 0; attempt <= maxRetries; attempt++ {
		if attempt > 0 {
			// Exponential backoff: 1<<(attempt-1) doubles the wait time each retry
			// attempt=1: 1s * 2^0 = 1s
			// attempt=2: 1s * 2^1 = 2s
			// ...
			// attempt=5: 1s * 2^4 = 16s, capped at maxWait (10s)
			waitDuration := min(minWait*time.Duration(1<<(attempt-1)), maxWait)
			logger.InfoContext(ctx, "retrying clickhouse ping",
				attr.SlogRetryAttempt(attempt),
				attr.SlogRetryWait(waitDuration))
			time.Sleep(waitDuration)
		}

		pingErr = conn.Ping(ctx)
		if pingErr == nil {
			break
		}

		logger.WarnContext(ctx, "clickhouse ping failed",
			attr.SlogError(pingErr), attr.SlogRetryAttempt(attempt))
	}

	if pingErr != nil {
		closeErr := conn.Close()
		if closeErr != nil {
			logger.ErrorContext(ctx, "failed to close clickhouse client after ping failure", attr.SlogError(closeErr))
			pingErr = errors.Join(pingErr, fmt.Errorf("close clickhouse client connection: %w", closeErr))
		}
		return nil, nilFunc, fmt.Errorf("failed to ping clickhouse after %d attempts: %w", maxRetries+1, pingErr)
	}

	shutdown := func(ctx context.Context) error {
		if err := conn.Close(); err != nil {
			logger.ErrorContext(ctx, "failed to close clickhouse client connection", attr.SlogError(err))
			return fmt.Errorf("close clickhouse client connection: %w", err)
		}
		return nil
	}
	// Every consumer of this connection — all repos, current and future —
	// forwards the caller's span context to ClickHouse by default, so
	// server-side spans (system.opentelemetry_span_log) can be joined against
	// APM traces by trace id; no per-call-site wiring exists or is needed.
	return o11y.TraceClickhouseConn(conn), shutdown, nil
}

type dbClientOptions struct {
	enableUnsafeLogging bool
}

func newDBClient(ctx context.Context, logger *slog.Logger, meterProvider metric.MeterProvider, connstring string, opts dbClientOptions) (*pgxpool.Pool, error) {
	poolcfg := must.Value(pgxpool.ParseConfig(connstring))
	consoleLogLevel := tracelog.LogLevelNone
	if opts.enableUnsafeLogging {
		consoleLogLevel = tracelog.LogLevelDebug
	}

	statementTimeout := 60 * time.Second
	poolcfg.ConnConfig.RuntimeParams["statement_timeout"] = fmt.Sprintf("%d", int(statementTimeout.Milliseconds()))

	lockTimeout := 10 * time.Second
	poolcfg.ConnConfig.RuntimeParams["lock_timeout"] = fmt.Sprintf("%d", int(lockTimeout.Milliseconds()))

	idleInTxSessionTimeout := 60 * time.Second
	poolcfg.ConnConfig.RuntimeParams["idle_in_transaction_session_timeout"] = fmt.Sprintf("%d", int(idleInTxSessionTimeout.Milliseconds()))

	poolcfg.ConnConfig.Tracer = multitracer.New(
		&pgxotel.QueryTracer{
			Name:    "pgx",
			Options: []trace.TracerOption{},
		},
		o11y.NewPGXLogger(logger.With(attr.SlogComponent("pgx")), consoleLogLevel),
	)

	pool, err := pgxpool.NewWithConfig(ctx, poolcfg)
	if err != nil {
		return nil, fmt.Errorf("failed to create pgx pool: %w", err)
	}

	if err := otelpgx.RecordStats(pool, otelpgx.WithStatsMeterProvider(meterProvider)); err != nil {
		return nil, fmt.Errorf("unable to record pgx metrics: %w", err)
	}

	// Ping the database to ensure connectivity
	pingCtx, pingCancel := context.WithTimeout(ctx, 10*time.Second)
	defer pingCancel()
	if err := pool.Ping(pingCtx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("database ping failed: %w", err)
	}

	return pool, nil
}

type assetStorageOptions struct {
	assetsBackend string
	assetsURI     string
}

func newAssetStorage(ctx context.Context, logger *slog.Logger, opts assetStorageOptions) (assets.BlobStore, func(context.Context) error, error) {
	shutdown := func(ctx context.Context) error { return nil }
	switch opts.assetsBackend {
	case "fs":
		assetsURI := filepath.Clean(opts.assetsURI)
		if err := os.MkdirAll(assetsURI, 0o750); err != nil && !errors.Is(err, fs.ErrExist) {
			return nil, shutdown, fmt.Errorf("create assets directory: %w", err)
		}

		root, err := os.OpenRoot(assetsURI)
		if err != nil {
			return nil, shutdown, fmt.Errorf("open fs assets root: %w", err)
		}

		shutdown = func(context.Context) error {
			return root.Close()
		}

		return assets.NewFSBlobStore(logger, root), shutdown, nil
	case "gcs":
		gcsStore, err := assets.NewGCSBlobStore(ctx, logger, opts.assetsURI)
		if err != nil {
			return nil, nil, fmt.Errorf("create gcs blob store: %w", err)
		}

		return gcsStore, shutdown, nil
	default:
		return nil, shutdown, fmt.Errorf("invalid assets backend: %s", opts.assetsBackend)
	}
}

type redisClientOptions struct {
	redisAddr     string
	redisPassword string

	// redisCA is the PEM CA of the instance at redisAddr, or nil when it is
	// not configured and the connection is plaintext. A configured CA that is
	// empty or invalid fails startup.
	redisCA *string

	enableTracing bool
}

func newRedisClient(ctx context.Context, opts redisClientOptions) (*redis.Client, error) {
	var tlsConfig *tls.Config
	if opts.redisCA != nil {
		config, err := redistls.ClientConfig(*opts.redisCA)
		if err != nil {
			return nil, fmt.Errorf("redis cache CA: %w", err)
		}
		tlsConfig = config
	}

	next, err := redisswitch.NextFromEnv()
	if err != nil {
		return nil, fmt.Errorf("create redis client: %w", err)
	}

	db := 0
	redisClient, err := redisswitch.NewClient(ctx, slog.Default(), &redis.Options{
		Addr:            opts.redisAddr,
		Password:        opts.redisPassword,
		TLSConfig:       tlsConfig,
		DB:              db,
		DialTimeout:     1 * time.Second,
		ReadTimeout:     300 * time.Millisecond,
		WriteTimeout:    1 * time.Second,
		DisableIdentity: true,
	}, redisswitch.DefaultRole, next)
	if err != nil {
		return nil, fmt.Errorf("create redis client: %w", err)
	}

	if err := redisClient.Ping(ctx).Err(); err != nil {
		return nil, fmt.Errorf("redis connection failed: %w", err)
	}

	if opts.enableTracing {
		attrs := redisotel.WithAttributes(
			semconv.DBSystemNameRedis,
			semconv.DBNamespace(fmt.Sprintf("%d", db)),
		)
		if err := redisotel.InstrumentTracing(redisClient, redisotel.WithDBStatement(false), attrs); err != nil {
			return nil, fmt.Errorf("failed to instrument redis client: %w", err)
		}
	}

	return redisClient, nil
}

type temporalClientOptions struct {
	address      string
	namespace    string
	certPEMBlock []byte
	keyPEMBlock  []byte
	taskQueue    string
}

func newTemporalClient(logger *slog.Logger, meterProvider metric.MeterProvider, opts temporalClientOptions) (*temporal.Environment, func(context.Context) error, error) {
	nilShutdownFunc := noopShutdown
	if opts.address == "" || opts.namespace == "" {
		return nil, nilShutdownFunc, nil
	}

	var connOpts client.ConnectionOptions
	if len(opts.certPEMBlock) > 0 && len(opts.keyPEMBlock) > 0 {
		cert, err := tls.X509KeyPair(opts.certPEMBlock, opts.keyPEMBlock)
		if err != nil {
			return nil, nilShutdownFunc, fmt.Errorf("failed to create temporal client: %w", err)
		}

		connOpts.TLS = &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12}
	}

	clientOptions := client.Options{
		HostPort:          opts.address,
		Namespace:         opts.namespace,
		ConnectionOptions: connOpts,
		Logger:            logger.With(attr.SlogComponent("temporal")),
	}

	interceptors := []interceptor.ClientInterceptor{}

	tracingInterceptor, err := opentelemetry.NewTracingInterceptor(opentelemetry.TracerOptions{
		TextMapPropagator: otel.GetTextMapPropagator(),
		SpanStarter:       temporal.StartTracingSpan,
	})
	if err != nil {
		return nil, nilShutdownFunc, fmt.Errorf("failed to create temporal tracing interceptor: %w", err)
	}

	interceptors = append(interceptors, tracingInterceptor)
	clientOptions.MetricsHandler = opentelemetry.NewMetricsHandler(opentelemetry.MetricsHandlerOptions{
		// Bind Temporal to the post-SetupOTelSDK meter so counters export as delta counts.
		// Otherwise Datadog .as_rate() monitors can stick until the worker restarts.
		Meter: meterProvider.Meter("temporal-sdk-go"),
	})

	clientOptions.Interceptors = interceptors

	temporalClient, err := client.Dial(clientOptions)
	if err != nil {
		return nil, nilShutdownFunc, fmt.Errorf("failed to create temporal client: %w", err)
	}

	return temporal.NewEnvironment(temporalClient, temporal.NamespaceName(opts.namespace), temporal.TaskQueueName(opts.taskQueue)), func(context.Context) error {
		temporalClient.Close()
		return nil
	}, nil
}

// newFeatureFlags returns PostHog, or the CSV-backed in-memory provider in local dev.
func newFeatureFlags(ctx context.Context, c *cli.Context, logger *slog.Logger, posthogClient feature.Provider) feature.Provider {
	if c.String("environment") == "local" {
		return newLocalFeatureFlags(ctx, logger, c.String("local-feature-flags-csv"))
	}
	return posthogClient
}

func newLocalFeatureFlags(ctx context.Context, logger *slog.Logger, csvPath string) *feature.InMemory {
	inmem := &feature.InMemory{}
	// Local dev has no Presidio HTTP analyzer, so realtime scans must take the
	// Pub/Sub lanes to pystreams. A CSV row can still turn this off.
	inmem.SetFlag(feature.FlagRiskEnforcementPubsub, feature.AnyDistinctID, true)
	// The issuer kill switch fails closed when unset, so local dev sets it off.
	inmem.SetFlag(feature.FlagInternalSessionIssuerSigningPaused, feature.AnyDistinctID, false)
	// The dashboard shows every flag on in local dev, so the server lets local
	// orgs create tool approval policies too. A CSV row can still turn it off.
	inmem.SetFlag(feature.FlagToolApprovals, feature.AnyDistinctID, true)
	// The dashboard shows Gemini setup in local dev for the same reason, so the
	// server allows it too. A CSV row can still turn it off.
	inmem.SetFlag(feature.FlagGeminiConversationsImport, feature.AnyDistinctID, true)
	// Skills over MCP is on for every org in production, and the dashboard
	// shows its tabs in local dev, so the server serves them too. A CSV row can
	// still turn it off.
	inmem.SetFlag(feature.FlagSkillsOverMCP, feature.AnyDistinctID, true)

	if csvPath == "" {
		logger.DebugContext(ctx, "newLocalFeatureFlags: no csv path provided, using empty in-memory feature flag provider")
		return inmem
	}

	// A configured file that fails to load, or has a row that cannot be read,
	// may have held the idle API key revocation kill switch, so revocation
	// stays a dry run until it loads cleanly.
	loadFailed := func() *feature.InMemory {
		inmem.SetFlag(feature.FlagIdleAPIKeyRevocationDryRun, feature.AnyDistinctID, true)
		return inmem
	}

	wd, err := os.Getwd()
	if err != nil {
		logger.ErrorContext(ctx, "newLocalFeatureFlags: error reading current directory", attr.SlogError(err))
		return loadFailed()
	}

	p := filepath.Clean(csvPath)
	if !strings.HasPrefix(p, wd) {
		logger.ErrorContext(ctx, "newLocalFeatureFlags: csv path is not within the current working directory", attr.SlogFilePath(csvPath))
		return loadFailed()
	}

	file, err := os.Open(p)
	if err != nil {
		logger.ErrorContext(ctx, "newLocalFeatureFlags: error opening local feature flags csv file", attr.SlogError(err), attr.SlogFilePath(csvPath))
		return loadFailed()
	}
	defer o11y.LogDefer(ctx, logger, "failed to close local feature flags csv file", func() error { return file.Close() })

	rdr := csv.NewReader(file)
	rdr.FieldsPerRecord = -1
	rdr.Comment = '#'
	records, err := rdr.ReadAll()
	if err != nil {
		logger.ErrorContext(ctx, "newLocalFeatureFlags: failed to read local feature flags csv file", attr.SlogError(err))
		return loadFailed()
	}
	// An empty or comments-only file has no header to check, so it may be a
	// truncated file that held the kill switch. A file with only the header
	// still loads as no flags.
	if len(records) == 0 {
		logger.ErrorContext(ctx, "newLocalFeatureFlags: local feature flags csv file has no distinct_id,flag,enabled[,variant] header")
		return loadFailed()
	}

	// Rows are applied only after every row is read: when the header or a
	// row cannot be read, rows for the kill switch are dropped too, so an organization's
	// "off" row never outranks the wildcard dry run set below.
	type localFlagRow struct {
		distinctID string
		flag       feature.Flag
		enabled    bool
		variant    feature.Variant
	}
	rows := make([]localFlagRow, 0, len(records))
	invalidRows := false
	for i, record := range records {
		rowid := fmt.Sprint(i + 1)

		if i == 0 {
			// The header is required. Without it the first row, which may
			// set the kill switch, would be skipped as one.
			if !slices.Equal(record, []string{"distinct_id", "flag", "enabled"}) && !slices.Equal(record, []string{"distinct_id", "flag", "enabled", "variant"}) {
				logger.ErrorContext(ctx, "newLocalFeatureFlags: local feature flags csv file has no distinct_id,flag,enabled[,variant] header")
				invalidRows = true
			}
			continue
		}

		if len(record) != 3 && len(record) != 4 {
			logger.ErrorContext(ctx, "newLocalFeatureFlags: invalid record in local feature flags csv file at row "+rowid)
			invalidRows = true
			continue
		}

		enabled, err := strconv.ParseBool(record[2])
		if err != nil {
			logger.ErrorContext(ctx, "newLocalFeatureFlags: invalid boolean value in local feature flags csv file at row "+rowid, attr.SlogError(err))
			invalidRows = true
			continue
		}

		variant := feature.Variant("")
		if len(record) == 4 {
			variant = feature.Variant(record[3])
		}
		// Flag names are matched exactly too, so a padded switch name would be
		// stored under another flag and the switch would read as absent.
		isSwitch := feature.Flag(strings.TrimSpace(record[1])) == feature.FlagIdleAPIKeyRevocationDryRun
		if isSwitch && feature.Flag(record[1]) != feature.FlagIdleAPIKeyRevocationDryRun {
			logger.ErrorContext(ctx, "newLocalFeatureFlags: the idle api key revocation dry-run flag name has surrounding whitespace, at row "+rowid)
			invalidRows = true
			continue
		}
		// The kill switch is a boolean; a variant makes its "off" unconfirmed.
		if variant != "" && isSwitch {
			logger.ErrorContext(ctx, "newLocalFeatureFlags: the idle api key revocation dry-run flag takes no variant, at row "+rowid)
			invalidRows = true
			continue
		}
		// Targets are matched exactly, so no organization is looked up under
		// a blank or padded one, such as "* ", and the row would be lost.
		// "*" is the explicit wildcard.
		if (record[0] == "" || strings.TrimSpace(record[0]) != record[0]) && isSwitch {
			logger.ErrorContext(ctx, "newLocalFeatureFlags: the idle api key revocation dry-run flag needs a distinct_id or *, at row "+rowid)
			invalidRows = true
			continue
		}
		rows = append(rows, localFlagRow{distinctID: record[0], flag: feature.Flag(record[1]), enabled: enabled, variant: variant})
	}

	for _, row := range rows {
		if invalidRows && row.flag == feature.FlagIdleAPIKeyRevocationDryRun {
			continue
		}
		inmem.SetFlag(row.flag, row.distinctID, row.enabled)
		if row.variant != "" {
			inmem.SetFlagVariant(row.flag, row.distinctID, row.variant)
		}
	}

	if invalidRows {
		return loadFailed()
	}
	return inmem
}

func newBillingProvider(
	ctx context.Context,
	logger *slog.Logger,
	tracerProvider trace.TracerProvider,
	guardianPolicy *guardian.Policy,
	redisClient *redis.Client,
	posthogClient *posthog.Posthog,
	stripeClient stripeclient.Client,
	db *pgxpool.Pool,
	c *cli.Context,
) (billing.Repository, billing.Tracker, error) {
	switch {
	case c.String("polar-api-key") != "":
		catalog := &polar.Catalog{
			ProductIDBase:       c.String("polar-product-id-free"),
			ProductIDPro:        c.String("polar-product-id-pro"),
			ProductIDsTopUp:     c.StringSlice("polar-product-ids-topup"),
			ProductIDAssistants: c.String("polar-product-id-assistants"),
			MeterIDToolCalls:    c.String("polar-meter-id-tool-calls"),
			MeterIDServers:      c.String("polar-meter-id-servers"),
			MeterIDCredits:      c.String("polar-meter-id-credits"),
		}
		if err := catalog.Validate(); err != nil {
			return nil, nil, fmt.Errorf("invalid polar catalog configuration: %w", err)
		}

		retries := guardian.DefaultRetryConfig()
		retries.WaitMax = 10 * time.Second
		retries.MaxAttempts = 2
		sdkHTTPClient := guardianPolicy.PooledClient(guardian.WithRetryConfig(retries))
		sdkHTTPClient.Timeout = 30 * time.Second
		polarAPIKey := c.String("polar-api-key")
		polarsdk := polargo.New(
			polargo.WithSecurity(polarAPIKey),
			polargo.WithClient(sdkHTTPClient),
			polargo.WithRetryConfig(retry.Config{
				Strategy:              "none", // The HTTP client handles retries already
				Backoff:               nil,
				RetryConnectionErrors: false,
			}),
		)

		pclient := polar.NewClient(guardianPolicy, polarsdk, polarAPIKey, logger, tracerProvider, redisClient, catalog, c.String("polar-webhook-secret"))
		tracker := tracking.New(pclient, posthogClient, logger)
		return pclient, tracker, nil
	case c.String("environment") == "local":
		logger.WarnContext(ctx, "using stub billing client: polar not configured")
		stub := billing.NewStubClient(logger, tracerProvider)
		if db != nil {
			stub = billing.NewStubClientWithLocalProfiles(logger, tracerProvider, db)
		}
		return stub, stub, nil
	case stripeClient != nil:
		logger.InfoContext(ctx, "using Stripe billing provider with legacy billing operations disabled")
		unavailable := billing.NewUnavailableClient(logger)
		return unavailable, tracking.New(unavailable, posthogClient, logger), nil
	default:
		return nil, nil, fmt.Errorf("billing provider is not configured")
	}
}

var stripePublishableKeyPattern = regexp.MustCompile(`^pk_(test|live)_[A-Za-z0-9]+$`)

func newStripeClient(
	ctx context.Context,
	logger *slog.Logger,
	guardianPolicy *guardian.Policy,
	c *cli.Context,
) (stripeclient.Client, error) {
	publishableKey := c.String("stripe-publishable-key")
	if stripeclient.IsConfigured(publishableKey) && !stripePublishableKeyPattern.MatchString(publishableKey) {
		return nil, errors.New("invalid Stripe publishable key format")
	}
	apiKey := c.String("stripe-api-key")
	apiKeyParts := strings.SplitN(apiKey, "_", 3)
	if stripeclient.IsConfigured(publishableKey) && len(apiKeyParts) == 3 &&
		(apiKeyParts[0] == "sk" || apiKeyParts[0] == "rk") &&
		(apiKeyParts[1] == "test" || apiKeyParts[1] == "live") &&
		!strings.HasPrefix(publishableKey, "pk_"+apiKeyParts[1]+"_") {
		return nil, errors.New("mismatched Stripe API and publishable key modes")
	}
	if !stripeclient.IsConfigured(apiKey) {
		if c.String("environment") == "local" {
			logger.WarnContext(ctx, "using stub Stripe client: Stripe not configured")
			return stripeclient.NewStubClient(logger), nil
		}

		logger.InfoContext(ctx, "Stripe client not configured")
		return nil, nil
	}

	catalog := stripeclient.Catalog{
		PriceIDTUM:            c.String("stripe-price-id-tum"),
		PriceIDMCPEgress:      c.String("stripe-price-id-mcp-egress"),
		PriceIDRiskScans:      c.String("stripe-price-id-risk-scans"),
		PortalConfigurationID: c.String("stripe-portal-configuration-id"),
	}
	if err := catalog.Validate(); err != nil {
		return nil, fmt.Errorf("invalid Stripe catalog configuration: %w", err)
	}

	return stripeclient.NewClient(
		guardianPolicy,
		apiKey,
		c.String("stripe-webhook-secret"),
		publishableKey,
		catalog,
	), nil
}

func newStripeMeterEventClient(
	logger *slog.Logger,
	guardianPolicy *guardian.Policy,
	c *cli.Context,
) (stripeclient.V2MeterEventClient, error) {
	if !c.Bool(stripeMeterEventExportFlagName) {
		return stripeclient.NewNoopV2MeterEventClient(), nil
	}

	apiKey := c.String("stripe-api-key")
	switch {
	case stripeclient.IsConfigured(apiKey):
		return stripeclient.NewV2MeterEventClient(logger, guardianPolicy, apiKey), nil
	case c.String("environment") == "local":
		return stripeclient.NewNoopV2MeterEventClient(), nil
	default:
		return nil, errors.New("stripe API key is required")
	}
}

func newStripeCatalog(c *cli.Context) metering.StripeCatalog {
	tumMeterEventName := c.String("stripe-meter-event-name")
	meterExportEnabled := c.Bool(stripeMeterEventExportFlagName)
	return metering.StripeCatalogFunc(func(definition metering.Definition) (string, error) {
		switch definition {
		case metering.AgentSessionStorage():
			if !meterExportEnabled {
				return "", nil
			}
			if !stripeclient.IsConfigured(tumMeterEventName) {
				return "", errors.New("stripe TUM meter event name is not configured")
			}
			return tumMeterEventName, nil
		case metering.MCPBandwidthIngress():
			if !meterExportEnabled {
				return "", nil
			}
			return c.String("stripe-meter-event-name-mcp-bandwidth-ingress"), nil
		case metering.MCPBandwidthEgress():
			if !meterExportEnabled {
				return "", nil
			}
			return c.String("stripe-meter-event-name-mcp-bandwidth-egress"), nil
		case metering.RiskGitleaks():
			if !meterExportEnabled {
				return "", nil
			}
			name := c.String("stripe-meter-event-name-risk-gitleaks")
			if !stripeclient.IsConfigured(name) {
				return "", nil
			}
			return name, nil
		case metering.RiskPresidio():
			if !meterExportEnabled {
				return "", nil
			}
			name := c.String("stripe-meter-event-name-risk-presidio")
			if !stripeclient.IsConfigured(name) {
				return "", nil
			}
			return name, nil
		case metering.RiskPromptInjection():
			if !meterExportEnabled {
				return "", nil
			}
			name := c.String("stripe-meter-event-name-risk-prompt-injection")
			if !stripeclient.IsConfigured(name) {
				return "", nil
			}
			return name, nil
		case metering.RiskPromptPolicy():
			if !meterExportEnabled {
				return "", nil
			}
			name := c.String("stripe-meter-event-name-risk-prompt-policy")
			if !stripeclient.IsConfigured(name) {
				return "", nil
			}
			return name, nil
		case metering.RiskCustomRules():
			if !meterExportEnabled {
				return "", nil
			}
			name := c.String("stripe-meter-event-name-risk-custom-rules")
			if !stripeclient.IsConfigured(name) {
				return "", nil
			}
			return name, nil
		case metering.RiskCLIDestructive():
			if !meterExportEnabled {
				return "", nil
			}
			name := c.String("stripe-meter-event-name-risk-cli-destructive")
			if !stripeclient.IsConfigured(name) {
				return "", nil
			}
			return name, nil
		case metering.RiskLLMAnalyzer():
			if !meterExportEnabled {
				return "", nil
			}
			name := c.String("stripe-meter-event-name-risk-llm-analyzer")
			if !stripeclient.IsConfigured(name) {
				return "", nil
			}
			return name, nil
		default:
			return "", errors.New("meter definition is not mapped to Stripe")
		}
	})
}

// workosClientOpts builds the ClientOpts threaded into every workos.NewClient
// call site below. Pulls the optional --workos-endpoint override (env:
// WORKOS_API_URL) so local dev can point both real-WorkOS callers at
// the dev-idp's WorkOS emulator without changing any wiring.
func workosClientOpts(c *cli.Context) workos.ClientOpts {
	return workos.ClientOpts{
		Endpoint:    c.String("workos-endpoint"),
		ClientID:    c.String("idp-client-id"),
		RetryConfig: nil,
	}
}

func newAccessRoleProvider(ctx context.Context, logger *slog.Logger, guardianPolicy *guardian.Policy, c *cli.Context) (access.RoleProvider, error) {
	idpClientSecret := c.String("idp-client-secret")

	// Local callers authenticate to dev-idp with its client secret; dev-idp owns
	// any upstream WorkOS API key needed by the selected backend.
	if c.String("environment") == "local" {
		opts := workosClientOpts(c)

		if opts.Endpoint != "" && idpClientSecret != "" && idpClientSecret != "unset" {
			logger.InfoContext(ctx, "using dev-idp WorkOS emulator as access role provider")
			return workos.NewClient(guardianPolicy, idpClientSecret, opts), nil
		}
		logger.WarnContext(ctx, "using stub access role provider: WorkOS not configured")
		return workos.NewStubClient(), nil
	}

	switch {
	case idpClientSecret != "" && idpClientSecret != "unset":
		return workos.NewClient(guardianPolicy, idpClientSecret, workosClientOpts(c)), nil
	default:
		return nil, errors.New("WorkOS API key not provided")
	}
}

// newAdminWorkOSOrganizationCreator builds the WorkOS surface the admin server
// uses to create organizations. With nothing configured it returns
// orgprovision.Unavailable, so the create-organization endpoint reports that the
// deployment cannot do this rather than inventing a local-only organization.
//
// It never fails. A missing key degrades one endpoint, and taking the admin
// server down over it would take login, the organizations list, the detail page
// and every update endpoint with it. The condition is logged at Error on
// startup, which is what makes it visible before an operator goes looking.
func newAdminWorkOSOrganizationCreator(ctx context.Context, logger *slog.Logger, guardianPolicy *guardian.Policy, c *cli.Context) orgprovision.WorkOSVerifiedDomainCreator {
	apiKey := c.String("workos-api-key")
	haveRealKey := apiKey != "" && apiKey != "unset"
	opts := workosClientOpts(c)
	idpClientSecret := c.String("idp-client-secret")

	switch {
	case c.String("environment") == "local" && opts.Endpoint != "" && idpClientSecret != "" && idpClientSecret != "unset":
		logger.InfoContext(ctx, "using dev-idp to create organizations")
		return workos.NewClient(guardianPolicy, idpClientSecret, opts)
	case haveRealKey:
		logger.InfoContext(ctx, "using real WorkOS API key to create organizations")
		return workos.NewClient(guardianPolicy, apiKey, opts)
	case c.String("environment") != "local":
		logger.ErrorContext(ctx, "organization creation is unavailable: no WorkOS API key configured")
		return orgprovision.Unavailable{}
	case opts.Endpoint != "":
		logger.ErrorContext(ctx, "organization creation is unavailable: no dev-idp client secret configured")
		return orgprovision.Unavailable{}
	default:
		logger.WarnContext(ctx, "organization creation is unavailable: WorkOS not configured")
		return orgprovision.Unavailable{}
	}
}

// newAdminOpenRouter builds the OpenRouter client used for usage reads and
// trial re-arm operations. A misconfigured federation is an error.
//
// The nil arguments are a billing tracker and a key refresher, neither reached.
func newAdminOpenRouter(
	ctx context.Context,
	logger *slog.Logger,
	tracerProvider trace.TracerProvider,
	guardianPolicy *guardian.Policy,
	db *pgxpool.Pool,
	redisClient *redis.Client,
	c *cli.Context,
	staffOrg staff.Organization,
) (admin.AdminOpenRouter, error) {
	env := c.String("environment")
	if env == "local" {
		return openrouter.NewDevelopment(c.String("openrouter-dev-key")), nil
	}

	openRouterFederation, err := newOpenRouterFederation(c, logger, guardianPolicy, openrouter.EndpointsFor(PullPartition(ctx)))
	if err != nil {
		// A misconfigured federation is a deploy error, as it is for every
		// other process: refuse to start rather than look healthy.
		return nil, err
	}

	return openrouter.New(
		logger,
		tracerProvider,
		guardianPolicy,
		db,
		env,
		PullPartition(ctx),
		productfeatures.NewClient(logger, tracerProvider, db, redisClient),
		nil,
		staffOrg,
		openRouterFederation,
	), nil
}

func newWorkOSClient(guardianPolicy *guardian.Policy, c *cli.Context) (client *workos.Client, workosAvailable bool, err error) {
	env := c.String("environment")
	credential := c.String("idp-client-secret")

	haveCredential := credential != "" && credential != "unset"
	if env != "local" && !haveCredential {
		return nil, false, errors.New("WorkOS API key not provided")
	}

	available := haveCredential
	if env == "local" {
		available = c.String("devidp-backend") == "workos"
	}
	return workos.NewClient(guardianPolicy, credential, workosClientOpts(c)), available, nil
}

// newIDPUserManagementClient creates a WorkOS user-management SDK client
// scoped to the IDP application key. Returns nil when the key is unset, which
// is both an empty value and the "unset" sentinel mise defaults it to — a
// checkout that never configured a key would otherwise look configured.
// Under the local backend any other non-empty string works, because the
// dev-idp endpoint accepts whatever key it is handed.
func newIDPUserManagementClient(guardianPolicy *guardian.Policy, apiKey string, c *cli.Context) *usermanagement.Client {
	if apiKey == "" || apiKey == "unset" {
		return nil
	}

	retryCfg := guardian.DefaultRetryConfig()
	retryCfg.WaitMax = 10 * time.Second

	um := usermanagement.NewClient(apiKey)
	um.HTTPClient = guardianPolicy.PooledClient(guardian.WithRetryConfig(retryCfg))
	if ep := c.String("workos-endpoint"); ep != "" {
		um.Endpoint = ep
	}
	return um
}

func newWorkOSWebhooksClient(c *cli.Context) *webhooks.Client {
	secret := c.String("workos-webhook-secret")
	if secret == "" {
		return nil
	}
	return webhooks.NewClient(secret)
}

func newTigrisStore(ctx context.Context, c *cli.Context, logger *slog.Logger) (*assets.TigrisStore, func(context.Context) error, error) {
	nilShutdown := noopShutdown

	switch provider := c.String("functions-provider"); provider {
	case functions.ProviderDisabled:
		warnIgnoredFunctionsFlags(ctx, c, logger, "functions-tigris-bucket-uri", "functions-tigris-key", "functions-tigris-secret")
		return nil, nilShutdown, nil
	case functions.ProviderLocal:
		if err := requireLocalFunctionsEnvironment(c); err != nil {
			return nil, nilShutdown, err
		}

		tmpDir, err := os.MkdirTemp("", "gram-tigris-")
		if err != nil {
			return nil, nilShutdown, fmt.Errorf("create temp dir for mock tigris store: %w", err)
		}

		root, err := os.OpenRoot(tmpDir)
		if err != nil {
			return nil, nilShutdown, fmt.Errorf("open temp dir for mock tigris store: %w", err)
		}

		shutdown := func(ctx context.Context) error {
			if err := root.Close(); err != nil {
				return fmt.Errorf("close temp dir for mock tigris store: %w", err)
			}
			if err := os.RemoveAll(tmpDir); err != nil {
				return fmt.Errorf("remove temp dir for mock tigris store: %w", err)
			}
			return nil
		}

		store := assets.NewFSBlobStore(logger, root)

		return assets.NewTigrisStore(store), shutdown, nil
	case functions.ProviderFlyIO:
		tigrisBucketURI := c.String("functions-tigris-bucket-uri")
		tigrisKey := c.String("functions-tigris-key")
		tigrisSecret := c.String("functions-tigris-secret")

		if err := inv.Check(
			"tigris flags",
			"tigris bucket uri must be set", tigrisBucketURI != "",
			"tigris key must be set", tigrisKey != "",
			"tigris secret must be set", tigrisSecret != "",
		); err != nil {
			return nil, nilShutdown, fmt.Errorf("invalid configuration for tigris: %w", err)
		}

		store, err := assets.NewS3BlobStore(ctx, logger, tigrisBucketURI, assets.S3BlobStoreOptions{
			BaseEndpoint: "https://t3.storage.dev",
			Region:       "auto",
			UsePathStyle: false,
			AccessKey:    tigrisKey,
			AccessSecret: tigrisSecret,
		})
		if err != nil {
			return nil, nil, fmt.Errorf("create tigris blob store: %w", err)
		}

		return assets.NewTigrisStore(store), nilShutdown, nil
	default:
		return nil, nilShutdown, fmt.Errorf("unrecognized functions provider: %s", provider)
	}
}

func newFunctionOrchestrator(
	c *cli.Context,
	logger *slog.Logger,
	tracerProvider trace.TracerProvider,
	guardianPolicy *guardian.Policy,
	db *pgxpool.Pool,
	assetStore assets.BlobStore,
	tigrisStore *assets.TigrisStore,
	runnerKeys *runnerkeys.Keys,
) (functions.Orchestrator, func(context.Context) error, error) {
	nilShutdown := noopShutdown

	switch provider := c.String("functions-provider"); provider {
	case functions.ProviderDisabled:
		warnIgnoredFunctionsFlags(c.Context, c, logger, "functions-flyio-api-token", "functions-flyio-org")
		return functions.Disabled{}, nilShutdown, nil
	case functions.ProviderLocal:
		if err := requireLocalFunctionsEnvironment(c); err != nil {
			return nil, nilShutdown, err
		}

		codeRootDir := filepath.Clean(c.String("functions-local-runner-root"))
		if codeRootDir == "" {
			return nil, nilShutdown, fmt.Errorf("--functions-local-runner-root must be set in local environment")
		}

		if err := os.MkdirAll(codeRootDir, 0o750); err != nil && !errors.Is(err, fs.ErrExist) {
			return nil, nilShutdown, fmt.Errorf("create local functions root directory: %w", err)
		}

		surl := c.String("server-url")
		serverURL, err := url.Parse(surl)
		if err != nil {
			return nil, nilShutdown, fmt.Errorf("parse server url for local functions provider: %w", err)
		}

		return functions.NewLocalRunner(logger, tracerProvider, codeRootDir, serverURL, assetStore), nilShutdown, nil
	case functions.ProviderFlyIO:
		surl := c.String("server-url")
		tokenstr := c.String("functions-flyio-api-token")
		ociImage := c.String("functions-runner-oci-image")
		defaultOrg := c.String("functions-flyio-org")
		defaultRegion := c.String("functions-flyio-region")

		if err := inv.Check(
			"flyio flags",
			"server url must be set", surl != "",
			"token must be set", tokenstr != "",
			"oci image must be set", ociImage != "",
			"default org must be set", defaultOrg != "",
			"default region must be set", defaultRegion != "",
		); err != nil {
			return nil, nilShutdown, fmt.Errorf("invalid configuration for functions: %w", err)
		}

		serverURL, err := url.Parse(surl)
		if err != nil {
			return nil, nilShutdown, fmt.Errorf("invalid server url: %w", err)
		}

		tpl := fmt.Sprintf("%s:{{.Version}}-{{.Runtime.OCITag}}", ociImage)
		imgSelector, err := functions.NewTemplateImageSelector(tpl)
		if err != nil {
			return nil, nilShutdown, fmt.Errorf("create functions image selector: %w", err)
		}

		return functions.NewFlyRunner(
			logger,
			tracerProvider,
			guardianPolicy,
			serverURL,
			db,
			assetStore,
			tigrisStore,
			imgSelector,
			runnerKeys,
			functions.FlyRunnerOptions{
				ServiceName:        "gram",
				ServiceVersion:     GitSHA,
				FlyTokens:          tokens.Parse(tokenstr),
				DefaultFlyOrg:      defaultOrg,
				DefaultFlyRegion:   defaultRegion,
				FlyAPIURL:          "", // use default
				FlyMachinesBaseURL: "", // use default
			},
		), nilShutdown, nil
	default:
		return nil, nilShutdown, fmt.Errorf("unrecognized functions provider: %s", provider)
	}
}

func newFeatureChecker(logger *slog.Logger, pf *productfeatures.Client, feat productfeatures.Feature) telemetry.FeatureChecker {
	return func(ctx context.Context, orgID string) (bool, error) {
		isEnabled, err := pf.IsFeatureEnabled(ctx, orgID, feat)
		if err != nil {
			logger.ErrorContext(ctx, "error checking if feature is enabled",
				attr.SlogError(err),
				attr.SlogOrganizationSlug(orgID),
				attr.SlogProductFeatureName(string(feat)),
			)
			return false, fmt.Errorf("error checking if %s feature is enabled: %w", feat, err)
		}
		return isEnabled, nil
	}
}

func newTelemetryLogger(
	ctx context.Context,
	logger *slog.Logger,
	tracerProvider trace.TracerProvider,
	meterProvider metric.MeterProvider,
	db *pgxpool.Pool,
	cacheImpl cache.Cache,
	chDB clickhouse.Conn,
	logsEnabled telemetry.FeatureChecker,
	toolIOLogsEnabled telemetry.FeatureChecker,
	logPublisher *telemetry.LogPublisher,
) (*telemetry.Logger, func(context.Context) error) {
	// #nosec G118 -- this context must be tied to the lifetime of the
	// application and not cancelled coming out of this function.
	shutdownCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	shutdown := func(context.Context) error {
		cancel()
		return nil
	}

	users := telemetry.NewUserInfoResolver(logger, db, cacheImpl)

	return telemetry.NewLogger(shutdownCtx, logger, tracerProvider, meterProvider, chDB, logsEnabled, toolIOLogsEnabled, users, logPublisher), shutdown
}

func newTriggersApp(
	logger *slog.Logger,
	db *pgxpool.Pool,
	enc *encryption.Client,
	temporalEnv *temporal.Environment,
	telemetryLogger *telemetry.Logger,
	auditLogger *audit.Logger,
	serverURL *url.URL,
	siteURL *url.URL,
	platformHosts map[string]string,
	slackClient *slack_client.SlackClient,
	cacheImpl cache.Cache,
	identities *assistantidentity.Service,
	rateLimitStore ratelimit.Store,
	meterProvider metric.MeterProvider,
) *bgtriggers.App {
	envEntries := environments.NewEnvironmentEntries(logger, db, enc, nil)
	app := bgtriggers.NewApp(
		logger,
		db,
		temporalEnv,
		envEntries,
		bgtriggers.NewTriggerDeliveryLogger(func(ctx context.Context, entry bgtriggers.TriggerDeliveryLog) {
			if telemetryLogger == nil {
				return
			}

			entry.Attributes[attr.EventSourceKey] = string(telemetry.EventSourceTrigger)
			telemetryLogger.Log(ctx, telemetry.LogParams{
				Timestamp: entry.Timestamp,
				ToolInfo: telemetry.ToolInfo{
					ID:             entry.Instance.ID.String(),
					URN:            urn.NewTriggerInstance(entry.Instance.ID).String(),
					Name:           "trigger:" + entry.Instance.DefinitionSlug,
					ProjectID:      entry.Instance.ProjectID.String(),
					DeploymentID:   "",
					FunctionID:     nil,
					OrganizationID: entry.Instance.OrganizationID,
				},
				UserInfo:   telemetry.UserInfo{},
				Attributes: entry.Attributes,
			})
		}),
		auditLogger,
		serverURL,
		siteURL,
		platformHosts,
		slackClient,
		cacheImpl,
		identities,
		bgtriggers.NewNoopDispatcher(logger),
	)
	app.SetMSTeamsRateLimitStore(rateLimitStore, meterProvider)
	return app
}

// newAssistantIdentities binds assistant trigger workloads to the deployment's
// Speakeasy signing issuer, the same origin mcpauthz.New takes.
func newAssistantIdentities(c *cli.Context, auditLogger *audit.Logger) *assistantidentity.Service {
	issuerURL := c.String("authz-issuer-url")
	inv.Require("assistant identity issuer",
		"authz-issuer-url is a Speakeasy issuer origin", mcpauthz.ValidateIssuerOrigin(issuerURL, c.String("environment") == "local"),
	)
	return assistantidentity.New(issuerURL, auditLogger)
}

func newAuditLogger() *audit.Logger {
	return audit.NewLogger()
}

func newAdminOIDCClient(ctx context.Context, c *cli.Context, tracerProvider trace.TracerProvider, guardianPolicy *guardian.Policy, serverURL *url.URL) (*admin.OIDCClient, error) {
	rawHDs := c.StringSlice("admin-allowed-hds")
	adminAllowedHDs := []string{}
	for _, hd := range rawHDs {
		trimmed := strings.TrimSpace(hd)
		if trimmed != "" {
			adminAllowedHDs = append(adminAllowedHDs, trimmed)
		}
	}

	if c.String("environment") == "local" {
		policy, err := guardian.NewUnsafePolicy(tracerProvider, []string{})
		if err != nil {
			return nil, fmt.Errorf("create unsafe guarding policy: %w", err)
		}

		emulatorBase, err := url.Parse(c.String("admin-oidc-emulator-url"))
		if err != nil {
			return nil, fmt.Errorf("parse admin oidc emulator url: %w", err)
		}

		provider, err := oidc.NewProvider(ctx, emulatorBase.String())
		if err != nil {
			return nil, fmt.Errorf("create oidc provider for admin oidc emulator: %w", err)
		}

		return admin.NewOIDCClient(admin.OIDCClientOptions{
			HTTPClient:   policy.PooledClient(),
			Provider:     provider,
			ClientID:     c.String("admin-oidc-client-id"),
			ClientSecret: c.String("admin-oidc-client-secret"),
			RedirectURL:  serverURL.JoinPath("/admin/auth.callback").String(),
			AllowedHDs:   adminAllowedHDs,
		}), nil
	} else {
		provider, err := oidc.NewProvider(ctx, "https://accounts.google.com")
		if err != nil {
			return nil, fmt.Errorf("create oidc provider for google: %w", err)
		}
		return admin.NewOIDCClient(admin.OIDCClientOptions{
			HTTPClient:   guardianPolicy.PooledClient(),
			Provider:     provider,
			ClientID:     c.String("admin-oidc-client-id"),
			ClientSecret: c.String("admin-oidc-client-secret"),
			RedirectURL:  serverURL.JoinPath("/admin/auth.callback").String(),
			AllowedHDs:   adminAllowedHDs,
		}), nil
	}
}

func newSvixClient(c *cli.Context, logger *slog.Logger, guardianPolicy *guardian.Policy) (*svix.Svix, func(context.Context) error, error) {
	var svixAPIURL *url.URL
	shutdownFunc := noopShutdown
	hasAPIKey := c.String("svix-api-key") != "" && c.String("svix-api-key") != "unset"
	if c.String("environment") == "local" && !hasAPIKey {
		logger.InfoContext(c.Context, "no svix api key provided in local environment, using stub svix server")
		svixServer := sv.NewStubServer(logger)
		u, err := url.Parse(svixServer.URL)
		if err != nil {
			return nil, nil, fmt.Errorf("parse svix stub server url: %w", err)
		}

		svixAPIURL = u
		shutdownFunc = func(ctx context.Context) error {
			svixServer.Close()
			return nil
		}
	}

	svixClient, err := svix.New(
		c.String("svix-api-key"),
		&svix.SvixOptions{
			HTTPClient:       guardianPolicy.PooledClient(),
			Debug:            false,
			ServerUrl:        svixAPIURL,
			TransportWrapper: nil,
			RetrySchedule:    nil,
		},
	)
	if err != nil {
		return nil, shutdownFunc, fmt.Errorf("create svix client: %w", err)
	}

	return svixClient, shutdownFunc, nil
}

type pubSubBroker interface {
	gcp.PublisherBroker
	gcp.SubscriberBroker
	storage.Broker
}

func newLakeStorage(ctx context.Context, logger *slog.Logger, c *cli.Context) (storage.Store, map[string]string, func(context.Context) error, error) {
	buckets, err := storage.ParseBucketMapping(c.String("storage-buckets"))
	if err != nil {
		return nil, nil, noopShutdown, fmt.Errorf("parse storage bucket mapping: %w", err)
	}

	if c.String("environment") == "local" {
		if buckets["lake"] == "" {
			buckets["lake"] = "lake"
		}

		store, err := lake.NewFilesystemStore(ctx, logger, c.String("lake-directory"))
		if err != nil {
			return nil, nil, noopShutdown, fmt.Errorf("create filesystem lake: %w", err)
		}

		return store, buckets, func(context.Context) error { return store.Close() }, nil
	}

	// Preview environments emulate Pub/Sub and map no lake bucket. They have no
	// persistent disk either, so the lake is disabled rather than faked: a nil
	// store tells the caller not to start the lake consumer.
	if buckets["lake"] == "" && c.String("pubsub-emulator-host") != "" {
		logger.WarnContext(ctx, "lake disabled: Pub/Sub is emulated and no lake bucket is mapped")
		return nil, buckets, noopShutdown, nil
	}

	if buckets["lake"] == "" {
		return nil, nil, noopShutdown, errors.New("storage bucket mapping for lake is required")
	}

	client, err := cloudstorage.NewClient(ctx)
	if err != nil {
		return nil, nil, noopShutdown, fmt.Errorf("create lake GCS client: %w", err)
	}

	return &storage.GCSStore{Client: client}, buckets, func(context.Context) error { return client.Close() }, nil
}

func newPubSubClient(ctx context.Context, c *cli.Context, logger *slog.Logger) (*pubsub.Client, pubSubBroker, func(ctx context.Context) error, error) {
	var emulated bool
	var projectID string
	opts := []option.ClientOption{option.WithLogger(logger.With(attr.SlogComponent("gcp-pubsub-client")))}
	switch {
	case c.String("pubsub-emulator-host") != "":
		emulated = true
		// The emulator speaks plaintext gRPC, so we must use insecure transport
		// credentials. The pubsub library only injects these automatically when
		// the PUBSUB_EMULATOR_HOST env var is set; supplying the host via the CLI
		// flag alone would otherwise default to TLS and fail the handshake.
		opts = append(opts,
			option.WithEndpoint(c.String("pubsub-emulator-host")),
			option.WithoutAuthentication(),
			option.WithGRPCDialOption(grpc.WithTransportCredentials(insecure.NewCredentials())),
		)
		projectID = conv.Default(c.String("gcp-project-id"), "my-project-id")
	default:
		projectID = conv.Default(c.String("gcp-project-id"), pubsub.DetectProjectID)
	}

	client, err := pubsub.NewClient(ctx, projectID, opts...)
	if err != nil {
		return nil, nil, noopShutdown, fmt.Errorf("failed to create pubsub client: %w", err)
	}

	var broker pubSubBroker
	if emulated {
		broker = gcp.NewEmulatedPubSub(logger.With(attr.SlogComponent("gcp-emulated-pubsub-broker")), projectID, client, gen.Descriptors)
	} else {
		broker = gcp.NewPubSubBroker(logger.With(attr.SlogComponent("gcp-pubsub-broker")), client, gen.Descriptors)
	}

	return client, broker, func(context.Context) error { return client.Close() }, nil
}

type labelledStop struct {
	label string
	pub   interface {
		Stop(ctx context.Context) error
	}
}

func (l labelledStop) Stop(ctx context.Context) error {
	err := l.pub.Stop(ctx)
	if err != nil {
		return fmt.Errorf("stop publisher %s: %w", l.label, err)
	}
	return nil
}

func newPublishers(ctx context.Context, psbroker pubSubBroker) (*background.Publishers, func(ctx context.Context) error, error) {
	pubs := make([]interface {
		Stop(ctx context.Context) error
	}, 0, 1)

	presidioAnalysis, err := gcp.PubSubPublisherForMessage(ctx, psbroker, &riskv1.PresidioAnalysis{})
	if err != nil {
		return nil, noopShutdown, fmt.Errorf("failed to create pubsub publisher for presidio analysis: %w", err)
	}
	pubs = append(pubs, labelledStop{label: "presidioAnalysis", pub: presidioAnalysis})

	gitleaksAnalysis, err := gcp.PubSubPublisherForMessage(ctx, psbroker, &riskv1.GitleaksAnalysis{})
	if err != nil {
		return nil, noopShutdown, fmt.Errorf("failed to create pubsub publisher for gitleaks analysis: %w", err)
	}
	pubs = append(pubs, labelledStop{label: "gitleaksAnalysis", pub: gitleaksAnalysis})

	promptInjectionAnalysis, err := gcp.PubSubPublisherForMessage(ctx, psbroker, &riskv1.PromptInjectionAnalysis{})
	if err != nil {
		return nil, noopShutdown, fmt.Errorf("failed to create pubsub publisher for prompt injection analysis: %w", err)
	}
	pubs = append(pubs, labelledStop{label: "promptInjectionAnalysis", pub: promptInjectionAnalysis})

	promptPolicyAnalysis, err := gcp.PubSubPublisherForMessage(ctx, psbroker, &riskv1.PromptPolicyAnalysis{})
	if err != nil {
		return nil, noopShutdown, fmt.Errorf("failed to create pubsub publisher for prompt policy analysis: %w", err)
	}
	pubs = append(pubs, labelledStop{label: "promptPolicyAnalysis", pub: promptPolicyAnalysis})

	customRulesAnalysis, err := gcp.PubSubPublisherForMessage(ctx, psbroker, &riskv1.CustomRulesAnalysis{})
	if err != nil {
		return nil, noopShutdown, fmt.Errorf("failed to create pubsub publisher for custom rules analysis: %w", err)
	}
	pubs = append(pubs, labelledStop{label: "customRulesAnalysis", pub: customRulesAnalysis})

	llmAnalysis, err := gcp.PubSubPublisherForMessage(ctx, psbroker, &riskv1.LLMAnalysis{})
	if err != nil {
		return nil, noopShutdown, fmt.Errorf("failed to create pubsub publisher for llm analysis: %w", err)
	}
	pubs = append(pubs, labelledStop{label: "llmAnalysis", pub: llmAnalysis})

	toolCallAnalysis, err := gcp.PubSubPublisherForMessage(ctx, psbroker, &riskv1.ToolCallAnalysis{})
	if err != nil {
		return nil, noopShutdown, fmt.Errorf("failed to create pubsub publisher for tool call analysis: %w", err)
	}
	pubs = append(pubs, labelledStop{label: "toolCallAnalysis", pub: toolCallAnalysis})

	accountIdentityAnalysis, err := gcp.PubSubPublisherForMessage(ctx, psbroker, &riskv1.AccountIdentityAnalysis{})
	if err != nil {
		return nil, noopShutdown, fmt.Errorf("failed to create pubsub publisher for account identity analysis: %w", err)
	}
	pubs = append(pubs, labelledStop{label: "accountIdentityAnalysis", pub: accountIdentityAnalysis})

	riskFindings, err := gcp.PubSubPublisherForMessage(ctx, psbroker, &riskv1.Finding{})
	if err != nil {
		return nil, noopShutdown, fmt.Errorf("failed to create pubsub publisher for risk findings: %w", err)
	}
	pubs = append(pubs, labelledStop{label: "riskFindings", pub: riskFindings})

	// Request-path telemetry and meter publishing must stay bounded during a
	// Pub/Sub outage: cap how long a publish may take and fail fast at enqueue
	// once the buffer fills instead of buffering unboundedly.
	telemetryPublishSettings := pubsub.DefaultPublishSettings
	telemetryPublishSettings.Timeout = 10 * time.Second
	telemetryPublishSettings.FlowControlSettings.MaxOutstandingMessages = 10_000
	telemetryPublishSettings.FlowControlSettings.MaxOutstandingBytes = 128 * 1024 * 1024
	telemetryPublishSettings.FlowControlSettings.LimitExceededBehavior = pubsub.FlowControlSignalError

	telemetryLogs, err := gcp.PubSubPublisherForMessage(ctx, psbroker, &telemetryv1.LogRecord{},
		gcp.WithPubSubPublishSettings(&telemetryPublishSettings),
	)
	if err != nil {
		return nil, noopShutdown, fmt.Errorf("failed to create pubsub publisher for telemetry logs: %w", err)
	}
	pubs = append(pubs, labelledStop{label: "telemetryLogs", pub: telemetryLogs})

	meterReadings, err := gcp.PubSubPublisherForMessage(ctx, psbroker, &meteringv1.MeterReading{},
		gcp.WithPubSubPublishSettings(&telemetryPublishSettings),
	)
	if err != nil {
		return nil, noopShutdown, fmt.Errorf("failed to create pubsub publisher for meter readings: %w", err)
	}
	pubs = append(pubs, labelledStop{label: "meterReadings", pub: meterReadings})

	intentPolicyAssessments, err := gcp.PubSubPublisherForMessage(ctx, psbroker, &intentpolicyv1.Assessment{},
		gcp.WithPubSubPublishSettings(&telemetryPublishSettings),
	)
	if err != nil {
		return nil, noopShutdown, fmt.Errorf("failed to create pubsub publisher for intent policy assessments: %w", err)
	}
	pubs = append(pubs, labelledStop{label: "intentPolicyAssessments", pub: intentPolicyAssessments})

	// OTLP ingest publishes on the request path and waits for the result before
	// answering the exporter. Bound buffering so Pub/Sub stalls reject exports
	// that clients can retry instead of holding requests open indefinitely.
	otelPublishSettings := pubsub.DefaultPublishSettings
	otelPublishSettings.Timeout = 10 * time.Second
	otelPublishSettings.FlowControlSettings.MaxOutstandingMessages = 10_000
	otelPublishSettings.FlowControlSettings.MaxOutstandingBytes = 128 * 1024 * 1024
	otelPublishSettings.FlowControlSettings.LimitExceededBehavior = pubsub.FlowControlSignalError

	otelLogs, err := gcp.PubSubPublisherForMessage(ctx, psbroker, &otelv1.InboundLogRecord{},
		gcp.WithPubSubPublishSettings(&otelPublishSettings),
	)
	if err != nil {
		return nil, noopShutdown, fmt.Errorf("failed to create pubsub publisher for otel logs: %w", err)
	}
	pubs = append(pubs, labelledStop{label: "otelLogs", pub: otelLogs})

	otelMetrics, err := gcp.PubSubPublisherForMessage(ctx, psbroker, &otelv1.InboundMetric{},
		gcp.WithPubSubPublishSettings(&otelPublishSettings),
	)
	if err != nil {
		return nil, noopShutdown, fmt.Errorf("failed to create pubsub publisher for otel metrics: %w", err)
	}
	pubs = append(pubs, labelledStop{label: "otelMetrics", pub: otelMetrics})

	otelSpans, err := gcp.PubSubPublisherForMessage(ctx, psbroker, &otelv1.InboundSpan{},
		gcp.WithPubSubPublishSettings(&otelPublishSettings),
	)
	if err != nil {
		return nil, noopShutdown, fmt.Errorf("failed to create pubsub publisher for otel spans: %w", err)
	}
	pubs = append(pubs, labelledStop{label: "otelSpans", pub: otelSpans})

	// The outbox drain runs inside a Temporal activity, so a Pub/Sub stall must
	// surface as a failed batch rather than as unbounded buffering behind an
	// activity that has already claimed its rows.
	outboxPublishSettings := pubsub.DefaultPublishSettings
	outboxPublishSettings.Timeout = 30 * time.Second
	outboxPublishSettings.FlowControlSettings.MaxOutstandingMessages = 10_000
	outboxPublishSettings.FlowControlSettings.MaxOutstandingBytes = 128 * 1024 * 1024
	outboxPublishSettings.FlowControlSettings.LimitExceededBehavior = pubsub.FlowControlSignalError

	// Registry consistency needs no boot-time assertion — the generated
	// registry imports every topic's Go package, so declared topics resolve by
	// construction. Broker reachability does: warming builds a publisher per
	// declared topic now, so a broker that cannot hand one back (a
	// misconfigured emulator, say) fails boot naming the topic instead of
	// dead-lettering outbox rows one retry budget at a time. On the emulator
	// this is also what reconciles the topics into existence.
	outboxPublisher := topics.NewMux(psbroker, &outboxPublishSettings)
	if err := outboxPublisher.Warm(ctx); err != nil {
		return nil, noopShutdown, fmt.Errorf("failed to warm outbox topic publishers: %w", err)
	}
	pubs = append(pubs, labelledStop{label: "outbox", pub: outboxPublisher})

	shutdown := func(ctx context.Context) error {
		var err error
		for _, pub := range pubs {
			if e := pub.Stop(ctx); e != nil && err == nil {
				err = errors.Join(err, e)
			}
		}
		return err
	}

	return &background.Publishers{
		Outbox:                  outboxPublisher,
		PresidioAnalysis:        presidioAnalysis,
		GitleaksAnalysis:        gitleaksAnalysis,
		PromptInjectionAnalysis: promptInjectionAnalysis,
		PromptPolicyAnalysis:    promptPolicyAnalysis,
		CustomRulesAnalysis:     customRulesAnalysis,
		LLMAnalysis:             llmAnalysis,
		ToolCallAnalysis:        toolCallAnalysis,
		AccountIdentityAnalysis: accountIdentityAnalysis,
		RiskFindings:            riskFindings,
		MeterReadings:           meterReadings,
		TelemetryLogs:           telemetryLogs,
		OTELLogs:                otelLogs,
		OTELMetrics:             otelMetrics,
		OTELSpans:               otelSpans,
		IntentPolicyAssessments: intentPolicyAssessments,
	}, shutdown, nil
}

// newGCPIdentity returns the GCP identity the services that reach a customer's
// cloud account authenticate through.
//
// Local development gets a stub. The real resolver screens every customer
// supplied service account against Speakeasy's own project, which requires Speakeasy to be
// running as a user managed service account. A developer machine authenticates
// with a personal Google login instead, so the screening cannot be evaluated and
// every credential and key write fails closed. Stubbing the resolver is what
// makes the feature exercisable locally at all.
func newGCPIdentity(ctx context.Context, logger *slog.Logger, c *cli.Context) *gcpauth.Identity {
	if c.String("environment") == "local" {
		logger.WarnContext(ctx, "using stub gcp identity resolver: local development cannot run as a service account")
		return gcpauth.NewIdentity(gcpauth.NewStubResolver())
	}

	return gcpauth.NewIdentity(gcpauth.NewResolver())
}

// defaultLocalSigningAlgorithm is what the local KMS stand-in signs with when
// nothing else is configured. RS256 because it is the algorithm every verifier
// implements, matching the default the key creation form offers.
const defaultLocalSigningAlgorithm = jose.RS256

// newKMSSigningClients returns the factory the external keys service builds a
// KMS client from.
//
// Local development gets an in-process signer rather than a real KMS client:
// there is no GCP project to reach, and the stub identity above cannot mint a
// token that would authenticate against one. The stand-in still generates a real
// key and produces real signatures, so the probe verifies them for real.
//
// The algorithm it signs with is configurable, and deliberately independent of
// what any key records. Reporting back whatever the caller expected would make
// the stand-in agree with Speakeasy by construction, and agreeing by construction is
// precisely what the verify probe exists to disprove: comparing the key's real
// algorithm against the recorded one is the check that catches a key pointed at
// the wrong row. Keeping the two independent is what leaves the mismatch outcome
// reachable locally, by recording a key with the other algorithm.
func newKMSSigningClients(ctx context.Context, logger *slog.Logger, c *cli.Context) (gcpkms.SigningClientFactory, error) {
	if c.String("environment") != "local" {
		return gcpkms.NewSigningClient, nil
	}

	alg, err := localKMSSigningAlgorithm(c)
	if err != nil {
		return nil, err
	}

	logger.WarnContext(ctx, fmt.Sprintf("using in-process kms signing client signing %s: local development has no cloud kms to reach", alg))

	client, err := newPersistentLocalKMSClient(alg)
	if err != nil {
		return nil, err
	}

	// Close is a no-op for the local client, so every caller can retain the
	// production ownership contract while server and worker reuse one key.
	return func(_ context.Context, _ oauth2.TokenSource) (gcpkms.SigningClient, error) {
		return client, nil
	}, nil
}

// localKMSSigningAlgorithm is the algorithm the local KMS stand-in is configured to sign with.
func localKMSSigningAlgorithm(c *cli.Context) (jose.SignatureAlgorithm, error) {
	configured := strings.TrimSpace(c.String("local-kms-signing-algorithm"))
	if configured == "" {
		return defaultLocalSigningAlgorithm, nil
	}
	parsed, err := gcpkms.ParseSignatureAlgorithm(configured)
	if err != nil {
		return "", fmt.Errorf("parse local kms signing algorithm: %w", err)
	}
	return parsed, nil
}

// newPersistentLocalKMSClient loads or mints the in-process signing key every local KMS stand-in shares.
func newPersistentLocalKMSClient(alg jose.SignatureAlgorithm) (*gcpkms.LocalSigningClient, error) {
	configDir, err := os.UserConfigDir()
	if err != nil {
		return nil, fmt.Errorf("resolve local kms signing key directory: %w", err)
	}
	keyName := strings.ToLower(string(alg)) + ".pem"
	keyPath := filepath.Join(configDir, "gram", "local-kms", keyName)
	if _, err := os.Stat(keyPath); errors.Is(err, fs.ErrNotExist) {
		cacheDir, err := os.UserCacheDir()
		if err != nil {
			return nil, fmt.Errorf("resolve previous local kms signing key cache: %w", err)
		}
		if err := os.MkdirAll(filepath.Dir(keyPath), 0o700); err != nil {
			return nil, fmt.Errorf("create local kms signing key directory: %w", err)
		}
		legacyPath := filepath.Join(cacheDir, "gram", "local-kms", keyName)
		if err := preserveLegacyLocalSigningKey(legacyPath, keyPath); err != nil {
			return nil, fmt.Errorf("preserve previous local kms signing key: %w", err)
		}
	} else if err != nil {
		return nil, fmt.Errorf("inspect local kms signing key: %w", err)
	}
	client, err := gcpkms.NewPersistentLocalSigningClient(
		alg,
		keyPath,
	)
	if err != nil {
		return nil, fmt.Errorf("load local kms signing key: %w", err)
	}

	return client, nil
}

// newIdentityProviderConnectionsProvisioner builds the provisioner, or nil when
// no signing credential is configured. Locally it provisions through the same
// in-process client kmsSigningClients hands the assertion signer, so a revoked
// key version is refused by both and the signing algorithm agrees; managed keys
// are RS256, so any other configured local algorithm leaves the feature off.
func newIdentityProviderConnectionsProvisioner(ctx context.Context, logger *slog.Logger, c *cli.Context, db *pgxpool.Pool, gcpIdentity *gcpauth.Identity, kmsSigningClients gcpkms.SigningClientFactory, auditLogger *audit.Logger, clientSecrets *clientsecrets.Secrets, serverURL *url.URL) (*identityproviderconnections.Provisioner, error) {
	rawCredentialID := strings.TrimSpace(c.String(identityProviderSigningCredentialIDFlag))
	if rawCredentialID == "" {
		logger.WarnContext(ctx, "identity provider connections are unavailable: no signing credential configured")
		return nil, nil
	}
	credentialID, err := uuid.Parse(rawCredentialID)
	if err != nil {
		return nil, fmt.Errorf("parse identity provider signing credential id: %w", err)
	}

	keyRing := strings.TrimSpace(c.String(identityProviderKMSKeyRingFlag))
	local := c.String("environment") == "local"
	if keyRing == "" {
		if !local {
			return nil, errors.New("identity provider kms key ring is required when a signing credential is configured")
		}
		keyRing = identityProviderKMSKeyRingLocalDefault
	}

	kmsClients := gcpkms.NewProvisioningClient
	if local {
		alg, err := localKMSSigningAlgorithm(c)
		if err != nil {
			return nil, err
		}
		if alg != identityproviderconnections.ManagedKeyAlgorithm {
			logger.WarnContext(ctx, fmt.Sprintf("identity provider connections are unavailable: local kms signs %s but managed keys are %s", alg, identityproviderconnections.ManagedKeyAlgorithm))
			return nil, nil
		}
		shared, err := kmsSigningClients(ctx, nil)
		if err != nil {
			return nil, fmt.Errorf("load local kms signing client: %w", err)
		}
		client, ok := shared.(gcpkms.ProvisioningClient)
		if !ok {
			return nil, fmt.Errorf("local kms signing client %T cannot provision keys", shared)
		}
		kmsClients = func(_ context.Context, _ oauth2.TokenSource) (gcpkms.ProvisioningClient, error) {
			return client, nil
		}
	}

	provisioner, err := identityproviderconnections.NewProvisioner(logger, db, gcpIdentity, kmsClients, auditLogger, clientSecrets, identityproviderconnections.Config{
		KeyRing:               keyRing,
		SigningCredentialID:   credentialID,
		SigningServiceAccount: strings.TrimSpace(c.String(identityProviderSigningServiceAccount)),
		ServerURL:             serverURL,
		AllowLoopbackIssuer:   c.String("environment") == "local",
	})
	if err != nil {
		return nil, fmt.Errorf("build identity provider connections provisioner: %w", err)
	}

	probeCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	if err := provisioner.ProbeSigningCredential(probeCtx); err != nil {
		logger.WarnContext(ctx, "identity provider connections signing credential is unusable; creates will fail until it is fixed", attr.SlogError(err))
	}
	return provisioner, nil
}

// preserveLegacyLocalSigningKey publishes a private copy without replacing a
// key another process has already installed. The source and destination may
// reside on different filesystems.
func preserveLegacyLocalSigningKey(sourcePath, targetPath string) error {
	source, err := os.Open(sourcePath) //nolint:gosec // the path is derived from the local user's cache directory.
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("open cached local kms signing key: %w", err)
	}
	defer o11y.NoLogDefer(func() error { return source.Close() })

	info, err := source.Stat()
	if err != nil {
		return fmt.Errorf("inspect cached local kms signing key: %w", err)
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0o077 != 0 {
		return errors.New("cached local kms signing key must be a regular file accessible only to its owner")
	}

	tmp, err := os.CreateTemp(filepath.Dir(targetPath), ".local-kms-*.tmp")
	if err != nil {
		return fmt.Errorf("create local kms signing key temporary file: %w", err)
	}
	defer o11y.NoLogDefer(func() error { return os.Remove(tmp.Name()) })
	if err := tmp.Chmod(0o600); err != nil {
		return errors.Join(fmt.Errorf("secure local kms signing key temporary file: %w", err), tmp.Close())
	}
	if _, err := io.Copy(tmp, source); err != nil {
		return errors.Join(fmt.Errorf("copy cached local kms signing key: %w", err), tmp.Close())
	}
	if err := tmp.Sync(); err != nil {
		return errors.Join(fmt.Errorf("sync local kms signing key temporary file: %w", err), tmp.Close())
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close local kms signing key temporary file: %w", err)
	}
	if err := os.Link(tmp.Name(), targetPath); err != nil && !errors.Is(err, fs.ErrExist) {
		return fmt.Errorf("publish cached local kms signing key: %w", err)
	}
	return nil
}

// newGrowthSignalsEmitter builds the emitter that reports notable moments to
// PostHog.
//
// It enriches against the read replica. The lookups are display names for an
// ops notification, not authority for anything, and a miss degrades the event
// by omitting a property rather than dropping it — so replication lag costs at
// most a missing slug on a very fresh row, which is not worth the primary's
// capacity.
func newGrowthSignalsEmitter(logger *slog.Logger, posthogClient *posthog.Posthog, replicaDB *pgxpool.Pool, siteURL *url.URL) *growthsignals.Emitter {
	return growthsignals.NewEmitter(logger, posthogClient, growthsignals.NewDatabaseEnricher(replicaDB), siteURL)
}

// newInternalSessionIssuerGate reports what each organization may do with its
// issuer, honoring the startup kill switch.
func newInternalSessionIssuerGate(c *cli.Context, db *pgxpool.Pool, featureFlags feature.Provider, provisioning bool) *internalsessionissuers.Gate {
	return internalsessionissuers.NewGate(db, featureFlags, internalsessionissuers.GateConfig{
		Provisioning:  provisioning,
		SigningPaused: c.Bool(internalSessionIssuerSigningPausedFlag),
	})
}

// internalSessionIssuerManager keeps a nil provisioner a nil interface.
func internalSessionIssuerManager(provisioner *identityproviderconnections.Provisioner) internalsessionissuers.Manager {
	if provisioner == nil {
		return nil
	}
	return provisioner
}

// enableIssuerKeyAutoActivation lets the key sweep finish routine rotations,
// approving each key with the same checks a signature passes.
func enableIssuerKeyAutoActivation(provisioner *identityproviderconnections.Provisioner, signer *internalsessionissuers.Signer) {
	if provisioner == nil {
		return
	}
	provisioner.SetEMAIssuerActivationCheck(signer.CheckActivation)
}

// issuerKeySweeper keeps a nil provisioner a nil interface.
func issuerKeySweeper(provisioner *identityproviderconnections.Provisioner) background.InternalSessionIssuerKeySweeper {
	if provisioner == nil {
		return nil
	}
	return provisioner
}

// newKMSEncryptionClients returns the symmetric KMS client factories. Locally
// both hand out one persistent in-process client, so data wrapped in one run
// stays readable in the next and the server and worker agree on keys. Disabling
// a key is per process locally: a key the worker's sweep disables stays usable
// in the server until it restarts. Database state still records the disable,
// so this only weakens the KMS half of the check in local development.
func newKMSEncryptionClients(ctx context.Context, logger *slog.Logger, c *cli.Context) (gcpkms.EncryptionClientFactory, gcpkms.EncryptionProvisioningClientFactory, error) {
	if c.String("environment") != "local" {
		return gcpkms.NewEncryptionClient, gcpkms.NewEncryptionProvisioningClient, nil
	}

	logger.WarnContext(ctx, "using in-process kms encryption client: local development has no cloud kms to reach")

	configDir, err := os.UserConfigDir()
	if err != nil {
		return nil, nil, fmt.Errorf("resolve local kms encryption key directory: %w", err)
	}
	client, err := gcpkms.NewPersistentLocalEncryptionClient(filepath.Join(configDir, "gram", "local-kms", "encryption.pem"))
	if err != nil {
		return nil, nil, fmt.Errorf("load local kms encryption key: %w", err)
	}

	return func(_ context.Context, _ oauth2.TokenSource) (gcpkms.EncryptionClient, error) {
			return client, nil
		}, func(_ context.Context, _ oauth2.TokenSource) (gcpkms.EncryptionProvisioningClient, error) {
			return client, nil
		}, nil
}

// orgEncryptionOptionalEnvironments are the only environments where a process
// may start without organization encryption configured. Everywhere else, every
// process that reads or writes organization-encrypted data requires it: a
// process without it cannot open data sealed under an organization key, so it
// fails at startup instead of at the first request. Listing the exemptions
// means a new or misspelled environment fails safe. Previews run with
// environment dev and opt out explicitly.
var orgEncryptionOptionalEnvironments = []string{"local", "test"}

// orgEncryptionDeps is a process's organization encryption. Service and
// Provisioner are nil when organization encryption is off; Transitions is
// always set, so consumers serve platform_key and fail closed otherwise.
type orgEncryptionDeps struct {
	// Service encrypts and decrypts organization data.
	Service *orgencryption.Service

	// Provisioner mints, switches and retires organization keys.
	Provisioner *orgencryption.Provisioner

	// Transitions reads each organization's transition state, which decides
	// whether a use case seals with the platform key or the organization's
	// key. It is set even when organization encryption is off: the process
	// then serves organizations in platform_key and fails closed for the rest.
	Transitions *orgencryption.Transitions

	// FirstWriteProvisioner creates an organization's key and data key
	// before its first OAuth write. Nil when organization encryption is off:
	// the process then fails closed for OAuth values.
	FirstWriteProvisioner *orgencryption.FirstWriteProvisioner
}

// newOrgEncryption builds the organization encryption service, provisioner
// and transition state. Service and Provisioner are nil when organization
// encryption is off, and it returns an error when organization encryption is
// misconfigured or required but not configured.
func newOrgEncryption(ctx context.Context, logger *slog.Logger, c *cli.Context, db *pgxpool.Pool, gcpIdentity *gcpauth.Identity, auditLogger *audit.Logger, meterProvider metric.MeterProvider) (orgEncryptionDeps, error) {
	environment := c.String("environment")
	rawCredentialID := strings.TrimSpace(c.String(orgEncryptionCredentialIDFlag))

	if c.Bool(orgEncryptionDisabledFlag) {
		if rawCredentialID != "" {
			return orgEncryptionDeps{}, errors.New("organization encryption is disabled but a platform credential is configured: unset GRAM_ORG_ENCRYPTION_DISABLED or GRAM_ORG_ENCRYPTION_CREDENTIAL_ID")
		}
		logger.WarnContext(ctx, "organization encryption is disabled by configuration")
		return orgEncryptionDeps{Service: nil, Provisioner: nil, Transitions: newOrgEncryptionTransitions(logger, db, auditLogger, nil), FirstWriteProvisioner: nil}, nil
	}

	if rawCredentialID == "" {
		if !slices.Contains(orgEncryptionOptionalEnvironments, environment) {
			return orgEncryptionDeps{}, fmt.Errorf("organization encryption is required in the %q environment: set GRAM_ORG_ENCRYPTION_CREDENTIAL_ID, or set GRAM_ORG_ENCRYPTION_DISABLED to run without it", environment)
		}
		logger.WarnContext(ctx, "organization encryption is unavailable: no platform credential configured")
		return orgEncryptionDeps{Service: nil, Provisioner: nil, Transitions: newOrgEncryptionTransitions(logger, db, auditLogger, nil), FirstWriteProvisioner: nil}, nil
	}

	keys, err := orgEncryptionKeyConfig(c)
	if err != nil {
		return orgEncryptionDeps{}, err
	}

	clients, provisioning, err := newKMSEncryptionClients(ctx, logger, c)
	if err != nil {
		return orgEncryptionDeps{}, err
	}

	service, err := orgencryption.NewService(logger, db, gcpIdentity, clients, keys)
	if err != nil {
		return orgEncryptionDeps{}, fmt.Errorf("build organization encryption service: %w", err)
	}

	provisioner, err := orgencryption.NewProvisioner(logger, db, gcpIdentity, clients, provisioning, auditLogger, service, orgencryption.ProvisionerConfig{
		Keys:                keys,
		SwitchGracePeriod:   c.Duration(orgEncryptionSwitchGracePeriodFlag),
		ManagedKeyRetention: c.Duration(orgEncryptionManagedKeyRetention),
	})
	if err != nil {
		return orgEncryptionDeps{}, fmt.Errorf("build organization encryption provisioner: %w", err)
	}

	transitions := newOrgEncryptionTransitions(logger, db, auditLogger, provisioner)

	logger.InfoContext(ctx, "organization encryption is enabled")

	return orgEncryptionDeps{
		Service:               service,
		Provisioner:           provisioner,
		Transitions:           transitions,
		FirstWriteProvisioner: orgencryption.NewFirstWriteProvisioner(logger, provisioner, transitions, meterProvider),
	}, nil
}

// orgEncryptionKeyConfig reads the configured platform credential and key
// ring. The caller has checked that a credential is configured.
func orgEncryptionKeyConfig(c *cli.Context) (orgencryption.KeyConfig, error) {
	credentialID, err := uuid.Parse(strings.TrimSpace(c.String(orgEncryptionCredentialIDFlag)))
	if err != nil {
		return orgencryption.KeyConfig{}, fmt.Errorf("parse organization encryption credential id: %w", err)
	}

	keyRing := strings.TrimSpace(c.String(orgEncryptionKMSKeyRingFlag))
	if keyRing == "" {
		if c.String("environment") != "local" {
			return orgencryption.KeyConfig{}, errors.New("organization encryption kms key ring is required when a credential is configured")
		}
		keyRing = orgEncryptionKMSKeyRingLocalDefault
	}

	return orgencryption.KeyConfig{
		KeyRing:                      keyRing,
		PlatformCredentialID:         credentialID,
		PlatformServiceAccount:       strings.TrimSpace(c.String(orgEncryptionServiceAccountFlag)),
		OpenManagedKeysAsOwnIdentity: false,
	}, nil
}

// newOrgEncryptionTransitions builds the process's transition state. A nil
// provisioner leaves the process able to read state but not change it.
func newOrgEncryptionTransitions(logger *slog.Logger, db *pgxpool.Pool, auditLogger *audit.Logger, provisioner *orgencryption.Provisioner) *orgencryption.Transitions {
	return orgencryption.NewTransitions(logger, db, auditLogger, provisioner, orgencryption.TransitionsConfig{ClearSettleDelay: 0})
}

// Cipher builds a cipher that seals and opens values moving from the platform
// key to organization keys, sharing the process's transition state cache. With
// organization encryption on, it creates an organization's key before its
// first OAuth write.
func (d orgEncryptionDeps) Cipher(logger *slog.Logger, platform *encryption.Client) *orgencryption.Cipher {
	cipher := orgencryption.NewCipher(logger, platform, d.Service, d.Transitions)
	if d.FirstWriteProvisioner == nil {
		return cipher
	}

	return cipher.WithFirstWriteProvisioner(d.FirstWriteProvisioner)
}

// ClientSecrets builds the seal and storage seam for outbound session client
// secrets over the process's organization encryption.
func (d orgEncryptionDeps) ClientSecrets(logger *slog.Logger, platform *encryption.Client) *clientsecrets.Secrets {
	return clientsecrets.New(logger, d.Cipher(logger, platform), platform)
}

// UpstreamTokens builds the stored outbound OAuth token seam over the
// process's organization encryption.
func (d orgEncryptionDeps) UpstreamTokens(logger *slog.Logger, platform *encryption.Client) *upstreamtokens.Tokens {
	return upstreamtokens.New(logger, d.Cipher(logger, platform))
}

// AIProviderKeys builds the seam for AI provider and model keys over the
// process's organization encryption. AI integration keys are only stored
// under organization keys: their first write creates the organization's key,
// and a process without organization encryption fails closed for them. Model
// provider and OpenRouter keys follow their ai-provider-keys transitions.
func (d orgEncryptionDeps) AIProviderKeys(logger *slog.Logger, platform *encryption.Client) *aiproviderkeys.Keys {
	keys := aiproviderkeys.New(logger, d.Cipher(logger, platform))
	if d.Provisioner == nil {
		return keys
	}

	return keys.WithProvisioner(d.Provisioner)
}

// MarketplaceTokens builds the plugin marketplace token seam over the
// process's organization encryption and transition state.
func (d orgEncryptionDeps) MarketplaceTokens(logger *slog.Logger, platform *encryption.Client) *marketplacetokens.Tokens {
	return marketplacetokens.New(logger, d.Cipher(logger, platform), platform)
}

// RunnerKeys builds the Speakeasy Functions runner key seam over the process's
// organization encryption and transition state.
func (d orgEncryptionDeps) RunnerKeys(logger *slog.Logger, platform *encryption.Client) *runnerkeys.Keys {
	return runnerkeys.New(logger, d.Cipher(logger, platform), platform)
}

// NetworkIngressCredentials builds the seal and storage seam for network
// ingress provider credentials over the process's organization encryption.
// They are only stored under organization keys: their first write creates the
// organization's key, and a process without organization encryption fails
// closed for them. It is nil without a platform key, which keeps the
// reconciler's missing-key gate and teardown without credentials working.
func (d orgEncryptionDeps) NetworkIngressCredentials(logger *slog.Logger, platform *encryption.Client) *ingresscredentials.Credentials {
	if platform == nil {
		return nil
	}
	return ingresscredentials.New(logger, d.Cipher(logger, platform))
}

// DeviceIntegrationCredentials builds the seal and storage seam for device
// integration credentials over the process's organization encryption and
// transition state.
func (d orgEncryptionDeps) DeviceIntegrationCredentials(logger *slog.Logger, platform *encryption.Client) *devicecredentials.Credentials {
	return devicecredentials.New(logger, d.Cipher(logger, platform))
}

// SlackDirectoryCredentials builds the seal and storage seam for Slack
// workspace token bundles over the process's organization encryption and
// transition state.
func (d orgEncryptionDeps) SlackDirectoryCredentials(logger *slog.Logger, platform *encryption.Client) *slackcredentials.Credentials {
	return slackcredentials.New(logger, d.Cipher(logger, platform))
}

// Migrator builds the background side of moving use cases to organization
// keys, with the copy stores of every value each use case holds.
// It is a nil interface when organization encryption is not configured: the
// backfill can neither seal nor open organization-key copies without it, and
// resuming a clear needs a provisioner.
func (d orgEncryptionDeps) Migrator(logger *slog.Logger, db *pgxpool.Pool, platform *encryption.Client, meterProvider metric.MeterProvider) (background.OrganizationEncryptionMigrator, error) {
	if d.Service == nil || d.Provisioner == nil {
		return nil, nil
	}

	runner := orgencryption.NewRunner(logger, db, d.Cipher(logger, platform), meterProvider)
	migrator, err := orgencryption.NewMigrator(logger, db, runner, d.Transitions, orgEncryptionUseCaseStores(db), meterProvider)
	if err != nil {
		return nil, fmt.Errorf("build organization encryption migrator: %w", err)
	}

	return migrator, nil
}

// orgEncryptionUseCaseStores lists every use case that moves from the platform
// key to organization keys, with the copy stores of every value it holds. The
// background migrator and the admin API share it, so both reach the same
// values.
func orgEncryptionUseCaseStores(db *pgxpool.Pool) []orgencryption.UseCaseStores {
	return []orgencryption.UseCaseStores{
		{UseCase: orgencryption.UseCaseSlackWorkspaceTokens, Stores: []orgencryption.CopyStore{slackcredentials.NewCopyStore(db)}},
		{UseCase: orgencryption.UseCaseDeviceIntegrationCredentials, Stores: []orgencryption.CopyStore{devicecredentials.NewCopyStore(db)}},
	}
}

// orgEncryptionCoverageStores lists the copy stores coverage counts
// platform-key copies through, and whether Speakeasy can move each use case.
// Every use case orgEncryptionUseCaseStores moves can be moved. Marketplace
// tokens and function runner keys have stores, but nothing moves them yet. Kept
// apart from orgEncryptionUseCaseStores so the migrator does not start acting
// on use cases it was not given.
func orgEncryptionCoverageStores(db *pgxpool.Pool) []orgencryption.CoverageStores {
	moved := orgEncryptionUseCaseStores(db)
	stores := make([]orgencryption.CoverageStores, 0, len(moved)+2)
	for _, entry := range moved {
		stores = append(stores, orgencryption.CoverageStores{UseCase: entry.UseCase, Stores: entry.Stores, Movable: true})
	}

	return append(stores,
		orgencryption.CoverageStores{UseCase: orgencryption.UseCaseMarketplaceTokens, Stores: []orgencryption.CopyStore{marketplacetokens.NewCopyStore(db)}, Movable: false},
		orgencryption.CoverageStores{UseCase: orgencryption.UseCaseFunctionRunnerKeys, Stores: []orgencryption.CopyStore{runnerkeys.NewCopyStore(db)}, Movable: false},
	)
}

// orgEncryptionSweeper keeps a nil provisioner a nil interface.
func orgEncryptionSweeper(provisioner *orgencryption.Provisioner) background.OrganizationEncryptionSweeper {
	if provisioner == nil {
		return nil
	}
	return provisioner
}

// newHookFleetMetrics returns nil when the gauges cannot be set up, which
// leaves their schedule off rather than failing worker startup. The query
// runs on the read replica; its reader needs SELECT on hook_install_summaries.
func newHookFleetMetrics(ctx context.Context, logger *slog.Logger, meterProvider metric.MeterProvider, db *pgxpool.Pool, chRead clickhouse.Conn) background.HookFleetMetricsEmitter {
	policy, err := plugins.HooksVersionPolicy()
	if err != nil {
		logger.ErrorContext(ctx, "hook fleet metrics disabled: hooks version policy", attr.SlogError(err))
		return nil
	}
	m, err := admin.NewHookFleetMetrics(logger, meterProvider, db, telemetry.NewHookFleet(chRead), policy)
	if err != nil {
		logger.ErrorContext(ctx, "hook fleet metrics disabled", attr.SlogError(err))
		return nil
	}
	return m
}
