package demoseed

import (
	"go/ast"
	"go/parser"
	"go/token"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestSeedOnboardingPrioritizesDistribution(t *testing.T) {
	t.Parallel()

	sql := readFile(t, "queries/01_org.sql")
	_, insert, ok := strings.Cut(sql, "-- name: OrgInsertSetupTasks :exec")
	require.True(t, ok)
	insert, _, _ = strings.Cut(insert, ";")
	rows := regexp.MustCompile(`(?s)\(@org_id::text, '([^']+)', '([^']+)', (.*?)\)(?:,|$)`).FindAllStringSubmatch(insert, -1)
	require.Len(t, rows, 13)

	visible := []string{}
	statuses := map[string]string{}
	assignments := map[string]string{}
	for _, row := range rows {
		statuses[row[1]] = row[2]
		assignments[row[1]] = row[3]
		if strings.HasSuffix(strings.TrimSpace(row[3]), "NULL") {
			visible = append(visible, row[1])
		} else {
			require.True(t, strings.HasSuffix(row[3], "now()"), "hidden selections must retain explicit visibility: %s", row[1])
		}
	}
	require.Equal(t, []string{
		"identity-provider", "anthropic-admin-controls",
		"cursor-admin-controls", "distribute-servers", "claude-mcp-distribution", "platform-mcp", "configure-policies",
	}, visible)
	require.Equal(t, "done", statuses["configure-policies"])
	require.Equal(t, "done", statuses["claude-mcp-distribution"])
	for _, key := range []string{"anthropic-admin-controls", "instrument-agents"} {
		require.Equal(t, "in_progress", statuses[key])
		require.Contains(t, assignments[key], "@instrument_assignee::text")
	}
	require.Equal(t, "awaiting_support", statuses["additional-agent-config"])
	require.Contains(t, assignments["additional-agent-config"], "@support_assignee_email::text")
}

// An omitted default-visible card still appears in the projected wizard. Keep
// every default-visible card explicit so the seed's visibility counts stay true.
func TestSeedOnboardingAccountsForDefaultVisibleCards(t *testing.T) {
	t.Parallel()

	sql := readFile(t, "queries/01_org.sql")
	_, insert, ok := strings.Cut(sql, "-- name: OrgInsertSetupTasks :exec")
	require.True(t, ok)
	insert, _, _ = strings.Cut(insert, ";")

	catalog, err := parser.ParseFile(token.NewFileSet(), "../organizations/setup_tasks.go", nil, 0)
	require.NoError(t, err)
	checked := 0
	ast.Inspect(catalog, func(node ast.Node) bool {
		decl, ok := node.(*ast.ValueSpec)
		if !ok || len(decl.Names) != 1 || decl.Names[0].Name != "setupTaskCatalog" {
			return true
		}
		cards, ok := decl.Values[0].(*ast.CompositeLit)
		require.True(t, ok)
		for _, element := range cards.Elts {
			card, ok := element.(*ast.CompositeLit)
			require.True(t, ok)
			key := ""
			hidden := false
			for _, field := range card.Elts {
				field, ok := field.(*ast.KeyValueExpr)
				require.True(t, ok)
				fieldKey, ok := field.Key.(*ast.Ident)
				require.True(t, ok)
				switch fieldKey.Name {
				case "Key":
					value, ok := field.Value.(*ast.BasicLit)
					require.True(t, ok)
					key, err = strconv.Unquote(value.Value)
					require.NoError(t, err)
				case "HiddenByDefault":
					value, ok := field.Value.(*ast.Ident)
					require.True(t, ok)
					hidden = value.Name == "true"
				}
			}
			if !hidden {
				if key == "claude-plugin-registration" {
					key = "claude-mcp-distribution"
				}
				require.Contains(t, insert, "'"+key+"'", "default-visible card needs an explicit seed selection")
				checked++
			}
		}
		return false
	})
	require.Positive(t, checked, "must inspect the live setup task catalog")
}
