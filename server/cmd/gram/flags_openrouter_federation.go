package gram

import (
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/urfave/cli/v2"

	"github.com/speakeasy-api/gram/server/internal/guardian"
	"github.com/speakeasy-api/gram/server/internal/thirdparty/openrouter"
	"github.com/speakeasy-api/gram/server/internal/thirdparty/openrouter/federation"
)

const (
	openRouterFederationTokenFileFlag          = "openrouter-federation-token-file"
	openRouterFederationInferencePolicyFlag    = "openrouter-federation-inference-policy-id"
	openRouterFederationInternalPolicyFlag     = "openrouter-federation-internal-inference-policy-id"
	openRouterFederationManagementReadPolicyID = "openrouter-federation-management-read-policy-id"
)

// openRouterFederationFlags configures OpenRouter workload identity
// federation. Each policy id admits this workload for one function; a
// workload sets only the ids of the functions it performs. A function without
// a policy id keeps using stored keys.
func openRouterFederationFlags() []cli.Flag {
	return []cli.Flag{
		&cli.StringFlag{
			Name:    openRouterFederationTokenFileFlag,
			Usage:   "Path of the identity token this workload exchanges for OpenRouter access tokens, such as a Kubernetes projected service account token whose audience matches the federation policies. Required when any OpenRouter federation policy id is set.",
			EnvVars: []string{"OPENROUTER_FEDERATION_TOKEN_FILE"},
		},
		&cli.StringFlag{
			Name:    openRouterFederationInferencePolicyFlag,
			Usage:   "OpenRouter federation policy id for customer-facing inference. When set, organizations no longer use their own OpenRouter chat key, and OpenRouter no longer enforces their monthly limit.",
			EnvVars: []string{"OPENROUTER_FEDERATION_INFERENCE_POLICY_ID"},
		},
		&cli.StringFlag{
			Name:    openRouterFederationInternalPolicyFlag,
			Usage:   "OpenRouter federation policy id for platform-initiated inference. When set, organizations no longer use their own OpenRouter internal key, and OpenRouter no longer enforces their monthly limit.",
			EnvVars: []string{"OPENROUTER_FEDERATION_INTERNAL_INFERENCE_POLICY_ID"},
		},
		&cli.StringFlag{
			Name:    openRouterFederationManagementReadPolicyID,
			Usage:   "OpenRouter federation policy id for read-only management requests (key usage and spend). The policy must target a read-only management key.",
			EnvVars: []string{"OPENROUTER_FEDERATION_MANAGEMENT_READ_POLICY_ID"},
		},
	}
}

// newOpenRouterFederation builds the OpenRouter option that authenticates
// with federated access tokens for the identities this process is configured
// for. With no policy id set, the option leaves every credential as it is.
//
// Each identity exchanges on the host its token is presented to: inference
// identities on the partition's inference host, so a regional partition
// obtains its tokens in-region, and the management identity on the
// management host.
func newOpenRouterFederation(c *cli.Context, logger *slog.Logger, guardianPolicy *guardian.Policy, endpoints openrouter.Endpoints) (openrouter.Option, error) {
	source, err := federation.New(
		// The request body carries the workload's identity token, so the
		// exchange is never followed to another location; a redirect is
		// returned as is and rejected as a non-200 response.
		guardianPolicy.PooledClient(guardian.WithDefaultRetryConfig(), guardian.WithCheckRedirect(func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		})),
		federation.Config{
			InferenceTokenURL:  federation.TokenURLFor(endpoints.Inference),
			ManagementTokenURL: federation.TokenURLFor(endpoints.Management),
			SubjectTokenFile:   c.String(openRouterFederationTokenFileFlag),
			PolicyIDs: federation.PolicyIDs{
				Inference:         c.String(openRouterFederationInferencePolicyFlag),
				InferenceInternal: c.String(openRouterFederationInternalPolicyFlag),
				ManagementRead:    c.String(openRouterFederationManagementReadPolicyID),
			},
			Logger: logger,
		},
		time.Now,
	)
	if err != nil {
		return nil, fmt.Errorf("configure OpenRouter federation: %w", err)
	}

	return openrouter.WithFederation(source), nil
}
