package main

import (
	"flag"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

func TestParseArgs(t *testing.T) {
	t.Parallel()
	projectID := uuid.New()
	cutoff := "2026-12-11T00:00:00Z"
	cutoffTime := time.Date(2026, 12, 11, 0, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name    string
		args    []string
		want    options
		invalid bool
	}{
		{name: "every project", args: []string{"--all-projects", "--captured-before", cutoff}, want: options{projectID: uuid.NullUUID{UUID: uuid.Nil, Valid: false}, capturedBefore: cutoffTime, apply: false}},
		{name: "every project apply", args: []string{"--all-projects", "--apply", "--captured-before", cutoff}, want: options{projectID: uuid.NullUUID{UUID: uuid.Nil, Valid: false}, capturedBefore: cutoffTime, apply: true}},
		{name: "one project", args: []string{"--project-id", projectID.String(), "--captured-before", cutoff}, want: options{projectID: uuid.NullUUID{UUID: projectID, Valid: true}, capturedBefore: cutoffTime, apply: false}},
		{name: "one project apply", args: []string{"--apply", "--project-id", projectID.String(), "--captured-before", cutoff}, want: options{projectID: uuid.NullUUID{UUID: projectID, Valid: true}, capturedBefore: cutoffTime, apply: true}},
		{name: "no scope", args: []string{"--apply", "--captured-before", cutoff}, invalid: true},
		{name: "no cutoff", args: []string{"--all-projects"}, invalid: true},
		{name: "malformed cutoff", args: []string{"--all-projects", "--captured-before", "2026-12-11"}, invalid: true},
		{name: "empty project", args: []string{"--apply", "--project-id", "", "--captured-before", cutoff}, invalid: true},
		{name: "both scopes", args: []string{"--all-projects", "--project-id", projectID.String(), "--captured-before", cutoff}, invalid: true},
		{name: "nil uuid", args: []string{"--project-id", uuid.Nil.String(), "--captured-before", cutoff}, invalid: true},
		{name: "not a uuid", args: []string{"--project-id", "project", "--captured-before", cutoff}, invalid: true},
		{name: "positional before scope", args: []string{"--apply", "--captured-before", cutoff, "extra", "--project-id", projectID.String()}, invalid: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := parseArgs(tc.args)
			if tc.invalid {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			require.Equal(t, tc.want, got)
		})
	}
}

func TestHelpExitsWithoutTouchingTheDatabase(t *testing.T) {
	t.Setenv("GRAM_DATABASE_URL", "")
	_, err := parseArgs([]string{"--help"})
	require.ErrorIs(t, err, flag.ErrHelp)
	require.NoError(t, run(t.Context(), []string{"--help"}))
}

func TestInvalidDatabaseURLIsNotEchoed(t *testing.T) {
	t.Setenv("GRAM_DATABASE_URL", "postgres://user@localhost/db?password=hunter2&sslmode=bogus")
	err := run(t.Context(), []string{"--all-projects", "--captured-before", "2026-12-11T00:00:00Z"})
	require.Error(t, err)
	require.NotContains(t, err.Error(), "hunter2")
}
