package plugins

import (
	"errors"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/plugins/repo"
)

func TestRemoteServerURL(t *testing.T) {
	t.Parallel()
	vendor := pgtype.Text{String: "https://vendor.example/mcp", Valid: true}
	for _, tc := range []struct {
		name          string
		row           repo.ListPluginsWithMcpServersForProjectRow
		want          string
		wantUnproxied bool
		wantIssue     AddressIssue
	}{
		{name: "endpoint on the server URL", row: repo.ListPluginsWithMcpServersForProjectRow{EndpointSlug: "remote"}, want: "https://public.example/mcp/remote"},
		{name: "custom domain endpoint wins", row: repo.ListPluginsWithMcpServersForProjectRow{EndpointSlug: "remote", EndpointCustomDomain: pgtype.Text{String: "mcp.acme.example", Valid: true}}, want: "https://mcp.acme.example/mcp/remote"},
		{name: "unproxied URL is the vendor's", row: repo.ListPluginsWithMcpServersForProjectRow{EndpointSlug: "remote", UnproxiedUrl: vendor}, want: "https://vendor.example/mcp", wantUnproxied: true},
		{name: "unproxied server with unknown mode", row: repo.ListPluginsWithMcpServersForProjectRow{UnproxiedUrl: vendor, NetworkAccessMode: pgtype.Text{String: "future", Valid: true}}, wantUnproxied: true, wantIssue: AddressIssueUnknownNetworkMode},
		{name: "unproxied server cannot be private", row: repo.ListPluginsWithMcpServersForProjectRow{UnproxiedUrl: vendor, NetworkAccessMode: pgtype.Text{String: "private_only", Valid: true}}, wantUnproxied: true, wantIssue: AddressIssueUnproxiedRequiresPublicOnly},
		{name: "no endpoint fails closed", row: repo.ListPluginsWithMcpServersForProjectRow{}, wantIssue: AddressIssueNoPublicEndpoint},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, unproxied, err := remoteServerURL("https://public.example", tc.row)
			require.Equal(t, tc.wantUnproxied, unproxied)
			if tc.wantIssue != "" {
				issue, ok := addressIssue(err)
				require.True(t, ok)
				require.Equal(t, tc.wantIssue, issue)
				return
			}
			require.NoError(t, err)
			require.Equal(t, tc.want, got)
		})
	}
}

// The publish activity tells a tenant's address problem from an outage
// through the service's oops wrapping, so the sentinel must survive it.
func TestUnresolvedAddressMatchesSentinelThroughOops(t *testing.T) {
	t.Parallel()
	_, err := packageMCPURL(pgtype.Text{String: "private_only", Valid: true}, "https://public.example", "tools", "", "private")
	require.Error(t, err)
	wrapped := oops.E(oops.CodeFailedPrecondition, err, "Plugin packages can't include server %q in plugin %q.", "Server", "Default")
	require.ErrorIs(t, wrapped, ErrUnresolvedPluginServerAddress)
	require.NotErrorIs(t, oops.E(oops.CodeUnexpected, errors.New("outage"), "resolve"), ErrUnresolvedPluginServerAddress)
}

func TestPackageMCPURL(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name        string
		mode        pgtype.Text
		publicSlug  string
		privateDNS  string
		privateSlug string
		want        string
		wantIssue   AddressIssue
	}{
		{name: "legacy public", publicSlug: "tools", want: "https://public.example/mcp/tools"},
		{name: "dual prefers public", mode: pgtype.Text{String: "dual", Valid: true}, publicSlug: "tools", privateDNS: "tail.example", privateSlug: "private", want: "https://public.example/mcp/tools"},
		{name: "private selects pinned namespace", mode: pgtype.Text{String: "private_only", Valid: true}, publicSlug: "tools", privateDNS: "tail.example", privateSlug: "private", want: "https://tail.example/mcp/private"},
		{name: "missing private endpoint fails closed", mode: pgtype.Text{String: "private_only", Valid: true}, publicSlug: "tools", privateDNS: "tail.example", wantIssue: AddressIssueNoPrivateEndpoint},
		{name: "missing ingress DNS fails closed", mode: pgtype.Text{String: "private_only", Valid: true}, publicSlug: "tools", privateSlug: "private", wantIssue: AddressIssuePrivateNetworkNotSetUp},
		{name: "unknown mode fails closed", mode: pgtype.Text{String: "future", Valid: true}, publicSlug: "tools", wantIssue: AddressIssueUnknownNetworkMode},
		{name: "no public endpoint fails closed", wantIssue: AddressIssueNoPublicEndpoint},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := packageMCPURL(tc.mode, "https://public.example", tc.publicSlug, tc.privateDNS, tc.privateSlug)
			if tc.wantIssue != "" {
				require.Empty(t, got)
				issue, ok := addressIssue(err)
				require.True(t, ok)
				require.Equal(t, tc.wantIssue, issue)
				return
			}
			require.NoError(t, err)
			require.Equal(t, tc.want, got)
		})
	}
}
