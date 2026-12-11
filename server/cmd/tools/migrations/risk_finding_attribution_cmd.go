package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"syscall"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/speakeasy-api/gram/server/cmd/tools/migrations/riskfindingattribution"
)

const riskFindingAttributionName = "risk-finding-attribution"

// Exit codes of the risk-finding-attribution subcommand, beyond 0 for success.
const (
	// riskFindingAttributionExitFailed means the step failed.
	riskFindingAttributionExitFailed = 1

	// riskFindingAttributionExitUsage means the arguments were invalid.
	riskFindingAttributionExitUsage = 2

	// riskFindingAttributionExitUnverified means the backfill applied every
	// batch but its own checks found residual unattributed copies or states
	// that disagree with their copies, so it needs another run.
	riskFindingAttributionExitUnverified = 3

	// riskFindingAttributionExitInterrupted means the step was interrupted
	// (128 + SIGINT, as a shell reports it).
	riskFindingAttributionExitInterrupted = 130
)

// errRiskFindingAttributionUnverified marks a backfill whose post-apply
// checks did not pass.
var errRiskFindingAttributionUnverified = errors.New("post-apply checks found residual unattributed copies or mismatched states; run the same csv again")

// riskFindingAttributionExportConfig configures the export step. See
// RISK_FINDING_ATTRIBUTION_BACKFILL.md.
type riskFindingAttributionExportConfig struct {
	dbURL  string
	ch     clickhouseConfig
	out    string
	params riskfindingattribution.ExportParams
}

// riskFindingAttributionBackfillConfig configures the backfill step.
type riskFindingAttributionBackfillConfig struct {
	ch                clickhouseConfig
	in                string
	batchSize         int
	maxStatementBytes int
	dryRun            bool
}

func runRiskFindingAttribution(args []string, stdout io.Writer, getenv func(string) string) int {
	if len(args) == 0 {
		log.Printf("%s needs a step: export or backfill", riskFindingAttributionName)
		return riskFindingAttributionExitUsage
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	var err error
	switch args[0] {
	case "export":
		var cfg riskFindingAttributionExportConfig
		cfg, err = parseRiskFindingAttributionExportFlags(args[1:], getenv)
		if err != nil {
			log.Printf("invalid arguments: %v", err)
			return riskFindingAttributionExitUsage
		}
		err = runRiskFindingAttributionExport(ctx, cfg, stdout)
	case "backfill":
		var cfg riskFindingAttributionBackfillConfig
		cfg, err = parseRiskFindingAttributionBackfillFlags(args[1:], getenv)
		if err != nil {
			log.Printf("invalid arguments: %v", err)
			return riskFindingAttributionExitUsage
		}
		err = runRiskFindingAttributionBackfill(ctx, cfg, stdout)
	default:
		log.Printf("unknown %s step (available: export, backfill)", riskFindingAttributionName)
		return riskFindingAttributionExitUsage
	}

	switch {
	case err == nil:
		return 0
	case errors.Is(err, context.Canceled):
		log.Printf("%s interrupted before completion", riskFindingAttributionName)
		return riskFindingAttributionExitInterrupted
	case errors.Is(err, errRiskFindingAttributionUnverified):
		log.Printf("%s: %v", riskFindingAttributionName, err)
		return riskFindingAttributionExitUnverified
	default:
		log.Printf("%s failed: %v", riskFindingAttributionName, err)
		return riskFindingAttributionExitFailed
	}
}

// rejectEmptyFlags fails when any of names was passed with an empty value.
// An empty scope or bound would otherwise read as omitted and silently widen
// the export.
func rejectEmptyFlags(fs *flag.FlagSet, names ...string) error {
	var err error
	fs.Visit(func(f *flag.Flag) {
		if err == nil && slices.Contains(names, f.Name) && f.Value.String() == "" {
			err = fmt.Errorf("-%s was given an empty value; omit it to leave it unset", f.Name)
		}
	})
	return err
}

// parseTimeFlag parses an RFC 3339 time flag that ClickHouse statements can
// bind.
func parseTimeFlag(name, value string) (*time.Time, error) {
	t, err := time.Parse(time.RFC3339, value)
	if err != nil {
		return nil, fmt.Errorf("invalid -%s: %w", name, err)
	}
	if err := riskfindingattribution.CheckUnixNanoRange(t); err != nil {
		return nil, fmt.Errorf("invalid -%s: %w", name, err)
	}
	return &t, nil
}

func parseRiskFindingAttributionExportFlags(args []string, getenv func(string) string) (riskFindingAttributionExportConfig, error) {
	fs := flag.NewFlagSet(riskFindingAttributionName+" export", flag.ContinueOnError)
	var (
		chCfg     = registerVerifiedClickhouseFlags(fs)
		out       = fs.String("out", "", "CSV file to create (required; must not exist)")
		orgID     = fs.String("org", "", "organization_id to scope to (optional)")
		projectID = fs.String("project", "", "project_id (uuid) to scope to (optional)")
		sinceStr  = fs.String("since", "", "inclusive lower bound on finding created_at, RFC3339 (optional)")
		untilStr  = fs.String("until", "", "exclusive upper bound on finding created_at, RFC3339 (optional)")
		batchSize = fs.Int("batch-size", riskfindingattribution.DefaultBatchSize, "findings resolved per Postgres query")
	)
	if err := fs.Parse(args); err != nil {
		return riskFindingAttributionExportConfig{}, fmt.Errorf("parse flags: %w", err)
	}
	if fs.NArg() > 0 {
		return riskFindingAttributionExportConfig{}, fmt.Errorf("unexpected positional arguments: %q", fs.Args())
	}
	if err := rejectEmptyFlags(fs, "out", "org", "project", "since", "until"); err != nil {
		return riskFindingAttributionExportConfig{}, err
	}
	chCfg.password = getenv("CLICKHOUSE_PASSWORD")

	cfg := riskFindingAttributionExportConfig{
		dbURL: getenv("GRAM_DATABASE_URL"),
		ch:    *chCfg,
		out:   *out,
		params: riskfindingattribution.ExportParams{
			OrganizationID: *orgID,
			ProjectID:      "",
			Since:          nil,
			Until:          nil,
			BatchSize:      *batchSize,
		},
	}
	if cfg.dbURL == "" {
		return cfg, errors.New("missing $GRAM_DATABASE_URL")
	}
	if cfg.out == "" {
		return cfg, errors.New("-out is required")
	}
	if cfg.params.BatchSize <= 0 {
		return cfg, errors.New("-batch-size must be positive")
	}
	if *projectID != "" {
		pid, err := uuid.Parse(*projectID)
		if err != nil {
			return cfg, fmt.Errorf("invalid -project: %w", err)
		}
		cfg.params.ProjectID = pid.String()
	}
	if *sinceStr != "" {
		since, err := parseTimeFlag("since", *sinceStr)
		if err != nil {
			return cfg, err
		}
		cfg.params.Since = since
	}
	if *untilStr != "" {
		until, err := parseTimeFlag("until", *untilStr)
		if err != nil {
			return cfg, err
		}
		cfg.params.Until = until
	}
	if cfg.params.Since != nil && cfg.params.Until != nil && !cfg.params.Since.Before(*cfg.params.Until) {
		return cfg, errors.New("-since must be before -until")
	}
	return cfg, nil
}

func parseRiskFindingAttributionBackfillFlags(args []string, getenv func(string) string) (riskFindingAttributionBackfillConfig, error) {
	fs := flag.NewFlagSet(riskFindingAttributionName+" backfill", flag.ContinueOnError)
	var (
		chCfg             = registerVerifiedClickhouseFlags(fs)
		in                = fs.String("in", "", "CSV file written by the export step (required)")
		batchSize         = fs.Int("batch-size", riskfindingattribution.DefaultBatchSize, "most findings rewritten per ClickHouse mutation")
		maxStatementBytes = fs.Int("max-statement-bytes", riskfindingattribution.DefaultMaxStatementBytes, "most bytes per ClickHouse statement; keep under the server's max_query_size")
		dryRun            = fs.Bool("dry-run", true, "when true (default) count what would change without writing; pass -dry-run=false to write")
	)
	if err := fs.Parse(args); err != nil {
		return riskFindingAttributionBackfillConfig{}, fmt.Errorf("parse flags: %w", err)
	}
	if fs.NArg() > 0 {
		return riskFindingAttributionBackfillConfig{}, fmt.Errorf("unexpected positional arguments: %q", fs.Args())
	}
	chCfg.password = getenv("CLICKHOUSE_PASSWORD")

	cfg := riskFindingAttributionBackfillConfig{
		ch:                *chCfg,
		in:                *in,
		batchSize:         *batchSize,
		maxStatementBytes: *maxStatementBytes,
		dryRun:            *dryRun,
	}
	if cfg.in == "" {
		return cfg, errors.New("-in is required")
	}
	if cfg.batchSize <= 0 {
		return cfg, errors.New("-batch-size must be positive")
	}
	if cfg.maxStatementBytes <= 0 {
		return cfg, errors.New("-max-statement-bytes must be positive")
	}
	return cfg, nil
}

func runRiskFindingAttributionExport(ctx context.Context, cfg riskFindingAttributionExportConfig, stdout io.Writer) error {
	// Fail before connecting when the destination is taken; the final
	// publish re-checks it atomically.
	if _, err := os.Lstat(cfg.out); err == nil {
		return fmt.Errorf("%s already exists", cfg.out)
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("check %s: %w", cfg.out, err)
	}

	pool, err := pgxpool.New(ctx, cfg.dbURL)
	if err != nil {
		return fmt.Errorf("connect postgres: %w", err)
	}
	defer pool.Close()
	if err := pool.Ping(ctx); err != nil {
		return fmt.Errorf("ping postgres: %w", err)
	}

	chConn, err := openClickhouse(ctx, cfg.ch)
	if err != nil {
		return fmt.Errorf("connect clickhouse: %w", err)
	}
	defer func() {
		if cerr := chConn.Close(); cerr != nil {
			log.Printf("close clickhouse: %v", cerr)
		}
	}()

	var report riskfindingattribution.ExportReport
	if err := writeFileExclusive(cfg.out, func(w io.Writer) error {
		writer, err := riskfindingattribution.NewWriter(w)
		if err != nil {
			return fmt.Errorf("start csv: %w", err)
		}
		report, err = riskfindingattribution.Export(ctx, chConn, pool, cfg.params, writer)
		if err != nil {
			return fmt.Errorf("export: %w", err)
		}
		return nil
	}); err != nil {
		return err
	}
	return writeJSONReport(stdout, report)
}

// writeFileExclusive writes path through write, owner-only, and never
// overwrites: the content goes to a 0600 temporary file beside path, which is
// synced, closed and then hard-linked to path, failing if path exists. path
// only ever appears complete; on any failure nothing is left behind.
func writeFileExclusive(path string, write func(io.Writer) error) (err error) {
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*.tmp")
	if err != nil {
		return fmt.Errorf("create temporary file for %s: %w", path, err)
	}
	defer func() {
		// The temporary name is removed on success too: path holds the link.
		if rerr := os.Remove(tmp.Name()); rerr != nil && !errors.Is(rerr, os.ErrNotExist) && err == nil {
			err = fmt.Errorf("remove temporary file %s: %w", tmp.Name(), rerr)
		}
	}()

	if err := write(tmp); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("sync %s: %w", tmp.Name(), err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close %s: %w", tmp.Name(), err)
	}
	if err := os.Link(tmp.Name(), path); err != nil {
		return fmt.Errorf("publish %s: %w", path, err)
	}
	return nil
}

func runRiskFindingAttributionBackfill(ctx context.Context, cfg riskFindingAttributionBackfillConfig, stdout io.Writer) error {
	file, err := os.Open(cfg.in)
	if err != nil {
		return fmt.Errorf("open %s: %w", cfg.in, err)
	}
	records, err := riskfindingattribution.ReadAll(file)
	if cerr := file.Close(); cerr != nil {
		log.Printf("close %s: %v", cfg.in, cerr)
	}
	if err != nil {
		return fmt.Errorf("read %s: %w", cfg.in, err)
	}

	// A dry run still connects: it counts, read-only, which findings would
	// change.
	chConn, err := openClickhouse(ctx, cfg.ch)
	if err != nil {
		return fmt.Errorf("connect clickhouse: %w", err)
	}
	defer func() {
		if cerr := chConn.Close(); cerr != nil {
			log.Printf("close clickhouse: %v", cerr)
		}
	}()

	verb := "applied"
	if cfg.dryRun {
		verb = "would apply"
	}
	report, err := riskfindingattribution.Backfill(ctx, chConn, records, riskfindingattribution.BackfillParams{
		BatchSize:         cfg.batchSize,
		MaxStatementBytes: cfg.maxStatementBytes,
		DryRun:            cfg.dryRun,
		Progress: func(batch int, r riskfindingattribution.BackfillReport) {
			log.Printf("batch %d: %s, %d findings (%d copies) so far", batch, verb, r.FindingsToUpdate, r.CopiesToUpdate)
			if r.Residual > 0 || r.StateMismatches > 0 {
				log.Printf("batch %d: so far %d residual unattributed copies, %d state mismatches", batch, r.Residual, r.StateMismatches)
			}
		},
	})
	if err != nil {
		return fmt.Errorf("backfill: %w", err)
	}
	if err := writeJSONReport(stdout, struct {
		DryRun bool `json:"dry_run"`
		riskfindingattribution.BackfillReport
	}{DryRun: cfg.dryRun, BackfillReport: report}); err != nil {
		return err
	}
	if cfg.dryRun && report.FindingsToUpdate > 0 {
		log.Printf("dry run: nothing written; re-run with -dry-run=false to apply")
	}
	if report.Residual > 0 || report.StateMismatches > 0 {
		return errRiskFindingAttributionUnverified
	}
	return nil
}

func writeJSONReport(w io.Writer, report any) error {
	encoder := json.NewEncoder(w)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(report); err != nil {
		return fmt.Errorf("encode report: %w", err)
	}
	return nil
}
