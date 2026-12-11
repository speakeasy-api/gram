package marketplace

import (
	"bytes"
	"compress/zlib"
	"encoding/hex"
	"io"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// The local snapshot marks the same entries executable as the GitHub
// publisher: real skill scripts and plugin shell scripts, not a scripts/
// lookalike inside a skill's references.
func TestLocalGitSnapshotMarksPackageExecutables(t *testing.T) {
	t.Parallel()

	snapshot, err := buildLocalGitSnapshot(map[string][]byte{
		"acme/skills/pdf/SKILL.md":                                         []byte("---\n---\n"),
		"acme/skills/pdf/scripts/run.py":                                   []byte("print(1)\n"),
		"skills/skills/demo/SKILL.md":                                      []byte("---\n---\n"),
		"skills/skills/demo/scripts/run.py":                                []byte("print(1)\n"),
		"acme/skills/pdf/references/examples/skills/demo/scripts/note.txt": []byte("note\n"),
		"acme/hooks/run.sh":                                                []byte("echo\n"),
		"acme/README.md":                                                   []byte("# readme\n"),
	})
	require.NoError(t, err)

	modes := map[string]string{}
	var walk func(oid, prefix string)
	walk = func(oid, prefix string) {
		body := localObjectBody(t, snapshot.objects[oid], "tree")
		for len(body) > 0 {
			header, rest, ok := bytes.Cut(body, []byte{0})
			require.True(t, ok)
			mode, name, _ := strings.Cut(string(header), " ")
			child := hex.EncodeToString(rest[:20])
			body = rest[20:]
			full := name
			if prefix != "" {
				full = prefix + "/" + name
			}
			if mode == "40000" {
				walk(child, full)
				continue
			}
			modes[full] = mode
		}
	}
	commit := localObjectBody(t, snapshot.objects[snapshot.commit], "commit")
	treeLine, _, _ := strings.Cut(string(commit), "\n")
	walk(strings.TrimPrefix(treeLine, "tree "), "")

	require.Equal(t, map[string]string{
		"acme/skills/pdf/SKILL.md":                                         "100644",
		"acme/skills/pdf/scripts/run.py":                                   "100755",
		"skills/skills/demo/SKILL.md":                                      "100644",
		"skills/skills/demo/scripts/run.py":                                "100755",
		"acme/skills/pdf/references/examples/skills/demo/scripts/note.txt": "100644",
		"acme/hooks/run.sh":                                                "100755",
		"acme/README.md":                                                   "100644",
	}, modes)
}

func localObjectBody(t *testing.T, stored []byte, kind string) []byte {
	t.Helper()
	require.NotNil(t, stored)
	raw := stored
	if r, err := zlib.NewReader(bytes.NewReader(stored)); err == nil {
		raw, err = io.ReadAll(r)
		require.NoError(t, err)
	}
	header, body, ok := bytes.Cut(raw, []byte{0})
	require.True(t, ok)
	require.True(t, strings.HasPrefix(string(header), kind+" "))
	return body
}
