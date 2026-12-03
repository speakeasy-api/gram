package gram

import (
	"flag"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/urfave/cli/v2"

	"github.com/speakeasy-api/gram/server/internal/guardian"
	"github.com/speakeasy-api/gram/server/internal/partition"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/thirdparty/openrouter"
)

func openRouterFederationContext(t *testing.T, args ...string) *cli.Context {
	t.Helper()

	set := flag.NewFlagSet("test", flag.ContinueOnError)
	for _, f := range openRouterFederationFlags() {
		require.NoError(t, f.Apply(set))
	}
	require.NoError(t, set.Parse(args))
	return cli.NewContext(cli.NewApp(), set, nil)
}

func newTestOpenRouterFederation(t *testing.T, args ...string) (openrouter.Option, error) {
	t.Helper()

	policy, err := guardian.NewUnsafePolicy(testenv.NewTracerProvider(t), []string{})
	require.NoError(t, err)
	return newOpenRouterFederation(openRouterFederationContext(t, args...), testenv.NewLogger(t), policy, openrouter.EndpointsFor(partition.US))
}

func TestNewOpenRouterFederation_RejectsInvalidSettings(t *testing.T) {
	t.Parallel()

	_, err := newTestOpenRouterFederation(t, "--openrouter-federation-inference-key-hash", "not-a-hash")
	require.Error(t, err)

	same := strings.Repeat("a", 64)
	_, err = newTestOpenRouterFederation(t, "--openrouter-federation-inference-key-hash", same, "--openrouter-federation-internal-inference-key-hash", strings.ToUpper(same))
	require.ErrorContains(t, err, "name the same key")
}
