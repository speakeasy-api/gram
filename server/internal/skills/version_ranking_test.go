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
