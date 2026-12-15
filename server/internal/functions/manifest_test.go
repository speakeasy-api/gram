package functions

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/stretchr/testify/require"
)

func TestValidateManifestToolV0_NameUsesMCPToolNamePattern(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		tool    ManifestToolV0
		wantErr bool
	}{
		{
			name: "valid camelCase name",
			tool: ManifestToolV0{
				Name:        "getAccessibleResources",
				Description: "Get accessible resources",
				InputSchema: nil,
				Variables:   nil,
				AuthInput:   nil,
				Annotations: nil,
				Tags:        nil,
				Meta:        nil,
			},
			wantErr: false,
		},
		{
			name: "valid dotted name",
			tool: ManifestToolV0{
				Name:        "admin.tools.list",
				Description: "List admin tools",
				InputSchema: nil,
				Variables:   nil,
				AuthInput:   nil,
				Annotations: nil,
				Tags:        nil,
				Meta:        nil,
			},
			wantErr: false,
		},
		{
			name: "invalid slash name",
			tool: ManifestToolV0{
				Name:        "admin/tools/list",
				Description: "List admin tools",
				InputSchema: nil,
				Variables:   nil,
				AuthInput:   nil,
				Annotations: nil,
				Tags:        nil,
				Meta:        nil,
			},
			wantErr: true,
		},
		{
			name: "invalid space name",
			tool: ManifestToolV0{
				Name:        "admin tools list",
				Description: "List admin tools",
				InputSchema: nil,
				Variables:   nil,
				AuthInput:   nil,
				Annotations: nil,
				Tags:        nil,
				Meta:        nil,
			},
			wantErr: true,
		},
		{
			name: "invalid comma name",
			tool: ManifestToolV0{
				Name:        "admin,tools,list",
				Description: "List admin tools",
				InputSchema: nil,
				Variables:   nil,
				AuthInput:   nil,
				Annotations: nil,
				Tags:        nil,
				Meta:        nil,
			},
			wantErr: true,
		},
		{
			name: "invalid long name",
			tool: ManifestToolV0{
				Name:        strings.Repeat("a", 129),
				Description: "List admin tools",
				InputSchema: nil,
				Variables:   nil,
				AuthInput:   nil,
				Annotations: nil,
				Tags:        nil,
				Meta:        nil,
			},
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			err := validateManifestToolV0(tt.tool)
			if tt.wantErr {
				require.Error(t, err)
				return
			}

			require.NoError(t, err)
		})
	}
}

func TestValidateManifestToolV0_TagsWithinLimit(t *testing.T) {
	t.Parallel()

	tool := ManifestToolV0{
		Name:        "tagged_tool",
		Description: "A tool with tags",
		InputSchema: nil,
		Variables:   nil,
		AuthInput:   nil,
		Annotations: nil,
		Tags:        []string{"alpha", "beta", "gamma"},
		Meta:        nil,
	}

	require.NoError(t, validateManifestToolV0(tool))
}

func TestValidateManifestToolV0_TagsAtLimit(t *testing.T) {
	t.Parallel()

	tags := make([]string, 40)
	for i := range tags {
		tags[i] = "tag"
	}

	tool := ManifestToolV0{
		Name:        "tagged_tool",
		Description: "A tool with the max tags",
		InputSchema: nil,
		Variables:   nil,
		AuthInput:   nil,
		Annotations: nil,
		Tags:        tags,
		Meta:        nil,
	}

	require.NoError(t, validateManifestToolV0(tool))
}

func TestValidateManifestToolV0_TagsExceedLimit(t *testing.T) {
	t.Parallel()

	tags := make([]string, 41)
	for i := range tags {
		tags[i] = "tag"
	}

	tool := ManifestToolV0{
		Name:        "tagged_tool",
		Description: "A tool with too many tags",
		InputSchema: nil,
		Variables:   nil,
		AuthInput:   nil,
		Annotations: nil,
		Tags:        tags,
		Meta:        nil,
	}

	err := validateManifestToolV0(tool)
	require.Error(t, err)
	require.Contains(t, err.Error(), "maximum of 40")
}

func TestManifestToolV0_UnmarshalTags(t *testing.T) {
	t.Parallel()

	raw := []byte(`{
		"name": "tagged_tool",
		"description": "with tags",
		"inputSchema": null,
		"variables": null,
		"tags": ["alpha", "beta"],
		"meta": null
	}`)

	var tool ManifestToolV0
	require.NoError(t, json.Unmarshal(raw, &tool))
	require.Equal(t, []string{"alpha", "beta"}, tool.Tags)
}

func TestManifestToolV0_UnmarshalMissingTagsIsNil(t *testing.T) {
	t.Parallel()

	raw := []byte(`{
		"name": "untagged_tool",
		"description": "no tags",
		"inputSchema": null,
		"variables": null,
		"meta": null
	}`)

	var tool ManifestToolV0
	require.NoError(t, json.Unmarshal(raw, &tool))
	require.Nil(t, tool.Tags)
}

func TestValidateManifestToolV0_RejectsReservedVariableNames(t *testing.T) {
	t.Parallel()

	tool := ManifestToolV0{
		Name:        "lookup",
		Description: "Look something up",
		InputSchema: nil,
		Variables: map[string]*ManifestVariableAttributeV0{
			"API_KEY":      {Description: nil},
			"NAME":         {Description: nil},
			"PARAM_REGION": {Description: nil},
		},
		AuthInput:   &ManifestAuthInputAttributeV0{Type: "oauth2", Variable: "METHOD", GramEmail: false},
		Annotations: nil,
		Tags:        nil,
		Meta:        nil,
	}

	err := validateManifestToolV0(tool)
	require.Error(t, err)
	require.Contains(t, err.Error(), `variable name "NAME" is reserved`)
	require.Contains(t, err.Error(), `variable name "PARAM_REGION" is reserved`)
	require.Contains(t, err.Error(), `variable name "METHOD" is reserved`)
	require.NotContains(t, err.Error(), "API_KEY")
}

func TestValidateManifestToolV0_AllowsNamesSharingAReservedPrefix(t *testing.T) {
	t.Parallel()

	tool := ManifestToolV0{
		Name:        "lookup",
		Description: "Look something up",
		InputSchema: nil,
		Variables: map[string]*ManifestVariableAttributeV0{
			"NAMESPACE":    {Description: nil},
			"PARAMS_TOKEN": {Description: nil},
		},
		AuthInput:   nil,
		Annotations: nil,
		Tags:        nil,
		Meta:        nil,
	}

	require.NoError(t, validateManifestToolV0(tool))
}

func TestValidateManifestResourceV0_RejectsReservedVariableNames(t *testing.T) {
	t.Parallel()

	resource := ManifestResourceV0{
		Name:        "doc",
		URI:         "file:///doc",
		Description: "A document",
		MimeType:    nil,
		Title:       nil,
		Variables: map[string]*ManifestVariableAttributeV0{
			"name": {Description: nil},
		},
		Meta: nil,
	}

	err := validateManifestResourceV0(resource)
	require.ErrorContains(t, err, `variable name "name" is reserved`)
}

func TestValidateManifestV0VariableNameGrammar_AcceptsValidNames(t *testing.T) {
	t.Parallel()

	manifest := &ManifestV0{
		Version: "0.0.0",
		Tools: []ManifestToolV0{{
			Name:        "lookup",
			Description: "Look something up",
			InputSchema: nil,
			Variables: map[string]*ManifestVariableAttributeV0{
				"API_KEY":     {Description: nil},
				"region.name": {Description: nil},
				"x-token":     {Description: nil},
			},
			AuthInput:   &ManifestAuthInputAttributeV0{Type: "oauth2", Variable: "OAUTH_TOKEN", GramEmail: false},
			Annotations: nil,
			Tags:        nil,
			Meta:        nil,
		}},
		Resources: nil,
	}

	require.NoError(t, validateManifestV0VariableNameGrammar(manifest))
}

func TestValidateManifestV0VariableNameGrammar_NamesEachInvalidVariable(t *testing.T) {
	t.Parallel()

	manifest := &ManifestV0{
		Version: "0.0.0",
		Tools: []ManifestToolV0{{
			Name:        "lookup",
			Description: "Look something up",
			InputSchema: nil,
			Variables: map[string]*ManifestVariableAttributeV0{
				"API_KEY":  {Description: nil},
				"BAD NAME": {Description: nil},
			},
			AuthInput:   &ManifestAuthInputAttributeV0{Type: "oauth2", Variable: "", GramEmail: false},
			Annotations: nil,
			Tags:        nil,
			Meta:        nil,
		}},
		Resources: []ManifestResourceV0{{
			Name:        "doc",
			URI:         "file:///doc",
			Description: "A document",
			MimeType:    nil,
			Title:       nil,
			Variables:   map[string]*ManifestVariableAttributeV0{"$(id)": {Description: nil}},
			Meta:        nil,
		}},
	}

	err := validateManifestV0VariableNameGrammar(manifest)
	require.Error(t, err)
	require.Contains(t, err.Error(), `tool 0 ("lookup"): variable name "BAD NAME"`)
	require.Contains(t, err.Error(), `tool 0 ("lookup") auth input: variable name ""`)
	require.Contains(t, err.Error(), `resource 0 ("doc"): variable name "$(id)"`)
	require.NotContains(t, err.Error(), "API_KEY")
	require.NotContains(t, err.Error(), "more invalid variable names")
}

func TestValidateManifestV0VariableNameGrammar_BoundsTheDiagnostic(t *testing.T) {
	t.Parallel()

	const invalidNames = 500
	longName := strings.Repeat("x", 10_000) + " "
	variables := make(map[string]*ManifestVariableAttributeV0, invalidNames)
	for i := range invalidNames {
		variables[fmt.Sprintf("%s%04d", longName, i)] = &ManifestVariableAttributeV0{Description: nil}
	}
	manifest := &ManifestV0{
		Version: "0.0.0",
		Tools: []ManifestToolV0{{
			Name:        strings.Repeat("t", 10_000),
			Description: "Look something up",
			InputSchema: nil,
			Variables:   variables,
			AuthInput:   nil,
			Annotations: nil,
			Tags:        nil,
			Meta:        nil,
		}},
		Resources: nil,
	}

	err := validateManifestV0VariableNameGrammar(manifest)
	require.Error(t, err)

	msg := err.Error()
	require.Equal(t, maxReportedVariableNameViolations, strings.Count(msg, "variable name \""))
	require.Contains(t, msg, fmt.Sprintf("and %d more invalid variable names", invalidNames-maxReportedVariableNameViolations))
	require.Less(t, len(msg), 4096, "the diagnostic stays small however many names the manifest declares")
}

func TestTruncateReportedNameKeepsUTF8Intact(t *testing.T) {
	t.Parallel()

	name := strings.Repeat("a", maxReportedNameBytes-1) + "é" + "tail"
	truncated := truncateReportedName(name)
	require.True(t, utf8.ValidString(truncated))
	require.Equal(t, strings.Repeat("a", maxReportedNameBytes-1)+"...", truncated)
	require.Equal(t, "short", truncateReportedName("short"))
}
