package gram

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"flag"
	"io"
	"slices"
	"testing"

	"github.com/speakeasy-api/gram/server/internal/guardian"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	delivery "github.com/speakeasy-api/gram/server/internal/thirdparty/catalogpromotion"
	"github.com/stretchr/testify/require"
	"github.com/urfave/cli/v2"
)

func TestCatalogPromotionFlagsOnlyOnDeliveryProcesses(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		command *cli.Command
		deliver bool
	}{
		{newStartCommand(), true},
		{newWorkerCommand(), true},
		{newAdminCommand(), false},
		{newMCPCommand(), false},
		{newNetworkIngressServerCommand(), false},
	} {
		t.Run(tc.command.Name, func(t *testing.T) {
			t.Parallel()
			for _, name := range []string{"catalog-promotion-delivery-paused", "catalog-guides-github-repository", "catalog-guides-github-app-id", "catalog-guides-github-installation-id"} {
				found := slices.ContainsFunc(tc.command.Flags, func(f cli.Flag) bool { return slices.Contains(f.Names(), name) })
				require.Equal(t, tc.deliver, found, name)
			}
			for _, f := range tc.command.Flags {
				require.NotContains(t, f.Names(), "catalog-guides-github-token")
				require.NotContains(t, f.Names(), "catalog-guides-github-private-key")
				require.NotContains(t, f.Names(), "catalog-intake-linear-api-key")
			}
		})
	}
}

func TestCatalogPromotionCredentialsRejectCommandLineValues(t *testing.T) {
	t.Parallel()
	for _, arg := range []string{"--catalog-guides-github-token=synthetic-token", "--catalog-guides-github-private-key=synthetic-key", "--catalog-intake-linear-api-key=synthetic-key"} {
		flags := flag.NewFlagSet("catalog-promotion", flag.ContinueOnError)
		flags.SetOutput(io.Discard)
		for _, f := range catalogPromotionFlags() {
			require.NoError(t, f.Apply(flags))
		}
		require.ErrorContains(t, flags.Parse([]string{arg}), "flag provided but not defined", arg)
	}
}

func syntheticAppKey(t *testing.T) string {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	return string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Headers: nil, Bytes: x509.MarshalPKCS1PrivateKey(key)}))
}

// Environment-only credentials make these tests sequential.
func TestCatalogPromotionDeliveryConfiguration(t *testing.T) {
	validKey := syntheticAppKey(t)
	for _, tc := range []struct {
		name       string
		args       []string
		key        string
		token      string
		wantErr    string
		configured bool
	}{
		{name: "unset", args: nil, key: "", token: "", wantErr: "", configured: false},
		{name: "app", args: []string{"--catalog-guides-github-app-id=11", "--catalog-guides-github-installation-id=22"}, key: validKey, token: "", wantErr: "", configured: true},
		{name: "legacy token", args: nil, key: "", token: "synthetic-token", wantErr: "no longer supported", configured: false},
		{name: "legacy token beside app", args: []string{"--catalog-guides-github-app-id=11", "--catalog-guides-github-installation-id=22"}, key: validKey, token: "synthetic-token", wantErr: "no longer supported", configured: false},
		{name: "missing key", args: []string{"--catalog-guides-github-app-id=11", "--catalog-guides-github-installation-id=22"}, key: "", token: "", wantErr: "requires", configured: false},
		{name: "missing installation", args: []string{"--catalog-guides-github-app-id=11"}, key: validKey, token: "", wantErr: "requires", configured: false},
		{name: "key only", args: nil, key: validKey, token: "", wantErr: "requires", configured: false},
		{name: "invalid key", args: []string{"--catalog-guides-github-app-id=11", "--catalog-guides-github-installation-id=22"}, key: "not a key", token: "", wantErr: "create catalogue guide GitHub App client", configured: false},
		{name: "malformed app id", args: []string{"--catalog-guides-github-app-id=not-an-id", "--catalog-guides-github-installation-id=22"}, key: validKey, token: "", wantErr: "positive integer", configured: false},
		{name: "negative installation id", args: []string{"--catalog-guides-github-app-id=11", "--catalog-guides-github-installation-id=-2"}, key: validKey, token: "", wantErr: "positive integer", configured: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Ambient App IDs from a developer shell must not leak into a case.
			t.Setenv("GRAM_CATALOG_GUIDES_GITHUB_APP_ID", "")
			t.Setenv("GRAM_CATALOG_GUIDES_GITHUB_INSTALLATION_ID", "")
			t.Setenv(catalogGuidesGitHubPrivateKeyEnv, tc.key)
			t.Setenv(catalogGuidesGitHubTokenEnv, tc.token)
			flags := flag.NewFlagSet("catalog-promotion", flag.ContinueOnError)
			for _, f := range catalogPromotionFlags() {
				require.NoError(t, f.Apply(flags))
			}
			require.NoError(t, flags.Parse(tc.args))
			ctx := cli.NewContext(cli.NewApp(), flags, nil)
			tracerProvider := testenv.NewTracerProvider(t)
			client, err := catalogPromotionDelivery(ctx, guardian.NewDefaultPolicy(tracerProvider), tracerProvider)
			if tc.wantErr != "" {
				require.ErrorContains(t, err, tc.wantErr)
				if tc.key != "" {
					require.NotContains(t, err.Error(), tc.key, "errors never echo key material")
				}
				return
			}
			require.NoError(t, err)
			// Invalid metadata fails before HTTP and distinguishes configured from disabled.
			_, err = client.EnsureGuide(t.Context(), delivery.Guide{})
			if !tc.configured {
				require.ErrorIs(t, err, delivery.ErrNotConfigured)
				return
			}
			kind, _ := delivery.Classify(err)
			require.Equal(t, delivery.ErrorPermanent, kind)
		})
	}
}

// API-only start registers the guide flags too, so a malformed worker-only ID
// must not fail flag parsing before the worker path validates it.
func TestCatalogPromotionFlagsParseMalformedIDs(t *testing.T) {
	t.Setenv("GRAM_CATALOG_GUIDES_GITHUB_APP_ID", "not-an-id")
	t.Setenv("GRAM_CATALOG_GUIDES_GITHUB_INSTALLATION_ID", "also-not-an-id")
	flags := flag.NewFlagSet("catalog-promotion", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	for _, f := range catalogPromotionFlags() {
		require.NoError(t, f.Apply(flags))
	}
	require.NoError(t, flags.Parse(nil))
}
