package functions

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/speakeasy-api/gram/server/internal/constants"
	"github.com/speakeasy-api/gram/server/internal/jsonschema"
	"github.com/speakeasy-api/gram/server/internal/mcp/httpheaders"
)

type ManifestV0 struct {
	Version   string               `json:"version"`
	Tools     []ManifestToolV0     `json:"tools"`
	Resources []ManifestResourceV0 `json:"resources"`
}

type ManifestToolV0 struct {
	Name        string                                  `json:"name"`
	Description string                                  `json:"description"`
	InputSchema json.RawMessage                         `json:"inputSchema"`
	Variables   map[string]*ManifestVariableAttributeV0 `json:"variables"`
	AuthInput   *ManifestAuthInputAttributeV0           `json:"authInput,omitempty"`
	Annotations *ManifestAnnotationsV0                  `json:"annotations,omitempty"`
	Tags        []string                                `json:"tags,omitempty"`
	Meta        map[string]any                          `json:"meta"`
}

type ManifestAnnotationsV0 struct {
	Title           *string `json:"title,omitempty"`
	ReadOnlyHint    *bool   `json:"readOnlyHint,omitempty"`
	DestructiveHint *bool   `json:"destructiveHint,omitempty"`
	IdempotentHint  *bool   `json:"idempotentHint,omitempty"`
	OpenWorldHint   *bool   `json:"openWorldHint,omitempty"`
}

type ManifestResourceV0 struct {
	Name        string                                  `json:"name"`
	URI         string                                  `json:"uri"`
	Description string                                  `json:"description"`
	MimeType    *string                                 `json:"mimeType,omitempty"`
	Title       *string                                 `json:"title,omitempty"`
	Variables   map[string]*ManifestVariableAttributeV0 `json:"variables"`
	Meta        map[string]any                          `json:"meta"`
}

type ManifestVariableAttributeV0 struct {
	Description *string `json:"description"`
}

type ManifestAuthInputAttributeV0 struct {
	Type      string `json:"type"`
	Variable  string `json:"variable"`
	GramEmail bool   `json:"gramEmail,omitempty"`
}

type Manifest struct {
	Version string
	V0      *ManifestV0
}

func (m *Manifest) UnmarshalJSON(data []byte) error {
	var base struct {
		Version string `json:"version"`
	}
	if err := json.Unmarshal(data, &base); err != nil {
		return fmt.Errorf("unmarshal manifest version: %w", err)
	}

	m.Version = base.Version

	switch base.Version {
	case "0.0.0":
		var v0 ManifestV0
		if err := json.Unmarshal(data, &v0); err != nil {
			return fmt.Errorf("unmarshal manifest v0: %w", err)
		}
		m.V0 = &v0
	default:
		return fmt.Errorf("unknown manifest version: %s", base.Version)
	}

	return nil
}

func validateManifestToolV0(tool ManifestToolV0) (err error) {
	if tool.Name == "" {
		err = errors.Join(err, errors.New("tool name is required"))
	} else if !constants.MCPToolNamePatternRE.MatchString(tool.Name) {
		err = errors.Join(err, fmt.Errorf("tool name does not match regular expression: %s", constants.MCPToolNamePattern))
	}

	if tool.Description == "" {
		err = errors.Join(err, errors.New("tool description is required"))
	}
	if len(tool.InputSchema) > 0 {
		if jerr := jsonschema.IsValidJSONSchema(tool.InputSchema); jerr != nil {
			err = errors.Join(err, fmt.Errorf("invalid tool input schema: %w", jerr))
		}
	}

	if len(tool.Tags) > constants.MaxFunctionToolTags {
		err = errors.Join(err, fmt.Errorf("tool tags exceed maximum of %d", constants.MaxFunctionToolTags))
	}

	err = errors.Join(err, validateManifestVariableNames(tool.Variables))
	if tool.AuthInput != nil && httpheaders.IsReservedVariableHeaderName(tool.AuthInput.Variable) {
		err = errors.Join(err, reservedVariableNameError(tool.AuthInput.Variable))
	}

	return
}

func validateManifestResourceV0(resource ManifestResourceV0) (err error) {
	if resource.Name == "" {
		err = errors.Join(err, errors.New("resource name is required"))
	}

	if resource.Description == "" {
		err = errors.Join(err, errors.New("resource description is required"))
	}

	if resource.URI == "" {
		err = errors.Join(err, errors.New("resource URI is required"))
	}

	err = errors.Join(err, validateManifestVariableNames(resource.Variables))

	return
}

// validateManifestVariableNames rejects variables whose MCP-<name> request
// header is a standard MCP protocol header (such as Mcp-Name). The hosted
// runtime never reads those headers as variables, so the install page would
// advertise a header that can never supply a value.
func validateManifestVariableNames(variables map[string]*ManifestVariableAttributeV0) (err error) {
	for name := range variables {
		if httpheaders.IsReservedVariableHeaderName(name) {
			err = errors.Join(err, reservedVariableNameError(name))
		}
	}
	return
}

const (
	// maxReportedVariableNameViolations bounds how many invalid variable
	// names one manifest rejection lists. The rest are counted, so the
	// diagnostic stays small however many names a manifest declares.
	maxReportedVariableNameViolations = 10

	// maxReportedNameBytes bounds each tool, resource or variable name quoted
	// in the diagnostic. Valid names are at most 255 bytes; 64 bytes is
	// enough to find the offending name in the manifest.
	maxReportedNameBytes = 64
)

// validateManifestV0VariableNameGrammar checks every variable name the
// manifest declares, on tools, auth inputs and resources, against
// constants.VariableNamePattern. Any name outside it fails the whole
// manifest. The error names the first maxReportedVariableNameViolations
// offending variables and where each is declared, and counts the rest.
func validateManifestV0VariableNameGrammar(manifest *ManifestV0) error {
	var reported []string
	total := 0
	check := func(owner func() string, name string) {
		if constants.VariableNamePatternRE.MatchString(name) {
			return
		}
		total++
		if len(reported) < maxReportedVariableNameViolations {
			reported = append(reported, fmt.Sprintf("%s: variable name %q", owner(), truncateReportedName(name)))
		}
	}

	for idx, tool := range manifest.Tools {
		owner := func() string { return fmt.Sprintf("tool %d (%q)", idx, truncateReportedName(tool.Name)) }
		for _, name := range slices.Sorted(maps.Keys(tool.Variables)) {
			check(owner, name)
		}
		if tool.AuthInput != nil {
			check(func() string { return owner() + " auth input" }, tool.AuthInput.Variable)
		}
	}

	for idx, resource := range manifest.Resources {
		owner := func() string { return fmt.Sprintf("resource %d (%q)", idx, truncateReportedName(resource.Name)) }
		for _, name := range slices.Sorted(maps.Keys(resource.Variables)) {
			check(owner, name)
		}
	}

	if total == 0 {
		return nil
	}

	var msg strings.Builder
	fmt.Fprintf(&msg, "every variable name %s", constants.VariableNameMessage)
	for _, line := range reported {
		msg.WriteString("\n")
		msg.WriteString(line)
	}
	if omitted := total - len(reported); omitted > 0 {
		fmt.Fprintf(&msg, "\nand %d more invalid variable names", omitted)
	}

	return errors.New(msg.String())
}

// truncateReportedName shortens a manifest name to maxReportedNameBytes for
// a diagnostic, without splitting a UTF-8 sequence.
func truncateReportedName(name string) string {
	if len(name) <= maxReportedNameBytes {
		return name
	}
	cut := maxReportedNameBytes
	for cut > 0 && !utf8.RuneStart(name[cut]) {
		cut--
	}
	return name[:cut] + "..."
}

func reservedVariableNameError(name string) error {
	return fmt.Errorf("variable name %q is reserved: its %s request header is a standard MCP protocol header", name, httpheaders.VariableHeaderName(name))
}
