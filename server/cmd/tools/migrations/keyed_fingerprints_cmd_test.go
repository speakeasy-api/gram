package main

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestParseKeyedFingerprintsFlags(t *testing.T) {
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
	apply := []string{"-apply", "-environment=staging", "-confirm-environment=staging", "-confirm-target=db.internal:5432/gram", "-confirm-apply=keyed-fingerprints"}

	cfg, err := parseKeyedFingerprintsFlags([]string{"-environment=staging"}, tlsURL)
	require.NoError(t, err)
	require.False(t, cfg.apply, "a run without -apply is a preview")
	require.EqualValues(t, keyedFingerprintsDefaultBatch, cfg.batchSize)
	require.Equal(t, 24*time.Hour, cfg.minAge)

	for name, tc := range map[string]struct {
		args    []string
		url     func(string) string
		wantErr string
	}{
		"no environment":          {args: nil, url: tlsURL, wantErr: "environment is required"},
		"zero batch":              {args: []string{"-environment=staging", "-batch-size=0"}, url: tlsURL, wantErr: "batch-size"},
		"short min age":           {args: []string{"-environment=staging", "-min-age=30m"}, url: tlsURL, wantErr: "min-age"},
		"unconfirmed environment": {args: []string{"-apply", "-environment=staging"}, url: tlsURL, wantErr: "confirm-environment"},
		"wrong target":            {args: []string{"-apply", "-environment=staging", "-confirm-environment=staging", "-confirm-target=other.internal:5432/gram"}, url: tlsURL, wantErr: "-confirm-target=db.internal:5432/gram"},
		"unconfirmed apply":       {args: []string{"-apply", "-environment=staging", "-confirm-environment=staging", "-confirm-target=db.internal:5432/gram"}, url: tlsURL, wantErr: "confirm-apply"},
		"plaintext write":         {args: apply, url: getenv("postgres://user@db.internal:5432/gram?sslmode=disable"), wantErr: "TLS"},
		"confirmed write":         {args: apply, url: tlsURL, wantErr: ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, err := parseKeyedFingerprintsFlags(tc.args, tc.url)
			if tc.wantErr == "" {
				require.NoError(t, err)
				return
			}
			require.ErrorContains(t, err, tc.wantErr)
		})
	}
}
