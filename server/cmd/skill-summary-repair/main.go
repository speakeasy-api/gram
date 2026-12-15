// Command skill-summary-repair resets skill summaries that a capture wrote
// while captured versions could outrank authored ones. See README.md.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/speakeasy-api/gram/server/internal/skills"
)

func main() {
	if err := run(context.Background(), os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

type options struct {
	projectID      uuid.NullUUID
	capturedBefore time.Time
	apply          bool
}

func run(ctx context.Context, args []string) error {
	opts, err := parseArgs(args)
	if errors.Is(err, flag.ErrHelp) {
		return nil
	}
	if err != nil {
		return err
	}
	databaseURL := os.Getenv("GRAM_DATABASE_URL")
	if databaseURL == "" {
		return fmt.Errorf("GRAM_DATABASE_URL is required")
	}
	// The parse error can quote the URL, credentials included.
	config, err := pgxpool.ParseConfig(databaseURL)
	if err != nil {
		return fmt.Errorf("GRAM_DATABASE_URL is not a valid Postgres connection string")
	}
	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		return fmt.Errorf("connect to Postgres: %w", err)
	}
	defer pool.Close()

	report, err := skills.RepairCapturedSkillSummaries(ctx, pool, opts.projectID, opts.capturedBefore, !opts.apply)
	if report != nil {
		if encodeErr := writeReport(report); encodeErr != nil && err == nil {
			err = encodeErr
		}
	}
	if err != nil {
		if opts.apply {
			return fmt.Errorf("repair skill summaries (the report lists repairs already committed): %w", err)
		}
		return fmt.Errorf("repair skill summaries: %w", err)
	}
	return nil
}

// parseArgs requires an explicit scope: exactly one of --project-id or
// --all-projects, and no positional arguments, so a missing or misplaced
// project never widens a run to every project. It also requires
// --captured-before, the deploy time of authored-first ranking.
func parseArgs(args []string) (options, error) {
	flags := flag.NewFlagSet("skill-summary-repair", flag.ContinueOnError)
	projectIDFlag := flags.String("project-id", "", "Repair only this project")
	allProjects := flags.Bool("all-projects", false, "Repair every project")
	capturedBeforeFlag := flags.String("captured-before", "", "RFC 3339 time authored-first ranking was deployed; only earlier captures wrote summaries")
	apply := flags.Bool("apply", false, "Commit the writes; default is a read-only dry run")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return options{}, flag.ErrHelp
		}
		return options{}, fmt.Errorf("parse flags: %w", err)
	}
	if flags.NArg() > 0 {
		return options{}, fmt.Errorf("unexpected argument %q: pass the scope as --project-id or --all-projects", flags.Arg(0))
	}
	capturedBefore, err := time.Parse(time.RFC3339, *capturedBeforeFlag)
	if err != nil {
		return options{}, fmt.Errorf("--captured-before must be an RFC 3339 time, such as 2026-12-11T00:00:00Z")
	}
	projectIDSet := false
	flags.Visit(func(f *flag.Flag) {
		if f.Name == "project-id" {
			projectIDSet = true
		}
	})
	switch {
	case projectIDSet && *allProjects:
		return options{}, fmt.Errorf("pass either --project-id or --all-projects, not both")
	case *allProjects:
		return options{projectID: uuid.NullUUID{UUID: uuid.Nil, Valid: false}, capturedBefore: capturedBefore, apply: *apply}, nil
	case !projectIDSet:
		return options{}, fmt.Errorf("a scope is required: pass --project-id <PROJECT_ID> or --all-projects")
	}
	id, err := uuid.Parse(*projectIDFlag)
	if err != nil || id == uuid.Nil {
		return options{}, fmt.Errorf("--project-id must be a project UUID")
	}
	return options{projectID: uuid.NullUUID{UUID: id, Valid: true}, capturedBefore: capturedBefore, apply: *apply}, nil
}

func writeReport(report *skills.SummaryRepairReport) error {
	encoder := json.NewEncoder(os.Stdout)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(report); err != nil {
		return fmt.Errorf("encode report: %w", err)
	}
	return nil
}
