package gram

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"flag"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/urfave/cli/v2"
	"go.opentelemetry.io/otel/trace/noop"

	ghclient "github.com/speakeasy-api/gram/server/internal/thirdparty/github"
)

func TestPluginGitHubConfig(t *testing.T) {
	t.Parallel()

	key, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	validPEM := string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}))
	tracer := noop.NewTracerProvider()
	for _, tc := range []struct {
		name, environment, key, org, errContains string
		appID, installationID                    int64
		localAssets, assetsUnset                 bool
	}{
		{name: "unset in production", environment: "production"},
		// The admin server treats this error as "migration unavailable".
		{name: "local without assets", environment: "local", errContains: "requires assets-uri", assetsUnset: true},
		// Explicit but broken credentials are reported even without assets.
		{name: "app ID only without assets", environment: "local", appID: 1, errContains: "requires both"},
		{name: "invalid PEM without assets", environment: "local", appID: 1, key: "invalid", org: "test-org", installationID: 2, errContains: "decode PEM block"},
		{name: "app ID only", environment: "local", appID: 1, localAssets: true, errContains: "requires both"},
		{name: "key only", environment: "local", key: validPEM, localAssets: true, errContains: "requires both"},
		{name: "negative app ID", environment: "local", appID: -1, key: validPEM, localAssets: true, errContains: "requires both"},
		{name: "org only", environment: "local", org: "test-org", localAssets: true, errContains: "missing:"},
		{name: "installation only", environment: "local", installationID: 1, localAssets: true, errContains: "missing:"},
		{name: "missing installation", environment: "local", appID: 1, key: validPEM, org: "test-org", localAssets: true, errContains: "missing: plugins-github-installation-id"},
		{name: "invalid PEM", environment: "local", appID: 1, key: "invalid", org: "test-org", installationID: 2, localAssets: true, errContains: "decode PEM block"},
		{name: "explicit app wins in local", environment: "local", appID: 1, key: validPEM, org: "test-org", installationID: 2, localAssets: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var assetsURI string
			if tc.localAssets {
				assetsURI = t.TempDir()
			}
			flags := flag.NewFlagSet(tc.name, flag.ContinueOnError)
			flags.String("environment", tc.environment, "")
			flags.String("assets-uri", assetsURI, "")
			flags.Int64("plugins-github-app-id", tc.appID, "")
			flags.String("plugins-github-private-key", tc.key, "")
			flags.String("plugins-github-org", tc.org, "")
			flags.Int64("plugins-github-installation-id", tc.installationID, "")
			c := cli.NewContext(cli.NewApp(), flags, nil)

			config, client, fixture, err := newPluginGitHubConfig(c, nil, tracer)
			if tc.errContains != "" {
				require.ErrorContains(t, err, tc.errContains)
				require.Equal(t, tc.assetsUnset, errors.Is(err, errLocalPluginAssetsUnset))
				require.Nil(t, config)
				require.Nil(t, client)
				require.Nil(t, fixture)
				return
			}
			require.NoError(t, err)
			switch {
			case tc.appID != 0:
				require.NotNil(t, client)
				require.Nil(t, fixture)
				require.Equal(t, tc.org, config.Org)
				require.Equal(t, tc.installationID, config.InstallationID)
			default:
				require.Nil(t, config)
				require.Nil(t, client)
				require.Nil(t, fixture)
			}
		})
	}
}

func TestPluginGitHubConfigLocalFixture(t *testing.T) {
	t.Parallel()
	flags := flag.NewFlagSet("local fixture", flag.ContinueOnError)
	flags.String("environment", "local", "")
	flags.String("assets-uri", t.TempDir(), "")
	c := cli.NewContext(cli.NewApp(), flags, nil)
	tracer := noop.NewTracerProvider()

	config, client, fixture, err := newPluginGitHubConfig(c, nil, tracer)
	require.NoError(t, err)
	require.Nil(t, client)
	require.Same(t, fixture, config.Client)
	require.Equal(t, "local-fixture", config.Org)
	require.EqualValues(t, 1, config.InstallationID)
	_, err = fixture.CreatePrivateRepository(t.Context(), config.InstallationID, config.Org, "test-repo")
	require.NoError(t, err)
	otherConfig, _, otherFixture, err := newPluginGitHubConfig(c, nil, tracer)
	require.NoError(t, err)
	_, err = otherFixture.CreatePrivateRepository(t.Context(), otherConfig.InstallationID, otherConfig.Org, "test-repo")
	require.ErrorIs(t, err, ghclient.ErrRepositoryNameTaken, "separate commands share the fixture store")
}
