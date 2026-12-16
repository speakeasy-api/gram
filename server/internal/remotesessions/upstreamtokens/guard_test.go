package upstreamtokens_test

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// upstreamTokenQueriesPath is the only queries file allowed to store a token
// value, relative to this package.
const upstreamTokenQueriesPath = "../upstreamtoken_queries.sql"

// guardExemptFiles are queries files that write a column named like a stored
// token value but are not covered by this guard, relative to this package.
var guardExemptFiles = map[string]string{}

// tokenValues are the bare names of the values the use case holds. Each is
// stored as <value>_org_encrypted.
var tokenValues = []string{"access_token", "refresh_token", "identity_assertion", "upstream_subject", "nonce"}

var (
	// queryNamePattern matches an sqlc "-- name: <Name> :<kind>" line.
	queryNamePattern = regexp.MustCompile(`(?m)^--\s*name:\s*(\w+)`)

	// writePattern matches a statement that writes rows.
	writePattern = regexp.MustCompile(`(?is)\bUPDATE\s+[\w."]+(\s+(AS\s+)?\w+)?\s+SET\b|\bINSERT\s+INTO\b|\bDO\s+UPDATE\b`)

	// lineCommentPattern matches a SQL line comment.
	lineCommentPattern = regexp.MustCompile(`--[^\n]*`)

	// insertColumnsPattern matches an INSERT's column list.
	insertColumnsPattern = regexp.MustCompile(`(?is)\bINSERT\s+INTO\s+[\w."]+(?:\s+AS\s+\w+)?\s*\(([^)]*)\)`)
)

// setClauses returns the assignments of every SET list in a write statement:
// an UPDATE's SET and an upsert's DO UPDATE SET, split on top-level commas and
// ending at the first top-level WHERE, FROM or RETURNING.
func setClauses(statement string) []string {
	var assignments []string
	upper := strings.ToUpper(statement)
	for start := 0; ; {
		i := indexKeyword(upper, "SET", start)
		if i < 0 {
			return assignments
		}
		depth, caseDepth, from := 0, 0, i+len("SET")
		j := from
	scan:
		for ; j < len(statement); j++ {
			switch c := statement[j]; {
			case c == '(':
				depth++
			case c == ')':
				depth--
			case c == ',' && depth == 0 && caseDepth == 0:
				assignments = append(assignments, strings.TrimSpace(statement[from:j]))
				from = j + 1
			case isKeywordAt(upper, j, "CASE"):
				caseDepth++
			case isKeywordAt(upper, j, "END") && caseDepth > 0:
				caseDepth--
			case depth == 0 && caseDepth == 0 && (isKeywordAt(upper, j, "WHERE") || isKeywordAt(upper, j, "FROM") || isKeywordAt(upper, j, "RETURNING")):
				break scan
			}
		}
		assignments = append(assignments, strings.TrimSpace(statement[from:j]))
		start = j
	}
}

// indexKeyword returns the index of keyword as a whole word at or after start.
func indexKeyword(upper, keyword string, start int) int {
	for i := start; i+len(keyword) <= len(upper); i++ {
		if isKeywordAt(upper, i, keyword) {
			return i
		}
	}
	return -1
}

// isKeywordAt reports whether keyword appears as a whole word at i.
func isKeywordAt(upper string, i int, keyword string) bool {
	if !strings.HasPrefix(upper[i:], keyword) {
		return false
	}
	before := i == 0 || !isWordByte(upper[i-1])
	end := i + len(keyword)
	after := end >= len(upper) || !isWordByte(upper[end])
	return before && after
}

func isWordByte(c byte) bool {
	return c == '_' || c == '.' || (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9')
}

var (
	// assignmentPattern splits one SET assignment of a stored value.
	assignmentPattern = regexp.MustCompile(`(?is)^(?:\w+\.)?(\w+?)_org_encrypted\s*=\s*(.*)$`)

	// caseResultPattern matches each result of a CASE expression.
	caseResultPattern = regexp.MustCompile(`(?is)\b(?:THEN|ELSE)\s+(\S+)`)

	// targetTablePattern matches each table a write statement changes,
	// including the writes of its common table expressions.
	targetTablePattern = regexp.MustCompile(`(?is)\b(?:UPDATE|INSERT\s+INTO)\s+(\w+)`)
)

// tokenTables are the tables whose token values the use case holds. Other
// tables reuse the column names for values of other use cases.
var tokenTables = []string{"remote_sessions", "trusted_issuer_sessions", "remote_session_ema_credentials"}

// tokenWriteProblems reports how a write statement outside
// upstreamtoken_queries.sql writes a token value other than by erasing it:
// every assigned value must be set to NULL, or to a CASE whose results are
// NULL or the column itself. An INSERT never names a value.
func tokenWriteProblems(statement string) []string {
	var problems []string
	for _, assignment := range setClauses(statement) {
		match := assignmentPattern.FindStringSubmatch(assignment)
		if match == nil || !slices.Contains(tokenValues, strings.ToLower(match[1])) {
			continue
		}
		column := strings.ToLower(match[1]) + "_org_encrypted"
		if !erases(strings.TrimSpace(match[2]), column) {
			problems = append(problems, column+" is set to something other than NULL")
		}
	}
	for _, columns := range insertColumnsPattern.FindAllStringSubmatch(statement, -1) {
		for _, value := range tokenValues {
			if regexp.MustCompile(`(?i)\b` + value + `_org_encrypted\b`).MatchString(columns[1]) {
				problems = append(problems, value+" is inserted")
			}
		}
	}
	slices.Sort(problems)
	return problems
}

// writesTokenTable reports whether any write in statement changes a table
// whose token copies the use case holds.
func writesTokenTable(statement string) bool {
	for _, target := range targetTablePattern.FindAllStringSubmatch(statement, -1) {
		if slices.Contains(tokenTables, strings.ToLower(target[1])) {
			return true
		}
	}
	return false
}

// erases reports whether expression can only clear column.
func erases(expression, column string) bool {
	if strings.EqualFold(expression, "NULL") {
		return true
	}
	upper := strings.ToUpper(expression)
	if !strings.HasPrefix(upper, "CASE") || !strings.HasSuffix(upper, "END") {
		return false
	}
	for _, match := range caseResultPattern.FindAllStringSubmatch(expression, -1) {
		result := strings.ToLower(match[1])
		if i := strings.LastIndex(result, "."); i >= 0 {
			result = result[i+1:]
		}
		if result != "null" && result != column {
			return false
		}
	}
	return true
}

// TestOnlyUpstreamTokenQueriesStoreATokenValue keeps every write that stores a
// token value in upstreamtoken_queries.sql, behind Tokens, and every statement
// elsewhere to erasing values. A statement elsewhere could store a value that
// Tokens did not seal under the organization's key. Test fixtures, whose names
// contain Fixture, may plant values directly; production code never calls
// them.
func TestOnlyUpstreamTokenQueriesStoreATokenValue(t *testing.T) {
	t.Parallel()

	allowed, err := filepath.Abs(upstreamTokenQueriesPath)
	require.NoError(t, err)

	offenders := map[string][]string{}
	var fixtures []string
	err = filepath.WalkDir(serverRoot, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			return skipUnscannedDir(entry)
		}
		if !strings.HasSuffix(path, ".sql") {
			return nil
		}
		absolute, err := filepath.Abs(path)
		if err != nil {
			return fmt.Errorf("resolve %s: %w", path, err)
		}
		if _, skip := guardExemptFiles[filepath.ToSlash(path)]; skip || absolute == allowed {
			return nil
		}

		content, err := os.ReadFile(path)
		if err != nil {
			return fmt.Errorf("read %s: %w", path, err)
		}
		queries := string(content)
		locations := queryNamePattern.FindAllStringSubmatchIndex(queries, -1)
		for i, location := range locations {
			end := len(queries)
			if i+1 < len(locations) {
				end = locations[i+1][0]
			}
			name := queries[location[2]:location[3]]
			statement := lineCommentPattern.ReplaceAllString(queries[location[1]:end], "")
			if !writePattern.MatchString(statement) || !writesTokenTable(statement) {
				continue
			}
			problems := tokenWriteProblems(statement)
			switch {
			case len(problems) == 0:
			case strings.Contains(name, "Fixture"):
				fixtures = append(fixtures, name)
			default:
				offenders[path+": "+name] = problems
			}
		}
		return nil
	})
	require.NoError(t, err)
	require.Contains(t, fixtures, "UpsertRemoteSessionFixture", "the scan reaches the queries that plant token values")
	require.Empty(t, offenders, "these queries store a token value outside upstreamtoken_queries.sql; store tokens through upstreamtokens.Tokens")

	callers := fixtureCallers(t, fixtures)
	require.Empty(t, callers, "production code calls a fixture that plants token values directly; store tokens through upstreamtokens.Tokens instead")
}

// serverRoot is the server module, relative to this package. The scans cover
// every queries file in it, including the tools under cmd.
const serverRoot = "../../.."

// skipUnscannedDir skips generated code, migrations and dependencies.
func skipUnscannedDir(entry fs.DirEntry) error {
	switch entry.Name() {
	case "gen", "migrations", "node_modules", ".git":
		return filepath.SkipDir
	}
	return nil
}

// fixtureCallersOutsideTests are non-test Go packages that exist to support
// tests and may call the fixture queries that plant token values, relative to
// this package.
var fixtureCallersOutsideTests = []string{
	"../../oauthtest",
	"../../testenv",
}

// fixtureCallers returns the non-test Go files outside the generated repo
// packages and the test support packages that call any of fixtures.
func fixtureCallers(t *testing.T, fixtures []string) map[string][]string {
	t.Helper()

	exempt := make([]string, 0, len(fixtureCallersOutsideTests))
	for _, dir := range fixtureCallersOutsideTests {
		absolute, err := filepath.Abs(dir)
		require.NoError(t, err)
		exempt = append(exempt, absolute+string(filepath.Separator))
	}

	callers := map[string][]string{}
	err := filepath.WalkDir(serverRoot, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			return skipUnscannedDir(entry)
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") || filepath.Base(filepath.Dir(path)) == "repo" {
			return nil
		}
		absolute, err := filepath.Abs(path)
		if err != nil {
			return fmt.Errorf("resolve %s: %w", path, err)
		}
		for _, dir := range exempt {
			if strings.HasPrefix(absolute, dir) {
				return nil
			}
		}
		content, err := os.ReadFile(path)
		if err != nil {
			return fmt.Errorf("read %s: %w", path, err)
		}
		for _, name := range fixtures {
			if strings.Contains(string(content), "."+name+"(") {
				callers[path] = append(callers[path], name)
			}
		}
		return nil
	})
	require.NoError(t, err)

	return callers
}

func TestTokenWriteProblems(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		statement string
		want      []string
	}{
		{
			name:      "erases a value",
			statement: "UPDATE remote_sessions SET refresh_token_org_encrypted = NULL, updated_at = now() WHERE id = $1",
			want:      nil,
		},
		{
			name:      "erases a value conditionally",
			statement: "UPDATE trusted_issuer_sessions AS s SET nonce_org_encrypted = CASE WHEN x THEN NULL ELSE s.nonce_org_encrypted END WHERE s.id = $1",
			want:      nil,
		},
		{
			name:      "stores a value",
			statement: "UPDATE remote_sessions SET access_token_org_encrypted = @access WHERE id = $1",
			want:      []string{"access_token_org_encrypted is set to something other than NULL"},
		},
		{
			name:      "conditionally stores a value",
			statement: "UPDATE remote_sessions AS s SET refresh_token_org_encrypted = CASE WHEN x THEN @refresh ELSE s.refresh_token_org_encrypted END WHERE s.id = $1",
			want:      []string{"refresh_token_org_encrypted is set to something other than NULL"},
		},
		{
			name:      "copies another column into a value",
			statement: "UPDATE remote_sessions AS s SET access_token_org_encrypted = s.refresh_token_org_encrypted WHERE s.id = $1",
			want:      []string{"access_token_org_encrypted is set to something other than NULL"},
		},
		{
			name:      "inserts a value",
			statement: "INSERT INTO remote_session_ema_credentials (subject_urn, access_token_org_encrypted) VALUES ($1, $2)",
			want:      []string{"access_token is inserted"},
		},
		{
			name:      "compares a value without writing it",
			statement: "UPDATE remote_sessions AS s SET refresh_expires_at = $1 WHERE s.id = $2 AND s.refresh_token_org_encrypted = $3",
			want:      nil,
		},
		{
			name:      "stores another use case's value",
			statement: "UPDATE remote_session_clients SET client_secret_org_encrypted = @secret WHERE id = $1",
			want:      nil,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			require.Equal(t, tc.want, tokenWriteProblems(tc.statement))
		})
	}
}

// storedReadPattern matches Go code reading the text or presence of a stored
// token value directly.
var storedReadPattern = regexp.MustCompile(`\b(?:AccessToken|RefreshToken|IdentityAssertion|UpstreamSubject|Nonce)OrgEncrypted\.(?:String|Valid)\b`)

// TestProductionCodeNeverReadsAStoredTokenValue keeps production code from
// deciding anything from a stored token's column directly. Whether a value is
// set is Has, which treats an empty ciphertext as no value, and its plaintext
// is Open under the organization's key. Code passes the column to Stored and
// leaves the rest to Tokens.
func TestProductionCodeNeverReadsAStoredTokenValue(t *testing.T) {
	t.Parallel()

	self, err := filepath.Abs(".")
	require.NoError(t, err)

	offenders := map[string][]string{}
	err = filepath.WalkDir(serverRoot, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			switch entry.Name() {
			case "repo", "testrepo":
				return filepath.SkipDir
			}
			return skipUnscannedDir(entry)
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		absolute, err := filepath.Abs(path)
		if err != nil {
			return fmt.Errorf("resolve %s: %w", path, err)
		}
		if filepath.Dir(absolute) == self {
			return nil
		}
		content, err := os.ReadFile(path)
		if err != nil {
			return fmt.Errorf("read %s: %w", path, err)
		}
		if matches := storedReadPattern.FindAllString(string(content), -1); len(matches) > 0 {
			offenders[path] = matches
		}
		return nil
	})
	require.NoError(t, err)
	require.True(t, storedReadPattern.MatchString("if sess.RefreshTokenOrgEncrypted.Valid {"), "the pattern matches a direct read of a stored value")
	require.Empty(t, offenders, "this code reads a stored token directly; use upstreamtokens.Has or Tokens.Open")
}
