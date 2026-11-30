package orgprovision_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	orgid "github.com/speakeasy-api/gram/server/internal/organizations/id"
	"github.com/speakeasy-api/gram/server/internal/organizations/orgprovision"
)

func TestMirrorStartsDisabled(t *testing.T) {
	t.Parallel()

	const workosOrgID = "org_01MIRROR"

	require.False(t, orgprovision.MirrorStartsDisabled("", workosOrgID), "external_id not written yet")
	require.False(t, orgprovision.MirrorStartsDisabled(orgid.FromWorkOSID(workosOrgID), workosOrgID), "Speakeasy-derived external_id")
	require.True(t, orgprovision.MirrorStartsDisabled("8f8b3f8e-4b0c-4c7e-9a52-6f2d0f6c1e11", workosOrgID), "external_id set by another application")
	require.True(t, orgprovision.MirrorStartsDisabled(orgid.FromWorkOSID("org_01OTHER"), workosOrgID), "derived from a different WorkOS organization")
}
