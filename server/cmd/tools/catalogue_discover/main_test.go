package main

import (
	"bytes"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/oauth/issuers"
)

func TestCatalogFields(t *testing.T) {
	t.Parallel()

	both := issuers.OutboundClientSetup{SupportsDCR: true, SupportsCIMD: true, AuthSetup: "dcr", Status: "complete"}
	cimd := issuers.OutboundClientSetup{SupportsDCR: false, SupportsCIMD: true, AuthSetup: "cimd", Status: "complete"}
	manual := issuers.OutboundClientSetup{SupportsDCR: false, SupportsCIMD: false, AuthSetup: "manual", Status: "complete"}
	partial := issuers.OutboundClientSetup{SupportsDCR: false, SupportsCIMD: false, AuthSetup: "unknown", Status: "partial"}

	tests := map[string]struct {
		results []issuers.OutboundClientSetup
		want    map[string]any
	}{
		"dcr keeps the independent cimd flag": {[]issuers.OutboundClientSetup{both}, map[string]any{"authSetup": "dcr", "authDiscoveryStatus": "complete", "supportsDcr": true, "supportsCimd": true}},
		"cimd only":                           {[]issuers.OutboundClientSetup{cimd}, map[string]any{"authSetup": "cimd", "authDiscoveryStatus": "complete", "supportsCimd": true}},
		"manual writes no false flags":        {[]issuers.OutboundClientSetup{manual}, map[string]any{"authSetup": "manual", "authDiscoveryStatus": "complete"}},
		"matching endpoints":                  {[]issuers.OutboundClientSetup{cimd, cimd}, map[string]any{"authSetup": "cimd", "authDiscoveryStatus": "complete", "supportsCimd": true}},
		"partial is omitted":                  {[]issuers.OutboundClientSetup{partial}, nil},
		"disagreeing endpoints are omitted":   {[]issuers.OutboundClientSetup{both, manual}, nil},
		"no endpoints":                        {nil, nil},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got, err := catalogFields(tc.results)
			if tc.want == nil {
				require.ErrorIs(t, err, errOmit)
				return
			}
			require.NoError(t, err)
			require.Equal(t, tc.want, got)
		})
	}
}

func TestReportPrintsFieldsOnlyWhenComplete(t *testing.T) {
	t.Parallel()

	var stdout, stderr bytes.Buffer
	err := report(&stdout, &stderr, []string{"https://user:example-secret@mcp.example.test/mcp"}, []issuers.OutboundClientSetup{issuers.UnknownOutboundClientSetup()})
	require.ErrorIs(t, err, errOmit)
	require.Empty(t, stdout.String())
	require.Contains(t, stderr.String(), "remote 1 of 1: status=unavailable")
	require.NotContains(t, stderr.String(), "example-secret")

	stdout.Reset()
	stderr.Reset()
	manual := issuers.OutboundClientSetup{SupportsDCR: false, SupportsCIMD: false, AuthSetup: "manual", Status: "complete"}
	require.NoError(t, report(&stdout, &stderr, []string{"https://mcp.example.test/mcp"}, []issuers.OutboundClientSetup{manual}))
	require.JSONEq(t, `{"authSetup":"manual","authDiscoveryStatus":"complete"}`, stdout.String())
}
