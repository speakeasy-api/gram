package skills

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/skills/skilldiff"
	"github.com/speakeasy-api/gram/server/internal/skills/skilltree"
)

// A patch whose result the new version's declared charset cannot hold no
// longer applies: replay drops it and leaves the tree for the next patch,
// rather than failing the upload.
func TestReplayDiffDropsChangesTheDeclaredCharsetCannotHold(t *testing.T) {
	t.Parallel()

	tree := skilldiff.Tree{
		Manifest: "---\nname: replay\ndescription: Replays.\n---\n\nBody.\n",
		Files: []skilltree.File{
			{Path: "references/query.sql", Content: []byte("SELECT 1;\n"), ContentType: "application/sql; charset=us-ascii"},
		},
	}
	diff, err := skilldiff.UnifiedFile("references/query.sql", "SELECT 1;\n", "SELECT 'é';\n")
	require.NoError(t, err)

	replayed, next, err := replayDiff(tree, "references/query.sql", diff)
	require.NoError(t, err)
	require.Empty(t, replayed, "the change is dropped")
	require.Equal(t, tree, next, "the tree is left for the next patch")

	ascii, err := skilldiff.UnifiedFile("references/query.sql", "SELECT 1;\n", "SELECT 2;\n")
	require.NoError(t, err)
	replayed, next, err = replayDiff(tree, "references/query.sql", ascii)
	require.NoError(t, err)
	require.NotEmpty(t, replayed)
	require.Equal(t, "SELECT 2;\n", string(next.Files[0].Content))
}
