package skilltree

import (
	"path"
	"strings"
)

// scriptsDir is the skill directory the Agent Skills specification reserves
// for executable code.
const scriptsDir = "scripts"

// IsScript reports whether a path relative to a skill directory is in its
// scripts/ directory. Every surface that writes a skill to a filesystem marks
// those files executable, whatever their extension.
func IsScript(p string) bool {
	return strings.HasPrefix(p, scriptsDir+"/")
}

// PackageLayout classifies the entries of one plugin package. A file belongs
// to a skill when it sits under a .../skills/<name>/ directory that holds the
// skill's SKILL.md, and the shallowest such directory is the skill's own.
// Judging by the manifest rather than by the first skills segment keeps a
// plugin directory named skills from being mistaken for the skills container,
// and keeps an example skills/<x>/scripts/ tree inside a skill's own files
// from being mistaken for another skill.
type PackageLayout struct {
	skillDirs map[string]bool
}

// NewPackageLayout reads the skill directories of a package from its complete
// set of entry paths.
func NewPackageLayout[V any](files map[string]V) PackageLayout {
	dirs := make(map[string]bool)
	for p := range files {
		dir, name := path.Split(p)
		if name != ManifestPath {
			continue
		}
		dir = strings.TrimSuffix(dir, "/")
		parent, _ := path.Split(dir)
		if path.Base(strings.TrimSuffix(parent, "/")) == "skills" {
			dirs[dir] = true
		}
	}
	return PackageLayout{skillDirs: dirs}
}

// skillPath returns the path of a package entry relative to the skill
// directory that carries it.
func (l PackageLayout) skillPath(p string) (string, bool) {
	segments := strings.Split(p, "/")
	for i, segment := range segments {
		if segment != "skills" || i+2 >= len(segments) {
			continue
		}
		if l.skillDirs[strings.Join(segments[:i+2], "/")] {
			return strings.Join(segments[i+2:], "/"), true
		}
	}
	return "", false
}

// IsScript reports whether a package entry is in the scripts/ directory of a
// skill the package carries, judged by the path relative to that skill.
func (l PackageLayout) IsScript(p string) bool {
	rel, ok := l.skillPath(p)
	return ok && IsScript(rel)
}

// IsSkillFile reports whether a package entry is a file of a skill the
// package carries rather than a file the generator wrote.
func (l PackageLayout) IsSkillFile(p string) bool {
	_, ok := l.skillPath(p)
	return ok
}

// IsExecutable reports whether a package entry is executable: a skill script,
// or a plugin shell script. The ZIP writer, the GitHub publisher and the local
// marketplace snapshot all use it, so every distribution surface marks the
// same files executable.
func (l PackageLayout) IsExecutable(p string) bool {
	return strings.HasSuffix(p, ".sh") || l.IsScript(p)
}
