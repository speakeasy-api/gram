package platformmcp

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/audit/audittest"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/conv"
	mcpserversrepo "github.com/speakeasy-api/gram/server/internal/mcpservers/repo"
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

	service := NewClientAdmissionService(conn, audit.NewLogger())

	current, err := service.Get(ctx, assistant, project, registrationID, nil, true)
	require.NoError(t, err)
	require.Equal(t, "open", current.Mode, "a freshly registered MCP reports the default written at create")
	require.Equal(t, []string{"disabled", "presets", "open"}, current.AllowedModes)
	require.Empty(t, current.CustomClientURLs)
	require.Equal(t, []string{}, current.AllowedRedirectHosts)

	updated, err := service.Set(ctx, assistant, project, registrationID, "presets", nil, "")
	require.NoError(t, err)
	require.Equal(t, "presets", updated.Mode)

	stored, err := service.Get(ctx, assistant, project, registrationID, nil, true)
	require.NoError(t, err)
	require.Equal(t, "presets", stored.Mode)

	auditRecord, err := audittest.LatestAuditLogByAction(ctx, conn, audit.ActionUserSessionIssuerUpdate)
	require.NoError(t, err)
	require.Equal(t, connected.OrganizationID, auditRecord.OrganizationID)

	// The connected external caller reads the same issuer state the assistant
	// wrote: admission is a property of the MCP, not of who configured it.
	external, err := service.Get(ctx, connected, project, registrationID, nil, true)
	require.NoError(t, err)
	require.Equal(t, "presets", external.Mode)

	_, err = service.Set(ctx, assistant, project, registrationID, "reporting", nil, "")
	require.ErrorIs(t, err, ErrClientAdmissionInvalid, "reporting is a deployment default, never a caller-selectable mode")

	_, err = service.Get(ctx, assistant, project, uuid.New(), nil, true)
	require.ErrorIs(t, err, ErrRegistrationInvalid, "an unknown registration is not a readable target")

	foreign := assistant
	foreign.UserID = "user_" + uuid.NewString()
	_, err = service.Set(ctx, foreign, project, registrationID, "open", nil, "")
	require.ErrorIs(t, err, ErrRegistrationInvalid, "another user's registration is not a writable target")

	registration, err := service.admissionRegistration(ctx, conn, assistant, project, registrationID)
	require.NoError(t, err)
	issuerID := registration.UserSessionIssuerID.UUID

	_, err = service.Set(ctx, assistant, project, registrationID, "", []string{"https://invalid.example.test"}, "")
	require.ErrorIs(t, err, ErrClientAdmissionInvalid)
	_, err = service.Set(ctx, foreign, project, registrationID, "", []string{"callbacks.example.test"}, "")
	require.ErrorIs(t, err, ErrRegistrationInvalid)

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
	_, err = registrations.GetClientAdmission(ctx, assistant, project.Slug, registrationID.String(), proposed, denyRead)
	require.ErrorIs(t, err, ErrForbidden)
	allowRead := func(_ context.Context, checks ...authz.Check) error {
		require.Equal(t, []authz.Check{projectRef.Read()}, checks)
		return nil
	}
	preview, err := registrations.GetClientAdmission(ctx, assistant, project.Slug, registrationID.String(), proposed, allowRead)
	require.NoError(t, err)
	require.NotNil(t, preview.RegisteredRedirectClients)
	require.Equal(t, []RegisteredRedirectClient{{
		ID: clientID.String(), Name: "Current app", Source: "registered",
		Hosts: []string{"blocked.example.test", "callbacks.example.test"}, HasUnsupportedRedirect: true,
	}}, *preview.RegisteredRedirectClients, "return only normalized callback hosts from the authorized project")
	require.NotNil(t, preview.RedirectHostPreview)
	require.Equal(t, []string{"callbacks.example.test"}, preview.RedirectHostPreview.ProposedHosts)
	require.Equal(t, []AffectedRedirectClient{{
		ID: clientID.String(), Name: "Current app", BlockedHosts: []string{"blocked.example.test"}, FullyBlocked: false, BlocksUnsupportedRedirect: true,
	}}, preview.RedirectHostPreview.AffectedClients)
	require.Empty(t, preview.AllowedRedirectHosts, "preview does not change the saved policy")
	denyWrite := func(_ context.Context, checks ...authz.Check) error {
		require.Equal(t, []authz.Check{projectRef.Write()}, checks)
		return ErrForbidden
	}
	_, err = registrations.SetClientAdmission(ctx, assistant, project.Slug, registrationID.String(), "", proposed, preview.RedirectHostPreview.ReviewToken, denyWrite)
	require.ErrorIs(t, err, ErrForbidden, "a valid preview token is not write authorization")
	_, err = service.Set(ctx, assistant, project, registrationID, "", proposed, "")
	require.ErrorIs(t, err, ErrClientAdmissionStaleReview)
	_, err = service.Set(ctx, assistant, project, registrationID, "", []string{"different.example.test"}, preview.RedirectHostPreview.ReviewToken)
	require.ErrorIs(t, err, ErrClientAdmissionStaleReview, "the review is bound to the proposed hosts")

	// Take a dashboard-style write between preview and apply. Use the same
	// query the dashboard handler uses to change and version the issuer row.
	_, err = usersessionsrepo.New(conn).UpdateUserSessionIssuer(ctx, usersessionsrepo.UpdateUserSessionIssuerParams{
		ID: issuerID, ProjectID: project.ID, AllowedRedirectHosts: []string{"dashboard.example.test"},
	})
	require.NoError(t, err)
	_, err = service.Set(ctx, assistant, project, registrationID, "open", proposed, preview.RedirectHostPreview.ReviewToken)
	require.ErrorIs(t, err, ErrClientAdmissionStaleReview)
	preview, err = service.Get(ctx, assistant, project, registrationID, proposed, true)
	require.NoError(t, err)
	require.Equal(t, "presets", preview.Mode)
	require.Equal(t, []string{"dashboard.example.test"}, preview.AllowedRedirectHosts, "a stale writer leaves the intervening policy intact")

	// Changed registration impact also invalidates the review.
	_, err = issuerQueries.RevokeUserSessionClient(ctx, usersessionsrepo.RevokeUserSessionClientParams{
		ID: clientID, ProjectID: project.ID, OrganizationID: assistant.OrganizationID,
	})
	require.NoError(t, err)
	createClient("new-app", "New app", []string{"https://new.example.test/callback"})
	_, err = service.Set(ctx, assistant, project, registrationID, "", proposed, preview.RedirectHostPreview.ReviewToken)
	require.ErrorIs(t, err, ErrClientAdmissionStaleReview)
	preview, err = service.Get(ctx, assistant, project, registrationID, proposed, true)
	require.NoError(t, err)
	require.True(t, preview.RedirectHostPreview.AffectedClients[0].FullyBlocked)

	updated, err = service.Set(ctx, assistant, project, registrationID, "", proposed, preview.RedirectHostPreview.ReviewToken)
	require.NoError(t, err)
	require.Equal(t, "presets", updated.Mode, "changing redirect hosts preserves admission mode")
	require.Equal(t, []string{"callbacks.example.test"}, updated.AllowedRedirectHosts)
	auditRecord, err = audittest.LatestAuditLogByAction(ctx, conn, audit.ActionUserSessionIssuerUpdate)
	require.NoError(t, err)
	require.Equal(t, issuerID.String(), auditRecord.SubjectID)
	require.NotContains(t, string(auditRecord.BeforeSnapshot), "callbacks.example.test")
	require.Contains(t, string(auditRecord.AfterSnapshot), "callbacks.example.test")

	updated, err = service.Set(ctx, assistant, project, registrationID, "disabled", nil, "")
	require.NoError(t, err)
	require.Equal(t, []string{"callbacks.example.test"}, updated.AllowedRedirectHosts, "omitting redirect hosts preserves the list")

	// Registration ownership is unchanged when a second MCP starts using its issuer.
	servers := mcpserversrepo.New(conn)
	secondMCP, err := servers.CreateMCPServer(ctx, mcpserversrepo.CreateMCPServerParams{
		ID: uuid.New(), ProjectID: project.ID, UserSessionIssuerID: registration.UserSessionIssuerID,
		RemoteMcpServerID: registration.RemoteMcpServerID, Visibility: "private",
	})
	require.NoError(t, err)
	_, err = service.Set(ctx, assistant, project, registrationID, "open", []string{}, "")
	require.ErrorIs(t, err, ErrClientAdmissionSharedIssuer)
	stored, err = service.Get(ctx, connected, project, registrationID, nil, true)
	require.NoError(t, err)
	require.Equal(t, "disabled", stored.Mode, "both settings are preserved on refusal")
	require.Equal(t, []string{"callbacks.example.test"}, stored.AllowedRedirectHosts)
	require.Nil(t, stored.RegisteredRedirectClients, "never return inventory for a shared issuer")
	_, err = service.Get(ctx, connected, project, registrationID, []string{}, true)
	require.ErrorIs(t, err, ErrClientAdmissionSharedIssuer)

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
	require.Equal(t, []string{}, cleared.AllowedRedirectHosts)
	stored, err = service.Get(ctx, connected, project, registrationID, nil, true)
	require.NoError(t, err)
	require.Equal(t, []string{}, stored.AllowedRedirectHosts, "an explicit empty list clears the persisted policy")
	issuer, err := usersessionsrepo.New(conn).GetUserSessionIssuerByID(ctx, usersessionsrepo.GetUserSessionIssuerByIDParams{
		ID:        issuerID,
		ProjectID: project.ID,
	})
	require.NoError(t, err)
	require.Equal(t, "presets", issuer.ClientIDMetadataAdmissionMode.String, "the rejected writes left the stored mode alone")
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
			registration, err := service.admissionRegistration(ctx, conn, principal, project, registrationID)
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
					_, err := service.Set(ctx, principal, project, registrationID, "disabled", nil, "")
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
				_, err = service.Set(ctx, principal, project, registrationID, "disabled", nil, "")
			}
			require.NoError(t, err, "admission mode does not affect identity-chaining bindings")
			stored, err := service.Get(ctx, principal, project, registrationID, nil, true)
			require.NoError(t, err)
			require.Equal(t, "disabled", stored.Mode)
			binding, err := q.GetEMABinding(ctx, remoterepo.GetEMABindingParams(bindingParams))
			require.NoError(t, err)
			require.False(t, binding.State.Valid && binding.State.String == "unlinked", "the binding stays active")
		})
	}
}
