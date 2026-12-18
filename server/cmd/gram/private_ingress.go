package gram

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"
	"github.com/speakeasy-api/gram/server/internal/control"
	"github.com/speakeasy-api/gram/server/internal/o11y"
	"github.com/urfave/cli/v2"
	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/metric"
	"go.temporal.io/sdk/client"
	goahttp "goa.design/goa/v3/http"

	meteringv1 "github.com/speakeasy-api/gram/infra/gen/gram/metering/v1"
	"github.com/speakeasy-api/gram/infra/pkg/gcp"
	"github.com/speakeasy-api/gram/server/internal/aivendors"
	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/mcp"
	"github.com/speakeasy-api/gram/server/internal/mcpmetadata"
	"github.com/speakeasy-api/gram/server/internal/metering"
	"github.com/speakeasy-api/gram/server/internal/middleware"
	"github.com/speakeasy-api/gram/server/internal/netingress"
)

type mcpServerRuntime struct {
	AICatalog *aivendors.Store
	MCP       *mcp.Service
	Metadata  *mcpmetadata.Service
}

type mcpServerRuntimeDependencies struct {
	AICatalog *aivendors.Store
	MCP       *mcp.Service
	Metadata  *mcpmetadata.Service
}

func buildMCPServerRuntime(deps mcpServerRuntimeDependencies) (*mcpServerRuntime, error) {
	if deps.AICatalog == nil || deps.MCP == nil || deps.Metadata == nil {
		return nil, errors.New("MCP server runtime dependencies are incomplete")
	}

	return &mcpServerRuntime{
		AICatalog: deps.AICatalog,
		MCP:       deps.MCP,
		Metadata:  deps.Metadata,
	}, nil
}

func newNetworkIngressServerCommand() *cli.Command {
	flags := privateIngressServerFlags()
	return &cli.Command{
		Name:  "network-ingress-server",
		Usage: "Start the dedicated private network ingress server",
		Flags: flags,
		Action: func(c *cli.Context) error {
			if err := validatePrivateServerConfig(
				c.Bool("network-ingress-enabled"),
				c.String("netingress-address"),
				c.String("netingress-tls-cert-file"),
				c.String("netingress-tls-key-file"),
				c.Bool("dev-single-process"),
			); err != nil {
				return err
			}
			if err := validatePrivateGatewayPrincipal(c.String("netingress-gateway-namespace"), c.String("netingress-gateway-service-account")); err != nil {
				return err
			}

			ctx, cancel := context.WithCancel(c.Context)
			defer cancel()
			logger := PullLogger(c.Context).With(
				attr.SlogComponent("network_ingress_server"),
				attr.SlogServiceName("gram-network-ingress-server"),
				attr.SlogServiceVersion(shortGitSHA()),
				attr.SlogServiceEnv(c.String("environment")),
			)
			o11y.PullAppInfo(ctx).Command = "network-ingress-server"
			slog.SetDefault(logger)
			shutdown, err := o11y.SetupOTelSDK(ctx, logger, o11y.SetupOTelSDKOptions{
				ServiceName: "gram-network-ingress-server", ServiceVersion: shortGitSHA(), GitSHA: GitSHA, Partition: PullPartition(ctx),
				EnableTracing: c.Bool("with-otel-tracing"), EnableMetrics: c.Bool("with-otel-metrics"),
			})
			if err != nil {
				return fmt.Errorf("setup private ingress telemetry: %w", err)
			}
			defer func() { _ = runShutdown(logger, ctx, []func(context.Context) error{shutdown}) }()
			deps, err := newPrivateIngressRuntime(ctx, c, logger)
			if err != nil {
				return err
			}
			defer func() {
				cancel()
				deps.Close(ctx)
			}()
			controlServer := control.Server{Address: c.String("control-address"), Logger: logger, EnableDebugEndpoints: c.Bool(controlDebugEndpointsFlag)}
			temporalHealth := []*o11y.NamedResource[client.Client]{}
			if deps.Temporal != nil {
				temporalHealth = append(temporalHealth, &o11y.NamedResource[client.Client]{Name: "default", Resource: deps.Temporal.Client()})
			}
			healthHandler := o11y.NewHealthCheckHandler(nil,
				[]*o11y.NamedResource[*pgxpool.Pool]{{Name: "default", Resource: deps.DB}},
				[]*o11y.NamedResource[*redis.Client]{{Name: "default", Resource: deps.Redis}}, temporalHealth)
			stopControl, err := controlServer.Start(ctx, privateIngressReadinessHandler(
				deps.TokenReviewer, c.String("netingress-readiness-token-file"), healthHandler))
			if err != nil {
				return fmt.Errorf("start private ingress control server: %w", err)
			}
			defer func() { _ = runShutdown(logger, ctx, []func(context.Context) error{stopControl}) }()
			return servePrivateIngress(ctx, privateIngressServerDependencies{
				Logger: logger, MeterProvider: otel.GetMeterProvider(), DB: deps.DB,
				TokenReviewer: deps.TokenReviewer, Runtime: deps.Runtime, MeterReadings: deps.MeterReadings,
				GatewayNamespace: c.String("netingress-gateway-namespace"), GatewayServiceAccount: c.String("netingress-gateway-service-account"),
			}, c.String("netingress-address"), c.String("netingress-tls-cert-file"), c.String("netingress-tls-key-file"))
		},
		Before: func(ctx *cli.Context) error {
			return loadConfigFromFile(ctx, flags)
		},
	}
}

func privateIngressServerFlags() []cli.Flag {
	flags := append(mcpRuntimeFlags(), transcriptShadowSeedFlag())
	return append(flags,
		riskFingerprintPepperFlag(),
		&cli.StringFlag{
			Name:    "netingress-address",
			Usage:   "Private network ingress HTTPS address; empty disables the listener",
			EnvVars: []string{"GRAM_NETINGRESS_ADDRESS"},
		},
		&cli.StringFlag{
			Name:    "netingress-tls-cert-file",
			Usage:   "TLS certificate file for the private network ingress listener",
			EnvVars: []string{"GRAM_NETINGRESS_TLS_CERT_FILE"},
		},
		&cli.StringFlag{
			Name:    "netingress-tls-key-file",
			Usage:   "TLS private key file for the private network ingress listener",
			EnvVars: []string{"GRAM_NETINGRESS_TLS_KEY_FILE"},
		},
		&cli.StringFlag{
			Name:    "netingress-readiness-token-file",
			Usage:   "Token the readiness probe reviews to confirm token review works; the pod's own service-account token in a cluster",
			Value:   "/var/run/secrets/kubernetes.io/serviceaccount/token",
			EnvVars: []string{"GRAM_NETINGRESS_READINESS_TOKEN_FILE"},
		},
		&cli.StringFlag{
			Name:    "netingress-local-token-key-file",
			Usage:   "Local development only: verify attestation tokens signed with this HMAC key instead of Kubernetes TokenReview",
			EnvVars: []string{"GRAM_NETINGRESS_LOCAL_TOKEN_KEY_FILE"},
		},
		&cli.StringFlag{
			Name:    "netingress-gateway-namespace",
			Usage:   "Namespace of the tailnet gateway service account, the only workload whose attestation is accepted",
			EnvVars: []string{"GRAM_NETINGRESS_GATEWAY_NAMESPACE"},
		},
		&cli.StringFlag{
			Name:    "netingress-gateway-service-account",
			Usage:   "Tailnet gateway service account, the only workload whose attestation is accepted",
			EnvVars: []string{"GRAM_NETINGRESS_GATEWAY_SERVICE_ACCOUNT"},
		},
	)
}

// validatePrivateGatewayPrincipal requires the tailnet gateway's identity: the
// gateway is the only workload that forwards private network traffic.
func validatePrivateGatewayPrincipal(namespace, serviceAccount string) error {
	if namespace == "" || serviceAccount == "" {
		return errors.New("private network ingress gateway namespace and service account are required")
	}
	return nil
}

func validatePrivateServerConfig(enabled bool, address, certFile, keyFile string, devSingleProcess bool) error {
	if !enabled {
		return errors.New("private network ingress runtime is disabled")
	}
	if address == "" {
		return errors.New("private network ingress address is required")
	}
	if certFile == "" || keyFile == "" {
		return errors.New("private network ingress TLS certificate and key are required")
	}
	if devSingleProcess {
		return errors.New("private network ingress server cannot run the general worker")
	}
	return nil
}

type privateIngressServerDependencies struct {
	Logger        *slog.Logger
	MeterProvider metric.MeterProvider
	DB            *pgxpool.Pool
	Runtime       *mcpServerRuntime

	// MeterReadings receives the MCP bandwidth readings for runtime exchanges
	// admitted through the private listener.
	MeterReadings gcp.Publisher[*meteringv1.MeterReading]

	// TokenReviewer verifies the attestation token on every private request.
	TokenReviewer netingress.TokenReviewer

	// GatewayNamespace and GatewayServiceAccount identify the tailnet gateway,
	// whose requests resolve their ingress by host. Both are required.
	GatewayNamespace      string
	GatewayServiceAccount string
}

func servePrivateIngress(
	ctx context.Context,
	deps privateIngressServerDependencies,
	address string,
	certFile string,
	keyFile string,
) error {
	if deps.TokenReviewer == nil {
		return errors.New("private network ingress listener requires an attestation token reviewer")
	}
	if deps.Runtime == nil {
		return errors.New("private network ingress listener requires an MCP server runtime")
	}
	if deps.MeterReadings == nil {
		return errors.New("private network ingress listener requires a meter readings publisher")
	}
	certificate, err := tls.LoadX509KeyPair(certFile, keyFile)
	if err != nil {
		return fmt.Errorf("load private network ingress TLS certificate: %w", err)
	}

	telemetry := netingress.NewTelemetry(deps.Logger, deps.MeterProvider)
	verifier := netingress.NewAttestationVerifier(
		deps.TokenReviewer,
		netingress.NewIngressLookup(deps.DB),
		netingress.DefaultTokenAudience,
		30*time.Second,
		telemetry,
	)
	if err := verifier.UseGatewayPrincipal(deps.GatewayNamespace, deps.GatewayServiceAccount); err != nil {
		return fmt.Errorf("configure tailnet gateway principal: %w", err)
	}
	mux := newPrivateIngressHandler(deps.Logger, telemetry, verifier, deps.MeterReadings, deps.Runtime.AICatalog, func(mux goahttp.Muxer) {
		mcp.AttachPrivate(mux, deps.Runtime.MCP, deps.Runtime.Metadata)
	})

	listener, err := net.Listen("tcp", address)
	if err != nil {
		return fmt.Errorf("listen for private network ingress: %w", err)
	}
	defer func() { _ = listener.Close() }()

	requestCtx, cancelRequests := context.WithCancelCause(ctx)
	defer cancelRequests(nil)
	server := &http.Server{
		Addr:              address,
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       620 * time.Second,
		TLSConfig: &tls.Config{
			MinVersion:   tls.VersionTLS12,
			Certificates: []tls.Certificate{certificate},
		},
		BaseContext: func(net.Listener) context.Context { return requestCtx },
	}

	sigctx, cancel := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer cancel()
	shutdownDone := make(chan struct{})
	go func() {
		defer close(shutdownDone)
		<-sigctx.Done()
		// Listen streams never finish on their own, so end them first and let
		// their clients reconnect to a replica that is still serving.
		deps.Runtime.MCP.StartDrain(requestInterruptAfter)
		drainHTTPServer(ctx, deps.Logger, server, cancelRequests, shutdownDrainTimeout, "failed to shutdown private network ingress listener")
	}()

	deps.Logger.InfoContext(ctx, "private network ingress listener started", attr.SlogServerAddress(listener.Addr().String()))
	serveErr := server.ServeTLS(listener, "", "")
	if serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
		cancel()
		<-shutdownDone
		return fmt.Errorf("serve private network ingress: %w", serveErr)
	}
	<-shutdownDone
	return nil
}

// newPrivateIngressHandler builds the private listener's middleware chain
// around the routes attach registers.
func newPrivateIngressHandler(
	logger *slog.Logger,
	telemetry *netingress.Telemetry,
	verifier netingress.WorkloadVerifier,
	meterReadings gcp.Publisher[*meteringv1.MeterReading],
	aiCatalog *aivendors.Store,
	attach func(goahttp.Muxer),
) goahttp.Muxer {
	mux := goahttp.NewMuxer()
	// Outermost, so rejected admissions and recovery's error pages get the
	// safe defaults too.
	mux.Use(middleware.SafeResponseHeaders)
	mux.Use(middleware.NetworkServingPolicyVersion)
	mux.Use(netingress.RouteGuard)
	mux.Use(middleware.DropInboundOTelBaggage)
	mux.Use(func(h http.Handler) http.Handler {
		return otelhttp.NewHandler(h, "http",
			otelhttp.WithServerName("gram-netingress"),
			otelhttp.WithPublicEndpointFn(func(*http.Request) bool { return true }),
		)
	})
	mux.Use(middleware.RouteLabelerMiddleware)
	mux.Use(middleware.MCPProtocolVersionTelemetry)
	mux.Use(middleware.NewHTTPLoggingMiddleware(logger))
	mux.Use(middleware.NewRecovery(logger))
	mux.Use(netingress.Middleware(
		verifier,
		netingress.IdentityParsers{netingress.ProviderTailscale: netingress.TailscaleIdentityParser{}},
		telemetry,
	))
	// Inside recovery and below netingress.Middleware, so panics and rejected
	// admissions are not billable and the request origin is set when readings
	// are attributed. Nothing outside this boundary consumes request bodies or
	// rewrites successful responses.
	mux.Use(metering.NewMCPBandwidthMiddleware(logger, meterReadings))
	mux.Use(middleware.SessionMiddleware)
	mux.Use(aiCatalog.Middleware)
	attach(mux)
	return mux
}
