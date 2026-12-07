package agent

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"
	goahttp "goa.design/goa/v3/http"
	goa "goa.design/goa/v3/pkg"
	"goa.design/goa/v3/security"
	"golang.org/x/sync/errgroup"

	gen "github.com/speakeasy-api/gram/server/gen/agent"
	srv "github.com/speakeasy-api/gram/server/gen/http/agent/server"
	"github.com/speakeasy-api/gram/server/internal/access"
	accessrepo "github.com/speakeasy-api/gram/server/internal/access/repo"
	"github.com/speakeasy-api/gram/server/internal/agent/aitargets"
	"github.com/speakeasy-api/gram/server/internal/agent/repo"
	"github.com/speakeasy-api/gram/server/internal/agents"
	"github.com/speakeasy-api/gram/server/internal/aivendors"
	"github.com/speakeasy-api/gram/server/internal/assets"
	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/auth"
	"github.com/speakeasy-api/gram/server/internal/auth/deviceagenttoken"
	"github.com/speakeasy-api/gram/server/internal/auth/sessions"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/constants"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/deviceagentversions"
	"github.com/speakeasy-api/gram/server/internal/deviceidentity"
	"github.com/speakeasy-api/gram/server/internal/feature"
	"github.com/speakeasy-api/gram/server/internal/growthsignals"
	"github.com/speakeasy-api/gram/server/internal/marketplace"
	"github.com/speakeasy-api/gram/server/internal/mcp"
	"github.com/speakeasy-api/gram/server/internal/middleware"
	"github.com/speakeasy-api/gram/server/internal/mv"
	"github.com/speakeasy-api/gram/server/internal/o11y"
	"github.com/speakeasy-api/gram/server/internal/oops"
	orgrepo "github.com/speakeasy-api/gram/server/internal/organizations/repo"
	"github.com/speakeasy-api/gram/server/internal/orgencryption"
	"github.com/speakeasy-api/gram/server/internal/orggateway"
	"github.com/speakeasy-api/gram/server/internal/orghost"
	"github.com/speakeasy-api/gram/server/internal/plugins"
	"github.com/speakeasy-api/gram/server/internal/plugins/installmode"
	"github.com/speakeasy-api/gram/server/internal/plugins/marketplacetokens"
	"github.com/speakeasy-api/gram/server/internal/productfeatures"
	"github.com/speakeasy-api/gram/server/internal/ratelimit"
	"github.com/speakeasy-api/gram/server/internal/sessionhandoff"
	"github.com/speakeasy-api/gram/server/internal/telemetry"
	"github.com/speakeasy-api/gram/server/internal/urn"
	"github.com/speakeasy-api/gram/server/internal/userblock"
)

// ProductFeaturesClient is the slice of the product-features client the agent
// service needs; declared here (mirroring hooks.ProductFeaturesClient) so
// tests can stub feature state without a database round-trip.
type ProductFeaturesClient interface {
	IsFeatureEnabled(ctx context.Context, organizationID string, feature productfeatures.Feature) (bool, error)
}

type Service struct {
	aiCatalog *aivendors.Store

	tracer          trace.Tracer
	logger          *slog.Logger
	db              *pgxpool.Pool
	repo            *repo.Queries
	auth            *auth.Auth
	authz           *authz.Engine
	audit           *audit.Logger
	productFeatures ProductFeaturesClient
	serverURL       string
	orgHosts        *orghost.Resolver
	blobStore       assets.BlobStore
	telemetry       *telemetry.Logger
	growth          *growthsignals.Emitter
	// workloadTokens resolves where a workload obtains a session for each
	// polled MCP server. Nil leaves the token fields of every entry empty.
	workloadTokens WorkloadTokenTargets

	// deviceAgentTokens authenticates headless devices that present a
	// device-agent token instead of an agent API key. Nil refuses them.
	deviceAgentTokens *deviceagenttoken.Issuer

	// agentVersions records each polling agent's speakeasyd version for the
	// staff fleet view. Nil skips recording.
	agentVersions *deviceagentversions.Store

	// connectionStatuses reads members' MCP server sign-in state for
	// getMyConnections. Nil reports every server as unknown.
	connectionStatuses MemberConnectionStatuses

	// connectionsLimiter bounds getMyConnections reads per member. Nil leaves
	// it unlimited.
	connectionsLimiter *ratelimit.Limiter

	// accessRequests lists the organization's pending access requests for
	// listPendingAccessRequests. Nil answers it not found.
	accessRequests *access.Service

	// accessRequestsLimiter bounds listPendingAccessRequests per member. Nil
	// leaves it unlimited.
	accessRequestsLimiter *ratelimit.Limiter

	// claudePlugins renders getClaudeObservabilityPlugin's ZIP. Nil reports
	// the plugin as unavailable.
	claudePlugins ClaudeObservabilityPlugins

	// stateReportLimiter bounds reportState writes per device. Nil leaves it
	// unlimited.
	stateReportLimiter *ratelimit.Limiter
	// newStateReportLimiter bounds, per organization, the reports that add a
	// row. Nil leaves it unlimited.
	newStateReportLimiter *ratelimit.Limiter

	// crashReportLimiter bounds reportCrash batches per device. Nil leaves it
	// unlimited.
	crashReportLimiter *ratelimit.Limiter
	// crashReportCredentialLimiter bounds reportCrash batches per credential.
	// Nil leaves it unlimited.
	crashReportCredentialLimiter *ratelimit.Limiter

	// crashReports counts forwarded crash reports. Nil only logs them.
	crashReports metric.Int64Counter

	// features evaluates rollout flags. Nil leaves every flagged behavior off.
	features feature.Provider

	// marketplaceTokens opens each served project's marketplace token into
	// its install URL.
	marketplaceTokens *marketplacetokens.Tokens
}

// WorkloadTokenTargets resolves where a workload exchanges an identity
// assertion for a session that reaches the MCP server at a URL.
type WorkloadTokenTargets interface {
	WorkloadTokenTargetFor(ctx context.Context, mcpURL string) (mcp.WorkloadTokenTarget, bool, error)
}

var (
	_ gen.Service = (*Service)(nil)
	_ gen.Auther  = (*Service)(nil)
)

// NewService constructs the agent service.
func NewService(aiCatalog *aivendors.Store,
	logger *slog.Logger,
	tracerProvider trace.TracerProvider,
	db *pgxpool.Pool,
	sessions *sessions.Manager,
	authzEngine *authz.Engine,
	auditLogger *audit.Logger,
	productFeatures ProductFeaturesClient,
	serverURL string,
	orgHosts *orghost.Resolver,
	blobStore assets.BlobStore,
	telemetryLogger *telemetry.Logger,
	growthEmitter *growthsignals.Emitter,
	deviceAgentTokens *deviceagenttoken.Issuer,
	marketplaceTokens *marketplacetokens.Tokens,
) *Service {
	logger = logger.With(attr.SlogComponent("agent"))
	return &Service{
		aiCatalog:                    aiCatalog,
		tracer:                       tracerProvider.Tracer("github.com/speakeasy-api/gram/server/internal/agent"),
		logger:                       logger,
		db:                           db,
		repo:                         repo.New(db),
		auth:                         auth.New(logger, db, sessions, authzEngine),
		authz:                        authzEngine,
		audit:                        auditLogger,
		productFeatures:              productFeatures,
		serverURL:                    serverURL,
		orgHosts:                     orgHosts,
		blobStore:                    blobStore,
		telemetry:                    telemetryLogger,
		growth:                       growthEmitter,
		workloadTokens:               nil,
		deviceAgentTokens:            deviceAgentTokens,
		agentVersions:                nil,
		connectionStatuses:           nil,
		connectionsLimiter:           nil,
		accessRequests:               nil,
		accessRequestsLimiter:        nil,
		crashReportLimiter:           nil,
		crashReports:                 nil,
		crashReportCredentialLimiter: nil,
		claudePlugins:                nil,
		stateReportLimiter:           nil,
		newStateReportLimiter:        nil,
		marketplaceTokens:            marketplaceTokens,
		features:                     nil,
	}
}

// WithWorkloadTokenTargets sets the resolver that fills each polled MCP
// server's token endpoint.
func (s *Service) WithWorkloadTokenTargets(targets WorkloadTokenTargets) *Service {
	s.workloadTokens = targets
	return s
}

// WithFeatures sets the rollout flag provider.
func (s *Service) WithFeatures(features feature.Provider) *Service {
	s.features = features
	return s
}

func Attach(mux goahttp.Muxer, service *Service) {
	endpoints := gen.NewEndpoints(service)
	endpoints.Use(middleware.MapErrors())
	endpoints.Use(middleware.TraceMethods(service.tracer))
	server := srv.New(endpoints, mux, goahttp.RequestDecoder, goahttp.ResponseEncoder, nil, nil)
	// Only the agentPrincipalMethods accept device-agent tokens.
	server.GetPlugins = deviceagenttoken.BearerChallenge(server.GetPlugins)
	server.ReportCrash = deviceagenttoken.BearerChallenge(limitCrashReportBody(server.ReportCrash))
	server.ReportState = limitStateReportBody(server.ReportState)
	srv.Mount(mux, server)
	// Public capability-URL route for minted session handoffs (see
	// handoffs.go): unauthenticated by design, the token is the credential.
	o11y.AttachHandler(mux, http.MethodGet, sessionhandoff.PublicRoutePattern, oops.ErrHandle(service.logger, service.ServeSessionHandoff).ServeHTTP)
}

// agentPrincipalMethods are the only methods agent-principal keys and
// device-agent tokens may call: polling plugins, and reporting crashes, which
// on a server or CI box are our bugs as much as on a laptop.
var agentPrincipalMethods = []string{"getPlugins", "reportCrash"}

func (s *Service) APIKeyAuth(ctx context.Context, key string, schema *security.APIKeyScheme) (context.Context, error) {
	// A refused device-agent token is the better answer than a missing key
	// for a device that sent no key.
	if key == "" {
		if err := deviceagenttoken.AuthFailure(ctx); err != nil {
			return ctx, fmt.Errorf("device-agent token refused: %w", err)
		}
	}
	ctx, err := s.auth.Authorize(ctx, key, schema)
	if err != nil {
		return ctx, err
	}
	// Session routes for fleet admins run their own checks in the handler.
	if schema.Name != constants.KeySecurityScheme {
		return ctx, nil
	}

	// Agent-principal keys poll plugins and report crashes, nothing else.
	if mode, ok := contextvalues.APIKeyAuthorization(ctx); ok && mode == contextvalues.APIKeyAuthorizationModePrincipal {
		if method, _ := ctx.Value(goa.MethodKey).(string); !slices.Contains(agentPrincipalMethods, method) {
			return ctx, oops.C(oops.CodeForbidden)
		}
	}
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil {
		return ctx, oops.C(oops.CodeUnauthorized)
	}
	if err := s.authz.Require(ctx, authz.Org(authz.OrgIDFrom(authCtx.ActiveOrganizationID)).DeviceAgentSync()); err != nil {
		return ctx, fmt.Errorf("authorize device agent sync: %w", err)
	}
	return ctx, nil
}

// JWTAuth authenticates a headless device's device-agent token, admitting the
// workload through its agent's live policy; like an agent key it needs the
// device-sync grant. Without a token the context passes to the API key scheme.
func (s *Service) JWTAuth(ctx context.Context, token string, _ *security.JWTScheme) (context.Context, error) {
	if token == "" {
		return ctx, oops.C(oops.CodeUnauthorized)
	}
	if !deviceagenttoken.IsToken(token) {
		// A bearer is presented but is not a device-agent token.
		deviceagenttoken.MarkInvalidToken(ctx)
		return ctx, oops.C(oops.CodeUnauthorized)
	}
	if s.deviceAgentTokens == nil {
		refusal := oops.E(oops.CodeUnauthorized, nil, "this deployment does not accept device-agent tokens")
		return deviceagenttoken.WithAuthFailure(ctx, refusal), refusal
	}
	if method, _ := ctx.Value(goa.MethodKey).(string); !slices.Contains(agentPrincipalMethods, method) {
		return ctx, oops.C(oops.CodeForbidden)
	}

	admitted, _, err := s.deviceAgentTokens.Admit(ctx, token, s.authz)
	if err != nil {
		return deviceagenttoken.WithAuthFailure(ctx, err), err
	}
	authCtx, ok := contextvalues.GetAuthContext(admitted)
	if !ok || authCtx == nil {
		return ctx, oops.C(oops.CodeUnauthorized)
	}
	if err := s.authz.Require(admitted, authz.Org(authz.OrgIDFrom(authCtx.ActiveOrganizationID)).DeviceAgentSync()); err != nil {
		err = fmt.Errorf("authorize workload device sync: %w", err)
		return deviceagenttoken.WithAuthFailure(ctx, err), err
	}
	// The workload stays the actor; getPlugins reads the agent it acts for
	// through deviceagenttoken.EffectiveAgent.
	return admitted, nil
}

// GetPlugins returns every plugin assigned to the device user's resolved
// principal set within the caller's org, marketplace-first. From the polling
// user's email it resolves directory audiences, email → user_id, then RBAC
// role membership, to produce directory_group:<id>, directory_attribute:<...>,
// user:<id>, user:all, and role:<...> principals; the email principal and the
// org wildcard are always included so email- and everyone-scoped assignments
// still deliver.
//
// The polling identity is resolved by credential type (DNO-383), because who
// the key belongs to differs:
//   - Per-user key (`agent_user`): the key owner IS the enrolled developer
//     (minted by token-exchange or manual enrollment), so the polling identity
//     is the authenticated key owner (authCtx.Email) and the vouched email is
//     ignored. Delivery is bound to the authenticated principal.
//   - Org install key (`agent` scope): the key owner is whoever minted the org
//     token in the dashboard (an admin), NOT the developer. The polling identity
//     is the vouched email the MDM profile supplies in the Gram-User-Email
//     header — required here. This is the zero-touch MDM path where the
//     developer never signs in.
//
// SECURITY: a per-user `agent_user` key's polling identity is the authenticated
// key owner, so it cannot claim another member's user-/role-scoped plugins. An
// org `agent` install key still trusts the caller-supplied payload.Email (not
// bound to the authenticated principal): any holder of the shared org key can
// claim another member's email. That is the accepted shared-org-key limitation,
// and it closes for each device as it migrates to a per-user key.
func (s *Service) GetPlugins(ctx context.Context, payload *gen.GetPluginsPayload) (*gen.GetPluginsResult, error) {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil {
		return nil, oops.C(oops.CodeUnauthorized)
	}

	// An agent-principal key, or a workload acting for its assigned agent, polls
	// as that agent; the auth step already required the device-sync grant.
	if agent, ok := deviceagenttoken.EffectiveAgent(ctx); ok {
		s.recordAgentVersion(ctx, authCtx.ActiveOrganizationID, agentPrincipalMachine(payload, agent.String()))
		return s.getAgentPlugins(ctx, authCtx, agent)
	}

	// Resolve the polling identity by credential type. An org install key carries
	// the `agent` scope; a per-user key carries only `agent_user` (agent implies
	// agent_user, never the reverse — see auth.effectiveScopes), so the presence
	// of `agent` distinguishes them.
	// Org key: the owner is an admin, not the developer, so the MDM profile
	// vouches the email via the Gram-User-Email header, or the deprecated
	// `?email=` param on agents predating it.
	vouched := conv.PtrValOr(payload.Email, "")
	if vouched == "" {
		vouched = conv.PtrValOr(payload.LegacyEmail, "")
	}
	email, err := pollingEmail(authCtx, vouched)
	if err != nil {
		return nil, err
	}

	// Best-effort: record that this user's device agent polled, so the dashboard
	// can show who is actively running it. Never fail the sync if the write fails
	// (mirrors api_keys.last_accessed_at). The query's ON CONFLICT guard caps
	// writes to at most once per minute per (org, email).
	//
	// A non-laptop box records into device_agent_environment_syncs INSTEAD.
	// Keeping those rows out of device_agent_syncs is the point: coverage falls
	// back to matching an MDM device's assigned-user email against that table,
	// so a cloud session polling under a real person's address would otherwise
	// mark their laptop agent_active whether or not the laptop runs the agent.
	// Cloud environments enroll with one shared identity, so using a real
	// person's address is an easy accident, and a false coverage claim is worse
	// than an absent one because nothing prompts anyone to look.
	environment := deviceidentity.NormalizeEnvironment(payload.Environment)
	if environment != deviceidentity.EnvironmentEndpoint {
		if err := s.repo.UpsertDeviceAgentEnvironmentSync(ctx, repo.UpsertDeviceAgentEnvironmentSyncParams{
			OrganizationID: authCtx.ActiveOrganizationID,
			Email:          email,
			Environment:    environment,
			Hostname:       conv.PtrToPGTextTrimmed(payload.Hostname),
		}); err != nil {
			s.logger.WarnContext(ctx, "failed to record device agent environment sync",
				attr.SlogError(err),
				attr.SlogOrganizationID(authCtx.ActiveOrganizationID),
			)
		}
	} else if err := s.repo.UpsertDeviceAgentSync(ctx, repo.UpsertDeviceAgentSyncParams{
		OrganizationID: authCtx.ActiveOrganizationID,
		Email:          email,
	}); err != nil {
		s.logger.WarnContext(ctx, "failed to record device agent sync",
			attr.SlogError(err),
			attr.SlogOrganizationID(authCtx.ActiveOrganizationID),
		)
	}

	// Agents that can read their hardware serial additionally record a
	// per-device heartbeat, which is what lets coverage attest a specific
	// machine rather than its assigned user. Absent or blank means the agent
	// predates the capability, or runs on hardware with no readable serial
	// (white-box PCs report blank or a placeholder) — either way coverage
	// falls back to the per-user email match above, so this stays additive
	// and never gates the sync.
	// Normalized the way conv.NormalizeEmail normalizes the sibling path's
	// email: the dedup key and every reader compare LOWER(serial_number), so
	// storing the vendor's casing verbatim would leave the stored value and
	// its own key disagreeing.
	//
	// Endpoints only, for the same reason the sibling above splits: this table
	// backs DEVICE-level coverage, which matches an MDM device's serial. A
	// shared server or an ephemeral box that happens to report a serial is not
	// a managed endpoint, and letting its heartbeat land here would reopen the
	// hole the environment split closes — just through the serial match instead
	// of the email one. Those boxes are counted as environments; nothing about
	// them belongs in a per-device count.
	if serial := deviceidentity.NormalizeSerial(payload.SerialNumber); serial != "" && environment == deviceidentity.EnvironmentEndpoint {
		if err := s.repo.UpsertDeviceAgentDeviceSync(ctx, repo.UpsertDeviceAgentDeviceSyncParams{
			OrganizationID: authCtx.ActiveOrganizationID,
			SerialNumber:   serial,
			Email:          email,
			Hostname:       conv.PtrToPGTextTrimmed(payload.Hostname),
		}); err != nil {
			s.logger.WarnContext(ctx, "failed to record device agent device sync",
				attr.SlogError(err),
				attr.SlogOrganizationID(authCtx.ActiveOrganizationID),
			)
		}
	}

	s.recordAgentVersion(ctx, authCtx.ActiveOrganizationID, agentMachine(payload, email, environment))

	// Resolve the reported email through current organization membership before
	// adding user:<id>, user:all, or role principals. Agent keys can outlive their
	// owner's membership, so the authenticated user id is not trusted directly.
	principals, err := plugins.ResolveDeliveryPrincipals(ctx, s.db, authCtx.ActiveOrganizationID, email, "")
	if errors.Is(err, plugins.ErrDeliveryUserBlocked) {
		return nil, fmt.Errorf("plugin delivery: %w", userblock.RefusalForEmail(ctx, s.logger, "plugin_delivery", email))
	}
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "error resolving agent plugin delivery principals").LogError(ctx, s.logger)
	}

	result, _, err := s.pluginSetFor(ctx, authCtx, principals)
	if err != nil {
		return nil, err
	}
	if err := s.attachDeviceProfiles(ctx, authCtx, principals, result); err != nil {
		return nil, err
	}

	// Device attestation compares an agent's reported applied etag against
	// this one (device-agent ADR-0029). Best-effort and endpoints only, like
	// the heartbeat row it lands on.
	if environment == deviceidentity.EnvironmentEndpoint {
		if err := s.repo.RecordDeviceAgentServedEtag(ctx, repo.RecordDeviceAgentServedEtagParams{
			ServedEtag:     conv.ToPGText(result.Etag),
			OrganizationID: authCtx.ActiveOrganizationID,
			Email:          email,
		}); err != nil {
			s.logger.WarnContext(ctx, "failed to record device agent served etag",
				attr.SlogError(err),
				attr.SlogOrganizationID(authCtx.ActiveOrganizationID),
			)
		}
	}

	return result, nil
}

// pollingEmail resolves the enrolled user's email by credential type. An org
// install key carries the `agent` scope; a per-user key carries only
// `agent_user` (agent implies agent_user, never the reverse — see
// auth.effectiveScopes), so the presence of `agent` distinguishes them. The
// org key's owner is an admin, so the email it is vouched is required; a
// per-user key's owner is the enrolled user and any vouched email is ignored.
func pollingEmail(authCtx *contextvalues.AuthContext, vouched string) (string, error) {
	var email string
	if slices.Contains(authCtx.APIKeyScopes, auth.APIKeyScopeAgent.String()) {
		email = conv.NormalizeEmail(vouched)
		if email == "" {
			return "", oops.E(oops.CodeBadRequest, nil, "a vouched email is required when authenticating with an org-scoped agent install key; send it in the Gram-User-Email header")
		}
	} else if authCtx.Email != nil {
		email = conv.NormalizeEmail(*authCtx.Email)
	}
	if _, err := urn.ParsePrincipal(string(urn.PrincipalTypeEmail) + ":" + email); err != nil {
		return "", oops.E(oops.CodeBadRequest, err, "invalid email")
	}
	return email, nil
}

// getAgentPlugins resolves plugins for an agent-principal key: the agent, the
// roles it holds, and the org wildcard. There is no email to vouch for and no
// sync row to write; the key's last-use timestamp records the poll.
func (s *Service) getAgentPlugins(ctx context.Context, authCtx *contextvalues.AuthContext, actor urn.Principal) (*gen.GetPluginsResult, error) {
	agent, err := agents.ResolvePrincipal(ctx, s.db, authCtx.ActiveOrganizationID, actor)
	switch {
	case errors.Is(err, agents.ErrPrincipalInvalid), errors.Is(err, agents.ErrPrincipalNotFound):
		return nil, oops.C(oops.CodeUnauthorized)
	case err != nil:
		return nil, oops.E(oops.CodeUnexpected, err, "error resolving agent principal").LogError(ctx, s.logger)
	}

	canonical := urn.NewPrincipal(urn.PrincipalTypeAgent, agent.ID.String())
	rolePrincipals, err := accessrepo.New(s.db).ListAgentRolePrincipals(ctx, accessrepo.ListAgentRolePrincipalsParams{
		OrganizationID: authCtx.ActiveOrganizationID,
		AgentID:        agent.ID,
	})
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "error resolving agent roles").LogError(ctx, s.logger)
	}
	principals := append([]string{canonical.String(), urn.PrincipalWildcard}, rolePrincipals...)

	result, rows, err := s.pluginSetFor(ctx, authCtx, principals)
	if err != nil {
		return nil, err
	}
	servers, err := s.agentMCPServers(ctx, rows)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "error resolving agent MCP servers").LogError(ctx, s.logger)
	}
	mv.AttachAgentMCPServers(result, servers)
	mv.AttachAgentPrincipal(result, &gen.AgentPollingPrincipal{Urn: canonical.String(), DisplayName: agent.Name})
	return result, nil
}

// agentMCPServers lists the Speakeasy-hosted servers in the plugins delivered to
// an agent, once each. `available` plugins are skipped: nobody on an agent's
// machine can turn them on.
func (s *Service) agentMCPServers(ctx context.Context, rows []repo.GetAgentPluginSetRow) ([]*gen.AgentMCPServer, error) {
	var projectIDs []uuid.UUID
	pluginsByProject := make(map[uuid.UUID][]uuid.UUID)
	for _, row := range mv.DeliveredAgentPluginRows(rows) {
		if installmode.FromStored(row.PluginInstallMode) == installmode.Available {
			continue
		}
		if _, seen := pluginsByProject[row.ProjectID]; !seen {
			projectIDs = append(projectIDs, row.ProjectID)
		}
		pluginsByProject[row.ProjectID] = append(pluginsByProject[row.ProjectID], row.PluginID.UUID)
	}

	var candidates []plugins.DeviceMCPServer
	listedURLs := make(map[string]bool)
	for _, projectID := range projectIDs {
		projectServers, err := plugins.ListDeviceMCPServers(ctx, s.logger, s.db, s.serverURL, projectID, pluginsByProject[projectID])
		if err != nil {
			return nil, fmt.Errorf("list plugin MCP servers: %w", err)
		}
		for _, server := range projectServers {
			if !listedURLs[server.URL] {
				listedURLs[server.URL] = true
				candidates = append(candidates, server)
			}
		}
	}

	// The device keys ownership by name, so suffixes are assigned in name and
	// URL order: a server keeps its name however plugins and projects are
	// arranged, and only a new server sharing its name can renumber it.
	slices.SortFunc(candidates, func(a, b plugins.DeviceMCPServer) int {
		return cmp.Or(cmp.Compare(a.Name, b.Name), cmp.Compare(a.URL, b.URL))
	})
	// Every natural name is reserved up front, so a suffix never claims a name
	// another server already has on its own (`speakeasy-linear-2`).
	naturalNames := make(map[string]bool, len(candidates))
	for _, server := range candidates {
		naturalNames[server.Name] = true
	}
	servers := make([]*gen.AgentMCPServer, 0, len(candidates))
	takenNames := make(map[string]bool, len(candidates))
	for _, server := range candidates {
		name := server.Name
		for suffix := 2; takenNames[name]; suffix++ {
			candidate := fmt.Sprintf("%s-%d", server.Name, suffix)
			if !naturalNames[candidate] {
				name = candidate
			}
		}
		takenNames[name] = true
		entry := &gen.AgentMCPServer{Name: name, URL: server.URL, Tools: nil, TokenEndpoint: nil, Audience: nil, Resource: nil}
		if err := s.attachWorkloadTokenTarget(ctx, entry); err != nil {
			return nil, err
		}
		servers = append(servers, entry)
	}
	return servers, nil
}

// attachWorkloadTokenTarget fills the entry's token fields. Servers no workload
// grant reaches stay listed so the device can remove entries it wrote before.
func (s *Service) attachWorkloadTokenTarget(ctx context.Context, entry *gen.AgentMCPServer) error {
	if s.workloadTokens == nil {
		return nil
	}
	target, ok, err := s.workloadTokens.WorkloadTokenTargetFor(ctx, entry.URL)
	if err != nil {
		return fmt.Errorf("resolve workload token target: %w", err)
	}
	if !ok {
		s.logger.DebugContext(ctx, "plugin MCP server offers no workload grant; a workload cannot reach it headless",
			attr.SlogURL(entry.URL),
		)
		return nil
	}
	entry.TokenEndpoint = &target.TokenEndpoint
	entry.Audience = &target.Audience
	if target.Resource != "" {
		entry.Resource = &target.Resource
	}
	return nil
}

// pluginSetFor builds the poll response for an already-resolved principal set.
func (s *Service) pluginSetFor(ctx context.Context, authCtx *contextvalues.AuthContext, principals []string) (*gen.GetPluginsResult, []repo.GetAgentPluginSetRow, error) {
	var (
		rows                   []repo.GetAgentPluginSetRow
		configurationRow       repo.DeviceAgentConfiguration
		hasConfiguration       bool
		organizationGatewayURL *string
	)
	group, groupCtx := errgroup.WithContext(ctx)
	group.Go(func() error {
		var err error
		rows, err = s.repo.GetAgentPluginSet(groupCtx, repo.GetAgentPluginSetParams{
			OrganizationID: authCtx.ActiveOrganizationID,
			PrincipalUrns:  principals,
		})
		if err != nil {
			return fmt.Errorf("resolve plugin set: %w", err)
		}
		return nil
	})
	group.Go(func() error {
		var err error
		configurationRow, err = s.repo.GetDeviceAgentConfiguration(groupCtx, authCtx.ActiveOrganizationID)
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			return nil
		case err != nil:
			return fmt.Errorf("resolve remote configuration: %w", err)
		default:
			hasConfiguration = true
			return nil
		}
	})
	group.Go(func() error {
		organizationGatewayURL = optionalOrganizationGatewayURL(ctx, s.logger, func() (*string, error) {
			organization, err := orgrepo.New(s.db).GetOrganizationMetadata(groupCtx, authCtx.ActiveOrganizationID)
			if err != nil {
				return nil, fmt.Errorf("read organization for gateway: %w", err)
			}
			_, unavailable, err := orggateway.Availability(groupCtx, s.db, organization)
			if err != nil {
				return nil, fmt.Errorf("resolve organization gateway: %w", err)
			}
			if unavailable != orggateway.UnavailabilityNone {
				return nil, nil
			}
			return new(orggateway.URL(s.orgHosts.ServerURL(organization.DefaultHost), organization.Slug)), nil
		})
		return nil
	})
	if err := group.Wait(); err != nil {
		return nil, nil, oops.E(oops.CodeUnexpected, err, "error resolving agent policy").LogError(ctx, s.logger)
	}

	base := strings.TrimRight(s.serverURL, "/")
	marketplaceURL := func(token string) string {
		return base + marketplace.RoutePrefix + token + ".git"
	}

	// Server lists are display metadata: trouble reading them must not block
	// plugin delivery. A nil map leaves every plugin's list off, which the
	// agent renders as it did before plugins listed their servers.
	servers, err := s.pluginServers(ctx, authCtx.ActiveOrganizationID, principals, rows)
	if err != nil {
		s.logger.WarnContext(ctx, "plugin servers unavailable; plugin poll omits server lists", attr.SlogError(err))
		servers = nil
	}

	// A token that does not open fails the whole poll rather than leaving its
	// marketplace out: the device keeps its cached policy when a poll fails,
	// but removes a marketplace a successful poll omits.
	openToken := func(row repo.GetAgentPluginSetRow) (string, error) {
		return s.marketplaceTokens.Open(ctx, s.db, marketplacetokens.Stored{
			OrganizationID: row.ConnectionOrganizationID,
			Hash:           row.MarketplaceTokenHash,
			Copies:         orgencryption.Copies{Platform: row.MarketplaceTokenEncrypted, Org: row.MarketplaceTokenOrgEncrypted},
			Legacy:         row.MarketplaceToken,
		})
	}
	result, err := mv.BuildAgentPluginsView(rows, openToken, marketplaceURL, servers)
	if err != nil {
		return nil, nil, marketplacetokens.OpenError(ctx, s.logger, err, authCtx.ActiveOrganizationID)
	}
	configuration := defaultDeviceAgentConfigurationView()
	if hasConfiguration {
		built, err := buildDeviceAgentConfigurationView(configurationRow)
		if err != nil {
			return nil, nil, oops.E(oops.CodeUnexpected, err, "error decoding agent configuration").LogError(ctx, s.logger)
		}
		configuration = built
	}
	// Trouble reading the organization's scan targets must not break plugin
	// delivery: a poll without ai_scan leaves agents on their cached or
	// embedded list.
	if list, err := aitargets.LoadOrganizationList(ctx, s.repo, authCtx.ActiveOrganizationID, s.aiCatalog.SnapshotFor(ctx)); err != nil {
		s.logger.WarnContext(ctx, "ai scan targets unavailable; plugin poll omits ai_scan", attr.SlogError(err))
	} else {
		attachAIScanEnvelope(configuration, list.Snapshot)
	}
	attachDeviceAgentConfiguration(result, configuration)
	attachOrganizationGatewayURL(result, organizationGatewayURL)

	return result, rows, nil
}

// optionalOrganizationGatewayURL keeps this additive display metadata from
// becoming a dependency of the policy poll: lookup failures are observable but
// fail open, leaving older/cached agent behavior intact.
func optionalOrganizationGatewayURL(ctx context.Context, logger *slog.Logger, resolve func() (*string, error)) *string {
	url, err := resolve()
	if err != nil {
		logger.WarnContext(ctx, "organization gateway unavailable; plugin poll omits organization_gateway_url", attr.SlogError(err))
		return nil
	}
	return url
}

// ListSyncedUsers returns the emails seen polling agent.getPlugins for the
// caller's org, most recently active first, for the dashboard's device-agent
// users view. Org admins only; attribution is by the email the agent reports on
// each sync (the org-scoped API key is shared across the fleet).
func (s *Service) ListSyncedUsers(ctx context.Context, _ *gen.ListSyncedUsersPayload) (*gen.ListSyncedUsersResult, error) {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil {
		return nil, oops.C(oops.CodeUnauthorized)
	}
	if err := s.authz.Require(ctx, authz.Org(authz.OrgIDFrom(authCtx.ActiveOrganizationID)).Admin()); err != nil {
		return nil, err
	}

	trace.SpanFromContext(ctx).SetAttributes(
		attr.OrganizationID(authCtx.ActiveOrganizationID),
		attr.UserID(authCtx.UserID),
	)

	rows, err := s.repo.ListDeviceAgentSyncs(ctx, authCtx.ActiveOrganizationID)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "error listing device agent syncs").LogError(ctx, s.logger)
	}

	users := make([]*gen.SyncedAgentUser, 0, len(rows))
	for _, r := range rows {
		users = append(users, &gen.SyncedAgentUser{
			Email:       r.Email,
			FirstSeenAt: r.FirstSeenAt.Time.Format(time.RFC3339),
			LastSeenAt:  r.LastSeenAt.Time.Format(time.RFC3339),
		})
	}

	return &gen.ListSyncedUsersResult{Users: users}, nil
}

func (s *Service) GetConfiguration(ctx context.Context, _ *gen.GetConfigurationPayload) (*gen.DeviceAgentConfiguration, error) {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil {
		return nil, oops.C(oops.CodeUnauthorized)
	}
	if err := s.authz.Require(ctx, authz.Org(authz.OrgIDFrom(authCtx.ActiveOrganizationID)).Admin()); err != nil {
		return nil, err
	}

	row, err := s.repo.GetDeviceAgentConfiguration(ctx, authCtx.ActiveOrganizationID)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return defaultDeviceAgentConfigurationView(), nil
	case err != nil:
		return nil, oops.E(oops.CodeUnexpected, err, "get device agent configuration").LogError(ctx, s.logger)
	default:
		view, err := buildDeviceAgentConfigurationView(row)
		if err != nil {
			return nil, oops.E(oops.CodeUnexpected, err, "decode device agent configuration").LogError(ctx, s.logger)
		}
		return view, nil
	}
}

func (s *Service) UpdateConfiguration(ctx context.Context, payload *gen.UpdateConfigurationPayload) (*gen.DeviceAgentConfiguration, error) {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil {
		return nil, oops.C(oops.CodeUnauthorized)
	}
	if err := s.authz.Require(ctx, authz.Org(authz.OrgIDFrom(authCtx.ActiveOrganizationID)).Admin()); err != nil {
		return nil, err
	}

	config := normalizeDeviceAgentConfiguration(payload.Config)
	if !authCtx.IsAdmin {
		for _, key := range platformAdminOnlyDeviceAgentConfigurationKeys {
			if _, present := config[key]; present {
				return nil, oops.E(oops.CodeForbidden, nil, "%s can only be set by a platform administrator", key)
			}
		}
	}

	// Fail fast on malformed input before opening a transaction and taking the
	// org-wide update lock; the merged document is validated again below.
	if _, err := validateDeviceAgentConfiguration(config); err != nil {
		return nil, err
	}

	dbtx, err := s.db.Begin(ctx)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "begin device agent configuration update").LogError(ctx, s.logger)
	}
	defer o11y.NoLogDefer(func() error { return dbtx.Rollback(ctx) })

	queries := repo.New(dbtx)

	// Serialize concurrent updates: the advisory lock covers the absent-row
	// case, and FOR UPDATE covers existing rows, so the unknown-key merge and
	// audit before-snapshot cannot read a config replaced beneath them.
	if err := queries.AcquireDeviceAgentConfigurationLock(ctx, authCtx.ActiveOrganizationID); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "serialize device agent configuration update").LogError(ctx, s.logger)
	}

	var beforeSnapshot *audit.DeviceAgentConfigurationSnapshot
	before, err := queries.GetDeviceAgentConfigurationForUpdate(ctx, authCtx.ActiveOrganizationID)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
	case err != nil:
		return nil, oops.E(oops.CodeUnexpected, err, "get existing device agent configuration").LogError(ctx, s.logger)
	default:
		if before.SchemaVersion > deviceAgentConfigurationSchemaVersion {
			return nil, oops.E(
				oops.CodeConflict,
				nil,
				"stored device agent configuration uses schema version %d, which this server cannot edit",
				before.SchemaVersion,
			)
		}
		snapshot, err := buildDeviceAgentConfigurationSnapshot(before)
		if err != nil {
			return nil, oops.E(oops.CodeUnexpected, err, "decode existing device agent configuration").LogError(ctx, s.logger)
		}
		beforeSnapshot = &snapshot

		config, err = mergeStoredDeviceAgentConfiguration(config, before.Config, replaceableDeviceAgentConfigurationKeys(authCtx.IsAdmin))
		if err != nil {
			return nil, oops.E(oops.CodeUnexpected, err, "merge device agent configuration").LogError(ctx, s.logger)
		}
	}

	configJSON, err := validateDeviceAgentConfiguration(config)
	if err != nil {
		return nil, err
	}

	row, err := queries.UpsertDeviceAgentConfiguration(ctx, repo.UpsertDeviceAgentConfigurationParams{
		OrganizationID: authCtx.ActiveOrganizationID,
		SchemaVersion:  deviceAgentConfigurationSchemaVersion,
		Config:         configJSON,
	})
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "update device agent configuration").LogError(ctx, s.logger)
	}
	afterSnapshot, err := buildDeviceAgentConfigurationSnapshot(row)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "decode updated device agent configuration").LogError(ctx, s.logger)
	}

	if err := s.audit.LogOrganizationDeviceAgentConfigurationUpdated(
		ctx,
		dbtx,
		audit.LogOrganizationDeviceAgentConfigurationUpdatedEvent{
			OrganizationID:                         authCtx.ActiveOrganizationID,
			Actor:                                  urn.NewPrincipal(urn.PrincipalTypeUser, authCtx.UserID),
			ActorDisplayName:                       authCtx.Email,
			ActorSlug:                              nil,
			OrganizationSlug:                       authCtx.OrganizationSlug,
			DeviceAgentConfigurationSnapshotBefore: beforeSnapshot,
			DeviceAgentConfigurationSnapshotAfter:  &afterSnapshot,
		},
	); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "log device agent configuration update").LogError(ctx, s.logger)
	}

	if err := dbtx.Commit(ctx); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "commit device agent configuration update").LogError(ctx, s.logger)
	}

	view, err := buildDeviceAgentConfigurationView(row)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "decode device agent configuration response").LogError(ctx, s.logger)
	}
	return view, nil
}
