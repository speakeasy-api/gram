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

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/speakeasy-api/gram/server/cmd/tools/migrations/mcpsignindefaults"
)

const (
	mcpSignInDefaultsName = "mcp-sign-in-defaults"

	// mcpSignInDefaultsDefaultBatch is how many sign-ins one listing returns.
	// Each sign-in still changes in its own transaction.
	mcpSignInDefaultsDefaultBatch = 200

	mcpSignInDefaultsMaxBatch = 5000
)

type mcpSignInDefaultsConfig struct {
	// pool is the configuration the target and TLS checks passed. The pool is
	// built from it, so the connection uses exactly what was confirmed.
	pool        *pgxpool.Config
	environment string
	mode        mcpsignindefaults.Mode
	batchSize   int32
}

func parseMCPSignInDefaultsFlags(args []string, getenv func(string) string) (mcpSignInDefaultsConfig, error) {
	fs := flag.NewFlagSet(mcpSignInDefaultsName, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	apply := fs.Bool("apply", false, "move target sign-ins to the defaults (default is a preview)")
	revert := fs.Bool("revert", false, "restore sign-ins this migration changed and no one has changed since")
	environment := fs.String("environment", "", "target environment name")
	batchSize := fs.Int("batch-size", mcpSignInDefaultsDefaultBatch, "sign-ins listed per page")
	confirmEnvironment := fs.String("confirm-environment", "", "must exactly match environment for writes")
	confirmTarget := fs.String("confirm-target", "", "must exactly match the parsed host, port, and database for writes")
	confirmApply := fs.String("confirm-apply", "", "must equal "+mcpSignInDefaultsName+" for -apply")
	confirmRevert := fs.String("confirm-revert", "", "must equal "+mcpSignInDefaultsName+" for -revert")
	if err := fs.Parse(args); err != nil || fs.NArg() != 0 {
		return mcpSignInDefaultsConfig{}, errors.New("invalid " + mcpSignInDefaultsName + " flags")
	}
	if *environment == "" {
		return mcpSignInDefaultsConfig{}, errors.New("environment is required")
	}
	if *apply && *revert {
		return mcpSignInDefaultsConfig{}, errors.New("-apply and -revert cannot be combined")
	}
	if *batchSize < 1 || *batchSize > mcpSignInDefaultsMaxBatch {
		return mcpSignInDefaultsConfig{}, fmt.Errorf("batch-size must be between 1 and %d", mcpSignInDefaultsMaxBatch)
	}
	writes := *apply || *revert
	if writes && *confirmEnvironment != *environment {
		return mcpSignInDefaultsConfig{}, errors.New("writes require -confirm-environment to exactly match -environment")
	}
	dbURL := getenv("GRAM_DATABASE_URL")
	if dbURL == "" {
		return mcpSignInDefaultsConfig{}, errors.New("missing $GRAM_DATABASE_URL")
	}
	poolConfig, err := pgxpool.ParseConfig(dbURL)
	if err != nil {
		return mcpSignInDefaultsConfig{}, errors.New("invalid $GRAM_DATABASE_URL")
	}
	dbConfig := poolConfig.ConnConfig
	// A fallback may only retry the same server, so an outage can never
	// redirect writes away from the confirmed target.
	for _, fallback := range dbConfig.Fallbacks {
		if writes && (fallback.Host != dbConfig.Host || fallback.Port != dbConfig.Port) {
			return mcpSignInDefaultsConfig{}, errors.New("writes require $GRAM_DATABASE_URL to name a single host; fallbacks to other hosts are not allowed")
		}
	}
	// Writes need TLS unless no credential could cross the plaintext hop and
	// that hop stays on this machine. That is the Cloud SQL Auth Proxy with
	// automatic IAM authentication: it listens on 127.0.0.1 without TLS, the
	// URL carries no password, and the proxy adds a short-lived IAM token on
	// its encrypted connection to the instance. Every host must be a loopback
	// address or a Unix socket, never a name a resolver could point elsewhere.
	if !requiresTLS(dbConfig) {
		if writes && (!onlyLoopbackAddresses(dbConfig) || dbConfig.Password != "") {
			return mcpSignInDefaultsConfig{}, errors.New("writes require a TLS connection unless every host is a loopback address such as 127.0.0.1 or a Unix socket and no password is set, as with the Cloud SQL Auth Proxy and IAM authentication: set sslmode=require, verify-ca or verify-full in $GRAM_DATABASE_URL")
		}
		if !onlyLocalHosts(dbConfig) {
			return mcpSignInDefaultsConfig{}, errors.New("a remote database requires a TLS connection: set sslmode=require, verify-ca or verify-full in $GRAM_DATABASE_URL")
		}
	}
	// Without a database name PostgreSQL connects to the login role's own
	// database, so the confirmed target would not name what is written.
	if writes && dbConfig.Database == "" {
		return mcpSignInDefaultsConfig{}, errors.New("writes require $GRAM_DATABASE_URL to name a database")
	}
	target := net.JoinHostPort(dbConfig.Host, strconv.Itoa(int(dbConfig.Port))) + "/" + dbConfig.Database
	if writes && *confirmTarget != target {
		return mcpSignInDefaultsConfig{}, fmt.Errorf("writes require -confirm-target=%s to match the parsed database target", target)
	}
	if *apply && *confirmApply != mcpSignInDefaultsName {
		return mcpSignInDefaultsConfig{}, errors.New("-apply requires -confirm-apply=" + mcpSignInDefaultsName)
	}
	if *revert && *confirmRevert != mcpSignInDefaultsName {
		return mcpSignInDefaultsConfig{}, errors.New("-revert requires -confirm-revert=" + mcpSignInDefaultsName)
	}

	mode := mcpsignindefaults.Preview
	switch {
	case *apply:
		mode = mcpsignindefaults.Apply
	case *revert:
		mode = mcpsignindefaults.Revert
	}
	return mcpSignInDefaultsConfig{pool: poolConfig, environment: *environment, mode: mode, batchSize: int32(*batchSize)}, nil
}

func mcpSignInDefaultsModeName(mode mcpsignindefaults.Mode) string {
	switch mode {
	case mcpsignindefaults.Apply:
		return "apply"
	case mcpsignindefaults.Revert:
		return "revert"
	case mcpsignindefaults.Preview:
	}
	return "preview"
}

func formatMCPSignInDefaultsCounts(label string, c mcpsignindefaults.IssuerCounts) string {
	return fmt.Sprintf("%s: fourteen_day=%d unedited_setup=%d already_configured=%d edited_setup=%d unverified_setup=%d deferred=%d no_organization=%d other_fixed_length=%d\n",
		label, c.FourteenDay, c.UneditedSetup, c.AlreadyConfigured, c.EditedSetup, c.UnverifiedSetup, c.Deferred, c.NoOrganization, c.OtherFixedLength)
}

func formatMCPSignInDefaultsReport(mode mcpsignindefaults.Mode, environment string, report mcpsignindefaults.Report) string {
	out := fmt.Sprintf("mode=%s environment=%s changed=%d skipped=%d\n", mcpSignInDefaultsModeName(mode), environment, report.Changed, report.Skipped)
	out += formatMCPSignInDefaultsCounts("before", report.Before)
	out += fmt.Sprintf("target sessions: issued_over_7_days_ago=%d issued_within_7_days=%d organizations=%d\n",
		report.Sessions.IssuedOver7DaysAgo, report.Sessions.IssuedWithin7Days, report.Sessions.Organizations)
	if mode != mcpsignindefaults.Preview {
		out += formatMCPSignInDefaultsCounts("after", report.After)
	}
	return out
}

func runMCPSignInDefaults(args []string, stdout io.Writer, getenv func(string) string) int {
	cfg, err := parseMCPSignInDefaultsFlags(args, getenv)
	if err != nil {
		_, _ = fmt.Fprintf(stdout, "invalid arguments: %v\n", err)
		return 2
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	pool, err := pgxpool.NewWithConfig(ctx, cfg.pool)
	if err != nil {
		_, _ = fmt.Fprintln(stdout, "migration failed: connect postgres")
		return 1
	}
	defer pool.Close()
	report, err := mcpsignindefaults.Run(ctx, pool, mcpsignindefaults.Options{Mode: cfg.mode, BatchSize: cfg.batchSize})
	if err != nil {
		_, _ = fmt.Fprintf(stdout, "migration failed after changing %d sign-ins: %v\n", report.Changed, err)
		return 1
	}
	_, _ = io.WriteString(stdout, formatMCPSignInDefaultsReport(cfg.mode, cfg.environment, report))
	return 0
}
