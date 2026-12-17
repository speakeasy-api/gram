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

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/speakeasy-api/gram/server/cmd/tools/migrations/keyedfingerprints"
)

const (
	keyedFingerprintsName = "keyed-fingerprints"

	keyedFingerprintsDefaultBatch = 500
	keyedFingerprintsMaxBatch     = 5000

	// keyedFingerprintsDefaultMinAge covers the longest window a legacy value
	// can still be matched in: an approval request lives at most 24 hours.
	keyedFingerprintsDefaultMinAge = 24 * time.Hour
	keyedFingerprintsLeastMinAge   = time.Hour
)

type keyedFingerprintsConfig struct {
	// pool is the configuration the target and TLS checks passed. The pool is
	// built from it, so the connection uses exactly what was confirmed.
	pool        *pgxpool.Config
	environment string
	apply       bool
	batchSize   int32
	minAge      time.Duration
}

func parseKeyedFingerprintsFlags(args []string, getenv func(string) string) (keyedFingerprintsConfig, error) {
	fs := flag.NewFlagSet(keyedFingerprintsName, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	apply := fs.Bool("apply", false, "clear the legacy values (default is a preview)")
	environment := fs.String("environment", "", "target environment name")
	batchSize := fs.Int("batch-size", keyedFingerprintsDefaultBatch, "rows cleared per statement")
	minAge := fs.Duration("min-age", keyedFingerprintsDefaultMinAge, "how long a row must be untouched before it is cleared")
	confirmEnvironment := fs.String("confirm-environment", "", "must exactly match environment for writes")
	confirmTarget := fs.String("confirm-target", "", "must exactly match the parsed host, port, and database for writes")
	confirmApply := fs.String("confirm-apply", "", "must equal "+keyedFingerprintsName+" for writes")
	if err := fs.Parse(args); err != nil || fs.NArg() != 0 {
		return keyedFingerprintsConfig{}, errors.New("invalid " + keyedFingerprintsName + " flags")
	}
	if *environment == "" {
		return keyedFingerprintsConfig{}, errors.New("environment is required")
	}
	if *batchSize < 1 || *batchSize > keyedFingerprintsMaxBatch {
		return keyedFingerprintsConfig{}, fmt.Errorf("batch-size must be between 1 and %d", keyedFingerprintsMaxBatch)
	}
	if *minAge < keyedFingerprintsLeastMinAge {
		return keyedFingerprintsConfig{}, fmt.Errorf("min-age must be at least %s", keyedFingerprintsLeastMinAge)
	}
	if *apply && *confirmEnvironment != *environment {
		return keyedFingerprintsConfig{}, errors.New("writes require -confirm-environment to exactly match -environment")
	}
	dbURL := getenv("GRAM_DATABASE_URL")
	if dbURL == "" {
		return keyedFingerprintsConfig{}, errors.New("missing $GRAM_DATABASE_URL")
	}
	poolConfig, err := pgxpool.ParseConfig(dbURL)
	if err != nil {
		return keyedFingerprintsConfig{}, errors.New("invalid $GRAM_DATABASE_URL")
	}
	dbConfig := poolConfig.ConnConfig
	// A fallback may only retry the same server, so an outage can never
	// redirect writes away from the confirmed target.
	for _, fallback := range dbConfig.Fallbacks {
		if *apply && (fallback.Host != dbConfig.Host || fallback.Port != dbConfig.Port) {
			return keyedFingerprintsConfig{}, errors.New("writes require $GRAM_DATABASE_URL to name a single host; fallbacks to other hosts are not allowed")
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
			return keyedFingerprintsConfig{}, errors.New("writes require a TLS connection unless every host is a loopback address such as 127.0.0.1 or a Unix socket and no password is set, as with the Cloud SQL Auth Proxy and IAM authentication: set sslmode=require, verify-ca or verify-full in $GRAM_DATABASE_URL")
		}
		if !onlyLocalHosts(dbConfig) {
			return keyedFingerprintsConfig{}, errors.New("a remote database requires a TLS connection: set sslmode=require, verify-ca or verify-full in $GRAM_DATABASE_URL")
		}
	}
	// Without a database name PostgreSQL picks the login role's default, so a
	// confirmation could not say which database it authorizes.
	if *apply && dbConfig.Database == "" {
		return keyedFingerprintsConfig{}, errors.New("writes require $GRAM_DATABASE_URL to name a database")
	}
	target := net.JoinHostPort(dbConfig.Host, strconv.Itoa(int(dbConfig.Port))) + "/" + dbConfig.Database
	if *apply && *confirmTarget != target {
		return keyedFingerprintsConfig{}, fmt.Errorf("writes require -confirm-target=%s to match the parsed database target", target)
	}
	if *apply && *confirmApply != keyedFingerprintsName {
		return keyedFingerprintsConfig{}, errors.New("writes require -confirm-apply=" + keyedFingerprintsName)
	}
	return keyedFingerprintsConfig{pool: poolConfig, environment: *environment, apply: *apply, batchSize: int32(*batchSize), minAge: *minAge}, nil
}

func formatKeyedFingerprintsCounts(label string, c keyedfingerprints.Counts) string {
	return fmt.Sprintf("%s: approvals=%d approvals_clearable=%d approvals_open=%d challenges=%d challenges_clearable=%d feedback=%d feedback_clearable=%d\n",
		label, c.Approvals, c.ApprovalsClearable, c.ApprovalsOpen, c.Challenges, c.ChallengesClearable, c.Feedback, c.FeedbackClearable)
}

func formatKeyedFingerprintsReport(apply bool, environment string, report keyedfingerprints.Report) string {
	mode := "preview"
	if apply {
		mode = "apply"
	}
	var out strings.Builder
	fmt.Fprintf(&out, "mode=%s environment=%s cutoff=%s cleared_approvals=%d cleared_challenges=%d cleared_feedback=%d\n",
		mode, environment, report.Cutoff.UTC().Format(time.RFC3339), report.ClearedApprovals, report.ClearedChallenges, report.ClearedFeedback)
	out.WriteString(formatKeyedFingerprintsCounts("before", report.Before))
	if apply {
		out.WriteString(formatKeyedFingerprintsCounts("after", report.After))
	}
	return out.String()
}

func runKeyedFingerprints(args []string, stdout io.Writer, getenv func(string) string) int {
	cfg, err := parseKeyedFingerprintsFlags(args, getenv)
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
	report, err := keyedfingerprints.Run(ctx, pool, keyedfingerprints.Options{Apply: cfg.apply, BatchSize: cfg.batchSize, MinAge: cfg.minAge, Now: time.Now})
	if err != nil {
		_, _ = fmt.Fprintf(stdout, "migration failed after clearing %d approvals, %d challenges and %d feedback rows: %v\n", report.ClearedApprovals, report.ClearedChallenges, report.ClearedFeedback, err)
		return 1
	}
	_, _ = io.WriteString(stdout, formatKeyedFingerprintsReport(cfg.apply, cfg.environment, report))
	if remaining := report.After.Remaining(); cfg.apply && remaining > 0 {
		_, _ = fmt.Fprintf(stdout, "incomplete: %d clearable rows were held by other transactions; run again\n", remaining)
		return 3
	}
	return 0
}
