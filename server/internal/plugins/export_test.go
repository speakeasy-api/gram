package plugins

import (
	"context"
	"testing"

	"github.com/google/uuid"
)

// VibeProviderSlugForTest is the vibe provider slug the gate checks for.
const VibeProviderSlugForTest = "vibe"

// SetReleasedHooksProvidersForTest overrides the pinned release's provider
// list for the duration of a test, so external test packages can exercise
// both sides of the vibe gate whatever the checked-in pin carries. Tests that
// call this must not run in parallel with other tests that read the list.
func SetReleasedHooksProvidersForTest(t *testing.T, providers []string) {
	t.Helper()
	prev := releasedHooksProviders
	releasedHooksProviders = providers
	t.Cleanup(func() { releasedHooksProviders = prev })
}

// SkillFilePathsForTest resolves the project's plugins the way a display read
// (display true) or a package build does and returns each skill's supporting
// file paths by skill name.
func (s *Service) SkillFilePathsForTest(ctx context.Context, projectID uuid.UUID, display bool) (map[string][]string, error) {
	addresses := requireAddresses
	if display {
		addresses = reportUnresolvedAddresses
	}
	infos, _, err := s.resolvePluginInfos(ctx, addresses, projectID)
	if err != nil {
		return nil, err
	}
	out := map[string][]string{}
	for _, info := range infos {
		for _, skill := range info.Skills {
			paths := []string{}
			for _, file := range skill.Files {
				paths = append(paths, file.Path)
			}
			out[skill.Name] = paths
		}
	}
	return out, nil
}
