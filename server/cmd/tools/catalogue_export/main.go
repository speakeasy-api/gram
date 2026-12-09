// Command catalogue_export is an offline operator tool that copies an
// environment's MCP registry entries and catalogue icons into the catalogue
// entry files under server/internal/mcpregistry/catalogue/entries, so they can
// be reviewed and committed before the repository becomes the catalogue's
// source of truth.
//
// It is meant to be run by hand, by staff with temporary read-only access to
// the environment's database and assets bucket. Run it from the repository
// root through mise:
//
//	mise run catalogue:export \
//	  -database-url 'postgres://<read-only user>@127.0.0.1:<port>/<database>' \
//	  -assets-uri gs://<assets bucket> \
//	  -asset-url https://<public asset host>
//
// Safety properties:
//   - It never writes to the environment. Every connection defaults to
//     read-only transactions, and all reads happen in one read-only,
//     repeatable-read transaction.
//   - Targets are flags with no environment fallbacks, so a run cannot pick
//     up local stack settings by accident. Keep passwords in PGPASSWORD.
//   - It is not part of the server binary or image.
//
// See server/internal/mcpregistry/catalogue/README.md for what the export
// writes, refuses and reports.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/speakeasy-api/gram/server/internal/assets"
	"github.com/speakeasy-api/gram/server/internal/assets/blobio"
	"github.com/speakeasy-api/gram/server/internal/mcpregistry"
	"github.com/speakeasy-api/gram/server/internal/mcpregistry/catalogue"
)

type config struct {
	databaseURL   string
	assetsBackend string
	assetsURI     string
	assetURL      string
	schema        string
	out           string
	convert       []string
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	err := run(ctx, os.Args[1:], os.Stdout)
	stop()
	if err != nil {
		_, _ = fmt.Fprintln(os.Stderr, "catalogue export:", err)
		os.Exit(1)
	}
}

// schemaName is an unquoted Postgres identifier, so -schema names exactly
// one schema and cannot add others to the search path.
var schemaName = regexp.MustCompile(`^[a-z_][a-z0-9_]{0,62}$`)

func parseConfig(args []string) (config, error) {
	var cfg config
	fs := flag.NewFlagSet("catalogue_export", flag.ContinueOnError)
	fs.StringVar(&cfg.databaseURL, "database-url", "", "Postgres connection string for the environment (required); use a read-only role and keep passwords in PGPASSWORD")
	fs.StringVar(&cfg.assetsBackend, "assets-backend", "gcs", "asset storage backend: gcs or fs")
	fs.StringVar(&cfg.assetsURI, "assets-uri", "", "asset storage location, such as the environment's gs:// assets bucket (required)")
	fs.StringVar(&cfg.assetURL, "asset-url", "", "origin of the environment's public assets, which stored icon URLs must use (required)")
	fs.StringVar(&cfg.schema, "schema", "public", "database schema holding the registry tables (production uses gram)")
	fs.StringVar(&cfg.out, "out", "server/internal/mcpregistry/catalogue/entries", "catalogue entries directory")
	fs.Func("convert", "promoted entry to write after reviewing it for customer details; repeatable", func(name string) error {
		cfg.convert = append(cfg.convert, name)
		return nil
	})
	if err := fs.Parse(args); err != nil {
		return cfg, fmt.Errorf("parse flags: %w", err)
	}
	if fs.NArg() > 0 {
		return cfg, fmt.Errorf("unexpected arguments: %v", fs.Args())
	}
	if !schemaName.MatchString(cfg.schema) {
		return cfg, errors.New("-schema must be a single unquoted schema name")
	}
	for name, value := range map[string]string{"-database-url": cfg.databaseURL, "-assets-uri": cfg.assetsURI, "-asset-url": cfg.assetURL} {
		if value == "" {
			return cfg, fmt.Errorf("%s is required", name)
		}
	}
	return cfg, nil
}

func run(ctx context.Context, args []string, w io.Writer) error {
	cfg, err := parseConfig(args)
	if err != nil {
		return err
	}
	assetBase, err := mcpregistry.ParseAssetBaseURL(cfg.assetURL)
	if err != nil {
		return fmt.Errorf("asset URL: %w", err)
	}
	validator, err := mcpregistry.LoadValidator()
	if err != nil {
		return fmt.Errorf("load registry validator: %w", err)
	}

	if err := checkTargets(cfg, os.Getenv); err != nil {
		return err
	}
	poolConfig, err := pgxpool.ParseConfig(cfg.databaseURL)
	if err != nil {
		return errors.New("parse -database-url: invalid connection string")
	}
	// Defence in depth: even a statement outside the snapshot cannot write.
	poolConfig.ConnConfig.RuntimeParams["default_transaction_read_only"] = "on"
	// The export queries name tables without a schema; pin the schema the
	// registry uses so a role or session default cannot redirect them.
	poolConfig.ConnConfig.RuntimeParams["search_path"] = cfg.schema
	pool, err := pgxpool.NewWithConfig(ctx, poolConfig)
	if err != nil {
		return fmt.Errorf("connect to postgres: %w", err)
	}
	defer pool.Close()

	logger := slog.New(slog.NewTextHandler(os.Stderr, nil))
	storage, closeStorage, err := openAssetStorage(ctx, logger, cfg.assetsBackend, cfg.assetsURI)
	if err != nil {
		return err
	}
	defer func() { _ = closeStorage() }()

	snap, err := catalogue.ReadSnapshot(ctx, pool, assetBase)
	if err != nil {
		return fmt.Errorf("read catalogue snapshot: %w", err)
	}
	pool.Close()

	report, err := catalogue.Export(ctx, cfg.out, snap.Records, catalogue.ExportOptions{
		Convert:         cfg.convert,
		FetchIcon:       snap.IconFetcher(storage),
		FetchServerIcon: snap.ServerIconFetcher(storage),
		Validator:       validator,
	})
	if err != nil {
		return fmt.Errorf("export catalogue: %w", err)
	}
	return printReport(w, report)
}

// targetEnv are environment variables that can choose a different database
// or storage endpoint than the flags name. Credential variables such as
// PGPASSWORD are not on the list: they authenticate, they do not select.
var targetEnv = []string{"PGHOST", "PGHOSTADDR", "PGPORT", "PGDATABASE", "PGSERVICE", "PGSERVICEFILE", "PGOPTIONS", "STORAGE_EMULATOR_HOST", "STORAGE_EMULATOR_HOST_GRPC"}

// targetQueryKeys are connection URL parameters that can override the host,
// port, database or schema in the URL itself.
var targetQueryKeys = []string{"host", "hostaddr", "port", "dbname", "database", "service", "servicefile", "options", "search_path"}

// checkTargets requires the flags to fully name the database and bucket, so
// inherited settings cannot point the export at another environment.
func checkTargets(cfg config, getenv func(string) string) error {
	for _, name := range targetEnv {
		if getenv(name) != "" {
			return fmt.Errorf("%s is set; unset it so -database-url and -assets-uri alone choose the target", name)
		}
	}
	u, err := url.Parse(cfg.databaseURL)
	if err != nil || (u.Scheme != "postgres" && u.Scheme != "postgresql") || u.Hostname() == "" || u.Port() == "" || strings.Trim(u.Path, "/") == "" {
		return errors.New("-database-url must be a postgres:// URL naming the host, port and database")
	}
	query := u.Query()
	for _, key := range targetQueryKeys {
		if query.Has(key) {
			return fmt.Errorf("-database-url must not set the %q parameter; name the target in the URL itself", key)
		}
	}
	// The key list above cannot cover every spelling a driver accepts, so
	// also check that the target pgx resolves is the one the URL names.
	parsed, err := pgconn.ParseConfig(cfg.databaseURL)
	if err != nil {
		return errors.New("-database-url is not a valid connection string")
	}
	if parsed.Host != u.Hostname() || strconv.Itoa(int(parsed.Port)) != u.Port() || parsed.Database != strings.TrimLeft(u.Path, "/") {
		return errors.New("-database-url parameters choose a different target than the URL names")
	}
	// pgx adds fallbacks for the same host and port to retry without TLS
	// under the default sslmode; only fallbacks to other servers are refused.
	for _, fb := range parsed.Fallbacks {
		if fb.Host != parsed.Host || fb.Port != parsed.Port {
			return errors.New("-database-url must name a single host")
		}
	}
	// Session settings such as search_path can change what the unqualified
	// export queries read, and Postgres matches their names without regard
	// to case. Rather than list them, allow none beyond the client name.
	for key := range parsed.RuntimeParams {
		if key != "application_name" {
			return errors.New("-database-url must not set session parameters; the export pins the settings it needs")
		}
	}
	if cfg.assetsBackend == "gcs" {
		b, err := url.Parse(cfg.assetsURI)
		if err != nil || b.Scheme != "gs" || b.Hostname() == "" || b.Port() != "" {
			return errors.New("-assets-uri must be a gs://<bucket> URI")
		}
	}
	return nil
}

func openAssetStorage(ctx context.Context, logger *slog.Logger, backend, uri string) (blobio.Reader, func() error, error) {
	noop := func() error { return nil }
	switch backend {
	case "fs":
		root, err := os.OpenRoot(filepath.Clean(uri))
		if err != nil {
			return nil, noop, fmt.Errorf("open fs assets root: %w", err)
		}
		return assets.NewFSBlobStore(logger, root), root.Close, nil
	case "gcs":
		store, err := assets.NewGCSBlobStore(ctx, logger, uri)
		if err != nil {
			return nil, noop, fmt.Errorf("create gcs blob store: %w", err)
		}
		return store, noop, nil
	default:
		return nil, noop, fmt.Errorf("invalid -assets-backend %q", backend)
	}
}

func printReport(w io.Writer, report catalogue.ExportReport) error {
	section := func(title string, lines []string) {
		if len(lines) == 0 {
			return
		}
		_, _ = fmt.Fprintf(w, "\n%s (%d):\n", title, len(lines))
		for _, line := range lines {
			_, _ = fmt.Fprintf(w, "  %s\n", line)
		}
	}
	_, _ = fmt.Fprintf(w, "Wrote %d entries; %d already up to date.\n", len(report.Written), len(report.Unchanged))
	section("Promoted entries left as overlay entries. Review each for customer details before passing it to -convert", report.Promoted)
	section("Refused because they may expose private details. Fix them in the environment or author them by hand", report.Refused)
	section("Failed because they cannot be represented as catalogue files", report.Failed)
	section("Stored icons not exported. Fix the icon in the environment or add the file by hand", report.MissingIcons)
	section("Warnings to check in review", report.Warnings)
	invalid := make([]string, 0, len(report.Invalid))
	for _, err := range report.Invalid {
		invalid = append(invalid, err.Error())
	}
	section("Validation errors to fix before committing", invalid)
	if report.Incomplete() {
		return fmt.Errorf("export incomplete: %d refused, %d failed, %d missing icons, %d validation errors", len(report.Refused), len(report.Failed), len(report.MissingIcons), len(report.Invalid))
	}
	return nil
}
