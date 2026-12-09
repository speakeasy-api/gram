package main

import (
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/stretchr/testify/require"
)

func TestParseConfigRequiresExplicitTargets(t *testing.T) {
	t.Parallel()
	full := []string{"-database-url", "postgres://reader@127.0.0.1:5432/gram", "-assets-uri", "gs://bucket", "-asset-url", "https://assets.example.test"}

	cfg, err := parseConfig(append(full, "-convert", "example.test/a", "-convert", "example.test/b"))
	require.NoError(t, err)
	require.Equal(t, "gcs", cfg.assetsBackend)
	require.Equal(t, "server/internal/mcpregistry/catalogue/entries", cfg.out)
	require.Equal(t, []string{"example.test/a", "example.test/b"}, cfg.convert)
	require.Equal(t, "public", cfg.schema)

	cfg, err = parseConfig(append(full, "-schema", "gram"))
	require.NoError(t, err)
	require.Equal(t, "gram", cfg.schema)
	for _, bad := range []string{"", "gram,public", "Gram", `"gram"`, "gram public"} {
		_, err := parseConfig(append(full, "-schema", bad))
		require.ErrorContains(t, err, "-schema", bad)
	}

	for i := 0; i < len(full); i += 2 {
		without := append(append([]string{}, full[:i]...), full[i+2:]...)
		_, err := parseConfig(without)
		require.ErrorContains(t, err, full[i]+" is required")
	}
	_, err = parseConfig(append(full, "extra"))
	require.Error(t, err)
}

func TestCheckTargetsRefusesInheritedSelectors(t *testing.T) {
	t.Parallel()
	good := config{databaseURL: "postgres://reader@127.0.0.1:5432/gram?sslmode=disable", assetsBackend: "gcs", assetsURI: "gs://bucket", assetURL: "", schema: "public", out: "", convert: nil}
	noEnv := func(string) string { return "" }
	require.NoError(t, checkTargets(good, noEnv))

	for _, name := range targetEnv {
		err := checkTargets(good, func(k string) string {
			if k == name {
				return "other.example.test"
			}
			return ""
		})
		require.ErrorContains(t, err, name)
	}
	// PGPASSWORD authenticates; it does not choose the target.
	require.NoError(t, checkTargets(good, func(k string) string {
		if k == "PGPASSWORD" {
			return "secret"
		}
		return ""
	}))

	for _, dbURL := range []string{
		"dbname=gram",
		"postgres:///gram",
		"postgres://reader@127.0.0.1/gram",
		"postgres://reader@127.0.0.1:5432/",
		"postgres://reader@127.0.0.1:5432/gram?host=other.example.test",
		"postgres://reader@127.0.0.1:5432/gram?service=prod",
		"postgres://reader@127.0.0.1:5432/gram?dbname=other",
		"postgres://reader@127.0.0.1:5432/gram?database=other",
		"postgres://reader@127.0.0.1:5432,10.0.0.2:5432/gram",
		"postgres://reader@127.0.0.1:5432/gram?search_path=other",
		"postgres://reader@127.0.0.1:5432/gram?Search_Path=other",
		"postgres://reader@127.0.0.1:5432/gram?options=-csearch_path%3Dother",
	} {
		bad := good
		bad.databaseURL = dbURL
		require.ErrorContains(t, checkTargets(bad, noEnv), "-database-url", dbURL)
	}
	for _, uri := range []string{"bucket", "gs://", "gs://:443", "https://bucket"} {
		bad := good
		bad.assetsURI = uri
		require.ErrorContains(t, checkTargets(bad, noEnv), "-assets-uri", uri)
	}
}

// The documented URL has no sslmode, so pgx adds a non-TLS fallback to the
// same host and port. That is still the same target. Not parallel: pgx reads
// these variables from the process environment.
func TestCheckTargetsAllowsTheDefaultTLSFallback(t *testing.T) {
	t.Setenv("PGSSLMODE", "")
	t.Setenv("PGOPTIONS", "")
	documented := config{databaseURL: "postgres://reader@127.0.0.1:5432/gram", assetsBackend: "gcs", assetsURI: "gs://bucket", assetURL: "", schema: "public", out: "", convert: nil}
	parsed, err := pgconn.ParseConfig(documented.databaseURL)
	require.NoError(t, err)
	require.NotEmpty(t, parsed.Fallbacks, "the default sslmode adds a fallback")
	require.NoError(t, checkTargets(documented, func(string) string { return "" }))
}
