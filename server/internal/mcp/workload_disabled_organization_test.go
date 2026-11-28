package mcp_test

import (
	"net/http"
	"net/url"
	"testing"

	"github.com/stretchr/testify/require"

	adminrepo "github.com/speakeasy-api/gram/server/internal/admin/repo"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/orgstatus"
	"github.com/speakeasy-api/gram/server/internal/platformtools"
)

func disableWorkloadOrganization(t *testing.T, f workloadGrantFixture) {
	t.Helper()

	rows, err := adminrepo.New(f.ti.conn).AdminDisableOrganization(t.Context(), f.fx.orgID)
	require.NoError(t, err)
	require.Equal(t, int64(1), rows, "expected the organization to be disabled")
}

func enableWorkloadOrganization(t *testing.T, f workloadGrantFixture) {
	t.Helper()

	rows, err := adminrepo.New(f.ti.conn).AdminEnableOrganization(t.Context(), f.fx.orgID)
	require.NoError(t, err)
	require.Equal(t, int64(1), rows, "expected the organization to be enabled")
}

// requireDisabledOrganizationRefusal asserts that err is the refusal a valid
// token gets while its organization is disabled: forbidden, not a challenge to
// authenticate again.
func requireDisabledOrganizationRefusal(t *testing.T, err error) {
	t.Helper()

	var shareable *oops.ShareableError
	require.ErrorAs(t, err, &shareable, "an already-issued token must observe the disable on the next request")
	require.Equal(t, oops.CodeForbidden, shareable.Code)
	require.ErrorIs(t, err, orgstatus.ErrDisabled)
}

// An inference token issued before its organization was disabled is refused
// on the next request, and is admitted again once the organization is enabled.
func TestWorkloadInference_RefusesTokenOfDisabledOrganization(t *testing.T) {
	t.Parallel()

	f := newWorkloadGrantFixture(t)
	issuer := f.sharedIssuer(t)
	enableWorkloadInference(t, f)
	token := requireWorkloadInferenceToken(t, f, issuer)

	_, handled, err := f.ti.service.AuthorizeWorkloadInference(t.Context(), token)
	require.NoError(t, err)
	require.True(t, handled)

	disableWorkloadOrganization(t, f)

	_, handled, err = f.ti.service.AuthorizeWorkloadInference(t.Context(), token)
	require.True(t, handled)
	requireDisabledOrganizationRefusal(t, err)

	enableWorkloadOrganization(t, f)

	_, handled, err = f.ti.service.AuthorizeWorkloadInference(t.Context(), token)
	require.NoError(t, err)
	require.True(t, handled)
}

// A disabled organization's workload cannot exchange its assertion for a new
// inference token, and the refusal reads like any other bad assertion.
func TestWorkloadInference_RefusesExchangeForDisabledOrganization(t *testing.T) {
	t.Parallel()

	f := newWorkloadGrantFixture(t)
	issuer := f.sharedIssuer(t)
	enableWorkloadInference(t, f)
	disableWorkloadOrganization(t, f)

	requireWorkloadGrantRefused(t, exchangeWorkloadInference(t, f, f.assertion(t, issuer)))
	require.Empty(t, f.workloadSessions(t))

	enableWorkloadOrganization(t, f)

	requireWorkloadInferenceToken(t, f, issuer)
}

// A platform toolset token issued before its organization was disabled is
// refused on the next request, and is admitted again once the organization is
// enabled.
func TestPlatformWorkload_RefusesTokenOfDisabledOrganization(t *testing.T) {
	t.Parallel()

	f := newWorkloadGrantFixture(t)
	issuer := f.sharedIssuer(t)
	slug := platformtools.AssistantsPlatformToolsetSlug
	token := platformWorkloadToken(t, f, issuer, slug)

	_, err := servePlatformHTTP(t, f.ti, slug, toolsListBody(), token)
	require.NoError(t, err)

	disableWorkloadOrganization(t, f)

	_, err = servePlatformHTTP(t, f.ti, slug, toolsListBody(), token)
	requireDisabledOrganizationRefusal(t, err)

	enableWorkloadOrganization(t, f)

	w, err := servePlatformHTTP(t, f.ti, slug, toolsListBody(), token)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
}

// A disabled organization's workload cannot exchange its assertion for a new
// platform toolset token.
func TestPlatformWorkload_RefusesExchangeForDisabledOrganization(t *testing.T) {
	t.Parallel()

	f := newWorkloadGrantFixture(t)
	issuer := f.sharedIssuer(t)
	disableWorkloadOrganization(t, f)

	resource := platformtools.PlatformToolsetURL(f.ti.serverURL, platformtools.AssistantsPlatformToolsetSlug)
	w := sharedToken(t, t.Context(), f.ti, f.fx.target.UserSessionIssuerID.String(), url.Values{
		"grant_type": {workloadGrantJWTBearer}, "assertion": {f.assertion(t, issuer)},
		"resource": {resource}, "project_id": {f.fx.target.ProjectID.String()},
	})
	requireWorkloadGrantRefused(t, w)
	require.Empty(t, f.workloadSessions(t))
}
