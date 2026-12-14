package main

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/cmd/tools/migrations/mcpsignindefaults"
)

func TestParseMCPSignInDefaultsFlags(t *testing.T) {
	t.Parallel()
	getenv := func(key string) string {
		if key == "GRAM_DATABASE_URL" {
			return "postgres://user@db.internal:5432/gram?sslmode=require"
		}
		return ""
	}
	const target = "-confirm-target=db.internal:5432/gram"

	cfg, err := parseMCPSignInDefaultsFlags([]string{"-environment=staging"}, getenv)
	require.NoError(t, err)
	require.Equal(t, mcpsignindefaults.Preview, cfg.mode, "a run without -apply or -revert is a preview")
	require.EqualValues(t, mcpSignInDefaultsDefaultBatch, cfg.batchSize)

	_, err = parseMCPSignInDefaultsFlags(nil, getenv)
	require.ErrorContains(t, err, "environment is required")

	_, err = parseMCPSignInDefaultsFlags([]string{"-environment=staging", "-batch-size=0"}, getenv)
	require.ErrorContains(t, err, "batch-size")

	_, err = parseMCPSignInDefaultsFlags([]string{"-environment=staging", "-apply", "-revert"}, getenv)
	require.ErrorContains(t, err, "cannot be combined")

	_, err = parseMCPSignInDefaultsFlags([]string{"-apply", "-environment=staging"}, getenv)
	require.ErrorContains(t, err, "confirm-environment")

	_, err = parseMCPSignInDefaultsFlags([]string{"-apply", "-environment=staging", "-confirm-environment=staging", "-confirm-target=other.internal:5432/gram"}, getenv)
	require.ErrorContains(t, err, target)

	_, err = parseMCPSignInDefaultsFlags([]string{"-apply", "-environment=staging", "-confirm-environment=staging", target}, getenv)
	require.ErrorContains(t, err, "confirm-apply")

	_, err = parseMCPSignInDefaultsFlags([]string{"-apply", "-environment=staging", "-confirm-environment=staging", target, "-confirm-revert=mcp-sign-in-defaults"}, getenv)
	require.ErrorContains(t, err, "confirm-apply", "a revert confirmation does not confirm an apply")

	cfg, err = parseMCPSignInDefaultsFlags([]string{"-apply", "-environment=staging", "-confirm-environment=staging", target, "-confirm-apply=mcp-sign-in-defaults"}, getenv)
	require.NoError(t, err)
	require.Equal(t, mcpsignindefaults.Apply, cfg.mode)

	_, err = parseMCPSignInDefaultsFlags([]string{"-revert", "-environment=staging", "-confirm-environment=staging", target, "-confirm-apply=mcp-sign-in-defaults"}, getenv)
	require.ErrorContains(t, err, "confirm-revert")

	cfg, err = parseMCPSignInDefaultsFlags([]string{"-revert", "-environment=staging", "-confirm-environment=staging", target, "-confirm-revert=mcp-sign-in-defaults"}, getenv)
	require.NoError(t, err)
	require.Equal(t, mcpsignindefaults.Revert, cfg.mode)
}

func TestParseMCPSignInDefaultsFlagsRequiresTLS(t *testing.T) {
	t.Parallel()
	plaintext := func(host string) func(string) string {
		return func(key string) string {
			if key == "GRAM_DATABASE_URL" {
				return "postgres://user@" + host + ":5432/gram?sslmode=disable"
			}
			return ""
		}
	}

	_, err := parseMCPSignInDefaultsFlags([]string{"-apply", "-environment=local", "-confirm-environment=local", "-confirm-target=db.internal:5432/gram", "-confirm-apply=mcp-sign-in-defaults"}, plaintext("db.internal"))
	require.ErrorContains(t, err, "TLS")

	_, err = parseMCPSignInDefaultsFlags([]string{"-environment=prod"}, plaintext("db.internal"))
	require.ErrorContains(t, err, "TLS", "a remote preview still sends credentials")

	_, err = parseMCPSignInDefaultsFlags([]string{"-environment=local"}, plaintext("127.0.0.1"))
	require.NoError(t, err, "a local preview may skip TLS")

	_, err = parseMCPSignInDefaultsFlags([]string{"-apply", "-environment=prod", "-confirm-environment=prod", "-confirm-target=127.0.0.1:5432/gram", "-confirm-apply=mcp-sign-in-defaults"}, plaintext("127.0.0.1"))
	require.NoError(t, err, "a write through a local proxy may skip TLS")

	_, err = parseMCPSignInDefaultsFlags([]string{"-apply", "-environment=prod", "-confirm-environment=prod", "-confirm-target=localhost:5432/gram", "-confirm-apply=mcp-sign-in-defaults"}, plaintext("localhost"))
	require.ErrorContains(t, err, "loopback address", "a resolver could map localhost elsewhere")

	withPassword := func(key string) string {
		if key == "GRAM_DATABASE_URL" {
			return "postgres://user:secret@127.0.0.1:5432/gram?sslmode=disable"
		}
		return ""
	}
	_, err = parseMCPSignInDefaultsFlags([]string{"-apply", "-environment=prod", "-confirm-environment=prod", "-confirm-target=127.0.0.1:5432/gram", "-confirm-apply=mcp-sign-in-defaults"}, withPassword)
	require.ErrorContains(t, err, "no password", "a password never crosses a plaintext connection")
}

// Not parallel: pgx also takes a database from PGDATABASE or PGSERVICE, so the
// test clears them.
func TestParseMCPSignInDefaultsFlagsRequiresADatabaseForWrites(t *testing.T) {
	t.Setenv("PGDATABASE", "")
	t.Setenv("PGSERVICE", "")
	noDatabase := func(key string) string {
		if key == "GRAM_DATABASE_URL" {
			return "postgres://user@db.internal:5432/?sslmode=require"
		}
		return ""
	}

	_, err := parseMCPSignInDefaultsFlags([]string{"-apply", "-environment=staging", "-confirm-environment=staging", "-confirm-target=db.internal:5432/", "-confirm-apply=mcp-sign-in-defaults"}, noDatabase)
	require.ErrorContains(t, err, "name a database")

	_, err = parseMCPSignInDefaultsFlags([]string{"-revert", "-environment=staging", "-confirm-environment=staging", "-confirm-target=db.internal:5432/", "-confirm-revert=mcp-sign-in-defaults"}, noDatabase)
	require.ErrorContains(t, err, "name a database")

	_, err = parseMCPSignInDefaultsFlags([]string{"-environment=staging"}, noDatabase)
	require.NoError(t, err, "a preview writes nothing")
}

func TestParseMCPSignInDefaultsFlagsKeepsTheConfirmedConfig(t *testing.T) {
	t.Parallel()
	getenv := func(key string) string {
		if key == "GRAM_DATABASE_URL" {
			return "postgres://user@db.internal:5432/gram?sslmode=require"
		}
		return ""
	}

	cfg, err := parseMCPSignInDefaultsFlags([]string{"-apply", "-environment=staging", "-confirm-environment=staging", "-confirm-target=db.internal:5432/gram", "-confirm-apply=mcp-sign-in-defaults"}, getenv)
	require.NoError(t, err)
	require.Equal(t, "db.internal", cfg.pool.ConnConfig.Host, "the pool is built from the configuration that was confirmed")
	require.NotNil(t, cfg.pool.ConnConfig.TLSConfig)
}
