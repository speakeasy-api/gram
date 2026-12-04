package mcpmetadata_test

import (
	"context"
	"encoding/json"
	"html"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"github.com/BurntSushi/toml"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/kballard/go-shellquote"
	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/mcp_metadata"
	"github.com/speakeasy-api/gram/server/gen/types"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/conv"
	mcpmetadata_repo "github.com/speakeasy-api/gram/server/internal/mcpmetadata/repo"
	"github.com/speakeasy-api/gram/server/internal/mcpservers"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/toolconfig"
)

// shellHostileName holds a quote of each kind, a command separator, a command
// substitution and a backtick substitution.
const shellHostileName = "Key'\";$(touch pwned)`id`"

// snippetEnvNamePattern is the identifier grammar every environment variable
// name in an install snippet satisfies.
var snippetEnvNamePattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,127}$`)

var codeSnippetPattern = regexp.MustCompile(`(?s)<code class="code-snippet[^"]*"[^>]*>(.*?)</code>`)

var scopeConfigPattern = regexp.MustCompile(`(?s)<code [^>]*data-scope-config>(.*?)</code>`)

// codeSnippets returns the decoded text of each code snippet in section, in
// page order. This is the text the copy button places on the clipboard.
func codeSnippets(t *testing.T, section string) []string {
	t.Helper()

	matches := codeSnippetPattern.FindAllStringSubmatch(section, -1)
	snippets := make([]string, 0, len(matches))
	for _, m := range matches {
		snippets = append(snippets, html.UnescapeString(m[1]))
	}
	return snippets
}

// requireNoUnquotedShellMetacharacters fails when any character outside a
// single-quoted region could start a new command, substitution or expansion.
func requireNoUnquotedShellMetacharacters(t *testing.T, snippet string) {
	t.Helper()

	inQuote := false
	escaped := false
	for i, r := range snippet {
		switch {
		case escaped:
			escaped = false
		case r == '\'':
			inQuote = !inQuote
		case inQuote:
		case r == '\\':
			escaped = true
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
		case strings.ContainsRune(" \n-_=./:", r):
		default:
			require.Failf(t, "unquoted shell metacharacter", "%q at byte %d of %q", r, i, snippet)
		}
	}
	require.False(t, inQuote, "unterminated single quote in %q", snippet)
}

func shellWords(t *testing.T, snippet string) []string {
	t.Helper()

	requireNoUnquotedShellMetacharacters(t, snippet)
	words, err := shellquote.Split(snippet)
	require.NoError(t, err, "snippet must tokenise: %q", snippet)
	return words
}

type snippetInput struct {
	header  string
	envName string
}

func TestServeInstallPage_SnippetsQuoteStoredNames(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestMCPMetadataService(t)

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	require.NotNil(t, authCtx.ProjectID)

	mcpSlug := "snippet-quoting-" + uuid.New().String()[:8]
	toolset := createServedToolset(t, ctx, ti, servedToolsetOptions{
		name: "Snippet Quoting", slug: mcpSlug, mcpSlug: mcpSlug, description: "public toolset with stored names that fail the identifier grammar", visibility: mcpservers.VisibilityPublic,
	})

	// The variable name reaches the page from a deployed security scheme, so
	// it is never checked by the metadata save.
	hostileVariable := "ACME_" + shellHostileName
	seedToolWithHeaderSecurity(t, ctx, ti, toolset, hostileVariable, "ACME_API_KEY", "ACME_REGION")

	// Stored display names that predate the save-time grammar.
	mcpRepo := mcpmetadata_repo.New(ti.conn)
	metadata, err := mcpRepo.UpsertMetadataByMcpServerID(ctx, mcpmetadata_repo.UpsertMetadataByMcpServerIDParams{
		McpServerID: toolset.ID,
		ProjectID:   *authCtx.ProjectID,
	})
	require.NoError(t, err)
	for variable, displayName := range map[string]string{"ACME_API_KEY": shellHostileName, "ACME_REGION": "Api Region"} {
		_, err = mcpRepo.UpsertEnvironmentConfig(ctx, mcpmetadata_repo.UpsertEnvironmentConfigParams{
			ProjectID:         *authCtx.ProjectID,
			McpMetadataID:     metadata.ID,
			VariableName:      variable,
			HeaderDisplayName: conv.ToPGText(displayName),
			ProvidedBy:        "user",
		})
		require.NoError(t, err)
	}

	req := httptest.NewRequest(http.MethodGet, "/mcp/"+mcpSlug+"/install", nil)
	rctx := chi.NewRouteContext()
	rctx.URLParams.Add("mcpSlug", mcpSlug)
	req = req.WithContext(context.WithValue(t.Context(), chi.RouteCtxKey, rctx))

	rr := httptest.NewRecorder()
	require.NoError(t, ti.service.ServeInstallPage(rr, req))
	require.Equal(t, http.StatusOK, rr.Code)
	body := rr.Body.String()

	// Each header is the variable's MCP-<name> header, title-cased. Each
	// environment variable name is the display name converted to upper snake
	// case, or a placeholder when that conversion is not an identifier.
	hostileHeader := toolconfig.ToHTTPHeader("MCP-" + hostileVariable)
	apiKeyHeader := toolconfig.ToHTTPHeader("MCP-ACME_API_KEY")
	regionHeader := toolconfig.ToHTTPHeader("MCP-ACME_REGION")
	regionEnvName := toolconfig.ToPosixName("Api Region")
	require.Equal(t, "API_REGION", regionEnvName)
	require.Contains(t, hostileHeader, "'", "the case conversion keeps the quote in the header name")
	require.NotRegexp(t, snippetEnvNamePattern, toolconfig.ToPosixName(shellHostileName), "the case conversion keeps the metacharacters in the variable name")

	// Claude Code: `claude mcp add` and the `export` lines.
	claudeSnippets := codeSnippets(t, installTargetTemplateHTML(t, body, "claude-code"))
	require.Len(t, claudeSnippets, 2)

	addWords := shellWords(t, claudeSnippets[0])
	require.GreaterOrEqual(t, len(addWords), 7)
	require.Equal(t, []string{"claude", "mcp", "add", "--transport", "http", mcpSlug}, addWords[:6])
	require.True(t, strings.HasPrefix(addWords[6], "http"), "the MCP URL follows the server name: %q", addWords[6])

	headerArgs := addWords[7:]
	require.Len(t, headerArgs, 6, "one --header pair per input")
	envNameByHeader := map[string]string{}
	for i := 0; i < len(headerArgs); i += 2 {
		require.Equal(t, "--header", headerArgs[i])
		header, value, found := strings.Cut(headerArgs[i+1], ":")
		require.True(t, found, "header argument %q", headerArgs[i+1])
		require.True(t, strings.HasPrefix(value, "${") && strings.HasSuffix(value, "}"), "header value %q", value)
		envName := strings.TrimSuffix(strings.TrimPrefix(value, "${"), "}")
		require.Regexp(t, snippetEnvNamePattern, envName)
		envNameByHeader[header] = envName
	}
	require.Equal(t, regionEnvName, envNameByHeader[regionHeader])
	require.Contains(t, envNameByHeader, hostileHeader)
	require.Contains(t, envNameByHeader, apiKeyHeader)

	inputs := []snippetInput{
		{header: hostileHeader, envName: envNameByHeader[hostileHeader]},
		{header: apiKeyHeader, envName: envNameByHeader[apiKeyHeader]},
		{header: regionHeader, envName: envNameByHeader[regionHeader]},
	}

	var exports [][]string
	for line := range strings.SplitSeq(strings.TrimSpace(claudeSnippets[1]), "\n") {
		exports = append(exports, shellWords(t, line))
	}
	expectedExports := make([][]string, 0, len(inputs))
	for _, in := range inputs {
		expectedExports = append(expectedExports, []string{"export", in.envName + "=your-" + in.envName + "-value"})
	}
	require.ElementsMatch(t, expectedExports, exports)

	// Codex CLI: `codex mcp add` and the two TOML header tables.
	codexSnippets := codeSnippets(t, installTargetTemplateHTML(t, body, "codex-cli"))
	require.Len(t, codexSnippets, 3)

	codexWords := shellWords(t, codexSnippets[0])
	require.Len(t, codexWords, 6)
	require.Equal(t, []string{"codex", "mcp", "add", mcpSlug, "--url"}, codexWords[:5])
	require.Equal(t, addWords[6], codexWords[5])

	var httpHeaders struct {
		HTTPHeaders map[string]string `toml:"http_headers"`
	}
	_, err = toml.Decode(codexSnippets[1], &httpHeaders)
	require.NoError(t, err, "http_headers snippet must parse: %q", codexSnippets[1])
	var envHTTPHeaders struct {
		EnvHTTPHeaders map[string]string `toml:"env_http_headers"`
	}
	_, err = toml.Decode(codexSnippets[2], &envHTTPHeaders)
	require.NoError(t, err, "env_http_headers snippet must parse: %q", codexSnippets[2])

	expectedValues := map[string]string{}
	expectedEnvNames := map[string]string{}
	for _, in := range inputs {
		expectedValues[in.header] = "your-" + in.envName + "-value"
		expectedEnvNames[in.header] = in.envName
	}
	require.Equal(t, expectedValues, httpHeaders.HTTPHeaders)
	require.Equal(t, expectedEnvNames, envHTTPHeaders.EnvHTTPHeaders)

	// JSON configuration snippets.
	antigravitySnippets := codeSnippets(t, installTargetTemplateHTML(t, body, "antigravity-cli"))
	require.Len(t, antigravitySnippets, 1)
	var antigravity struct {
		MCPServers map[string]struct {
			ServerURL string            `json:"serverUrl"`
			Headers   map[string]string `json:"headers"`
		} `json:"mcpServers"`
	}
	require.NoError(t, json.Unmarshal([]byte(antigravitySnippets[0]), &antigravity), "antigravity snippet must parse: %q", antigravitySnippets[0])
	require.Equal(t, addWords[6], antigravity.MCPServers[mcpSlug].ServerURL)
	require.Equal(t, expectedValues, antigravity.MCPServers[mcpSlug].Headers)

	openCodeSnippets := codeSnippets(t, installTargetTemplateHTML(t, body, "opencode"))
	require.NotEmpty(t, openCodeSnippets)
	var openCode struct {
		MCP map[string]struct {
			URL     string            `json:"url"`
			Headers map[string]string `json:"headers"`
		} `json:"mcp"`
	}
	require.NoError(t, json.Unmarshal([]byte(openCodeSnippets[0]), &openCode), "opencode snippet must parse: %q", openCodeSnippets[0])
	require.Equal(t, addWords[6], openCode.MCP[mcpSlug].URL)
	require.Equal(t, expectedValues, openCode.MCP[mcpSlug].Headers)

	type mcpRemoteServer struct {
		Command string            `json:"command"`
		Args    []string          `json:"args"`
		Env     map[string]string `json:"env"`
	}
	expectedArgs := func(env func(snippetInput) string) map[string]string {
		m := map[string]string{}
		for _, in := range inputs {
			m[in.header+":${"+in.envName+"}"] = env(in)
		}
		return m
	}
	requireMCPRemote := func(t *testing.T, server mcpRemoteServer, placeholder func(snippetInput) string) {
		t.Helper()
		require.Equal(t, "npx", server.Command)
		require.GreaterOrEqual(t, len(server.Args), 2)
		require.Equal(t, addWords[6], server.Args[1])
		headerValues := server.Args[2:]
		require.Len(t, headerValues, 2*len(inputs))
		gotArgs := map[string]string{}
		for i := 0; i < len(headerValues); i += 2 {
			require.Equal(t, "--header", headerValues[i])
			gotArgs[headerValues[i+1]] = ""
		}
		wantArgs := map[string]string{}
		for k := range expectedArgs(placeholder) {
			wantArgs[k] = ""
		}
		require.Equal(t, wantArgs, gotArgs)
		wantEnv := map[string]string{}
		for _, in := range inputs {
			wantEnv[in.envName] = placeholder(in)
		}
		require.Equal(t, wantEnv, server.Env)
	}

	desktopSnippets := codeSnippets(t, installTargetTemplateHTML(t, body, "claude-desktop"))
	require.Len(t, desktopSnippets, 1)
	var desktop struct {
		MCPServers map[string]mcpRemoteServer `json:"mcpServers"`
	}
	require.NoError(t, json.Unmarshal([]byte(desktopSnippets[0]), &desktop), "claude desktop snippet must parse: %q", desktopSnippets[0])
	requireMCPRemote(t, desktop.MCPServers[mcpSlug], func(in snippetInput) string { return "your-" + in.envName + "-value" })

	rawConfig := scopeConfigPattern.FindStringSubmatch(body)
	require.Len(t, rawConfig, 2)
	var raw mcpRemoteServer
	require.NoError(t, json.Unmarshal([]byte(html.UnescapeString(rawConfig[1])), &raw), "raw config snippet must parse: %q", rawConfig[1])
	requireMCPRemote(t, raw, func(snippetInput) string { return "<your-value-here>" })
}

func TestService_SetMcpMetadata_RejectsVariableNameOutsideGrammar(t *testing.T) {
	t.Parallel()

	for _, name := range []string{
		"ACME KEY",
		"ACME'KEY",
		"ACME;$(id)",
		"ACME`id`",
		"ACME/KEY",
		"ACME:KEY",
		"",
		strings.Repeat("A", 256),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			ctx, ti := newTestMCPMetadataService(t)
			toolset := createTestToolset(t, ctx, ti, "test-mcp-variable-grammar-"+uuid.NewString()[:8])

			result, err := ti.service.SetMcpMetadata(ctx, &gen.SetMcpMetadataPayload{
				ToolsetSlug: conv.PtrEmpty(types.Slug(toolset.Slug)),
				EnvironmentConfigs: []*types.McpEnvironmentConfigInput{
					{VariableName: name, HeaderDisplayName: nil, ProvidedBy: "user"},
				},
				SessionToken:     nil,
				ProjectSlugInput: nil,
			})
			require.Nil(t, result)
			requireOopsCode(t, err, oops.CodeBadRequest)
		})
	}
}

func TestService_SetMcpMetadata_RejectsHeaderDisplayNameOutsideTokenGrammar(t *testing.T) {
	t.Parallel()

	for _, displayName := range []string{
		shellHostileName,
		"Api\"Key",
		"Api;Key",
		"Api(Key)",
		"Api\tKey",
		"Api\nKey",
		"Api:Key",
		strings.Repeat("A", 129),
	} {
		t.Run(displayName, func(t *testing.T) {
			t.Parallel()

			ctx, ti := newTestMCPMetadataService(t)
			toolset := createTestToolset(t, ctx, ti, "test-mcp-display-grammar-"+uuid.NewString()[:8])

			result, err := ti.service.SetMcpMetadata(ctx, &gen.SetMcpMetadataPayload{
				ToolsetSlug: conv.PtrEmpty(types.Slug(toolset.Slug)),
				EnvironmentConfigs: []*types.McpEnvironmentConfigInput{
					{VariableName: "ACME_API_KEY", HeaderDisplayName: new(displayName), ProvidedBy: "user"},
				},
				SessionToken:     nil,
				ProjectSlugInput: nil,
			})
			require.Nil(t, result)
			requireOopsCode(t, err, oops.CodeBadRequest)
		})
	}
}

func TestService_SetMcpMetadata_AcceptsNamesInsideGrammar(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestMCPMetadataService(t)
	toolset := createTestToolset(t, ctx, ti, "test-mcp-name-grammar-ok")

	result, err := ti.service.SetMcpMetadata(ctx, &gen.SetMcpMetadataPayload{
		ToolsetSlug: conv.PtrEmpty(types.Slug(toolset.Slug)),
		EnvironmentConfigs: []*types.McpEnvironmentConfigInput{
			{VariableName: "_acme_api_key2", HeaderDisplayName: new("Api Key"), ProvidedBy: "user"},
			{VariableName: "ACME_REGION", HeaderDisplayName: new("X-Acme-Region"), ProvidedBy: "user"},
			{VariableName: "ACME.KEY_API_KEY", HeaderDisplayName: nil, ProvidedBy: "user"},
			{VariableName: "123_KEY", HeaderDisplayName: nil, ProvidedBy: "user"},
			{VariableName: "SERVICE-KEY", HeaderDisplayName: nil, ProvidedBy: "user"},
			{VariableName: strings.Repeat("A", 255), HeaderDisplayName: nil, ProvidedBy: "user"},
		},
		SessionToken:     nil,
		ProjectSlugInput: nil,
	})
	require.NoError(t, err)
	require.NotNil(t, result)
}

func TestService_SetMcpMetadata_AcceptsUnchangedStoredEntryOutsideGrammar(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestMCPMetadataService(t)
	toolset := createTestToolset(t, ctx, ti, "test-mcp-stored-entry")

	saved, err := ti.service.SetMcpMetadata(ctx, &gen.SetMcpMetadataPayload{
		ToolsetSlug:        conv.PtrEmpty(types.Slug(toolset.Slug)),
		EnvironmentConfigs: []*types.McpEnvironmentConfigInput{{VariableName: "API_KEY", HeaderDisplayName: nil, ProvidedBy: "user"}},
		SessionToken:       nil,
		ProjectSlugInput:   nil,
	})
	require.NoError(t, err)

	// A display name stored before the save-time grammar existed.
	const storedDisplayName = "API Key (production)"
	_, err = mcpmetadata_repo.New(ti.conn).UpsertEnvironmentConfig(ctx, mcpmetadata_repo.UpsertEnvironmentConfigParams{
		ProjectID:         toolset.ProjectID,
		McpMetadataID:     uuid.MustParse(saved.ID),
		VariableName:      "API_KEY",
		HeaderDisplayName: conv.ToPGText(storedDisplayName),
		ProvidedBy:        "user",
	})
	require.NoError(t, err)

	result, err := ti.service.SetMcpMetadata(ctx, &gen.SetMcpMetadataPayload{
		ToolsetSlug: conv.PtrEmpty(types.Slug(toolset.Slug)),
		EnvironmentConfigs: []*types.McpEnvironmentConfigInput{
			{VariableName: "API_KEY", HeaderDisplayName: new(storedDisplayName), ProvidedBy: "user"},
			{VariableName: "REGION", HeaderDisplayName: nil, ProvidedBy: "user"},
		},
		SessionToken:     nil,
		ProjectSlugInput: nil,
	})
	require.NoError(t, err)
	require.NotNil(t, result)

	result, err = ti.service.SetMcpMetadata(ctx, &gen.SetMcpMetadataPayload{
		ToolsetSlug: conv.PtrEmpty(types.Slug(toolset.Slug)),
		EnvironmentConfigs: []*types.McpEnvironmentConfigInput{
			{VariableName: "API_KEY", HeaderDisplayName: new("API Key (staging)"), ProvidedBy: "user"},
		},
		SessionToken:     nil,
		ProjectSlugInput: nil,
	})
	require.Nil(t, result)
	requireOopsCode(t, err, oops.CodeBadRequest)
}

func TestService_SetMcpMetadata_RejectsDisplayNameOutsideGrammarOnSystemEntry(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestMCPMetadataService(t)
	toolset := createTestToolset(t, ctx, ti, "test-mcp-system-label")

	result, err := ti.service.SetMcpMetadata(ctx, &gen.SetMcpMetadataPayload{
		ToolsetSlug:        conv.PtrEmpty(types.Slug(toolset.Slug)),
		EnvironmentConfigs: []*types.McpEnvironmentConfigInput{{VariableName: "API_KEY", HeaderDisplayName: new("Key (production)"), ProvidedBy: "system"}},
		SessionToken:       nil,
		ProjectSlugInput:   nil,
	})
	require.Nil(t, result)
	requireOopsCode(t, err, oops.CodeBadRequest)
}

func TestService_SetMcpMetadata_AcceptsLabelEditOnStoredUserKey(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestMCPMetadataService(t)
	toolset := createTestToolset(t, ctx, ti, "test-mcp-stored-key-label")

	saved, err := ti.service.SetMcpMetadata(ctx, &gen.SetMcpMetadataPayload{
		ToolsetSlug:        conv.PtrEmpty(types.Slug(toolset.Slug)),
		EnvironmentConfigs: []*types.McpEnvironmentConfigInput{{VariableName: "API_KEY", HeaderDisplayName: nil, ProvidedBy: "user"}},
		SessionToken:       nil,
		ProjectSlugInput:   nil,
	})
	require.NoError(t, err)

	// A custom key stored before the save-time grammar existed.
	_, err = mcpmetadata_repo.New(ti.conn).UpsertEnvironmentConfig(ctx, mcpmetadata_repo.UpsertEnvironmentConfigParams{
		ProjectID:         toolset.ProjectID,
		McpMetadataID:     uuid.MustParse(saved.ID),
		VariableName:      "CUSTOM KEY",
		HeaderDisplayName: conv.ToPGText("Key (production)"),
		ProvidedBy:        "user",
	})
	require.NoError(t, err)

	result, err := ti.service.SetMcpMetadata(ctx, &gen.SetMcpMetadataPayload{
		ToolsetSlug: conv.PtrEmpty(types.Slug(toolset.Slug)),
		EnvironmentConfigs: []*types.McpEnvironmentConfigInput{
			{VariableName: "API_KEY", HeaderDisplayName: nil, ProvidedBy: "user"},
			{VariableName: "CUSTOM KEY", HeaderDisplayName: new("Production Key"), ProvidedBy: "user"},
		},
		SessionToken:     nil,
		ProjectSlugInput: nil,
	})
	require.NoError(t, err)
	require.NotNil(t, result)
}
