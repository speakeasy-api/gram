package gram

import (
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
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
	openRouterFederationInferenceKeyHashFlag   = "openrouter-federation-inference-key-hash"
	openRouterFederationInternalKeyHashFlag    = "openrouter-federation-internal-inference-key-hash"
)

// openRouterFederationFlags configures OpenRouter workload identity
// federation, the only way the server authenticates to OpenRouter outside
// local development. Each policy id admits this workload for one function; a
// workload sets only the ids of the functions it performs.
func openRouterFederationFlags() []cli.Flag {
	return []cli.Flag{
		&cli.StringFlag{
			Name:    openRouterFederationTokenFileFlag,
			Usage:   "Path of the identity token this workload exchanges for OpenRouter access tokens, such as a Kubernetes projected service account token whose audience matches the federation policies. Required when any OpenRouter federation policy id is set.",
			EnvVars: []string{"OPENROUTER_FEDERATION_TOKEN_FILE"},
		},
		&cli.StringFlag{
			Name:    openRouterFederationInferencePolicyFlag,
			Usage:   "OpenRouter federation policy id for customer-facing inference. Required for any process that sends customer-facing inference: organizations have no OpenRouter key of their own. Monthly limits are enforced locally against metered usage.",
			EnvVars: []string{"OPENROUTER_FEDERATION_INFERENCE_POLICY_ID"},
		},
		&cli.StringFlag{
			Name:    openRouterFederationInternalPolicyFlag,
			Usage:   "OpenRouter federation policy id for platform-initiated inference. Required for any process that sends platform-initiated inference: organizations have no OpenRouter key of their own. Monthly limits are enforced locally against metered usage.",
			EnvVars: []string{"OPENROUTER_FEDERATION_INTERNAL_INFERENCE_POLICY_ID"},
		},
		&cli.StringFlag{
			Name:    openRouterFederationManagementReadPolicyID,
			Usage:   "OpenRouter federation policy id for read-only management requests (spend analytics). The policy must target a read-only management key.",
			EnvVars: []string{"OPENROUTER_FEDERATION_MANAGEMENT_READ_POLICY_ID"},
		},
		&cli.StringFlag{
			Name:    openRouterFederationInferenceKeyHashFlag,
			Usage:   "Hash of the shared OpenRouter key the customer-facing inference policy targets. Optional; when set, the daily spend job checks the usage ledger's federated chat usage against OpenRouter's spend for that key. The key must serve only this partition: the ledger holds one partition's usage, and OpenRouter reports the key's spend across every partition using it.",
			EnvVars: []string{"OPENROUTER_FEDERATION_INFERENCE_KEY_HASH"},
		},
		&cli.StringFlag{
			Name:    openRouterFederationInternalKeyHashFlag,
			Usage:   "Hash of the shared OpenRouter key the platform-initiated inference policy targets. Optional; when set, the daily spend job checks the usage ledger's federated internal usage against OpenRouter's spend for that key. The key must serve only this partition: the ledger holds one partition's usage, and OpenRouter reports the key's spend across every partition using it.",
			EnvVars: []string{"OPENROUTER_FEDERATION_INTERNAL_INFERENCE_KEY_HASH"},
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

	sharedKeyHashes := map[openrouter.KeyType]string{
		openrouter.KeyTypeChat:     strings.TrimSpace(c.String(openRouterFederationInferenceKeyHashFlag)),
		openrouter.KeyTypeInternal: strings.TrimSpace(c.String(openRouterFederationInternalKeyHashFlag)),
	}
	for keyType, hash := range sharedKeyHashes {
		if hash == "" {
			continue
		}
		if _, err := hex.DecodeString(hash); err != nil || len(hash) != 64 {
			return nil, fmt.Errorf("configure OpenRouter federation: the shared %s key hash must be 64 hexadecimal characters", keyType)
		}
	}
	// Each key type is compared against its own shared key; one key named for
	// both would be compared against each key type's share of its spend.
	if chat, internal := sharedKeyHashes[openrouter.KeyTypeChat], sharedKeyHashes[openrouter.KeyTypeInternal]; chat != "" && strings.EqualFold(chat, internal) {
		return nil, errors.New("configure OpenRouter federation: the chat and internal shared key hashes name the same key")
	}

	return func(o *openrouter.OpenRouter) {
		openrouter.WithFederation(source)(o)
		openrouter.WithSharedKeyHashes(sharedKeyHashes)(o)
	}, nil
}
