package platformmcp

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
)

// A tool file entry must name exactly one byte source. A path alone could
// silently empty a populated file, and an explicitly empty field alongside
// the other is still ambiguous; one explicitly empty field is a zero-byte
// file.
func TestSkillFileInputsRequireExactlyOneByteSource(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name    string
		raw     string
		want    error
		content []byte
	}{
		{name: "path only", raw: `{"path":"references/a.md"}`, want: ErrSkillFileContentMissing},
		{name: "empty text next to base64", raw: `{"path":"references/a.md","content":"","content_base64":"YQ=="}`, want: ErrSkillFileContentAmbiguous},
		{name: "empty base64 next to text", raw: `{"path":"references/a.md","content":"a","content_base64":""}`, want: ErrSkillFileContentAmbiguous},
		{name: "explicit empty text", raw: `{"path":"references/a.md","content":""}`, content: []byte{}},
		{name: "explicit empty base64", raw: `{"path":"references/a.md","content_base64":""}`, content: []byte{}},
		{name: "text", raw: `{"path":"references/a.md","content":"hi"}`, content: []byte("hi")},
		{name: "base64", raw: `{"path":"assets/a.bin","content_base64":"YQ=="}`, content: []byte("a")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var file SkillFileToolInput
			require.NoError(t, json.Unmarshal([]byte(tc.raw), &file))
			inputs, err := skillFileInputs([]SkillFileToolInput{file})
			if tc.want != nil {
				require.ErrorIs(t, err, tc.want)
				return
			}
			require.NoError(t, err)
			require.Len(t, inputs, 1)
			require.Equal(t, tc.content, inputs[0].Content)
		})
	}
}
