package main

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/cmd/tools/migrations/headerdisplaynames"
)

func TestParseHeaderDisplayNamesFlags(t *testing.T) {
	t.Parallel()
	databaseURL := "postgres://user@db.internal:5432/gram?sslmode=require"
	getenv := func(key string) string {
		if key == "GRAM_DATABASE_URL" {
			return databaseURL
		}
		return ""
	}

	cfg, err := parseHeaderDisplayNamesFlags([]string{"-environment=staging"}, getenv)
	require.NoError(t, err)
	require.False(t, cfg.apply, "a run without -apply is a dry run")

	_, err = parseHeaderDisplayNamesFlags(nil, getenv)
	require.ErrorContains(t, err, "environment is required")

	_, err = parseHeaderDisplayNamesFlags([]string{"-apply", "-environment=staging"}, getenv)
	require.ErrorContains(t, err, "confirm-environment")

	_, err = parseHeaderDisplayNamesFlags([]string{"-apply", "-environment=staging", "-confirm-environment=staging", "-confirm-target=other.internal:5432/gram"}, getenv)
	require.ErrorContains(t, err, "-confirm-target=db.internal:5432/gram")

	_, err = parseHeaderDisplayNamesFlags([]string{"-apply", "-environment=staging", "-confirm-environment=staging", "-confirm-target=db.internal:5432/gram"}, getenv)
	require.ErrorContains(t, err, "confirm-apply")

	cfg, err = parseHeaderDisplayNamesFlags([]string{"-apply", "-environment=staging", "-confirm-environment=staging", "-confirm-target=db.internal:5432/gram", "-confirm-apply=header-display-names"}, getenv)
	require.NoError(t, err)
	require.True(t, cfg.apply)
}

func TestParseHeaderDisplayNamesFlagsTLS(t *testing.T) {
	t.Parallel()
	apply := []string{"-apply", "-environment=staging", "-confirm-environment=staging", "-confirm-target=db.internal:5432/gram", "-confirm-apply=header-display-names"}

	tests := []struct {
		name    string
		url     string
		args    []string
		wantErr string
	}{
		{name: "write over plaintext", url: "postgres://user@db.internal:5432/gram?sslmode=disable", args: apply, wantErr: "TLS"},
		{name: "preview of a remote database over plaintext", url: "postgres://user@db.internal:5432/gram?sslmode=disable", args: []string{"-environment=staging"}, wantErr: "TLS"},
		{name: "preview of a local database over plaintext", url: "postgres://user@127.0.0.1:5432/gram?sslmode=disable", args: []string{"-environment=local"}, wantErr: ""},
		{name: "write with a fallback to another host", url: "postgres://user@db.internal:5432,other.internal:5432/gram?sslmode=require", args: apply, wantErr: "fallbacks"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			getenv := func(key string) string {
				if key == "GRAM_DATABASE_URL" {
					return tc.url
				}
				return ""
			}
			_, err := parseHeaderDisplayNamesFlags(tc.args, getenv)
			if tc.wantErr == "" {
				require.NoError(t, err)
				return
			}
			require.ErrorContains(t, err, tc.wantErr)
		})
	}
}

func TestFormatHeaderDisplayNamesReportNamesNoData(t *testing.T) {
	t.Parallel()

	require.Equal(t, "mode=apply environment=staging rows=1 kept=2 cleared=3 updated=1\n",
		formatHeaderDisplayNamesReport("apply", "staging", headerdisplaynames.Report{Rows: 1, Kept: 2, Cleared: 3, Updated: 1}))
}
