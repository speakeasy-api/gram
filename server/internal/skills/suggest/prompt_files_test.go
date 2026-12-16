package suggest

import (
	"encoding/json"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/skills/repo"
	"github.com/speakeasy-api/gram/server/internal/skills/skilldiff"
	"github.com/speakeasy-api/gram/server/internal/skills/skillprompt"
	"github.com/speakeasy-api/gram/server/internal/skills/skilltree"
)

func TestBuildPromptDropsSupportingFilesBeforeFailingOnAnEscapedManifest(t *testing.T) {
	t.Parallel()

	// JSON escapes "<" to six bytes, so this manifest alone serializes close to
	// the prompt budget, and a reference that fits its own budget pushes the
	// payload over.
	manifest := "---\nname: escaped\n---\n\n" + strings.Repeat("<", 35000) + "\n"
	reference := strings.Repeat("r", 40*1024)
	prompt, shown, err := buildPrompt(DefaultConfig(), GenerateInput{
		OrganizationID: "unused", ProjectID: uuid.New(), SkillName: "escaped",
		Base:      repo.ResolveSkillSuggestionBaseRow{BaseContent: manifest},
		BaseFiles: []skilltree.File{{Path: "references/guide.md", Content: []byte(reference), ContentType: ""}},
		Feedback:  nil, Trend: trend{}, Transcripts: nil, ValidationError: "",
	})
	require.NoError(t, err, "a skill that fit before it had the reference still gets a prompt")
	require.LessOrEqual(t, utf8.RuneCount(prompt), maxPromptRunes)
	require.Empty(t, shown, "the dropped reference is not editable")

	var payload promptPayload
	require.NoError(t, json.Unmarshal(prompt, &payload))
	require.Empty(t, payload.SupportingFiles)
	require.Equal(t, []skillprompt.OmittedFile{{Path: "references/guide.md", Reason: skillprompt.OmitBudget}}, payload.OmittedFiles)
}

func TestBuildPromptReportsTheSupportingFilesItShows(t *testing.T) {
	t.Parallel()

	_, shown, err := buildPrompt(DefaultConfig(), GenerateInput{
		OrganizationID: "unused", ProjectID: uuid.New(), SkillName: "with-files",
		Base: repo.ResolveSkillSuggestionBaseRow{BaseContent: "---\nname: with-files\n---\n"},
		BaseFiles: []skilltree.File{
			{Path: "references/rollback.md", Content: []byte("Revert the deploy.\n"), ContentType: ""},
			{Path: "references/huge.md", Content: []byte(strings.Repeat("x", promptSupportingFilesBudgetBytes+1)), ContentType: ""},
		},
		Feedback: nil, Trend: trend{}, Transcripts: nil, ValidationError: "",
	})
	require.NoError(t, err)
	require.Equal(t, map[string]struct{}{"references/rollback.md": {}}, shown)
}

func TestResolveGenerationRefusesEditsToFilesNotShown(t *testing.T) {
	t.Parallel()

	const huge = "# Huge\n\nA unique passage.\n"
	base := repo.ResolveSkillSuggestionBaseRow{BaseContent: "---\nname: omitted\ndescription: Base.\n---\n"}
	tree := skilldiff.Tree{Manifest: base.BaseContent, Files: []skilltree.File{
		{Path: "references/huge.md", Content: []byte(huge), ContentType: ""},
	}}
	generation := Generation{
		Decision: DecisionPropose,
		Changes: []GeneratedChange{{
			Path: "references/huge.md", Find: "A unique passage.", Replace: "An edited passage.", Rationale: "r", Evidence: nil,
		}},
		Rationale:  "r",
		shownFiles: map[string]struct{}{},
	}

	_, _, err := resolveGeneration(base, tree, "omitted", generation)
	require.ErrorContains(t, err, `"references/huge.md" is not in supporting_files`)
}
