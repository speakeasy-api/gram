package main

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/cmd/tools/migrations/remotesessiondeadlines"
)

func TestParseRemoteSessionDeadlinesFlags(t *testing.T) {
	t.Parallel()
	getenv := func(url string) func(string) string {
		return func(key string) string {
			if key == "GRAM_DATABASE_URL" {
				return url
			}
			return ""
		}
	}
	tlsURL := getenv("postgres://user@db.internal:5432/gram?sslmode=require")
	apply := []string{"-apply", "-environment=staging", "-confirm-environment=staging", "-confirm-target=db.internal:5432/gram", "-confirm-apply=remote-session-deadlines"}

	cfg, err := parseRemoteSessionDeadlinesFlags([]string{"-environment=staging"}, tlsURL)
	require.NoError(t, err)
	require.False(t, cfg.apply, "a run without -apply is a preview")
	require.EqualValues(t, remoteSessionDeadlinesDefaultBatch, cfg.batchSize)

	for name, tc := range map[string]struct {
		args    []string
		url     func(string) string
		wantErr string
	}{
		"no environment":                        {args: nil, url: tlsURL, wantErr: "environment is required"},
		"zero batch":                            {args: []string{"-environment=staging", "-batch-size=0"}, url: tlsURL, wantErr: "batch-size"},
		"oversized batch":                       {args: []string{"-environment=staging", "-batch-size=5001"}, url: tlsURL, wantErr: "batch-size"},
		"unconfirmed environment":               {args: []string{"-apply", "-environment=staging"}, url: tlsURL, wantErr: "confirm-environment"},
		"wrong target":                          {args: []string{"-apply", "-environment=staging", "-confirm-environment=staging", "-confirm-target=other.internal:5432/gram"}, url: tlsURL, wantErr: "-confirm-target=db.internal:5432/gram"},
		"unconfirmed apply":                     {args: []string{"-apply", "-environment=staging", "-confirm-environment=staging", "-confirm-target=db.internal:5432/gram"}, url: tlsURL, wantErr: "confirm-apply"},
		"plaintext write":                       {args: apply, url: getenv("postgres://user@db.internal:5432/gram?sslmode=disable"), wantErr: "TLS"},
		"remote plaintext preview":              {args: []string{"-environment=staging"}, url: getenv("postgres://user@db.internal:5432/gram?sslmode=disable"), wantErr: "TLS"},
		"write with other fallback":             {args: apply, url: getenv("postgres://user@db.internal:5432,other.internal:5432/gram?sslmode=require"), wantErr: "single host"},
		"local plaintext preview":               {args: []string{"-environment=local"}, url: getenv("postgres://user@127.0.0.1:5432/gram?sslmode=disable"), wantErr: ""},
		"local plaintext write":                 {args: []string{"-apply", "-environment=prod", "-confirm-environment=prod", "-confirm-target=127.0.0.1:5432/gram", "-confirm-apply=remote-session-deadlines"}, url: getenv("postgres://user@127.0.0.1:5432/gram?sslmode=disable"), wantErr: ""},
		"localhost plaintext write":             {args: []string{"-apply", "-environment=prod", "-confirm-environment=prod", "-confirm-target=localhost:5432/gram", "-confirm-apply=remote-session-deadlines"}, url: getenv("postgres://user@localhost:5432/gram?sslmode=disable"), wantErr: "loopback address"},
		"local plaintext write with a password": {args: []string{"-apply", "-environment=prod", "-confirm-environment=prod", "-confirm-target=127.0.0.1:5432/gram", "-confirm-apply=remote-session-deadlines"}, url: getenv("postgres://user:secret@127.0.0.1:5432/gram?sslmode=disable"), wantErr: "no password"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, err := parseRemoteSessionDeadlinesFlags(tc.args, tc.url)
			if tc.wantErr == "" {
				require.NoError(t, err)
				return
			}
			require.ErrorContains(t, err, tc.wantErr)
		})
	}

	cfg, err = parseRemoteSessionDeadlinesFlags(append([]string{"-batch-size=50"}, apply...), tlsURL)
	require.NoError(t, err)
	require.True(t, cfg.apply)
	require.EqualValues(t, 50, cfg.batchSize)
}

func TestFormatRemoteSessionDeadlinesReport(t *testing.T) {
	t.Parallel()
	report := remotesessiondeadlines.Report{
		Clients: 2,
		Updated: 5,
		Before:  remotesessiondeadlines.Counts{LimitedClients: 2, LimitedCurrent: 1, LimitedPending: 5, LimitedPendingLegacy: 1, Unlimited: 7, UnlimitedWithDeadlines: 0},
		After:   remotesessiondeadlines.Counts{LimitedClients: 2, LimitedCurrent: 6, LimitedPending: 0, LimitedPendingLegacy: 0, Unlimited: 7, UnlimitedWithDeadlines: 0},
	}
	require.Equal(t,
		"mode=preview environment=staging clients=2 updated=5 busy_clients=0\n"+
			"before: limited_clients=2 limited_current=1 limited_pending=5 limited_pending_legacy=1 unlimited=7 unlimited_with_deadlines=0\n",
		formatRemoteSessionDeadlinesReport(false, "staging", report))
	require.Equal(t,
		"mode=apply environment=staging clients=2 updated=5 busy_clients=0\n"+
			"before: limited_clients=2 limited_current=1 limited_pending=5 limited_pending_legacy=1 unlimited=7 unlimited_with_deadlines=0\n"+
			"after: limited_clients=2 limited_current=6 limited_pending=0 limited_pending_legacy=0 unlimited=7 unlimited_with_deadlines=0\n",
		formatRemoteSessionDeadlinesReport(true, "staging", report))
}

// Not parallel: pgx fills a database the URL omits from PGDATABASE or a
// service file, so the cases clear both to exercise an empty database.
func TestParseRemoteSessionDeadlinesFlagsRequireADatabaseForWrites(t *testing.T) {
	t.Setenv("PGDATABASE", "")
	t.Setenv("PGSERVICE", "")
	t.Setenv("PGSERVICEFILE", "")
	noDatabase := func(key string) string {
		if key == "GRAM_DATABASE_URL" {
			return "postgres://user@db.internal:5432?sslmode=require"
		}
		return ""
	}

	cfg, err := parseRemoteSessionDeadlinesFlags([]string{"-environment=staging"}, noDatabase)
	require.NoError(t, err, "a preview needs no database name")
	require.Empty(t, cfg.pool.ConnConfig.Database, "the URL names no database")

	for name, confirmTarget := range map[string]string{
		"host-only confirmation": "db.internal:5432/",
		"named confirmation":     "db.internal:5432/gram",
		"no target confirmation": "",
	} {
		_, err := parseRemoteSessionDeadlinesFlags([]string{"-apply", "-environment=staging", "-confirm-environment=staging", "-confirm-target=" + confirmTarget, "-confirm-apply=remote-session-deadlines"}, noDatabase)
		require.ErrorContains(t, err, "name a database", name)
	}
}
