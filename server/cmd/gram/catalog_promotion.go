package gram

import (
	"os"

	"github.com/speakeasy-api/gram/server/internal/guardian"
	delivery "github.com/speakeasy-api/gram/server/internal/thirdparty/catalogpromotion"
	"github.com/speakeasy-api/gram/server/internal/thirdparty/linear"
	"github.com/urfave/cli/v2"
)

func catalogPromotionFlags() []cli.Flag {
	return []cli.Flag{
		&cli.BoolFlag{Name: "catalog-promotion-delivery-paused", EnvVars: []string{"GRAM_CATALOG_PROMOTION_DELIVERY_PAUSED"}, Usage: "Pause setup guide delivery while preserving pending jobs and candidate discovery"},
		&cli.StringFlag{Name: "catalog-guides-github-repository", EnvVars: []string{"GRAM_CATALOG_GUIDES_GITHUB_REPOSITORY"}, Value: delivery.DefaultGitHubRepository, Usage: "Repository running the MCP setup guide factory"},
		&cli.StringFlag{Name: "catalog-intake-linear-team-id", EnvVars: []string{"GRAM_CATALOG_INTAKE_LINEAR_TEAM_ID"}, Usage: "Linear team that receives factory intake tickets for approved catalogue promotions. Unset leaves intake tickets pending."},
		&cli.StringFlag{Name: "catalog-intake-linear-project-id", EnvVars: []string{"GRAM_CATALOG_INTAKE_LINEAR_PROJECT_ID"}, Usage: "Optional Linear project for factory intake tickets"},
		&cli.StringFlag{Name: "catalog-intake-linear-delegate-id", EnvVars: []string{"GRAM_CATALOG_INTAKE_LINEAR_DELEGATE_ID"}, Usage: "Optional Linear agent user that factory intake tickets are delegated to"},
	}
}

func catalogPromotionDelivery(c *cli.Context, policy *guardian.Policy) delivery.Client {
	return delivery.New(policy, delivery.Config{
		// Keep repository write credentials out of command-line arguments.
		GitHubToken:      os.Getenv("GRAM_CATALOG_GUIDES_GITHUB_TOKEN"),
		GitHubRepository: c.String("catalog-guides-github-repository"),
	})
}

func catalogPromotionIntake(c *cli.Context, policy *guardian.Policy) *linear.Client {
	return linear.New(policy, linear.Config{
		// Keep the API key out of command-line arguments. The key needs both
		// Read and Create and update issues access on the configured team.
		APIKey:     os.Getenv("GRAM_CATALOG_INTAKE_LINEAR_API_KEY"),
		TeamID:     c.String("catalog-intake-linear-team-id"),
		ProjectID:  c.String("catalog-intake-linear-project-id"),
		DelegateID: c.String("catalog-intake-linear-delegate-id"),
	})
}
