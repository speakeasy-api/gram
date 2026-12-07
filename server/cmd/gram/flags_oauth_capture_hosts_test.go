package gram

import (
	"fmt"
	"os"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/urfave/cli/v2"

	"github.com/speakeasy-api/gram/server/internal/oauthwire"
)

// runCaptureHostsProbe runs the real app with a no-op probe command, so the
// root Before hook applies GRAM_OAUTH_CAPTURE_HOSTS.
func runCaptureHostsProbe(t *testing.T) error {
	t.Helper()
	t.Setenv("GRAM_PARTITION", "us")
	t.Cleanup(func() { _, _ = oauthwire.SetExtraCaptureHosts(nil) })

	app := newApp()
	app.Commands = append(app.Commands, &cli.Command{
		Name:   "probe",
		Action: func(*cli.Context) error { return nil },
	})
	if err := app.RunContext(t.Context(), []string{"gram", "probe"}); err != nil {
		return fmt.Errorf("run app: %w", err)
	}
	return nil
}

func TestOAuthCaptureHostsFlag_AppliesBeforeCommands(t *testing.T) {
	t.Setenv("GRAM_OAUTH_CAPTURE_HOSTS", "httpbingo.org, httpbin.org")

	require.NoError(t, runCaptureHostsProbe(t))
	require.True(t, oauthwire.IsCaptureHost("x.httpbingo.org"))
	require.True(t, oauthwire.IsCaptureHost("httpbin.org"))
	require.True(t, oauthwire.IsCaptureHost("webhook.site"))
}

func TestOAuthCaptureHostsFlag_UnsetLeavesNoExtraHosts(t *testing.T) {
	t.Setenv("GRAM_OAUTH_CAPTURE_HOSTS", "")
	require.NoError(t, os.Unsetenv("GRAM_OAUTH_CAPTURE_HOSTS"))
	_, err := oauthwire.SetExtraCaptureHosts([]string{"httpbingo.org"})
	require.NoError(t, err)

	require.NoError(t, runCaptureHostsProbe(t))
	require.False(t, oauthwire.IsCaptureHost("httpbingo.org"))
	require.True(t, oauthwire.IsCaptureHost("webhook.site"))
}

func TestOAuthCaptureHostsFlag_InvalidEntryFailsStartup(t *testing.T) {
	t.Setenv("GRAM_OAUTH_CAPTURE_HOSTS", "httpbingo.org,https://httpbin.org")

	err := runCaptureHostsProbe(t)
	require.ErrorContains(t, err, "GRAM_OAUTH_CAPTURE_HOSTS")
	require.False(t, oauthwire.IsCaptureHost("httpbingo.org"))
}

func TestOAuthCaptureHostsFlag_InvalidValueFailsEveryCommand(t *testing.T) {
	t.Setenv("GRAM_OAUTH_CAPTURE_HOSTS", "https://httpbin.org")
	// A valid partition, so the root hook reaches the capture-host check.
	t.Setenv("GRAM_PARTITION", "us")

	// No command is exempt: guessing help from raw arguments could let an
	// operational command run with only the built-in list.
	tests := []struct {
		name string
		args []string
	}{
		{name: "version", args: []string{"gram", "version"}},
		{name: "help command", args: []string{"gram", "help"}},
		{name: "command help flag", args: []string{"gram", "start", "--help"}},
	}
	for _, tc := range tests { //nolint:paralleltest // subtests share the parent's environment and urfave's help command
		t.Run(tc.name, func(t *testing.T) {
			require.ErrorContains(t, newApp().RunContext(t.Context(), tc.args), "GRAM_OAUTH_CAPTURE_HOSTS")
		})
	}

	// urfave/cli prints top-level help before the root Before hook runs.
	require.NoError(t, newApp().RunContext(t.Context(), []string{"gram", "--help"}))
}
