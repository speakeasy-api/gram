package projects_test

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	goahttp "goa.design/goa/v3/http"

	gen "github.com/speakeasy-api/gram/server/gen/projects"
	"github.com/speakeasy-api/gram/server/internal/projects"
)

// The organization whitelist is a staff operation served by the admin API
// (admin.updateOrganization and the Admin MCP set_organization_whitelist tool),
// which records an audit event in the same transaction as the change. The
// projects service exposes no route that changes it.
func TestProjectsServiceHasNoOrganizationWhitelistMethod(t *testing.T) {
	t.Parallel()

	require.False(t, slices.Contains(gen.MethodNames[:], "setOrganizationWhitelist"))
}

func TestProjectsServiceDoesNotServeOrganizationWhitelistRoute(t *testing.T) {
	t.Parallel()

	_, ti := newTestProjectsService(t)
	mux := goahttp.NewMuxer()
	projects.Attach(mux, ti.service)

	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/rpc/projects.setOrganizationWhitelist", strings.NewReader(`{"organization_id":"org-target","whitelisted":true}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Gram-Key", "placeholder-key")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	require.Equal(t, http.StatusNotFound, rec.Code)
}
