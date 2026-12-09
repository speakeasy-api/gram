package main

import (
	"bytes"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/catalogauth"
)

func TestCatalogFields(t *testing.T) {
	t.Parallel()

	both := catalogauth.Discovery{SupportsDCR: true, SupportsCIMD: true, AuthSetup: "dcr", Status: "complete"}
	cimd := catalogauth.Discovery{SupportsDCR: false, SupportsCIMD: true, AuthSetup: "cimd", Status: "complete"}
	manual := catalogauth.Discovery{SupportsDCR: false, SupportsCIMD: false, AuthSetup: "manual", Status: "complete"}
	partial := catalogauth.Discovery{SupportsDCR: false, SupportsCIMD: false, AuthSetup: "unknown", Status: "partial"}

	tests := map[string]struct {
		results []catalogauth.Discovery
		want    map[string]any
	}{
		"dcr keeps the independent cimd flag": {[]catalogauth.Discovery{both}, map[string]any{"authSetup": "dcr", "authDiscoveryStatus": "complete", "supportsDcr": true, "supportsCimd": true}},
		"cimd only":                           {[]catalogauth.Discovery{cimd}, map[string]any{"authSetup": "cimd", "authDiscoveryStatus": "complete", "supportsCimd": true}},
		"manual writes no false flags":        {[]catalogauth.Discovery{manual}, map[string]any{"authSetup": "manual", "authDiscoveryStatus": "complete"}},
		"matching endpoints":                  {[]catalogauth.Discovery{cimd, cimd}, map[string]any{"authSetup": "cimd", "authDiscoveryStatus": "complete", "supportsCimd": true}},
		"partial is omitted":                  {[]catalogauth.Discovery{partial}, nil},
		"disagreeing endpoints are omitted":   {[]catalogauth.Discovery{both, manual}, nil},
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
	err := report(&stdout, &stderr, []string{"https://user:example-secret@mcp.example.test/mcp"}, []catalogauth.Discovery{catalogauth.Unknown()})
	require.ErrorIs(t, err, errOmit)
	require.Empty(t, stdout.String())
	require.Contains(t, stderr.String(), "remote 1 of 1: status=unavailable")
	require.NotContains(t, stderr.String(), "example-secret")

	stdout.Reset()
	stderr.Reset()
	manual := catalogauth.Discovery{SupportsDCR: false, SupportsCIMD: false, AuthSetup: "manual", Status: "complete"}
	require.NoError(t, report(&stdout, &stderr, []string{"https://mcp.example.test/mcp"}, []catalogauth.Discovery{manual}))
	require.JSONEq(t, `{"authSetup":"manual","authDiscoveryStatus":"complete"}`, stdout.String())
}
