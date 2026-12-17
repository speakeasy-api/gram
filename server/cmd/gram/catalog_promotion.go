package gram

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"

	"github.com/urfave/cli/v2"
	"go.opentelemetry.io/otel/trace"

	"github.com/speakeasy-api/gram/server/internal/guardian"
	delivery "github.com/speakeasy-api/gram/server/internal/thirdparty/catalogpromotion"
	ghclient "github.com/speakeasy-api/gram/server/internal/thirdparty/github"
	"github.com/speakeasy-api/gram/server/internal/thirdparty/linear"
)

// Environment-only credentials, kept out of command-line arguments.
const (
	catalogGuidesGitHubPrivateKeyEnv = "GRAM_CATALOG_GUIDES_GITHUB_PRIVATE_KEY"
	catalogIntakeLinearAPIKeyEnv     = "GRAM_CATALOG_INTAKE_LINEAR_API_KEY" //nolint:gosec // environment variable name, not a credential
	// catalogGuidesGitHubTokenEnv held a static token before guide delivery
	// moved to a GitHub App. It is rejected so a stale token cannot linger.
	catalogGuidesGitHubTokenEnv = "GRAM_CATALOG_GUIDES_GITHUB_TOKEN" //nolint:gosec // environment variable name, not a credential
)

func catalogPromotionFlags() []cli.Flag {
	return []cli.Flag{
		&cli.BoolFlag{Name: "catalog-promotion-delivery-paused", EnvVars: []string{"GRAM_CATALOG_PROMOTION_DELIVERY_PAUSED"}, Usage: "Pause setup guide delivery while preserving pending jobs and candidate discovery"},
		&cli.StringFlag{Name: "catalog-guides-github-repository", EnvVars: []string{"GRAM_CATALOG_GUIDES_GITHUB_REPOSITORY"}, Value: delivery.DefaultGitHubRepository, Usage: "Repository running the MCP setup guide factory"},
		// The App IDs are strings so an API-only start never fails parsing
		// worker-only configuration; catalogPromotionDelivery validates them.
		&cli.StringFlag{Name: "catalog-guides-github-app-id", EnvVars: []string{"GRAM_CATALOG_GUIDES_GITHUB_APP_ID"}, Usage: "GitHub App that files setup guide requests. Its private key is read from " + catalogGuidesGitHubPrivateKeyEnv + ". Unset leaves guide delivery unconfigured."},
		&cli.StringFlag{Name: "catalog-guides-github-installation-id", EnvVars: []string{"GRAM_CATALOG_GUIDES_GITHUB_INSTALLATION_ID"}, Usage: "Installation of the guide GitHub App on the guide repository's owner"},
		&cli.StringFlag{Name: "catalog-intake-linear-team-id", EnvVars: []string{"GRAM_CATALOG_INTAKE_LINEAR_TEAM_ID"}, Usage: "Linear team that receives factory intake tickets for approved catalogue promotions. Unset leaves intake tickets pending."},
		&cli.StringFlag{Name: "catalog-intake-linear-project-id", EnvVars: []string{"GRAM_CATALOG_INTAKE_LINEAR_PROJECT_ID"}, Usage: "Optional Linear project for factory intake tickets"},
		&cli.StringFlag{Name: "catalog-intake-linear-delegate-id", EnvVars: []string{"GRAM_CATALOG_INTAKE_LINEAR_DELEGATE_ID"}, Usage: "Optional Linear agent user that factory intake tickets are delegated to"},
	}
}

// catalogPromotionDelivery builds the guide delivery client. With no GitHub
// App configured, delivery records docs_not_configured instead of filing
// requests. A partial configuration, or the retired static token, fails
// startup so a misconfigured worker cannot look healthy.
func catalogPromotionDelivery(c *cli.Context, policy *guardian.Policy, tracerProvider trace.TracerProvider) (delivery.Client, error) {
	repository := c.String("catalog-guides-github-repository")
	if strings.TrimSpace(os.Getenv(catalogGuidesGitHubTokenEnv)) != "" {
		return nil, fmt.Errorf("%s is no longer supported: configure the guide GitHub App instead", catalogGuidesGitHubTokenEnv)
	}
	rawAppID := strings.TrimSpace(c.String("catalog-guides-github-app-id"))
	rawInstallationID := strings.TrimSpace(c.String("catalog-guides-github-installation-id"))
	key := strings.TrimSpace(os.Getenv(catalogGuidesGitHubPrivateKeyEnv))
	if rawAppID == "" && rawInstallationID == "" && key == "" {
		return delivery.New(policy, delivery.Config{GitHubTokens: nil, GitHubRepository: repository}), nil
	}
	appID, appErr := strconv.ParseInt(rawAppID, 10, 64)
	installationID, installationErr := strconv.ParseInt(rawInstallationID, 10, 64)
	if appErr != nil || installationErr != nil || appID <= 0 || installationID <= 0 || key == "" {
		return nil, errors.New("catalogue guide delivery requires a positive integer catalog-guides-github-app-id and catalog-guides-github-installation-id, and " + catalogGuidesGitHubPrivateKeyEnv)
	}
	app, err := ghclient.NewClient(appID, []byte(key), policy.PooledClient(), tracerProvider)
	if err != nil {
		// The parse error never includes key material.
		return nil, fmt.Errorf("create catalogue guide GitHub App client: %w", err)
	}
	return delivery.New(policy, delivery.Config{GitHubTokens: delivery.GitHubAppTokens(app, installationID, repository), GitHubRepository: repository}), nil
}

func catalogPromotionIntake(c *cli.Context, policy *guardian.Policy) *linear.Client {
	return linear.New(policy, linear.Config{
		// The key must belong to a dedicated service account, be restricted to
		// the configured team, and have only Read plus Create and update issues.
		// The only write is issueCreate. Read finds a previously filed issue
		// before retrying.
		APIKey:     os.Getenv(catalogIntakeLinearAPIKeyEnv),
		TeamID:     c.String("catalog-intake-linear-team-id"),
		ProjectID:  c.String("catalog-intake-linear-project-id"),
		DelegateID: c.String("catalog-intake-linear-delegate-id"),
	})
}
