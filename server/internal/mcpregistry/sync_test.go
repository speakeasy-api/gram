package mcpregistry

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestRecordDriftDetectsMalformedContainers(t *testing.T) {
	t.Parallel()
	want := json.RawMessage(`{"server":{"name":"example.test/mcp"}}`)
	for _, meta := range []string{"null", "[]"} {
		old := json.RawMessage(`{"server":{"name":"example.test/mcp"},"_meta":` + meta + `}`)
		require.Contains(t, recordDrift(old, want), "_meta", meta)
	}
	require.Empty(t, recordDrift(want, want))
}

func TestRecordDriftMasksSubmittedKeys(t *testing.T) {
	t.Parallel()
	old := json.RawMessage(`{"server":{"name":"a","private-label":1,"other-label":2},"_meta":{"private.example/ns":{}},"private-top":true}`)
	updated := json.RawMessage(`{"server":{"name":"a","title":"T"}}`)
	drift := recordDrift(old, updated)
	require.ElementsMatch(t, []string{"server.<other>", "server.title", "_meta.<other>", "<other>"}, drift)
}

func TestCarryForwardKeepsServerIconsWhenAuthoredListIsEmpty(t *testing.T) {
	t.Parallel()
	old := json.RawMessage(`{"server":{"icons":[{"src":"https://example.test/icon.png"}]}}`)
	for _, authored := range []string{`{"server":{"icons":[]}}`, `{"server":{}}`} {
		got, err := carryForward(old, json.RawMessage(authored), true, CatalogIconClears{})
		require.NoError(t, err)
		require.JSONEq(t, string(old), string(got), authored)
	}
	// Without keepServerIcons the authored list wins.
	got, err := carryForward(old, json.RawMessage(`{"server":{"icons":[]}}`), false, CatalogIconClears{})
	require.NoError(t, err)
	require.JSONEq(t, `{"server":{"icons":[]}}`, string(got))
}

func TestCarryForwardClearsOnlySelectedCatalogIcons(t *testing.T) {
	t.Parallel()
	const icon = `{"src":"https://example.test/icon.svg","mimeType":"image/svg+xml","sizes":["any"]}`
	old := json.RawMessage(`{"server":{},"_meta":{"com.speakeasy.ai/icons":{"default":` + icon + `,"dark":` + icon + `}}}`)
	updated := json.RawMessage(`{"server":{},"_meta":{"other.example/data":{"n":9007199254740993}}}`)
	for _, tc := range []struct {
		name      string
		clear     CatalogIconClears
		wantLight bool
		wantDark  bool
	}{
		{"omitted", CatalogIconClears{}, true, true},
		{"light", CatalogIconClears{Light: true, Dark: false}, false, true},
		{"dark", CatalogIconClears{Light: false, Dark: true}, true, false},
		{"both", CatalogIconClears{Light: true, Dark: true}, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			data, err := carryForward(old, updated, false, tc.clear)
			require.NoError(t, err)
			got, err := ParseCatalogIcons(data)
			require.NoError(t, err)
			require.Equal(t, tc.wantLight, got.Default != nil)
			require.Equal(t, tc.wantDark, got.Dark != nil)
			require.Contains(t, string(data), `"n":9007199254740993`)
			if !tc.wantLight && !tc.wantDark {
				require.JSONEq(t, string(updated), string(data))
			}
		})
	}
}
