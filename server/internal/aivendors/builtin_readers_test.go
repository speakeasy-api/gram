package aivendors_test

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

const (
	aivendorsImportPath     = "github.com/speakeasy-api/gram/server/internal/aivendors"
	aivendorstestImportPath = aivendorsImportPath + "/aivendorstest"
)

// builtInAccessors read the compiled catalog. Runtime code reads the served
// snapshot, which falls back to the compiled catalog only when the database
// catalog is empty or rejected.
var builtInAccessors = []string{"CompiledSnapshot", "Products", "CIMDDocuments"}

// builtInReaders are the non-test files allowed to read the compiled catalog,
// relative to server/, with why.
var builtInReaders = map[string]string{
	"internal/aivendors/aivendorstest/aivendorstest.go": "test fixture store",
	"internal/admin/aicatalogedit.go":                   "reserves the compiled product ids, which aliases and families are keyed on",
	"internal/aivendors/cimdcandidates/backfill.go":     "startup seeds run in parallel, so the backfill can run before the catalog seed and must not record built-in URLs",
}

// The check is syntactic: it misses a compiled snapshot passed in from an
// allowed file, a method value stored in a variable, and reads through
// reflection. It catches the direct calls new code would make.
func TestOnlyAllowedFilesReadTheBuiltInCatalog(t *testing.T) {
	t.Parallel()

	root, err := filepath.Abs(filepath.Join("..", ".."))
	require.NoError(t, err)

	var readers []string
	err = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if name := d.Name(); name == "gen" || name == "testdata" || name == "node_modules" || strings.HasPrefix(name, ".") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		file, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.SkipObjectResolution)
		if err != nil {
			return fmt.Errorf("parse %s: %w", path, err)
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return fmt.Errorf("relative path of %s: %w", path, err)
		}
		rel = filepath.ToSlash(rel)
		if importName(file, aivendorstestImportPath) != "" {
			return fmt.Errorf("%s imports aivendorstest outside a test", rel)
		}
		name := importName(file, aivendorsImportPath)
		if name == "" {
			return nil
		}
		if name == "." {
			return fmt.Errorf("%s dot-imports aivendors", rel)
		}
		ast.Inspect(file, func(n ast.Node) bool {
			sel, ok := n.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			if pkg, ok := sel.X.(*ast.Ident); ok && pkg.Name == name && slices.Contains(builtInAccessors, sel.Sel.Name) {
				readers = append(readers, rel)
				return false
			}
			return true
		})
		return nil
	})
	require.NoError(t, err)

	for _, reader := range readers {
		_, allowed := builtInReaders[reader]
		require.True(t, allowed, "%s reads the built-in AI catalog; read the served snapshot instead", reader)
	}
	for reader := range builtInReaders {
		require.Contains(t, readers, reader, "%s no longer reads the built-in AI catalog; drop it from builtInReaders", reader)
	}
}

// importName is the name file refers to importPath by, or "" when it does not import it.
func importName(file *ast.File, importPath string) string {
	for _, spec := range file.Imports {
		path, err := strconv.Unquote(spec.Path.Value)
		if err != nil || path != importPath {
			continue
		}
		if spec.Name != nil {
			return spec.Name.Name
		}
		return filepath.Base(importPath)
	}
	return ""
}
