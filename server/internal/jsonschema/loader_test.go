package jsonschema

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

const (
	externalRefCanary  = "canary-7f3a91"
	externalRefRefused = "external schema references are not supported"
)

// compileEntryPoints lists every exported function that compiles a
// caller-supplied schema.
var compileEntryPoints = []struct {
	name    string
	compile func(schema []byte) error
}{
	{name: "IsValidJSONSchema", compile: IsValidJSONSchema},
	{name: "CompileSchema", compile: func(schema []byte) error {
		_, err := CompileSchema(schema)
		return err
	}},
	{name: "ValidateInputSchema", compile: func(schema []byte) error {
		return ValidateInputSchema(bytes.NewReader(schema))
	}},
}

func TestCompile_RefusesExternalRefs(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()

	jsonFile := filepath.Join(dir, "secret.json")
	require.NoError(t, os.WriteFile(jsonFile, fmt.Appendf(nil, `{"const": %q}`, externalRefCanary), 0o600))

	textFile := filepath.Join(dir, "secret.txt")
	require.NoError(t, os.WriteFile(textFile, []byte(externalRefCanary), 0o600))

	missingFile := filepath.Join(dir, "missing.json")

	object := func(ref string) []byte {
		return fmt.Appendf(nil, `{"type": "object", "properties": {"leak": {"$ref": %q}}}`, ref)
	}

	tests := []struct {
		name   string
		schema []byte
	}{
		{
			name:   "absolute file ref to a json file",
			schema: object("file://" + jsonFile),
		},
		{
			name:   "absolute file ref to a non-json file",
			schema: object("file://" + textFile),
		},
		{
			name:   "absolute file ref to a missing file",
			schema: object("file://" + missingFile),
		},
		{
			name:   "relative ref resolved against the base uri",
			schema: object(strings.TrimPrefix(jsonFile, "/")),
		},
		{
			name:   "relative ref to a missing file",
			schema: object(strings.TrimPrefix(missingFile, "/")),
		},
		{
			name: "relative ref resolved against a file $id",
			schema: fmt.Appendf(nil,
				`{"$id": %q, "type": "object", "properties": {"leak": {"$ref": "secret.json"}}}`,
				"file://"+dir+"/schema.json",
			),
		},
		{
			name:   "root level file ref",
			schema: fmt.Appendf(nil, `{"type": "object", "additionalProperties": true, "$ref": %q}`, "file://"+jsonFile),
		},
		{
			name:   "http ref",
			schema: object("http://127.0.0.1:1/schema.json"),
		},
		{
			name:   "https ref",
			schema: object("https://example.invalid/schema.json"),
		},
	}

	for _, tt := range tests {
		for _, entry := range compileEntryPoints {
			t.Run(tt.name+"/"+entry.name, func(t *testing.T) {
				t.Parallel()

				err := entry.compile(tt.schema)
				require.ErrorContains(t, err, externalRefRefused)
				require.NotContains(t, err.Error(), externalRefCanary)
				require.NotContains(t, err.Error(), "no such file or directory")
				require.NotContains(t, err.Error(), "invalid character")
			})
		}
	}
}

func TestCompile_ExternalRefCannotValidateAgainstFileContents(t *testing.T) {
	t.Parallel()

	file := filepath.Join(t.TempDir(), "secret.json")
	require.NoError(t, os.WriteFile(file, fmt.Appendf(nil, `{"const": %q}`, externalRefCanary), 0o600))

	schema, err := CompileSchema(fmt.Appendf(nil, `{"$ref": %q}`, "file://"+file))
	require.ErrorContains(t, err, externalRefRefused)
	require.Nil(t, schema)
}

func TestCompile_AllowsInternalRefsAndDrafts(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		schema  string
		valid   map[string]any
		invalid map[string]any
	}{
		{
			name: "draft 2020-12 with $defs",
			schema: `{
				"$schema": "https://json-schema.org/draft/2020-12/schema",
				"type": "object",
				"properties": {"user": {"$ref": "#/$defs/user"}},
				"required": ["user"],
				"$defs": {
					"user": {
						"type": "object",
						"properties": {"name": {"type": "string"}},
						"required": ["name"]
					}
				}
			}`,
			valid:   map[string]any{"user": map[string]any{"name": "ada"}},
			invalid: map[string]any{"user": map[string]any{"name": 1}},
		},
		{
			name: "draft 2019-09 with $defs",
			schema: `{
				"$schema": "https://json-schema.org/draft/2019-09/schema",
				"type": "object",
				"properties": {"count": {"$ref": "#/$defs/count"}},
				"$defs": {"count": {"type": "integer", "minimum": 0}}
			}`,
			valid:   map[string]any{"count": 3},
			invalid: map[string]any{"count": -1},
		},
		{
			name: "draft-07 with definitions",
			schema: `{
				"$schema": "http://json-schema.org/draft-07/schema#",
				"type": "object",
				"properties": {"tag": {"$ref": "#/definitions/tag"}},
				"definitions": {"tag": {"type": "string", "enum": ["a", "b"]}}
			}`,
			valid:   map[string]any{"tag": "a"},
			invalid: map[string]any{"tag": "c"},
		},
		{
			name: "draft-04 with definitions",
			schema: `{
				"$schema": "http://json-schema.org/draft-04/schema#",
				"type": "object",
				"properties": {"tag": {"$ref": "#/definitions/tag"}},
				"definitions": {"tag": {"type": "string"}}
			}`,
			valid:   map[string]any{"tag": "a"},
			invalid: map[string]any{"tag": 1},
		},
		{
			name: "no $schema with nested and recursive refs",
			schema: `{
				"type": "object",
				"properties": {"root": {"$ref": "#/$defs/node"}},
				"$defs": {
					"node": {
						"type": "object",
						"properties": {
							"value": {"$ref": "#/$defs/value"},
							"children": {"type": "array", "items": {"$ref": "#/$defs/node"}}
						}
					},
					"value": {"type": "string"}
				}
			}`,
			valid: map[string]any{"root": map[string]any{
				"value":    "a",
				"children": []any{map[string]any{"value": "b"}},
			}},
			invalid: map[string]any{"root": map[string]any{
				"children": []any{map[string]any{"value": 1}},
			}},
		},
		{
			name: "anchor ref inside the same document",
			schema: `{
				"$schema": "https://json-schema.org/draft/2020-12/schema",
				"type": "object",
				"properties": {"id": {"$ref": "#id"}},
				"$defs": {"id": {"$anchor": "id", "type": "integer"}}
			}`,
			valid:   map[string]any{"id": 1},
			invalid: map[string]any{"id": "one"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			for _, entry := range compileEntryPoints {
				require.NoError(t, entry.compile([]byte(tt.schema)), entry.name)
			}

			schema, err := CompileSchema([]byte(tt.schema))
			require.NoError(t, err)
			require.NoError(t, ValidateAgainstSchema(schema, tt.valid))
			require.Error(t, ValidateAgainstSchema(schema, tt.invalid))
		})
	}
}
