package mcpmetadata

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/speakeasy-api/gram/server/gen/types"
	"github.com/speakeasy-api/gram/server/internal/mcp/httpheaders"
	"github.com/speakeasy-api/gram/server/internal/toolconfig"
)

// envVariableNamePattern is the identifier grammar for every environment
// variable name written into an install snippet: a POSIX shell name of at
// most 128 characters, well above any real environment variable name.
var envVariableNamePattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,127}$`)

// maxVariableNameLength bounds a stored variable name. Deployed names join
// a source slug and a security scheme key, so they run longer than a typical
// environment variable name; 255 characters leaves room for both.
const maxVariableNameLength = 255

// variableNamePattern is the grammar for a user-provided variable name: the
// OpenAPI component key character set (letters, digits, dot, dash and
// underscore), which covers every deployed variable name and function
// variable key. Each character is valid in an HTTP header name, and none is
// special to a shell, JSON or TOML.
var variableNamePattern = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,255}$`)

// maxHeaderDisplayNameLength bounds a header display name. It is well above
// any real header name.
const maxHeaderDisplayNameLength = 128

// mcpRemotePackage is the npm package the stdio configuration snippets run to
// proxy a local MCP client to the remote server.
const mcpRemotePackage = "mcp-remote@0.1.25"

// rawConfigValuePlaceholder is the value shown for each variable in the raw
// configuration snippet.
const rawConfigValuePlaceholder = "<your-value-here>"

// isValidEnvVariableName reports whether name matches envVariableNamePattern.
func isValidEnvVariableName(name string) bool {
	return envVariableNamePattern.MatchString(name)
}

// isHTTPToken reports whether s is an RFC 9110 token, the grammar of an HTTP
// field name: one or more tchar.
func isHTTPToken(s string) bool {
	if s == "" {
		return false
	}
	for i := range len(s) {
		c := s[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
		case strings.IndexByte("!#$%&'*+-.^_`|~", c) >= 0:
		default:
			return false
		}
	}
	return true
}

// validateVariableName checks a user-provided variable name against
// variableNamePattern.
func validateVariableName(variableName string) error {
	if !variableNamePattern.MatchString(variableName) {
		return fmt.Errorf("variable name %q must contain only letters, digits, dots, dashes and underscores, and be 1 to %d characters", variableName, maxVariableNameLength)
	}
	return nil
}

// validateHeaderDisplayName checks a header display name. The display name
// selects the MCP-<display name> request header, so that header must be an
// RFC 9110 token.
func validateHeaderDisplayName(variableName string, headerDisplayName *string) error {
	if headerDisplayName == nil {
		return nil
	}
	displayName := *headerDisplayName
	if utf8.RuneCountInString(displayName) > maxHeaderDisplayNameLength || (displayName != "" && !isHTTPToken(httpheaders.VariableHeaderName(displayName))) {
		return fmt.Errorf("header display name %q for variable %q must be at most %d characters and form a valid HTTP header name: letters, digits, spaces and !#$%%&'*+-.^_`|~", displayName, variableName, maxHeaderDisplayNameLength)
	}
	return nil
}

// validateEnvironmentConfigNames applies the name grammar to the names a save
// writes. Names already stored stay as stored, so a save that resubmits them
// succeeds; the install page quotes every name it renders.
//
//   - A header display name, on any entry, passes validateHeaderDisplayName
//     unless it equals the display name stored for the same variable.
//   - A user-provided variable name passes validateVariableName unless the
//     same name is stored as user-provided.
func validateEnvironmentConfigNames(existing *types.McpMetadata, configs []*types.McpEnvironmentConfigInput) error {
	storedLabels := map[string]*string{}
	storedUserNames := map[string]bool{}
	if existing != nil {
		for _, entry := range existing.EnvironmentConfigs {
			storedLabels[entry.VariableName] = entry.HeaderDisplayName
			if entry.ProvidedBy == providedByUser {
				storedUserNames[entry.VariableName] = true
			}
		}
	}

	for _, config := range configs {
		if config == nil {
			continue
		}
		if storedLabel, ok := storedLabels[config.VariableName]; !ok || !equalOptionalStrings(storedLabel, config.HeaderDisplayName) {
			if err := validateHeaderDisplayName(config.VariableName, config.HeaderDisplayName); err != nil {
				return err
			}
		}
		if config.ProvidedBy == providedByUser && !storedUserNames[config.VariableName] {
			if err := validateVariableName(config.VariableName); err != nil {
				return err
			}
		}
	}
	return nil
}

// equalOptionalStrings reports whether a and b are both unset or both set to
// the same value.
func equalOptionalStrings(a, b *string) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

// installSnippetInput is one security input as the install snippets present
// it.
type installSnippetInput struct {
	// Header is the HTTP header the input is sent as.
	Header string

	// EnvName is the environment variable the snippets read the input's value
	// from. It always matches envVariableNamePattern.
	EnvName string
}

// newInstallSnippetInputs derives the snippet form of each input. The
// environment variable name is the input's display name in upper snake case.
// When that is not an identifier, the input gets an unused placeholder
// MCP_VARIABLE_<n> instead, so a stored name never reaches a snippet as code.
func newInstallSnippetInputs(inputs []securityInput) []installSnippetInput {
	envNames := make([]string, len(inputs))
	used := make(map[string]bool, len(inputs))
	for i, input := range inputs {
		if name := toolconfig.ToPosixName(input.DisplayName); isValidEnvVariableName(name) {
			envNames[i] = name
			used[name] = true
		}
	}

	// Placeholders are numbered in system-name order, not input order, so
	// each placeholder names the same header on every render.
	var needPlaceholder []int
	for i := range inputs {
		if envNames[i] == "" {
			needPlaceholder = append(needPlaceholder, i)
		}
	}
	slices.SortStableFunc(needPlaceholder, func(a, b int) int {
		return cmp.Compare(inputs[a].SystemName, inputs[b].SystemName)
	})
	next := 1
	for _, i := range needPlaceholder {
		for envNames[i] == "" {
			candidate := "MCP_VARIABLE_" + strconv.Itoa(next)
			next++
			if !used[candidate] {
				envNames[i] = candidate
				used[candidate] = true
			}
		}
	}

	out := make([]installSnippetInput, 0, len(inputs))
	for i, input := range inputs {
		out = append(out, installSnippetInput{Header: input.HTTPHeader(), EnvName: envNames[i]})
	}
	return out
}

// installSnippets holds the copyable install snippets for one MCP URL. Each
// snippet is complete text: shell arguments are single-quoted, JSON is
// produced by encoding/json and TOML strings are escaped, so the template
// renders them as text only.
type installSnippets struct {
	// ClaudeCodeAdd is the `claude mcp add` command.
	ClaudeCodeAdd string

	// ClaudeCodeExports holds one `export` line per input.
	ClaudeCodeExports string

	// CodexAdd is the `codex mcp add` command.
	CodexAdd string

	// CodexLogin is the `codex mcp login` command.
	CodexLogin string

	// CodexHTTPHeaders is the Codex `http_headers` inline table.
	CodexHTTPHeaders string

	// CodexEnvHTTPHeaders is the Codex `env_http_headers` inline table.
	CodexEnvHTTPHeaders string

	// AntigravityConfig is the Antigravity mcp_config.json snippet.
	AntigravityConfig string

	// ClaudeDesktopConfig is the claude_desktop_config.json snippet, which
	// proxies through mcp-remote.
	ClaudeDesktopConfig string

	// OpenCodeConfig is the opencode.json snippet.
	OpenCodeConfig string

	// RawConfig is the stdio server entry shown as the raw configuration.
	RawConfig string
}

// tomlQuote returns value as a TOML basic string.
func tomlQuote(value string) string {
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range value {
		switch r {
		case '"':
			b.WriteString(`\"`)
		case '\\':
			b.WriteString(`\\`)
		case '\b':
			b.WriteString(`\b`)
		case '\t':
			b.WriteString(`\t`)
		case '\n':
			b.WriteString(`\n`)
		case '\f':
			b.WriteString(`\f`)
		case '\r':
			b.WriteString(`\r`)
		default:
			if r < 0x20 || r == 0x7f {
				fmt.Fprintf(&b, `\u%04X`, r)
				continue
			}
			b.WriteRune(r)
		}
	}
	b.WriteByte('"')
	return b.String()
}

// jsonMember is one member of a jsonObject.
type jsonMember struct {
	key   string
	value any
}

// jsonObject is a JSON object that keeps its members in order, so snippets
// list inputs in the order the page presents them.
type jsonObject []jsonMember

func (o jsonObject) MarshalJSON() ([]byte, error) {
	var b bytes.Buffer
	b.WriteByte('{')
	for i, m := range o {
		if i > 0 {
			b.WriteByte(',')
		}
		key, err := marshalJSON(m.key)
		if err != nil {
			return nil, err
		}
		b.Write(key)
		b.WriteByte(':')
		value, err := marshalJSON(m.value)
		if err != nil {
			return nil, err
		}
		b.Write(value)
	}
	b.WriteByte('}')
	return b.Bytes(), nil
}

// marshalJSON encodes v without HTML escaping, so <, > and & appear as typed
// in the copied text.
func marshalJSON(v any) ([]byte, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, fmt.Errorf("encode json: %w", err)
	}
	return bytes.TrimSuffix(b.Bytes(), []byte("\n")), nil
}

// marshalJSONIndent encodes v as indented JSON without HTML escaping.
func marshalJSONIndent(v any) (string, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(v); err != nil {
		return "", fmt.Errorf("encode json: %w", err)
	}
	return strings.TrimSuffix(b.String(), "\n"), nil
}

func valuePlaceholder(envName string) string {
	return "your-" + envName + "-value"
}

// mcpRemoteServer returns the stdio server entry that runs mcp-remote against
// mcpURL, sending each input as a header read from its environment variable.
func mcpRemoteServer(mcpURL string, inputs []installSnippetInput, envValue func(installSnippetInput) string) jsonObject {
	args := []string{mcpRemotePackage, mcpURL}
	for _, input := range inputs {
		args = append(args, "--header", input.Header+":${"+input.EnvName+"}")
	}
	server := jsonObject{{key: "command", value: "npx"}, {key: "args", value: args}}
	if len(inputs) > 0 {
		env := make(jsonObject, 0, len(inputs))
		for _, input := range inputs {
			env = append(env, jsonMember{key: input.EnvName, value: envValue(input)})
		}
		server = append(server, jsonMember{key: "env", value: env})
	}
	return server
}

// buildInstallSnippets renders every install snippet for slug and mcpURL.
func buildInstallSnippets(slug, mcpURL string, inputs []installSnippetInput) (installSnippets, error) {
	var claudeAdd strings.Builder
	claudeAdd.WriteString("claude mcp add --transport http " + shellQuote(slug) + " \\\n    " + shellQuote(mcpURL))
	var exports strings.Builder
	for _, input := range inputs {
		claudeAdd.WriteString(" \\\n    --header " + shellQuote(input.Header+":${"+input.EnvName+"}"))
		// EnvName is always an identifier, so it is a valid unquoted name.
		exports.WriteString("export " + input.EnvName + "=" + shellQuote(valuePlaceholder(input.EnvName)) + "\n")
	}

	httpHeaders := make([]string, 0, len(inputs))
	envHTTPHeaders := make([]string, 0, len(inputs))
	headers := make(jsonObject, 0, len(inputs))
	for _, input := range inputs {
		httpHeaders = append(httpHeaders, tomlQuote(input.Header)+" = "+tomlQuote(valuePlaceholder(input.EnvName)))
		envHTTPHeaders = append(envHTTPHeaders, tomlQuote(input.Header)+" = "+tomlQuote(input.EnvName))
		headers = append(headers, jsonMember{key: input.Header, value: valuePlaceholder(input.EnvName)})
	}

	antigravityServer := jsonObject{{key: "serverUrl", value: mcpURL}}
	openCodeServer := jsonObject{{key: "type", value: "remote"}, {key: "enabled", value: true}, {key: "url", value: mcpURL}}
	if len(inputs) > 0 {
		antigravityServer = append(antigravityServer, jsonMember{key: "headers", value: headers})
		openCodeServer = append(openCodeServer, jsonMember{key: "headers", value: headers})
	}

	antigravity, err := marshalJSONIndent(jsonObject{{key: "mcpServers", value: jsonObject{{key: slug, value: antigravityServer}}}})
	if err != nil {
		return installSnippets{}, fmt.Errorf("antigravity config: %w", err)
	}
	claudeDesktop, err := marshalJSONIndent(jsonObject{{key: "mcpServers", value: jsonObject{{key: slug, value: mcpRemoteServer(mcpURL, inputs, func(input installSnippetInput) string {
		return valuePlaceholder(input.EnvName)
	})}}}})
	if err != nil {
		return installSnippets{}, fmt.Errorf("claude desktop config: %w", err)
	}
	openCode, err := marshalJSONIndent(jsonObject{
		{key: "$schema", value: "https://opencode.ai/config.json"},
		{key: "mcp", value: jsonObject{{key: slug, value: openCodeServer}}},
	})
	if err != nil {
		return installSnippets{}, fmt.Errorf("opencode config: %w", err)
	}
	rawConfig, err := marshalJSONIndent(mcpRemoteServer(mcpURL, inputs, func(installSnippetInput) string {
		return rawConfigValuePlaceholder
	}))
	if err != nil {
		return installSnippets{}, fmt.Errorf("raw config: %w", err)
	}

	return installSnippets{
		ClaudeCodeAdd:       claudeAdd.String(),
		ClaudeCodeExports:   exports.String(),
		CodexAdd:            "codex mcp add " + shellQuote(slug) + " --url " + shellQuote(mcpURL),
		CodexLogin:          "codex mcp login " + shellQuote(slug),
		CodexHTTPHeaders:    "http_headers = { " + strings.Join(httpHeaders, ", ") + " }",
		CodexEnvHTTPHeaders: "env_http_headers = { " + strings.Join(envHTTPHeaders, ", ") + " }",
		AntigravityConfig:   antigravity,
		ClaudeDesktopConfig: claudeDesktop,
		OpenCodeConfig:      openCode,
		RawConfig:           rawConfig,
	}, nil
}
