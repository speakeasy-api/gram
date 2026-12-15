package skills_test

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// promotionOrderPattern matches an ORDER BY that sorts skill versions by
// effective promotion time.
var promotionOrderPattern = regexp.MustCompile(`ORDER BY[^;]*?COALESCE\(\s*(\w+)\.promoted_at,\s*(\w+)\.created_at\s*\)\s+DESC`)

// rankedOrderPattern matches the shared current-version ranking: authored
// versions first, then effective promotion time.
var rankedOrderPattern = regexp.MustCompile(`ORDER BY\s+(?:\w+\.id,\s*)?\(\s*\w+\.origin IS DISTINCT FROM 'captured'\s*\)\s+DESC,\s*COALESCE\(\s*(\w+)\.promoted_at,\s*(\w+)\.created_at\s*\)\s+DESC`)

// TestSkillVersionOrderingsRankAuthoredFirst keeps every query that picks a
// skill's current version on the same ranking as GetLatestValidSkillVersion.
func TestSkillVersionOrderingsRankAuthoredFirst(t *testing.T) {
	t.Parallel()

	root := ".."
	checked := 0
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() || !strings.HasSuffix(path, ".sql") {
			return nil
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return fmt.Errorf("read %s: %w", path, err)
		}
		for line := range strings.SplitSeq(string(raw), "\n") {
			trimmed := strings.TrimSpace(line)
			if strings.HasPrefix(trimmed, "--") || !promotionOrderPattern.MatchString(trimmed) {
				continue
			}
			checked++
			require.Regexp(t, rankedOrderPattern, trimmed,
				"%s: skill version ordering must rank authored versions above captured ones like GetLatestValidSkillVersion", path)
		}
		return nil
	})
	require.NoError(t, err)
	require.Positive(t, checked, "expected to find skill version orderings under server/internal")
}

// distributionResolverNames lists resolvers that serve skill content without
// honouring a distribution pin or reporting has_valid_version.
var distributionResolverNames = map[string]bool{
	"GetLatestValidSkillVersion": true,
	"ResolveAssistantTurnSkills": true,
}

var queryNamePattern = regexp.MustCompile(`(?m)^-- name: (\w+)`)

// TestSkillDistributionResolversExcludeCapturedVersionsOfAuthoredSkills keeps
// every query that resolves a distributable skill version on the rule in
// GetLatestValidSkillVersion: a skill with any authored version never resolves
// to a captured one.
func TestSkillDistributionResolversExcludeCapturedVersionsOfAuthoredSkills(t *testing.T) {
	t.Parallel()

	checked := 0
	err := filepath.WalkDir("..", func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() || !strings.HasSuffix(path, ".sql") {
			return nil
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return fmt.Errorf("read %s: %w", path, err)
		}
		src := string(raw)
		starts := queryNamePattern.FindAllStringSubmatchIndex(src, -1)
		for i, m := range starts {
			end := len(src)
			if i+1 < len(starts) {
				end = starts[i+1][0]
			}
			name := src[m[2]:m[3]]
			block := src[m[0]:end]
			validFilters := strings.Count(block, "sv.spec_valid IS TRUE")
			if validFilters == 0 {
				continue
			}
			if !distributionResolverNames[name] && !strings.Contains(block, "pinned_version_id") && !strings.Contains(block, "has_valid_version") {
				continue
			}
			checked++
			require.Equal(t, validFilters, strings.Count(block, "FROM skill_versions authored"),
				"%s %s: every spec-valid version filter must exclude captured versions of skills with an authored version", path, name)
		}
		return nil
	})
	require.NoError(t, err)
	require.Positive(t, checked, "expected to find skill distribution resolvers under server/internal")
}
