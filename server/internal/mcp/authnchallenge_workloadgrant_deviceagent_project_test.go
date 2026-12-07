package mcp_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/auth/deviceagenttoken"
	"github.com/speakeasy-api/gram/server/internal/oauthtest"
	projectsrepo "github.com/speakeasy-api/gram/server/internal/projects/repo"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/testenv/testrepo"
)

// projectTierWorkload trusts the fixture's issuer URL in the fixture's project
// alone, admits subject there, and assigns the fixture's agent to it. It
// returns the project's slug and the project-tier issuer's ID.
func (f deviceAgentGrantFixture) projectTierWorkload(t *testing.T, subject string) (string, uuid.UUID) {
	t.Helper()

	project, err := projectsrepo.New(f.ti.conn).GetProjectByID(t.Context(), f.fx.target.ProjectID)
	require.NoError(t, err)

	fixtures := testrepo.New(f.ti.conn)
	projectTier := uuid.NullUUID{UUID: f.fx.target.ProjectID, Valid: true}
	issuerID, err := fixtures.CreateWorkloadIssuerFixture(f.ctx, testrepo.CreateWorkloadIssuerFixtureParams{
		OrganizationID: f.fx.orgID,
		ProjectID:      projectTier,
		Name:           "project-issuer",
		Issuer:         f.issuer.OAuth21URL,
		JwksUri:        oauthtest.DiscoverWorkloadJWKSURI(t, f.issuer),
	})
	require.NoError(t, err)
	require.NoError(t, fixtures.CreateWorkloadIdentityAdmissionFixture(f.ctx, testrepo.CreateWorkloadIdentityAdmissionFixtureParams{
		OrganizationID:   f.fx.orgID,
		ProjectID:        projectTier,
		WorkloadIssuerID: issuerID,
		Subject:          subject,
	}))
	assignAgentToWorkload(t, f.ctx, f.ti, f.fx.orgID, issuerID, subject, f.agentID)
	return project.Slug, issuerID
}

// exchangeDeviceAgentForProject posts assertion to the organization's
// device-agent token endpoint, naming project.
func (f deviceAgentGrantFixture) exchangeDeviceAgentForProject(t *testing.T, project, assertion string) *httptest.ResponseRecorder {
	t.Helper()

	form := url.Values{}
	form.Set("grant_type", workloadGrantJWTBearer)
	form.Set("assertion", assertion)
	form.Set("project", project)
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, deviceagenttoken.TokenPath(f.fx.orgID), strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	routeCtx := chi.NewRouteContext()
	routeCtx.URLParams.Add(deviceagenttoken.TokenPathOrganizationParam, f.fx.orgID)
	req = req.WithContext(context.WithValue(req.Context(), chi.RouteCtxKey, routeCtx))
	w := httptest.NewRecorder()
	require.NoError(t, f.ti.service.HandleDeviceAgentToken(w, req))
	return w
}

// A workload admitted only in a project is refused when the request names no
// project, and receives a token when it names that project.
func TestDeviceAgentToken_ProjectTierWorkloadNeedsItsProject(t *testing.T) {
	t.Parallel()

	f := newDeviceAgentGrantFixture(t)
	f.subject = "repo:acme/project-only:ref:refs/heads/main"
	slug, issuerID := f.projectTierWorkload(t, f.subject)

	requireWorkloadGrantRefused(t, f.exchangeDeviceAgent(t, f.assertion(t, f.tokenURL)))
	requireDeviceAgentToken(t, f.exchangeDeviceAgentForProject(t, slug, f.assertion(t, f.tokenURL)), f.fx.orgID, issuerID, f.subject)
}

// Naming a project still admits a workload the organization trusts.
func TestDeviceAgentToken_ProjectFallsBackToOrganizationTrust(t *testing.T) {
	t.Parallel()

	f := newDeviceAgentGrantFixture(t)
	project, err := projectsrepo.New(f.ti.conn).GetProjectByID(t.Context(), f.fx.target.ProjectID)
	require.NoError(t, err)
	requireDeviceAgentToken(t, f.exchangeDeviceAgentForProject(t, project.Slug, f.assertion(t, f.tokenURL)), f.fx.orgID, f.issuerID, f.subject)
}

// A project the organization does not have reads like any other refusal.
func TestDeviceAgentToken_UnknownProjectRefused(t *testing.T) {
	t.Parallel()

	f := newDeviceAgentGrantFixture(t)
	requireWorkloadGrantRefused(t, f.exchangeDeviceAgentForProject(t, "no-such-project", f.assertion(t, f.tokenURL)))
	requireWorkloadGrantRefused(t, f.exchangeDeviceAgentForProject(t, "bad/slug", f.assertion(t, f.tokenURL)))
	requireWorkloadGrantRefused(t, f.exchangeDeviceAgentForProject(t, "nul\x00slug", f.assertion(t, f.tokenURL)))
	requireWorkloadGrantRefused(t, f.exchangeDeviceAgentForProject(t, "bad\xffutf8", f.assertion(t, f.tokenURL)))
}

func TestDeviceAgentToken_DeletedProjectRefused(t *testing.T) {
	t.Parallel()

	f := newDeviceAgentGrantFixture(t)
	f.subject = "repo:acme/project-only:ref:refs/heads/main"
	slug, _ := f.projectTierWorkload(t, f.subject)
	_, err := projectsrepo.New(f.ti.conn).DeleteProject(t.Context(), f.fx.target.ProjectID)
	require.NoError(t, err)
	requireWorkloadGrantRefused(t, f.exchangeDeviceAgentForProject(t, slug, f.assertion(t, f.tokenURL)))
}

// afterSlugLookup runs once, on another connection, after the handler's
// project slug lookup returns and before its token transaction begins.
type afterSlugLookup struct {
	once  sync.Once
	run   func(context.Context) error
	fired bool
	err   error
}

func (*afterSlugLookup) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	return context.WithValue(ctx, afterSlugLookupKey{}, data.SQL)
}

func (a *afterSlugLookup) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	sql, _ := ctx.Value(afterSlugLookupKey{}).(string)
	if data.Err != nil || data.CommandTag.RowsAffected() != 1 || a.run == nil || !strings.Contains(sql, "-- name: GetProjectBySlug ") {
		return
	}
	a.once.Do(func() { a.fired, a.err = true, a.run(ctx) })
}

type afterSlugLookupKey struct{}

// A project deleted after its slug resolved is refused by the token
// transaction's live-project lock, not the earlier lookup.
func TestDeviceAgentToken_ProjectDeletedAfterSlugLookupRefused(t *testing.T) {
	t.Parallel()

	hook := &afterSlugLookup{}
	f := deviceAgentGrantFixtureWithPool(t, func(config *pgxpool.Config) {
		config.ConnConfig.Tracer = hook
	})
	f.subject = "repo:acme/project-only:ref:refs/heads/main"
	slug, _ := f.projectTierWorkload(t, f.subject)
	hook.run = func(ctx context.Context) error {
		if _, err := projectsrepo.New(f.ti.conn).DeleteProject(ctx, f.fx.target.ProjectID); err != nil {
			return fmt.Errorf("delete project: %w", err)
		}
		return nil
	}

	w := f.exchangeDeviceAgentForProject(t, slug, f.assertion(t, f.tokenURL))
	require.True(t, hook.fired, "the project was not deleted between the slug lookup and the token transaction")
	require.NoError(t, hook.err)
	requireWorkloadGrantRefused(t, w)
}

func deviceAgentGrantFixtureWithPool(t *testing.T, configurePool func(*pgxpool.Config)) deviceAgentGrantFixture {
	t.Helper()

	f := newWorkloadGrantFixtureWithPool(t, testenv.NewLogger(t), "https://speakeasy.example.test", configurePool)
	return deviceAgentGrantFixture{
		workloadGrantFixture: f,
		tokenURL:             deviceagenttoken.TokenURL(f.ti.serverURL.String(), f.fx.orgID),
	}
}
