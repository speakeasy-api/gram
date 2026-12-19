//nolint:wrapcheck // Integration assertions intentionally return test setup errors directly.
package platformmcp

import (
	"context"
	"encoding/json"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/conv"
	platformrepo "github.com/speakeasy-api/gram/server/internal/platformmcp/repo"
	pluginsrepo "github.com/speakeasy-api/gram/server/internal/plugins/repo"
	"github.com/speakeasy-api/gram/server/internal/ratelimit"
	"github.com/speakeasy-api/gram/server/internal/shadowmcp/admission"
	"github.com/speakeasy-api/gram/server/internal/testenv/testrepo"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

func TestDistributionServiceAddsANamedMCPWithoutAReadyCheck(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	conn, err := platformMCPInfra.CloneTestDatabase(t, "platform_mcp_distribution")
	require.NoError(t, err)

	principal, project := seedRegistrationLifecycle(t, ctx, conn)
	store, err := NewRegistrationStore(conn)
	require.NoError(t, err)
	serverID := seedRegisteredMCP(t, ctx, conn, principal, project, "distribution-fixture")
	defaultPlugin, err := pluginsrepo.New(conn).CreateDefaultPlugin(ctx, pluginsrepo.CreateDefaultPluginParams{
		OrganizationID: principal.OrganizationID,
		ProjectID:      project.ID,
	})
	require.NoError(t, err)

	published := 0
	service := NewDistributionService(conn, nil, testExistingPluginAttacher(), func(_ context.Context, _ uuid.UUID, _ string, _ string) error {
		published++
		return nil
	}, testPluginTargets(conn)).WithDistributionAdmission(admission.NewGuard()).WithAdministratorAuthorization(testAuthzEngine(t, conn))
	input := DistributionInput{ProjectSlug: project.Slug, MCPServerID: serverID, Plugin: defaultPlugin.Slug}
	// There is no default plugin: an unnamed plugin is refused.
	_, err = service.Distribute(liveServerCallContext(ctx, principal), principal, DistributionInput{ProjectSlug: project.Slug, MCPServerID: serverID})
	require.ErrorIs(t, err, ErrPluginNotFound)

	attached, err := service.Distribute(liveServerCallContext(ctx, principal), principal, input)
	require.NoError(t, err)
	require.True(t, attached.AttachmentLive)
	require.Equal(t, publicationStateCurrent, attached.PublicationState)
	require.Equal(t, 1, published)

	live, err := pluginsrepo.New(conn).GetPluginServerByBackend(ctx, pluginsrepo.GetPluginServerByBackendParams{
		PluginID: defaultPlugin.ID, ProjectID: defaultPlugin.ProjectID, OrganizationID: defaultPlugin.OrganizationID,
		McpServerID: conv.ToNullUUID(serverID),
	})
	require.NoError(t, err)

	// Asking again is success and leaves the membership as it is.
	repeated, err := service.Distribute(liveServerCallContext(ctx, principal), principal, input)
	require.NoError(t, err)
	require.True(t, repeated.AttachmentLive)
	again, err := pluginsrepo.New(conn).GetPluginServerByBackend(ctx, pluginsrepo.GetPluginServerByBackendParams{
		PluginID: defaultPlugin.ID, ProjectID: defaultPlugin.ProjectID, OrganizationID: defaultPlugin.OrganizationID,
		McpServerID: conv.ToNullUUID(serverID),
	})
	require.NoError(t, err)
	require.Equal(t, live.ID, again.ID)

	// Readiness is bound to the connection generation: after reauthorization
	// the server must be checked again before it is shared.
	connectionID := connectionIDFromPrincipal(t, principal)
	newGeneration := uuid.New()
	_, err = platformrepo.New(conn).RotatePlatformMCPConnectionGeneration(ctx, platformrepo.RotatePlatformMCPConnectionGenerationParams{
		ActiveGeneration:       newGeneration,
		ReauthorizedAt:         timestamp(time.Now().UTC()),
		AuthorizationExpiresAt: timestamp(time.Now().UTC().Add(90 * 24 * time.Hour)),
		ConnectionID:           connectionID,
		OrganizationID:         principal.OrganizationID,
	})
	require.NoError(t, err)
	principal.Generation = newGeneration.String()
	_, err = store.RecordReadiness(ctx, principal, ReadinessBinding{
		ProjectID:                        project.ID,
		McpServerID:                      serverID,
		ProviderAuthorizationFingerprint: "fixture-readiness-reauthorized",
	}, ReadinessReady, "fixture", time.Now().UTC(), time.Now().UTC().Add(time.Hour))
	require.NoError(t, err)
	reauthorized, err := service.Distribute(liveServerCallContext(ctx, principal), principal, input)
	require.NoError(t, err)
	require.True(t, reauthorized.AttachmentLive)

	// Once disabled, the server would reach nobody, so even a retry for the
	// membership it keeps is refused rather than reported as delivered.
	require.NoError(t, testrepo.New(conn).SetMCPServerVisibilityFixture(ctx, testrepo.SetMCPServerVisibilityFixtureParams{Visibility: "disabled", ID: serverID, ProjectID: project.ID}))
	_, err = service.Distribute(liveServerCallContext(ctx, principal), principal, input)
	require.ErrorIs(t, err, ErrDistributionMCPDisabled)
}

func TestDistributionServiceTargetsTheNamedPluginAndRefusesAnUnmatchedOne(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	conn, err := platformMCPInfra.CloneTestDatabase(t, "platform_mcp_distribution_named_plugin")
	require.NoError(t, err)

	principal, project, mcpServerID := seedReadyDistributionTarget(t, ctx, conn)
	server := uuid.NullUUID{UUID: mcpServerID, Valid: true}

	defaultPlugin, err := pluginsrepo.New(conn).GetDefaultPlugin(ctx, pluginsrepo.GetDefaultPluginParams{OrganizationID: principal.OrganizationID, ProjectID: project.ID})
	require.NoError(t, err)
	marketing, err := pluginsrepo.New(conn).CreatePlugin(ctx, pluginsrepo.CreatePluginParams{
		OrganizationID: principal.OrganizationID,
		ProjectID:      project.ID,
		Name:           "Marketing Tools",
		Slug:           "marketing",
		Description:    pgtype.Text{},
	})
	require.NoError(t, err)

	service := NewDistributionService(conn, nil, testExistingPluginAttacher(), func(context.Context, uuid.UUID, string, string) error { return nil }, testPluginTargets(conn)).WithDistributionAdmission(admission.NewGuard()).WithAdministratorAuthorization(testAuthzEngine(t, conn))

	// A plugin nobody has is refused rather than redirected to the default,
	// which is the whole point of naming a target.
	_, err = service.Distribute(liveServerCallContext(ctx, principal), principal, DistributionInput{ProjectSlug: project.Slug, MCPServerID: mcpServerID, Plugin: "sales"})
	require.ErrorIs(t, err, ErrPluginNotFound)

	distributed, err := service.Distribute(liveServerCallContext(ctx, principal), principal, DistributionInput{ProjectSlug: project.Slug, MCPServerID: mcpServerID, Plugin: "marketing"})
	require.NoError(t, err)
	require.True(t, distributed.AttachmentLive)
	require.Equal(t, "Marketing Tools", distributed.Plugin)

	live, err := pluginsrepo.New(conn).GetPluginServerByBackend(ctx, pluginsrepo.GetPluginServerByBackendParams{
		PluginID: marketing.ID, ProjectID: marketing.ProjectID, OrganizationID: marketing.OrganizationID,
		McpServerID: server,
	})
	require.NoError(t, err)
	require.NotEqual(t, uuid.Nil, live.ID)

	// The default plugin is untouched: naming a plugin distributes there and
	// nowhere else.
	_, err = pluginsrepo.New(conn).GetPluginServerByBackend(ctx, pluginsrepo.GetPluginServerByBackendParams{
		PluginID: defaultPlugin.ID, ProjectID: defaultPlugin.ProjectID, OrganizationID: defaultPlugin.OrganizationID,
		McpServerID: server,
	})
	require.ErrorIs(t, err, pgx.ErrNoRows)
}

// The publish a distribution runs is an automatic one, which keeps a plugin
// whose auto sync is off as it was last published. Sharing a server into such
// a plugin reports that the change waits for a manual sync even though that
// publish succeeded.
func TestDistributionServiceReportsAPluginWhoseAutoSyncIsOff(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	conn, err := platformMCPInfra.CloneTestDatabase(t, "platform_mcp_distribution_paused_plugin")
	require.NoError(t, err)

	principal, project, mcpServerID := seedReadyDistributionTarget(t, ctx, conn)
	seedPluginWithAutoSync(t, ctx, conn, principal.OrganizationID, project.ID, "Held Tools", "held", pgtype.Bool{Bool: false, Valid: true})
	seedPluginWithAutoSync(t, ctx, conn, principal.OrganizationID, project.ID, "Live Tools", "live", pgtype.Bool{})
	inventory := testPluginTargets(conn).WithPublicationEvidence(slugPublicationEvidence{
		fresh: map[string]*bool{"held": new(false), "live": new(true)}, paused: map[string]bool{"held": true},
	})
	service := NewDistributionService(conn, nil, testExistingPluginAttacher(), func(context.Context, uuid.UUID, string, string) error { return nil }, inventory).WithDistributionAdmission(admission.NewGuard()).WithAdministratorAuthorization(testAuthzEngine(t, conn)).WithManualSyncEvidence(inventory)

	held, err := service.Distribute(liveServerCallContext(ctx, principal), principal, DistributionInput{ProjectSlug: project.Slug, MCPServerID: mcpServerID, Plugin: "held"})
	require.NoError(t, err)
	require.True(t, held.AttachmentLive)
	require.Equal(t, publicationStateCurrent, held.PublicationState, "the automatic publish itself succeeded")
	require.True(t, held.AwaitingManualSync)
	require.Contains(t, distributionOutcomeMessage(held), "get it only after its project is synced by hand")

	live, err := service.Distribute(liveServerCallContext(ctx, principal), principal, DistributionInput{ProjectSlug: project.Slug, MCPServerID: mcpServerID, Plugin: "live"})
	require.NoError(t, err)
	require.False(t, live.AwaitingManualSync)
	require.Contains(t, distributionOutcomeMessage(live), "the people it is shared with will get it")
}

// A membership an administrator made by hand is what was asked for, so
// distributing the same server reports success and leaves that row alone.
func TestDistributionServiceKeepsAnExistingMembership(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	conn, err := platformMCPInfra.CloneTestDatabase(t, "platform_mcp_distribution_preexisting_attachment")
	require.NoError(t, err)

	principal, project, mcpServerID := seedReadyDistributionTarget(t, ctx, conn)
	server := uuid.NullUUID{UUID: mcpServerID, Valid: true}
	plugin, err := pluginsrepo.New(conn).GetDefaultPlugin(ctx, pluginsrepo.GetDefaultPluginParams{OrganizationID: principal.OrganizationID, ProjectID: project.ID})
	require.NoError(t, err)
	preexisting, err := pluginsrepo.New(conn).AddPluginServer(ctx, pluginsrepo.AddPluginServerParams{
		PluginID:    plugin.ID,
		McpServerID: server,
		DisplayName: "Admin-managed MCP",
		Policy:      "required",
		SortOrder:   0,
	})
	require.NoError(t, err)

	service := NewDistributionService(conn, nil, testExistingPluginAttacher(), func(context.Context, uuid.UUID, string, string) error { return nil }, testPluginTargets(conn)).WithDistributionAdmission(admission.NewGuard()).WithAdministratorAuthorization(testAuthzEngine(t, conn))
	distributed, err := service.Distribute(liveServerCallContext(ctx, principal), principal, DistributionInput{ProjectSlug: project.Slug, MCPServerID: mcpServerID, Plugin: plugin.Slug})
	require.NoError(t, err)
	require.True(t, distributed.AttachmentLive)

	live, err := pluginsrepo.New(conn).GetPluginServerByBackend(ctx, pluginsrepo.GetPluginServerByBackendParams{PluginID: plugin.ID, ProjectID: plugin.ProjectID, OrganizationID: plugin.OrganizationID, McpServerID: server})
	require.NoError(t, err)
	require.Equal(t, preexisting.ID, live.ID)
	require.Equal(t, "Admin-managed MCP", live.DisplayName)
}

// A failed publish never rolls back the committed membership, and calling
// distribute again retries it.
func TestDistributionServiceRetriesAFailedPublication(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	conn, err := platformMCPInfra.CloneTestDatabase(t, "platform_mcp_distribution_publication_failure")
	require.NoError(t, err)

	principal, project, mcpServerID := seedReadyDistributionTarget(t, ctx, conn)
	plugin, err := pluginsrepo.New(conn).GetDefaultPlugin(ctx, pluginsrepo.GetDefaultPluginParams{OrganizationID: principal.OrganizationID, ProjectID: project.ID})
	require.NoError(t, err)
	publishErr := errors.New("local fixture publication failure")
	publish := func(context.Context, uuid.UUID, string, string) error { return publishErr }
	service := NewDistributionService(conn, nil, testExistingPluginAttacher(), publish, testPluginTargets(conn)).WithDistributionAdmission(admission.NewGuard()).WithAdministratorAuthorization(testAuthzEngine(t, conn))
	input := DistributionInput{ProjectSlug: project.Slug, MCPServerID: mcpServerID, Plugin: plugin.Slug}

	distributed, err := service.Distribute(liveServerCallContext(ctx, principal), principal, input)
	require.NoError(t, err)
	require.True(t, distributed.AttachmentLive)
	require.Equal(t, publicationStateRepairRequired, distributed.PublicationState)

	_, err = pluginsrepo.New(conn).GetPluginServerByBackend(ctx, pluginsrepo.GetPluginServerByBackendParams{PluginID: plugin.ID, ProjectID: plugin.ProjectID, OrganizationID: plugin.OrganizationID, McpServerID: uuid.NullUUID{UUID: mcpServerID, Valid: true}})
	require.NoError(t, err, "publication must never roll back a committed membership")

	// The retry the result advertises works after the ready check expired:
	// only adding a server needs a fresh check.
	publishErr = nil
	service.now = func() time.Time { return time.Now().UTC().Add(2 * time.Hour) }
	retried, err := service.Distribute(liveServerCallContext(ctx, principal), principal, input)
	require.NoError(t, err)
	require.True(t, retried.AttachmentLive)
	require.Equal(t, publicationStateCurrent, retried.PublicationState)
}

func seedReadyDistributionTarget(t *testing.T, ctx context.Context, conn *pgxpool.Pool) (Principal, ResolvedProject, uuid.UUID) {
	t.Helper()

	principal, project := seedRegistrationLifecycle(t, ctx, conn)
	store, err := NewRegistrationStore(conn)
	require.NoError(t, err)
	serverID := seedRegisteredMCP(t, ctx, conn, principal, project, "distribution-publisher-fixture")
	_, err = pluginsrepo.New(conn).CreateDefaultPlugin(ctx, pluginsrepo.CreateDefaultPluginParams{OrganizationID: principal.OrganizationID, ProjectID: project.ID})
	require.NoError(t, err)
	_, err = store.RecordReadiness(ctx, principal, ReadinessBinding{ProjectID: project.ID, McpServerID: serverID, ProviderAuthorizationFingerprint: "fixture-readiness"}, ReadinessReady, "fixture", time.Now().UTC(), time.Now().UTC().Add(time.Hour))
	require.NoError(t, err)
	return principal, project, serverID
}

func testExistingPluginAttacher() ExistingPluginAttacher {
	return func(ctx context.Context, tx pgx.Tx, _ *contextvalues.AuthContext, _ string, _, pluginID, mcpServerID uuid.UUID, displayName string) (uuid.UUID, bool, error) {
		server, err := pluginsrepo.New(tx).AddPluginServer(ctx, pluginsrepo.AddPluginServerParams{
			PluginID:    pluginID,
			McpServerID: uuid.NullUUID{UUID: mcpServerID, Valid: true},
			DisplayName: displayName,
			Policy:      "required",
			SortOrder:   0,
		})
		if err != nil {
			return uuid.Nil, false, err
		}
		return server.ID, true, nil
	}
}

// testPluginTargets resolves named plugin targets against the same inventory
// the plugin tools read.
func testPluginTargets(conn *pgxpool.Pool) *PluginsService {
	limiter := func() Limiter { return &recordingOperationLimiter{result: ratelimit.Result{Allowed: true}} }
	return NewPluginsService(conn, OperationBudget{Connection: limiter(), Organization: limiter()}, "test-cursor-key")
}

// A server added through the register_catalog_mcp handler, rather than the
// store, can be distributed by the MCP ID the handler returns.
func TestCatalogRegistrationToolMCPCanBeDistributed(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	conn, err := platformMCPInfra.CloneTestDatabase(t, "platform_mcp_catalog_registration_bind")
	require.NoError(t, err)

	principal, project := seedRegistrationLifecycle(t, ctx, conn)
	store, err := NewRegistrationStore(conn)
	require.NoError(t, err)
	registrations := newRegistrationService(testCatalog{details: CatalogDetails{
		CatalogCandidate: CatalogCandidate{Name: "Reviewed MCP", ProviderKey: "provider", CatalogRef: "reviewed/mcp", SetupIntent: "authorize"},
		Transport:        "streamable-http",
		remoteURL:        "https://reviewed.example.test/mcp",
	}}, &testRegistrationGate{enabled: true}, store)

	reg := newRegistrar(mcp.NewServer(&mcp.Implementation{Name: "platform-mcp-test"}, nil))
	registerCatalogRegistrationTool(reg, registrations)
	register := descriptorByName(t, reg, "register_catalog_mcp")

	output, err := register.Invoke(ContextWithPrincipal(ctx, principal), json.RawMessage(`{"project_slug":"`+project.Slug+`","provider_key":"provider","catalog_ref":"reviewed/mcp","idempotency_key":"catalog-bind-key"}`))
	require.NoError(t, err)
	registered, ok := output.(RegisterCatalogMCPToolOutput)
	require.True(t, ok)
	serverID := uuid.MustParse(registered.MCPID)

	defaultPlugin, err := pluginsrepo.New(conn).CreateDefaultPlugin(ctx, pluginsrepo.CreateDefaultPluginParams{
		OrganizationID: principal.OrganizationID,
		ProjectID:      project.ID,
	})
	require.NoError(t, err)
	_, err = store.RecordReadiness(ctx, principal, ReadinessBinding{
		ProjectID:                        project.ID,
		McpServerID:                      serverID,
		ProviderAuthorizationFingerprint: "fixture-readiness",
	}, ReadinessReady, "fixture", time.Now().UTC(), time.Now().UTC().Add(time.Hour))
	require.NoError(t, err)

	service := NewDistributionService(conn, nil, testExistingPluginAttacher(), func(_ context.Context, _ uuid.UUID, _ string, _ string) error {
		return nil
	}, testPluginTargets(conn)).WithDistributionAdmission(admission.NewGuard()).WithAdministratorAuthorization(testAuthzEngine(t, conn))
	mcpServerID, err := uuid.Parse(registered.MCPID)
	require.NoError(t, err)
	attached, err := service.Distribute(liveServerCallContext(ctx, principal), principal, DistributionInput{ProjectSlug: project.Slug, MCPServerID: mcpServerID, Plugin: defaultPlugin.Slug})
	require.NoError(t, err, "a registration made through the catalog tool must be distributable")
	require.True(t, attached.AttachmentLive)
}

func descriptorByName(t *testing.T, reg *Registrar, name string) Descriptor {
	t.Helper()

	for _, descriptor := range reg.Descriptors() {
		if descriptor.Name == name {
			return descriptor
		}
	}
	t.Fatalf("tool %q was not registered", name)
	return Descriptor{}
}

func TestDistributionToolErrorClassifiesAnInvalidTarget(t *testing.T) {
	t.Parallel()

	result, ok := distributionToolError(ErrDistributionInvalid, "")
	require.True(t, ok, "an invalid distribution target must not escape as a bare error string")
	require.NotNil(t, result)
	require.True(t, result.IsError)
	text, isText := result.Content[0].(*mcp.TextContent)
	require.True(t, isText)

	var decoded distributionErrorResult
	require.NoError(t, json.Unmarshal([]byte(text.Text), &decoded))
	require.Equal(t, "no_distribution_target", decoded.Code)
	require.NotEmpty(t, decoded.Message)
}

// seedRegisteredMCP adds one MCP server to the project through setup and
// returns its ID.
func seedRegisteredMCP(t *testing.T, ctx context.Context, conn *pgxpool.Pool, principal Principal, project ResolvedProject, reference string) uuid.UUID {
	t.Helper()

	store, err := NewRegistrationStore(conn)
	require.NoError(t, err)
	request := registrationRequest(project, reference, reference+"-key")
	receipt, err := store.BeginReceipt(ctx, principal, project, request, time.Now().UTC())
	require.NoError(t, err)
	receipt, err = store.CompleteRegistrationWithRemoteURL(ctx, principal, project, request, receipt, "https://"+reference+".invalid/mcp")
	require.NoError(t, err)
	require.True(t, receipt.McpServerID.Valid)
	return receipt.McpServerID.UUID
}

// A chat that adds two servers shares exactly the one it names, and a refusal
// says which server it is about.
func TestDistributeToolSharesTheNamedServer(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	conn, err := platformMCPInfra.CloneTestDatabase(t, "platform_mcp_distribution_named_server")
	require.NoError(t, err)

	principal, project := seedRegistrationLifecycle(t, ctx, conn)
	store, err := NewRegistrationStore(conn)
	require.NoError(t, err)
	readyServerID := seedRegisteredMCP(t, ctx, conn, principal, project, "ready-fixture")
	uncheckedServerID := seedRegisteredMCP(t, ctx, conn, principal, project, "unchecked-fixture")

	defaultPlugin, err := pluginsrepo.New(conn).CreateDefaultPlugin(ctx, pluginsrepo.CreateDefaultPluginParams{OrganizationID: principal.OrganizationID, ProjectID: project.ID})
	require.NoError(t, err)
	_, err = store.RecordReadiness(ctx, principal, ReadinessBinding{ProjectID: project.ID, McpServerID: readyServerID, ProviderAuthorizationFingerprint: "fixture-readiness"}, ReadinessReady, "fixture", time.Now().UTC(), time.Now().UTC().Add(time.Hour))
	require.NoError(t, err)

	service := NewDistributionService(conn, nil, testExistingPluginAttacher(), func(context.Context, uuid.UUID, string, string) error { return nil }, testPluginTargets(conn)).WithDistributionAdmission(admission.NewGuard()).WithAdministratorAuthorization(testAuthzEngine(t, conn))
	reg := newRegistrar(mcp.NewServer(&mcp.Implementation{Name: "platform-mcp-test"}, nil))
	registerDistributionTools(reg, service)
	distribute := descriptorByName(t, reg, "distribute_mcp_to_plugin")
	callCtx := liveServerCallContext(ctx, principal)
	call := func(mcpID string) json.RawMessage {
		return json.RawMessage(`{"project_slug":"` + project.Slug + `","mcp_id":"` + mcpID + `","plugin":"` + defaultPlugin.ID.String() + `"}`)
	}

	output, err := distribute.Invoke(callCtx, call(readyServerID.String()))
	require.NoError(t, err)
	shared, ok := output.(DistributeMCPToolOutput)
	require.True(t, ok, "expected a distribution, got %T", output)
	require.True(t, shared.Attached)
	require.Equal(t, readyServerID.String(), shared.MCPID)
	require.NotEmpty(t, shared.MCPServer)
	require.Contains(t, shared.Message, shared.MCPServer)

	_, err = pluginsrepo.New(conn).GetPluginServerByBackend(ctx, pluginsrepo.GetPluginServerByBackendParams{
		PluginID: defaultPlugin.ID, ProjectID: project.ID, OrganizationID: principal.OrganizationID, McpServerID: conv.ToNullUUID(readyServerID),
	})
	require.NoError(t, err, "the named server must be the one shared")
	_, err = pluginsrepo.New(conn).GetPluginServerByBackend(ctx, pluginsrepo.GetPluginServerByBackendParams{
		PluginID: defaultPlugin.ID, ProjectID: project.ID, OrganizationID: principal.OrganizationID, McpServerID: conv.ToNullUUID(uncheckedServerID),
	})
	require.ErrorIs(t, err, pgx.ErrNoRows, "a server that was not named must not be shared")

	require.NoError(t, testrepo.New(conn).SetMCPServerVisibilityFixture(ctx, testrepo.SetMCPServerVisibilityFixtureParams{Visibility: "disabled", ID: uncheckedServerID, ProjectID: project.ID}))
	_, err = distribute.Invoke(callCtx, call(uncheckedServerID.String()))
	disabled := decodeDistributionRefusal(t, err)
	require.Equal(t, "mcp_disabled", disabled.Code)
	require.NotEmpty(t, disabled.MCPServer)
	require.Contains(t, disabled.Message, disabled.MCPServer)

	for _, mcpID := range []string{uuid.NewString(), "", "not-a-uuid"} {
		_, err = distribute.Invoke(callCtx, call(mcpID))
		require.Equal(t, "mcp_not_found", decodeDistributionRefusal(t, err).Code, "mcp_id %q", mcpID)
	}

	// An organization administrator whose grants do not cover the server
	// cannot share it or learn that it exists.
	hiddenCtx := platformMemberContext(ctx, principal, authz.NewGrant(authz.ScopeOrgAdmin, principal.OrganizationID))
	_, err = distribute.Invoke(hiddenCtx, call(readyServerID.String()))
	require.Equal(t, "mcp_not_found", decodeDistributionRefusal(t, err).Code)
}

// Servers shared from one project into one plugin each keep their own name.
func TestDistributionServiceNamesMembershipsAfterTheirServers(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	conn, err := platformMCPInfra.CloneTestDatabase(t, "platform_mcp_distribution_names")
	require.NoError(t, err)

	principal, project := seedRegistrationLifecycle(t, ctx, conn)
	store, err := NewRegistrationStore(conn)
	require.NoError(t, err)
	plugin, err := pluginsrepo.New(conn).CreateDefaultPlugin(ctx, pluginsrepo.CreateDefaultPluginParams{OrganizationID: principal.OrganizationID, ProjectID: project.ID})
	require.NoError(t, err)
	service := NewDistributionService(conn, nil, testExistingPluginAttacher(), func(context.Context, uuid.UUID, string, string) error { return nil }, testPluginTargets(conn)).WithDistributionAdmission(admission.NewGuard()).WithAdministratorAuthorization(testAuthzEngine(t, conn))

	for reference, name := range map[string]string{"issues-fixture": "Issue Tracker", "wiki-fixture": "Team Wiki"} {
		request := registrationRequest(project, reference, reference+"-key")
		receipt, err := store.BeginReceipt(ctx, principal, project, request, time.Now().UTC())
		require.NoError(t, err)
		receipt, err = store.CompleteRegistration(ctx, principal, project, request, receipt, resolvedCatalogConfiguration{remoteURL: "https://" + reference + ".invalid/mcp", displayName: name})
		require.NoError(t, err)

		_, err = service.Distribute(liveServerCallContext(ctx, principal), principal, DistributionInput{ProjectSlug: project.Slug, MCPServerID: receipt.McpServerID.UUID, Plugin: plugin.Slug})
		require.NoError(t, err)
		live, err := pluginsrepo.New(conn).GetPluginServerByBackend(ctx, pluginsrepo.GetPluginServerByBackendParams{
			PluginID: plugin.ID, ProjectID: project.ID, OrganizationID: principal.OrganizationID, McpServerID: receipt.McpServerID,
		})
		require.NoError(t, err)
		require.Equal(t, name, live.DisplayName)
	}
}

// A server with neither a name nor a slug is refused, not given a made-up name.
func TestDistributeToolRefusesAnUnnamedServer(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	conn, err := platformMCPInfra.CloneTestDatabase(t, "platform_mcp_distribution_unnamed")
	require.NoError(t, err)

	principal, project := seedRegistrationLifecycle(t, ctx, conn)
	plugin, err := pluginsrepo.New(conn).CreateDefaultPlugin(ctx, pluginsrepo.CreateDefaultPluginParams{OrganizationID: principal.OrganizationID, ProjectID: project.ID})
	require.NoError(t, err)
	fixtures := testrepo.New(conn)
	toolsetID, err := fixtures.CreateToolsetFixture(ctx, testrepo.CreateToolsetFixtureParams{ID: uuid.New(), OrganizationID: principal.OrganizationID, ProjectID: project.ID, Name: "Backing toolset", Slug: "backing-toolset"})
	require.NoError(t, err)
	serverID, err := fixtures.CreateRemoteMCPServerFixture(ctx, testrepo.CreateRemoteMCPServerFixtureParams{ID: uuid.New(), ProjectID: project.ID, ToolsetID: conv.ToNullUUID(toolsetID), Visibility: "private"})
	require.NoError(t, err)

	service := NewDistributionService(conn, nil, testExistingPluginAttacher(), func(context.Context, uuid.UUID, string, string) error { return nil }, testPluginTargets(conn)).WithDistributionAdmission(admission.NewGuard()).WithAdministratorAuthorization(testAuthzEngine(t, conn))
	reg := newRegistrar(mcp.NewServer(&mcp.Implementation{Name: "platform-mcp-test"}, nil))
	registerDistributionTools(reg, service)

	_, err = descriptorByName(t, reg, "distribute_mcp_to_plugin").Invoke(liveServerCallContext(ctx, principal), json.RawMessage(`{"project_slug":"`+project.Slug+`","mcp_id":"`+serverID.String()+`","plugin":"`+plugin.ID.String()+`"}`))
	require.Equal(t, "mcp_unnamed", decodeDistributionRefusal(t, err).Code)

	_, err = pluginsrepo.New(conn).GetPluginServerByBackend(ctx, pluginsrepo.GetPluginServerByBackendParams{
		PluginID: plugin.ID, ProjectID: project.ID, OrganizationID: principal.OrganizationID, McpServerID: conv.ToNullUUID(serverID),
	})
	require.ErrorIs(t, err, pgx.ErrNoRows)
}

// decodeDistributionRefusal reads the refusal JSON that Invoke surfaces as the
// error of a refused tool call.
func decodeDistributionRefusal(t *testing.T, err error) distributionErrorResult {
	t.Helper()
	require.Error(t, err)
	var decoded distributionErrorResult
	require.NoError(t, json.Unmarshal([]byte(err.Error()), &decoded))
	return decoded
}

// readinessByServerProber reports every MCP server ready except
// notReady, which it reports as needing configuration, and counts every probe.
type readinessByServerProber struct {
	notReady uuid.UUID
	probes   *atomic.Int32
}

func (p readinessByServerProber) ProbeCatalogReadiness(_ context.Context, principal Principal, _, mcpServerID, _, _, _, _ uuid.UUID) (ProviderReadinessProbeResult, error) {
	p.probes.Add(1)
	now := time.Now().UTC()
	result := ProviderReadinessProbeResult{
		AuthorizationIdentity: ProviderAuthorizationIdentity{
			OrganizationID: principal.OrganizationID,
			Subject:        urn.NewUserSubject(principal.UserID),
			McpServerID:    mcpServerID,
			Absence:        "no_client",
		},
		State:        ReadinessReady,
		EvidenceCode: "fixture_ready",
		CheckedAt:    now,
		ExpiresAt:    now.Add(time.Hour),
	}
	if mcpServerID == p.notReady {
		result.State = ReadinessNeedsConfiguration
		result.EvidenceCode = "upstream_identity_provider_not_configured"
	}
	return result, nil
}

func TestDistributionServiceClearsManualSyncWaitWhenPausedPluginIsCurrent(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	conn, err := platformMCPInfra.CloneTestDatabase(t, "platform_mcp_distribution_current_paused_plugin")
	require.NoError(t, err)
	principal, project, mcpServerID := seedReadyDistributionTarget(t, ctx, conn)
	seedPausedPlugin(t, ctx, conn, principal.OrganizationID, project.ID, "Held Tools", "held")
	fresh := new(false)
	inventory := testPluginTargets(conn).WithPublicationEvidence(slugPublicationEvidence{
		fresh: map[string]*bool{"held": fresh}, paused: map[string]bool{"held": true},
	})
	service := NewDistributionService(conn, nil, testExistingPluginAttacher(), func(context.Context, uuid.UUID, string, string) error { return nil }, inventory).WithDistributionAdmission(admission.NewGuard()).WithAdministratorAuthorization(testAuthzEngine(t, conn)).WithManualSyncEvidence(inventory)
	input := DistributionInput{ProjectSlug: project.Slug, MCPServerID: mcpServerID, Plugin: "held"}
	distributed, err := service.Distribute(liveServerCallContext(ctx, principal), principal, input)
	require.NoError(t, err)
	require.True(t, distributed.AwaitingManualSync)
	*fresh = true // A completed manual sync makes the held package current.
	idempotent, err := service.Distribute(liveServerCallContext(ctx, principal), principal, input)
	require.NoError(t, err)
	require.False(t, idempotent.AwaitingManualSync)

	inventory.WithPublicationEvidence(stubPluginPublicationEvidence{err: errors.New("evidence unavailable")})
	ctx = withOrganizationGrant(ctx, authz.ScopeOrgAdmin, principal.OrganizationID)
	plugin, err := inventory.GetPlugin(ctx, principal, GetPluginInput{ProjectID: project.ID.String(), Plugin: "held"})
	require.NoError(t, err)
	require.NotNil(t, plugin.PublicationEvidence)
	require.True(t, plugin.PublicationEvidence.Unavailable)

	idempotent, err = service.Distribute(liveServerCallContext(ctx, principal), principal, input)
	require.NoError(t, err)
	require.False(t, idempotent.AwaitingManualSync, "unavailable evidence cannot establish that a manual sync is required")
	require.Equal(t, publicationStatePending, idempotent.PublicationState)
	require.Contains(t, distributionOutcomeMessage(idempotent), "has not finished updating yet")

	failed := NewDistributionService(conn, nil, testExistingPluginAttacher(), func(context.Context, uuid.UUID, string, string) error { return errors.New("publication failed") }, inventory).WithDistributionAdmission(admission.NewGuard()).WithAdministratorAuthorization(testAuthzEngine(t, conn)).WithManualSyncEvidence(inventory)
	retry, err := failed.Distribute(liveServerCallContext(ctx, principal), principal, input)
	require.NoError(t, err)
	require.False(t, retry.AwaitingManualSync)
	require.Equal(t, publicationStateRepairRequired, retry.PublicationState, "unknown evidence must preserve a known publication failure")
}
