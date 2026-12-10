package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"os/signal"
	"strconv"
	"syscall"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/speakeasy-api/gram/server/internal/mcpregistry/catalogue"
	"github.com/speakeasy-api/gram/server/internal/remotemcp"
)

const remoteMCPCatalogueOriginName = "remote-mcp-catalogue-origin"

type remoteMCPCatalogueOriginConfig struct {
	dbURL       string
	environment string
	apply       bool
}

func parseRemoteMCPCatalogueOriginFlags(args []string, getenv func(string) string) (remoteMCPCatalogueOriginConfig, error) {
	fs := flag.NewFlagSet(remoteMCPCatalogueOriginName, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	apply := fs.Bool("apply", false, "write the backfill (default is dry run)")
	environment := fs.String("environment", "", "target environment name")
	confirmEnvironment := fs.String("confirm-environment", "", "must exactly match environment for writes")
	confirmTarget := fs.String("confirm-target", "", "must exactly match the parsed host, port, and database for writes")
	confirmApply := fs.String("confirm-apply", "", "must equal "+remoteMCPCatalogueOriginName+" for writes")
	if err := fs.Parse(args); err != nil || fs.NArg() != 0 {
		return remoteMCPCatalogueOriginConfig{}, errors.New("invalid " + remoteMCPCatalogueOriginName + " flags")
	}
	if *environment == "" {
		return remoteMCPCatalogueOriginConfig{}, errors.New("environment is required")
	}
	if *apply && *confirmEnvironment != *environment {
		return remoteMCPCatalogueOriginConfig{}, errors.New("writes require -confirm-environment to exactly match -environment")
	}
	dbURL := getenv("GRAM_DATABASE_URL")
	if dbURL == "" {
		return remoteMCPCatalogueOriginConfig{}, errors.New("missing $GRAM_DATABASE_URL")
	}
	dbConfig, err := pgx.ParseConfig(dbURL)
	if err != nil {
		return remoteMCPCatalogueOriginConfig{}, errors.New("invalid $GRAM_DATABASE_URL")
	}
	// A fallback may only retry the same server, so an outage can never
	// redirect writes away from the confirmed target.
	for _, fallback := range dbConfig.Fallbacks {
		if *apply && (fallback.Host != dbConfig.Host || fallback.Port != dbConfig.Port) {
			return remoteMCPCatalogueOriginConfig{}, errors.New("writes require $GRAM_DATABASE_URL to name a single host; fallbacks to other hosts are not allowed")
		}
	}
	if *apply && !requiresTLS(dbConfig) {
		return remoteMCPCatalogueOriginConfig{}, errors.New("writes require a TLS connection: set sslmode=require, verify-ca or verify-full in $GRAM_DATABASE_URL")
	}
	if !*apply && !requiresTLS(dbConfig) && !onlyLocalHosts(dbConfig) {
		return remoteMCPCatalogueOriginConfig{}, errors.New("a remote database requires a TLS connection: set sslmode=require, verify-ca or verify-full in $GRAM_DATABASE_URL")
	}
	target := net.JoinHostPort(dbConfig.Host, strconv.Itoa(int(dbConfig.Port))) + "/" + dbConfig.Database
	if *apply && *confirmTarget != target {
		return remoteMCPCatalogueOriginConfig{}, fmt.Errorf("writes require -confirm-target=%s to match the parsed database target", target)
	}
	if *apply && *confirmApply != remoteMCPCatalogueOriginName {
		return remoteMCPCatalogueOriginConfig{}, errors.New("writes require -confirm-apply=" + remoteMCPCatalogueOriginName)
	}
	return remoteMCPCatalogueOriginConfig{dbURL: dbURL, environment: *environment, apply: *apply}, nil
}

func runRemoteMCPCatalogueOrigin(args []string, stdout io.Writer, getenv func(string) string) int {
	cfg, err := parseRemoteMCPCatalogueOriginFlags(args, getenv)
	if err != nil {
		_, _ = fmt.Fprintf(stdout, "invalid arguments: %v\n", err)
		return 2
	}
	entries, err := catalogue.Load()
	if err != nil {
		_, _ = fmt.Fprintf(stdout, "migration failed: %v\n", err)
		return 1
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	pool, err := pgxpool.New(ctx, cfg.dbURL)
	if err != nil {
		_, _ = fmt.Fprintln(stdout, "migration failed: connect postgres")
		return 1
	}
	defer pool.Close()
	// Each written row is printed as soon as it commits, so the run can be
	// undone. A row that can't be printed stops the run.
	report, err := remotemcp.BackfillCatalogueOrigins(ctx, pool, entries, cfg.apply, func(recorded remotemcp.RecordedOrigin) error {
		if _, err := fmt.Fprintf(stdout, "recorded server=%s entry=%s version=%s\n", recorded.ServerID, recorded.Specifier, recorded.Version); err != nil {
			return fmt.Errorf("print recorded row: %w", err)
		}
		return nil
	})
	if err != nil {
		_, _ = fmt.Fprintf(stdout, "migration failed after recording %d rows: %v\n", report.Recorded, err)
		return 1
	}
	mode := "dry-run"
	if cfg.apply {
		mode = "apply"
	}
	_, _ = fmt.Fprintf(stdout, "mode=%s environment=%s matched=%d recorded=%d changed=%d unmatched=%d ambiguous=%d\n",
		mode, cfg.environment, report.Matched, report.Recorded, report.Changed, report.Unmatched, report.Ambiguous)
	return 0
}
