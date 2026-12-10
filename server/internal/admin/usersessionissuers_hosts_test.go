package admin_test

import (
	"net/url"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/admin"
	"github.com/speakeasy-api/gram/server/internal/mcp"
	"github.com/speakeasy-api/gram/server/internal/partition"
	"github.com/speakeasy-api/gram/server/internal/usersessions/authserver"
)

// Each table entry is what `gram start` builds from that deployment's
// GRAM_SERVER_URL and GRAM_AUTHENTICATION_HOST_URL (gram-infra
// values-prod-us.yaml), so consolidation previews derive the same issuer URLs
// the server serves.
func TestConsolidationHostsMatchServerHosts(t *testing.T) {
	t.Parallel()

	platformHosts := map[string]string{"app.example.com": "https://app.example.com"}
	serverURL, err := url.Parse("https://ai.speakeasy.com")
	require.NoError(t, err)
	authenticationHost, err := mcp.NewAuthenticationHost("https://id.speakeasy.com", serverURL, "prod")
	require.NoError(t, err)
	want := authserver.Hosts{ServerURL: serverURL.String(), AuthenticationHostBaseURL: authenticationHost.BaseURL(), PlatformHosts: platformHosts}

	got, err := admin.ConsolidationHosts("prod", partition.US, platformHosts)
	require.NoError(t, err)
	require.Equal(t, want, got)
}

func TestConsolidationHostsRefuseOtherDeployments(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name        string
		environment string
		partition   partition.Partition
	}{
		{name: "local", environment: "local", partition: partition.US},
		{name: "dev", environment: "dev", partition: partition.US},
		{name: "prod eu", environment: "prod", partition: partition.EU},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			_, err := admin.ConsolidationHosts(tc.environment, tc.partition, nil)
			require.ErrorContains(t, err, "only available in prod")
		})
	}
}
