package gram

import (
	"flag"
	"fmt"
	"log/slog"
	"testing"

	"github.com/speakeasy-api/gram/server/internal/guardian"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/stretchr/testify/require"
	"github.com/urfave/cli/v2"
)

func TestInternalCatalogStartupConfiguration(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		environment string
		cidr        string
		valid       bool
	}{
		{"dev", "", true},
		{"dev", "10.23.45.67/32", true},
		{"dev", "10.0.0.0/8", false},
		{"dev", "bad", false},
		{"prod", "", true},
		{"prod", "10.23.45.67/32", true},
		{"prod", "10.0.0.0/8", false},
		{"prod", "bad", false},
		{"local", "", true},
		{"local", "10.23.45.67/32", true},
		{"staging", "10.23.45.67/32", true},
		{"", "", true},
		{"", "10.23.45.67/32", true},
	} {
		t.Run(fmt.Sprintf("%s/%s", tc.environment, tc.cidr), func(t *testing.T) {
			t.Parallel()
			flags := flag.NewFlagSet("catalog", flag.ContinueOnError)
			flags.String("environment", tc.environment, "")
			require.NoError(t, internalCatalogFlag().Apply(flags))
			require.NoError(t, internalCatalogDomainFlag().Apply(flags))
			require.NoError(t, flags.Set("remote-mcp-catalog-ilb-cidr", tc.cidr))
			ctx := cli.NewContext(cli.NewApp(), flags, nil)
			logger := slog.New(slog.DiscardHandler)
			policy, err := newGuardianPolicy(ctx, logger, testenv.NewTracerProvider(t), testenv.NewMeterProvider(t), nil)
			if !tc.valid {
				require.ErrorContains(t, err, "configure remote MCP catalog")
				return
			}
			require.NoError(t, err)
			if tc.environment == "local" {
				// Local development allows all destinations regardless of the catalog setting.
				return
			}

			// A literal address is not a catalog name, so it is refused even
			// with the opt-in; catalog names are covered in the guardian tests.
			require.ErrorIs(t, policy.ValidateHost(t.Context(), "10.23.45.67", guardian.WithInternalCatalog()), guardian.ErrBlockedIP)
			require.ErrorIs(t, policy.ValidateHost(t.Context(), "10.23.45.67"), guardian.ErrBlockedIP, "clients without the catalog opt-in are refused")
			require.ErrorIs(t, policy.ValidateHost(t.Context(), "10.23.45.68", guardian.WithInternalCatalog()), guardian.ErrBlockedIP, "other private addresses are refused")
		})
	}
}

func newTestGuardianPolicy(t *testing.T, environment string, set map[string]string) (*guardian.Policy, error) {
	t.Helper()
	flags := flag.NewFlagSet("guardian", flag.ContinueOnError)
	flags.String("environment", environment, "")
	require.NoError(t, internalCatalogFlag().Apply(flags))
	require.NoError(t, internalCatalogDomainFlag().Apply(flags))
	disallowed := &cli.StringSliceFlag{Name: "disallowed-cidr-blocks"}
	require.NoError(t, disallowed.Apply(flags))
	for name, value := range set {
		require.NoError(t, flags.Set(name, value))
	}
	ctx := cli.NewContext(cli.NewApp(), flags, nil)
	return newGuardianPolicy(ctx, slog.New(slog.DiscardHandler), testenv.NewTracerProvider(t), testenv.NewMeterProvider(t), nil)
}

func TestInternalCatalogDomainStartupConfiguration(t *testing.T) {
	t.Parallel()

	_, err := newTestGuardianPolicy(t, "prod", map[string]string{"remote-mcp-catalog-ilb-cidr": "10.23.45.67/32"})
	require.NoError(t, err, "the default catalog domain applies when the flag is unset")

	_, err = newTestGuardianPolicy(t, "prod", map[string]string{"remote-mcp-catalog-ilb-cidr": "10.23.45.67/32", "remote-mcp-catalog-domain": ""})
	require.ErrorContains(t, err, "configure remote MCP catalog")

	_, err = newTestGuardianPolicy(t, "prod", map[string]string{"remote-mcp-catalog-ilb-cidr": "10.23.45.67/32", "remote-mcp-catalog-domain": "speakeasy"})
	require.ErrorContains(t, err, "configure remote MCP catalog")
}

func TestDisallowedCIDRBlocksAddToDefaults(t *testing.T) {
	t.Parallel()

	policy, err := newTestGuardianPolicy(t, "prod", map[string]string{"disallowed-cidr-blocks": "8.8.8.0/24"})
	require.NoError(t, err)
	require.ErrorIs(t, policy.ValidateHost(t.Context(), "8.8.8.8"), guardian.ErrBlockedIP)
	for _, host := range []string{"169.254.169.254", "10.0.0.1", "192.168.1.1", "127.0.0.1"} {
		require.ErrorIs(t, policy.ValidateHost(t.Context(), host), guardian.ErrBlockedIP, host)
	}

	_, err = newTestGuardianPolicy(t, "prod", map[string]string{"disallowed-cidr-blocks": "not-a-cidr"})
	require.ErrorContains(t, err, "configure disallowed CIDR blocks")

	local, err := newTestGuardianPolicy(t, "local", map[string]string{"disallowed-cidr-blocks": "8.8.8.0/24"})
	require.NoError(t, err)
	require.ErrorIs(t, local.ValidateHost(t.Context(), "8.8.8.8"), guardian.ErrBlockedIP)
	require.NoError(t, local.ValidateHost(t.Context(), "127.0.0.1"), "local development allows loopback")
}
