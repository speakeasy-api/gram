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
	"strings"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/speakeasy-api/gram/server/cmd/tools/migrations/remotesessiondeadlines"
)

const (
	remoteSessionDeadlinesName = "remote-session-deadlines"

	// remoteSessionDeadlinesDefaultBatch is how many clients one listing
	// returns. Each client is still recomputed in its own transaction.
	remoteSessionDeadlinesDefaultBatch = 200

	remoteSessionDeadlinesMaxBatch = 5000

	// remoteSessionDeadlinesLockBudget is how long one client keeps retrying
	// grants another transaction holds before the run skips it.
	remoteSessionDeadlinesLockBudget = 30 * time.Second
)

type remoteSessionDeadlinesConfig struct {
	// pool is the configuration the target and TLS checks passed. The pool is
	// built from it, so the connection uses exactly what was confirmed.
	pool        *pgxpool.Config
	environment string
	apply       bool
	batchSize   int32
}

func parseRemoteSessionDeadlinesFlags(args []string, getenv func(string) string) (remoteSessionDeadlinesConfig, error) {
	fs := flag.NewFlagSet(remoteSessionDeadlinesName, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	apply := fs.Bool("apply", false, "store the deadlines (default is a preview)")
	environment := fs.String("environment", "", "target environment name")
	batchSize := fs.Int("batch-size", remoteSessionDeadlinesDefaultBatch, "clients listed per page")
	confirmEnvironment := fs.String("confirm-environment", "", "must exactly match environment for writes")
	confirmTarget := fs.String("confirm-target", "", "must exactly match the parsed host, port, and database for writes")
	confirmApply := fs.String("confirm-apply", "", "must equal "+remoteSessionDeadlinesName+" for writes")
	if err := fs.Parse(args); err != nil || fs.NArg() != 0 {
		return remoteSessionDeadlinesConfig{}, errors.New("invalid " + remoteSessionDeadlinesName + " flags")
	}
	if *environment == "" {
		return remoteSessionDeadlinesConfig{}, errors.New("environment is required")
	}
	if *batchSize < 1 || *batchSize > remoteSessionDeadlinesMaxBatch {
		return remoteSessionDeadlinesConfig{}, fmt.Errorf("batch-size must be between 1 and %d", remoteSessionDeadlinesMaxBatch)
	}
	if *apply && *confirmEnvironment != *environment {
		return remoteSessionDeadlinesConfig{}, errors.New("writes require -confirm-environment to exactly match -environment")
	}
	dbURL := getenv("GRAM_DATABASE_URL")
	if dbURL == "" {
		return remoteSessionDeadlinesConfig{}, errors.New("missing $GRAM_DATABASE_URL")
	}
	poolConfig, err := pgxpool.ParseConfig(dbURL)
	if err != nil {
		return remoteSessionDeadlinesConfig{}, errors.New("invalid $GRAM_DATABASE_URL")
	}
	dbConfig := poolConfig.ConnConfig
	// A fallback may only retry the same server, so an outage can never
	// redirect writes away from the confirmed target.
	for _, fallback := range dbConfig.Fallbacks {
		if *apply && (fallback.Host != dbConfig.Host || fallback.Port != dbConfig.Port) {
			return remoteSessionDeadlinesConfig{}, errors.New("writes require $GRAM_DATABASE_URL to name a single host; fallbacks to other hosts are not allowed")
		}
	}
	// Writes need TLS unless no credential could cross the plaintext hop and
	// that hop stays on this machine. That is the Cloud SQL Auth Proxy with
	// automatic IAM authentication: it listens on 127.0.0.1 without TLS, the
	// URL carries no password, and the proxy adds a short-lived IAM token on
	// its encrypted connection to the instance. Every host must be a loopback
	// address or a Unix socket, never a name a resolver could point elsewhere.
	if !requiresTLS(dbConfig) {
		if *apply && (!onlyLoopbackAddresses(dbConfig) || dbConfig.Password != "") {
			return remoteSessionDeadlinesConfig{}, errors.New("writes require a TLS connection unless every host is a loopback address such as 127.0.0.1 or a Unix socket and no password is set, as with the Cloud SQL Auth Proxy and IAM authentication: set sslmode=require, verify-ca or verify-full in $GRAM_DATABASE_URL")
		}
		if !onlyLocalHosts(dbConfig) {
			return remoteSessionDeadlinesConfig{}, errors.New("a remote database requires a TLS connection: set sslmode=require, verify-ca or verify-full in $GRAM_DATABASE_URL")
		}
	}
	// Without a database name PostgreSQL picks the login role's default, so a
	// confirmation could not say which database it authorizes.
	if *apply && dbConfig.Database == "" {
		return remoteSessionDeadlinesConfig{}, errors.New("writes require $GRAM_DATABASE_URL to name a database")
	}
	target := net.JoinHostPort(dbConfig.Host, strconv.Itoa(int(dbConfig.Port))) + "/" + dbConfig.Database
	if *apply && *confirmTarget != target {
		return remoteSessionDeadlinesConfig{}, fmt.Errorf("writes require -confirm-target=%s to match the parsed database target", target)
	}
	if *apply && *confirmApply != remoteSessionDeadlinesName {
		return remoteSessionDeadlinesConfig{}, errors.New("writes require -confirm-apply=" + remoteSessionDeadlinesName)
	}
	return remoteSessionDeadlinesConfig{pool: poolConfig, environment: *environment, apply: *apply, batchSize: int32(*batchSize)}, nil
}

// onlyLoopbackAddresses reports whether every host pgx would dial, fallbacks
// included, is a literal loopback address or a Unix socket directory. Unlike
// onlyLocalHosts it rejects host names such as localhost, which a resolver
// could map to another machine.
func onlyLoopbackAddresses(config *pgx.ConnConfig) bool {
	isLoopback := func(host string) bool {
		if strings.HasPrefix(host, "/") {
			return true
		}
		ip := net.ParseIP(host)
		return ip != nil && ip.IsLoopback()
	}
	if !isLoopback(config.Host) {
		return false
	}
	for _, fallback := range config.Fallbacks {
		if !isLoopback(fallback.Host) {
			return false
		}
	}
	return true
}

func formatRemoteSessionDeadlinesCounts(label string, c remotesessiondeadlines.Counts) string {
	return fmt.Sprintf("%s: limited_clients=%d limited_current=%d limited_pending=%d limited_pending_legacy=%d unlimited=%d unlimited_with_deadlines=%d\n",
		label, c.LimitedClients, c.LimitedCurrent, c.LimitedPending, c.LimitedPendingLegacy, c.Unlimited, c.UnlimitedWithDeadlines)
}

func formatRemoteSessionDeadlinesReport(apply bool, environment string, report remotesessiondeadlines.Report) string {
	mode := "preview"
	if apply {
		mode = "apply"
	}
	var out strings.Builder
	fmt.Fprintf(&out, "mode=%s environment=%s clients=%d updated=%d busy_clients=%d\n", mode, environment, report.Clients, report.Updated, len(report.BusyClients))
	for _, id := range report.BusyClients {
		fmt.Fprintf(&out, "busy client: %s\n", id)
	}
	out.WriteString(formatRemoteSessionDeadlinesCounts("before", report.Before))
	if apply {
		out.WriteString(formatRemoteSessionDeadlinesCounts("after", report.After))
	}
	return out.String()
}

func runRemoteSessionDeadlines(args []string, stdout io.Writer, getenv func(string) string) int {
	cfg, err := parseRemoteSessionDeadlinesFlags(args, getenv)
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
	report, err := remotesessiondeadlines.Run(ctx, pool, remotesessiondeadlines.Options{Apply: cfg.apply, BatchSize: cfg.batchSize, LockBudget: remoteSessionDeadlinesLockBudget})
	if err != nil {
		_, _ = fmt.Fprintf(stdout, "migration failed after %d clients and %d grants: %v\n", report.Clients, report.Updated, err)
		return 1
	}
	_, _ = io.WriteString(stdout, formatRemoteSessionDeadlinesReport(cfg.apply, cfg.environment, report))
	return 0
}
