package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"syscall"
	"time"

	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"

	"github.com/speakeasy-api/gram/functions/buildinfo"
	"github.com/speakeasy-api/gram/functions/internal/attr"
	"github.com/speakeasy-api/gram/functions/internal/auth"
	"github.com/speakeasy-api/gram/functions/internal/bootstrap"
	"github.com/speakeasy-api/gram/functions/internal/encryption"
	"github.com/speakeasy-api/gram/functions/internal/isolation"
	"github.com/speakeasy-api/gram/functions/internal/middleware"
	"github.com/speakeasy-api/gram/functions/internal/o11y"
	"github.com/speakeasy-api/gram/functions/internal/runner"
	"github.com/speakeasy-api/gram/functions/internal/svc"
	funcclient "github.com/speakeasy-api/gram/server/gen/functions"
	"github.com/speakeasy-api/gram/server/gen/http/functions/client"
	goahttp "goa.design/goa/v3/http"
)

var (
	language = flag.String("language", "javascript", "Programming language for the function. Can be 'javascript', 'typescript', or 'python'.")
	codePath = flag.String("codePath", "/data/code.zip", "Path to the code zip file")
	workDir  = flag.String("workDir", "/var/task", "Working directory for the application")
	addr     = flag.String("addr", ":8888", "Address to bind the HTTP server to")
	addrFile = flag.String("addr-file", "", "Optional file that receives the bound HTTP server address")
	version  = flag.Bool("version", false, "Print version information and exit")
	doinit   = flag.Bool("init", false, "Initialize the filesystem and exit")

	runnerUser   = flag.String("user", "", "When started as root, the user the runner switches to before serving")
	functionUser = flag.String("function-user", "", "When started as root, the user that function code runs as. Must differ from -user.")
)

type ToolCallRequest struct {
	ToolName    string            `json:"name"`
	Input       json.RawMessage   `json:"input"`
	Environment map[string]string `json:"environment,omitempty,omitzero"`
}

type runnerArgs struct {
	codePath string
	workDir  string
	language string
}

func main() {
	ctx := context.Background()

	pretty, _ := strconv.ParseBool(os.Getenv("GRAM_LOG_PRETTY"))
	ident, err := identityFromEnv()
	logger := enrichLogger(o11y.NewLogger(os.Stderr, o11y.LoggerOptions{
		Pretty:      pretty,
		DataDogAttr: false,
	}), ident)
	if err != nil {
		logger.ErrorContext(ctx, "invalid environment", attr.SlogError(err))
		os.Exit(1)
	}

	flag.CommandLine.SetOutput(os.Stderr)
	flag.Parse()
	if err := run(ctx, logger, ident); err != nil {
		logger.ErrorContext(ctx, "fatal error", attr.SlogError(err))
		os.Exit(1)
	}
}

func run(ctx context.Context, logger *slog.Logger, ident auth.RunnerIdentity) error {
	if *version {
		fmt.Printf("version: %s\ncommit: %s\ndate: %s\n",
			buildinfo.Version, buildinfo.Commit, buildinfo.Date)
		return nil
	}

	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)

	sigch := make(chan os.Signal, 1)
	signal.Notify(sigch, os.Interrupt, syscall.SIGTERM)
	go func() {
		<-sigch
		cancel(svc.ErrTerminated)
	}()

	o11y.SetupOTelSDK(ctx, logger)

	args, err := sanitizeArgs()
	if err != nil {
		return fmt.Errorf("invalid arguments: %w", err)
	}

	serverClient, err := newServerClient()
	if err != nil {
		return fmt.Errorf("create server client: %w", err)
	}

	// -init runs as root without the user flags, so the root-only checks wait
	// until serving; a non-root runner refuses the flags in both modes.
	if euid := os.Geteuid(); euid != 0 {
		if err := checkUserFlags(euid, *runnerUser, *functionUser); err != nil {
			return err
		}
	}

	if *doinit {
		logger.InfoContext(ctx, "initializing function runtime")
		if _, _, err := bootstrap.InitializeMachine(ctx, logger, bootstrap.InitializeMachineConfig{
			Ident:        ident,
			ServerClient: serverClient,
			Language:     args.language,
			CodePath:     args.codePath,
			WorkDir:      args.workDir,
		}); err != nil {
			return fmt.Errorf("initialize machine: %w", err)
		}
		if err := restrictMachineAPISocket(); err != nil {
			return fmt.Errorf("restrict machine API socket: %w", err)
		}
		logger.InfoContext(ctx, "initialized function runtime")
		return nil
	}

	fnUser, err := dropPrivileges(ctx, logger)
	if err != nil {
		return err
	}

	// Set after dropping privileges: a change of user resets the dumpable flag.
	if err := isolation.SetNonDumpable(); err != nil {
		return fmt.Errorf("set runner non-dumpable: %w", err)
	}

	cmd, cmdArgs, err := bootstrap.ResolveProgram(args.language, args.workDir)
	if err != nil {
		return fmt.Errorf("resolve program: %w", err)
	}

	enc, err := encryption.New(ident.AuthSecret.Reveal())
	if err != nil {
		return fmt.Errorf("create encryption client: %w", err)
	}

	// GRAM_FUNCTION_MAX_CONCURRENCY caps the number of concurrent executions and
	// is set by the server to match the Fly proxy hard concurrency limit. A
	// missing or invalid value disables in-runner limiting (unbounded), which
	// matches pre-limiter behavior.
	maxConcurrency := 0
	if raw := os.Getenv("GRAM_FUNCTION_MAX_CONCURRENCY"); raw != "" {
		parsed, parseErr := strconv.Atoi(raw)
		switch {
		case parseErr != nil:
			logger.ErrorContext(ctx, "invalid GRAM_FUNCTION_MAX_CONCURRENCY, disabling concurrency limit", attr.SlogError(parseErr))
		case parsed < 0:
			logger.ErrorContext(ctx, "negative GRAM_FUNCTION_MAX_CONCURRENCY, disabling concurrency limit", attr.SlogMaxConcurrency(parsed))
		default:
			maxConcurrency = parsed
		}
	}

	mux := http.NewServeMux()

	mux.Handle("GET /healthz", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	}))

	runner.NewService(logger, enc, args.workDir, cmd, cmdArgs, fnUser, maxConcurrency).Attach(mux)

	var handler http.Handler = mux
	handler = middleware.NewVersion(handler)
	handler = middleware.NewRecovery(logger, handler)
	handler = otelhttp.NewHandler(handler, "http.server")

	idle := svc.NewIdleTracker(time.Minute)
	srv := &http.Server{
		Addr:              *addr,
		Handler:           handler,
		ReadHeaderTimeout: 30 * time.Second,
		BaseContext: func(net.Listener) context.Context {
			return ctx
		},
		ConnState: idle.ConnState,
	}

	go func() {
		<-idle.Done()
		cancel(svc.ErrIdleServerTimeout)
	}()

	// #nosec G118 -- We want the shutdown context lifetime to be separate
	// from the main context to ensure that it is not immediately canceled
	// when the main context is canceled.
	go func() {
		<-ctx.Done()

		if cancellation, ok := errors.AsType[*svc.CancellationError](context.Cause(ctx)); ok {
			logger.ErrorContext(ctx, "shutting down", attr.SlogError(cancellation))
		} else {
			logger.InfoContext(ctx, "shutting down")
		}

		shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer shutdownCancel()
		if err := srv.Shutdown(shutdownCtx); err != nil {
			logger.ErrorContext(ctx, "shutdown error", attr.SlogError(err))
		}
	}()

	listener, err := net.Listen("tcp", *addr)
	if err != nil {
		return fmt.Errorf("listen: %w", err)
	}

	if *addrFile != "" {
		if err := os.WriteFile(*addrFile, []byte(listener.Addr().String()), 0600); err != nil {
			_ = listener.Close()
			return fmt.Errorf("write addr file: %w", err)
		}
	}

	logger.InfoContext(ctx, "starting server", attr.SlogServerAddress(listener.Addr().String()))
	err = srv.Serve(listener)
	if err != nil && !errors.Is(err, http.ErrServerClosed) {
		return fmt.Errorf("server error: %w", err)
	}

	return nil
}

// dropPrivileges settles which users the runner and function code run as.
//
// Started as root (the runner images), the runner switches to -user, keeps
// only the capabilities needed to start function code as -function-user, and
// returns that identity. Started as any other user (local development), it
// cannot switch users, so function code runs as the runner's own user and the
// returned identity is nil.
func dropPrivileges(ctx context.Context, logger *slog.Logger) (*isolation.Identity, error) {
	if os.Geteuid() != 0 {
		logger.InfoContext(ctx, "runner is not root; function code runs as the runner's user")
		return nil, nil
	}

	if err := checkUserFlags(0, *runnerUser, *functionUser); err != nil {
		return nil, err
	}

	runnerID, err := isolation.LookupUser(*runnerUser)
	if err != nil {
		return nil, fmt.Errorf("resolve runner user: %w", err)
	}
	fnID, err := isolation.LookupUser(*functionUser)
	if err != nil {
		return nil, fmt.Errorf("resolve function user: %w", err)
	}
	if err := checkIdentities(runnerID, fnID); err != nil {
		return nil, err
	}

	if err := isolation.DropRoot(runnerID, fnID.GID); err != nil {
		return nil, fmt.Errorf("drop root: %w", err)
	}

	logger.InfoContext(ctx, "function code runs as a separate user",
		attr.SlogFunctionUID(int(fnID.UID)),
	)

	return &fnID, nil
}

// checkUserFlags validates -user and -function-user against the user the
// runner started as. Only a runner started as root can switch users, and it
// must be told both users, which must differ.
func checkUserFlags(euid int, runner, function string) error {
	if euid != 0 {
		if runner != "" || function != "" {
			return fmt.Errorf("-user and -function-user need the runner to start as root")
		}
		return nil
	}

	if runner == "" || function == "" {
		return fmt.Errorf("refusing to run as root without -user and -function-user")
	}
	if runner == function {
		return fmt.Errorf("-user and -function-user must differ")
	}
	return nil
}

// checkIdentities refuses runner and function identities that are root or
// that share a uid or gid.
func checkIdentities(runner, function isolation.Identity) error {
	if runner.UID == 0 || runner.GID == 0 {
		return fmt.Errorf("runner user must not be root")
	}
	if function.UID == 0 || function.GID == 0 {
		return fmt.Errorf("function user must not be root")
	}
	if runner.UID == function.UID || runner.GID == function.GID {
		return fmt.Errorf("runner and function users must have different uids and gids")
	}
	return nil
}

// machineAPISocket is the Unix socket Fly provides inside each machine for
// the Machines API and OIDC tokens. The runner uses neither.
const machineAPISocket = "/.fly/api"

// restrictMachineAPISocket limits the machine API socket to root.
func restrictMachineAPISocket() error {
	return restrictSocket(machineAPISocket, 0, 0)
}

// restrictSocket makes the socket at path owned by uid and gid and accessible
// to that owner alone, following a symlink to the socket it points at. It is a
// no-op where nothing exists at the path, such as local development, and
// fails for anything other than a socket so a changed layout is noticed rather
// than left open.
func restrictSocket(path string, uid, gid int) error {
	info, err := os.Stat(path)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return nil
	case err != nil:
		return fmt.Errorf("stat %s: %w", path, err)
	case info.Mode().Type() != os.ModeSocket:
		return fmt.Errorf("%s is not a socket (mode %s)", path, info.Mode())
	}

	if err := os.Chown(path, uid, gid); err != nil {
		return fmt.Errorf("chown %s: %w", path, err)
	}
	if err := os.Chmod(path, os.ModeSocket|0600); err != nil {
		return fmt.Errorf("chmod %s: %w", path, err)
	}

	return nil
}

func sanitizeArgs() (*runnerArgs, error) {
	if language == nil || *language == "" {
		return nil, fmt.Errorf("language is required")
	}
	switch *language {
	case "javascript", "typescript", "python":
	default:
		return nil, fmt.Errorf("unsupported language: %s", *language)
	}

	if codePath == nil || *codePath == "" {
		return nil, fmt.Errorf("codePath is required")
	}

	if workDir == nil || *workDir == "" {
		return nil, fmt.Errorf("workDir is required")
	}

	wd, err := filepath.Abs(*workDir)
	if err != nil {
		return nil, fmt.Errorf("get absolute path: %s: %w", *workDir, err)
	}

	wdStat, err := os.Stat(wd)
	switch {
	case err == nil:
		if !wdStat.IsDir() {
			return nil, fmt.Errorf("stat: %s: not a directory", wd)
		}
	case errors.Is(err, os.ErrNotExist):
		if err := os.MkdirAll(wd, 0750); err != nil {
			return nil, fmt.Errorf("create dir: %s: %w", wd, err)
		}
	default:
		return nil, fmt.Errorf("stat: %s: %w", wd, err)
	}

	return &runnerArgs{
		codePath: *codePath,
		workDir:  wd,
		language: *language,
	}, nil
}

// identityFromEnv constructs a RunnerIdentity from environment variables. If
// any required variable is missing, it returns an error _AND_ a partially
// filled RunnerIdentity that is useful for logging.
func identityFromEnv() (auth.RunnerIdentity, error) {
	var err error

	as := os.Getenv("GRAM_FUNCTION_AUTH_SECRET")
	if as == "" {
		err = errors.Join(err, fmt.Errorf("GRAM_FUNCTION_AUTH_SECRET is required"))
	}

	authSecret, decodeErr := base64.StdEncoding.DecodeString(as)
	if decodeErr != nil {
		err = errors.Join(err, fmt.Errorf("decode base64 secret: %w", decodeErr))
	}

	projectID := os.Getenv("GRAM_PROJECT_ID")
	if projectID == "" {
		err = errors.Join(err, fmt.Errorf("GRAM_PROJECT_ID is required"))
	}

	deploymentID := os.Getenv("GRAM_DEPLOYMENT_ID")
	if deploymentID == "" {
		err = errors.Join(err, fmt.Errorf("GRAM_DEPLOYMENT_ID is required"))
	}

	functionID := os.Getenv("GRAM_FUNCTION_ID")
	if functionID == "" {
		err = errors.Join(err, fmt.Errorf("GRAM_FUNCTION_ID is required"))
	}

	version := buildinfo.Version

	return auth.RunnerIdentity{
		AuthSecret:   svc.NewSecret(authSecret),
		ProjectID:    projectID,
		DeploymentID: deploymentID,
		FunctionID:   functionID,
		Version:      version,
	}, err
}

func enrichLogger(logger *slog.Logger, ident auth.RunnerIdentity) *slog.Logger {
	attrs := make([]any, 0, 5)
	attrs = append(attrs, attr.SlogServiceName("gram-function-runner"))
	attrs = append(attrs, attr.SlogServiceVersion(ident.Version))
	attrs = append(attrs, attr.SlogProjectID(ident.ProjectID))
	attrs = append(attrs, attr.SlogDeploymentID(ident.DeploymentID))
	attrs = append(attrs, attr.SlogFunctionID(ident.FunctionID))

	return logger.With(attrs...)
}

func newServerClient() (*funcclient.Client, error) {
	su := os.Getenv("GRAM_SERVER_URL")
	if su == "" {
		return nil, fmt.Errorf("GRAM_SERVER_URL is required")
	}

	serverURL, err := url.Parse(su)
	if err != nil {
		return nil, fmt.Errorf("parse GRAM_SERVER_URL: %w", err)
	}

	httpClient := client.NewClient(
		serverURL.Scheme,
		serverURL.Host,
		http.DefaultClient,
		goahttp.RequestEncoder,
		goahttp.ResponseDecoder,
		false, // Don't restore response body
	)

	return funcclient.NewClient(
		httpClient.GetSignedAssetURL(),
	), nil
}
