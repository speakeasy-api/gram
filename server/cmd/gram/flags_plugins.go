package gram

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/urfave/cli/v2"
	"go.opentelemetry.io/otel/trace"

	"github.com/speakeasy-api/gram/server/internal/guardian"
	"github.com/speakeasy-api/gram/server/internal/platformmcp/localfixture"
	"github.com/speakeasy-api/gram/server/internal/plugins"
	ghclient "github.com/speakeasy-api/gram/server/internal/thirdparty/github"
)

func pluginsFlags() []cli.Flag {
	return []cli.Flag{
		&cli.Int64Flag{
			Name:     "plugins-github-app-id",
			Usage:    "GitHub App ID for plugin publishing.",
			EnvVars:  []string{"GRAM_PLUGINS_GITHUB_APP_ID"},
			Required: false,
		},
		&cli.StringFlag{
			Name:     "plugins-github-private-key",
			Usage:    "PEM-encoded private key for the GitHub App.",
			EnvVars:  []string{"GRAM_PLUGINS_GITHUB_PRIVATE_KEY"},
			Required: false,
		},
		&cli.StringFlag{
			Name:     "plugins-github-org",
			Usage:    "GitHub organization to create plugin repos in.",
			EnvVars:  []string{"GRAM_PLUGINS_GITHUB_ORG"},
			Required: false,
		},
		&cli.Int64Flag{
			Name:     "plugins-github-installation-id",
			Usage:    "GitHub App installation ID on the target org.",
			EnvVars:  []string{"GRAM_PLUGINS_GITHUB_INSTALLATION_ID"},
			Required: false,
		},
	}
}

// errLocalPluginAssetsUnset reports that local startup has neither GitHub App
// credentials nor an assets location for the local fixture publisher.
var errLocalPluginAssetsUnset = errors.New("local plugin repository publishing requires assets-uri")

// newPluginGitHubConfig also returns the underlying GitHub client or local
// publisher so the server's marketplace proxy uses the same repository store.
func newPluginGitHubConfig(c *cli.Context, httpClient *guardian.HTTPClient, tracerProvider trace.TracerProvider) (*plugins.GitHubConfig, *ghclient.Client, *localfixture.InMemoryGitHubPublisher, error) {
	var client *ghclient.Client
	if appID, key := c.Int64("plugins-github-app-id"), c.String("plugins-github-private-key"); appID != 0 || key != "" {
		if appID <= 0 || key == "" {
			return nil, nil, nil, errors.New("plugin GitHub publishing requires both plugins-github-app-id and plugins-github-private-key")
		}
		var err error
		client, err = ghclient.NewClient(appID, []byte(key), httpClient, tracerProvider)
		if err != nil {
			return nil, nil, nil, fmt.Errorf("create plugin GitHub app client: %w", err)
		}
	}
	config, err := plugins.NewGitHubConfig(plugins.GitHubConfigInput{
		Client:         client,
		Org:            c.String("plugins-github-org"),
		InstallationID: c.Int64("plugins-github-installation-id"),
	})
	if err != nil {
		return nil, nil, nil, fmt.Errorf("configure plugin GitHub publishing: %w", err)
	}
	if config != nil || c.String("environment") != "local" {
		return config, client, nil, nil
	}

	assetsURI := c.String("assets-uri")
	if strings.TrimSpace(assetsURI) == "" {
		return nil, nil, nil, errLocalPluginAssetsUnset
	}
	publisher, err := localfixture.NewPersistentGitHubPublisher(filepath.Join(assetsURI, "local-plugin-marketplaces"))
	if err != nil {
		return nil, nil, nil, fmt.Errorf("create local plugin publisher: %w", err)
	}
	return &plugins.GitHubConfig{Client: publisher, Org: "local-fixture", InstallationID: 1}, nil, publisher, nil
}
