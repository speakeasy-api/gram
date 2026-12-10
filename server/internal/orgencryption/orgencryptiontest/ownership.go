package orgencryptiontest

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

// ColumnOwnership names the one sqlc queries file allowed to write a table's
// copy columns. Keeping every write in one file keeps it behind the use
// case's writer and CopyStore, where both copies change together under the
// transition fence.
type ColumnOwnership struct {
	// Root is the directory every sqlc queries file to check lives under.
	Root string

	// Owner is the queries file allowed to write the columns.
	Owner string

	// Table is the table whose columns Owner owns. A statement only counts
	// when it names Table, because other tables can share column names.
	Table string

	// Columns are the bare names of the copy columns.
	Columns []string

	// Exempt maps the names of queries outside Owner that may write the
	// columns to the reason they may.
	Exempt map[string]string
}

// OwnedWriteViolations returns "<path>: <query>" for each query in a
// queries file under o.Root other than o.Owner, not named in o.Exempt, that
// writes rows and names both o.Table and one of o.Columns.
func OwnedWriteViolations(o ColumnOwnership) ([]string, error) {
	root, err := filepath.Abs(o.Root)
	if err != nil {
		return nil, fmt.Errorf("resolve %s: %w", o.Root, err)
	}
	owner, err := filepath.Abs(o.Owner)
	if err != nil {
		return nil, fmt.Errorf("resolve %s: %w", o.Owner, err)
	}
	ownerRel, err := filepath.Rel(root, owner)
	if err != nil {
		return nil, fmt.Errorf("locate %s under %s: %w", o.Owner, o.Root, err)
	}

	table := regexp.MustCompile(`(?i)\b` + regexp.QuoteMeta(o.Table) + `\b`)
	columns := make([]*regexp.Regexp, 0, len(o.Columns))
	for _, column := range o.Columns {
		columns = append(columns, regexp.MustCompile(`(?i)\b`+regexp.QuoteMeta(column)+`\b`))
	}

	tree := os.DirFS(root)
	var offenders []string
	err = fs.WalkDir(tree, ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || !strings.HasSuffix(path, ".sql") || filepath.FromSlash(path) == ownerRel {
			return nil
		}

		contents, err := fs.ReadFile(tree, path)
		if err != nil {
			return fmt.Errorf("read %s: %w", path, err)
		}

		for name, raw := range queries(string(contents)) {
			if _, exempt := o.Exempt[name]; exempt {
				continue
			}
			statement := lineCommentPattern.ReplaceAllString(raw, "")
			// Any mention of a column in a write counts, even one only read in
			// a predicate or RETURNING: telling those apart needs a SQL parser,
			// and a false alarm fails loudly where a missed write would not.
			// Name a query in Exempt when it only reads the columns.
			if !writePattern.MatchString(statement) || !table.MatchString(statement) {
				continue
			}
			for _, column := range columns {
				if column.MatchString(statement) {
					offenders = append(offenders, filepath.Join(o.Root, filepath.FromSlash(path))+": "+name)
					break
				}
			}
		}

		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("scan queries under %s: %w", o.Root, err)
	}

	return offenders, nil
}

// RequireOwnedWrites fails t when OwnedWriteViolations finds any query
// outside o.Owner writing the owned columns.
func RequireOwnedWrites(t *testing.T, o ColumnOwnership) {
	t.Helper()

	offenders, err := OwnedWriteViolations(o)
	require.NoError(t, err)
	require.Empty(t, offenders, "only %s may write %s.%s", o.Owner, o.Table, strings.Join(o.Columns, ", "))
}
