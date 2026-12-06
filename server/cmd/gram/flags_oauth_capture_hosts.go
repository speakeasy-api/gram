package gram

import (
	"fmt"
	"log/slog"

	"github.com/urfave/cli/v2"

	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/oauthwire"
)

const oauthCaptureHostsFlag = "oauth-capture-hosts"

// oauthCaptureHostsCLIFlag is global so every command that can reach the
// OAuth host checks applies it.
func oauthCaptureHostsCLIFlag() cli.Flag {
	return &cli.StringSliceFlag{
		Name:    oauthCaptureHostsFlag,
		Usage:   "Comma-separated hostnames to refuse, with their subdomains, as OAuth redirect URI, client ID metadata document and jwks_uri hosts, in addition to the built-in list. Entries also apply to clients, redirect URIs and key-set URLs that are already registered, so a broad entry such as a shared hosting or identity provider domain cuts off real sign-ins immediately. As a global flag it goes before the command name.",
		EnvVars: []string{"GRAM_OAUTH_CAPTURE_HOSTS"},
	}
}

// applyOAuthCaptureHosts validates on every invocation that reaches the root
// Before hook, including the help and version commands. Only the top-level
// --help flag is handled by urfave/cli before this hook and skips it. Guessing help from raw arguments could skip validation for a
// command that then runs, which would leave only the built-in list enforced.
func applyOAuthCaptureHosts(c *cli.Context, logger *slog.Logger) error {
	hosts, err := oauthwire.SetExtraCaptureHosts(c.StringSlice(oauthCaptureHostsFlag))
	if err != nil {
		return fmt.Errorf("invalid --%s (GRAM_OAUTH_CAPTURE_HOSTS): %w", oauthCaptureHostsFlag, err)
	}
	if len(hosts) > 0 {
		logger.InfoContext(c.Context, "extra oauth capture hosts configured", attr.SlogOAuthCaptureHosts(hosts))
	}
	return nil
}
