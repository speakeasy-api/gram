package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/cmd/tools/migrations/riskfindingattribution"
)

func TestParseRiskFindingAttributionExportFlags(t *testing.T) {
	t.Parallel()
	getenv := func(key string) string {
		switch key {
		case "GRAM_DATABASE_URL":
			return "postgres://user@db.internal:5432/gram"
		case "CLICKHOUSE_PASSWORD":
			return "secret"
		default:
			return ""
		}
	}

	cfg, err := parseRiskFindingAttributionExportFlags([]string{
		"-out", "findings.csv",
		"--org", "org_1",
		"--project", "019a0000-0000-7000-8000-000000000001",
		"--since", "2026-11-27T00:00:00Z",
		"--until", "2026-12-10T00:00:00Z",
	}, getenv)
	require.NoError(t, err)
	require.Equal(t, "findings.csv", cfg.out)
	require.Equal(t, "secret", cfg.ch.password)
	require.Equal(t, "org_1", cfg.params.OrganizationID)
	require.Equal(t, "019a0000-0000-7000-8000-000000000001", cfg.params.ProjectID)
	require.Equal(t, time.Date(2026, 11, 27, 0, 0, 0, 0, time.UTC), *cfg.params.Since)
	require.Equal(t, time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC), *cfg.params.Until)
	require.Equal(t, riskfindingattribution.DefaultBatchSize, cfg.params.BatchSize)

	_, err = parseRiskFindingAttributionExportFlags(nil, getenv)
	require.ErrorContains(t, err, "-out")

	_, err = parseRiskFindingAttributionExportFlags([]string{"-out", "x.csv"}, func(string) string { return "" })
	require.ErrorContains(t, err, "GRAM_DATABASE_URL")

	_, err = parseRiskFindingAttributionExportFlags([]string{"-out", "x.csv", "-project", "not-a-uuid"}, getenv)
	require.ErrorContains(t, err, "-project")

	_, err = parseRiskFindingAttributionExportFlags([]string{"-out", "x.csv", "-since", "2026-12-10T00:00:00Z", "-until", "2026-11-27T00:00:00Z"}, getenv)
	require.ErrorContains(t, err, "-since must be before -until")

	_, err = parseRiskFindingAttributionExportFlags([]string{"-out", "x.csv", "org_1"}, getenv)
	require.ErrorContains(t, err, "positional")
}

func TestParseRiskFindingAttributionExportFlagsRejectsEmptyValues(t *testing.T) {
	t.Parallel()
	getenv := func(key string) string {
		if key == "GRAM_DATABASE_URL" {
			return "postgres://user@db.internal:5432/gram"
		}
		return ""
	}
	for _, name := range []string{"org", "project", "since", "until"} {
		_, err := parseRiskFindingAttributionExportFlags([]string{"-out", "x.csv", "-" + name, ""}, getenv)
		require.ErrorContains(t, err, "-"+name+" was given an empty value", name)

		_, err = parseRiskFindingAttributionExportFlags([]string{"-out", "x.csv", "--" + name + "="}, getenv)
		require.ErrorContains(t, err, "-"+name+" was given an empty value", name)
	}
	_, err := parseRiskFindingAttributionExportFlags([]string{"-out", ""}, getenv)
	require.ErrorContains(t, err, "-out was given an empty value")
}

func TestParseRiskFindingAttributionExportFlagsRejectsUnbindableTimes(t *testing.T) {
	t.Parallel()
	getenv := func(key string) string {
		if key == "GRAM_DATABASE_URL" {
			return "postgres://user@db.internal:5432/gram"
		}
		return ""
	}
	_, err := parseRiskFindingAttributionExportFlags([]string{"-out", "x.csv", "-since", "1600-01-01T00:00:00Z"}, getenv)
	require.ErrorContains(t, err, "invalid -since")
	_, err = parseRiskFindingAttributionExportFlags([]string{"-out", "x.csv", "-until", "2263-01-01T00:00:00Z"}, getenv)
	require.ErrorContains(t, err, "invalid -until")
}

// TestRiskFindingAttributionVerifiesTLSByDefault sets the environment, so it
// cannot run in parallel.
func TestRiskFindingAttributionVerifiesTLSByDefault(t *testing.T) {
	t.Setenv("CLICKHOUSE_INSECURE", "true")
	getenv := func(key string) string {
		if key == "GRAM_DATABASE_URL" {
			return "postgres://user@db.internal:5432/gram"
		}
		return ""
	}

	export, err := parseRiskFindingAttributionExportFlags([]string{"-out", "x.csv"}, getenv)
	require.NoError(t, err)
	require.False(t, export.ch.insecure, "CLICKHOUSE_INSECURE does not turn verification off")
	backfill, err := parseRiskFindingAttributionBackfillFlags([]string{"-in", "x.csv"}, getenv)
	require.NoError(t, err)
	require.False(t, backfill.ch.insecure)

	export, err = parseRiskFindingAttributionExportFlags([]string{"-out", "x.csv", "-ch-insecure"}, getenv)
	require.NoError(t, err)
	require.True(t, export.ch.insecure, "-ch-insecure still turns it off")
}

func TestWriteFileExclusive(t *testing.T) {
	t.Parallel()

	t.Run("it publishes an owner-only file", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		path := filepath.Join(dir, "out.csv")
		require.NoError(t, writeFileExclusive(path, func(w io.Writer) error {
			if _, err := io.WriteString(w, "content"); err != nil {
				return fmt.Errorf("write content: %w", err)
			}
			return nil
		}))
		got, err := os.ReadFile(path)
		require.NoError(t, err)
		require.Equal(t, "content", string(got))
		info, err := os.Stat(path)
		require.NoError(t, err)
		require.Equal(t, os.FileMode(0o600), info.Mode().Perm())
		requireOnlyEntries(t, dir, "out.csv")
	})

	t.Run("it never overwrites", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		path := filepath.Join(dir, "out.csv")
		require.NoError(t, os.WriteFile(path, []byte("earlier"), 0o600))
		err := writeFileExclusive(path, func(w io.Writer) error {
			if _, err := io.WriteString(w, "content"); err != nil {
				return fmt.Errorf("write content: %w", err)
			}
			return nil
		})
		require.ErrorContains(t, err, "publish")
		got, err := os.ReadFile(path)
		require.NoError(t, err)
		require.Equal(t, "earlier", string(got))
		requireOnlyEntries(t, dir, "out.csv")
	})

	t.Run("it leaves nothing when writing fails", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		err := writeFileExclusive(filepath.Join(dir, "out.csv"), func(w io.Writer) error {
			_, _ = io.WriteString(w, "partial")
			return errors.New("export failed")
		})
		require.ErrorContains(t, err, "export failed")
		requireOnlyEntries(t, dir)
	})
}

func requireOnlyEntries(t *testing.T, dir string, want ...string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	got := make([]string, 0, len(entries))
	for _, e := range entries {
		got = append(got, e.Name())
	}
	require.ElementsMatch(t, want, got)
}

func TestParseRiskFindingAttributionBackfillFlags(t *testing.T) {
	t.Parallel()
	getenv := func(string) string { return "" }

	cfg, err := parseRiskFindingAttributionBackfillFlags([]string{"-in", "findings.csv"}, getenv)
	require.NoError(t, err)
	require.True(t, cfg.dryRun, "a run without -dry-run=false writes nothing")
	require.Equal(t, riskfindingattribution.DefaultBatchSize, cfg.batchSize)
	require.Equal(t, riskfindingattribution.DefaultMaxStatementBytes, cfg.maxStatementBytes)

	cfg, err = parseRiskFindingAttributionBackfillFlags([]string{"-in", "findings.csv", "--dry-run=false", "--batch-size", "50"}, getenv)
	require.NoError(t, err)
	require.False(t, cfg.dryRun)
	require.Equal(t, 50, cfg.batchSize)

	_, err = parseRiskFindingAttributionBackfillFlags(nil, getenv)
	require.ErrorContains(t, err, "-in")

	_, err = parseRiskFindingAttributionBackfillFlags([]string{"-in", "x.csv", "-batch-size", "0"}, getenv)
	require.ErrorContains(t, err, "-batch-size")

	_, err = parseRiskFindingAttributionBackfillFlags([]string{"-in", "x.csv", "-max-statement-bytes", "0"}, getenv)
	require.ErrorContains(t, err, "-max-statement-bytes")
}

func TestRunRiskFindingAttributionRequiresAKnownStep(t *testing.T) {
	t.Parallel()
	require.Equal(t, 2, runRiskFindingAttribution(nil, nil, func(string) string { return "" }))
	require.Equal(t, 2, runRiskFindingAttribution([]string{"apply"}, nil, func(string) string { return "" }))
}
