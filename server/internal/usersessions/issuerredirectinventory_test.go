package usersessions_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"
	goahttp "goa.design/goa/v3/http"

	issuerhttp "github.com/speakeasy-api/gram/server/gen/http/organization_user_session_issuers/server"
	orggen "github.com/speakeasy-api/gram/server/gen/organization_user_session_issuers"
	"github.com/speakeasy-api/gram/server/gen/types"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/oops"
	organizationsrepo "github.com/speakeasy-api/gram/server/internal/organizations/repo"
	projectsrepo "github.com/speakeasy-api/gram/server/internal/projects/repo"
	"github.com/speakeasy-api/gram/server/internal/testenv/testrepo"
	usersessionsrepo "github.com/speakeasy-api/gram/server/internal/usersessions/repo"
)

func TestOrganizationIssuerRedirectInventoryUsesCurrentInspectHosts(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	issuer, err := ti.service.CreateIssuer(ctx, &orggen.CreateIssuerPayload{
		Slug: "inspect-inventory", AuthnChallengeMode: "chain", SessionDurationHours: 24,
	})
	require.NoError(t, err)
	ti.service.SetDashboardInspectClientRedirects("speakeasy-dashboard-inspect", []string{"https://current.example/inspect/oauth/callback"})
	client, err := usersessionsrepo.New(ti.conn).CreateUserSessionClient(ctx, usersessionsrepo.CreateUserSessionClientParams{
		UserSessionIssuerID: uuid.MustParse(issuer.ID), ClientID: "speakeasy-dashboard-inspect",
		ClientName: "Dashboard Inspect", TokenEndpointAuthMethod: "none",
		RedirectUris: []string{"https://previous.example/inspect/oauth/callback"},
	})
	require.NoError(t, err)

	include := true
	view, err := ti.service.GetIssuer(ctx, &orggen.GetIssuerPayload{ID: issuer.ID, IncludeRegisteredRedirectClients: &include})
	require.NoError(t, err)
	require.Equal(t, []*types.UserSessionIssuerRegisteredRedirectClient{
		{ID: client.ID.String(), Name: "Dashboard Inspect", Source: "registered", Hosts: []string{"current.example"}, HasUnsupportedRedirect: false},
	}, view.RegisteredRedirectClients)
}

func TestOrganizationIssuerRedirectInventoryAssistantCallbacks(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	issuer, err := ti.service.CreateIssuer(ctx, &orggen.CreateIssuerPayload{
		Slug: "assistant-inventory", AuthnChallengeMode: "chain", SessionDurationHours: 24,
	})
	require.NoError(t, err)
	ti.service.SetAssistantCallbackOrigins(&url.URL{Scheme: "https", Host: "server.example"}, &url.URL{Scheme: "https", Host: "outbound.example"})
	path := "/rpc/assistantMcpAuth/" + uuid.NewString() + "/oauth/callback"
	callback := "https://outbound.example" + path
	cases := []struct {
		name      string
		redirects []string
		assistant bool
	}{
		{"Legacy registration", []string{"https://server.example" + path}, true},
		{"Speakeasy Assistant: Support", []string{callback}, true},
		{"Speakeasy Assistant: Helpdesk", []string{"https://other.example" + path}, false},
		{"Other callback", []string{"https://outbound.example/callback"}, false},
		{"Multiple callbacks", []string{callback, "https://other.example/callback"}, false},
	}
	for _, tc := range cases {
		_, err := usersessionsrepo.New(ti.conn).CreateUserSessionClient(ctx, usersessionsrepo.CreateUserSessionClientParams{
			UserSessionIssuerID: uuid.MustParse(issuer.ID), ClientID: uuid.NewString(),
			ClientName: tc.name, TokenEndpointAuthMethod: "none", RedirectUris: tc.redirects,
		})
		require.NoError(t, err)
	}
	view, err := ti.service.GetIssuer(ctx, &orggen.GetIssuerPayload{ID: issuer.ID, IncludeRegisteredRedirectClients: new(true)})
	require.NoError(t, err)
	got := make(map[string]bool)
	for _, client := range view.RegisteredRedirectClients {
		got[client.Name] = client.UsesAssistantCallback != nil && *client.UsesAssistantCallback
	}
	require.Len(t, got, len(cases))
	for _, tc := range cases {
		require.Contains(t, got, tc.name)
		require.Equal(t, tc.assistant, got[tc.name], tc.name)
	}
}

func TestOrganizationIssuerRedirectInventory(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	auth, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	orgID := auth.ActiveOrganizationID
	foreignOrgID := "org-" + uuid.NewString()
	_, err := organizationsrepo.New(ti.conn).UpsertOrganizationMetadata(ctx, organizationsrepo.UpsertOrganizationMetadataParams{
		ID: foreignOrgID, Name: "Foreign organization", Slug: "foreign-org", WorkosID: pgtype.Text{String: foreignOrgID, Valid: true},
	})
	require.NoError(t, err)
	projects := projectsrepo.New(ti.conn)
	otherProject, err := projects.CreateProject(ctx, projectsrepo.CreateProjectParams{OrganizationID: orgID, Name: "Second project", Slug: "second"})
	require.NoError(t, err)
	foreignProject, err := projects.CreateProject(ctx, projectsrepo.CreateProjectParams{OrganizationID: foreignOrgID, Name: "Foreign project", Slug: "foreign"})
	require.NoError(t, err)

	scoped, err := ti.service.CreateIssuer(ctx, &orggen.CreateIssuerPayload{
		Slug: "inventory", AuthnChallengeMode: "chain", SessionDurationHours: 24,
	})
	require.NoError(t, err)
	scopedID := uuid.MustParse(scoped.ID)
	q := usersessionsrepo.New(ti.conn)
	createProjectIssuer := func(projectID uuid.UUID) uuid.UUID {
		t.Helper()
		issuer, err := q.CreateUserSessionIssuer(ctx, usersessionsrepo.CreateUserSessionIssuerParams{
			ProjectID: projectID, Slug: "project-inventory", AuthnChallengeMode: "chain",
			SessionDuration: pgtype.Interval{Microseconds: time.Hour.Microseconds(), Valid: true},
		})
		require.NoError(t, err)
		return issuer.ID
	}
	projectIssuerID := createProjectIssuer(*auth.ProjectID)
	foreignIssuerID := createProjectIssuer(foreignProject.ID)

	registered, err := q.CreateUserSessionClient(ctx, usersessionsrepo.CreateUserSessionClientParams{
		UserSessionIssuerID: scopedID, ClientID: "unexposed-registration-id", ClientName: "Browser",
		ClientSecretHash: pgtype.Text{String: "unexposed-secret-hash", Valid: true}, TokenEndpointAuthMethod: "client_secret_basic",
		RedirectUris: []string{"https://Example.com.:9443/private-path?state=opaque", "https://example.com/duplicate", "http://[::1]:3000/callback", "native://app/launch"},
	})
	require.NoError(t, err)
	cimd, err := q.UpsertUserSessionClientFromCIMD(ctx, usersessionsrepo.UpsertUserSessionClientFromCIMDParams{
		UserSessionIssuerID: scopedID, ClientID: "https://unexposed-document.example/client.json", ClientName: "Desktop",
		RedirectUris: []string{"app:callback"}, TokenEndpointAuthMethod: "none",
	})
	require.NoError(t, err)
	setClientProject := func(clientID, projectID uuid.UUID) {
		t.Helper()
		err := testrepo.New(ti.conn).SetUserSessionClientProjectFixture(ctx, testrepo.SetUserSessionClientProjectFixtureParams{
			ID: clientID, ProjectID: projectID,
		})
		require.NoError(t, err)
	}
	setClientProject(registered.ID, *auth.ProjectID)
	setClientProject(cimd.ID, otherProject.ID)

	revoked, err := seedUserSessionClient(t, ctx, ti.conn, scopedID, "revoked-client")
	require.NoError(t, err)
	_, err = q.RevokeUserSessionClient(ctx, usersessionsrepo.RevokeUserSessionClientParams{
		ID: revoked.ID, ProjectID: *auth.ProjectID, OrganizationID: orgID,
	})
	require.NoError(t, err)
	foreign, err := seedUserSessionClient(t, ctx, ti.conn, scopedID, "foreign-client")
	require.NoError(t, err)
	setClientProject(foreign.ID, foreignProject.ID)
	local, err := seedUserSessionClient(t, ctx, ti.conn, projectIssuerID, "local-client")
	require.NoError(t, err)
	mismatched, err := seedUserSessionClient(t, ctx, ti.conn, projectIssuerID, "mismatched-client")
	require.NoError(t, err)
	setClientProject(mismatched.ID, otherProject.ID)

	view, err := ti.service.GetIssuer(ctx, &orggen.GetIssuerPayload{ID: scoped.ID, IncludeRegisteredRedirectClients: new(true)})
	require.NoError(t, err)
	require.ElementsMatch(t, []*types.UserSessionIssuerRegisteredRedirectClient{
		{ID: registered.ID.String(), Name: "Browser", Source: "registered", Hosts: []string{"::1", "example.com"}, HasUnsupportedRedirect: true},
		{ID: cimd.ID.String(), Name: "Desktop", Source: "cimd", Hosts: []string{}, HasUnsupportedRedirect: true},
	}, view.RegisteredRedirectClients)
	mux := goahttp.NewMuxer()
	getIssuer := func(ctx context.Context, request any) (any, error) {
		payload, ok := request.(*orggen.GetIssuerPayload)
		require.True(t, ok)
		return ti.service.GetIssuer(ctx, payload)
	}
	issuerhttp.MountGetIssuerHandler(mux, issuerhttp.NewGetIssuerHandler(
		getIssuer, mux, goahttp.RequestDecoder, goahttp.ResponseEncoder, nil, nil,
	))
	getIssuerJSON := func(ctx context.Context, id string, include *bool) string {
		t.Helper()
		req := httptest.NewRequestWithContext(ctx, http.MethodGet, "/rpc/organizationUserSessionIssuers.get?id="+id, nil)
		if include != nil {
			query := req.URL.Query()
			query.Set("include_registered_redirect_clients", strconv.FormatBool(*include))
			req.URL.RawQuery = query.Encode()
		}
		recorder := httptest.NewRecorder()
		mux.ServeHTTP(recorder, req)
		require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
		return recorder.Body.String()
	}
	const inventoryField = "registered_redirect_clients"
	for _, include := range []*bool{nil, new(false)} {
		var ordinaryJSON map[string]json.RawMessage
		require.NoError(t, json.Unmarshal([]byte(getIssuerJSON(ctx, scoped.ID, include)), &ordinaryJSON))
		require.NotContains(t, ordinaryJSON, inventoryField)
	}

	encoded := getIssuerJSON(ctx, scoped.ID, new(true))
	for _, private := range []string{"private-path", "opaque", "native://", "app:callback", "unexposed-", "revoked-client", "foreign-client"} {
		require.NotContains(t, encoded, private)
	}
	require.Contains(t, encoded, `"hosts":[]`)
	require.Contains(t, encoded, `"source":"registered"`)
	require.Contains(t, encoded, `"source":"cimd"`)

	projectView, err := ti.service.GetIssuer(ctx, &orggen.GetIssuerPayload{ID: projectIssuerID.String(), IncludeRegisteredRedirectClients: new(true)})
	require.NoError(t, err)
	require.Len(t, projectView.RegisteredRedirectClients, 1)
	require.Equal(t, local.ID.String(), projectView.RegisteredRedirectClients[0].ID)
	_, err = ti.service.GetIssuer(ctx, &orggen.GetIssuerPayload{ID: foreignIssuerID.String(), IncludeRegisteredRedirectClients: new(true)})
	requireOopsCode(t, err, oops.CodeNotFound)

	limited := withExactAuthzGrants(t, ctx, ti.conn, authz.NewGrant(authz.ScopeOrgRead, orgID), authz.NewGrant(authz.ScopeProjectRead, auth.ProjectID.String()))
	limitedView, err := ti.service.GetIssuer(limited, &orggen.GetIssuerPayload{ID: scoped.ID, IncludeRegisteredRedirectClients: new(true)})
	require.NoError(t, err)
	require.Nil(t, limitedView.RegisteredRedirectClients)

	var restrictedJSON map[string]json.RawMessage
	require.NoError(t, json.Unmarshal([]byte(getIssuerJSON(limited, scoped.ID, new(true))), &restrictedJSON))
	require.NotContains(t, restrictedJSON, inventoryField)

	// The same issuer with no registrations returns [] when authorized, but
	// omits the inventory when the caller lacks read access to its project.
	emptyIssuerID := createProjectIssuer(otherProject.ID).String()
	var emptyJSON map[string]json.RawMessage
	require.NoError(t, json.Unmarshal([]byte(getIssuerJSON(ctx, emptyIssuerID, new(true))), &emptyJSON))
	require.JSONEq(t, `[]`, string(emptyJSON[inventoryField]))
	var inaccessibleJSON map[string]json.RawMessage
	require.NoError(t, json.Unmarshal([]byte(getIssuerJSON(limited, emptyIssuerID, new(true))), &inaccessibleJSON))
	require.NotContains(t, inaccessibleJSON, inventoryField)

	listed, err := ti.service.ListIssuers(ctx, &orggen.ListIssuersPayload{})
	require.NoError(t, err)
	for _, item := range listed.Items {
		require.Nil(t, item.RegisteredRedirectClients)
	}
}
