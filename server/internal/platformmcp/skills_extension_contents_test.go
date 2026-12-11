package platformmcp

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/mcp/mcpskills"
)

// Every skill file read carries text or blob on the wire, including an empty
// text file, which the SDK would otherwise serialize with neither.
func TestSkillResourceContentsAlwaysCarriesContent(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name    string
		content []byte
		text    bool
		field   string
		want    string
	}{
		{"nonempty text", []byte("hello"), true, "text", "hello"},
		{"empty text", []byte{}, true, "blob", ""},
		{"empty text with nil bytes", nil, true, "blob", ""},
		{"nonempty binary", []byte{0xff}, false, "blob", "/w=="},
		{"empty binary", []byte{}, false, "blob", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			raw, err := json.Marshal(skillResourceContents(mcpskills.Resource{
				URI: "skill://x/y/z", Path: "z", MimeType: "text/plain", Content: tc.content, Text: tc.text,
			}))
			require.NoError(t, err)
			var fields map[string]any
			require.NoError(t, json.Unmarshal(raw, &fields))
			got, ok := fields[tc.field]
			require.True(t, ok, "%s must be present in %s", tc.field, raw)
			require.Equal(t, tc.want, got)
		})
	}
}
