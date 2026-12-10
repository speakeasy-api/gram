package main

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestParseRemoteMCPCatalogueOriginFlags(t *testing.T) {
	t.Parallel()
	getenv := func(key string) string {
		if key == "GRAM_DATABASE_URL" {
			return "postgres://user@db.internal:5432/gram?sslmode=require"
		}
		return ""
	}

	cfg, err := parseRemoteMCPCatalogueOriginFlags([]string{"-environment=staging"}, getenv)
	require.NoError(t, err)
	require.False(t, cfg.apply, "a run without -apply is a dry run")

	_, err = parseRemoteMCPCatalogueOriginFlags(nil, getenv)
	require.ErrorContains(t, err, "environment is required")

	_, err = parseRemoteMCPCatalogueOriginFlags([]string{"-apply", "-environment=staging"}, getenv)
	require.ErrorContains(t, err, "confirm-environment")

	_, err = parseRemoteMCPCatalogueOriginFlags([]string{"-apply", "-environment=staging", "-confirm-environment=staging", "-confirm-target=other.internal:5432/gram"}, getenv)
	require.ErrorContains(t, err, "-confirm-target=db.internal:5432/gram")

	_, err = parseRemoteMCPCatalogueOriginFlags([]string{"-apply", "-environment=staging", "-confirm-environment=staging", "-confirm-target=db.internal:5432/gram"}, getenv)
	require.ErrorContains(t, err, "confirm-apply")

	cfg, err = parseRemoteMCPCatalogueOriginFlags([]string{"-apply", "-environment=staging", "-confirm-environment=staging", "-confirm-target=db.internal:5432/gram", "-confirm-apply=remote-mcp-catalogue-origin"}, getenv)
	require.NoError(t, err)
	require.True(t, cfg.apply)

	plaintext := func(string) string { return "postgres://user@db.internal:5432/gram?sslmode=disable" }
	_, err = parseRemoteMCPCatalogueOriginFlags([]string{"-environment=staging"}, plaintext)
	require.ErrorContains(t, err, "TLS")
}
