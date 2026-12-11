package gram

import "time"

var (
	GitSHA                    = "dev"
	AssistantRuntimeImageHash = "dev"

	// BuildCommitTime is the build commit's committer time in RFC 3339,
	// stamped by the build. Empty in unstamped builds such as `go run`.
	BuildCommitTime = ""
)

func shortGitSHA() string {
	if len(GitSHA) >= 8 {
		return GitSHA[:8]
	}
	return GitSHA
}

// catalogueGeneration orders MCP catalogue syncs: a build from a later
// commit has a later generation, and every process from one build shares
// it. Unstamped builds get the zero time, the lowest generation, so they can
// never override a stamped build's catalogue; they still sync over each
// other and over an empty registry.
func catalogueGeneration(stamped string) (time.Time, bool) {
	t, err := time.Parse(time.RFC3339, stamped)
	if err != nil {
		return time.Time{}, false
	}
	return t, true
}

// catalogueSeedVersion keys the catalogue seed's workflow by build as well as
// content. A stale run completes as a skip, so a later build that restores
// the same content must still get a run of its own.
func catalogueSeedVersion(contentVersion string, generation time.Time) string {
	return contentVersion + "-" + generation.UTC().Format("20060102T150405Z")
}
