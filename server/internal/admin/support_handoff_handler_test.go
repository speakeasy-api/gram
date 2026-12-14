package admin

import (
	"context"
	"errors"
	"github.com/google/uuid"
	projectsRepo "github.com/speakeasy-api/gram/server/internal/projects/repo"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	goahttp "goa.design/goa/v3/http"

	"github.com/speakeasy-api/gram/server/internal/constants"
)

type fakeSupportHandoffIssuer struct {
	token          string
	organizationID string
	err            error
}

func (f *fakeSupportHandoffIssuer) Issue(_ context.Context, organizationID string) (string, error) {
	f.organizationID = organizationID
	if f.err != nil {
		return "", f.err
	}
	return f.token, nil
}

func TestOpenOrganizationInDashboard_HTTPContract(t *testing.T) {
	t.Parallel()

	t.Run("requires a valid admin session", func(t *testing.T) {
		t.Parallel()

		svc := newTestSessionService(t, newTestOIDCClient(t, userinfoOK("sub-unauthorized", "operator@example.com")))
		rec := callOpenOrganization(t, svc, "target-org", "", "", "")
		require.Equal(t, http.StatusUnauthorized, rec.Code)
	})

	t.Run("issues a target-bound handoff to the runtime dashboard origin", func(t *testing.T) {
		t.Parallel()

		svc, sessionID, issuer := newOpenOrganizationService(t)
		seedOrg(t, t.Context(), svc.db, orgFixture{id: "target-org", name: "Target Organization", slug: "target-slug"})

		rec := callOpenOrganization(t, svc, "target-org", sessionID, "", "")
		require.Equal(t, http.StatusSeeOther, rec.Code)
		require.Equal(t, "no-store", rec.Header().Get("Cache-Control"))
		require.Equal(t, "target-org", issuer.organizationID)

		destination, err := url.Parse(rec.Header().Get("Location"))
		require.NoError(t, err)
		require.Equal(t, "https://dashboard.example.com", destination.Scheme+"://"+destination.Host)
		require.Equal(t, "/rpc/auth.login", destination.Path)
		require.Equal(t, "opaque-token", destination.Query().Get("support_handoff"))
		require.Equal(t, "/target-slug", destination.Query().Get("redirect"))
	})

	t.Run("opens a project of the organization, with a problem when one is named", func(t *testing.T) {
		t.Parallel()

		svc, sessionID, issuer := newOpenOrganizationService(t)
		seedOrg(t, t.Context(), svc.db, orgFixture{id: "target-org", name: "Target Organization", slug: "target-slug"})
		project := seedProject(t, t.Context(), svc.db, "target-org", "target-project")
		key := "0123456789abcdef0123456789abcdef"

		for target, want := range map[[2]string]string{
			{project.String(), key}: "/target-slug/projects/target-project?problem=" + key,
			{project.String(), ""}:  "/target-slug/projects/target-project",
		} {
			rec := callOpenOrganization(t, svc, "target-org", sessionID, target[0], target[1])
			require.Equal(t, http.StatusSeeOther, rec.Code)
			destination, err := url.Parse(rec.Header().Get("Location"))
			require.NoError(t, err)
			require.Equal(t, want, destination.Query().Get("redirect"))
		}
		require.Equal(t, "target-org", issuer.organizationID)
	})

	t.Run("refuses a project of another organization or a deleted one, before issuing", func(t *testing.T) {
		t.Parallel()

		svc, sessionID, issuer := newOpenOrganizationService(t)
		seedOrg(t, t.Context(), svc.db, orgFixture{id: "target-org", name: "Target Organization", slug: "target-slug"})
		seedOrg(t, t.Context(), svc.db, orgFixture{id: "other-org", name: "Other Organization", slug: "other-slug"})
		other := seedProject(t, t.Context(), svc.db, "other-org", "other-project")
		deleted := seedProject(t, t.Context(), svc.db, "target-org", "deleted-project")
		_, err := projectsRepo.New(svc.db).DeleteProject(t.Context(), deleted)
		require.NoError(t, err)

		for _, project := range []uuid.UUID{other, deleted, uuid.New()} {
			rec := callOpenOrganization(t, svc, "target-org", sessionID, project.String(), "")
			require.Equal(t, http.StatusNotFound, rec.Code)
		}
		require.Empty(t, issuer.organizationID)
	})

	t.Run("refuses a malformed project or problem key, before issuing", func(t *testing.T) {
		t.Parallel()

		svc, sessionID, issuer := newOpenOrganizationService(t)
		seedOrg(t, t.Context(), svc.db, orgFixture{id: "target-org", name: "Target Organization", slug: "target-slug"})
		project := seedProject(t, t.Context(), svc.db, "target-org", "target-project").String()

		for _, target := range [][2]string{
			{project, "%2e%2e%2fother"},
			{project, "../../other-slug"},
			{project, "0123456789abcdef/0123456789abcde"},
			{project, "0123456789abcdef%2f0123456789ab"},
			{project, "0123456789abcdef0123456789abcdef0"},
			{project, "0123456789ABCDEF0123456789ABCDEF"},
			{project, "0123456789abcdeg0123456789abcdef"},
			{project, "one_person"},
			{"not-a-uuid", ""},
			{"", "0123456789abcdef0123456789abcdef"},
		} {
			rec := callOpenOrganization(t, svc, "target-org", sessionID, target[0], target[1])
			require.Equal(t, http.StatusBadRequest, rec.Code, target)
		}
		require.Empty(t, issuer.organizationID)
	})

	t.Run("rejects empty required organization input at the transport boundary", func(t *testing.T) {
		t.Parallel()

		svc, sessionID, issuer := newOpenOrganizationService(t)
		rec := callOpenOrganization(t, svc, "", sessionID, "", "")
		require.Equal(t, http.StatusBadRequest, rec.Code)
		require.Empty(t, issuer.organizationID)
	})

	t.Run("rejects missing and disabled organizations before issuing", func(t *testing.T) {
		t.Parallel()

		disabledAt := time.Now().UTC()
		svc, sessionID, issuer := newOpenOrganizationService(t)
		seedOrg(t, t.Context(), svc.db, orgFixture{id: "disabled-org", name: "Disabled Organization", slug: "disabled-slug", disabledAt: &disabledAt})

		for _, organizationID := range []string{"missing-org", "disabled-org"} {
			rec := callOpenOrganization(t, svc, organizationID, sessionID, "", "")
			require.Equal(t, http.StatusNotFound, rec.Code)
		}
		require.Empty(t, issuer.organizationID)
	})

	t.Run("fails closed when issuance fails", func(t *testing.T) {
		t.Parallel()

		svc, sessionID, issuer := newOpenOrganizationService(t)
		seedOrg(t, t.Context(), svc.db, orgFixture{id: "target-org", name: "Target Organization", slug: "target-slug"})
		issuer.err = errors.New("issuer unavailable")

		rec := callOpenOrganization(t, svc, "target-org", sessionID, "", "")
		require.Equal(t, http.StatusInternalServerError, rec.Code)
		require.Empty(t, rec.Header().Get("Location"))
	})
}

func newOpenOrganizationService(t *testing.T) (*Service, string, *fakeSupportHandoffIssuer) {
	t.Helper()

	ctx := t.Context()
	svc := newTestSessionService(t, newTestOIDCClient(t, userinfoOK("sub-support", "operator@example.com")))
	conn, err := infra.CloneTestDatabase(t, "adminsupporthandoff")
	require.NoError(t, err)
	svc.db = conn
	svc.dashboardURL = &url.URL{Scheme: "https", Host: "dashboard.example.com", Path: "/ignored", RawQuery: "ignored=true"}
	issuer := &fakeSupportHandoffIssuer{token: "opaque-token"}
	svc.supportHandoffIssuer = issuer

	sessionID, err := svc.sessions.Store(ctx, StoreParams{
		Email:        "operator@example.com",
		Name:         "Test Operator",
		OIDCSubject:  "sub-support",
		HD:           testAdminHD,
		AccessToken:  "access-token",
		RefreshToken: "refresh-token",
		ExpiresAt:    time.Now().Add(time.Hour),
	})
	require.NoError(t, err)
	return svc, sessionID, issuer
}

func callOpenOrganization(t *testing.T, svc *Service, organizationID, sessionID, projectID, problemKey string) *httptest.ResponseRecorder {
	t.Helper()

	query := url.Values{"organization_id": {organizationID}}
	if projectID != "" {
		query.Set("project_id", projectID)
	}
	if problemKey != "" {
		query.Set("connection_problem_key", problemKey)
	}
	req := httptest.NewRequest(http.MethodPost, "/admin/organization.open-dashboard?"+query.Encode(), nil)
	if sessionID != "" {
		req.AddCookie(&http.Cookie{Name: constants.AdminSessionCookie, Value: sessionID})
	}
	mux := goahttp.NewMuxer()
	Attach(mux, svc)
	rec := httptest.NewRecorder()
	SessionMiddleware(mux).ServeHTTP(rec, req)
	return rec
}
