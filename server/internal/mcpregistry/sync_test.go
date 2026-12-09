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
		got, err := carryForward(old, json.RawMessage(authored), true)
		require.NoError(t, err)
		require.JSONEq(t, string(old), string(got), authored)
	}
	// Without keepServerIcons the authored list wins.
	got, err := carryForward(old, json.RawMessage(`{"server":{"icons":[]}}`), false)
	require.NoError(t, err)
	require.JSONEq(t, `{"server":{"icons":[]}}`, string(got))
}
