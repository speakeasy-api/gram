package platformmcp

import (
	"context"
	"encoding/json"
	"reflect"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/audit/audittest"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/conv"
	mcpserversrepo "github.com/speakeasy-api/gram/server/internal/mcpservers/repo"
	organizationsrepo "github.com/speakeasy-api/gram/server/internal/organizations/repo"
	platformrepo "github.com/speakeasy-api/gram/server/internal/platformmcp/repo"
	"github.com/speakeasy-api/gram/server/internal/productfeatures"
	featuresrepo "github.com/speakeasy-api/gram/server/internal/productfeatures/repo"
	projectsrepo "github.com/speakeasy-api/gram/server/internal/projects/repo"
	remoterepo "github.com/speakeasy-api/gram/server/internal/remotesessions/repo"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/testenv/testrepo"
	usersessionsrepo "github.com/speakeasy-api/gram/server/internal/usersessions/repo"
)

// The CIMD admission mode of a registered MCP is reachable and writable by the
// managed project assistant, which holds no OAuth connection: the whole point
// of putting the last setup step on a tool surface is that the assistant can
// finish it.
func TestClientAdmissionRoundTripsWithoutAConnection(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	conn, err := platformMCPInfra.CloneTestDatabase(t, "platform_mcp_client_admission")
	require.NoError(t, err)

	connected, project := seedRegistrationLifecycle(t, ctx, conn)
	assistant := Principal{
		UserID:         connected.UserID,
		OrganizationID: connected.OrganizationID,
		ClientID:       AssistantClientID,
		Surface:        SurfaceProjectAssistant,
	}
	store, err := NewRegistrationStore(conn)
	require.NoError(t, err)

	request := registrationRequest(project, "client-admission", "client-admission-key")
	receipt, err := store.BeginReceipt(ctx, assistant, project, request, time.Now().UTC())
	require.NoError(t, err)
	receipt, err = store.ConvergeRegistration(ctx, assistant, project, request, receipt)
	require.NoError(t, err)
	receipt, err = store.CompleteRegistrationWithRemoteURL(ctx, assistant, project, request, receipt, "https://reviewed.example.test/client-admission")
	require.NoError(t, err)
	require.True(t, receipt.RegistrationID.Valid)
	registrationID := receipt.RegistrationID.UUID
	moveRegistrationToOwnedIssuer(t, ctx, conn, connected.OrganizationID, project, registrationID)

	service := NewClientAdmissionService(conn, audit.NewLogger())

	current, err := service.Get(ctx, assistant, project, registrationID, nil, allowIssuer)
	require.NoError(t, err)
	require.Equal(t, "open", current.Mode, "a freshly registered MCP reports the default written at create")
	require.Equal(t, []string{"disabled", "presets", "open"}, current.AllowedModes)
	require.Empty(t, current.CustomClientURLs)
	require.Equal(t, &[]string{}, current.AllowedRedirectHosts)
	require.Equal(t, "enabled", current.DynamicClientRegistrationMode, "an issuer created without a DCR mode reports the resolved default")
	require.Equal(t, []string{"enabled", "disabled"}, current.DynamicClientRegistrationAllowedModes)
	require.False(t, current.LocksOutNewClients())

	updated, err := service.Set(ctx, assistant, project, registrationID, ClientAdmissionChange{Mode: "presets"}, allowIssuer)
	require.NoError(t, err)
	require.Equal(t, "presets", updated.Mode)

	stored, err := service.Get(ctx, assistant, project, registrationID, nil, allowIssuer)
	require.NoError(t, err)
	require.Equal(t, "presets", stored.Mode)

	auditRecord, err := audittest.LatestAuditLogByAction(ctx, conn, audit.ActionUserSessionIssuerUpdate)
	require.NoError(t, err)
	require.Equal(t, connected.OrganizationID, auditRecord.OrganizationID)

	// The connected external caller reads the same issuer state the assistant
	// wrote: admission is a property of the MCP, not of who configured it.
	external, err := service.Get(ctx, connected, project, registrationID, nil, allowIssuer)
	require.NoError(t, err)
	require.Equal(t, "presets", external.Mode)

	_, err = service.Set(ctx, assistant, project, registrationID, ClientAdmissionChange{Mode: "reporting"}, allowIssuer)
	require.ErrorIs(t, err, ErrClientAdmissionInvalid, "reporting is a deployment default, never a caller-selectable mode")

	_, err = service.Get(ctx, assistant, project, uuid.New(), nil, allowIssuer)
	require.ErrorIs(t, err, ErrRegistrationInvalid, "an unknown registration is not a readable target")

	// Who added the server does not matter: RBAC admits the caller upstream.
	otherMember := assistant
	otherMember.UserID = "user_" + uuid.NewString()
	_, err = service.Get(ctx, otherMember, project, registrationID, nil, allowIssuer)
	require.NoError(t, err, "another member reads the admission of a server they did not add")

	registration, err := admissionTestRegistration(ctx, conn, assistant, project, registrationID)
	require.NoError(t, err)
	issuerID := registration.UserSessionIssuerID.UUID

	_, err = service.Set(ctx, assistant, project, registrationID, ClientAdmissionChange{AllowedRedirectHosts: []string{"https://invalid.example.test"}}, allowIssuer)
	require.ErrorIs(t, err, ErrClientAdmissionInvalid)

	otherProject, err := projectsrepo.New(conn).CreateProject(ctx, projectsrepo.CreateProjectParams{
		OrganizationID: assistant.OrganizationID, Name: "Unrelated project", Slug: "unrelated",
	})
	require.NoError(t, err)
	issuerQueries := usersessionsrepo.New(conn)
	createClient := func(id, name string, redirects []string) usersessionsrepo.UserSessionClient {
		t.Helper()
		client, err := issuerQueries.CreateUserSessionClient(ctx, usersessionsrepo.CreateUserSessionClientParams{
			UserSessionIssuerID: issuerID, ClientID: id, ClientName: name,
			RedirectUris: redirects, TokenEndpointAuthMethod: "none",
		})
		require.NoError(t, err)
		return client
	}
	clientID := createClient("in-project", "Current app", []string{
		"HTTPS://CALLBACKS.EXAMPLE.TEST:9000/private", "https://blocked.example.test/path", "native://oauth/callback",
	}).ID
	otherClient := createClient("other-project", "Other project app", []string{"https://unrelated.example.test/callback"})
	require.NoError(t, testrepo.New(conn).SetUserSessionClientProjectFixture(ctx, testrepo.SetUserSessionClientProjectFixtureParams{
		ID: otherClient.ID, ProjectID: otherProject.ID,
	}))

	proposed := []string{"Callbacks.Example.Test.", "callbacks.example.test"}
	registrations := NewRegistrationService(nil, &testRegistrationGate{enabled: true}, store).WithClientAdmission(service)
	registrations.budgets.LifecycleMetadata = allowBudget()
	projectRef := authz.Project(authz.ProjectIDOf(project.ID))
	denyRead := func(_ context.Context, checks ...authz.Check) error {
		require.Equal(t, []authz.Check{projectRef.Read()}, checks)
		return ErrForbidden
	}
	noInventory, err := registrations.GetClientAdmission(ctx, assistant, project.Slug, registrationID.String(), nil, denyRead)
	require.NoError(t, err, "missing project read does not break a mode-only read")
	require.Equal(t, "presets", noInventory.Mode)
	require.Nil(t, noInventory.RegisteredRedirectClients)
	require.Nil(t, noInventory.AllowedRedirectHosts, "the redirect policy needs project read")
	denyAll := func(context.Context, ...authz.Check) error { return ErrForbidden }
	_, err = registrations.SetClientAdmission(ctx, assistant, project.Slug, registrationID.String(), ClientAdmissionChange{Mode: "presets"}, denyAll)
	require.ErrorIs(t, err, ErrForbidden, "changing any setting of a project issuer needs project write")
	_, err = registrations.GetClientAdmission(ctx, assistant, project.Slug, registrationID.String(), proposed, denyRead)
	require.ErrorIs(t, err, ErrForbidden)
	allowRead := func(_ context.Context, checks ...authz.Check) error {
		require.Equal(t, []authz.Check{projectRef.Read()}, checks)
		return nil
	}
	// Sign-in serves the sibling project's registration at this issuer too, but
	// the inventory cannot show it, so neither a preview nor a write proceeds.
	refused, err := registrations.GetClientAdmission(ctx, assistant, project.Slug, registrationID.String(), proposed, allowRead)
	require.ErrorIs(t, err, ErrClientAdmissionInventoryIncomplete)
	require.Nil(t, refused.RegisteredRedirectClients)
	unscoped, err := service.Get(ctx, assistant, project, registrationID, nil, allowIssuer)
	require.NoError(t, err)
	require.Nil(t, unscoped.RegisteredRedirectClients, "never return a partial inventory")
	require.Equal(t, redirectInventoryOmittedIncomplete, unscoped.RegisteredRedirectClientsOmitted)
	_, err = issuerQueries.RevokeUserSessionClient(ctx, usersessionsrepo.RevokeUserSessionClientParams{
		ID: otherClient.ID, ProjectID: project.ID, OrganizationID: assistant.OrganizationID,
	})
	require.NoError(t, err)

	preview, err := registrations.GetClientAdmission(ctx, assistant, project.Slug, registrationID.String(), proposed, allowRead)
	require.NoError(t, err)
	require.NotNil(t, preview.RegisteredRedirectClients)
	require.Equal(t, []RegisteredRedirectClient{{
		ID: clientID.String(), Name: "Current app", Source: "registered",
		Hosts: []string{"blocked.example.test", "callbacks.example.test"}, HasUnsupportedRedirect: true,
		usableHosts: []string{"blocked.example.test", "callbacks.example.test"},
	}}, *preview.RegisteredRedirectClients, "return only normalized callback hosts from the authorized project")
	require.NotNil(t, preview.RedirectHostPreview)
	require.Equal(t, []string{"callbacks.example.test"}, preview.RedirectHostPreview.ProposedHosts)
	require.Contains(t, preview.RedirectHostPreview.Note, "client ID metadata document", "the preview says it checks stored callbacks, not published metadata documents")
	require.Equal(t, []AffectedRedirectClient{{
		ID: clientID.String(), Name: "Current app", BlockedHosts: []string{"blocked.example.test"}, FullyBlocked: false, BlocksUnsupportedRedirect: true,
	}}, preview.RedirectHostPreview.AffectedClients)
	require.Equal(t, &[]string{}, preview.AllowedRedirectHosts, "preview does not change the saved policy")
	denyWrite := func(_ context.Context, checks ...authz.Check) error {
		require.Equal(t, []authz.Check{projectRef.Write()}, checks)
		return ErrForbidden
	}
	_, err = registrations.SetClientAdmission(ctx, assistant, project.Slug, registrationID.String(), ClientAdmissionChange{AllowedRedirectHosts: proposed, RedirectHostReviewToken: preview.RedirectHostPreview.ReviewToken}, denyWrite)
	require.ErrorIs(t, err, ErrForbidden, "a valid preview token is not write authorization")
	_, err = service.Set(ctx, assistant, project, registrationID, ClientAdmissionChange{AllowedRedirectHosts: proposed}, allowIssuer)
	require.ErrorIs(t, err, ErrClientAdmissionStaleReview)
	_, err = service.Set(ctx, assistant, project, registrationID, ClientAdmissionChange{AllowedRedirectHosts: []string{"different.example.test"}, RedirectHostReviewToken: preview.RedirectHostPreview.ReviewToken}, allowIssuer)
	require.ErrorIs(t, err, ErrClientAdmissionStaleReview, "the review is bound to the proposed hosts")

	// Take a dashboard-style write between preview and apply. Use the same
	// query the dashboard handler uses to change and version the issuer row.
	_, err = usersessionsrepo.New(conn).UpdateUserSessionIssuer(ctx, usersessionsrepo.UpdateUserSessionIssuerParams{
		ID: issuerID, ProjectID: project.ID, AllowedRedirectHosts: []string{"dashboard.example.test"},
	})
	require.NoError(t, err)
	_, err = service.Set(ctx, assistant, project, registrationID, ClientAdmissionChange{Mode: "open", AllowedRedirectHosts: proposed, RedirectHostReviewToken: preview.RedirectHostPreview.ReviewToken}, allowIssuer)
	require.ErrorIs(t, err, ErrClientAdmissionStaleReview)
	preview, err = service.Get(ctx, assistant, project, registrationID, proposed, allowIssuer)
	require.NoError(t, err)
	require.Equal(t, "presets", preview.Mode)
	require.Equal(t, &[]string{"dashboard.example.test"}, preview.AllowedRedirectHosts, "a stale writer leaves the intervening policy intact")

	// Changed registration impact also invalidates the review.
	_, err = issuerQueries.RevokeUserSessionClient(ctx, usersessionsrepo.RevokeUserSessionClientParams{
		ID: clientID, ProjectID: project.ID, OrganizationID: assistant.OrganizationID,
	})
	require.NoError(t, err)
	createClient("new-app", "New app", []string{"https://new.example.test/callback"})
	_, err = service.Set(ctx, assistant, project, registrationID, ClientAdmissionChange{AllowedRedirectHosts: proposed, RedirectHostReviewToken: preview.RedirectHostPreview.ReviewToken}, allowIssuer)
	require.ErrorIs(t, err, ErrClientAdmissionStaleReview)
	preview, err = service.Get(ctx, assistant, project, registrationID, proposed, allowIssuer)
	require.NoError(t, err)
	require.True(t, preview.RedirectHostPreview.AffectedClients[0].FullyBlocked)

	updated, err = service.Set(ctx, assistant, project, registrationID, ClientAdmissionChange{AllowedRedirectHosts: proposed, RedirectHostReviewToken: preview.RedirectHostPreview.ReviewToken}, allowIssuer)
	require.NoError(t, err)
	require.Equal(t, "presets", updated.Mode, "changing redirect hosts preserves admission mode")
	require.Equal(t, &[]string{"callbacks.example.test"}, updated.AllowedRedirectHosts)
	auditRecord, err = audittest.LatestAuditLogByAction(ctx, conn, audit.ActionUserSessionIssuerUpdate)
	require.NoError(t, err)
	require.Equal(t, issuerID.String(), auditRecord.SubjectID)
	require.NotContains(t, string(auditRecord.BeforeSnapshot), "callbacks.example.test")
	require.Contains(t, string(auditRecord.AfterSnapshot), "callbacks.example.test")

	updated, err = service.Set(ctx, assistant, project, registrationID, ClientAdmissionChange{Mode: "disabled"}, allowIssuer)
	require.NoError(t, err)
	require.Equal(t, &[]string{"callbacks.example.test"}, updated.AllowedRedirectHosts, "omitting redirect hosts preserves the list")

	// A second MCP that signs in through the same issuer is reported, so the
	// caller can say every change also reaches it. Authorization on the issuer
	// decides the rest, not whether the issuer is shared.
	servers := mcpserversrepo.New(conn)
	beforeSharing, err := service.Get(ctx, connected, project, registrationID, []string{"callbacks.example.test"}, allowIssuer)
	require.NoError(t, err)
	secondMCP, err := servers.CreateMCPServer(ctx, mcpserversrepo.CreateMCPServerParams{
		ID: uuid.New(), ProjectID: project.ID, UserSessionIssuerID: registration.UserSessionIssuerID,
		RemoteMcpServerID: registration.RemoteMcpServerID, Visibility: "private",
	})
	require.NoError(t, err)
	_, err = service.Set(ctx, assistant, project, registrationID, ClientAdmissionChange{AllowedRedirectHosts: []string{"callbacks.example.test"}, RedirectHostReviewToken: beforeSharing.RedirectHostPreview.ReviewToken}, allowIssuer)
	require.ErrorIs(t, err, ErrClientAdmissionStaleReview, "a review taken before another server shared the issuer does not cover that server")
	shared, err := service.Get(ctx, connected, project, registrationID, []string{"callbacks.example.test"}, allowIssuer)
	require.NoError(t, err)
	require.Equal(t, &IssuerSharing{OtherMCPServers: 1, OrganizationGateway: false}, shared.Sharing)
	require.NotNil(t, shared.RegisteredRedirectClients)
	require.NotNil(t, shared.RedirectHostPreview)
	sharedUpdate, err := service.Set(ctx, assistant, project, registrationID, ClientAdmissionChange{Mode: "presets"}, allowIssuer)
	require.NoError(t, err)
	require.Equal(t, 1, sharedUpdate.Sharing.OtherMCPServers)

	_, err = servers.DeleteMCPServer(ctx, mcpserversrepo.DeleteMCPServerParams{ID: secondMCP.ID, ProjectID: project.ID})
	require.NoError(t, err)
	registrar := newRegistrar(newTestMCPServer())
	registerClientAdmissionTools(registrar, registrations, func(_ context.Context, checks ...authz.Check) error {
		require.Len(t, checks, 1)
		require.Contains(t, []authz.Check{projectRef.Read(), projectRef.Write()}, checks[0])
		return nil
	})
	ctx = ContextWithPrincipal(ctx, assistant)
	args := map[string]any{"project_slug": project.Slug, "mcp_id": registration.McpServerID.UUID.String(), "proposed_redirect_hosts": []string{}}
	readArgs, err := json.Marshal(args)
	require.NoError(t, err)
	read, err := descriptorByName(t, registrar, "get_mcp_client_admission").Invoke(ctx, readArgs)
	require.NoError(t, err)
	clearPreview, ok := read.(MCPClientAdmissionToolOutput)
	require.True(t, ok)
	require.NotNil(t, clearPreview.RedirectHostPreview)
	require.Equal(t, []string{}, clearPreview.RedirectHostPreview.ProposedHosts)
	require.Empty(t, clearPreview.RedirectHostPreview.AffectedClients)
	require.Contains(t, clearPreview.RedirectHostPreview.Note, "removes the host restriction")
	require.Contains(t, clearPreview.RedirectHostPreview.Note, "other OAuth redirect URI checks still apply")
	require.NotContains(t, clearPreview.RedirectHostPreview.Note, "client ID metadata document")
	delete(args, "proposed_redirect_hosts")
	args["allowed_redirect_hosts"] = []string{}
	args["mode"] = "presets"
	args["redirect_host_review_token"] = clearPreview.RedirectHostPreview.ReviewToken
	args["confirmed"] = true
	setArgs, err := json.Marshal(args)
	require.NoError(t, err)
	applied, err := descriptorByName(t, registrar, "set_mcp_client_admission").Invoke(ctx, setArgs)
	require.NoError(t, err)
	cleared, ok := applied.(MCPClientAdmissionToolOutput)
	require.True(t, ok)
	require.Equal(t, &[]string{}, cleared.AllowedRedirectHosts)
	stored, err = service.Get(ctx, connected, project, registrationID, nil, allowIssuer)
	require.NoError(t, err)
	require.Equal(t, &[]string{}, stored.AllowedRedirectHosts, "an explicit empty list clears the persisted policy")
	issuer, err := usersessionsrepo.New(conn).GetUserSessionIssuerByID(ctx, usersessionsrepo.GetUserSessionIssuerByIDParams{
		ID:        issuerID,
		ProjectID: project.ID,
	})
	require.NoError(t, err)
	require.Equal(t, "presets", issuer.ClientIDMetadataAdmissionMode.String)
	require.False(t, issuer.DynamicClientRegistrationAdmissionMode.Valid, "writing only the CIMD mode leaves the DCR mode unset")

	_, err = service.Set(ctx, assistant, project, registrationID, ClientAdmissionChange{}, allowIssuer)
	require.ErrorIs(t, err, ErrClientAdmissionInvalid, "a change must set at least one mode")
	_, err = service.Set(ctx, assistant, project, registrationID, ClientAdmissionChange{DynamicClientRegistrationMode: "open"}, allowIssuer)
	require.ErrorIs(t, err, ErrClientAdmissionInvalid, "open is not a DCR mode")

	closed, err := service.Set(ctx, assistant, project, registrationID, ClientAdmissionChange{DynamicClientRegistrationMode: "disabled"}, allowIssuer)
	require.NoError(t, err)
	require.Equal(t, "disabled", closed.DynamicClientRegistrationMode)
	require.Equal(t, "presets", closed.Mode, "writing only the DCR mode leaves the CIMD mode alone")
	require.False(t, closed.LocksOutNewClients(), "CIMD presets still admits listed clients")

	lockedOut, err := service.Set(ctx, assistant, project, registrationID, ClientAdmissionChange{Mode: "disabled", DynamicClientRegistrationMode: "disabled"}, allowIssuer)
	require.NoError(t, err)
	require.True(t, lockedOut.LocksOutNewClients())

	dcrAudit, err := audittest.LatestAuditLogByAction(ctx, conn, audit.ActionUserSessionIssuerUpdate)
	require.NoError(t, err)
	require.Contains(t, string(dcrAudit.AfterSnapshot), `"DynamicClientRegistrationAdmissionMode": "disabled"`)
}

func TestClientAdmissionAllowedWithActiveEMABindings(t *testing.T) {
	t.Parallel()
	for _, concurrentPreparation := range []bool{false, true} {
		name := "existing binding"
		if concurrentPreparation {
			name = "concurrent preparation"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			defer cancel()
			conn, err := platformMCPInfra.CloneTestDatabase(t, "platform_mcp_admission_ema")
			require.NoError(t, err)
			principal, project := seedRegistrationLifecycle(t, ctx, conn)
			store, err := NewRegistrationStore(conn)
			require.NoError(t, err)
			request := registrationRequest(project, "admission-ema", "admission-ema-key")
			receipt, err := store.BeginReceipt(ctx, principal, project, request, time.Now().UTC())
			require.NoError(t, err)
			receipt, err = store.ConvergeRegistration(ctx, principal, project, request, receipt)
			require.NoError(t, err)
			receipt, err = store.CompleteRegistrationWithRemoteURL(ctx, principal, project, request, receipt, "https://reviewed.example.test/admission-ema")
			require.NoError(t, err)
			service := NewClientAdmissionService(conn, audit.NewLogger())
			registrationID := receipt.RegistrationID.UUID
			registration, err := admissionTestRegistration(ctx, conn, principal, project, registrationID)
			require.NoError(t, err)
			q := remoterepo.New(conn)
			remote, err := q.CreateRemoteSessionIssuer(ctx, remoterepo.CreateRemoteSessionIssuerParams{
				ProjectID: conv.ToNullUUID(project.ID), OrganizationID: conv.ToPGText(principal.OrganizationID),
				Slug: "admission-ema-remote", Issuer: "https://provider.example.test",
				ScopesSupported: []string{}, GrantTypesSupported: []string{}, ResponseTypesSupported: []string{},
				TokenEndpointAuthMethodsSupported: []string{}, CodeChallengeMethodsSupported: []string{},
			})
			require.NoError(t, err)
			issuerID := registration.UserSessionIssuerID.UUID
			bindingParams := remoterepo.EnsureEMABindingParams{
				ProjectID: project.ID, OrganizationID: principal.OrganizationID,
				UserSessionIssuerID: issuerID, RemoteSessionIssuerID: remote.ID, Resource: "https://resource.example.test/",
			}
			if concurrentPreparation {
				tx := testenv.BeginTx(t, ctx, conn)
				txq := remoterepo.New(tx)
				_, err = txq.LockEMAUserIssuer(ctx, remoterepo.LockEMAUserIssuerParams{
					ID: issuerID, ProjectID: conv.ToNullUUID(project.ID), OrganizationID: conv.ToPGText(principal.OrganizationID),
				})
				require.NoError(t, err)
				done := make(chan error, 1)
				go func() {
					_, err := service.Set(ctx, principal, project, registrationID, ClientAdmissionChange{Mode: "disabled"}, allowIssuer)
					done <- err
				}()
				testenv.WaitForQueryBlockedBy(t, ctx, conn, testenv.BackendPID(tx), "%LockEMAUserIssuer :one%")
				require.Empty(t, done, "mode change must wait for preparation")
				require.NoError(t, txq.EnsureEMABinding(ctx, bindingParams))
				require.NoError(t, tx.Commit(ctx))
				select {
				case err = <-done:
				case <-ctx.Done():
					t.Fatal("mode change did not finish after preparation committed")
				}
			} else {
				require.NoError(t, q.EnsureEMABinding(ctx, bindingParams))
				_, err = service.Set(ctx, principal, project, registrationID, ClientAdmissionChange{Mode: "disabled"}, allowIssuer)
			}
			require.NoError(t, err, "admission mode does not affect identity-chaining bindings")
			stored, err := service.Get(ctx, principal, project, registrationID, nil, allowIssuer)
			require.NoError(t, err)
			require.Equal(t, "disabled", stored.Mode)
			binding, err := q.GetEMABinding(ctx, remoterepo.GetEMABindingParams(bindingParams))
			require.NoError(t, err)
			require.False(t, binding.State.Valid && binding.State.String == "unlinked", "the binding stays active")
		})
	}
}

// The dashboard Inspect client is authorized against the deployment's current
// callbacks, so the inventory and preview report those rather than the
// callbacks persisted when the client was first registered at this issuer.
func TestClientAdmissionReportsCurrentDashboardInspectCallbacks(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	conn, err := platformMCPInfra.CloneTestDatabase(t, "platform_mcp_client_admission_inspect")
	require.NoError(t, err)

	connected, project := seedRegistrationLifecycle(t, ctx, conn)
	store, err := NewRegistrationStore(conn)
	require.NoError(t, err)
	request := registrationRequest(project, "client-admission-inspect", "client-admission-inspect-key")
	receipt, err := store.BeginReceipt(ctx, connected, project, request, time.Now().UTC())
	require.NoError(t, err)
	receipt, err = store.ConvergeRegistration(ctx, connected, project, request, receipt)
	require.NoError(t, err)
	receipt, err = store.CompleteRegistrationWithRemoteURL(ctx, connected, project, request, receipt, "https://reviewed.example.test/client-admission-inspect")
	require.NoError(t, err)
	registrationID := receipt.RegistrationID.UUID
	moveRegistrationToOwnedIssuer(t, ctx, conn, connected.OrganizationID, project, registrationID)

	service := NewClientAdmissionService(conn, audit.NewLogger()).
		WithDashboardInspectClientRedirects("dashboard-inspect", []string{"https://dashboard.example.test/inspect/oauth/callback"})
	registration, err := admissionTestRegistration(ctx, conn, connected, project, registrationID)
	require.NoError(t, err)

	// Before Inspect has signed in here it has no registration, but sign-in
	// would still apply the proposed policy to it on first use.
	firstUse, err := service.Get(ctx, connected, project, registrationID, []string{"other.example.test"}, allowIssuer)
	require.NoError(t, err)
	require.NotNil(t, firstUse.RegisteredRedirectClients)
	require.Len(t, *firstUse.RegisteredRedirectClients, 1)
	require.Equal(t, "built_in", (*firstUse.RegisteredRedirectClients)[0].Source)
	require.Equal(t, []AffectedRedirectClient{{
		ID: "dashboard-inspect", Name: "Dashboard Inspect", BlockedHosts: []string{"dashboard.example.test"}, FullyBlocked: true, BlocksUnsupportedRedirect: false,
	}}, firstUse.RedirectHostPreview.AffectedClients)

	_, err = usersessionsrepo.New(conn).CreateUserSessionClient(ctx, usersessionsrepo.CreateUserSessionClientParams{
		UserSessionIssuerID: registration.UserSessionIssuerID.UUID, ClientID: "dashboard-inspect", ClientName: "Inspect",
		RedirectUris: []string{"https://stale.example.test/inspect/oauth/callback"}, TokenEndpointAuthMethod: "none",
	})
	require.NoError(t, err)

	preview, err := service.Get(ctx, connected, project, registrationID, []string{"dashboard.example.test"}, allowIssuer)
	require.NoError(t, err)
	require.NotNil(t, preview.RegisteredRedirectClients)
	require.Len(t, *preview.RegisteredRedirectClients, 1)
	require.Equal(t, []string{"dashboard.example.test"}, (*preview.RegisteredRedirectClients)[0].Hosts)
	require.NotNil(t, preview.RedirectHostPreview)
	require.Empty(t, preview.RedirectHostPreview.AffectedClients, "the stale persisted callback is not what sign-in checks")

	// Hosted OAuth refuses a request-capture callback whatever the policy, so
	// keeping only its host leaves the client with no working callback.
	legacy, err := usersessionsrepo.New(conn).CreateUserSessionClient(ctx, usersessionsrepo.CreateUserSessionClientParams{
		UserSessionIssuerID: registration.UserSessionIssuerID.UUID, ClientID: "legacy-app", ClientName: "Legacy app",
		RedirectUris: []string{"https://app.example.test/callback", "https://webhook.site/callback"}, TokenEndpointAuthMethod: "none",
	})
	require.NoError(t, err)
	preview, err = service.Get(ctx, connected, project, registrationID, []string{"dashboard.example.test", "webhook.site"}, allowIssuer)
	require.NoError(t, err)
	require.Equal(t, []AffectedRedirectClient{{
		ID: legacy.ID.String(), Name: "Legacy app", BlockedHosts: []string{"app.example.test"}, FullyBlocked: true, BlocksUnsupportedRedirect: false,
	}}, preview.RedirectHostPreview.AffectedClients)
	token := preview.RedirectHostPreview.ReviewToken

	// Once the MCP signs in through no issuer, it has no client admission to
	// read or change.
	servers := mcpserversrepo.New(conn)
	server, err := servers.GetMCPServerByIDAndProjectID(ctx, mcpserversrepo.GetMCPServerByIDAndProjectIDParams{ID: registration.McpServerID.UUID, ProjectID: project.ID})
	require.NoError(t, err)
	// The replacement is still uncommitted when a mode-only write starts: the
	// write waits on the MCP row, then sees the replacement and is refused
	// rather than changing the former issuer.
	replace := testenv.BeginTx(t, ctx, conn)
	_, err = mcpserversrepo.New(replace).UpdateMCPServer(ctx, mcpserversrepo.UpdateMCPServerParams{
		Name: server.Name, Slug: server.Slug, EnvironmentID: server.EnvironmentID, ClearUserSessionIssuer: true,
		UserSessionIssuerID: uuid.NullUUID{}, RemoteMcpServerID: server.RemoteMcpServerID, TunneledMcpServerID: server.TunneledMcpServerID,
		ToolsetID: server.ToolsetID, UnproxiedMcpServerID: server.UnproxiedMcpServerID, ToolVariationsGroupID: server.ToolVariationsGroupID,
		Visibility: server.Visibility, NetworkAccessModeSet: false, NetworkAccessMode: pgtype.Text{}, ID: server.ID, ProjectID: project.ID,
	})
	require.NoError(t, err)
	type setResult struct {
		admission ClientAdmission
		err       error
	}
	racing := make(chan setResult, 1)
	go func() {
		admission, err := service.Set(ctx, connected, project, registrationID, ClientAdmissionChange{Mode: "disabled"}, allowIssuer)
		racing <- setResult{admission: admission, err: err}
	}()
	testenv.WaitForQueryBlockedBy(t, ctx, conn, testenv.BackendPID(replace), "%LockPlatformMCPServerIssuerAttachment :one%")
	require.NoError(t, replace.Commit(ctx))
	raced := <-racing
	require.ErrorIs(t, raced.err, ErrClientAdmissionNoIssuer, "a write that raced the replacement does not change the former issuer")
	formerIssuer, err := usersessionsrepo.New(conn).GetUserSessionIssuerByID(ctx, usersessionsrepo.GetUserSessionIssuerByIDParams{ID: registration.UserSessionIssuerID.UUID, ProjectID: project.ID})
	require.NoError(t, err)
	require.NotEqual(t, "disabled", formerIssuer.ClientIDMetadataAdmissionMode.String)
	_, err = service.Get(ctx, connected, project, registrationID, nil, allowIssuer)
	require.ErrorIs(t, err, ErrClientAdmissionNoIssuer)
	_, err = service.Set(ctx, connected, project, registrationID, ClientAdmissionChange{Mode: "presets"}, allowIssuer)
	require.ErrorIs(t, err, ErrClientAdmissionNoIssuer)
	registrar := newRegistrar(newTestMCPServer())
	registrations := NewRegistrationService(nil, &testRegistrationGate{enabled: true}, store).WithClientAdmission(service)
	registrations.budgets.LifecycleMetadata = allowBudget()
	registerClientAdmissionTools(registrar, registrations, func(context.Context, ...authz.Check) error { return nil })
	args, err := json.Marshal(map[string]any{
		"project_slug": project.Slug, "mcp_id": registration.McpServerID.UUID.String(),
		"allowed_redirect_hosts": []string{"dashboard.example.test"}, "redirect_host_review_token": token, "confirmed": true,
	})
	require.NoError(t, err)
	_, err = descriptorByName(t, registrar, "set_mcp_client_admission").Invoke(ContextWithPrincipal(ctx, connected), args)
	var refusal *ToolRefusalError
	require.ErrorAs(t, err, &refusal, "the agent is told the server has no sign-in settings, not that the write succeeded")
	require.Contains(t, refusal.Payload, "does not sign in through an MCP Sign-In issuer")
}

// allowIssuer authorizes every issuer read and change.
func allowIssuer(context.Context, usersessionsrepo.UserSessionIssuer, bool) (bool, error) {
	return true, nil
}

// admissionTestRegistration reads a complete registration the way client
// admission resolves it.
// moveRegistrationToOwnedIssuer puts a registration and its MCP server on a
// project MCP sign-in the registration owns, the state of registrations made
// before new MCP servers defaulted to the organization's sign-in.
func moveRegistrationToOwnedIssuer(t *testing.T, ctx context.Context, conn *pgxpool.Pool, organizationID string, project ResolvedProject, registrationID uuid.UUID) {
	t.Helper()

	issuer, err := usersessionsrepo.New(conn).CreateUserSessionIssuer(ctx, usersessionsrepo.CreateUserSessionIssuerParams{
		ProjectID:          project.ID,
		OrganizationID:     conv.ToPGText(organizationID),
		Slug:               "platform-mcp-issuer-" + uuid.NewString()[:8],
		AuthnChallengeMode: "interactive",
		SessionDuration:    pgtype.Interval{Microseconds: int64(time.Hour / time.Microsecond), Valid: true},
	})
	require.NoError(t, err)
	require.NoError(t, testrepo.New(conn).SetPlatformMCPRegistrationOwnedIssuerFixture(ctx, testrepo.SetPlatformMCPRegistrationOwnedIssuerFixtureParams{
		UserSessionIssuerID: conv.ToNullUUID(issuer.ID),
		RegistrationID:      registrationID,
	}))
}

func admissionTestRegistration(ctx context.Context, conn *pgxpool.Pool, principal Principal, project ResolvedProject, registrationID uuid.UUID) (platformrepo.PlatformMcpCatalogRegistration, error) {
	return lifecycleRegistration(ctx, platformrepo.New(conn), principal, project.ID, registrationID)
}

// A setup server moved onto an organization-managed issuer is managed through
// that issuer: reading its redirect policy or changing anything needs
// organization administration, and the write lands on the organization issuer.
func TestClientAdmissionFollowsOrganizationManagedIssuer(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	conn, err := platformMCPInfra.CloneTestDatabase(t, "platform_mcp_client_admission_org_issuer")
	require.NoError(t, err)

	connected, project := seedRegistrationLifecycle(t, ctx, conn)
	store, err := NewRegistrationStore(conn)
	require.NoError(t, err)
	request := registrationRequest(project, "client-admission-org", "client-admission-org-key")
	receipt, err := store.BeginReceipt(ctx, connected, project, request, time.Now().UTC())
	require.NoError(t, err)
	receipt, err = store.ConvergeRegistration(ctx, connected, project, request, receipt)
	require.NoError(t, err)
	receipt, err = store.CompleteRegistrationWithRemoteURL(ctx, connected, project, request, receipt, "https://reviewed.example.test/client-admission-org")
	require.NoError(t, err)
	registrationID := receipt.RegistrationID.UUID
	moveRegistrationToOwnedIssuer(t, ctx, conn, connected.OrganizationID, project, registrationID)
	registration, err := admissionTestRegistration(ctx, conn, connected, project, registrationID)
	require.NoError(t, err)

	// The organization gateway is served only to a whitelisted organization.
	organizations := organizationsrepo.New(conn)
	organization, err := organizations.GetOrganizationMetadata(ctx, connected.OrganizationID)
	require.NoError(t, err)
	_, err = organizations.UpsertOrganizationMetadata(ctx, organizationsrepo.UpsertOrganizationMetadataParams{
		ID: organization.ID, Name: organization.Name, Slug: organization.Slug, WorkosID: organization.WorkosID,
		Whitelisted: pgtype.Bool{Bool: true, Valid: true},
	})
	require.NoError(t, err)
	// Clear the turned-off setting the test database starts with, as the
	// gateway fixture does.
	gatewayOff := featuresrepo.EnableFeatureParams{OrganizationID: connected.OrganizationID, FeatureName: string(productfeatures.FeatureOrganizationGatewayDisabled)}
	_, err = featuresrepo.New(conn).EnableFeature(ctx, gatewayOff)
	require.NoError(t, err)
	_, err = featuresrepo.New(conn).DeleteFeature(ctx, featuresrepo.DeleteFeatureParams(gatewayOff))
	require.NoError(t, err)

	issuers := usersessionsrepo.New(conn)
	orgIssuer, err := issuers.GetOrganizationUserSessionIssuerByID(ctx, usersessionsrepo.GetOrganizationUserSessionIssuerByIDParams{
		ID:             testenv.OrganizationIssuerID(t, ctx, conn, connected.OrganizationID),
		OrganizationID: connected.OrganizationID,
	})
	require.NoError(t, err)
	servers := mcpserversrepo.New(conn)
	server, err := servers.GetMCPServerByIDAndProjectID(ctx, mcpserversrepo.GetMCPServerByIDAndProjectIDParams{ID: registration.McpServerID.UUID, ProjectID: project.ID})
	require.NoError(t, err)
	_, err = servers.UpdateMCPServer(ctx, mcpserversrepo.UpdateMCPServerParams{
		Name: server.Name, Slug: server.Slug, EnvironmentID: server.EnvironmentID, ClearUserSessionIssuer: false,
		UserSessionIssuerID: conv.ToNullUUID(orgIssuer.ID), RemoteMcpServerID: server.RemoteMcpServerID, TunneledMcpServerID: server.TunneledMcpServerID,
		ToolsetID: server.ToolsetID, UnproxiedMcpServerID: server.UnproxiedMcpServerID, ToolVariationsGroupID: server.ToolVariationsGroupID,
		Visibility: server.Visibility, NetworkAccessModeSet: false, NetworkAccessMode: pgtype.Text{}, ID: server.ID, ProjectID: project.ID,
	})
	require.NoError(t, err)

	service := NewClientAdmissionService(conn, audit.NewLogger())
	registrations := NewRegistrationService(nil, &testRegistrationGate{enabled: true}, store).WithClientAdmission(service)
	registrations.budgets.LifecycleMetadata = allowBudget()
	orgRef := authz.Org(authz.OrgIDFrom(connected.OrganizationID))
	orgRead, orgAdmin := orgRef.Read(), orgRef.Admin()
	// noAccess holds neither organization permission; readOnly holds
	// organization read only; admin holds both.
	noAccess := func(_ context.Context, checks ...authz.Check) error {
		require.Len(t, checks, 1)
		require.Contains(t, []authz.Check{orgRead, orgAdmin}, checks[0], "an organization issuer follows organization permissions, not project access")
		return ErrForbidden
	}
	readOnly := func(_ context.Context, checks ...authz.Check) error {
		require.Len(t, checks, 1)
		if reflect.DeepEqual(checks[0], orgRead) {
			return nil
		}
		require.Equal(t, orgAdmin, checks[0])
		return ErrForbidden
	}
	admin := func(_ context.Context, checks ...authz.Check) error {
		require.Len(t, checks, 1)
		require.Contains(t, []authz.Check{orgRead, orgAdmin}, checks[0])
		return nil
	}

	modesOnly, err := registrations.GetClientAdmission(ctx, connected, project.Slug, registrationID.String(), nil, noAccess)
	require.NoError(t, err)
	require.Equal(t, "open", modesOnly.Mode)
	require.Nil(t, modesOnly.AllowedRedirectHosts, "the redirect policy needs organization read")
	require.Nil(t, modesOnly.CustomClientURLs, "so do the issuer's custom client URLs")
	require.Nil(t, modesOnly.Sharing, "and what else signs in through the issuer")

	readable, err := registrations.GetClientAdmission(ctx, connected, project.Slug, registrationID.String(), nil, readOnly)
	require.NoError(t, err)
	require.NotNil(t, readable.AllowedRedirectHosts, "organization read shows the redirect policy")
	require.NotNil(t, readable.CustomClientURLs)
	require.NotNil(t, readable.Sharing)
	_, err = registrations.SetClientAdmission(ctx, connected, project.Slug, registrationID.String(), ClientAdmissionChange{Mode: "presets"}, readOnly)
	require.ErrorIs(t, err, ErrForbidden, "changing an organization issuer needs organization administration")

	read, err := registrations.GetClientAdmission(ctx, connected, project.Slug, registrationID.String(), nil, admin)
	require.NoError(t, err)
	require.Equal(t, &[]string{}, read.AllowedRedirectHosts)
	require.NotNil(t, read.CustomClientURLs)
	require.Equal(t, &IssuerSharing{OtherMCPServers: 0, OrganizationGateway: true}, read.Sharing, "the organization gateway signs in through the sole organization issuer")
	updated, err := registrations.SetClientAdmission(ctx, connected, project.Slug, registrationID.String(), ClientAdmissionChange{Mode: "presets", DynamicClientRegistrationMode: "disabled"}, admin)
	require.NoError(t, err)
	require.Equal(t, "presets", updated.Mode)

	stored, err := issuers.GetOrganizationUserSessionIssuerByID(ctx, usersessionsrepo.GetOrganizationUserSessionIssuerByIDParams{ID: orgIssuer.ID, OrganizationID: connected.OrganizationID})
	require.NoError(t, err)
	require.Equal(t, "presets", stored.ClientIDMetadataAdmissionMode.String)
	require.Equal(t, "disabled", stored.DynamicClientRegistrationAdmissionMode.String)
	former, err := issuers.GetUserSessionIssuerByID(ctx, usersessionsrepo.GetUserSessionIssuerByIDParams{ID: registration.UserSessionIssuerID.UUID, ProjectID: project.ID})
	require.NoError(t, err)
	require.NotEqual(t, "presets", former.ClientIDMetadataAdmissionMode.String, "the issuer the setup record names is left alone")
}
