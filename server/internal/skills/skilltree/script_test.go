package skilltree_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/skills/skilltree"
)

func TestIsScript(t *testing.T) {
	t.Parallel()

	cases := []struct {
		path string
		want bool
	}{
		{path: "scripts/run.py", want: true},
		{path: "scripts/nested/run", want: true},
		{path: "references/scripts/run.py", want: false},
		{path: "scripts", want: false},
		{path: "scriptsx/run.py", want: false},
	}
	for _, tc := range cases {
		t.Run(tc.path, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, tc.want, skilltree.IsScript(tc.path))
		})
	}
}

// layout builds a package layout from entry paths, writing a SKILL.md for
// each listed skill directory.
func layout(skillDirs []string, paths ...string) skilltree.PackageLayout {
	files := map[string]struct{}{}
	for _, dir := range skillDirs {
		files[dir+"/SKILL.md"] = struct{}{}
	}
	for _, p := range paths {
		files[p] = struct{}{}
	}
	return skilltree.NewPackageLayout(files)
}

func TestPackageLayoutIsScript(t *testing.T) {
	t.Parallel()

	cases := []struct {
		dirs []string
		path string
		want bool
	}{
		{dirs: []string{"acme/skills/pdf"}, path: "acme/skills/pdf/scripts/run.py", want: true},
		{dirs: []string{"skills/pdf"}, path: "skills/pdf/scripts/nested/run", want: true},
		{dirs: []string{"acme/skills/pdf"}, path: "acme/skills/pdf/references/run.py", want: false},
		{dirs: []string{"acme/skills/pdf"}, path: "acme/skills/pdf/scripts", want: false},
		{dirs: []string{"acme/skills/pdf"}, path: "acme/skills/pdf/scriptsx/run.py", want: false},
		{dirs: []string{"acme/skills/pdf"}, path: "acme/skills/scripts/run.py", want: false},
		{dirs: []string{"acme/skills/pdf"}, path: "acme/hooks/pdf/scripts/run.py", want: false},
		{dirs: []string{"skills/pdf"}, path: "skills/pdf/references/examples/skills/demo/scripts/sample.txt", want: false},
		{dirs: []string{"skills/pdf", "skills/pdf/references/examples/skills/demo"}, path: "skills/pdf/references/examples/skills/demo/scripts/sample.txt", want: false},
		{dirs: []string{"skills/pdf"}, path: "skills/pdf/references/scripts/sample.txt", want: false},
		// A plugin directory named skills is not the skills container.
		{dirs: []string{"skills/skills/demo"}, path: "skills/skills/demo/scripts/run.py", want: true},
		{dirs: []string{"skills/skills/skills"}, path: "skills/skills/skills/scripts/run.py", want: true},
		// Without the manifest the directory is not a skill.
		{dirs: nil, path: "skills/pdf/scripts/run.py", want: false},
	}
	for _, tc := range cases {
		t.Run(tc.path, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, tc.want, layout(tc.dirs, tc.path).IsScript(tc.path))
		})
	}
}

func TestPackageEntryClassification(t *testing.T) {
	t.Parallel()

	l := layout([]string{"skills/pdf", "acme/skills/pdf", "skills/skills/demo"})
	cases := []struct {
		path       string
		executable bool
		skillFile  bool
	}{
		{path: "skills/pdf/scripts/run.py", executable: true, skillFile: true},
		{path: "acme/skills/pdf/references/speakeasy.json", executable: false, skillFile: true},
		{path: "hooks/install-helper.sh", executable: true, skillFile: false},
		{path: "acme/speakeasy.json", executable: false, skillFile: false},
		{path: "skills/pdf/references/examples/skills/demo/scripts/sample.txt", executable: false, skillFile: true},
		{path: "skills/skills/demo/scripts/run.py", executable: true, skillFile: true},
		{path: "skills/speakeasy.json", executable: false, skillFile: false},
	}
	for _, tc := range cases {
		t.Run(tc.path, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, tc.executable, l.IsExecutable(tc.path))
			require.Equal(t, tc.skillFile, l.IsSkillFile(tc.path))
		})
	}
}
