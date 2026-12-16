package skilldiff_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/skills/skilldiff"
	"github.com/speakeasy-api/gram/server/internal/skills/skilltree"
)

func TestSupportingFileDiffsPreserveTheFinalNewlineExactly(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name, base, proposed string
	}{
		{name: "replacement in an unterminated file", base: "intro\nold", proposed: "intro\nnew"},
		{name: "adds the final newline", base: "intro\nold", proposed: "intro\nold\n"},
		{name: "removes the final newline", base: "intro\nold\n", proposed: "intro\nold"},
		{name: "terminated file", base: "intro\nold\n", proposed: "intro\nnew\n"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			diff, err := skilldiff.UnifiedFile("references/guide.md", tc.base, tc.proposed)
			require.NoError(t, err)
			require.NotEmpty(t, diff, "a newline-only edit is still a change")

			applied, err := skilldiff.ApplyFile("references/guide.md", tc.base, diff)
			require.NoError(t, err)
			require.Equal(t, tc.proposed, applied)

			// The per-file splitter keeps the marker with its file.
			files, err := skilldiff.Split(diff)
			require.NoError(t, err)
			require.Equal(t, []skilldiff.FileDiff{{Path: "references/guide.md", Diff: diff}}, files)

			tree := skilldiff.Tree{Manifest: "", Files: []skilltree.File{
				{Path: "references/guide.md", Content: []byte(tc.base), ContentType: ""},
			}}
			next, err := tree.ApplyChange("references/guide.md", diff)
			require.NoError(t, err)
			got, err := next.Text("references/guide.md")
			require.NoError(t, err)
			require.Equal(t, tc.proposed, got)
		})
	}
}

func TestSkillMDDiffsStayNormalized(t *testing.T) {
	t.Parallel()

	diff, err := skilldiff.UnifiedFile(skilltree.ManifestPath, "body", "body\n")
	require.NoError(t, err)
	require.Empty(t, diff, "SKILL.md treats a missing final newline as no change")

	applied, err := skilldiff.ApplyFile(skilltree.ManifestPath, "a\nold", "--- a/SKILL.md\n+++ b/SKILL.md\n@@ -2 +2 @@\n-old\n+new\n")
	require.NoError(t, err)
	require.Equal(t, "a\nnew\n", applied)
}

func TestUnterminatedHunkOutputOnlyAppliesAtTheEndOfTheFile(t *testing.T) {
	t.Parallel()

	patch, err := skilldiff.UnifiedFile("references/guide.md", "last\n", "last")
	require.NoError(t, err)

	tests := []struct {
		name, base, want string
		conflict         bool
	}{
		{name: "match only at the end", base: "last\n", want: "last", conflict: false},
		{name: "no match", base: "other\n", want: "", conflict: true},
		{name: "match only inside the file", base: "last\nextra\n", want: "", conflict: true},
		{name: "interior match closer than the end", base: "last\nextra\nlast\n", want: "last\nextra\nlast", conflict: false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got, err := skilldiff.ApplyFile("references/guide.md", tc.base, patch)
			if tc.conflict {
				require.ErrorIs(t, err, skilldiff.ErrConflict)
				return
			}
			require.NoError(t, err)
			require.Equal(t, tc.want, got)
		})
	}
}
