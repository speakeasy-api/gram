package gram

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"
	"github.com/sourcegraph/conc/pool"
	"github.com/urfave/cli/v2"
	"github.com/urfave/cli/v2/altsrc"
	"go.opentelemetry.io/otel"
	"go.temporal.io/sdk/client"
	goahttp "goa.design/goa/v3/http"

	"github.com/speakeasy-api/gram/server/internal/about"
	"github.com/speakeasy-api/gram/server/internal/access"
	"github.com/speakeasy-api/gram/server/internal/access/slackrequests"
	"github.com/speakeasy-api/gram/server/internal/admin"
	"github.com/speakeasy-api/gram/server/internal/agent"
	"github.com/speakeasy-api/gram/server/internal/agentmanagement"
	"github.com/speakeasy-api/gram/server/internal/agents/runtimepolicy"
	"github.com/speakeasy-api/gram/server/internal/aiintegrations"
	"github.com/speakeasy-api/gram/server/internal/anthropicinference"
	"github.com/speakeasy-api/gram/server/internal/assets"
	"github.com/speakeasy-api/gram/server/internal/assistant_platform_mcp_adapter"
	"github.com/speakeasy-api/gram/server/internal/assistantmemories"
	"github.com/speakeasy-api/gram/server/internal/assistants"
	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/auditapi"
	"github.com/speakeasy-api/gram/server/internal/auth"
	"github.com/speakeasy-api/gram/server/internal/auth/assistanttokens"
	"github.com/speakeasy-api/gram/server/internal/auth/deviceagenttoken"
	"github.com/speakeasy-api/gram/server/internal/auth/principalcredential"
	"github.com/speakeasy-api/gram/server/internal/authclients"
	"github.com/speakeasy-api/gram/server/internal/authgate"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/background"
	"github.com/speakeasy-api/gram/server/internal/background/activities"
	risk_analysis "github.com/speakeasy-api/gram/server/internal/background/activities/risk_analysis"
	"github.com/speakeasy-api/gram/server/internal/businessmemory"
	"github.com/speakeasy-api/gram/server/internal/cache"
	"github.com/speakeasy-api/gram/server/internal/catalogpromotion"
	"github.com/speakeasy-api/gram/server/internal/chat"
	"github.com/speakeasy-api/gram/server/internal/chat/analysis"
	"github.com/speakeasy-api/gram/server/internal/chatanalysis"
	"github.com/speakeasy-api/gram/server/internal/chatredact"
	chatsessionssvc "github.com/speakeasy-api/gram/server/internal/chatsessions"
	"github.com/speakeasy-api/gram/server/internal/cliauth"
	"github.com/speakeasy-api/gram/server/internal/commandsearch"
	"github.com/speakeasy-api/gram/server/internal/constants"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/control"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/customdomains"
	"github.com/speakeasy-api/gram/server/internal/dashboards"
	"github.com/speakeasy-api/gram/server/internal/dataexports"
	"github.com/speakeasy-api/gram/server/internal/demoseed/fixture"
	"github.com/speakeasy-api/gram/server/internal/deployments"
	"github.com/speakeasy-api/gram/server/internal/deviceagentversions"
	"github.com/speakeasy-api/gram/server/internal/deviceintegrations"
	"github.com/speakeasy-api/gram/server/internal/deviceprofiles"
	"github.com/speakeasy-api/gram/server/internal/encryption"
	"github.com/speakeasy-api/gram/server/internal/environments"
	"github.com/speakeasy-api/gram/server/internal/external"
	"github.com/speakeasy-api/gram/server/internal/externalcredentials"
	"github.com/speakeasy-api/gram/server/internal/externalkeys"
	"github.com/speakeasy-api/gram/server/internal/externalmcp"
	"github.com/speakeasy-api/gram/server/internal/feature"
	"github.com/speakeasy-api/gram/server/internal/functions"
	"github.com/speakeasy-api/gram/server/internal/hiddenmcpservers"
	"github.com/speakeasy-api/gram/server/internal/hooks"
	"github.com/speakeasy-api/gram/server/internal/httpstream"
	"github.com/speakeasy-api/gram/server/internal/identityapi"
	"github.com/speakeasy-api/gram/server/internal/identityproviderconnections"
	"github.com/speakeasy-api/gram/server/internal/intentpolicies"
	"github.com/speakeasy-api/gram/server/internal/internalsessionissuers"
	"github.com/speakeasy-api/gram/server/internal/jsonwebkeysets"
	"github.com/speakeasy-api/gram/server/internal/k8s"
	"github.com/speakeasy-api/gram/server/internal/keys"
	"github.com/speakeasy-api/gram/server/internal/killswitchapi"
	"github.com/speakeasy-api/gram/server/internal/killswitches"
	"github.com/speakeasy-api/gram/server/internal/litellm"
	"github.com/speakeasy-api/gram/server/internal/litellm/callcache"
	"github.com/speakeasy-api/gram/server/internal/marketplace"
	"github.com/speakeasy-api/gram/server/internal/mcp"
	"github.com/speakeasy-api/gram/server/internal/mcpapproval"
	mcpapprovaladvisories "github.com/speakeasy-api/gram/server/internal/mcpapproval/advisories"
	mcpapprovalcatalog "github.com/speakeasy-api/gram/server/internal/mcpapproval/catalog"
	"github.com/speakeasy-api/gram/server/internal/mcpapproval/domainmeta"
	mcpapprovalevidence "github.com/speakeasy-api/gram/server/internal/mcpapproval/evidence"
	"github.com/speakeasy-api/gram/server/internal/mcpapproval/packagemeta"
	"github.com/speakeasy-api/gram/server/internal/mcpapproval/remoteprobe"
	"github.com/speakeasy-api/gram/server/internal/mcpapproval/repometa"
	"github.com/speakeasy-api/gram/server/internal/mcpauthz"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionattempts"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionhealth"
	"github.com/speakeasy-api/gram/server/internal/mcpendpoints"
	"github.com/speakeasy-api/gram/server/internal/mcpfeedback"
	"github.com/speakeasy-api/gram/server/internal/mcpmetadata"
	mcpmetadata_repo "github.com/speakeasy-api/gram/server/internal/mcpmetadata/repo"
	"github.com/speakeasy-api/gram/server/internal/mcpregistry"
	"github.com/speakeasy-api/gram/server/internal/mcpregistry/catalogreader"
	"github.com/speakeasy-api/gram/server/internal/mcpregistry/catalogue"
	"github.com/speakeasy-api/gram/server/internal/mcpriskscan"
	"github.com/speakeasy-api/gram/server/internal/mcpservers"
	"github.com/speakeasy-api/gram/server/internal/memory"
	"github.com/speakeasy-api/gram/server/internal/metamcp"
	"github.com/speakeasy-api/gram/server/internal/metering"
	"github.com/speakeasy-api/gram/server/internal/middleware"
	"github.com/speakeasy-api/gram/server/internal/networkingress"
	networkingressrepo "github.com/speakeasy-api/gram/server/internal/networkingress/repo"
	"github.com/speakeasy-api/gram/server/internal/o11y"
	"github.com/speakeasy-api/gram/server/internal/oauth/protectedresource"
	oauthregistration "github.com/speakeasy-api/gram/server/internal/oauth/registration"
	"github.com/speakeasy-api/gram/server/internal/oktaresourceconnections"
	"github.com/speakeasy-api/gram/server/internal/oktaserversuggestions"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/openrouterkeys"
	"github.com/speakeasy-api/gram/server/internal/organizations"
	"github.com/speakeasy-api/gram/server/internal/organizations/orgprovision"
	"github.com/speakeasy-api/gram/server/internal/orgencryptionapi"
	otelsvc "github.com/speakeasy-api/gram/server/internal/otel"
	"github.com/speakeasy-api/gram/server/internal/platformmcp"
	"github.com/speakeasy-api/gram/server/internal/platformmcp/localfixture"
	"github.com/speakeasy-api/gram/server/internal/platformmcp/memoryeval/evalrun"
	"github.com/speakeasy-api/gram/server/internal/platformtools"
	platformtoolsruntime "github.com/speakeasy-api/gram/server/internal/platformtools/runtime"
	platformskills "github.com/speakeasy-api/gram/server/internal/platformtools/skills"
	platformslack "github.com/speakeasy-api/gram/server/internal/platformtools/slack"
	"github.com/speakeasy-api/gram/server/internal/plugins"
	pluginsrepo "github.com/speakeasy-api/gram/server/internal/plugins/repo"
	"github.com/speakeasy-api/gram/server/internal/productfeatures"
	"github.com/speakeasy-api/gram/server/internal/projects"
	"github.com/speakeasy-api/gram/server/internal/rag"
	"github.com/speakeasy-api/gram/server/internal/ratelimit"
	"github.com/speakeasy-api/gram/server/internal/remotemcp"
	"github.com/speakeasy-api/gram/server/internal/remotesessions"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/identitychaining"
	"github.com/speakeasy-api/gram/server/internal/requestorigin"
	"github.com/speakeasy-api/gram/server/internal/resources"
	"github.com/speakeasy-api/gram/server/internal/risk"
	"github.com/speakeasy-api/gram/server/internal/risk/analysisstatus"
	"github.com/speakeasy-api/gram/server/internal/risk/approval"
	"github.com/speakeasy-api/gram/server/internal/risk/approval/slackapproval"
	"github.com/speakeasy-api/gram/server/internal/risk/celenv"
	"github.com/speakeasy-api/gram/server/internal/risk/chatfindings"
	riskchrepo "github.com/speakeasy-api/gram/server/internal/risk/chrepo"
	"github.com/speakeasy-api/gram/server/internal/risk/policybypass"
	"github.com/speakeasy-api/gram/server/internal/risk/policycore"
	"github.com/speakeasy-api/gram/server/internal/risk/presetlib"
	"github.com/speakeasy-api/gram/server/internal/scanners"
	"github.com/speakeasy-api/gram/server/internal/scanners/customruleanalyzer"
	"github.com/speakeasy-api/gram/server/internal/scanners/promptinjection"
	"github.com/speakeasy-api/gram/server/internal/scanners/promptpolicy"
	ppopenrouter "github.com/speakeasy-api/gram/server/internal/scanners/promptpolicy/openrouter"
	"github.com/speakeasy-api/gram/server/internal/secretscanning"
	"github.com/speakeasy-api/gram/server/internal/shadowmcp"
	"github.com/speakeasy-api/gram/server/internal/shadowmcp/admission"
	"github.com/speakeasy-api/gram/server/internal/sigint"
	"github.com/speakeasy-api/gram/server/internal/skillefficacy"
	"github.com/speakeasy-api/gram/server/internal/skills"
	"github.com/speakeasy-api/gram/server/internal/skills/efficacy"
	"github.com/speakeasy-api/gram/server/internal/slackapp"
	"github.com/speakeasy-api/gram/server/internal/slackdirectoryconnections"
	"github.com/speakeasy-api/gram/server/internal/slackdm"
	"github.com/speakeasy-api/gram/server/internal/spendrules"
	spendcelenv "github.com/speakeasy-api/gram/server/internal/spendrules/celenv"
	tm "github.com/speakeasy-api/gram/server/internal/telemetry"
	"github.com/speakeasy-api/gram/server/internal/telemetry/analytics"
	telemetryrepo "github.com/speakeasy-api/gram/server/internal/telemetry/repo"
	"github.com/speakeasy-api/gram/server/internal/templates"
	ghclient "github.com/speakeasy-api/gram/server/internal/thirdparty/github"
	"github.com/speakeasy-api/gram/server/internal/thirdparty/loops"
	"github.com/speakeasy-api/gram/server/internal/thirdparty/okta"
	"github.com/speakeasy-api/gram/server/internal/thirdparty/openrouter"
	slackapi "github.com/speakeasy-api/gram/server/internal/thirdparty/slack/api"
	slack_client "github.com/speakeasy-api/gram/server/internal/thirdparty/slack/client"
	"github.com/speakeasy-api/gram/server/internal/thirdparty/workos"
	"github.com/speakeasy-api/gram/server/internal/tokenexchange"
	"github.com/speakeasy-api/gram/server/internal/tools"
	"github.com/speakeasy-api/gram/server/internal/toolsets"
	"github.com/speakeasy-api/gram/server/internal/trialemails"
	"github.com/speakeasy-api/gram/server/internal/triggers"
	"github.com/speakeasy-api/gram/server/internal/tunneledmcp"
	"github.com/speakeasy-api/gram/server/internal/tunnelmetrics"
	"github.com/speakeasy-api/gram/server/internal/unproxiedmcp"
	"github.com/speakeasy-api/gram/server/internal/usage"
	"github.com/speakeasy-api/gram/server/internal/usersessions"
	"github.com/speakeasy-api/gram/server/internal/usersessions/authserver"
	"github.com/speakeasy-api/gram/server/internal/variations"
	"github.com/speakeasy-api/gram/server/internal/widgets"
	"github.com/speakeasy-api/gram/server/internal/workloadpolicy"
	"github.com/speakeasy-api/gram/tunnel/route"
)

const (
	localPlatformMCPMarketplaceToken = "local-platform-mcp-marketplace-000000000000"
	localPlatformMCPMarketplaceOwner = "local-platform-mcp"
	localPlatformMCPMarketplaceRepo  = "platform-mcp"
)

type localMarketplaceResolver struct {
	projectRepositories marketplace.Resolver
}

func (r localMarketplaceResolver) Resolve(ctx context.Context, token string) (marketplace.Upstream, error) {
	if token == localPlatformMCPMarketplaceToken {
		return marketplace.Upstream{
			Token:       token,
			Owner:       localPlatformMCPMarketplaceOwner,
			Repo:        localPlatformMCPMarketplaceRepo,
			AccessToken: "",
		}, nil
	}
	upstream, err := r.projectRepositories.Resolve(ctx, token)
	if err != nil {
		return marketplace.Upstream{}, fmt.Errorf("resolve project marketplace: %w", err)
	}
	return upstream, nil
}

func localPlatformMCPMarketplaceURL(serverURL string) string {
	return strings.TrimRight(serverURL, "/") + marketplace.RoutePrefix + localPlatformMCPMarketplaceToken + ".git"
}

func validateServerURL(serverURL *url.URL, environment string) error {
	if serverURL == nil || serverURL.Host == "" || (serverURL.Scheme != "http" && serverURL.Scheme != "https") {
		return errors.New("must be an absolute HTTP(S) URL")
	}
	if serverURL.User != nil || serverURL.RawQuery != "" || serverURL.ForceQuery || serverURL.Fragment != "" {
		return errors.New("userinfo, query, and fragment are not allowed")
	}
	if environment != "local" && serverURL.Scheme != "https" {
		return errors.New("HTTPS is required outside local development")
	}
	if _, err := requestorigin.CanonicalHost(serverURL.Host); err != nil {
		return fmt.Errorf("invalid host: %w", err)
	}
	return nil
}

func isLocalPlatformMCPMarketplaceRoute(r *http.Request) bool {
	return strings.HasPrefix(r.URL.Path, marketplace.RoutePrefix+localPlatformMCPMarketplaceToken+".git/")
}

// restoreLocalPluginRepositories repairs marketplace rows created before the
// persistent local publisher existed. Current snapshots survive restarts and
// are left untouched, preserving their embedded local API keys.
func restoreLocalPluginRepositories(
	ctx context.Context,
	logger *slog.Logger,
	db *pgxpool.Pool,
	localPublisher *localfixture.InMemoryGitHubPublisher,
	pluginPublisher *plugins.Service,
) error {
	queries := pluginsrepo.New(db)
	after := uuid.Nil
	for {
		candidates, err := queries.ListPluginPublishCandidates(ctx, pluginsrepo.ListPluginPublishCandidatesParams{
			AfterProjectID: after,
			ResultLimit:    100,
		})
		if err != nil {
			return fmt.Errorf("list plugin publish candidates: %w", err)
		}
		if len(candidates) == 0 {
			return nil
		}

		for _, candidate := range candidates {
			connection, err := queries.GetGitHubConnection(ctx, candidate.ProjectID)
			if errors.Is(err, pgx.ErrNoRows) {
				continue
			}
			if err != nil {
				return fmt.Errorf("get plugin connection for project %s: %w", candidate.ProjectID, err)
			}
			if files, err := localPublisher.MainBranchFiles(ctx, connection.RepoOwner, connection.RepoName); err == nil && len(files) > 0 {
				continue
			} else if err != nil && !errors.Is(err, ghclient.ErrRepoNotFound) {
				return fmt.Errorf("read local plugin repository for project %s: %w", candidate.ProjectID, err)
			}

			if _, err := pluginPublisher.PublishProject(ctx, plugins.PublishProjectInput{
				ProjectID:            candidate.ProjectID,
				CreatedByUserID:      "",
				CommitMessage:        "Restore local plugin marketplace",
				SkipIfUnchanged:      false,
				IncludePausedPlugins: false,
			}); err != nil {
				logger.WarnContext(ctx, "restore local plugin repository",
					attr.SlogProjectID(candidate.ProjectID.String()),
					attr.SlogError(err),
				)
			}
		}

		after = candidates[len(candidates)-1].ProjectID
		if len(candidates) < 100 {
			return nil
		}
	}
}

// shutdownDrainTimeout is how long srv.Shutdown waits for in-flight requests
// to complete on SIGTERM before the process exits. MCP tool calls, resource
// reads and relayed requests are not left to run it out: requestInterruptAfter
// answers them first, so this only has to cover the rest of an endpoint's work
// plus writing and recording those answers.
//
// Note: the effective drain is also bounded by infrastructure settings such as
// terminationGracePeriodSeconds in Kubernetes. The MCP service drains for up to
// this plus probeDrainTimeout plus its 15s upstream refresh drain, about 95s,
// so the grace period must exceed that for the full window to be honored.
const shutdownDrainTimeout = 60 * time.Second

// requestInterruptAfter is how long after SIGTERM an MCP request (a relayed
// remote MCP request, or a tool call or resource read the gateway runs itself)
// may keep running before it is cancelled and answered with a JSON-RPC error.
// It leaves 15s of shutdownDrainTimeout to write those errors, cancel the
// upstream calls, record the interrupted calls, and let handlers return before
// the deadline cancels whatever is left.
const requestInterruptAfter = 45 * time.Second

func networkIngressLifecycleDeliveryReady(reconcileQueue, temporalQueue string, devSingleProcess bool) (bool, error) {
	if reconcileQueue == "" {
		return false, nil
	}
	if devSingleProcess && reconcileQueue != temporalQueue {
		return false, fmt.Errorf("dev-single-process requires private ingress reconciliation task queue %q to match Temporal task queue %q", reconcileQueue, temporalQueue)
	}
	return true, nil
}

// networkIngressAdmissionReady verifies that lifecycle requests have a
// configured consumer path. A separate queue is owned by the dedicated worker;
// a shared queue becomes ready only after this process registers the reconciler.
func networkIngressAdmissionReady(reconcileQueue, temporalQueue string, lifecycleReady, temporalConfigured bool) bool {
	return lifecycleReady && temporalConfigured && reconcileQueue != temporalQueue
}

// probeDrainTimeout bounds the wait for automatic remote-session verifications
// after the HTTP drain; each probe is already bounded by its ValidationTimeout.
const probeDrainTimeout = 20 * time.Second

func mcpRuntimeFlags() []cli.Flag {
	flags := []cli.Flag{
		pluginPublicationEmitFlag(),
		platformHostsCLIFlag(),
		&cli.StringFlag{
			Name:    "google-userinfo-url",
			Usage:   "Google OpenID Connect userinfo endpoint used to confirm a Google sign-in's Workspace domain. Leave unset in production.",
			EnvVars: []string{"GRAM_GOOGLE_USERINFO_URL"},
		},
		&cli.StringFlag{
			Name:    "openai-apps-challenge-token",
			Usage:   "Token served at /.well-known/openai-apps-challenge on the platform hosts, for OpenAI's app directory domain verification. Empty serves not found.",
			EnvVars: []string{"GRAM_OPENAI_APPS_CHALLENGE_TOKEN"},
		},
		&cli.StringFlag{
			Name:    "mcp-registry-auth",
			Usage:   "Proof record served at /.well-known/mcp-registry-auth on the platform hosts, for the official MCP registry's HTTP ownership check (\"v=MCPv1; k=ed25519; p=<public key>\"). Empty serves not found.",
			EnvVars: []string{"GRAM_MCP_REGISTRY_AUTH"},
		},
		&cli.StringFlag{
			Name:    "presidio-analyzer-url",
			Usage:   "Base URL of the Presidio Analyzer service (e.g. http://presidio-analyzer:3000). Empty disables PII scanning.",
			EnvVars: []string{"PRESIDIO_ANALYZER_URL"},
		},
		&cli.StringFlag{
			Name:    "authentication-host-url",
			Usage:   "Base URL of the alternate authentication host. It serves the per-server MCP OAuth authorization server, kept apart from MCP traffic. Issuers opt in to announcing it. Empty disables it.",
			EnvVars: []string{"GRAM_AUTHENTICATION_HOST_URL"},
		},
		&cli.BoolFlag{
			Name:    "registry-discovery-enabled",
			Usage:   "Expose authenticated discovery-only registry preview",
			EnvVars: []string{"GRAM_REGISTRY_DISCOVERY_ENABLED"},
			Value:   false,
		},
		&cli.BoolFlag{
			Name:    "network-ingress-enabled",
			Usage:   "Enable private network ingress rollout entry points",
			EnvVars: []string{"GRAM_NETWORK_INGRESS_ENABLED"},
			Value:   false,
		},

		&cli.StringFlag{
			Name:     "server-url",
			Usage:    "The public URL of the server",
			EnvVars:  []string{"GRAM_SERVER_URL"},
			Required: true,
		},
		&cli.StringFlag{
			Name:     "environment",
			Usage:    "The current server environment", // local, dev, prod
			Required: true,
			EnvVars:  []string{"GRAM_ENVIRONMENT"},
		},

		&cli.StringFlag{
			Name:    "control-address",
			Value:   ":8081",
			Usage:   "HTTP address to listen on",
			EnvVars: []string{"GRAM_CONTROL_ADDRESS"},
		},
		controlDebugEndpointsCLIFlag(),
		&cli.StringFlag{
			Name:     "site-url",
			Usage:    "The URL of the site",
			EnvVars:  []string{"GRAM_SITE_URL"},
			Required: true,
		},
		&cli.StringFlag{Name: "slack-client-id", EnvVars: []string{"SLACK_CLIENT_ID"}, Usage: "OAuth client ID for the Speakeasy Slack app"},
		&cli.StringFlag{Name: "slack-client-secret", EnvVars: []string{"SLACK_CLIENT_SECRET"}, Usage: "OAuth client secret for the Speakeasy Slack app"},
		&cli.StringFlag{Name: "slack-signing-secret", EnvVars: []string{"SLACK_SIGNING_SECRET"}, Usage: "Signing secret of the Speakeasy Slack app, which verifies clicks on approval request DMs"},

		&cli.StringFlag{
			Name:     "database-url",
			Usage:    "Database URL",
			EnvVars:  []string{"GRAM_DATABASE_URL"},
			Required: true,
		},
		&cli.BoolFlag{
			Name:    "unsafe-db-log",
			Usage:   "Turn on unsafe database logging. WARNING: This will log all database queries and data to the console.",
			EnvVars: []string{"GRAM_UNSAFE_DB_LOG"},
			Value:   false,
		},
		&cli.StringFlag{
			Name:     "idp-base-url",
			Usage:    "OIDC identity provider base URL (e.g. http://localhost:35291/oauth2-1)",
			EnvVars:  []string{"GRAM_IDP_BASE_URL"},
			Required: true,
		},
		&cli.StringFlag{
			Name:     "idp-client-id",
			Usage:    "OIDC client ID for the identity provider",
			EnvVars:  []string{"GRAM_IDP_CLIENT_ID"},
			Required: true,
		},
		&cli.StringFlag{
			Name:    "idp-client-secret",
			Usage:   "Client secret for identity-provider API calls",
			EnvVars: []string{"GRAM_IDP_CLIENT_SECRET"},
		},
		&cli.StringFlag{
			Name:    "devidp-backend",
			Usage:   "Local dev-idp backend",
			EnvVars: []string{"GRAM_DEVIDP_BACKEND"},
			Hidden:  true,
		},
		&cli.StringFlag{
			Name:    "demoseed-fixture-devidp-url",
			Usage:   "Local dev-idp URL whose tokens the demo seed MCP fixture's Enterprise Sign-In endpoint takes (empty: not served)",
			EnvVars: []string{"GRAM_DEVIDP_EXTERNAL_URL"},
			Hidden:  true,
		},
		&cli.BoolFlag{
			Name:    "with-otel-tracing",
			Usage:   "Enable OpenTelemetry traces",
			EnvVars: []string{"GRAM_ENABLE_OTEL_TRACES"},
		},
		&cli.BoolFlag{
			Name:    "with-otel-metrics",
			Usage:   "Enable OpenTelemetry metrics",
			EnvVars: []string{"GRAM_ENABLE_OTEL_METRICS"},
		},
		&cli.StringFlag{
			Name:     "assets-backend",
			Usage:    "The backend to use for managing assets",
			EnvVars:  []string{"GRAM_ASSETS_BACKEND"},
			Required: true,
			Action: func(c *cli.Context, val string) error {
				if val != "fs" && val != "gcs" {
					return fmt.Errorf("invalid assets backend: %s", val)
				}
				return nil
			},
		},
		&cli.StringFlag{
			Name:     "assets-uri",
			Usage:    "The location of the assets backend to connect to",
			EnvVars:  []string{"GRAM_ASSETS_URI"},
			Required: true,
		},
		&cli.StringFlag{
			Name:     "encryption-key",
			Usage:    "Key for App level AES encryption/decyryption",
			Required: true,
			EnvVars:  []string{"GRAM_ENCRYPTION_KEY"},
		},
		&cli.StringFlag{Name: "authz-private-key", Usage: "PKCS#8 RSA private PEM for private-tunnel caller assertions", EnvVars: []string{"GRAM_AUTHZ_PRIVATE_KEY"}},
		&cli.StringFlag{Name: "authz-public-keys", Usage: "SubjectPublicKeyInfo RSA PEM bundle for caller assertion verification and rotation", EnvVars: []string{"GRAM_AUTHZ_PUBLIC_KEYS"}},
		&cli.StringFlag{Name: "authz-issuer-url", Usage: "AICP issuer origin for this deployment", EnvVars: []string{"GRAM_AUTHZ_ISSUER_URL"}},
		&cli.StringFlag{
			Name:     usersessions.JWTSigningKeyFlag,
			Usage:    "Key for JWT signing",
			Required: true,
			EnvVars:  []string{"GRAM_JWT_SIGNING_KEY"},
		},
		&cli.StringFlag{
			Name:    "openrouter-dev-key",
			Usage:   "Dev API key for OpenRouter (primarily for local development) - https://openrouter.ai/settings/keys",
			EnvVars: []string{"OPENROUTER_DEV_KEY"},
		},
		intentPoliciesKeyFlag,
		&cli.StringFlag{
			Name:     "tunnel-forward-token",
			Usage:    "Shared secret presented to the tunnel gateway forward listener to authenticate gram-server",
			Required: true,
			EnvVars:  []string{"GRAM_TUNNEL_FORWARD_TOKEN"},
		},
		&cli.StringSliceFlag{
			Name:    "tunnel-gateway-cidr-blocks",
			Usage:   "CIDR blocks the tunnel gateway advertise addresses live in (cluster pod range). Allowlisted past the guardian egress policy for tunnel forwards only; unset means tunnels to private addresses fail closed",
			EnvVars: []string{"GRAM_TUNNEL_GATEWAY_CIDR_BLOCKS"},
		},
		&cli.IntFlag{
			Name:    "public-tunnels-live-session-cap",
			Usage:   "Maximum concurrently tracked anonymous MCP sessions per tunnel (0 uses the built-in default)",
			EnvVars: []string{"GRAM_PUBLIC_TUNNELS_LIVE_SESSION_CAP"},
		},
		&cli.DurationFlag{
			Name:    "meta-member-call-timeout",
			Usage:   "Deadline for one gateway member upstream call, handshake included (0 uses the built-in default)",
			EnvVars: []string{"GRAM_META_MEMBER_CALL_TIMEOUT"},
		},
		&cli.DurationFlag{
			Name:    "stream-max-age",
			Usage:   "How long a long-lived SSE response (MCP streams, chat turn streams) may stay open before the server ends it with an SSE retry hint for the client to reconnect. Must stay under the load balancer's response deadline; zero or negative leaves streams open until they end on their own",
			EnvVars: []string{"GRAM_STREAM_MAX_AGE"},
			Value:   httpstream.DefaultMaxAge,
		},
		&cli.DurationFlag{
			Name:    "remote-session-recheck-interval",
			Usage:   "How long an idle remote session with no refresh token goes between keepalive re-checks of its stored credential; zero or negative disables the sweep",
			EnvVars: []string{"GRAM_REMOTE_SESSION_RECHECK_INTERVAL"},
			Value:   mcp.DefaultRemoteSessionRecheckInterval,
		},
		remoteSessionRefreshRolloutAtCLIFlag(),

		&cli.StringFlag{
			Name:    "temporal-address",
			Usage:   "Address of the Temporal server",
			EnvVars: []string{"TEMPORAL_ADDRESS"},
		},
		&cli.StringFlag{
			Name:    "temporal-namespace",
			Usage:   "Namespace of the Temporal server",
			EnvVars: []string{"TEMPORAL_NAMESPACE"},
		},
		&cli.StringFlag{
			Name:    "temporal-task-queue",
			Usage:   "Task queue of the Temporal server",
			EnvVars: []string{"TEMPORAL_TASK_QUEUE"},
			Value:   "main",
		},
		&cli.StringFlag{
			Name:    "temporal-client-cert",
			Usage:   "Client cert of the Temporal server",
			EnvVars: []string{"TEMPORAL_CLIENT_CERT"},
		},
		&cli.StringFlag{
			Name:    "temporal-client-key",
			Usage:   "Client key of the Temporal server",
			EnvVars: []string{"TEMPORAL_CLIENT_KEY"},
		},
		&cli.BoolFlag{
			Name:    "dev-single-process",
			Usage:   "Run the server and worker in a single process for local development",
			EnvVars: []string{"GRAM_SINGLE_PROCESS"},
			Value:   false,
		},
		&cli.StringFlag{
			Name:     "pylon-verification-secret",
			Usage:    "The identity verification secret for pylon",
			EnvVars:  []string{"PYLON_VERIFICATION_SECRET"},
			Required: false,
		},
		&cli.StringFlag{
			Name:     "polar-api-key",
			Usage:    "The polar API key",
			EnvVars:  []string{"POLAR_API_KEY"},
			Required: false,
		},
		&cli.StringFlag{
			Name:     "polar-webhook-secret",
			Usage:    "The polar webhook secret",
			EnvVars:  []string{"POLAR_WEBHOOK_SECRET"},
			Required: false,
		},
		altsrc.NewStringFlag(&cli.StringFlag{
			Name:     "polar-product-id-free",
			Aliases:  []string{"polar.product_id_basic"},
			Usage:    "The product ID of the free tier in Polar",
			EnvVars:  []string{"POLAR_PRODUCT_ID_FREE"},
			Required: false,
		}),
		altsrc.NewStringFlag(&cli.StringFlag{
			Name:     "polar-product-id-pro",
			Aliases:  []string{"polar.product_id_pro"},
			Usage:    "The product ID of the pro tier in Polar",
			EnvVars:  []string{"POLAR_PRODUCT_ID_PRO"},
			Required: false,
		}),
		altsrc.NewStringFlag(&cli.StringFlag{
			Name:     "polar-meter-id-tool-calls",
			Aliases:  []string{"polar.meter_id_tool_calls"},
			Usage:    "The ID of the tool calls meter in Polar",
			EnvVars:  []string{"POLAR_METER_ID_TOOL_CALLS"},
			Required: false,
		}),
		altsrc.NewStringFlag(&cli.StringFlag{
			Name:     "polar-meter-id-servers",
			Aliases:  []string{"polar.meter_id_servers"},
			Usage:    "The ID of the servers meter in Polar",
			EnvVars:  []string{"POLAR_METER_ID_SERVERS"},
			Required: false,
		}),
		altsrc.NewStringFlag(&cli.StringFlag{
			Name:     "polar-meter-id-credits",
			Aliases:  []string{"polar.meter_id_credits"},
			Usage:    "The ID of the credits meter in Polar",
			EnvVars:  []string{"POLAR_METER_ID_CREDITS"},
			Required: false,
		}),
		altsrc.NewStringFlag(&cli.StringFlag{
			Name:     "polar-product-id-assistants",
			Aliases:  []string{"polar.product_id_assistants"},
			Usage:    "The product ID granting the assistants benefit in Polar (auto-attached on assistants-disposition signup)",
			EnvVars:  []string{"POLAR_PRODUCT_ID_ASSISTANTS"},
			Required: false,
		}),
		&cli.StringSliceFlag{
			Name:     "polar-product-ids-topup",
			Usage:    "Product IDs of one-time credit top-up packs in Polar",
			EnvVars:  []string{"POLAR_PRODUCT_IDS_TOPUP"},
			Required: false,
		},
		&cli.StringSliceFlag{
			Name:     "disallowed-cidr-blocks",
			Usage:    "List of CIDR blocks to block for SSRF protection",
			EnvVars:  []string{"GRAM_DISALLOWED_CIDR_BLOCKS"},
			Required: false,
		},
		internalCatalogFlag(),
		internalCatalogDomainFlag(),
		&cli.PathFlag{
			Name:     "config-file",
			Usage:    "Path to a config file to load. Supported formats are JSON, TOML and YAML.",
			EnvVars:  []string{"GRAM_CONFIG_FILE"},
			Required: false,
		},
		&cli.StringFlag{
			Name:     "workos-endpoint",
			Usage:    "Base URL for WorkOS API calls. Leave unset for production (defaults to https://api.workos.com); set to the dev-idp's /workos surface for local development.",
			EnvVars:  []string{"WORKOS_API_URL"},
			Required: false,
		},
	}
	flags = append(flags, stripeFlags()...)
	flags = append(flags, redisFlags()...)
	flags = append(flags, clickHouseFlags()...)
	flags = append(flags, functionsFlags()...)
	flags = append(flags, assistantRuntimeFlags()...)
	flags = append(flags, codeRuntimeFlags()...)
	flags = append(flags, posthogFlags()...)
	flags = append(flags, gcpFlags()...)
	flags = append(flags, identityProviderConnectionFlags()...)
	flags = append(flags, orgEncryptionFlags()...)
	flags = append(flags, callbackOriginFlags()...)
	flags = append(flags, orgDefaultHostFlags()...)
	flags = append(flags, staffFlags()...)
	flags = append(flags, openRouterFederationFlags()...)
	return flags
}

func serverFlags() []cli.Flag {
	flags := append(mcpRuntimeFlags(),
		&cli.StringFlag{Name: "address", Value: ":8080", Usage: "HTTP address to listen on", EnvVars: []string{"GRAM_SERVER_ADDRESS"}},
		&cli.StringFlag{Name: "ssl-key-file", Usage: "The SSL key file path to use for the server", EnvVars: []string{"GRAM_SSL_KEY_FILE"}},
		&cli.StringFlag{Name: "ssl-cert-file", Usage: "The SSL certificate file path to use for the server", EnvVars: []string{"GRAM_SSL_CERT_FILE"}},
		&cli.StringFlag{Name: "github-evidence-token", Usage: "GitHub API token for MCP evidence repository lookups", EnvVars: []string{"GRAM_GITHUB_EVIDENCE_TOKEN"}},
		&cli.StringFlag{
			Name:     "loops-api-key",
			Usage:    "Loops API key for workflows, contacts, and legacy transactional delivery.",
			EnvVars:  []string{"LOOPS_API_KEY"},
			Required: false,
		},
		&cli.StringFlag{Name: "email-provider", Usage: "Transactional email provider: loops or resend", EnvVars: []string{"GRAM_EMAIL_PROVIDER"}, Value: "loops"},
		&cli.StringFlag{Name: "resend-api-key", Usage: "Resend API key for transactional email delivery", EnvVars: []string{"RESEND_API_KEY"}},
		&cli.StringFlag{Name: "email-from", Usage: "Explicit transactional sender address (required for Resend)", EnvVars: []string{"GRAM_EMAIL_FROM"}},
		&cli.StringFlag{Name: "email-reply-to", Usage: "Transactional reply-to address (required for Resend)", EnvVars: []string{"GRAM_EMAIL_REPLY_TO"}},
		&cli.StringFlag{
			Name:     "email-template-ids",
			Usage:    "JSON mapping of application email template keys to environment-specific Loops IDs",
			EnvVars:  []string{"GRAM_EMAIL_TEMPLATE_IDS"},
			Required: false,
		},
		&cli.StringFlag{
			Name:     "workos-webhook-secret",
			Usage:    "WorkOS webhook signing secret for validating incoming webhook payloads",
			EnvVars:  []string{"WORKOS_WEBHOOK_SECRET"},
			Required: false,
		},
	)

	flags = append(flags, catalogPromotionFlags()...)
	flags = append(flags, customDomainFlags()...)
	flags = append(flags, networkIngressQueueFlags()...)
	flags = append(flags, networkIngressProviderFlags()...)
	flags = append(flags, pluginsFlags()...)
	flags = append(flags, svixFlags()...)
	flags = append(flags, riskReconcileFlags()...)
	flags = append(flags, riskLLMFlags()...)
	return flags
}

func newStartCommand() *cli.Command {
	var shutdownFuncs []func(context.Context) error
	dbClose := func() {}
	clickhouseShutdown := noopShutdown
	clickhouseReadShutdown := noopShutdown
	flags := append(serverFlags(), clickHouseReadFlags()...)
	flags = append(flags, transcriptFlags()...)

	return &cli.Command{
		Name:  "start",
		Usage: "Start the Speakeasy API server",
		Flags: flags,
		Action: func(c *cli.Context) error {
			refreshPolicy, err := remoteSessionRefreshPolicy(c)
			if err != nil {
				return err
			}
			serviceName := "gram-server"
			componentName := "server"
			serviceEnv := c.String("environment")
			appinfo := o11y.PullAppInfo(c.Context)
			appinfo.Command = "start"
			logger := PullLogger(c.Context).With(
				attr.SlogComponent(componentName),
				attr.SlogServiceName(serviceName),
				attr.SlogServiceVersion(shortGitSHA()),
				attr.SlogServiceEnv(serviceEnv),
			)
			slog.SetDefault(logger)

			customDomainARecords, err := customDomainARecordsFromCLI(c)
			if err != nil {
				return err
			}
			customDomainTargetSuffix, err := customDomainTargetSuffixFromCLI(c)
			if err != nil {
				return err
			}

			if serviceEnv == "local" {
				scanners.EnableRuleIDFormatEnforcement()
			}

			ctx, cancel := context.WithCancel(c.Context)
			defer cancel()

			shutdown, err := o11y.SetupOTelSDK(ctx, logger, o11y.SetupOTelSDKOptions{
				ServiceName:    serviceName,
				ServiceVersion: shortGitSHA(),
				GitSHA:         GitSHA,
				Partition:      PullPartition(ctx),
				EnableTracing:  c.Bool("with-otel-tracing"),
				EnableMetrics:  c.Bool("with-otel-metrics"),
			})
			if err != nil {
				return fmt.Errorf("setup opentelemetry sdk: %w", err)
			}
			shutdownFuncs = append(shutdownFuncs, shutdown)

			tracerProvider := otel.GetTracerProvider()
			meterProvider := otel.GetMeterProvider()

			db, err := newDBClient(ctx, logger, meterProvider, c.String("database-url"), dbClientOptions{
				enableUnsafeLogging: c.Bool("unsafe-db-log"),
			})
			if err != nil {
				return fmt.Errorf("failed to connect to database: %w", err)
			}
			dbClose = db.Close
			aiCatalog, stopAICatalog, err := startAICatalog(ctx, db, logger, meterProvider)
			if err != nil {
				return err
			}
			defer stopAICatalog()

			chDB, shutdown, err := newClickhouseClient(ctx, logger, c)
			if err != nil {
				return fmt.Errorf("failed to connect to clickhouse database: %w", err)
			}
			clickhouseShutdown = shutdown

			// Dashboard and billing reads run on the read replica so a write surge
			// on the primary cannot starve them. Every ClickHouse write stays on chDB.
			var chReadDB clickhouse.Conn
			chReadDB, shutdown, err = newClickhouseReadClient(ctx, logger, c)
			if err != nil {
				return fmt.Errorf("failed to connect to clickhouse read replica: %w", err)
			}
			clickhouseReadShutdown = shutdown

			riskFingerprinter, err := parseOptionalPepperKeyRing(ctx, logger, c.String("risk-fingerprint-pepper-keyring"))
			if err != nil {
				return err
			}

			err = o11y.StartObservers(meterProvider, db)
			if err != nil {
				return fmt.Errorf("failed to create observers: %w", err)
			}

			assetStorage, shutdown, err := newAssetStorage(ctx, logger, assetStorageOptions{
				assetsBackend: c.String("assets-backend"),
				assetsURI:     c.String("assets-uri"),
			})
			if err != nil {
				return fmt.Errorf("failed to initialize asset storage: %w", err)
			}
			shutdownFuncs = append(shutdownFuncs, shutdown)

			redisClient, err := newRedisClient(ctx, redisClientOptions{
				redisAddr:     c.String("redis-cache-addr"),
				redisPassword: c.String("redis-cache-password"),
				redisCA:       redisCacheCA(c),
				enableTracing: c.Bool("redis-enable-tracing"),
			})
			if err != nil {
				return fmt.Errorf("failed to connect to redis: %w", err)
			}

			guardianPolicy, err := newGuardianPolicy(c, logger, tracerProvider, meterProvider, redisClient)
			if err != nil {
				return err
			}

			identityDeps, err := newServerIdentity(ctx, c, logger, tracerProvider, db, redisClient, guardianPolicy)
			if err != nil {
				return err
			}
			posthogClient, featureFlags := identityDeps.Posthog, identityDeps.Features
			authz.SetUpstreamSelectorWriteGate(feature.UpstreamSelectorWrites(featureFlags))
			workosClient, stripeClient := identityDeps.WorkOS, identityDeps.Stripe
			billingRepo, billingTracker := identityDeps.Billing, identityDeps.BillingTracker
			productFeatures, siteURL := identityDeps.ProductFeatures, identityDeps.SiteURL
			growthEmitter, identityResolver := identityDeps.Growth, identityDeps.Identity
			sessionManager, chatSessionsManager := identityDeps.Sessions, identityDeps.ChatSessions
			authzProvisioner := authz.NewProvisioner(db)
			var backgroundWorkOSClient activities.WorkOSClient = workosClient
			if !identityDeps.WorkOSAvailable {
				backgroundWorkOSClient = workos.NewStubClient()
			}

			encryptionClient, err := encryption.New(c.String("encryption-key"))
			if err != nil {
				return fmt.Errorf("failed to create encryption client: %w", err)
			}
			logger.InfoContext(ctx, "encryption key loaded", attr.SlogEncryptionKeyFingerprint(encryptionClient.Fingerprint()))

			mcpMetadataRepo := mcpmetadata_repo.New(db)
			env := environments.NewEnvironmentEntries(logger, db, encryptionClient, mcpMetadataRepo)

			temporalEnv, shutdown, err := newTemporalClient(logger, meterProvider, temporalClientOptions{
				address:      c.String("temporal-address"),
				namespace:    c.String("temporal-namespace"),
				taskQueue:    c.String("temporal-task-queue"),
				certPEMBlock: []byte(c.String("temporal-client-cert")),
				keyPEMBlock:  []byte(c.String("temporal-client-key")),
			})
			if err != nil {
				return fmt.Errorf("failed to create temporal client: %w", err)
			}
			if temporalEnv == nil && c.Bool("dev-single-process") {
				return errors.New("dev-single-process requires temporal configuration")
			}

			temporalHealth := []*o11y.NamedResource[client.Client]{}
			if temporalEnv != nil {
				shutdownFuncs = append(shutdownFuncs, shutdown)
				temporalHealth = append(temporalHealth, &o11y.NamedResource[client.Client]{Name: "default", Resource: temporalEnv.Client()})
			}

			auditLogger := newAuditLogger()

			gcpIdentity := newGCPIdentity(ctx, logger, c)
			orgEncryption, err := newOrgEncryption(ctx, logger, c, db, gcpIdentity, auditLogger, meterProvider)
			if err != nil {
				return err
			}
			aiProviderKeys := orgEncryption.AIProviderKeys(logger, encryptionClient)

			emailService, err := newEmailService(ctx, c, logger, guardianPolicy, redisClient)
			if err != nil {
				return err
			}

			staffOrg, err := staffOrganizationFromCLI(c)
			if err != nil {
				return err
			}
			if err := verifyStaffOrganization(ctx, logger, db, staffOrg); err != nil {
				return err
			}

			openRouterKeyRefresher := &background.OpenRouterKeyRefresher{TemporalEnv: temporalEnv}
			orEndpoints := openrouter.EndpointsFor(PullPartition(ctx))
			var openRouter interface {
				openrouter.Provisioner
				openrouter.ExistingKeyLookup
				openrouter.SpendClient
			}
			if c.String("environment") == "local" {
				openRouter = openrouter.NewDevelopment(c.String("openrouter-dev-key"))
			} else {
				openRouterFederation, err := newOpenRouterFederation(c, logger, guardianPolicy, orEndpoints)
				if err != nil {
					return err
				}

				openRouter = openrouter.New(
					logger,
					tracerProvider,
					guardianPolicy,
					db,
					c.String("environment"),
					PullPartition(ctx),
					productFeatures,
					billingTracker,
					staffOrg,
					openRouterFederation,
				)
			}

			serverURL, err := url.Parse(c.String("server-url"))
			if err != nil {
				return fmt.Errorf("failed to parse server url: %w", err)
			}
			if err := validateServerURL(serverURL, c.String("environment")); err != nil {
				return fmt.Errorf("invalid server url: %w", err)
			}

			callerAssertions, err := mcpauthz.New(c.String("authz-private-key"), c.String("authz-public-keys"), c.String("authz-issuer-url"), c.String("environment") == "local")
			if err != nil {
				return fmt.Errorf("configure caller assertions: %w", err)
			}

			mcpAuthenticationHost, err := mcp.NewAuthenticationHost(c.String("authentication-host-url"), serverURL, c.String("environment"))
			if err != nil {
				return fmt.Errorf("invalid authentication host url: %w", err)
			}
			platformHosts, err := parsePlatformHosts(c, mcpAuthenticationHost)
			if err != nil {
				return err
			}
			// The hosts shared authorization servers are served on, which the
			// management APIs derive the issuer URLs and token endpoints they
			// show from.
			sharedAuthorizationServerHosts := authserver.Hosts{ServerURL: serverURL.String(), AuthenticationHostBaseURL: mcpAuthenticationHost.BaseURL(), PlatformHosts: platformHosts}
			callbackOrigins, err := callbackOriginsFromCLI(c, serverURL, c.String("environment"), platformHosts)
			if err != nil {
				return err
			}
			orgHosts, err := orgHostResolverFromCLI(c, serverURL, siteURL, c.String("environment"), platformHosts)
			if err != nil {
				return err
			}
			callbackOrigins.OrganizationHosts = orgHosts
			identityResolver.SetNewOrganizationDefaultHost(orgHosts.NewOrganizationDefaultHost())
			identityResolver.SetOrganizationCreationRecorder(orgprovision.NewCreationRecorder(meterProvider))

			trialEmailNotifier := &background.TemporalTrialEmailNotifier{TemporalEnv: temporalEnv}
			loopsWorkflowClient := loops.NewWorkflowClient(ctx, logger, guardianPolicy, c.String("loops-api-key"))
			trialEmailsService := trialemails.NewService(db, loopsWorkflowClient, logger, orgHosts)

			// functionsAvailable is false when the deployment runs with the
			// disabled Functions provider; services that accept new function
			// work refuse it up front.
			functionsAvailable := c.String("functions-provider") != functions.ProviderDisabled

			tigrisStore, shutdown, err := newTigrisStore(ctx, c, logger)
			if err != nil {
				return fmt.Errorf("failed to create tigris asset store: %w", err)
			}
			shutdownFuncs = append(shutdownFuncs, shutdown)

			runnerKeys := orgEncryption.RunnerKeys(logger, encryptionClient)

			functionsOrchestrator, shutdown, err := newFunctionOrchestrator(c, logger, tracerProvider, guardianPolicy, db, assetStorage, tigrisStore, runnerKeys)
			if err != nil {
				return fmt.Errorf("failed to create functions orchestrator: %w", err)
			}
			shutdownFuncs = append(shutdownFuncs, shutdown)
			runnerVersion := functions.RunnerVersion(conv.Default(strings.TrimPrefix(c.String("functions-runner-version"), "sha-"), GitSHA))

			slackClient := slack_client.NewSlackClient(guardianPolicy)

			logsEnabled := newFeatureChecker(logger, productFeatures, productfeatures.FeatureLogs)
			toolIOLogsEnabled := newFeatureChecker(logger, productFeatures, productfeatures.FeatureToolIOLogs)
			sessionCaptureEnabled := newFeatureChecker(logger, productFeatures, productfeatures.FeatureSessionCapture)
			sessionPortabilityEnabled := newFeatureChecker(logger, productFeatures, productfeatures.FeatureSessionPortability)
			challengeLoggingEnabled := authz.ChallengeLoggingEnabled(newFeatureChecker(logger, productFeatures, productfeatures.FeatureAuthzChallengeLogging))
			roleClient, err := newAccessRoleProvider(ctx, logger, guardianPolicy, c)
			if err != nil {
				return fmt.Errorf("failed to create access role provider: %w", err)
			}
			var (
				litellmTraceProcessor   *litellm.TraceProcessor
				litellmMetricProcessor  *litellm.MetricProcessor
				litellmService          *litellm.Service
				litellmHealthProcessor  *litellm.HealthProcessor
				telemetryLoggerShutdown func(context.Context) error
				publishersShutdown      func(context.Context) error
				connectionsShutdown     func(context.Context) error
				pubsubShutdown          func(context.Context) error
				enforcementDispatcher   risk.EnforcementDispatcher
				enforcementShutdown     func(context.Context) error
				tunnelMetricsShutdown   func(context.Context) error
			)
			shutdownFuncs = append(shutdownFuncs, func(ctx context.Context) error {
				var errs []error
				// The recorder publishes its exports, so only the publishers wait for it.
				waitConnections := startShutdown(ctx, connectionsShutdown)
				if litellmTraceProcessor != nil {
					if err := litellmTraceProcessor.Shutdown(ctx); err != nil {
						errs = append(errs, fmt.Errorf("shutdown LiteLLM trace processor: %w", err))
					}
				}
				if litellmMetricProcessor != nil {
					if err := litellmMetricProcessor.Shutdown(ctx); err != nil {
						errs = append(errs, fmt.Errorf("shutdown LiteLLM metric processor: %w", err))
					}
				}
				if litellmHealthProcessor != nil {
					if err := litellmHealthProcessor.Shutdown(ctx); err != nil {
						errs = append(errs, fmt.Errorf("shutdown LiteLLM health processor: %w", err))
					}
				}
				if telemetryLoggerShutdown != nil {
					errs = append(errs, telemetryLoggerShutdown(ctx))
				}
				if enforcementShutdown != nil {
					errs = append(errs, enforcementShutdown(ctx))
				}
				if tunnelMetricsShutdown != nil {
					errs = append(errs, tunnelMetricsShutdown(ctx))
				}
				errs = append(errs, waitConnections())
				if publishersShutdown != nil {
					errs = append(errs, publishersShutdown(ctx))
				}
				if pubsubShutdown != nil {
					errs = append(errs, pubsubShutdown(ctx))
				}
				return errors.Join(errs...)
			})

			_, psbroker, shutdown, err := newPubSubClient(ctx, c, logger)
			pubsubShutdown = shutdown
			if err != nil {
				return fmt.Errorf("failed to create pubsub client: %w", err)
			}

			publishers, shutdown, err := newPublishers(ctx, psbroker)
			publishersShutdown = shutdown
			if err != nil {
				return fmt.Errorf("failed to create publishers: %w", err)
			}

			enforcementDispatcher, enforcementShutdown = newRiskEnforcementDispatcher(
				ctx,
				logger,
				tracerProvider,
				meterProvider,
				redisClient,
				psbroker,
				featureFlags,
			)
			authzEngine := authz.NewEngine(
				logger,
				db,
				challengeLoggingEnabled,
				roleClient,
				authz.EngineOpts{
					AdmitPrincipalCredential:         runtimepolicy.AdmitPrincipalCredential,
					AdmitPrincipalCredentialWithDBTX: runtimepolicy.AdmitPrincipalCredentialWithDBTX,
					AdmitWorkloadSession:             runtimepolicy.AdmitWorkloadSession,
					AdmitWorkloadSessionInTx:         runtimepolicy.AdmitWorkloadSessionInTx,
					DevMode:                          c.String("environment") == "local",
					LoadUserPolicy:                   nil,
				})

			telemetryLogPublisher := tm.NewLogPublisher(logger, tracerProvider, meterProvider, publishers.TelemetryLogs)

			telemLogger, shutdown := newTelemetryLogger(ctx, logger, tracerProvider, meterProvider, db, cache.NewRedisCacheAdapter(redisClient), chDB, logsEnabled, toolIOLogsEnabled, telemetryLogPublisher)
			telemetryLoggerShutdown = shutdown

			telemSvc := tm.NewService(logger, tracerProvider, db, chDB, chReadDB, sessionManager, chatSessionsManager, logsEnabled, sessionCaptureEnabled, posthogClient, authzEngine, featureFlags)
			analyticsSvc := analytics.NewService(logger, tracerProvider, db, chReadDB, aiCatalog, sessionManager, authzEngine, productFeatures)

			// Wrap cache for hooks service in local development
			var hooksCache cache.Cache = cache.NewRedisCacheAdapter(redisClient)
			if c.String("environment") == "local" {
				hooksCache = hooks.NewLocalSessionCache(hooksCache, db)
			}

			// Turn frames are published from the writer, the one place every
			// row of a turn is persisted, so dashboard subscribers can render
			// a turn without polling for it.
			turnStream := chat.NewTurnStream(redisClient)
			chatWriter, chatWriterShutdown := chat.NewChatMessageWriter(logger, db, assetStorage)
			chatWriter = chatWriter.WithTurnStream(turnStream)
			shutdownFuncs = append(shutdownFuncs, chatWriterShutdown)

			captureStrategy := chat.NewChatMessageCaptureStrategy(logger, meterProvider, db, chatWriter)

			// One signaler for every efficacy producer in this process: the chat
			// transcript writer below, the hooks ingest paths and the assistant
			// skills_load tool all wake the same per-project coordinator.
			//
			// Throttled because every producer signals on every durable write —
			// a single chat turn is many messages — and a wake carries no payload,
			// so a burst of them and one of them ask the coordinator for exactly
			// the same pass. The trailing edge is what keeps the last write of a
			// burst from being the one that goes unanswered.
			// efficacySignaler.Shutdown is NOT registered as a shutdownFunc, for
			// the same reason riskSignaler's is not: see below.
			efficacySignaler := background.NewThrottledSignaler(
				&background.TemporalSkillEfficacySignaler{TemporalEnv: temporalEnv, Logger: logger},
				background.SkillEfficacySignalCooldown,
				logger.With(attr.SlogComponent("skill-efficacy")),
			)
			chatWriter.AddObserver(efficacy.NewObserver(logger, efficacySignaler))

			// Chat analysis rides the same durable-write event as efficacy, with
			// its own coordinator and the same throttle/flush rationale.
			chatAnalysisSignaler := background.NewThrottledSignaler(
				&background.TemporalChatAnalysisSignaler{TemporalEnv: temporalEnv, Logger: logger},
				background.ChatAnalysisSignalCooldown,
				logger.With(attr.SlogComponent("chat-analysis")),
			)
			chatWriter.AddObserver(analysis.NewObserver(logger, chatAnalysisSignaler))

			completionsClient := openrouter.NewUnifiedClient(
				logger,
				guardianPolicy,
				orEndpoints,
				openRouter,
				captureStrategy,
				chat.NewDefaultUsageTrackingStrategy(db, logger, billingTracker),
				&background.TemporalChatTitleGenerator{TemporalEnv: temporalEnv},
				telemLogger,
			)

			memorySvc := memory.NewMemoryService(
				logger,
				tracerProvider,
				meterProvider,
				db,
				completionsClient,
				auditLogger,
			)

			ragService := rag.NewToolsetVectorStore(logger, tracerProvider, db, completionsClient)

			principalCredentials := principalcredential.New(callerAssertions, db)
			deviceAgentTokens := deviceagenttoken.New(callerAssertions, db)

			assistantTokenManager := assistanttokens.New(c.String(usersessions.JWTSigningKeyFlag), db, authzEngine, principalCredentials, cache.NewRedisCacheAdapter(redisClient))
			assistantRuntime, err := newAssistantRuntime(ctx, logger, tracerProvider, c, guardianPolicy, db, serverURL)
			if err != nil {
				return err
			}
			shadowMCPClient := shadowmcp.NewClient(logger, db, cache.NewRedisCacheAdapter(redisClient), serverURL).WithFeatureFlags(featureFlags)
			assistantIdentities := newAssistantIdentities(c, auditLogger)
			triggerApp := newTriggersApp(logger, db, encryptionClient, temporalEnv, telemLogger, auditLogger, serverURL, siteURL, platformHosts, slackClient, cache.NewRedisCacheAdapter(redisClient), assistantIdentities, ratelimit.NewRedisStore(redisClient), meterProvider)
			speakeasySlackDirectory := newSpeakeasySlackDirectory(c, db, orgEncryption.SlackDirectoryCredentials(logger, encryptionClient), guardianPolicy, auditLogger)
			triggerApp.SetSpeakeasySlackTokens(speakeasySlackDirectory)
			slackAppCredentials := authclients.NewSlackAppCredentialStore(db, authzEngine, encryptionClient)
			triggerApp.SetSlackAppAuthClientLoader(slackAppCredentials)

			platformFeatureChecker := productFeatures.PlatformFeatureCheck

			memoryTools := platformtoolsruntime.MemoryExternalTools(memorySvc)
			skillTools := platformtoolsruntime.AssistantSkillTools(logger, db, platformskills.WithEfficacySignaler(efficacySignaler))
			triggerTools := platformtoolsruntime.TriggerExternalTools(logger, db, triggerApp, auditLogger, authzEngine)
			// mcpService captures this map by reference now; the toolsets are
			// built once their backing services exist further down.
			platformToolsets := map[string]platformtools.Toolset{}
			// Runner-callable platform tools the runtime must be able to execute
			// (trigger tools are wired separately via WithTriggerTools).
			assistantPlatformExtras := append([]platformtools.ExternalTool{}, memoryTools...)
			assistantPlatformExtras = append(assistantPlatformExtras, skillTools...)

			kmsSigningClients, err := newKMSSigningClients(ctx, logger, c)
			if err != nil {
				return fmt.Errorf("build kms signing client factory: %w", err)
			}
			clientAssertionSigner := remotesessions.NewKMSClientAssertionSigner(logger, db, gcpIdentity, kmsSigningClients)
			clientAssertionSigner.PinManagedSigner(c.String(identityProviderSigningServiceAccount))
			transcripts, stopTranscripts, err := configureTranscripts(ctx, c, db, chatWriter, orgEncryption, featureFlags, logger, tracerProvider, meterProvider)
			if err != nil {
				return err
			}
			shutdownFuncs = append(shutdownFuncs, stopTranscripts)
			clientSecrets := orgEncryption.ClientSecrets(logger, encryptionClient)
			upstreamTokens := orgEncryption.UpstreamTokens(logger, encryptionClient)
			marketplaceTokens := orgEncryption.MarketplaceTokens(logger, encryptionClient)
			identityProviderProvisioner, err := newIdentityProviderConnectionsProvisioner(ctx, logger, c, db, gcpIdentity, kmsSigningClients, auditLogger, clientSecrets, callbackOrigins.Outbound)
			if err != nil {
				return err
			}
			issuerGate := newInternalSessionIssuerGate(c, db, featureFlags, identityProviderProvisioner != nil)
			issuerSigner := internalsessionissuers.NewSigner(logger, tracerProvider, meterProvider, db, issuerGate, gcpIdentity, kmsSigningClients, internalIssuerSignerConfig(c, callbackOrigins.Outbound))
			issuerGate.SetSigningAuthority(issuerSigner.CheckAuthority)
			issuerGate.SetEnableAuthority(issuerSigner.CheckEnableAuthority)
			enableIssuerKeyAutoActivation(identityProviderProvisioner, issuerSigner)

			tunnelHTTPClient, err := newTunnelHTTPClient(c, guardianPolicy, redisClient)
			if err != nil {
				return err
			}

			// One prober per replica, shared by the proxy's on-use refresh and the login's probe.
			protectedResources := protectedresource.NewProber(db, guardianPolicy)
			connectionRecorder := mcpconnectionattempts.NewRecorder(logger, meterProvider, chDB, logsEnabled, connectionDeviceKeys(ctx, logger, c.String("risk-fingerprint-pepper-keyring")), newConnectionLogExport(publishers.OTELLogs))
			connectionsShutdown = connectionRecorderShutdown(connectionRecorder)
			remoteSessionDeps, err := newMCPRemoteSessionDependencies(logger, tracerProvider, meterProvider, db, encryptionClient, guardianPolicy, tunnelHTTPClient, redisClient, serverURL, callbackOrigins, auditLogger, clientAssertionSigner, protectedResources, featureFlags, connectionRecorder, orgEncryption)
			if err != nil {
				return err
			}
			idTokenVerifier := remoteSessionDeps.Verifier
			issuerMetadataRefresher := remoteSessionDeps.Refresher
			remoteSessionEnricher := remoteSessionDeps.Enricher
			remoteChallengeManager := remoteSessionDeps.Challenges

			// Reuse the same Presidio client the worker uses for offline analysis
			// so the runtime hook scanner can flag/redact PII inputs too.
			var hookPIIScanner risk_analysis.PIIScanner
			if presidioURL := c.String("presidio-analyzer-url"); presidioURL != "" {
				hookPIIScanner = risk_analysis.NewPresidioClient(presidioURL, tracerProvider, meterProvider, logger)
			}

			// L1 prompt-injection engine is the LLM judge (POC-193). A completions
			// client is always constructed, so the judge is always available.
			hookJudgeLimiter := openrouter.NewJudgeRateLimiter(ratelimit.NewRedisStore(redisClient))
			hookPIScanner := promptinjection.NewScanner(logger, newPICascade(ctx, logger, tracerProvider, meterProvider, completionsClient, guardianPolicy, openRouter, orEndpoints, db, transcripts).Classify)

			hookPromptJudge := ppopenrouter.New(logger, tracerProvider, meterProvider, completionsClient, hookJudgeLimiter).Evaluate
			hookPromptPolicyScanner := promptpolicy.NewScanner(logger, hookPromptJudge)
			celEngine, err := celenv.New()
			if err != nil {
				return fmt.Errorf("create cel engine: %w", err)
			}
			builtinPresets, err := presetlib.New()
			if err != nil {
				return fmt.Errorf("load built-in exclusion library: %w", err)
			}
			customRulesScanner, err := customruleanalyzer.NewScanner(logger, db)
			if err != nil {
				return fmt.Errorf("create custom rules scanner: %w", err)
			}
			riskScanner, err := risk.NewScannerWithEnforcementDispatcher(logger, tracerProvider, meterProvider, db, customRulesScanner, hookPIIScanner, hookPIScanner, hookPromptPolicyScanner, featureFlags, celEngine, enforcementDispatcher, metering.NewRiskRecorder(publishers.MeterReadings))
			if err != nil {
				return fmt.Errorf("create risk scanner: %w", err)
			}
			riskScanner.SetCallKeys(riskFingerprinter)
			policyBypass := risk.NewPolicyBypassEvaluator(logger, db)
			toolDispositionCache := mcpservers.NewToolDispositionCache(logger, db, cache.NewRedisCacheAdapter(redisClient))
			mcpFindingEvidence := risk.NewMCPFindingEvidenceStore(db, encryptionClient)
			approvalService := approval.NewService(logger, db, serverURL, auditLogger, riskFingerprinter)
			mcpPolicyEvaluator := mcpriskscan.NewPolicyEvaluator(
				logger,
				tracerProvider,
				meterProvider,
				policycore.NewWithToolAnnotations(db, toolDispositionCache),
				risk.NewMCPPolicyScanner(riskScanner, shadowMCPClient),
				publishers.RiskFindings,
				mcpriskscan.DefaultPolicyConfig,
				mcpriskscan.WithMCPFindingEvidenceWriter(mcpFindingEvidence, toolIOLogsEnabled),
				mcpriskscan.WithApprovalGate(approvalService),
			)
			tunnelCollector, stopTunnelMetrics := newTunnelMetrics(ctx, logger, psbroker)
			tunnelMetricsShutdown = stopTunnelMetrics
			entryPoints := ratelimit.NewEntryPoints(redisClient, meterProvider, logger)
			mcpService, err := newMCPService(c, mcpServiceDependencies{
				EntryPoints:      entryPoints,
				Connections:      connectionRecorder,
				AICatalog:        aiCatalog,
				CallerAssertions: callerAssertions,
				IssuerGate:       issuerGate, IssuerSigner: issuerSigner,
				Logger: logger, Tracer: tracerProvider, Meter: meterProvider, DB: db, Redis: redisClient,
				TunnelMetrics: tunnelCollector,
				Sessions:      sessionManager, ChatSessions: chatSessionsManager, Environment: env,
				Posthog: posthogClient, Features: featureFlags, ServerURL: serverURL, SiteURL: siteURL,
				Encryption: encryptionClient, Guardian: guardianPolicy, Functions: functionsOrchestrator,
				BillingTracker: billingTracker, Billing: billingRepo, Telemetry: telemLogger, TelemetryService: telemSvc,
				ToolCallLogs: newToolCallLogs(publishers.OTELLogs),
				RAG:          ragService, Triggers: triggerApp, Authz: authzEngine, AssistantTokens: assistantTokenManager, PrincipalCredentials: principalCredentials,
				ShadowMCP: shadowMCPClient, MCPRisk: mcpPolicyEvaluator, Audit: auditLogger, PlatformExtras: assistantPlatformExtras,
				PlatformFeatureChecker: platformFeatureChecker, PlatformToolsets: platformToolsets,
				Identity: identityResolver, Challenges: remoteChallengeManager, CallbackOrigins: callbackOrigins, PlatformHosts: platformHosts,
				ProtectedResources: protectedResources,
			})
			if err != nil {
				return err
			}
			// The keepalive re-check runs on the API process: the probe needs the runtime's endpoint routing and proxy builders.
			mcpService.StartRemoteSessionRecheck(ctx)

			chatClient := chat.NewAgenticChatClient(completionsClient)
			contextWindowResolver := openrouter.NewContextWindowResolver(logger, guardianPolicy, cache.NewRedisCacheAdapter(redisClient), orEndpoints)
			chatRiskFindings := chatfindings.New(db, riskchrepo.New(chReadDB))
			chatService := chat.NewService(logger, tracerProvider, db, sessionManager, chatSessionsManager, openRouter, chatClient, contextWindowResolver, posthogClient, telemSvc, assetStorage, authzEngine, assistantTokenManager, billingRepo, auditLogger, staffOrg).
				WithWorkloadInference(mcpService).
				WithTurnStream(turnStream).
				WithRiskFindings(chatRiskFindings).
				WithMessageWriter(chatWriter).
				WithStreamRotation(meterProvider, c.Duration("stream-max-age")).
				WithMaskedSummaries(chat.NewSummaryGenerator(db, chatClient, chatredact.New()).WithTranscripts(transcripts))
			assistantsCore := assistants.NewServiceCore(logger, tracerProvider, meterProvider, db, guardianPolicy, encryptionClient, assistantRuntime, slackClient, assistantTokenManager, serverURL, telemLogger, contextWindowResolver, auditLogger, assistantIdentities, authzEngine)
			assistantsCore.SetTranscripts(transcripts)
			assistantsCore.SetWakeCanceller(triggerApp)
			assistantsCore.SetDashboardIngestor(triggerApp)
			assistantsCore.SetChatMessageWriter(chatWriter)
			assistantsCore.SetTurnStream(turnStream)
			if err := installKitLocalRuntimeFromCLI(logger, c, assistantsCore, db, auditLogger, redisClient, serverURL, orgHosts); err != nil {
				return err
			}
			assistantsCore.SetAssetStorage(assetStorage)
			assistantsCore.SetAssetSigningKey(c.String(usersessions.JWTSigningKeyFlag))
			assistantsCore.SetSlackImageInlining(env, slackapi.NewClient("", guardianPolicy.PooledClient()))
			assistantsCore.SetSpeakeasySlackTokens(speakeasySlackDirectory)
			assistantsCore.SetSlackAppCredentials(slackAppCredentials)
			assistantsCore.SetFeatureProvider(featureFlags)
			assistantsCore.SetProjectGatewayEvaluator(mcpService)
			assistantsCore.SetSiteURL(siteURL)
			assistantsCore.SetOutboundCallbackOrigin(callbackOrigins.Outbound)
			// Origins Speakeasy's own authorization servers answer on, so a
			// refused assistant registration only names a Speakeasy setting
			// when the issuer is really Speakeasy's.
			speakeasyIssuerOrigins := []string{mcpAuthenticationHost.BaseURL()}
			for _, baseURL := range platformHosts {
				speakeasyIssuerOrigins = append(speakeasyIssuerOrigins, baseURL)
			}
			assistantsCore.SetSpeakeasyIssuerOrigins(speakeasyIssuerOrigins)
			assistantsSvc := assistants.NewService(logger, tracerProvider, meterProvider, db, sessionManager, authzEngine, assistantsCore, &background.AssistantWorkflowSignaler{TemporalEnv: temporalEnv}, ratelimit.NewRedisStore(redisClient))
			assistantsSvc.SetIntentCompleter(chatClient, ratelimit.NewRedisStore(redisClient))
			triggerApp.RegisterDispatcher(assistantsSvc)

			networkIngressConfig, err := networkIngressConfigFromCLI(c)
			if err != nil {
				return err
			}
			networkIngressLifecycleReady, err := networkIngressLifecycleDeliveryReady(
				networkIngressConfig.ReconcileTaskQueue,
				c.String("temporal-task-queue"),
				c.Bool("dev-single-process"),
			)
			if err != nil {
				return err
			}
			networkIngressReconcilerReady := networkIngressAdmissionReady(
				networkIngressConfig.ReconcileTaskQueue,
				c.String("temporal-task-queue"),
				networkIngressLifecycleReady,
				temporalEnv != nil,
			)
			networkIngressEnabled := c.Bool("network-ingress-enabled")
			networkIngressAdmission := networkingress.NewExpansionAdmission(productFeatures, networkIngressReconcilerReady, networkIngressEnabled)
			mcpMetadataService := mcpmetadata.NewService(logger, tracerProvider, meterProvider, db, sessionManager, serverURL, siteURL, cache.NewRedisCacheAdapter(redisClient), authzEngine, auditLogger, networkIngressAdmission.CheckExpansion)

			litellmCalls := callcache.New(cache.NewRedisCacheAdapter(redisClient))
			litellmTraceProcessor = litellm.NewTraceProcessor(logger, meterProvider, telemLogger, litellmCalls)
			litellmMetricProcessor = litellm.NewMetricProcessor(logger, meterProvider, telemLogger)
			litellmHealthProcessor = litellm.NewHealthProcessor(logger, db)
			litellmInstanceResolver := litellm.NewInstanceResolver(logger, db)
			litellmTraceProcessor.SetInstanceResolver(litellmInstanceResolver)
			litellmMetricProcessor.SetInstanceResolver(litellmInstanceResolver)
			litellmTraceProcessor.Start(ctx)
			litellmMetricProcessor.Start(ctx)
			litellmHealthProcessor.Start(ctx)

			svixClient, shutdown, err := newSvixClient(c, logger, guardianPolicy)
			if shutdown != nil {
				shutdownFuncs = append(shutdownFuncs, shutdown)
			}
			if err != nil {
				return fmt.Errorf("failed to create svix webhook sender: %w", err)
			}

			// Construct the GitHub App client once; share with the plugin publish
			// flow and the marketplace proxy so they hit the same token cache and
			// the same App identity. nil when the App isn't configured.
			pluginsGitHub, ghClient, localPublisher, err := newPluginGitHubConfig(c, guardianPolicy.Client(), tracerProvider)
			if err != nil {
				return err
			}

			// Marketplace proxy routes (URL-based marketplace.json + git Smart
			// HTTP for plugin source clones). Dispatched by a mux.Use middleware
			// below the host check so /marketplace/ paths short-circuit the Goa
			// mux. Public base URL is server-url by definition: the proxy lives
			// on this server, so rendered plugin sources point back at it. The
			// GitHub proxy is nil when no App is configured; local startup still
			// serves the dedicated Platform MCP repository and, without an App,
			// project repositories.
			var (
				marketplaceServer      *marketplace.Server
				localMarketplaceServer *marketplace.LocalServer
				marketplaceRoutes      http.Handler
				localMarketplaceRoutes http.Handler
				localPlatformMCPFiles  map[string][]byte
			)
			if ghClient != nil {
				marketplaceServer = marketplace.NewServer(
					marketplace.NewDBResolver(logger, db, ghClient),
					guardianPolicy.Client(),
					logger,
				)
				marketplaceRoutes = marketplaceServer.Routes()
				logger.InfoContext(ctx, "marketplace proxy: enabled",
					attr.SlogServerAddress(c.String("address")),
				)
			} else {
				logger.InfoContext(ctx, "marketplace proxy: disabled (no github app configured)")
			}
			if c.String("environment") == "local" {
				localPlatformMCPFiles, err = plugins.LocalPlatformMCPFiles(
					c.String("server-url"),
					localPlatformMCPMarketplaceURL(c.String("server-url")),
					fmt.Sprintf("%d", time.Now().Unix()),
				)
				if err != nil {
					return fmt.Errorf("render local Platform MCP marketplace: %w", err)
				}
				localMarketplaceServer = marketplace.NewLocalServer(
					localMarketplaceResolver{projectRepositories: marketplace.NewLocalDBResolver(logger, db)},
					func(_ context.Context, owner, repo string) (map[string][]byte, error) {
						if owner != localPlatformMCPMarketplaceOwner || repo != localPlatformMCPMarketplaceRepo {
							return nil, marketplace.ErrNotFound
						}
						return localPlatformMCPFiles, nil
					},
					logger,
				)
				localMarketplaceRoutes = localMarketplaceServer.Routes()
			}

			// Hooks binary artifacts (checksum-verifying proxy in front of the
			// pinned GitHub release). Served from this domain so bootstrap
			// scripts never need GitHub egress; dispatched like the marketplace
			// proxy but not gated on the GitHub App, since release assets are
			// public.
			hooksArtifactServer := plugins.NewHooksArtifactServer(logger, guardianPolicy.Client())
			hooksArtifactRoutes := hooksArtifactServer.Routes()

			// bypassProxy picks the proxy that serves r, or nil for the Goa mux.
			// It reads the servers at request time: local startup assigns
			// localMarketplaceServer again below.
			bypassProxy := func(r *http.Request) http.Handler {
				switch {
				case localMarketplaceServer != nil && isLocalPlatformMCPMarketplaceRoute(r):
					return localMarketplaceRoutes
				case marketplaceServer != nil && marketplaceServer.IsMarketplaceRoute(r):
					return marketplaceRoutes
				case localMarketplaceServer != nil && localMarketplaceServer.IsMarketplaceRoute(r):
					return localMarketplaceRoutes
				case hooksArtifactServer.IsHooksReleaseRoute(r):
					return hooksArtifactRoutes
				}
				return nil
			}

			mux := goahttp.NewMuxer()
			// Outermost, so every response, including health checks, the
			// proxies dispatched below, and recovery's error pages, gets the
			// safe defaults, and outside ResponseCompression, which can hold
			// the status until it has seen the body.
			mux.Use(middleware.SafeResponseHeaders)
			// Stamp the serving-policy contract and strip private-ingress authority
			// at the outermost public-listener boundary, before short-circuit
			// handlers, tracing, or logging.
			mux.Use(middleware.NetworkServingPolicyVersion)
			mux.Use(middleware.StripPrivateIngressHeaders)
			mux.Use(middleware.SpeakeasyAIHeaders(meterProvider))
			// Above tracing and logging, which read r.Pattern before the proxy
			// muxes dispatched below the host check set it.
			mux.Use(middleware.BypassRoutePatterns(func(r *http.Request) string {
				if r.Method == http.MethodGet && r.URL.Path == "/healthz" {
					return "GET /healthz"
				}
				if mcpAuthenticationHost.Matches(r) {
					return ""
				}
				if proxy := bypassProxy(r); proxy != nil {
					return middleware.ServeMuxPattern(proxy, r)
				}
				return ""
			}))
			// Drop client-supplied baggage on public routes before otelhttp
			// extracts inbound trace context, so untrusted baggage never enters
			// the request context.
			mux.Use(middleware.DropInboundOTelBaggage)
			mux.Use(middleware.PublicHTTPTracing("gram"))
			mux.Use(middleware.RouteLabelerMiddleware)
			// Must stay below otelhttp: they stamp attributes onto the span
			// otelhttp opened for the request.
			mux.Use(middleware.HookDeviceTelemetry)
			mux.Use(middleware.MCPProtocolVersionTelemetry)
			mux.Use(middleware.NewHTTPLoggingMiddleware(logger))
			mux.Use(middleware.NewRecovery(logger))
			mux.Use(middleware.CORSMiddleware(c.String("environment"), c.String("server-url"), platformOrigins(platformHosts), chatSessionsManager, middleware.WithAuthenticationHost(mcpAuthenticationHost.Matches)))
			// Must stay below CORSMiddleware: chatSessionsCORS runs inside it and
			// marks requests whose Origin matched the chat-session audience claim,
			// which MCPSecurity reads to exempt Elements. The Speakeasy first-party
			// origins are trusted so the dashboard's MCP inspection tabs can reach a
			// customer's custom domain, which is cross-site and cannot be rebased
			// onto the platform host (mcp_endpoint rows resolve by slug + custom
			// domain). site-url and server-url are the same origin in production and
			// differ only in local development.
			mcpSecurity, err := middleware.MCPSecurity(logger, append([]string{c.String("server-url"), c.String("site-url")}, platformOrigins(platformHosts)...), mcp.ServesInstallPage)
			if err != nil {
				return fmt.Errorf("configure mcp security middleware: %w", err)
			}
			// Response compression and the request body limit live in the app
			// because the Gateway edge offers neither. Below CORS so a 413
			// carries CORS headers, and outside the bandwidth meter: handlers
			// write uncompressed bytes into the meter, which forwards them to
			// the compressor, so billed egress is the size of the uncompressed
			// body. The marketplace and hooks artifact proxies also pass
			// through both; their git and binary media types are not
			// compressible, and upload-pack keeps its own tighter body limit.
			mux.Use(middleware.ResponseCompression())
			mux.Use(middleware.RequestBodyLimit(logger, constants.MaxRequestBodyBytes))
			// Health checks are logged but answered above the host check: the
			// control server and load balancer probes address the listener by
			// IP or localhost, which customdomains.Middleware would refuse.
			mux.Use(func(h http.Handler) http.Handler {
				return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.Method == http.MethodGet && r.URL.Path == "/healthz" {
						w.WriteHeader(http.StatusOK)
						return
					}
					h.ServeHTTP(w, r)
				})
			})
			// Below CORS, which browser OAuth clients need on the authentication
			// host too. Above MCPSecurity, so MCP endpoint paths answer 404 there like
			// every route the host does not serve, and above customdomains.Middleware,
			// which refuses hosts it does not know.
			// Above the authentication host, whose router serves its routes itself.
			mux.Use(aiCatalog.Middleware)
			mux.Use(mcpAuthenticationHost.Middleware)
			mux.Use(mcpSecurity)
			mux.Use(customdomains.Middleware(logger, db, c.String("environment"), serverURL, platformHosts))
			// Marketplace and hooks release proxies, dispatched ahead of the Goa
			// mux. Below the host check, so unknown hosts are refused, and
			// below the authentication host, which serves its OAuth routes
			// alone. Above bandwidth metering, which bills MCP traffic only.
			mux.Use(func(h http.Handler) http.Handler {
				return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if proxy := bypassProxy(r); proxy != nil {
						proxy.ServeHTTP(w, r)
						return
					}
					h.ServeHTTP(w, r)
				})
			})
			// Ordering invariant: recovery and context-enrichment middleware stay
			// outside bandwidth metering so panics and pre-handler rejections are
			// not billable and validated custom-domain context is available.
			// Middleware outside this boundary must not consume request bodies or
			// buffer, truncate, or replace successful response bodies; those bytes
			// would not be counted. Two exceptions are deliberate.
			// ResponseCompression transforms bytes after the meter has counted
			// them. RequestBodyLimit answers a body that overflows during a read
			// with a 413, so the meter counts the handler's discarded response (a
			// small error body) rather than the 413.
			mux.Use(metering.NewMCPBandwidthMiddleware(logger, publishers.MeterReadings))
			mux.Use(middleware.SessionMiddleware)
			mux.Use(middleware.RBACOverrideMiddleware())
			mux.Use(middleware.DenialHeaders())
			// After the middleware that sets credential headers and cookies:
			// a Goa route that requires a credential answers a request without
			// one with the same 401, before it decodes the body. Ahead of the
			// LiteLLM dispatch, whose protobuf metrics share a Goa route's path
			// and also need Gram-Key, so they get the same 401.
			gate, err := authgate.New(mux)
			if err != nil {
				return fmt.Errorf("create auth gate: %w", err)
			}
			mux.Use(gate)
			// LiteLLM dispatch must run before canonical OTLP ingest because
			// the metrics path is shared with harness telemetry.
			mux.Use(litellm.OTLPMetricsDispatch(func() *litellm.Service { return litellmService }))

			spendCelEngine, err := spendcelenv.New()
			if err != nil {
				return fmt.Errorf("create spend rules cel engine: %w", err)
			}
			spendGate, err := spendrules.NewGate(logger, cache.NewRedisCacheAdapter(redisClient), spendCelEngine)
			if err != nil {
				return fmt.Errorf("create spend gate: %w", err)
			}

			about.Attach(mux, about.NewService(logger, tracerProvider, guardianPolicy))
			// The demo seed's MCP fixture: a self-contained OAuth and MCP server
			// with fake data that the seeded demo servers reach, so they work in
			// every environment (internal/demoseed/fixture).
			// Empty or "unset" leaves the fixture's Enterprise Managed
			// Authorization endpoint unserved; anything else must be a valid
			// dev-idp origin.
			fixtureDevIDPURL, err := parseDevIDPURL(c.String("demoseed-fixture-devidp-url"))
			if err != nil {
				return fmt.Errorf("GRAM_DEVIDP_EXTERNAL_URL: %w", err)
			}
			// Metadata document fetches must not hold a sign-in open.
			fixtureHTTPClient := guardianPolicy.PooledClient()
			fixtureHTTPClient.Timeout = 10 * time.Second
			fixture.Attach(mux, fixture.New(fixture.Config{
				BaseURL:             fixture.BaseURL(serverURL),
				AccessTokenTTL:      time.Hour,
				SuggestedEmails:     []string{"alex@fixture.test", "sam@fixture.test"},
				HTTPClient:          fixtureHTTPClient,
				Logger:              logger.With(attr.SlogComponent("demoseed-fixture")),
				DevIDPURL:           fixtureDevIDPURL,
				NoMetadataDocuments: false,
				// Sign-ins only ever go back to Speakeasy's own callbacks.
				RedirectOrigins: fixtureRedirectOrigins(serverURL, callbackOrigins),
			}))
			platformslack.NewFileProxy(logger, encryptionClient, guardianPolicy.PooledClient()).Attach(mux)
			// GitHub posts leaked-key alerts to the external service, which
			// checks GitHub's signature before anything else.
			secretScanning := secretscanning.NewHandler(logger,
				secretscanning.NewVerifier(logger, meterProvider, secretscanning.NewGitHubKeySource(guardianPolicy.PooledClient()), cache.NewRedisCacheAdapter(redisClient)),
				keys.LeakedAPIKeyRevocation{DB: db, Audit: auditLogger, Logger: logger.With(attr.SlogComponent("leaked-api-key-revocation"))},
				&background.TemporalLeakedAPIKeyEmailScheduler{TemporalEnv: temporalEnv},
			)
			external.AttachWebhookHandler(mux, external.NewWebhookHandler(logger, tracerProvider, newWorkOSWebhooksClient(c), temporalEnv, secretScanning))
			distributionAdmission := admission.NewGuard()
			publicationEmit := c.Bool(pluginPublicationEmitFlagName)
			roleManager := access.NewRoleManager(logger, db, roleClient, auditLogger, plugins.PublicationRequests{Enabled: publicationEmit}, distributionAdmission).WithAdministratorAuthorization(authzEngine)
			accessService := access.NewService(aiCatalog, logger, tracerProvider, db, chDB, chReadDB, sessionManager, roleManager, authzEngine, auditLogger, emailService, orgHosts, telemSvc).
				WithServerURL(serverURL).
				WithFeatures(featureFlags)
			access.Attach(mux, accessService)
			agentService := agent.NewService(aiCatalog, logger, tracerProvider, db, sessionManager, authzEngine, auditLogger, productFeatures, serverURL.String(), orgHosts, assetStorage, telemLogger, growthEmitter, deviceAgentTokens, marketplaceTokens).
				WithWorkloadTokenTargets(mcpService).
				WithFeatures(featureFlags).
				WithAccessRequests(accessService).
				WithAccessRequestsLimiter(ratelimit.New(ratelimit.NewRedisStore(redisClient), "agent-access-requests", agent.AccessRequestsRate, ratelimit.WithMetrics(meterProvider)))
			agentService.SetAgentVersions(deviceagentversions.NewStore(redisClient))
			agentService.WithStateReportLimiter(ratelimit.New(ratelimit.NewRedisStore(redisClient), "agent-report-state", agent.StateReportRate, ratelimit.WithMetrics(meterProvider)))
			agentService.WithCrashReportLimiter(ratelimit.New(ratelimit.NewRedisStore(redisClient), "agent-report-crash", agent.CrashReportRate, ratelimit.WithMetrics(meterProvider))).
				WithCrashReportCredentialLimiter(ratelimit.New(ratelimit.NewRedisStore(redisClient), "agent-report-crash-credential", agent.CrashReportCredentialRate, ratelimit.WithMetrics(meterProvider))).
				WithMeterProvider(meterProvider).
				WithNewStateReportLimiter(ratelimit.New(ratelimit.NewRedisStore(redisClient), "agent-report-state-new", agent.NewStateReportRate, ratelimit.WithMetrics(meterProvider)))
			agent.Attach(mux, agentService)
			upstreamRevoker := remotesessions.NewUpstreamRevoker(logger, tracerProvider, meterProvider, db, encryptionClient, clientSecrets, upstreamTokens, guardianPolicy, tunnelHTTPClient, clientAssertionSigner)
			agentmanagement.Attach(mux, agentmanagement.NewService(logger, tracerProvider, db, sessionManager, authzEngine, auditLogger, chatSessionsManager, upstreamRevoker).WithRuntimeGateway(orgHosts))
			assistants.Attach(mux, assistantsSvc)
			assistantmemories.Attach(mux, assistantmemories.NewService(
				logger,
				tracerProvider,
				db,
				sessionManager,
				authzEngine,
				memorySvc,
			))
			businessmemory.Attach(mux, businessmemory.NewService(
				logger,
				tracerProvider,
				db,
				sessionManager,
				authzEngine,
				completionsClient,
			))
			// identityMapRefreshSignaler.Shutdown is NOT registered as a
			// shutdownFunc, for the same reason riskSignaler's is not: it is
			// flushed synchronously in the drain goroutine below, while the
			// Temporal client is still open.
			identityMapRefreshSignaler := background.NewIdentityMapRefreshSignaler(temporalEnv, logger)
			hooksService := hooks.NewService(
				logger,
				db,
				tracerProvider,
				meterProvider,
				telemLogger,
				publishers.OTELLogs,
				sessionManager,
				hooksCache,
				ratelimit.NewRedisStore(redisClient),
				chatClient,
				temporalEnv,
				authzEngine,
				auditLogger,
				productFeatures,
				&background.TemporalChatTitleGenerator{TemporalEnv: temporalEnv},
				riskScanner,
				hookPIScanner,
				policyBypass,
				spendGate,
				shadowMCPClient,
				chatWriter,
				efficacySignaler,
				&background.TemporalSkillSuggestionSignaler{TemporalEnv: temporalEnv, Logger: logger, StartDelay: 0},
				identityMapRefreshSignaler,
				serverURL,
				orgHosts,
				c.String("jwt-signing-key"),
				metering.NewRiskRecorder(publishers.MeterReadings),
				deviceAgentTokens,
			)
			hooksVersionPolicy, err := plugins.HooksVersionPolicy()
			if err != nil {
				return fmt.Errorf("hooks version policy: %w", err)
			}
			hooksService.SetVersionPolicy(hooksVersionPolicy)
			hooksService.SetContentKeys(riskFingerprinter)
			hooks.Attach(mux, hooksService)
			if err := hooks.AttachAHP(mux, hooksService); err != nil {
				return fmt.Errorf("attach AHP hooks: %w", err)
			}
			hooks.AttachTranscript(mux, hooksService)
			anthropicinference.Attach(mux, logger, anthropicinference.NewService(logger, meterProvider, db, chatWriter, riskScanner, &background.TemporalChatTitleGenerator{TemporalEnv: temporalEnv}, riskFingerprinter), aiintegrations.NewAnthropicInferenceResolver(db, aiProviderKeys))
			litellmService = litellm.NewService(logger, tracerProvider, db, chDB, sessionManager, authzEngine, hooksService, litellmCalls, litellmTraceProcessor, litellmMetricProcessor, litellmHealthProcessor, litellmInstanceResolver, auditLogger, c.String("environment"))
			litellm.Attach(mux, litellmService)
			aiintegrations.Attach(mux, aiintegrations.NewService(logger, tracerProvider, db, sessionManager, authzEngine, auditLogger, aiProviderKeys, guardianPolicy, &background.TemporalAIUsagePoller{TemporalEnv: temporalEnv}).WithFeatures(featureFlags))

			var slackDirectoryProvider slackdirectoryconnections.Provider
			if c.String("slack-client-id") != "" && c.String("slack-client-id") != "unset" && c.String("slack-client-secret") != "" && c.String("slack-client-secret") != "unset" {
				callbackURL := serverURL.JoinPath(slackdirectoryconnections.CallbackPath)
				slackDirectoryProvider = slackdirectoryconnections.NewOAuthProvider(slackapi.NewClient("", guardianPolicy.PooledClient()), c.String("slack-client-id"), c.String("slack-client-secret"), callbackURL.String())
			}
			slackdirectoryconnections.Attach(mux, slackdirectoryconnections.NewService(logger, tracerProvider, db, sessionManager, authzEngine, auditLogger, cache.NewRedisCacheAdapter(redisClient), orgEncryption.SlackDirectoryCredentials(logger, encryptionClient), slackDirectoryProvider, siteURL, background.NewSlackDirectorySyncScheduler(temporalEnv)))
			dataExportRouteTests, err := newDataExportRouteTests(logger, meterProvider, db, auditLogger, encryptionClient, guardianPolicy, redisClient)
			if err != nil {
				return err
			}
			dataexports.Attach(mux, dataexports.NewService(logger, tracerProvider, db, sessionManager, authzEngine, auditLogger, encryptionClient, dataExportRouteTests))
			deviceintegrations.Attach(mux, deviceintegrations.NewService(logger, tracerProvider, db, sessionManager, authzEngine, auditLogger, orgEncryption.DeviceIntegrationCredentials(logger, encryptionClient), guardianPolicy, &background.DeviceIntegrationSyncTrigger{TemporalEnv: temporalEnv, Logger: logger}, featureFlags, serverURL))
			deviceprofiles.Attach(mux, deviceprofiles.NewService(logger, tracerProvider, db, sessionManager, authzEngine, auditLogger))
			auditService := auditapi.NewService(logger, tracerProvider, db, sessionManager, authzEngine, staffOrg)
			auditapi.Attach(mux, auditService)
			identityapi.Attach(mux, identityapi.NewService(logger, tracerProvider, db, sessionManager, authzEngine))
			authService := auth.NewService(
				logger,
				tracerProvider,
				db,
				sessionManager,
				identityResolver,
				auth.AuthConfigurations{
					PartnerPromotionCodeResolver: stripeClient,
					IDPBaseURL:                   c.String("idp-base-url"),
					GramServerURL:                c.String("server-url"),
					SignInRedirectURL:            auth.FormSignInRedirectURL(c.String("site-url")),
					Environment:                  c.String("environment"),
					NewOrganizationDefaultHost:   orgHosts.NewOrganizationDefaultHost(),
					OrgHosts:                     orgHosts,
				},
				authzEngine,
				billingRepo,
				&background.TemporalAssistantsSubscriptionCancelScheduler{TemporalEnv: temporalEnv},
				posthogClient,
				growthEmitter,
				cache.NewRedisCacheAdapter(redisClient),
				authzProvisioner,
				productfeatures.SeedOrganizationDefaultsTx,
				productfeatures.SeedNewOrganizationDefaultsTx,
				usersessions.NewOrganizationIssuerProvisioner(auditLogger, sharedAuthorizationServerHosts),
				productfeatures.SeedEnterpriseTrialBundleTx,
				auditLogger,
				trialEmailNotifier,
			)
			authService.SetTokenRevoker(chatSessionsManager, meterProvider)
			authService.SetOrganizationCreationRecorder(orgprovision.NewCreationRecorder(meterProvider))
			authService.SetAudienceEnroller(emailService)
			authService.SetLoginLimiter(entryPoints.DashboardLogin)
			authService.SetOrganizationCreationLimiter(entryPoints.OrganizationCreation)
			auth.Attach(mux, authService)
			// The support matrix is seeded here as well as in the admin server, since
			// the step mirror needs its integration methods and either process may
			// start first.
			if err := admin.SeedSupportMatrix(ctx, db); err != nil {
				return fmt.Errorf("seed support matrix: %w", err)
			}
			if err := organizations.SyncOnboardingSteps(ctx, db); err != nil {
				return fmt.Errorf("sync onboarding steps: %w", err)
			}
			organizationsService := organizations.NewService(logger, tracerProvider, db, cache.NewRedisCacheAdapter(redisClient), sessionManager, workosClient, identityResolver, productFeatures, telemetryrepo.New(chReadDB), authzEngine, emailService, trialEmailNotifier, productfeatures.SeedEnterpriseTrialBundleTx, posthogClient, growthEmitter, siteURL.String(), orgHosts, auditLogger, svixClient)
			organizationsService.SetTokenRevoker(chatSessionsManager, meterProvider)
			organizations.Attach(mux, organizationsService)
			shutdownFuncs = append(shutdownFuncs, func(ctx context.Context) error {
				// Revocation pushes started just before shutdown finish or are
				// left to the sweep.
				authService.DrainDeliveries(ctx)
				organizationsService.DrainDeliveries(ctx)
				return nil
			})
			if localPublisher != nil {
				localMarketplaceServer = marketplace.NewLocalServer(
					localMarketplaceResolver{projectRepositories: marketplace.NewLocalDBResolver(logger, db)},
					func(ctx context.Context, owner, repo string) (map[string][]byte, error) {
						if owner == localPlatformMCPMarketplaceOwner && repo == localPlatformMCPMarketplaceRepo {
							return localPlatformMCPFiles, nil
						}
						files, err := localPublisher.MainBranchFiles(ctx, owner, repo)
						if errors.Is(err, ghclient.ErrRepoNotFound) {
							return nil, marketplace.ErrNotFound
						}
						if err != nil {
							return nil, fmt.Errorf("read local marketplace main branch: %w", err)
						}
						return files, nil
					},
					logger,
				)
				localMarketplaceRoutes = localMarketplaceServer.Routes()
				logger.InfoContext(ctx, "GitHub publishing for plugins: using local fixture publisher")
				logger.InfoContext(ctx, "marketplace proxy: using local fixture repository")
			}

			projects.Attach(mux, projects.NewService(logger, tracerProvider, db, sessionManager, authzEngine, auditLogger, temporalEnv, pluginsGitHub != nil, projects.CreateBudget{
				User:         ratelimit.New(ratelimit.NewRedisStore(redisClient), platformmcp.ProjectMutationConnectionLimitName, ratelimit.PerMinute(platformmcp.ProjectMutationsPerConnectionPerMinute), ratelimit.WithMetrics(meterProvider)),
				Organization: ratelimit.New(ratelimit.NewRedisStore(redisClient), platformmcp.ProjectMutationOrganizationLimitName, ratelimit.PerMinute(platformmcp.ProjectMutationsPerOrganizationPerMinute), ratelimit.WithMetrics(meterProvider)),
			}))

			var pluginPublisher *plugins.Service
			if pluginsGitHub != nil {
				logger.InfoContext(ctx, "GitHub publishing for plugins: enabled")
				pluginPublisher = plugins.NewPublisher(logger, db, auditLogger, pluginsGitHub, c.String("environment"), c.String("server-url"), featureFlags, staffOrg, marketplaceTokens).
					WithOrganizationHosts(orgHosts)
				if localPublisher != nil {
					if err := restoreLocalPluginRepositories(ctx, logger, db, localPublisher, pluginPublisher); err != nil {
						return fmt.Errorf("restore local plugin repositories: %w", err)
					}
				}
			} else {
				logger.InfoContext(ctx, "GitHub publishing for plugins: disabled")
			}
			// Plugin changes signal a debounced per-project publish rather than
			// waiting for the hourly rollout sweep to notice them. Both stay nil
			// when GitHub publishing is off: the worker has no publisher then, so
			// an enqueued run could only fail. They are declared as the interface
			// types on purpose — a typed nil pointer here would read as non-nil
			// through the interface and defeat the services' own nil guards.
			var pluginsPublishSignaler plugins.PluginSyncSignaler
			var skillsPublishSignaler skills.PluginPublishSignaler
			if pluginsGitHub != nil && temporalEnv != nil {
				publishSignaler := &background.TemporalPluginPublisher{TemporalEnv: temporalEnv}
				pluginsPublishSignaler, skillsPublishSignaler = publishSignaler, publishSignaler
			}
			roleManager.WithPluginPublisher(pluginsPublishSignaler)
			if pluginPublisher != nil {
				pluginPublisher.WithDistributionAdmission(distributionAdmission)
			}
			pluginsSvc := plugins.NewService(logger, tracerProvider, db, sessionManager, cache.NewRedisCacheAdapter(redisClient), authzEngine, auditLogger, pluginsGitHub, c.String("environment"), c.String("server-url"), featureFlags, pluginsPublishSignaler, staffOrg, marketplaceTokens).
				WithDistributionAdmission(distributionAdmission).WithPublicationRequests(publicationEmit).WithOrganizationHosts(orgHosts)
			plugins.Attach(mux, pluginsSvc)
			agentService.WithClaudeObservabilityPlugins(pluginsSvc)

			productfeatures.Attach(mux, productfeatures.NewService(logger, tracerProvider, db, sessionManager, redisClient, authzEngine, auditLogger, productfeatures.DeploymentCapabilities{
				AssistantsAvailable: assistantsCore.RuntimeAvailable(),
				FunctionsAvailable:  functionsAvailable,
			}))
			sigintSvc := sigint.NewService(logger, tracerProvider, db, sessionManager, authzEngine, auditLogger, productFeatures)
			sigint.Attach(mux, sigintSvc)
			skillefficacy.Attach(mux, skillefficacy.NewService(logger, tracerProvider, db, sessionManager, authzEngine, productFeatures, auditLogger, telemetryrepo.New(chReadDB)))
			// The manual trigger bypasses the write-throttled signaler on purpose:
			// an admin pressing "run now" wants the coordinator woken immediately,
			// not coalesced into the chat-write cooldown.
			intentPoliciesClassifier, err := newIntentPoliciesClassifier(c, guardianPolicy)
			if err != nil {
				return err
			}
			intentPoliciesSvc, err := intentpolicies.NewService(logger, tracerProvider, db, sessionManager, authzEngine, featureFlags, chatWriter, completionsClient, intentPoliciesClassifier, publishers.IntentPolicyAssessments)
			if err != nil {
				return fmt.Errorf("create intent policies service: %w", err)
			}
			intentPoliciesSvc.WithTranscripts(transcripts)
			intentpolicies.Attach(mux, intentPoliciesSvc)
			chatanalysis.Attach(mux, chatanalysis.NewService(logger, tracerProvider, db, sessionManager, authzEngine, auditLogger,
				&background.TemporalChatAnalysisSignaler{TemporalEnv: temporalEnv, Logger: logger}))
			openRouterAdminCoordinator := &background.TemporalOpenRouterAdminCoordinator{TemporalEnv: temporalEnv}
			openrouterkeys.Attach(mux, openrouterkeys.NewService(logger, tracerProvider, db, sessionManager, authzEngine, auditLogger, openRouter, aiProviderKeys, openRouterAdminCoordinator))
			// Platform break-glass remains separately unavailable; this composition is
			// intentionally customer-only and enforces ordinary live admin sessions.
			// DNO-979 owns production definitions and authoritative validators. Keep
			// this break-glass transport mounted but explicitly unavailable until
			// that safe lifecycle composition exists.
			killswitches.AttachPlatformService(mux, killswitches.NewPlatformService(logger, tracerProvider, db, sessionManager, authzEngine, nil))
			killswitchService, err := killswitchapi.NewService(logger, tracerProvider, db, sessionManager, authzEngine, auditLogger)
			if err != nil {
				return fmt.Errorf("build customer killswitch service: %w", err)
			}
			killswitchapi.Attach(mux, killswitchService)
			skillsService := skills.NewService(logger, tracerProvider, db, sessionManager, authzEngine, productFeatures, auditLogger,
				&background.TemporalSkillSuggestionSignaler{TemporalEnv: temporalEnv, Logger: logger, StartDelay: 0}, skillsPublishSignaler, siteURL).
				WithFeatureProvider(featureFlags)
			skills.Attach(mux, skillsService)
			commandsearch.Attach(mux, commandsearch.NewService(logger, tracerProvider, db, sessionManager, authzEngine, productFeatures))
			toolsetsSvc := toolsets.NewService(logger, tracerProvider, guardianPolicy, db, sessionManager, cache.NewRedisCacheAdapter(redisClient), authzEngine, auditLogger, temporalEnv, pluginsGitHub != nil, upstreamRevoker).WithNetworkAccessEligibility(networkIngressAdmission).
				WithPublicationRequests(publicationEmit)
			mcpMetadataService.WithPluginPublication(publicationEmit, pluginsPublishSignaler)
			toolsets.Attach(mux, toolsetsSvc)
			templates.Attach(mux, templates.NewService(logger, tracerProvider, db, sessionManager, toolsetsSvc, authzEngine, auditLogger))
			assetsService := assets.NewService(logger, tracerProvider, guardianPolicy, db, sessionManager, chatSessionsManager, assetStorage, c.String(usersessions.JWTSigningKeyFlag), authzEngine, auditLogger, functionsAvailable, riskFingerprinter)
			assets.Attach(mux, assetsService)
			if err := catalogreader.EnsureNativeCatalogSource(ctx, db); err != nil {
				return fmt.Errorf("ensure native catalog source: %w", err)
			}
			catalogValidator, err := mcpregistry.LoadValidator()
			if err != nil {
				return fmt.Errorf("catalog validator: %w", err)
			}
			// Catalogue entries missing a required secret in this
			// environment are hidden from discovery.
			catalogueSecrets, err := catalogue.CodeSecretSlots()
			if err != nil {
				return fmt.Errorf("load mcp catalogue secret slots: %w", err)
			}
			mcpCatalog := catalogreader.New(db, catalogreader.NewNativeReader(mcpregistry.New(db, catalogValidator).WithAssetBaseURL(siteURL).WithSecretSlots(catalogueSecrets)))
			deploymentsService := deployments.NewService(logger, tracerProvider, db, temporalEnv, sessionManager, assetStorage, posthogClient, siteURL, authzEngine, auditLogger, functionsAvailable)
			deployments.Attach(mux, deploymentsService)
			keys.Attach(mux, keys.NewService(logger, tracerProvider, db, sessionManager, c.String("environment"), authzEngine, auditLogger))
			authclients.Attach(mux, authclients.NewService(logger, tracerProvider, db, sessionManager, authzEngine, auditLogger, encryptionClient))
			// Hoisted so the services that authenticate as a customer's GCP identity
			// share one identity: they then agree on which impersonation targets are
			// refused, and probe for Speakeasy's own service account once between them
			// rather than once each.
			externalcredentials.Attach(mux, externalcredentials.NewService(logger, tracerProvider, meterProvider, db, sessionManager, authzEngine, auditLogger, gcpIdentity, productFeatures, ratelimit.NewRedisStore(redisClient)))
			externalkeys.Attach(mux, externalkeys.NewService(logger, tracerProvider, meterProvider, db, sessionManager, authzEngine, auditLogger, gcpIdentity, kmsSigningClients, productFeatures, ratelimit.NewRedisStore(redisClient)))
			orgencryptionapi.Attach(mux, orgencryptionapi.NewService(logger, tracerProvider, meterProvider, db, sessionManager, authzEngine, auditLogger, orgEncryption.Provisioner, productFeatures, ratelimit.NewRedisStore(redisClient)))
			jsonwebkeysets.Attach(mux, jsonwebkeysets.NewService(logger, tracerProvider, meterProvider, db, sessionManager, authzEngine, auditLogger, gcpIdentity, kmsSigningClients, productFeatures, ratelimit.NewRedisStore(redisClient)))
			issuerService := internalsessionissuers.NewService(logger, tracerProvider, meterProvider, db, sessionManager, authzEngine, auditLogger, issuerGate, internalSessionIssuerManager(identityProviderProvisioner), ratelimit.NewRedisStore(redisClient))
			issuerService.SetEMAIssuerTokenPurger(remotesessions.NewEMAIssuerTokenPurger(db))
			internalsessionissuers.Attach(mux, issuerService)
			internalsessionissuers.AttachDiscovery(mux, db, logger)
			identityproviderconnections.Attach(mux, identityproviderconnections.NewService(logger, tracerProvider, meterProvider, db, sessionManager, authzEngine, auditLogger, identityProviderProvisioner, okta.NewClientFactory(logger, guardianPolicy, clientAssertionSigner), clientSecrets, identityproviderconnections.NewDiscoverer(logger, guardianPolicy), ratelimit.NewRedisStore(redisClient), &background.OktaApplicationSyncTrigger{TemporalEnv: temporalEnv, Logger: logger}))
			oktaresourceconnections.Attach(mux, oktaresourceconnections.NewService(logger, tracerProvider, db, sessionManager, authzEngine, auditLogger, featureFlags))
			registryValidator, err := mcpregistry.LoadValidator()
			if err != nil {
				return fmt.Errorf("registry validator: %w", err)
			}
			hiddenmcpservers.Attach(mux, hiddenmcpservers.NewService(logger, tracerProvider, db, sessionManager, authzEngine))
			oktaserversuggestions.Attach(mux, oktaserversuggestions.NewService(logger, tracerProvider, db, sessionManager, authzEngine, auditLogger, registryValidator).WithSecretSlots(catalogueSecrets))
			cliauth.Attach(mux, cliauth.NewService(logger, tracerProvider, db, sessionManager, authzEngine, auditLogger, redisClient, c.String("environment")))
			chatsessionssvc.Attach(mux, chatsessionssvc.NewService(logger, tracerProvider, db, sessionManager, chatSessionsManager, authzEngine))
			environments.Attach(mux, environments.NewService(logger, tracerProvider, db, sessionManager, encryptionClient, authzEngine, auditLogger))

			networkIngressQueue := c.String(networkIngressQueueFlag)
			// Temporal is optional for the MCP-only serving tier. The client
			// reports lifecycle delivery as unconfigured when it has no Temporal
			// client, so leave it unset rather than dereferencing a nil environment.
			networkIngressClient := &background.NetworkIngressClient{Client: nil, Queue: networkIngressQueue}
			if temporalEnv != nil {
				networkIngressClient.Client = temporalEnv.Client()
			}
			ingressPublicationRequester := plugins.PublicationRequests{Enabled: publicationEmit}
			networkIngressService := networkingress.NewServiceWithPublication(logger, tracerProvider, db, sessionManager, authzEngine, orgEncryption.NetworkIngressCredentials(logger, encryptionClient), auditLogger, networkIngressAdmission, networkingress.NewOutboxRequester(networkIngressQueue), ingressPublicationRequester, networkIngressClient)
			networkIngressService.UseGateway(networkIngressConfig.Gateway)
			networkingress.Attach(mux, networkIngressService, networkIngressEnabled)
			mcpServersService := mcpservers.NewService(logger, tracerProvider, db, sessionManager, authzEngine, auditLogger, temporalEnv, toolDispositionCache, pluginsGitHub != nil, assetsService, upstreamRevoker, networkIngressAdmission).
				WithDistributionAdmission(distributionAdmission).WithPublicationRequests(publicationEmit).WithHostedServerWriter(toolsetsSvc).WithServerURL(serverURL)
			mcpservers.Attach(mux, mcpServersService)
			mcpfeedback.Attach(mux, mcpfeedback.NewService(logger, tracerProvider, db, sessionManager, authzEngine, auditLogger))
			mcpendpoints.Attach(mux, mcpendpoints.NewService(logger, tracerProvider, db, sessionManager, authzEngine, auditLogger, temporalEnv, pluginsGitHub != nil).
				WithDistributionAdmission(distributionAdmission).WithPublicationRequests(publicationEmit))
			metamcp.Attach(mux, metamcp.NewService(logger, tracerProvider, db, sessionManager, authzEngine, auditLogger, temporalEnv, networkIngressAdmission, mcpService.CodeModeAvailable, upstreamRevoker).
				WithDistributionAdmission(distributionAdmission).WithPluginPublisher(pluginsPublishSignaler).WithPublicationRequests(publicationEmit))
			remoteSessionsCache := cache.NewRedisCacheAdapter(redisClient)
			identityCommitter := remotesessions.NewIdentityCommitter(logger, db, encryptionClient, clientSecrets, auditLogger, serverURL, guardianPolicy, tunnelHTTPClient, oauthregistration.NewMetrics(logger, meterProvider))
			identityCommitter.SetCallbackOrigins(callbackOrigins)
			remoteSessionsService := remotesessions.NewService(logger, tracerProvider, meterProvider, db, sessionManager, authzEngine, encryptionClient, clientSecrets, env, guardianPolicy, tunnelHTTPClient, auditLogger, serverURL, identityCommitter, remotesessions.NewRefreshService(logger, meterProvider, db, encryptionClient, guardianPolicy, tunnelHTTPClient, remoteSessionsCache, remotesessions.WithRefreshIDTokenVerifier(idTokenVerifier), remotesessions.WithRefreshIssuerMetadataRefresher(issuerMetadataRefresher), remotesessions.WithRefreshSessionEnricher(remoteSessionEnricher), remotesessions.WithRefreshTokenEndpointAssertionSigner(clientAssertionSigner), remotesessions.WithRefreshConnectionRecorder(connectionRecorder), remotesessions.WithRefreshFeatureFlags(featureFlags), remotesessions.WithRefreshClientSecrets(clientSecrets), remotesessions.WithRefreshUpstreamTokens(upstreamTokens)), productFeatures, protectedResources)
			remoteSessionsService.SetServerConnectionTester(platformmcp.NewRemoteMCPReadinessProber(aiCatalog, logger, db, encryptionClient, guardianPolicy, remoteChallengeManager))
			userSessionsService := usersessions.NewService(aiCatalog, logger, tracerProvider, meterProvider, db, sessionManager, chatSessionsManager, authzEngine, auditLogger, guardianPolicy, tunnelHTTPClient, encryptionClient, clientSecrets, upstreamTokens, usersessions.NewSigner(c.String(usersessions.JWTSigningKeyFlag)), serverURL.String(), sharedAuthorizationServerHosts, ratelimit.NewRedisStore(redisClient), mcpService.CodeModeAvailable, clientAssertionSigner)
			userSessionsService.SetDashboardInspectClientRedirects(mcpService.DashboardInspectClientRedirects())
			userSessionsService.SetAssistantCallbackOrigins(serverURL, callbackOrigins.Outbound)
			usersessions.Attach(mux, userSessionsService)
			connectionHealthService := mcpconnectionhealth.NewService(logger, tracerProvider, db, chReadDB, sessionManager, authzEngine, featureFlags, mcpconnectionhealth.LogsEnabled(logsEnabled), riskFingerprinter.DeriveCurrentKey)
			mcpconnectionhealth.Attach(mux, connectionHealthService)
			tokenexchange.Attach(mux, tokenexchange.NewService(logger, tracerProvider, db, sessionManager, authzEngine, c.String("environment")))
			remoteSessionsService.SetCallbackOrigins(callbackOrigins)
			remoteSessionsService.SetFeatureFlags(featureFlags)
			remoteSessionsService.SetSpeakeasySigningAvailable(issuerSigner.Available())
			remoteSessionsService.SetSpeakeasyReadiness(identitychaining.SpeakeasyReadiness(logger, issuerGate, issuerSigner, featureFlags))
			remoteSessionsService.SetBindingAuthorizer(func(ctx context.Context, tx pgx.Tx, id uuid.UUID, write bool) error {
				authCtx, ok := contextvalues.GetAuthContext(ctx)
				if !ok || authCtx == nil {
					return oops.C(oops.CodeNotFound)
				}
				predicate := agentmanagement.OwnedAgentAuthorize
				if write {
					predicate = agentmanagement.OwnedAgentSetup
				}
				authorizer := agentmanagement.NewAuthorizer(authzEngine)
				_, _, err := authorizer.RequireAgentOwnerForUpdate(ctx, tx, id, predicate)
				if err != nil && !write {
					_, _, err = authorizer.RequireAgentOwnerForUpdate(ctx, tx, id, agentmanagement.OwnedAgentSetup)
				}
				if err != nil {
					return fmt.Errorf("authorize attachment owner: %w", err)
				}
				return nil
			})
			bindingRefreshAttempts := remotesessions.NewBindingRefreshAttempts(logger, cache.NewRedisCacheAdapter(redisClient))
			remoteSessionsService.SetBindingRefreshAttempts(bindingRefreshAttempts)
			mcpService.SetBindingRefreshAttempts(bindingRefreshAttempts)
			mcpService.SetConsentBindingService(remoteSessionsService)
			remotesessions.Attach(mux, remoteSessionsService)
			remoteMcpService := remotemcp.NewService(logger, tracerProvider, db, sessionManager, encryptionClient, authzEngine, guardianPolicy, auditLogger, mcpServersService, featureFlags).WithServerURL(serverURL).
				WithDistributionAdmission(distributionAdmission)
			remotemcp.Attach(mux, remoteMcpService)
			unproxiedmcp.Attach(mux, unproxiedmcp.NewService(logger, tracerProvider, db, sessionManager, authzEngine, auditLogger))
			tunnelService := tunneledmcp.NewService(logger, tracerProvider, db, sessionManager, authzEngine, auditLogger, route.NewRedis(redisClient), redisClient)
			tunnelService.Metrics = tunnelmetrics.NewStore(chDB)
			tunneledmcp.Attach(mux, tunnelService)
			mcpRuntime, err := buildMCPServerRuntime(mcpServerRuntimeDependencies{
				AICatalog: aiCatalog,
				MCP:       mcpService,
				Metadata:  mcpMetadataService,
			})
			if err != nil {
				return fmt.Errorf("build MCP server runtime: %w", err)
			}
			triggers.Attach(mux, triggers.NewService(logger, tracerProvider, db, sessionManager, authzEngine, triggerApp, auditLogger))
			tools.Attach(mux, tools.NewService(logger, tracerProvider, db, sessionManager, authzEngine, platformFeatureChecker, assistantPlatformExtras))
			resources.Attach(mux, resources.NewService(logger, tracerProvider, db, sessionManager, authzEngine))
			// One probe serves both the authority and tool-declarations slots:
			// they are two views of the same remote prober.
			remoteProber := remoteprobe.New(logger, guardianPolicy)
			mcpApprovalService := mcpapproval.NewService(logger, tracerProvider, db, sessionManager, authzEngine, featureFlags, auditLogger,
				mcpapprovalevidence.NewAssembler(
					packagemeta.NewClient(guardianPolicy.PooledClient()),
					repometa.NewClient(guardianPolicy.PooledClient(), repometa.WithToken(c.String("github-evidence-token"))),
					mcpapprovaladvisories.NewClient(guardianPolicy.PooledClient()),
					domainmeta.NewClient(guardianPolicy.PooledClient()),
					telemetryrepo.New(chDB),
					remoteProber,
					remoteProber,
					mcpapprovalcatalog.New(logger, db, mcpCatalog),
				),
				func(ctx context.Context, run mcpapproval.ResearchRun) error {
					_, err := background.ExecuteMcpResearchWorkflow(ctx, temporalEnv, activities.McpResearchInput{
						ReportID:  run.ReportID,
						RequestID: run.RequestID,
						ProjectID: run.ProjectID,
						OrgID:     run.OrgID,
					})
					if err != nil {
						return fmt.Errorf("execute research workflow: %w", err)
					}
					return nil
				})
			mcpapproval.Attach(mux, mcpApprovalService)
			mcpmetadata.Attach(mux, mcpMetadataService)
			if c.Bool("registry-discovery-enabled") {
				registry := mcpregistry.New(db, registryValidator).WithAssetBaseURL(siteURL).WithSecretSlots(catalogueSecrets)
				if err := registry.AttachDiscovery(ctx, logger, mux, true, auth.New(logger, db, sessionManager, authzEngine), authzEngine); err != nil {
					return fmt.Errorf("registry discovery readiness: %w", err)
				}
			}
			externalMCPService := externalmcp.NewService(logger, tracerProvider, db, sessionManager, mcpCatalog, authzEngine, callbackOrigins.Outbound)
			externalMCPService.SetCallbackOrigins(callbackOrigins)
			externalmcp.Attach(mux, externalMCPService)
			riskSignaler := background.NewThrottledSignaler(
				&background.TemporalRiskAnalysisSignaler{TemporalEnv: temporalEnv, Logger: logger},
				analysisstatus.SignalCooldown,
				logger,
			)
			// An organization administrator's plugin write is the review a Shadow
			// MCP block policy asks for; the guard records it through the approval
			// service so the server shows in the inventory as approved.
			distributionAdmission.WithApprover(mcpApprovalService)
			// Without Temporal there is no coordinator to describe, so Platform MCP
			// serves get_risk_analysis_status as its stub instead of a live service
			// that would fail on every call.
			var riskAnalysisDescriber analysisstatus.Describer
			if temporalEnv != nil {
				riskAnalysisDescriber = riskSignaler
			}
			riskFindings := riskchrepo.New(chDB)
			widgetsSvc := widgets.NewService(logger, tracerProvider, db, sessionManager, authzEngine, auditLogger)
			dashboardsSvc := dashboards.NewService(logger, tracerProvider, db, sessionManager, authzEngine, auditLogger)
			workloadPolicySvc := workloadpolicy.NewService(logger, tracerProvider, db, sessionManager, authzEngine, auditLogger, sharedAuthorizationServerHosts, ratelimit.NewRedisStore(redisClient))
			channelsCfg := channelsConfig{
				Logger: logger, Mux: mux, DB: db, ServerURL: serverURL, DashboardURL: siteURL,
				Authz: authzEngine, Sessions: sessionManager, AuditLogger: auditLogger,
				Features: featureFlags, JWTSigningKey: c.String(usersessions.JWTSigningKeyFlag), resolveTarget: nil,
				AuthorizeLimiter:    entryPoints.Authorize,
				MessageBodies:       newChannelsMessageBodies(orgEncryption),
				RegistrationLimiter: entryPoints.ClientRegistration,
			}
			if err := configureChannels(ctx, channelsCfg); err != nil {
				return err
			}
			shutdownFuncs = append(shutdownFuncs, keepChannelsMessageKeysWarm(ctx, orgEncryption))
			dashboardInspectClientID, dashboardInspectRedirectURIs := mcpService.DashboardInspectClientRedirects()
			platformMCPCfg := platformMCPConfig{
				ContentKeys:                  riskFingerprinter,
				Transcripts:                  transcripts,
				DashboardInspectClientID:     dashboardInspectClientID,
				DashboardInspectRedirectURIs: dashboardInspectRedirectURIs,
				AuditLogs:                    auditService,
				AICatalog:                    aiCatalog,
				AuthorizeLimiter:             entryPoints.Authorize,
				CustomDomainTargetSuffix:     customDomainTargetSuffix,
				DeploymentRedeploy:           deploymentsService,
				AssistantIdentity:            assistantsSvc,
				WorkloadAssertionReuse:       workloadPolicySvc,
				InboundEMAUserIssuers:        userSessionsService,
				InboundEMARemoteIssuers:      remoteSessionsService,
				Workspaces:                   platformMCPWorkspaces{auth: authService, organizations: organizationsService},
				SignalAuthoring:              sigintSvc,
				Logger:                       logger,
				MeterProvider:                meterProvider,
				TracerProvider:               tracerProvider,
				Mux:                          mux,
				RegistrationLimiter:          entryPoints.ClientRegistration,
				DB:                           db,
				Redis:                        redisClient,
				ServerURL:                    serverURL,
				CallbackOrigins:              callbackOrigins,
				OutboundCallbackOrigin:       callbackOrigins.Outbound,
				IssuerGate:                   issuerGate,
				IssuerSigner:                 issuerSigner,
				DashboardURL:                 siteURL,
				Environment:                  c.String("environment"),
				JWTSigningKey:                c.String(usersessions.JWTSigningKeyFlag),
				ProductFeatures:              productFeatures,
				FeatureFlags:                 featureFlags,
				DistributionAdmission:        distributionAdmission,
				Authz:                        authzEngine,
				Encryption:                   encryptionClient,
				UpstreamTokens:               upstreamTokens,
				Identity:                     identityResolver,
				Sessions:                     sessionManager,
				Catalog:                      mcpCatalog,
				GuardianPolicy:               guardianPolicy,
				RemoteChallengeManager:       remoteChallengeManager,
				IdentityCommitter:            identityCommitter,
				AuditLogger:                  auditLogger,
				DataExportRouteTests:         dataExportRouteTests,
				AccessRoles:                  roleClient,
				PluginManagement:             pluginsSvc,
				DirectoryReview:              accessService,
				PluginPublisher:              pluginPublisher,
				PluginPublishSignaler:        pluginsPublishSignaler,
				NetworkAccessAdmission:       networkIngressAdmission,
				PublicationRequests:          plugins.PublicationRequests{Enabled: publicationEmit},
				TemporalEnv:                  temporalEnv,
				ProjectCore:                  projects.NewCore(logger.With(attr.SlogComponent("projects")), auditLogger, temporalEnv, pluginsGitHub != nil),
				Skills:                       skillsService,
				GatewaySessions:              userSessionsService,
				AgentAuthorizationChecks:     accessService,
				SkillInsights:                telemetryrepo.New(chReadDB),
				RiskPolicyApprovals:          mcpApprovalService,
				RiskPolicySignaler:           riskSignaler,
				RiskPolicyCache:              shadowMCPClient,
				RiskExclusionReconciler:      &background.TemporalRiskExclusionReconciler{TemporalEnv: temporalEnv, Logger: logger},
				RiskAnalysisDescriber:        riskAnalysisDescriber,
				RiskFindings:                 riskFindings,
				RiskFindingList:              riskFindings,
				ChatRiskFindings:             riskFindings,
				RiskFalsePositiveFindings:    riskFindings,
				UserSearch:                   telemetryrepo.New(chReadDB),
				Telemetry:                    telemetryrepo.New(chReadDB),
				ToolUsage:                    telemetryrepo.New(chReadDB),
				ToolCallSearch:               telemetryrepo.New(chReadDB),
				TelemetryDrilldown:           telemetryrepo.New(chReadDB),
				GatewayActivity:              telemetryrepo.New(chDB),
				Analytics:                    analyticsSvc.Engine(),
				ConversationAccess:           chatService,
				Widgets:                      widgetsSvc,
				Dashboards:                   dashboardsSvc,
				WorkflowRun:                  posthogClient,
				CanonicalIdentity:            telemSvc,
				RecentToolCalls:              telemetryrepo.New(chReadDB),
				ConnectionHealth:             connectionHealthService,
				NetworkTraffic:               telemetryrepo.New(chReadDB),
				LogsEnabled:                  platformmcp.FeatureChecker(logsEnabled),
				ShadowInventory:              accessService,
				ShadowReview:                 mcpApprovalService,
				ServerIcons:                  mcpServersService,
				AssetStorage:                 assetStorage,
				SessionCapture:               platformmcp.FeatureChecker(sessionCaptureEnabled),
				SessionPortability:           platformmcp.FeatureChecker(sessionPortabilityEnabled),
				ChannelsAccess:               platformmcp.NewChannelsAccessService(logger, authzEngine, db, serverURL, featureFlags),
				CodeModeAvailable:            mcpService.CodeModeAvailable,
				OrganizationGatewayListing:   platformMCPOrganizationGatewayListing(mcpService),
				CodeExecutor:                 mcpService.CodeExecutor(),
				FunctionsDisabled:            !functionsAvailable,
			}
			agentService.WithConnectionStatuses(newAgentConnectionStatuses(platformMCPCfg)).
				WithConnectionsLimiter(ratelimit.New(ratelimit.NewRedisStore(redisClient), "agent-get-my-connections", agent.ConnectionsRate, ratelimit.WithMetrics(meterProvider)))
			platformMCPAssistant, err := configurePlatformMCP(ctx, platformMCPCfg)
			if err != nil {
				return err
			}
			mcp.Attach(mux, mcpRuntime.MCP, mcpRuntime.Metadata)
			if err := setNotFoundHandler(mux, mcp.NotFoundHandler(logger)); err != nil {
				return err
			}
			mcp.AttachAuthenticationHost(mcpAuthenticationHost, mcpRuntime.MCP)
			attachApprovals(mux, logger, approvalService, mcpRuntime.MCP, ratelimit.NewRedisStore(redisClient))
			if secret := c.String("slack-signing-secret"); secret != "" && secret != "unset" {
				approvalCards := slackapproval.NewCards(db, approvalService, orgHosts)
				slackInteractions := slackapproval.NewInteractions(logger, approvalCards, slackapproval.NewHTTPResponder(guardianPolicy.PooledClient()), secret)
				slackEvents := slackapp.NewEvents(logger, db, speakeasySlackDirectory, triggerApp, slackapi.NewClient("", guardianPolicy.PooledClient()), secret, assistantIdentities).
					WithDashboardURL(siteURL.String()).
					WithAssistantsDisabled(!assistantsCore.RuntimeAvailable()).
					WithHome(slackapp.NewHomeSource(logger, db, featureFlags).WithServerURL(serverURL))
				// Clicks go to the handler that owns their action ID: Home tab
				// approvals to the Slack app, approval DMs to slackapproval,
				// access request DMs to slackrequests.
				// Anything else is verified and acknowledged by the router.
				slackRouter := slackdm.NewRouter(logger, secret)
				slackRouter.
					Handle(slackapp.HomeActionPrefix, slackapp.NewHomeInteractions(slackEvents, approvalService, slackRouter.Unclaimed())).
					Handle(slackapproval.ActionPrefix, slackInteractions).
					Handle(slackrequests.ActionPrefix, slackrequests.NewInteractions(logger, slackrequests.NewCards(db, orgHosts), accessService, slackdm.NewHTTPResponder(guardianPolicy.PooledClient()), secret))
				o11y.AttachHandler(mux, http.MethodPost, slackdm.InteractionsPath, slackRouter.ServeHTTP)
				o11y.AttachHandler(mux, http.MethodPost, slackapp.EventsPath, slackEvents.ServeHTTP)
			}

			analyticsSvc.WithConversationAccess(chatService)
			chat.Attach(mux, chatService)
			variations.Attach(mux, variations.NewService(logger, tracerProvider, db, sessionManager, authzEngine, auditLogger))
			customdomains.Attach(mux, customdomains.NewService(
				logger,
				tracerProvider,
				db,
				sessionManager,
				&background.CustomDomainRegistrationClient{TemporalEnv: temporalEnv},
				authzEngine,
				auditLogger,
				func(ctx context.Context, dbtx pgx.Tx, organizationID string, customDomainID uuid.UUID) (bool, error) {
					return networkingressrepo.New(dbtx).HasActiveNetworkIngressForCustomDomain(ctx, networkingressrepo.HasActiveNetworkIngressForCustomDomainParams{
						OrganizationID: organizationID,
						CustomDomainID: uuid.NullUUID{UUID: customDomainID, Valid: true},
					})
				},
				customDomainCNAMEFromCLI(c),
				customDomainARecords,
				customDomainTargetSuffix,
			).WithPublicationRequests(plugins.PublicationRequests{Enabled: publicationEmit}))
			usage.Attach(mux, usage.NewService(logger, tracerProvider, db, sessionManager, billingRepo, serverURL, siteURL, posthogClient, openRouter, openRouterKeyRefresher, stripeClient, authzEngine, telemetryrepo.New(chReadDB), auditLogger, productFeatures, trialEmailNotifier, chReadDB, staffOrg))
			tm.Attach(mux, telemSvc)
			analytics.Attach(mux, analyticsSvc)
			widgets.Attach(mux, widgetsSvc)
			dashboards.Attach(mux, dashboardsSvc)
			workloadpolicy.Attach(mux, workloadPolicySvc)
			functions.Attach(mux, functions.NewService(logger, tracerProvider, db, runnerKeys, tigrisStore))
			otelService := otelsvc.NewService(logger, tracerProvider, db, chDB, sessionManager, authzEngine, otelsvc.FeatureChecker(logsEnabled), publishers.OTELSpans, publishers.OTELLogs, publishers.OTELMetrics)
			// Exports accepted on /otel/v1/* also run the hooks telemetry
			// writers, so usage and cost attribution do not depend on which
			// OTLP ingest edge a producer is configured with.
			otelService.SetHooksSink(hooksService)
			otelsvc.Attach(mux, otelService)

			// riskSignaler.Shutdown is intentionally NOT registered as a shutdownFunc.
			// runShutdown runs every func concurrently, which races temporalClient.Close()
			// against the signaler's trailing-edge flush over the same gRPC connection
			// ("grpc: the client connection is closing"). Instead it is flushed
			// synchronously in the drain goroutine below, while Temporal is still open.
			riskReconciler := &background.TemporalRiskExclusionReconciler{TemporalEnv: temporalEnv, Logger: logger}
			riskResultsCleaner := &background.TemporalRiskPolicyResultsCleaner{TemporalEnv: temporalEnv, Logger: logger}
			shadowMCPInventoryRepo := telemetryrepo.New(chDB)
			riskService := risk.NewService(
				logger,
				tracerProvider,
				db,
				sessionManager,
				authzEngine,
				riskSignaler,
				riskReconciler,
				riskResultsCleaner,
				completionsClient,
				shadowMCPClient,
				auditLogger,
				cache.NewRedisCacheAdapter(redisClient),
				c.String(usersessions.JWTSigningKeyFlag),
				mcpApprovalService,
				hookPIIScanner,
				hookPIScanner,
				featureFlags,
				celEngine,
				builtinPresets,
				hookPromptJudge,
				policybypass.ReconcilePolicyURLs,
				func(ctx context.Context, projectID uuid.UUID, canonicalURLs []string) ([]string, error) {
					urls, err := shadowMCPInventoryRepo.ListExistingShadowMCPInventoryURLs(ctx, telemetryrepo.ListExistingShadowMCPInventoryURLsParams{
						GramProjectID:       projectID.String(),
						CanonicalServerURLs: canonicalURLs,
					})
					if err != nil {
						return nil, fmt.Errorf("list existing shadow mcp inventory urls: %w", err)
					}
					return urls, nil
				},
				mcpFindingEvidence,
				riskchrepo.New(chDB),
				assetStorage,
				metering.NewRiskRecorder(publishers.MeterReadings),
				platformToolsets,
				approvalService,
			)
			riskService.WithTranscripts(transcripts)
			chatWriter.AddObserver(riskService)
			risk.Attach(mux, riskService)

			spendEvaluator := &background.TemporalSpendRuleEvaluator{TemporalEnv: temporalEnv}
			spendrules.Attach(mux, spendrules.NewService(
				logger,
				tracerProvider,
				db,
				chDB,
				sessionManager,
				authzEngine,
				auditLogger,
				spendCelEngine,
				cache.NewRedisCacheAdapter(redisClient),
				featureFlags,
				spendEvaluator,
			))

			// Fresh spend-relevant telemetry (Claude Code OTEL logs,
			// Codex/Cursor usage rows) triggers a throttled per-org
			// evaluation so breached budgets block within seconds instead of
			// waiting for the scheduled sweep. Flushed in the drain goroutine
			// below, not via shutdownFuncs, for the same gRPC-close race
			// reason as riskSignaler.
			spendUsageTrigger := spendrules.NewUsageTrigger(
				logger,
				cache.NewRedisCacheAdapter(redisClient),
				spendEvaluator,
				spendrules.UsageSignalCooldown,
			)
			telemLogger.AddObserver(spendUsageTrigger)

			maps.Copy(platformToolsets, platformtools.BuildToolsets(platformtools.ToolsetDependencies{
				AssistantMemoryTools:         memoryTools,
				AssistantSkillTools:          skillTools,
				AssistantTriggerTools:        triggerTools,
				PlatformMCPReadTools:         assistant_platform_mcp_adapter.ExternalTools(platformMCPAssistant.Tools, platformMCPAssistant.Authorizer),
				PlatformMCPReadActingContext: assistant_platform_mcp_adapter.ActingContext(platformMCPAssistant.Authorizer),
				SpeakeasySlackTools:          platformtoolsruntime.SpeakeasySlackTools(guardianPolicy.PooledClient(), triggerApp, speakeasySlackDirectory),
				AssistantSlackTools:          platformtoolsruntime.AssistantSlackTools(guardianPolicy.PooledClient(), triggerApp, encryptionClient, serverURL, slackAppCredentials),
			}))

			// Requests get their own base context so the shutdown deadline can
			// cancel the ones still running without cancelling ctx, which the
			// flushes and probe drain after it still need.
			requestCtx, cancelRequests := context.WithCancelCause(ctx)
			defer cancelRequests(nil)
			srv := &http.Server{
				Addr:              c.String("address"),
				Handler:           mux,
				ReadHeaderTimeout: 10 * time.Second,
				// IdleTimeout must exceed the fronting GCLB's backend keepalive
				// timeout so the backend retires an idle connection AFTER the LB
				// would, never before. If the backend closes first the LB can
				// still have an outstanding request on that connection and the
				// client sees a TCP RST - the transient reset this change set is
				// hardening against. GCLB's backend keepalive is a fixed 600s and
				// not configurable, and Google explicitly requires the backend's
				// value to be > 600s, so 620s. No WriteTimeout: it is an absolute
				// deadline on the whole response and would sever the long-lived
				// SSE/MCP streams this mux also serves.
				IdleTimeout: 620 * time.Second,
				BaseContext: func(net.Listener) context.Context {
					return requestCtx
				},
			}

			sigctx, sigcancel := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
			defer sigcancel()

			group := pool.New()

			if c.Bool("dev-single-process") {
				orgEncryptionMigrator, err := orgEncryption.Migrator(logger, db, encryptionClient, meterProvider)
				if err != nil {
					return err
				}

				// Only the in-process worker provisions custom domain resources;
				// the API server itself never talks to the Kubernetes API.
				k8sClient, err := k8s.InitializeK8sClient(ctx, logger, c.String("environment"), c.String("custom-domain-k8s-namespace"), c.String("custom-domain-backend-service"), c.String("custom-domain-server-backend-service"))
				if err != nil {
					return fmt.Errorf("failed to create kubernetes client: %w", err)
				}

				guideDelivery, err := catalogPromotionDelivery(c, guardianPolicy, tracerProvider)
				if err != nil {
					return fmt.Errorf("configure catalogue guide delivery: %w", err)
				}

				workerInterruptCh := make(chan any)
				group.Go(func() {
					<-sigctx.Done()
					close(workerInterruptCh)
				})
				group.Go(func() {
					piScanner := promptinjection.NewScanner(logger, newPICascade(ctx, logger, tracerProvider, meterProvider, completionsClient, guardianPolicy, openRouter, orEndpoints, db, transcripts).Classify)

					var slackDirectoryRefresher slackdirectoryconnections.TokenRefresher
					if id, secret := c.String("slack-client-id"), c.String("slack-client-secret"); id != "" && id != "unset" && secret != "" && secret != "unset" {
						slackDirectoryRefresher = slackdirectoryconnections.NewOAuthProvider(slackapi.NewClient("", guardianPolicy.PooledClient()), id, secret, "")
					}

					temporalWorker := background.NewTemporalWorker(temporalEnv, logger, tracerProvider, meterProvider, &background.WorkerOptions{
						Connections:                    connectionRecorder,
						Transcripts:                    transcripts,
						FleetHealthCache:               admin.NewHookClientsCache(logger, cache.NewRedisCacheAdapter(redisClient), tm.NewHookClients(chDB), deviceagentversions.NewStore(redisClient)),
						HookFleetMetrics:               newHookFleetMetrics(ctx, logger, meterProvider, db, chReadDB),
						CatalogPromotions:              catalogpromotion.New(logger, db, mcpregistry.New(db, registryValidator).WithAssetBaseURL(siteURL), productFeatures, tm.NewMCPServerHealth(db, chDB), guideDelivery, guardianPolicy).WithIntake(catalogPromotionIntake(c, guardianPolicy)),
						MemoryEvals:                    evalrun.NewRunner(logger, db, chatClient),
						ChannelsMessageBodies:          newChannelsMessageBodies(orgEncryption),
						CatalogPromotionDeliveryPaused: c.Bool("catalog-promotion-delivery-paused"),
						GuardianPolicy:                 guardianPolicy,
						TunnelHTTPClient:               tunnelHTTPClient,
						DB:                             db,
						EncryptionClient:               encryptionClient,
						ClientSecrets:                  clientSecrets,
						UpstreamTokens:                 upstreamTokens,
						AIProviderKeys:                 aiProviderKeys,
						RunnerKeys:                     runnerKeys,
						DeviceIntegrationCredentials:   orgEncryption.DeviceIntegrationCredentials(logger, encryptionClient),
						SlackDirectoryCredentials:      orgEncryption.SlackDirectoryCredentials(logger, encryptionClient),
						FeatureProvider:                featureFlags,
						AssetStorage:                   assetStorage,
						SlackClient:                    slackClient,
						SlackDirectoryTokenRefresher:   slackDirectoryRefresher,
						ChatMessageWriter:              chatWriter,
						ChatClient:                     chatClient,
						OpenRouter:                     openRouter,
						OpenRouterSpend:                openRouter,
						K8sClient:                      k8sClient,
						ExpectedTargetCNAME:            customDomainCNAMEFromCLI(c),
						ExpectedARecords:               customDomainARecords,
						CustomDomainTargetSuffix:       customDomainTargetSuffix,
						GitHubEvidenceToken:            c.String("github-evidence-token"),
						RemoteSessionRefreshPolicy:     refreshPolicy,
						SiteURL:                        siteURL,
						ServerURL:                      serverURL,
						OrgHosts:                       orgHosts,
						OrganizationIssuerHosts:        sharedAuthorizationServerHosts,
						StaffOrganization:              staffOrg,
						BillingTracker:                 billingTracker,
						BillingRepository:              billingRepo,
						StripeClient:                   stripeClient,
						RedisClient:                    redisClient,
						PosthogClient:                  posthogClient,
						FunctionsDeployer:              functionsOrchestrator,
						FunctionsVersion:               runnerVersion,
						RagService:                     ragService,
						MCPCatalog:                     mcpCatalog,
						TelemetryLogger:                telemLogger,
						ClickhouseConn:                 chDB,
						MeterReadConn:                  chReadDB,
						TelemetryRepo:                  telemetryrepo.New(chDB),
						TriggersApp:                    triggerApp,
						CacheAdapter:                   cache.NewRedisCacheAdapter(redisClient),
						IssuerMetadataRefresher:        issuerMetadataRefresher,
						RemoteSessionAssertionSigner:   clientAssertionSigner,
						IssuerKeySweeper:               issuerKeySweeper(identityProviderProvisioner),
						OrganizationEncryptionSweeper:  orgEncryptionSweeper(orgEncryption.Provisioner),
						OrganizationEncryptionMigrator: orgEncryptionMigrator,
						StartupSeeds:                   startupSeeds(logger, db, siteURL, catalogue.NewPlatformIconStore(assets.NewPlatformService(logger, tracerProvider, guardianPolicy, db, assetStorage), siteURL, logger), callbackOrigins.Outbound),
						EmailService:                   emailService,
						AssistantsCore:                 assistantsCore,
						TemporalEnv:                    temporalEnv,
						PIScanner:                      piScanner,
						AuditLogger:                    auditLogger,
						WorkOSClient:                   backgroundWorkOSClient,
						ProductFeatures:                productFeatures,
						PluginPublisher:                pluginPublisher,
						PublicationRequests:            plugins.PublicationRequests{Enabled: publicationEmit},
						Publishers:                     publishers,
						TrialEmailsService:             trialEmailsService,
						TrialFixtureHandler:            newTrialFixtureHandler(c.String("environment"), db, productFeatures),
						RiskFingerprinter:              riskFingerprinter,
						DisableRiskRetroReconcile:      c.Bool("disable-clickhouse-risk-retro-reconcile"),
						LLMAnalyzerEnabled:             llmAnalyzerConfigFromCLI(c).Enabled(),
					})
					lockDB, err := newNetworkIngressLockDB(ctx, logger, meterProvider, c)
					if err != nil {
						logger.ErrorContext(ctx, "configure network ingress worker", attr.SlogError(err))
						return
					}
					defer lockDB.Close()
					executor, err := newNetworkIngressExecutor(logger, meterProvider, db, lockDB, orgEncryption.NetworkIngressCredentials(logger, encryptionClient), orgEncryption.Service, orgEncryption.Provisioner, networkIngressConfig, ingressPublicationRequester)
					if err != nil {
						logger.ErrorContext(ctx, "configure network ingress worker", attr.SlogError(err))
						return
					}
					temporalWorker.RegisterNetworkIngress(executor, networkIngressConfig.ReconcileTaskQueue)
					networkIngressAdmission.SetReconcilerReady(true)
					defer networkIngressAdmission.SetReconcilerReady(false)
					if err := temporalWorker.Run(workerInterruptCh); err != nil {
						logger.ErrorContext(ctx, "temporal worker failed", attr.SlogError(err))
					}
				})
			}

			group.Go(func() {
				<-sigctx.Done()

				logger.InfoContext(ctx, "shutting down server")

				graceCtx, graceCancel := context.WithTimeoutCause(
					context.WithoutCancel(ctx),
					shutdownDrainTimeout,
					errors.New("graceful shutdown timed out"),
				)
				defer graceCancel()

				// Listen streams never finish on their own, so end them first and
				// let their clients reconnect to a replica that is still serving.
				mcpService.StartDrain(requestInterruptAfter)
				drainHTTPServer(ctx, logger, srv, cancelRequests, shutdownDrainTimeout, "failed to shutdown server")

				// HTTP shutdown has quiesced handlers that produce realtime
				// recordings. Closing scanner admission here also makes the
				// timeout path safe, then drains recordings before runShutdown stops
				// the shared meter publisher.
				if err := riskScanner.Shutdown(graceCtx); err != nil {
					logger.ErrorContext(ctx, "flush realtime risk meter recordings", attr.SlogError(err))
				}

				// The HTTP server is now fully drained, so no new risk signals are
				// produced. Flush the throttle's queued trailing signals here while the
				// Temporal client is still open - runShutdown closes it concurrently.
				if err := riskSignaler.Shutdown(graceCtx); err != nil {
					logger.ErrorContext(ctx, "flush pending risk signals", attr.SlogError(err))
				}
				if err := efficacySignaler.Shutdown(graceCtx); err != nil {
					logger.ErrorContext(ctx, "flush pending skill efficacy signals", attr.SlogError(err))
				}
				if err := chatAnalysisSignaler.Shutdown(graceCtx); err != nil {
					logger.ErrorContext(ctx, "flush pending chat analysis signals", attr.SlogError(err))
				}
				if err := spendUsageTrigger.Shutdown(graceCtx); err != nil {
					logger.ErrorContext(ctx, "flush pending spend rule usage signals", attr.SlogError(err))
				}
				if err := identityMapRefreshSignaler.Shutdown(graceCtx); err != nil {
					logger.ErrorContext(ctx, "flush pending identity map refresh triggers", attr.SlogError(err))
				}

				// The callbacks that start automatic remote-session verifications are
				// drained; the probes they detached still write verdicts and close
				// outbound sessions, so drain them before runShutdown closes the pool.
				// Keep their separate budget after graceCtx users so probe waiting
				// cannot consume time reserved for realtime recording flushes.
				drainCtx, cancelDrain := context.WithTimeout(context.WithoutCancel(ctx), probeDrainTimeout)
				if err := mcpService.Shutdown(drainCtx); err != nil {
					logger.ErrorContext(ctx, "drain automatic remote session verifications", attr.SlogError(err))
				}
				cancelDrain()
			})

			tlsEnabled := c.String("ssl-key-file") != "" && c.String("ssl-cert-file") != ""

			{
				controlServer := control.Server{
					Address:              c.String("control-address"),
					Logger:               logger.With(attr.SlogComponent("control")),
					EnableDebugEndpoints: c.Bool(controlDebugEndpointsFlag),
				}

				httpEndpoints := []*o11y.NamedResource[*o11y.HTTPEndpoint]{}
				listenAddr := srv.Addr
				if listenAddr == "" {
					listenAddr = ":8080"
				}
				host, port, _ := net.SplitHostPort(listenAddr)
				if host == "" {
					host = "localhost"
				}
				healthzEndpoint := &o11y.HTTPEndpoint{
					URL: &url.URL{
						Scheme: conv.Ternary(tlsEnabled, "https", "http"),
						Host:   net.JoinHostPort(host, port),
						Path:   "/healthz",
					},
					TLSCertificate: nil,
				}
				if tlsEnabled {
					cert, err := os.ReadFile(c.String("ssl-cert-file"))
					if err != nil {
						return fmt.Errorf("failed to read TLS certificate for health check: %w", err)
					}
					healthzEndpoint.TLSCertificate = cert
				}
				httpEndpoints = append(httpEndpoints, &o11y.NamedResource[*o11y.HTTPEndpoint]{Name: "api", Resource: healthzEndpoint})
				shutdown, err := controlServer.Start(c.Context, o11y.NewHealthCheckHandler(
					httpEndpoints,
					[]*o11y.NamedResource[*pgxpool.Pool]{{Name: "default", Resource: db}},
					[]*o11y.NamedResource[*redis.Client]{{Name: "default", Resource: redisClient}},
					temporalHealth,
				))
				if err != nil {
					return fmt.Errorf("failed to start control server: %w", err)
				}

				shutdownFuncs = append(shutdownFuncs, shutdown)
			}

			if tlsEnabled {
				logger.InfoContext(ctx, "server started with tls", attr.SlogServerAddress(c.String("address")))
				if err := srv.ListenAndServeTLS(c.String("ssl-cert-file"), c.String("ssl-key-file")); err != nil && !errors.Is(err, http.ErrServerClosed) {
					logger.ErrorContext(ctx, "server error", attr.SlogError(err))
				}
			} else {
				logger.InfoContext(ctx, "server started", attr.SlogServerAddress(c.String("address")))
				if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
					logger.ErrorContext(ctx, "server error", attr.SlogError(err))
				}
			}

			// ListenAndServe returns ErrServerClosed the instant srv.Shutdown is
			// called, not when the drain finishes. Wait for the drain goroutine to
			// fully complete before cancelling ctx: ctx is the server's BaseContext,
			// so cancelling it here would cancel every in-flight request mid-drain
			// and they would abort with context.Canceled instead of completing.
			group.Wait()
			// Both HTTP and Temporal share this detached refresher. A producer the
			// drain timed out on may still reach NoteUse, so close admission and
			// drain the work in flight before the DB closes.
			issuerMetadataRefresher.Shutdown()
			cancel()

			return nil
		},
		Before: func(ctx *cli.Context) error {
			return loadConfigFromFile(ctx, flags)
		},
		After: func(c *cli.Context) error {
			ctx := context.WithoutCancel(c.Context)
			defer dbClose()
			defer o11y.LogDefer(ctx, PullLogger(c.Context), "failed to shut down clickhouse client", func() error { return clickhouseShutdown(ctx) })
			defer o11y.LogDefer(ctx, PullLogger(c.Context), "failed to shut down clickhouse read client", func() error { return clickhouseReadShutdown(ctx) })
			return runShutdown(PullLogger(c.Context), c.Context, shutdownFuncs)
		},
	}
}

// parsePlatformHosts reads --platform-hosts. It refuses the alternate
// authentication host, whose middleware runs first and would divert that host
// to its MCP-only routes.
func parsePlatformHosts(c *cli.Context, authenticationHost *mcp.AuthenticationHost) (map[string]string, error) {
	hosts, err := customdomains.ParsePlatformHosts(c.StringSlice(platformHostsFlag))
	if err != nil {
		return nil, fmt.Errorf("invalid platform hosts: %w", err)
	}
	if _, ok := hosts[authenticationHost.Host()]; ok {
		return nil, fmt.Errorf("invalid platform hosts: %s is the authentication host", authenticationHost.Host())
	}
	return hosts, nil
}

// platformOrigins lists the browser origins of the platform hosts.
func platformOrigins(hosts map[string]string) []string {
	return slices.Sorted(maps.Values(hosts))
}

// fixtureRedirectOrigins are the origins Speakeasy's remote sign-in callbacks
// use: the server's own, and the configured outbound and registration
// callback origins.
func fixtureRedirectOrigins(serverURL *url.URL, origins remotesessions.CallbackOrigins) []string {
	out := []string{serverURL.Scheme + "://" + serverURL.Host}
	for _, u := range []*url.URL{origins.Outbound, origins.Registration} {
		if u != nil && u.Host != "" {
			out = append(out, u.Scheme+"://"+u.Host)
		}
	}
	return out
}

// setNotFoundHandler installs handler as the answer to requests no route on
// mux matches. A mux has one not-found handler, so each listener sets it once
// where the mux is assembled. goa's Muxer interface does not expose chi's
// NotFound, so it is reached through the router goahttp.NewMuxer embeds.
func setNotFoundHandler(mux goahttp.Muxer, handler http.HandlerFunc) error {
	router, ok := mux.(interface{ NotFound(http.HandlerFunc) })
	if !ok {
		return fmt.Errorf("set not-found handler: %T does not support one", mux)
	}
	router.NotFound(handler)
	return nil
}
