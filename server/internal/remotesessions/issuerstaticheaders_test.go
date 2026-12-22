package remotesessions_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
	org "github.com/speakeasy-api/gram/server/gen/organization_remote_session_issuers"
	gen "github.com/speakeasy-api/gram/server/gen/remote_session_issuers"
	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/audit/audittest"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/orgencryption"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/clientsecrets/clientsecretstest"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/repo"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/stretchr/testify/require"
)

func TestIssuerStaticHeadersProject(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	payload := newIssuerPayload("idp-headers")
	payload.StaticHeaders = map[string]string{"x-first": "synthetic-secret"}
	created, err := ti.service.CreateRemoteSessionIssuer(ctx, payload)
	require.NoError(t, err)
	require.Equal(t, []string{"X-First"}, created.StaticHeaderNames)
	rows, err := repo.New(ti.conn).ListIssuerHeaders(ctx, uuid.MustParse(created.ID))
	require.NoError(t, err)
	require.Len(t, rows, 1)
	require.NotContains(t, rows[0].ValueOrgEncrypted, "synthetic-secret")

	edit := &gen.UpdateRemoteSessionIssuerPayload{ID: created.ID, Name: new("Renamed")}
	updated, err := ti.service.UpdateRemoteSessionIssuer(ctx, edit)
	require.NoError(t, err)
	require.Equal(t, created.StaticHeaderNames, updated.StaticHeaderNames)
	edit.Issuer = new("https://other.example.com")
	_, err = ti.service.UpdateRemoteSessionIssuer(ctx, edit)
	requireOopsCode(t, err, oops.CodeConflict)
	got, err := ti.service.GetRemoteSessionIssuer(ctx, &gen.GetRemoteSessionIssuerPayload{ID: &created.ID})
	require.NoError(t, err)
	require.Equal(t, created.Issuer, got.Issuer)
	require.Equal(t, created.StaticHeaderNames, got.StaticHeaderNames)
	encoded, err := json.Marshal(got) //nolint:musttag // Inspect all exported fields of the generated Goa result, including untagged ones.
	require.NoError(t, err)
	require.NotContains(t, string(encoded), "synthetic-secret")
	require.NotContains(t, string(encoded), rows[0].ValueOrgEncrypted)

	edit.Issuer = nil
	edit.StaticHeaders = map[string]string{"X-Second": "replacement-secret"}
	updated, err = ti.service.UpdateRemoteSessionIssuer(ctx, edit)
	require.NoError(t, err)
	require.Equal(t, []string{"X-Second"}, updated.StaticHeaderNames)
	entry, err := audittest.LatestAuditLogByActionAndSubject(ctx, ti.conn, audit.ActionRemoteSessionIssuerUpdate, created.ID)
	require.NoError(t, err)
	require.Contains(t, string(entry.BeforeSnapshot), "X-First")
	require.Contains(t, string(entry.AfterSnapshot), "X-Second")
	require.NotContains(t, string(entry.BeforeSnapshot), "synthetic-secret")
	require.NotContains(t, string(entry.AfterSnapshot), "replacement-secret")
	edit.StaticHeaders = map[string]string{}
	updated, err = ti.service.UpdateRemoteSessionIssuer(ctx, edit)
	require.NoError(t, err)
	require.Empty(t, updated.StaticHeaderNames)
	rows, err = repo.New(ti.conn).ListIssuerHeaders(ctx, uuid.MustParse(created.ID))
	require.NoError(t, err)
	require.Empty(t, rows)
}

func TestIssuerStaticHeadersOrganizationRollback(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	payload := newCreateIssuerPayload("org-headers", nil)
	payload.StaticHeaders = map[string]string{"X-Original": "original-secret"}
	created, err := ti.service.CreateIssuer(ctx, payload)
	require.NoError(t, err)
	require.Equal(t, []string{"X-Original"}, created.StaticHeaderNames)
	_, err = ti.service.UpdateIssuer(ctx, &org.UpdateIssuerPayload{ID: created.ID, StaticHeaders: map[string]string{"Authorization": "never-return-me"}})
	requireOopsCode(t, err, oops.CodeBadRequest)
	require.NotContains(t, err.Error(), "never-return-me")
	require.NoError(t, audittest.RejectAction(ctx, ti.conn, audit.ActionRemoteSessionIssuerUpdate))
	_, err = ti.service.UpdateIssuer(ctx, &org.UpdateIssuerPayload{ID: created.ID, StaticHeaders: map[string]string{"X-New": "new-secret"}})
	requireOopsCode(t, err, oops.CodeUnexpected)
	got, err := ti.service.GetIssuer(ctx, &org.GetIssuerPayload{ID: created.ID})
	require.NoError(t, err)
	require.Equal(t, created.StaticHeaderNames, got.StaticHeaderNames)
}

func TestIssuerStaticHeadersRejectTunnel(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	ctx = withAdmin(t, ctx)
	payload := newIssuerPayload("tunnel-headers")
	payload.TunneledMcpServerID = new(seedTunneledMcpServer(t, ctx, ti).String())
	payload.StaticHeaders = map[string]string{"X-Test": "synthetic"}
	_, err := ti.service.CreateRemoteSessionIssuer(ctx, payload)
	requireOopsCode(t, err, oops.CodeBadRequest)
}

func TestIssuerStaticHeadersDiscoveryRejectsInvalidOrUnauthorizedRequests(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	headers := map[string]string{"X-First": "synthetic"}
	_, err := ti.service.FetchIssuerMetadata(ctx, &org.FetchIssuerMetadataPayload{Issuer: "http://localhost", StaticHeaders: headers})
	requireOopsCode(t, err, oops.CodeBadRequest)
	auth, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	readOnly := withExactAccessGrants(t, ctx, ti.conn, authz.Grant{Scope: authz.ScopeProjectRead, Selector: authz.NewSelector(authz.ScopeProjectRead, auth.ProjectID.String())})
	_, err = ti.service.FetchRemoteSessionIssuerMetadata(readOnly, &gen.FetchRemoteSessionIssuerMetadataPayload{Issuer: "https://idp.example.com", StaticHeaders: headers})
	requireOopsCode(t, err, oops.CodeForbidden)
}

func TestIssuerStaticHeadersRequireEveryEndpointOnTheIssuerHost(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	headers := map[string]string{"X-First": "synthetic"}
	elsewhere := new("https://api.example.com/endpoint")
	for name, move := range map[string]func(*gen.CreateRemoteSessionIssuerPayload){
		"token_endpoint":         func(p *gen.CreateRemoteSessionIssuerPayload) { p.TokenEndpoint = elsewhere },
		"registration_endpoint":  func(p *gen.CreateRemoteSessionIssuerPayload) { p.RegistrationEndpoint = elsewhere },
		"revocation_endpoint":    func(p *gen.CreateRemoteSessionIssuerPayload) { p.RevocationEndpoint = elsewhere },
		"jwks_uri":               func(p *gen.CreateRemoteSessionIssuerPayload) { p.JwksURI = elsewhere },
		"userinfo_endpoint":      func(p *gen.CreateRemoteSessionIssuerPayload) { p.UserinfoEndpoint = elsewhere },
		"introspection_endpoint": func(p *gen.CreateRemoteSessionIssuerPayload) { p.IntrospectionEndpoint = elsewhere },
	} {
		payload := newIssuerPayload("split-host")
		payload.StaticHeaders = headers
		move(payload)
		_, err := ti.service.CreateRemoteSessionIssuer(ctx, payload)
		requireOopsCode(t, err, oops.CodeBadRequest)
		require.ErrorContains(t, err, name)
	}

	// The browser visits the authorization endpoint, so it may live elsewhere.
	payload := newIssuerPayload("split-authorize")
	payload.StaticHeaders = headers
	payload.AuthorizationEndpoint = new("https://login.example.com/authorize")
	created, err := ti.service.CreateRemoteSessionIssuer(ctx, payload)
	require.NoError(t, err)

	_, err = ti.service.UpdateRemoteSessionIssuer(ctx, &gen.UpdateRemoteSessionIssuerPayload{ID: created.ID, TokenEndpoint: elsewhere})
	requireOopsCode(t, err, oops.CodeBadRequest)
	_, err = ti.service.UpdateRemoteSessionIssuer(ctx, &gen.UpdateRemoteSessionIssuerPayload{ID: created.ID, TokenEndpoint: elsewhere, StaticHeaders: map[string]string{}})
	require.NoError(t, err, "clearing the headers allows any host")
	_, err = ti.service.UpdateRemoteSessionIssuer(ctx, &gen.UpdateRemoteSessionIssuerPayload{ID: created.ID, StaticHeaders: headers})
	requireOopsCode(t, err, oops.CodeBadRequest)
}

func TestIssuerStaticHeadersRefreshRejectsEndpointOnAnotherHost(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	var origin string
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"issuer":%q,"authorization_endpoint":"%s/authorize","token_endpoint":"https://api.example.com/token"}`, origin, origin)
	}))
	t.Cleanup(upstream.Close)
	origin = upstream.URL
	payload := newIssuerPayload("refresh-split-host")
	payload.Issuer = origin
	payload.TokenEndpoint = new(origin + "/token")
	payload.RegistrationEndpoint = nil
	payload.JwksURI = nil
	payload.StaticHeaders = map[string]string{"X-First": "synthetic"}
	created, err := ti.service.CreateRemoteSessionIssuer(ctx, payload)
	require.NoError(t, err)

	_, err = ti.service.RefreshRemoteSessionIssuerMetadata(ctx, &gen.RefreshRemoteSessionIssuerMetadataPayload{ID: created.ID})
	requireOopsCode(t, err, oops.CodeInvalid)
	require.ErrorContains(t, err, "token_endpoint")
	got, err := ti.service.GetRemoteSessionIssuer(ctx, &gen.GetRemoteSessionIssuerPayload{ID: &created.ID})
	require.NoError(t, err)
	require.Equal(t, origin+"/token", *got.TokenEndpoint)
}

func TestIssuerStaticHeadersEmptyValueKeepsTheSavedOne(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	payload := newIssuerPayload("idp-keep-headers")
	payload.StaticHeaders = map[string]string{"X-Kept": "kept-secret", "X-Rotated": "old-secret", "X-Removed": "removed-secret"}
	created, err := ti.service.CreateRemoteSessionIssuer(ctx, payload)
	require.NoError(t, err)
	id := uuid.MustParse(created.ID)

	_, err = ti.service.UpdateRemoteSessionIssuer(ctx, &gen.UpdateRemoteSessionIssuerPayload{
		ID:            created.ID,
		StaticHeaders: map[string]string{"x-kept": "", "X-Rotated": "new-secret", "X-Added": "added-secret"},
	})
	require.NoError(t, err)

	rows, err := repo.New(ti.conn).ListIssuerHeaders(ctx, id)
	require.NoError(t, err)
	secrets := clientsecretstest.New(t, ti.conn, testenv.NewEncryptionClient(t))
	saved := map[string]string{}
	for _, row := range rows {
		value, err := secrets.OpenIssuerHeader(ctx, ti.conn, row.OrganizationID, row.ValueOrgEncrypted)
		require.NoError(t, err)
		saved[row.Name] = value
	}
	require.Equal(t, map[string]string{"X-Kept": "kept-secret", "X-Rotated": "new-secret", "X-Added": "added-secret"}, saved)
}

func TestIssuerStaticHeadersEmptyValueNeedsASavedOne(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	payload := newIssuerPayload("idp-keep-unknown")
	payload.StaticHeaders = map[string]string{"X-First": "first-secret"}
	created, err := ti.service.CreateRemoteSessionIssuer(ctx, payload)
	require.NoError(t, err)

	_, err = ti.service.UpdateRemoteSessionIssuer(ctx, &gen.UpdateRemoteSessionIssuerPayload{
		ID:            created.ID,
		StaticHeaders: map[string]string{"X-First": "", "X-Unknown": ""},
	})
	requireOopsCode(t, err, oops.CodeBadRequest)
}

func TestIssuerStaticHeadersEmptyValueDoesNotFollowANewIssuerURL(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	payload := newIssuerPayload("idp-keep-moved")
	payload.StaticHeaders = map[string]string{"X-First": "first-secret"}
	created, err := ti.service.CreateRemoteSessionIssuer(ctx, payload)
	require.NoError(t, err)

	_, err = ti.service.UpdateRemoteSessionIssuer(ctx, &gen.UpdateRemoteSessionIssuerPayload{
		ID:            created.ID,
		Issuer:        new("https://other.example.com"),
		StaticHeaders: map[string]string{"X-First": ""},
	})
	requireOopsCode(t, err, oops.CodeBadRequest)
}

func TestIssuerStaticHeadersAreSealedOnlyUnderTheOrganizationKey(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	platform := testenv.NewEncryptionClient(t)

	project := newIssuerPayload("idp-org-key")
	project.StaticHeaders = map[string]string{"X-First": "project-secret"}
	projectIssuer, err := ti.service.CreateRemoteSessionIssuer(ctx, project)
	require.NoError(t, err)
	organization := newCreateIssuerPayload("org-idp-org-key", nil)
	organization.StaticHeaders = map[string]string{"X-First": "organization-secret"}
	organizationIssuer, err := ti.service.CreateIssuer(ctx, organization)
	require.NoError(t, err)

	for id, want := range map[string]string{projectIssuer.ID: "project-secret", organizationIssuer.ID: "organization-secret"} {
		rows, err := repo.New(ti.conn).ListIssuerHeaders(ctx, uuid.MustParse(id))
		require.NoError(t, err)
		require.Len(t, rows, 1)
		require.Equal(t, activeOrganizationID(t, ctx), rows[0].OrganizationID)
		_, err = platform.Decrypt(rows[0].ValueOrgEncrypted)
		require.Error(t, err, "the platform key opens nothing")
		value, err := clientsecretstest.New(t, ti.conn, platform).OpenIssuerHeader(ctx, ti.conn, rows[0].OrganizationID, rows[0].ValueOrgEncrypted)
		require.NoError(t, err)
		require.Equal(t, want, value)
	}
}

func TestIssuerStaticHeadersKeyUnavailableRefusesTheSave(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	suspendOrganizationKey(t, ctx, ti.conn, activeOrganizationID(t, ctx), orgencryption.UseCaseOAuthClientSecrets)
	payload := newIssuerPayload("idp-key-out")
	payload.StaticHeaders = map[string]string{"X-First": "synthetic"}

	_, err := ti.service.CreateRemoteSessionIssuer(ctx, payload)
	requireOopsCode(t, err, oops.CodeUnavailable)
	require.ErrorContains(t, err, "encryption key is unavailable")
	require.NotContains(t, err.Error(), "synthetic")

	// The refused save left nothing behind, so the slug is still free.
	payload.StaticHeaders = nil
	_, err = ti.service.CreateRemoteSessionIssuer(ctx, payload)
	require.NoError(t, err, "an issuer without headers needs no key")
}

func TestIssuerStaticHeadersKeyUnavailableSendsNothing(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	var requests atomic.Int64
	var origin string
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"issuer":%q,"authorization_endpoint":"%s/authorize","token_endpoint":"%s/token"}`, origin, origin, origin)
	}))
	t.Cleanup(upstream.Close)
	origin = upstream.URL
	payload := newIssuerPayload("refresh-key-out")
	payload.Issuer = origin
	payload.TokenEndpoint = new(origin + "/token")
	payload.RegistrationEndpoint = nil
	payload.JwksURI = nil
	payload.StaticHeaders = map[string]string{"X-First": "synthetic"}
	created, err := ti.service.CreateRemoteSessionIssuer(ctx, payload)
	require.NoError(t, err)
	_, err = ti.service.RefreshRemoteSessionIssuerMetadata(ctx, &gen.RefreshRemoteSessionIssuerMetadataPayload{ID: created.ID})
	require.NoError(t, err)

	suspendOrganizationKey(t, ctx, ti.conn, activeOrganizationID(t, ctx), orgencryption.UseCaseOAuthClientSecrets)
	requests.Store(0)
	_, err = ti.service.RefreshRemoteSessionIssuerMetadata(ctx, &gen.RefreshRemoteSessionIssuerMetadataPayload{ID: created.ID})
	requireOopsCode(t, err, oops.CodeUnavailable)
	require.Zero(t, requests.Load(), "a request is never sent without its headers")
}

func TestIssuerStaticHeadersThatNoLongerOpenAskForNewValues(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	payload := newIssuerPayload("idp-unreadable")
	created, err := ti.service.CreateRemoteSessionIssuer(ctx, payload)
	require.NoError(t, err)
	platformSealed, err := testenv.NewEncryptionClient(t).Encrypt([]byte("synthetic"))
	require.NoError(t, err)
	require.NoError(t, repo.New(ti.conn).InsertIssuerHeader(ctx, repo.InsertIssuerHeaderParams{
		RemoteSessionIssuerID: uuid.MustParse(created.ID), IssuerUrl: created.Issuer, Name: "X-First", ValueOrgEncrypted: platformSealed,
	}))

	_, err = ti.service.UpdateRemoteSessionIssuer(ctx, &gen.UpdateRemoteSessionIssuerPayload{ID: created.ID, StaticHeaders: map[string]string{"X-First": ""}})
	requireOopsCode(t, err, oops.CodeConflict)
	require.ErrorContains(t, err, "enter their values again")
	_, err = ti.service.UpdateRemoteSessionIssuer(ctx, &gen.UpdateRemoteSessionIssuerPayload{ID: created.ID, StaticHeaders: map[string]string{"X-First": "replacement"}})
	require.NoError(t, err, "new values replace the unreadable ones")
}
