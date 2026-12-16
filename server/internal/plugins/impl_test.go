package plugins_test

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/plugins"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/directory"
	directoryrepo "github.com/speakeasy-api/gram/server/internal/directory/repo"
	"github.com/speakeasy-api/gram/server/internal/feature"
	keysrepo "github.com/speakeasy-api/gram/server/internal/keys/repo"
	mcpmetarepo "github.com/speakeasy-api/gram/server/internal/mcpmetadata/repo"
	"github.com/speakeasy-api/gram/server/internal/mcpservers"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/plugins"
	"github.com/speakeasy-api/gram/server/internal/plugins/marketplacetokens/marketplacetokenstest"
	pluginsrepo "github.com/speakeasy-api/gram/server/internal/plugins/repo"
	"github.com/speakeasy-api/gram/server/internal/productfeatures"
	productfeaturesrepo "github.com/speakeasy-api/gram/server/internal/productfeatures/repo"
	projectsrepo "github.com/speakeasy-api/gram/server/internal/projects/repo"
	skillsrepo "github.com/speakeasy-api/gram/server/internal/skills/repo"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	ghclient "github.com/speakeasy-api/gram/server/internal/thirdparty/github"
	toolsetsrepo "github.com/speakeasy-api/gram/server/internal/toolsets/repo"
	"github.com/speakeasy-api/gram/server/internal/urn"
	usersessionsrepo "github.com/speakeasy-api/gram/server/internal/usersessions/repo"
)

// mockGitHubPublisher records calls for testing. Set the *Err fields to
// simulate GitHub-side failures.
type mockGitHubPublisher struct {
	createRepoCalled bool
	createRepoNames  []string
	createRepoErrors []error
	// forRepositoryErr, when set, is returned when a repository is opened by
	// its bound ID.
	forRepositoryErr        error
	scopedRepoID            int64
	scopedRepoName          string
	pushedRepoName          string
	collaboratorRepoName    string
	pushFilesCalled         bool
	addCollaboratorCalled   bool
	getRepoFilesCalled      bool
	collaborators           []string
	collaboratorPermissions []string
	lastPushedFiles         map[string][]byte
	// lastFetchedFiles holds what the last GetRepoFiles returned after its
	// include filter, i.e. the blobs a real client would have downloaded.
	lastFetchedFiles map[string][]byte
	// repoFiles, when set, is returned by GetRepoFiles; otherwise it falls back
	// to lastPushedFiles so a second publish carries the first publish's files.
	repoFiles        map[string][]byte
	createRepoErr    error
	pushFilesErr     error
	getRepoFilesErr  error
	getRepoFilesHook func()
}

func distributeTestSkill(t *testing.T, ctx context.Context, ti *testInstance, pluginID, name string) {
	t.Helper()
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)

	skills := skillsrepo.New(ti.conn)
	skill, err := skills.CreateSkill(ctx, skillsrepo.CreateSkillParams{
		ProjectID:   *authCtx.ProjectID,
		Name:        name,
		DisplayName: name,
		Summary:     pgtype.Text{},
	})
	require.NoError(t, err)
	_, err = skills.CreateSkillVersion(ctx, skillsrepo.CreateSkillVersionParams{
		Content:          "---\nname: " + name + "\ndescription: d\n---\n\nbody\n",
		CanonicalSha256:  uuid.NewString(),
		RawSha256:        uuid.NewString(),
		Description:      pgtype.Text{},
		Metadata:         []byte(`{}`),
		SpecValid:        true,
		ValidationErrors: []byte(`[]`),
		CreatedByUserID:  authCtx.UserID,
		ProjectID:        *authCtx.ProjectID,
		SkillID:          skill.ID,
	})
	require.NoError(t, err)
	_, err = skills.CreateSkillDistribution(ctx, skillsrepo.CreateSkillDistributionParams{
		PluginID:        uuid.NullUUID{UUID: uuid.MustParse(pluginID), Valid: true},
		AssistantID:     uuid.NullUUID{},
		PinnedVersionID: uuid.NullUUID{},
		Channel:         "plugin",
		CreatedByUserID: authCtx.UserID,
		ProjectID:       *authCtx.ProjectID,
		SkillID:         skill.ID,
	})
	require.NoError(t, err)
}

var mockGitHubRepositoryIDs atomic.Int64

func (m *mockGitHubPublisher) CreatePrivateRepository(_ context.Context, _ int64, _, name string) (int64, error) {
	m.createRepoCalled = true
	m.createRepoNames = append(m.createRepoNames, name)
	if len(m.createRepoErrors) > 0 {
		err := m.createRepoErrors[0]
		m.createRepoErrors = m.createRepoErrors[1:]
		if err != nil {
			return 0, err
		}
	}
	if m.createRepoErr != nil {
		return 0, m.createRepoErr
	}
	return mockGitHubRepositoryIDs.Add(1), nil
}

func (m *mockGitHubPublisher) ForRepository(_ context.Context, _, id int64, _, name string) (plugins.GitHubRepository, error) {
	if m.forRepositoryErr != nil {
		return nil, m.forRepositoryErr
	}
	m.scopedRepoID = id
	m.scopedRepoName = name
	return m, nil
}

func (m *mockGitHubPublisher) PushFiles(_ context.Context, _ int64, _, repoName, _, _ string, files map[string][]byte) (string, error) {
	m.pushFilesCalled = true
	m.pushedRepoName = repoName
	m.lastPushedFiles = files
	if m.pushFilesErr != nil {
		return "", m.pushFilesErr
	}
	return "abc123", nil
}

func (m *mockGitHubPublisher) AddCollaborator(_ context.Context, _ int64, _, repoName, username, permission string) error {
	m.addCollaboratorCalled = true
	m.collaboratorRepoName = repoName
	m.collaborators = append(m.collaborators, username)
	m.collaboratorPermissions = append(m.collaboratorPermissions, permission)
	return nil
}

func (m *mockGitHubPublisher) HasDirectCollaborator(_ context.Context, _ int64, _, _ string) (bool, error) {
	return len(m.collaborators) > 0, nil
}

func (m *mockGitHubPublisher) GetRepoFiles(_ context.Context, _ int64, _, _, _ string, include func(path string) bool) (map[string][]byte, error) {
	m.getRepoFilesCalled = true
	if m.getRepoFilesErr != nil {
		return nil, m.getRepoFilesErr
	}
	files := m.repoFiles
	if files == nil {
		files = m.lastPushedFiles
	}
	if files == nil {
		return nil, ghclient.ErrRepoNotFound
	}
	fetched := make(map[string][]byte, len(files))
	for path, content := range files {
		if include == nil || include(path) {
			fetched[path] = content
		}
	}
	m.lastFetchedFiles = fetched
	if m.getRepoFilesHook != nil {
		m.getRepoFilesHook()
	}
	return fetched, nil
}

// GetFileContent serves single files from the same state GetRepoFiles uses, so
// the live-version read in GetPublishStatus sees what was last "pushed".
func (m *mockGitHubPublisher) GetFileContent(_ context.Context, _ int64, _, _, _, path string) ([]byte, error) {
	files := m.repoFiles
	if files == nil {
		files = m.lastPushedFiles
	}
	if content, ok := files[path]; ok {
		return content, nil
	}
	return nil, ghclient.ErrFileNotFound
}

func TestPluginsService_CreatePlugin(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestPluginsService(t)

	result, err := ti.service.CreatePlugin(ctx, &gen.CreatePluginPayload{
		Name: "Engineering Tools",
	})
	require.NoError(t, err)
	require.NotNil(t, result)
	require.False(t, result.AutoCreated)
	require.Equal(t, "Engineering Tools", result.Name)
	require.Equal(t, "engineering-tools", result.Slug)
}

// A new plugin defaults to the org wildcard so it delivers to every member
// (agent.getPlugins scopes delivery by assignment; without a default an
// unassigned plugin would reach no one).
func TestPluginsService_CreatePlugin_DefaultsToWildcardAssignment(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestPluginsService(t)

	created, err := ti.service.CreatePlugin(ctx, &gen.CreatePluginPayload{
		Name: "Defaulted Plugin",
	})
	require.NoError(t, err)

	fetched, err := ti.service.GetPlugin(ctx, &gen.GetPluginPayload{ID: created.ID})
	require.NoError(t, err)
	require.Len(t, fetched.Assignments, 1)
	require.Equal(t, "*", fetched.Assignments[0].PrincipalUrn)
}

func TestPluginsService_CreatePlugin_DuplicateSlugReturnsConflict(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestPluginsService(t)

	_, err := ti.service.CreatePlugin(ctx, &gen.CreatePluginPayload{
		Name: "Duplicate Test",
	})
	require.NoError(t, err)

	_, err = ti.service.CreatePlugin(ctx, &gen.CreatePluginPayload{
		Name: "Duplicate Test",
	})
	require.Error(t, err)

	var oopsErr *oops.ShareableError
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, oops.CodeConflict, oopsErr.Code)
}

// The management API and the Platform MCP share one metadata core, so a slug
// that is not already normalized is refused here with the same sentinel the
// Platform MCP maps into its own refusal.
func TestPluginsService_CreatePlugin_UnnormalizedSlugReturnsBadRequest(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestPluginsService(t)

	_, err := ti.service.CreatePlugin(ctx, &gen.CreatePluginPayload{
		Name: "Unnormalized",
		Slug: new("Not A Slug"),
	})
	var oopsErr *oops.ShareableError
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, oops.CodeBadRequest, oopsErr.Code)
	require.Equal(t, plugins.ErrPluginSlugInvalid.Error(), oopsErr.Error())
}

// plugins.slug holds at most 60 characters. A supplied slug over that is a bad
// request, and a long name has its derived slug cut to fit, rather than either
// failing as a database constraint violation.
func TestPluginsService_CreatePlugin_KeepsSlugWithinTableLimit(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestPluginsService(t)

	_, err := ti.service.CreatePlugin(ctx, &gen.CreatePluginPayload{
		Name: "Long slug",
		Slug: new(strings.Repeat("a", plugins.MaxPluginSlugLength+1)),
	})
	var oopsErr *oops.ShareableError
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, oops.CodeBadRequest, oopsErr.Code)
	require.Equal(t, plugins.ErrPluginSlugTooLong.Error(), oopsErr.Error())

	longName := strings.Repeat("support tools ", 10)
	created, err := ti.service.CreatePlugin(ctx, &gen.CreatePluginPayload{Name: longName})
	require.NoError(t, err)
	require.Equal(t, longName, created.Name)
	require.LessOrEqual(t, len(created.Slug), plugins.MaxPluginSlugLength)
	require.False(t, strings.HasSuffix(created.Slug, "-"))
}

func TestPluginsService_CreatePlugin_ForbiddenWithoutOrgAdmin(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestPluginsService(t)
	ctx = authz.GrantsToContext(ctx, nil)

	_, err := ti.service.CreatePlugin(ctx, &gen.CreatePluginPayload{
		Name: "Forbidden Plugin",
	})
	require.Error(t, err)

	var oopsErr *oops.ShareableError
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, oops.CodeForbidden, oopsErr.Code)
}

func TestPluginsService_GetPlugin(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestPluginsService(t)

	created, err := ti.service.CreatePlugin(ctx, &gen.CreatePluginPayload{
		Name: "Get Test",
	})
	require.NoError(t, err)

	result, err := ti.service.GetPlugin(ctx, &gen.GetPluginPayload{ID: created.ID})
	require.NoError(t, err)
	require.Equal(t, created.ID, result.ID)
	require.Equal(t, "Get Test", result.Name)
}

// API key auth populates ProjectID but leaves ProjectSlug nil
// (server/internal/auth/key.go:168). Non-publish endpoints must still work
// in that mode — only PublishPlugins genuinely needs the slug.
func TestPluginsService_ReadEndpoints_WorkWithoutProjectSlug(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestPluginsService(t)

	created, err := ti.service.CreatePlugin(ctx, &gen.CreatePluginPayload{Name: "API Key Test"})
	require.NoError(t, err)

	// Simulate API key auth by clearing ProjectSlug on the existing context.
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	authCtx.ProjectSlug = nil
	apiKeyCtx := contextvalues.SetAuthContext(ctx, authCtx)

	_, err = ti.service.GetPlugin(apiKeyCtx, &gen.GetPluginPayload{ID: created.ID})
	require.NoError(t, err, "GetPlugin must work with API key auth (nil ProjectSlug)")

	_, err = ti.service.ListPlugins(apiKeyCtx, &gen.ListPluginsPayload{})
	require.NoError(t, err, "ListPlugins must work with API key auth (nil ProjectSlug)")
}

func TestPluginsService_GetPlugin_NotFound(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestPluginsService(t)

	_, err := ti.service.GetPlugin(ctx, &gen.GetPluginPayload{ID: uuid.New().String()})
	require.Error(t, err)

	var oopsErr *oops.ShareableError
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, oops.CodeNotFound, oopsErr.Code)
}

func TestPluginsService_ListPlugins(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestPluginsService(t)

	_, err := ti.service.CreatePlugin(ctx, &gen.CreatePluginPayload{Name: "List A"})
	require.NoError(t, err)
	_, err = ti.service.CreatePlugin(ctx, &gen.CreatePluginPayload{Name: "List B"})
	require.NoError(t, err)

	result, err := ti.service.ListPlugins(ctx, &gen.ListPluginsPayload{})
	require.NoError(t, err)
	require.GreaterOrEqual(t, len(result.Plugins), 2)
	for _, plugin := range result.Plugins {
		require.False(t, plugin.AutoCreated)
	}
}

func TestPluginsService_UpdatePlugin(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestPluginsService(t)

	created, err := ti.service.CreatePlugin(ctx, &gen.CreatePluginPayload{Name: "Before Update"})
	require.NoError(t, err)

	desc := "updated description"
	updated, err := ti.service.UpdatePlugin(ctx, &gen.UpdatePluginPayload{
		ID:          created.ID,
		Name:        "After Update",
		Slug:        created.Slug,
		Description: &desc,
	})
	require.NoError(t, err)
	require.False(t, updated.AutoCreated)
	require.Equal(t, "After Update", updated.Name)
	require.NotNil(t, updated.Description)
	require.Equal(t, "updated description", *updated.Description)
}

func TestPluginsService_UpdatePlugin_DuplicateSlugReturnsConflict(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestPluginsService(t)

	_, err := ti.service.CreatePlugin(ctx, &gen.CreatePluginPayload{Name: "First Plugin"})
	require.NoError(t, err)

	second, err := ti.service.CreatePlugin(ctx, &gen.CreatePluginPayload{Name: "Second Plugin"})
	require.NoError(t, err)

	_, err = ti.service.UpdatePlugin(ctx, &gen.UpdatePluginPayload{
		ID:   second.ID,
		Name: second.Name,
		Slug: "first-plugin", // collides with first
	})
	require.Error(t, err)

	var oopsErr *oops.ShareableError
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, oops.CodeConflict, oopsErr.Code)
}

func TestPluginsService_DeletePlugin(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestPluginsService(t)

	created, err := ti.service.CreatePlugin(ctx, &gen.CreatePluginPayload{Name: "To Delete"})
	require.NoError(t, err)

	err = ti.service.DeletePlugin(ctx, &gen.DeletePluginPayload{ID: created.ID})
	require.NoError(t, err)

	// Should be gone now.
	_, err = ti.service.GetPlugin(ctx, &gen.GetPluginPayload{ID: created.ID})
	require.Error(t, err)

	var oopsErr *oops.ShareableError
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, oops.CodeNotFound, oopsErr.Code)
}

func TestPluginsService_AddPluginServer(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestPluginsService(t)

	plugin, err := ti.service.CreatePlugin(ctx, &gen.CreatePluginPayload{Name: "Server Test"})
	require.NoError(t, err)

	toolset := createTestToolset(t, ctx, ti.conn, "test-toolset")
	server, err := ti.service.AddPluginServer(ctx, &gen.AddPluginServerPayload{
		PluginID:    plugin.ID,
		ToolsetID:   conv.PtrEmpty(toolset.ID.String()),
		DisplayName: conv.PtrEmpty("My Toolset Server"),
		Policy:      "required",
		SortOrder:   0,
	})
	require.NoError(t, err)
	require.Equal(t, "My Toolset Server", server.DisplayName)
	require.Equal(t, "required", server.Policy)
	require.NotNil(t, server.ToolsetID)
	require.Equal(t, toolset.ID.String(), *server.ToolsetID)
	require.NotNil(t, server.McpServerID, "a toolset entry is stored under its canonical server")
	require.Equal(t, toolset.ID.String(), *server.McpServerID)
}

func TestPluginsService_AddPluginServer_McpServerBacked(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestPluginsService(t)

	plugin, err := ti.service.CreatePlugin(ctx, &gen.CreatePluginPayload{Name: "Remote Server Test"})
	require.NoError(t, err)

	mcpServer := createTestMcpServer(t, ctx, ti.conn, "Remote Widget", mcpservers.VisibilityPublic)

	// Omit display_name: it should default to the mcp_server's name.
	server, err := ti.service.AddPluginServer(ctx, &gen.AddPluginServerPayload{
		PluginID:    plugin.ID,
		McpServerID: conv.PtrEmpty(mcpServer.idStr),
		Policy:      "required",
		SortOrder:   0,
	})
	require.NoError(t, err)
	require.Equal(t, "Remote Widget", server.DisplayName)
	require.NotNil(t, server.McpServerID)
	require.Equal(t, mcpServer.idStr, *server.McpServerID)
	require.Nil(t, server.ToolsetID)
}

func TestPluginsService_AddPluginServer_DuplicateToolsetReturnsConflict(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestPluginsService(t)

	plugin, err := ti.service.CreatePlugin(ctx, &gen.CreatePluginPayload{Name: "Dup Toolset"})
	require.NoError(t, err)

	toolset := createTestToolset(t, ctx, ti.conn, "dup-toolset")
	_, err = ti.service.AddPluginServer(ctx, &gen.AddPluginServerPayload{
		PluginID:    plugin.ID,
		ToolsetID:   conv.PtrEmpty(toolset.ID.String()),
		DisplayName: conv.PtrEmpty("First"),
		Policy:      "required",
	})
	require.NoError(t, err)

	// Adding the same toolset again (different display name) hits the
	// plugin_id+toolset_id unique index, not the display-name one.
	_, err = ti.service.AddPluginServer(ctx, &gen.AddPluginServerPayload{
		PluginID:    plugin.ID,
		ToolsetID:   conv.PtrEmpty(toolset.ID.String()),
		DisplayName: conv.PtrEmpty("Second"),
		Policy:      "required",
	})
	require.Error(t, err)
	var oopsErr *oops.ShareableError
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, oops.CodeConflict, oopsErr.Code)
	require.Contains(t, oopsErr.Error(), "already been added")
}

func TestPluginsService_AddPluginServer_DuplicateMcpServerReturnsConflict(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestPluginsService(t)

	plugin, err := ti.service.CreatePlugin(ctx, &gen.CreatePluginPayload{Name: "Dup Remote"})
	require.NoError(t, err)

	mcpServer := createTestMcpServer(t, ctx, ti.conn, "Dup Remote Server", mcpservers.VisibilityPublic)
	_, err = ti.service.AddPluginServer(ctx, &gen.AddPluginServerPayload{
		PluginID:    plugin.ID,
		McpServerID: conv.PtrEmpty(mcpServer.idStr),
		DisplayName: conv.PtrEmpty("First"),
		Policy:      "required",
	})
	require.NoError(t, err)

	// Adding the same mcp_server again (different display name) hits the
	// plugin_id+mcp_server_id unique index, not the display-name one.
	_, err = ti.service.AddPluginServer(ctx, &gen.AddPluginServerPayload{
		PluginID:    plugin.ID,
		McpServerID: conv.PtrEmpty(mcpServer.idStr),
		DisplayName: conv.PtrEmpty("Second"),
		Policy:      "required",
	})
	require.Error(t, err)
	var oopsErr *oops.ShareableError
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, oops.CodeConflict, oopsErr.Code)
	require.Contains(t, oopsErr.Error(), "already been added")
}

func TestPluginsService_AddPluginServer_DuplicateDisplayNameReturnsConflict(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestPluginsService(t)

	plugin, err := ti.service.CreatePlugin(ctx, &gen.CreatePluginPayload{Name: "Dup Name"})
	require.NoError(t, err)

	toolset := createTestToolset(t, ctx, ti.conn, "dup-name-toolset")
	mcpServer := createTestMcpServer(t, ctx, ti.conn, "Dup Name Remote", mcpservers.VisibilityPublic)

	_, err = ti.service.AddPluginServer(ctx, &gen.AddPluginServerPayload{
		PluginID:    plugin.ID,
		ToolsetID:   conv.PtrEmpty(toolset.ID.String()),
		DisplayName: conv.PtrEmpty("Shared Name"),
		Policy:      "required",
	})
	require.NoError(t, err)

	// A different backend reusing the same display name hits the
	// plugin_id+display_name unique index (the default conflict branch).
	_, err = ti.service.AddPluginServer(ctx, &gen.AddPluginServerPayload{
		PluginID:    plugin.ID,
		McpServerID: conv.PtrEmpty(mcpServer.idStr),
		DisplayName: conv.PtrEmpty("Shared Name"),
		Policy:      "required",
	})
	require.Error(t, err)
	var oopsErr *oops.ShareableError
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, oops.CodeConflict, oopsErr.Code)
	require.Contains(t, oopsErr.Error(), "display name already exists")
}

func TestPluginsService_AddPluginServer_RequiresExactlyOneBackend(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestPluginsService(t)

	plugin, err := ti.service.CreatePlugin(ctx, &gen.CreatePluginPayload{Name: "XOR Test"})
	require.NoError(t, err)

	toolset := createTestToolset(t, ctx, ti.conn, "xor-toolset")
	mcpServer := createTestMcpServer(t, ctx, ti.conn, "XOR Remote", mcpservers.VisibilityPublic)

	// Neither backend provided.
	_, err = ti.service.AddPluginServer(ctx, &gen.AddPluginServerPayload{
		PluginID:    plugin.ID,
		DisplayName: conv.PtrEmpty("No Backend"),
		Policy:      "required",
	})
	require.Error(t, err)
	var noBackendErr *oops.ShareableError
	require.ErrorAs(t, err, &noBackendErr)
	require.Equal(t, oops.CodeBadRequest, noBackendErr.Code)

	// Both backends provided.
	_, err = ti.service.AddPluginServer(ctx, &gen.AddPluginServerPayload{
		PluginID:    plugin.ID,
		ToolsetID:   conv.PtrEmpty(toolset.ID.String()),
		McpServerID: conv.PtrEmpty(mcpServer.idStr),
		DisplayName: conv.PtrEmpty("Both Backends"),
		Policy:      "required",
	})
	require.Error(t, err)
	var bothErr *oops.ShareableError
	require.ErrorAs(t, err, &bothErr)
	require.Equal(t, oops.CodeBadRequest, bothErr.Code)
}

func TestPluginsService_AddPluginServer_RejectsDisabledMcpServer(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestPluginsService(t)

	plugin, err := ti.service.CreatePlugin(ctx, &gen.CreatePluginPayload{Name: "Disabled Remote Test"})
	require.NoError(t, err)

	mcpServer := createTestMcpServer(t, ctx, ti.conn, "Disabled Remote", mcpservers.VisibilityDisabled)

	_, err = ti.service.AddPluginServer(ctx, &gen.AddPluginServerPayload{
		PluginID:    plugin.ID,
		McpServerID: conv.PtrEmpty(mcpServer.idStr),
		DisplayName: conv.PtrEmpty("Disabled Server"),
		Policy:      "required",
	})
	require.Error(t, err)
	var oopsErr *oops.ShareableError
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, oops.CodeBadRequest, oopsErr.Code)
}

func TestPluginsService_AddPluginServer_RejectsMcpServerWithoutEndpoint(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestPluginsService(t)

	plugin, err := ti.service.CreatePlugin(ctx, &gen.CreatePluginPayload{Name: "No Endpoint Test"})
	require.NoError(t, err)

	mcpServer := createTestMcpServerWithEndpoint(t, ctx, ti.conn, "No Endpoint Remote", mcpservers.VisibilityPublic, false)

	_, err = ti.service.AddPluginServer(ctx, &gen.AddPluginServerPayload{
		PluginID:    plugin.ID,
		McpServerID: conv.PtrEmpty(mcpServer.idStr),
		DisplayName: conv.PtrEmpty("No Endpoint Server"),
		Policy:      "required",
	})
	require.Error(t, err)
	var oopsErr *oops.ShareableError
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, oops.CodeBadRequest, oopsErr.Code)
}

func TestPluginsService_AddPluginServer_UnproxiedBackedWithoutEndpointSucceeds(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestPluginsService(t)

	plugin, err := ti.service.CreatePlugin(ctx, &gen.CreatePluginPayload{Name: "Unproxied Test"})
	require.NoError(t, err)

	// Unproxied servers are never proxied, so they never gain an
	// mcp_endpoints row. AddPluginServer must not reject them for lacking one
	// the way it would a remote- or toolset-backed server.
	mcpServer := createTestUnproxiedMcpServer(t, ctx, ti.conn, "Unproxied Widget", mcpservers.VisibilityPublic)

	server, err := ti.service.AddPluginServer(ctx, &gen.AddPluginServerPayload{
		PluginID:    plugin.ID,
		McpServerID: conv.PtrEmpty(mcpServer.idStr),
		Policy:      "required",
		SortOrder:   0,
	})
	require.NoError(t, err)
	require.Equal(t, "Unproxied Widget", server.DisplayName)
	require.NotNil(t, server.McpServerID)
	require.Equal(t, mcpServer.idStr, *server.McpServerID)
}

func TestPluginsService_RemovePluginServer_McpServerBacked(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestPluginsService(t)

	plugin, err := ti.service.CreatePlugin(ctx, &gen.CreatePluginPayload{Name: "Remove Remote Test"})
	require.NoError(t, err)

	mcpServer := createTestMcpServer(t, ctx, ti.conn, "Removable Remote", mcpservers.VisibilityPublic)
	server, err := ti.service.AddPluginServer(ctx, &gen.AddPluginServerPayload{
		PluginID:    plugin.ID,
		McpServerID: conv.PtrEmpty(mcpServer.idStr),
		DisplayName: conv.PtrEmpty("Removable Server"),
		Policy:      "required",
	})
	require.NoError(t, err)

	err = ti.service.RemovePluginServer(ctx, &gen.RemovePluginServerPayload{
		ID:       server.ID,
		PluginID: plugin.ID,
	})
	require.NoError(t, err)

	// The server is gone from the plugin.
	fetched, err := ti.service.GetPlugin(ctx, &gen.GetPluginPayload{ID: plugin.ID})
	require.NoError(t, err)
	require.Empty(t, fetched.Servers)
}

func TestPluginsService_UpdatePluginServer_VerifiesOwnership(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestPluginsService(t)

	plugin, err := ti.service.CreatePlugin(ctx, &gen.CreatePluginPayload{Name: "Ownership Test"})
	require.NoError(t, err)

	toolset := createTestToolset(t, ctx, ti.conn, "ownership-toolset")
	server, err := ti.service.AddPluginServer(ctx, &gen.AddPluginServerPayload{
		PluginID:    plugin.ID,
		ToolsetID:   conv.PtrEmpty(toolset.ID.String()),
		DisplayName: conv.PtrEmpty("My Server"),
		Policy:      "required",
		SortOrder:   0,
	})
	require.NoError(t, err)

	// Try to update with a non-existent plugin ID — should fail.
	_, err = ti.service.UpdatePluginServer(ctx, &gen.UpdatePluginServerPayload{
		ID:          server.ID,
		PluginID:    uuid.New().String(),
		DisplayName: "Hacked",
		Policy:      "required",
		SortOrder:   0,
	})
	require.Error(t, err)

	var oopsErr *oops.ShareableError
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, oops.CodeNotFound, oopsErr.Code)
}

func TestPluginsService_RemovePluginServer_VerifiesOwnership(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestPluginsService(t)

	plugin, err := ti.service.CreatePlugin(ctx, &gen.CreatePluginPayload{Name: "Remove Ownership"})
	require.NoError(t, err)

	toolset := createTestToolset(t, ctx, ti.conn, "remove-toolset")
	server, err := ti.service.AddPluginServer(ctx, &gen.AddPluginServerPayload{
		PluginID:    plugin.ID,
		ToolsetID:   conv.PtrEmpty(toolset.ID.String()),
		DisplayName: conv.PtrEmpty("My Server"),
		Policy:      "required",
		SortOrder:   0,
	})
	require.NoError(t, err)

	// Try to remove with a non-existent plugin ID — should fail.
	err = ti.service.RemovePluginServer(ctx, &gen.RemovePluginServerPayload{
		ID:       server.ID,
		PluginID: uuid.New().String(),
	})
	require.Error(t, err)

	var oopsErr *oops.ShareableError
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, oops.CodeNotFound, oopsErr.Code)
}

func TestPluginsService_SetPluginAssignments(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestPluginsService(t)

	plugin, err := ti.service.CreatePlugin(ctx, &gen.CreatePluginPayload{Name: "Assignment Test"})
	require.NoError(t, err)
	engineeringRole := createTestRolePrincipal(t, ctx, ti, "engineering")
	gtmRole := createTestRolePrincipal(t, ctx, ti, "gtm")

	// Set initial assignments.
	result, err := ti.service.SetPluginAssignments(ctx, &gen.SetPluginAssignmentsPayload{
		PluginID:      plugin.ID,
		PrincipalUrns: []string{engineeringRole, gtmRole},
	})
	require.NoError(t, err)
	require.Len(t, result.Assignments, 2)

	// Replace with different assignments.
	result, err = ti.service.SetPluginAssignments(ctx, &gen.SetPluginAssignmentsPayload{
		PluginID:      plugin.ID,
		PrincipalUrns: []string{"*"},
	})
	require.NoError(t, err)
	require.Len(t, result.Assignments, 1)
	require.Equal(t, "*", result.Assignments[0].PrincipalUrn)

	// Verify old assignments are gone by fetching the plugin.
	fetched, err := ti.service.GetPlugin(ctx, &gen.GetPluginPayload{ID: plugin.ID})
	require.NoError(t, err)
	require.Len(t, fetched.Assignments, 1)
}

func TestPluginsService_SetPluginAssignments_NormalizesAndDeduplicatesPrincipalURNs(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestPluginsService(t)

	plugin, err := ti.service.CreatePlugin(ctx, &gen.CreatePluginPayload{Name: "Dedupe Assignment Test"})
	require.NoError(t, err)
	engineeringRole := createTestRolePrincipal(t, ctx, ti, "engineering")

	result, err := ti.service.SetPluginAssignments(ctx, &gen.SetPluginAssignmentsPayload{
		PluginID: plugin.ID,
		PrincipalUrns: []string{
			"email:Dev@Acme.Corp",
			"email:dev@acme.corp",
			engineeringRole,
			engineeringRole,
			"*",
			"*",
		},
	})
	require.NoError(t, err)
	require.Len(t, result.Assignments, 3)
	require.Equal(t, "email:dev@acme.corp", result.Assignments[0].PrincipalUrn)
	require.Equal(t, engineeringRole, result.Assignments[1].PrincipalUrn)
	require.Equal(t, "*", result.Assignments[2].PrincipalUrn)

	fetched, err := ti.service.GetPlugin(ctx, &gen.GetPluginPayload{ID: plugin.ID})
	require.NoError(t, err)
	require.Len(t, fetched.Assignments, 3)
}

func TestPluginsService_SetPluginAssignments_PreservesUnavailableDirectoryAssignments(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestPluginsService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)

	plugin, err := ti.service.CreatePlugin(ctx, &gen.CreatePluginPayload{Name: "Unavailable Assignment"})
	require.NoError(t, err)

	now := time.Now().UTC()
	groupWorkOSID := uuid.NewString()
	directoryRepo := directoryrepo.New(ti.conn)
	groupID, err := directoryRepo.UpsertDirectoryGroup(ctx, directoryrepo.UpsertDirectoryGroupParams{
		OrganizationID:         authCtx.ActiveOrganizationID,
		WorkosDirectoryGroupID: groupWorkOSID,
		Name:                   "Unavailable",
		Attributes:             []byte(`{}`),
		WorkosCreatedAt:        conv.ToPGTimestamptz(now),
		WorkosUpdatedAt:        conv.ToPGTimestamptz(now),
		WorkosLastEventID:      conv.ToPGTextEmpty(""),
	})
	require.NoError(t, err)

	principal := directory.GroupPrincipal(groupID)
	_, err = ti.service.SetPluginAssignments(ctx, &gen.SetPluginAssignmentsPayload{
		PluginID:      plugin.ID,
		PrincipalUrns: []string{principal},
	})
	require.NoError(t, err)

	_, err = directoryRepo.DeleteDirectoryGroupByWorkOSID(ctx, directoryrepo.DeleteDirectoryGroupByWorkOSIDParams{
		OrganizationID:         authCtx.ActiveOrganizationID,
		WorkosDeletedAt:        conv.ToPGTimestamptz(now),
		WorkosLastEventID:      conv.ToPGTextEmpty(""),
		WorkosDirectoryGroupID: groupWorkOSID,
	})
	require.NoError(t, err)

	result, err := ti.service.SetPluginAssignments(ctx, &gen.SetPluginAssignmentsPayload{
		PluginID:      plugin.ID,
		PrincipalUrns: []string{principal},
	})
	require.NoError(t, err)
	require.Equal(t, principal, result.Assignments[0].PrincipalUrn)

	result, err = ti.service.SetPluginAssignments(ctx, &gen.SetPluginAssignmentsPayload{PluginID: plugin.ID})
	require.NoError(t, err)
	require.Empty(t, result.Assignments)
}

func TestPluginsService_SetPluginAssignments_CanonicalizesDirectoryAttributePrincipal(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestPluginsService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)

	plugin, err := ti.service.CreatePlugin(ctx, &gen.CreatePluginPayload{Name: "Attribute Assignment"})
	require.NoError(t, err)

	now := time.Now().UTC()
	_, err = directoryrepo.New(ti.conn).UpsertDirectoryUser(ctx, directoryrepo.UpsertDirectoryUserParams{
		OrganizationID:        authCtx.ActiveOrganizationID,
		UserID:                conv.ToPGTextEmpty(""),
		WorkosDirectoryUserID: uuid.NewString(),
		Email:                 conv.ToPGText("member@example.com"),
		Attributes:            []byte(`{"department":"engineering"}`),
		WorkosCreatedAt:       conv.ToPGTimestamptz(now),
		WorkosUpdatedAt:       conv.ToPGTimestamptz(now),
		WorkosLastEventID:     conv.ToPGTextEmpty(""),
		RestoreDeleted:        true,
	})
	require.NoError(t, err)

	result, err := ti.service.SetPluginAssignments(ctx, &gen.SetPluginAssignmentsPayload{
		PluginID:      plugin.ID,
		PrincipalUrns: []string{"directory_attribute:ZGVwYXJ0bWVudB:ZW5naW5lZXJpbmd"},
	})
	require.NoError(t, err)
	require.Equal(t, directory.AttributePrincipal("department", "engineering"), result.Assignments[0].PrincipalUrn)
}

func TestPluginsService_SetPluginAssignments_PreservesLegacyDirectoryAttributePrincipal(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestPluginsService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)

	plugin, err := ti.service.CreatePlugin(ctx, &gen.CreatePluginPayload{Name: "Legacy Attribute Assignment"})
	require.NoError(t, err)

	legacyPrincipal := "directory_attribute:ZGVwYXJ0bWVudB:ZW5naW5lZXJpbmd"
	_, err = pluginsrepo.New(ti.conn).AddPluginAssignment(ctx, pluginsrepo.AddPluginAssignmentParams{
		PluginID:       uuid.MustParse(plugin.ID),
		OrganizationID: authCtx.ActiveOrganizationID,
		PrincipalUrn:   legacyPrincipal,
	})
	require.NoError(t, err)

	principal := directory.AttributePrincipal("department", "engineering")
	result, err := ti.service.SetPluginAssignments(ctx, &gen.SetPluginAssignmentsPayload{
		PluginID:      plugin.ID,
		PrincipalUrns: []string{principal},
	})
	require.NoError(t, err)
	require.Equal(t, principal, result.Assignments[0].PrincipalUrn)
}

func TestPluginsService_SetPluginAssignments_ZeroPluginIDReturnsBadRequest(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestPluginsService(t)

	_, err := ti.service.SetPluginAssignments(ctx, &gen.SetPluginAssignmentsPayload{
		PluginID:      uuid.Nil.String(),
		PrincipalUrns: []string{"*"},
	})
	require.Error(t, err)

	var oopsErr *oops.ShareableError
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, oops.CodeBadRequest, oopsErr.Code)
}

func TestPluginsService_SetPluginAssignments_NonExistentPluginReturnsNotFound(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestPluginsService(t)

	_, err := ti.service.SetPluginAssignments(ctx, &gen.SetPluginAssignmentsPayload{
		PluginID:      uuid.New().String(),
		PrincipalUrns: []string{"*"},
	})
	require.Error(t, err)

	var oopsErr *oops.ShareableError
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, oops.CodeNotFound, oopsErr.Code)
}

func TestPluginsService_SetPluginAssignments_InvalidURNReturnsBadRequest(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestPluginsService(t)

	plugin, err := ti.service.CreatePlugin(ctx, &gen.CreatePluginPayload{Name: "URN Validation"})
	require.NoError(t, err)

	_, err = ti.service.SetPluginAssignments(ctx, &gen.SetPluginAssignmentsPayload{
		PluginID:      plugin.ID,
		PrincipalUrns: []string{"not a valid urn"},
	})
	require.Error(t, err)

	var oopsErr *oops.ShareableError
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, oops.CodeBadRequest, oopsErr.Code)
}

func TestPluginsService_SetPluginAssignments_AgentURNReturnsBadRequest(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestPluginsService(t)

	plugin, err := ti.service.CreatePlugin(ctx, &gen.CreatePluginPayload{Name: "Agent URN Validation"})
	require.NoError(t, err)

	_, err = ti.service.SetPluginAssignments(ctx, &gen.SetPluginAssignmentsPayload{
		PluginID:      plugin.ID,
		PrincipalUrns: []string{"agent:" + uuid.NewString()},
	})
	require.Error(t, err)

	var oopsErr *oops.ShareableError
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, oops.CodeBadRequest, oopsErr.Code)
}

func TestPluginsService_SetPluginAssignments_SystemURNReturnsBadRequest(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestPluginsService(t)

	plugin, err := ti.service.CreatePlugin(ctx, &gen.CreatePluginPayload{Name: "System URN Validation"})
	require.NoError(t, err)

	_, err = ti.service.SetPluginAssignments(ctx, &gen.SetPluginAssignmentsPayload{
		PluginID:      plugin.ID,
		PrincipalUrns: []string{urn.NewSystemPrincipal("issuer-metadata-refresh").String()},
	})
	require.Error(t, err)

	var oopsErr *oops.ShareableError
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, oops.CodeBadRequest, oopsErr.Code)
}

func TestPluginsService_SetPluginAssignments_WorkloadURNReturnsBadRequest(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestPluginsService(t)

	plugin, err := ti.service.CreatePlugin(ctx, &gen.CreatePluginPayload{Name: "Workload URN Validation"})
	require.NoError(t, err)

	_, err = ti.service.SetPluginAssignments(ctx, &gen.SetPluginAssignmentsPayload{
		PluginID:      plugin.ID,
		PrincipalUrns: []string{urn.NewWorkloadPrincipal(uuid.New(), "repo:acme/api:ref:refs/heads/main").String()},
	})
	require.Error(t, err)

	var oopsErr *oops.ShareableError
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, oops.CodeBadRequest, oopsErr.Code)
}

func TestPluginsService_SetPluginAssignments_LegacyRoleURNReturnsBadRequest(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestPluginsService(t)

	plugin, err := ti.service.CreatePlugin(ctx, &gen.CreatePluginPayload{Name: "Legacy Role URN Validation"})
	require.NoError(t, err)

	_, err = ti.service.SetPluginAssignments(ctx, &gen.SetPluginAssignmentsPayload{
		PluginID:      plugin.ID,
		PrincipalUrns: []string{"role:engineering"},
	})
	require.Error(t, err)

	var oopsErr *oops.ShareableError
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, oops.CodeBadRequest, oopsErr.Code)
}

func TestPluginsService_SetPluginAssignments_UnknownRoleURNReturnsBadRequest(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestPluginsService(t)

	plugin, err := ti.service.CreatePlugin(ctx, &gen.CreatePluginPayload{Name: "Unknown Role URN Validation"})
	require.NoError(t, err)

	_, err = ti.service.SetPluginAssignments(ctx, &gen.SetPluginAssignmentsPayload{
		PluginID:      plugin.ID,
		PrincipalUrns: []string{"role:organization:" + uuid.NewString()},
	})
	require.Error(t, err)

	var oopsErr *oops.ShareableError
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, oops.CodeBadRequest, oopsErr.Code)
}

func TestPluginsService_DownloadPluginPackage(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestPluginsService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	_ = authCtx

	plugin, err := ti.service.CreatePlugin(ctx, &gen.CreatePluginPayload{Name: "Download Test"})
	require.NoError(t, err)

	result, body, err := ti.service.DownloadPluginPackage(ctx, &gen.DownloadPluginPackagePayload{
		PluginID: plugin.ID,
		Platform: "claude",
	})
	require.NoError(t, err)
	require.Equal(t, "application/zip", result.ContentType)
	require.Contains(t, result.ContentDisposition, "download-test.zip")
	require.NotNil(t, body)
	require.NoError(t, body.Close())
}

func TestPluginsService_DownloadObservabilityPluginVibe(t *testing.T) { //nolint:paralleltest // Writes the pinnedHooksBinaryVersion package var.
	plugins.SetReleasedHooksProvidersForTest(t, []string{"pi", plugins.VibeProviderSlugForTest})

	ctx, ti := newTestPluginsService(t)

	result, body, err := ti.service.DownloadObservabilityPlugin(ctx, &gen.DownloadObservabilityPluginPayload{Platform: "vibe"})
	require.NoError(t, err)
	require.Equal(t, "application/zip", result.ContentType)
	require.Contains(t, result.ContentDisposition, `filename="observability-vibe.zip"`)

	files := readZipFiles(t, body)
	hooksTOML, ok := files["ai.mistral.vibe/hooks.toml"]
	require.True(t, ok, "vibe download must ship ai.mistral.vibe/hooks.toml at the ZIP root")
	require.Contains(t, string(hooksTOML), "--provider=vibe")
	for _, name := range []string{"plugin.json", "speakeasy.json", "hooks/bootstrap.sh"} {
		require.Contains(t, files, name, "vibe download must ship %s", name)
	}
}

// A project that turned observability off is refused with a bad request whose
// message says how to turn it back on: the dashboard shows that message as the
// download's error. The refusal must not store a hooks key row.
func TestPluginsService_DownloadObservabilityPlugin_RejectsDisabledObservability(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestPluginsService(t)

	disabled := false
	_, err := ti.service.UpdateMarketplaceSettings(ctx, &gen.UpdateMarketplaceSettingsPayload{
		MarketplaceName:      nil,
		ObservabilityEnabled: &disabled,
		SessionToken:         nil,
		ProjectSlugInput:     nil,
	})
	require.NoError(t, err)

	_, _, err = ti.service.DownloadObservabilityPlugin(ctx, &gen.DownloadObservabilityPluginPayload{Platform: "pi"})
	require.Error(t, err)

	var oopsErr *oops.ShareableError
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, oops.CodeBadRequest, oopsErr.Code)
	require.Contains(t, oopsErr.Error(), "Turn on the observability plugin")

	require.Empty(t, listHooksKeys(t, ctx, ti.conn), "a refused download must not store a hooks key")
}

// platform=vibe download is a failed precondition — not a 500 — when the
// pinned release lacks the vibe provider or the org name breaks the AP1.0
// name schema, and neither shape may store a hooks key row. Not parallel:
// the provider shape reads the releasedHooksProviders package var.
func TestPluginsService_DownloadObservabilityPluginVibeGateFailures(t *testing.T) { //nolint:paralleltest // Reads releasedHooksProviders, which sibling tests write.
	ctx, ti := newTestPluginsService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)

	countKeys := func() int {
		t.Helper()
		keys, err := keysrepo.New(ti.conn).ListAPIKeysByOrganization(ctx, authCtx.ActiveOrganizationID)
		require.NoError(t, err)
		return len(keys)
	}
	requireOopsCode := func(err error, code oops.Code, msgPart string) {
		t.Helper()
		var shareable *oops.ShareableError
		require.ErrorAs(t, err, &shareable)
		require.Equal(t, code, shareable.Code)
		require.Contains(t, err.Error(), msgPart)
	}

	// Shape 1: the pinned release does not carry the vibe provider. The test
	// closes the gate itself, so it holds whatever the checked-in pin carries.
	plugins.SetReleasedHooksProvidersForTest(t, []string{"pi"})
	before := countKeys()
	_, _, err := ti.service.DownloadObservabilityPlugin(ctx, &gen.DownloadObservabilityPluginPayload{Platform: "vibe"})
	requireOopsCode(err, oops.CodeFailedPrecondition, "does not carry the vibe provider")
	require.Equal(t, before, countKeys(), "a gated download must not store a hooks key")

	// Shapes 2 and 3: the provider is released, but the org name produces an
	// invalid manifest name (80 chars, or no ASCII letters/digits at all).
	plugins.SetReleasedHooksProvidersForTest(t, []string{"pi", plugins.VibeProviderSlugForTest})
	for _, name := range []string{strings.Repeat("a", 80), "*** ***"} {
		renameOrganization(t, ctx, ti.conn, authCtx.ActiveOrganizationID, name)
		before = countKeys()
		_, _, err = ti.service.DownloadObservabilityPlugin(ctx, &gen.DownloadObservabilityPluginPayload{Platform: "vibe"})
		requireOopsCode(err, oops.CodeFailedPrecondition, "name schema")
		require.Equal(t, before, countKeys(), "a name-gated download must not store a hooks key")
	}

	// platform=claude is unaffected by the vibe gate.
	renameOrganization(t, ctx, ti.conn, authCtx.ActiveOrganizationID, strings.Repeat("a", 80))
	_, _, err = ti.service.DownloadObservabilityPlugin(ctx, &gen.DownloadObservabilityPluginPayload{Platform: "claude"})
	require.NoError(t, err)
}

func TestPluginsService_DownloadCodexInstallScriptConfiguresOTELSignals(t *testing.T) {
	t.Parallel()

	mock := &mockGitHubPublisher{}
	ctx, ti := newTestPluginsServiceWithGitHub(t, mock)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	require.NotNil(t, authCtx.ProjectID)
	require.NotNil(t, authCtx.ProjectSlug)

	hooksVersion, err := plugins.CurrentHooksGeneratorVersion()
	require.NoError(t, err)
	// Model a successfully published package, not merely desired opt-in.
	_, err = pluginsrepo.New(ti.conn).UpsertGitHubConnection(ctx, pluginsrepo.UpsertGitHubConnectionParams{
		ProjectID:                *authCtx.ProjectID,
		InstallationID:           12345,
		RepoOwner:                "test-owner",
		RepoName:                 "test-marketplace",
		PublishedMcpFingerprints: []byte(`{}`),
		PublishedHooksVersion:    pgtype.Text{String: fmt.Sprintf("%d", hooksVersion), Valid: true},
		PublishedHooksConfig:     []byte(`{"install_fail_open":false}`),
	})
	require.NoError(t, err)
	require.NoError(t, pluginsrepo.New(ti.conn).InsertPluginRepositoryBinding(ctx, pluginsrepo.InsertPluginRepositoryBindingParams{
		ProjectID: *authCtx.ProjectID, RepositoryID: mockGitHubRepositoryIDs.Add(1), RepoOwner: "test-owner", RepoName: "test-marketplace", InstallationID: 12345,
	}))
	marketplacetokenstest.Plant(t, ti.conn, *authCtx.ProjectID, "marketplace-token")

	result, body, err := ti.service.DownloadCodexInstallScript(ctx, &gen.DownloadCodexInstallScriptPayload{})
	require.NoError(t, err)
	require.Equal(t, "text/x-shellscript", result.ContentType)
	script, err := io.ReadAll(body)
	require.NoError(t, err)
	require.NoError(t, body.Close())

	scriptText := string(script)
	require.Contains(t, scriptText, `OTEL_ENDPOINT_BASE = "https://app.getgram.ai/otel/v1"`)
	require.Contains(t, scriptText, fmt.Sprintf("OTEL_PROJECT = %q", *authCtx.ProjectSlug))
	require.Contains(t, scriptText, `OTEL_API_KEY = "gram_local_`)

	home := t.TempDir()
	binDir := filepath.Join(home, "bin")
	require.NoError(t, os.MkdirAll(binDir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(binDir, "codex"), []byte("#!/bin/sh\nexit 0\n"), 0o755))

	cmd := exec.CommandContext(t.Context(), "bash")
	cmd.Stdin = bytes.NewReader(script)
	cmd.Env = append(os.Environ(),
		"HOME="+home,
		"CODEX_HOME="+filepath.Join(home, ".codex"),
		"PATH="+binDir+string(os.PathListSeparator)+os.Getenv("PATH"),
	)
	output, err := cmd.CombinedOutput()
	require.NoError(t, err, "run downloaded install script: %s", output)

	config, err := os.ReadFile(filepath.Join(home, ".codex", "config.toml"))
	require.NoError(t, err)
	configText := string(config)
	require.Contains(t, configText, "[otel]\nenvironment = \"prod\"")
	for table, signal := range map[string]string{
		"[otel.exporter.otlp-http]":         "logs",
		"[otel.trace_exporter.otlp-http]":   "traces",
		"[otel.metrics_exporter.otlp-http]": "metrics",
	} {
		require.Contains(t, configText, table)
		require.Contains(t, configText, `endpoint = "https://app.getgram.ai/otel/v1/`+signal+`"`)
	}
}

func TestPluginsService_AgentPluginCompatibilityIsConsistent(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestPluginsService(t)
	created, err := ti.service.CreatePlugin(ctx, &gen.CreatePluginPayload{Name: "Portable Empty"})
	require.NoError(t, err)
	require.True(t, created.AgentPluginsV1Compatible)

	fetched, err := ti.service.GetPlugin(ctx, &gen.GetPluginPayload{ID: created.ID})
	require.NoError(t, err)
	require.True(t, fetched.AgentPluginsV1Compatible)

	updated, err := ti.service.UpdatePlugin(ctx, &gen.UpdatePluginPayload{ID: created.ID, Name: "Portable Empty", Slug: created.Slug})
	require.NoError(t, err)
	require.True(t, updated.AgentPluginsV1Compatible)

	listed, err := ti.service.ListPlugins(ctx, &gen.ListPluginsPayload{})
	require.NoError(t, err)
	for _, plugin := range listed.Plugins {
		if plugin.ID == created.ID {
			require.True(t, plugin.AgentPluginsV1Compatible)
			return
		}
	}
	require.Fail(t, "created plugin missing from list")
}

func TestPluginsService_DownloadAgentPluginFailsClosed(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestPluginsService(t)
	plugin, err := ti.service.CreatePlugin(ctx, &gen.CreatePluginPayload{Name: "Private Download"})
	require.NoError(t, err)
	toolset := createTestToolset(t, ctx, ti.conn, "private-download")
	_, err = ti.service.AddPluginServer(ctx, &gen.AddPluginServerPayload{PluginID: plugin.ID, ToolsetID: conv.PtrEmpty(toolset.ID.String()), Policy: "required", SortOrder: 0})
	require.NoError(t, err)

	result, body, err := ti.service.DownloadPluginPackage(ctx, &gen.DownloadPluginPackagePayload{PluginID: plugin.ID, Platform: "agent-plugin"})
	require.Error(t, err)
	require.Nil(t, result)
	require.Nil(t, body)
	var oopsErr *oops.ShareableError
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, oops.CodeFailedPrecondition, oopsErr.Code)
	require.Equal(t, "plugin is not compatible with Agent Plugins 1.0", oopsErr.Error())
}

func TestPluginsService_DownloadAgentPluginIsFlatAndKeyless(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestPluginsService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	keysBefore := countPluginHooksKeys(t, ctx, ti.conn, authCtx.ActiveOrganizationID)

	plugin, err := ti.service.CreatePlugin(ctx, &gen.CreatePluginPayload{Name: "Portable Download"})
	require.NoError(t, err)
	result, body, err := ti.service.DownloadPluginPackage(ctx, &gen.DownloadPluginPackagePayload{PluginID: plugin.ID, Platform: "agent-plugin"})
	require.NoError(t, err)
	require.Equal(t, "application/zip", result.ContentType)
	archive, err := io.ReadAll(body)
	require.NoError(t, err)
	require.NoError(t, body.Close())
	require.Equal(t, keysBefore, countPluginHooksKeys(t, ctx, ti.conn, authCtx.ActiveOrganizationID))

	zr, err := zip.NewReader(bytes.NewReader(archive), int64(len(archive)))
	require.NoError(t, err)
	paths := make([]string, 0, len(zr.File))
	var contents bytes.Buffer
	for _, file := range zr.File {
		paths = append(paths, file.Name)
		entry, err := file.Open()
		require.NoError(t, err)
		_, err = io.Copy(&contents, entry)
		require.NoError(t, err)
		require.NoError(t, entry.Close())
	}
	require.Equal(t, []string{"mcp.json", "plugin.json"}, paths)
	require.NotContains(t, contents.String(), "Authorization")
	require.NotContains(t, contents.String(), "hooks_api_key")
}

func TestPluginsService_DirectToolsetUserConfigFailsClosed(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestPluginsService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	plugin, err := ti.service.CreatePlugin(ctx, &gen.CreatePluginPayload{Name: "User Config"})
	require.NoError(t, err)
	toolset := createTestToolset(t, ctx, ti.conn, "user-config")
	setTestToolsetVisibility(t, ctx, ti.conn, toolset, mcpservers.VisibilityPublic)

	metadata, err := mcpmetarepo.New(ti.conn).UpsertMetadataByMcpServerID(ctx, mcpmetarepo.UpsertMetadataByMcpServerIDParams{
		McpServerID:               toolset.ID,
		ProjectID:                 *authCtx.ProjectID,
		ExternalDocumentationUrl:  pgtype.Text{},
		ExternalDocumentationText: pgtype.Text{},
		LogoID:                    uuid.NullUUID{},
		Instructions:              pgtype.Text{},
		DefaultEnvironmentID:      uuid.NullUUID{},
		InstallationOverrideUrl:   pgtype.Text{},
	})
	require.NoError(t, err)
	_, err = mcpmetarepo.New(ti.conn).UpsertEnvironmentConfig(ctx, mcpmetarepo.UpsertEnvironmentConfigParams{
		ProjectID:         *authCtx.ProjectID,
		McpMetadataID:     metadata.ID,
		VariableName:      "USER_TOKEN",
		HeaderDisplayName: pgtype.Text{},
		ProvidedBy:        "user",
	})
	require.NoError(t, err)
	_, err = ti.service.AddPluginServer(ctx, &gen.AddPluginServerPayload{
		PluginID:  plugin.ID,
		ToolsetID: conv.PtrEmpty(toolset.ID.String()),
		Policy:    "required",
		SortOrder: 0,
	})
	require.NoError(t, err)

	plugin, err = ti.service.GetPlugin(ctx, &gen.GetPluginPayload{ID: plugin.ID})
	require.NoError(t, err)
	require.False(t, plugin.AgentPluginsV1Compatible)
}

func TestPluginsService_TombstonedAttachmentIsNotIntended(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestPluginsService(t)
	plugin, err := ti.service.CreatePlugin(ctx, &gen.CreatePluginPayload{Name: "Removed Private Server"})
	require.NoError(t, err)
	toolset := createTestToolset(t, ctx, ti.conn, "removed-private-server")
	server, err := ti.service.AddPluginServer(ctx, &gen.AddPluginServerPayload{PluginID: plugin.ID, ToolsetID: conv.PtrEmpty(toolset.ID.String()), Policy: "required", SortOrder: 0})
	require.NoError(t, err)

	fetched, err := ti.service.GetPlugin(ctx, &gen.GetPluginPayload{ID: plugin.ID})
	require.NoError(t, err)
	require.False(t, fetched.AgentPluginsV1Compatible)

	require.NoError(t, ti.service.RemovePluginServer(ctx, &gen.RemovePluginServerPayload{ID: server.ID, PluginID: plugin.ID}))
	fetched, err = ti.service.GetPlugin(ctx, &gen.GetPluginPayload{ID: plugin.ID})
	require.NoError(t, err)
	require.True(t, fetched.AgentPluginsV1Compatible)
}

func TestPluginsService_McpServerCompatibilityFailsClosed(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestPluginsService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	require.NotNil(t, authCtx.ProjectID)

	privatePlugin, err := ti.service.CreatePlugin(ctx, &gen.CreatePluginPayload{Name: "Private MCP Server"})
	require.NoError(t, err)
	privateServer := createTestMcpServer(t, ctx, ti.conn, "Private MCP Server", mcpservers.VisibilityPrivate)
	_, err = ti.service.AddPluginServer(ctx, &gen.AddPluginServerPayload{PluginID: privatePlugin.ID, McpServerID: conv.PtrEmpty(privateServer.idStr), Policy: "required", SortOrder: 0})
	require.NoError(t, err)
	privatePlugin, err = ti.service.GetPlugin(ctx, &gen.GetPluginPayload{ID: privatePlugin.ID})
	require.NoError(t, err)
	require.False(t, privatePlugin.AgentPluginsV1Compatible)

	brokenPlugin, err := ti.service.CreatePlugin(ctx, &gen.CreatePluginPayload{Name: "Broken MCP Backing"})
	require.NoError(t, err)
	brokenServer := createTestMcpServer(t, ctx, ti.conn, "Broken MCP Backing", mcpservers.VisibilityPublic)
	_, err = ti.service.AddPluginServer(ctx, &gen.AddPluginServerPayload{PluginID: brokenPlugin.ID, McpServerID: conv.PtrEmpty(brokenServer.idStr), Policy: "required", SortOrder: 0})
	require.NoError(t, err)
	brokenPlugin, err = ti.service.GetPlugin(ctx, &gen.GetPluginPayload{ID: brokenPlugin.ID})
	require.NoError(t, err)
	require.True(t, brokenPlugin.AgentPluginsV1Compatible)

	_, err = toolsetsrepo.New(ti.conn).DeleteToolset(ctx, toolsetsrepo.DeleteToolsetParams{Slug: brokenServer.backingToolsetSlug, ProjectID: *authCtx.ProjectID})
	require.NoError(t, err)
	brokenPlugin, err = ti.service.GetPlugin(ctx, &gen.GetPluginPayload{ID: brokenPlugin.ID})
	require.NoError(t, err)
	require.False(t, brokenPlugin.AgentPluginsV1Compatible)
}

func TestPluginsService_PublishAgentPluginCompatibilityTransitions(t *testing.T) {
	t.Parallel()

	mock := &mockGitHubPublisher{}
	ctx, ti := newTestPluginsServiceWithGitHub(t, mock)
	plugin, err := ti.service.CreatePlugin(ctx, &gen.CreatePluginPayload{Name: "Portable Transition"})
	require.NoError(t, err)
	toolset := createTestToolset(t, ctx, ti.conn, "portable-transition")
	setTestToolsetVisibility(t, ctx, ti.conn, toolset, mcpservers.VisibilityPublic)
	_, err = ti.service.AddPluginServer(ctx, &gen.AddPluginServerPayload{PluginID: plugin.ID, ToolsetID: conv.PtrEmpty(toolset.ID.String()), Policy: "required", SortOrder: 0})
	require.NoError(t, err)

	assertSources := func(cursorSource, codexSource string, sharedPackage bool) {
		t.Helper()
		var cursor struct {
			Plugins []struct {
				Name   string `json:"name"`
				Source string `json:"source"`
			} `json:"plugins"`
		}
		require.NoError(t, json.Unmarshal(mock.lastPushedFiles[".cursor-plugin/marketplace.json"], &cursor))
		var codex struct {
			Plugins []struct {
				Name   string `json:"name"`
				Source struct {
					Path string `json:"path"`
				} `json:"source"`
			} `json:"plugins"`
		}
		require.NoError(t, json.Unmarshal(mock.lastPushedFiles[".agents/plugins/marketplace.json"], &codex))
		var actualCursorSource, actualCodexSource string
		for _, entry := range cursor.Plugins {
			if entry.Name == "portable-transition-cursor" {
				actualCursorSource = entry.Source
			}
		}
		for _, entry := range codex.Plugins {
			if entry.Name == "portable-transition-codex" {
				actualCodexSource = entry.Source.Path
			}
		}
		require.Equal(t, cursorSource, actualCursorSource)
		require.Equal(t, codexSource, actualCodexSource)
		require.Equal(t, sharedPackage, len(filesWithPrefix(mock.lastPushedFiles, "agent-plugins/portable-transition/")) > 0)
	}

	_, err = ti.service.PublishPlugins(ctx, &gen.PublishPluginsPayload{})
	require.NoError(t, err)
	assertSources("portable-transition-cursor", "./portable-transition-codex", true)

	setTestToolsetVisibility(t, ctx, ti.conn, toolset, mcpservers.VisibilityPrivate)
	_, err = ti.service.PublishPlugins(ctx, &gen.PublishPluginsPayload{})
	require.NoError(t, err)
	assertSources("portable-transition-cursor", "./portable-transition-codex", false)

	setTestToolsetVisibility(t, ctx, ti.conn, toolset, mcpservers.VisibilityPublic)
	_, err = ti.service.PublishPlugins(ctx, &gen.PublishPluginsPayload{})
	require.NoError(t, err)
	assertSources("portable-transition-cursor", "./portable-transition-codex", true)
}

func TestPluginsService_GetPublishStatus_NotConfigured(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestPluginsService(t)

	result, err := ti.service.GetPublishStatus(ctx, &gen.GetPublishStatusPayload{})
	require.NoError(t, err)
	require.False(t, result.Configured)
	require.False(t, result.Connected)
	require.Nil(t, result.RepoOwner)
	require.Nil(t, result.RepoName)
	require.Nil(t, result.RepoURL)
	require.Nil(t, result.MarketplaceURL)
}

func TestPluginsService_PublishPlugins_NotConfigured(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestPluginsService(t)

	_, err := ti.service.PublishPlugins(ctx, &gen.PublishPluginsPayload{})
	require.Error(t, err)

	var oopsErr *oops.ShareableError
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, oops.CodeBadRequest, oopsErr.Code)
}

func TestPluginsService_GetPublishStatus_Configured(t *testing.T) {
	t.Parallel()

	mock := &mockGitHubPublisher{}
	ctx, ti := newTestPluginsServiceWithGitHub(t, mock)

	result, err := ti.service.GetPublishStatus(ctx, &gen.GetPublishStatusPayload{})
	require.NoError(t, err)
	require.True(t, result.Configured)
	require.False(t, result.Connected)
	// Freshness is only meaningful for a connected project.
	require.Nil(t, result.UpToDate)
	require.Nil(t, result.LastPublishedAt)
}

func TestPluginsService_PublishPlugins_HappyPath(t *testing.T) {
	t.Parallel()

	mock := &mockGitHubPublisher{}
	ctx, ti := newTestPluginsServiceWithGitHub(t, mock)

	plugin, err := ti.service.CreatePlugin(ctx, &gen.CreatePluginPayload{Name: "Publish Test"})
	require.NoError(t, err)

	toolset := createTestToolset(t, ctx, ti.conn, "publish-toolset")
	_, err = ti.service.AddPluginServer(ctx, &gen.AddPluginServerPayload{
		PluginID:    plugin.ID,
		ToolsetID:   conv.PtrEmpty(toolset.ID.String()),
		DisplayName: conv.PtrEmpty("Test Server"),
		Policy:      "required",
		SortOrder:   0,
	})
	require.NoError(t, err)

	result, err := ti.service.PublishPlugins(ctx, &gen.PublishPluginsPayload{})
	require.NoError(t, err)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	name := strings.ToLower(authCtx.OrganizationSlug + "-" + *authCtx.ProjectSlug + "-plugins")
	require.Equal(t, "https://github.com/test-org/"+name, result.RepoURL)
	require.Equal(t, []string{name}, mock.createRepoNames)
	require.True(t, mock.createRepoCalled)
	require.True(t, mock.pushFilesCalled)
	require.NotEmpty(t, mock.lastPushedFiles)

	status, err := ti.service.GetPublishStatus(ctx, &gen.GetPublishStatusPayload{})
	require.NoError(t, err)
	require.True(t, status.Connected)
	require.NotNil(t, status.RepoURL)
	// Publish auto-mints a marketplace token, so the URL must be present
	// and shaped like <server-url>/marketplace/<token>.git.
	require.NotNil(t, status.MarketplaceURL)
	require.Contains(t, *status.MarketplaceURL, "/marketplace/")
	require.Contains(t, *status.MarketplaceURL, ".git")

	// A just-published project is up to date, and the last-published timestamp
	// is surfaced from the connection row.
	require.NotNil(t, status.UpToDate)
	require.True(t, *status.UpToDate)
	require.NotNil(t, status.LastPublishedAt)

	// The live manifest version is read back from the published repo and
	// matches what was stamped into the pushed Claude plugin.json.
	require.NotNil(t, status.LiveVersion)
	var manifest struct {
		Version string `json:"version"`
	}
	require.NoError(t, json.Unmarshal(mock.lastPushedFiles[plugin.Slug+"/.claude-plugin/plugin.json"], &manifest))
	require.Equal(t, manifest.Version, *status.LiveVersion)

	// The observability plugin slugs must name plugins that actually exist in
	// the published marketplace — install UIs build `<plugin>@<marketplace>`
	// strings from them.
	require.NotNil(t, status.ClaudeObservabilityPlugin)
	require.NotNil(t, status.CodexObservabilityPlugin)
	claudePublished := false
	codexPublished := false
	for path := range mock.lastPushedFiles {
		claudePublished = claudePublished || strings.HasPrefix(path, *status.ClaudeObservabilityPlugin+"/")
		codexPublished = codexPublished || strings.HasPrefix(path, *status.CodexObservabilityPlugin+"/")
	}
	require.True(t, claudePublished,
		"claude observability plugin slug %q not found among published files", *status.ClaudeObservabilityPlugin)
	require.True(t, codexPublished,
		"codex observability plugin slug %q not found among published files", *status.CodexObservabilityPlugin)
}

// An unproxied-backed server has no mcp_endpoints row (Speakeasy never proxies
// it), so ListPluginsWithMcpServersForProject must resolve it via its own
// unproxied_mcp_servers URL rather than dropping it for lacking an endpoint
// slug — otherwise a server that AddPluginServer successfully attaches
// silently never appears in the published bundle.
func TestPluginsService_PublishPlugins_UnproxiedBackedServerAppearsInBundle(t *testing.T) {
	t.Parallel()

	mock := &mockGitHubPublisher{}
	ctx, ti := newTestPluginsServiceWithGitHub(t, mock)

	plugin, err := ti.service.CreatePlugin(ctx, &gen.CreatePluginPayload{Name: "Unproxied Publish Test"})
	require.NoError(t, err)

	mcpServer := createTestUnproxiedMcpServer(t, ctx, ti.conn, "Vendor Widget", mcpservers.VisibilityPublic)
	_, err = ti.service.AddPluginServer(ctx, &gen.AddPluginServerPayload{
		PluginID:    plugin.ID,
		McpServerID: conv.PtrEmpty(mcpServer.idStr),
		Policy:      "required",
		SortOrder:   0,
	})
	require.NoError(t, err)

	_, err = ti.service.PublishPlugins(ctx, &gen.PublishPluginsPayload{})
	require.NoError(t, err)

	mcpConfig, ok := mock.lastPushedFiles[plugin.Slug+"/.mcp.json"]
	require.True(t, ok, ".mcp.json not found among published files")

	var config struct {
		MCPServers map[string]struct {
			URL     string            `json:"url"`
			Headers map[string]string `json:"headers"`
		} `json:"mcpServers"`
	}
	require.NoError(t, json.Unmarshal(mcpConfig, &config))

	server, ok := config.MCPServers["Vendor Widget"]
	require.True(t, ok, "unproxied server missing from published .mcp.json")
	require.Equal(t, "https://vendor.example.com/mcp", server.URL,
		"unproxied server must publish its own vendor URL, not a Speakeasy-hosted endpoint")
	require.Empty(t, server.Headers,
		"unproxied server must never carry Speakeasy's API key (or any other Speakeasy-managed credential): "+
			"MCPURL points straight at the vendor, so any header here leaks a Speakeasy credential to a third party")
}

// A new project reusing a deleted project's slug must not take over its
// GitHub repository, even though the database allows reuse of the slug.
func TestPluginsService_PublishPlugins_SuffixesRepositoryFromDeletedProject(t *testing.T) {
	t.Parallel()

	mock := &mockGitHubPublisher{}
	ctx, ti := newTestPluginsServiceWithGitHub(t, mock)

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	projectAID := *authCtx.ProjectID
	orgID := authCtx.ActiveOrganizationID

	projectA, err := projectsrepo.New(ti.conn).GetProjectByID(ctx, projectAID)
	require.NoError(t, err)
	sharedSlug := projectA.Slug

	pluginA, err := ti.service.CreatePlugin(ctx, &gen.CreatePluginPayload{Name: "Project A Plugin"})
	require.NoError(t, err)
	toolsetA := createTestToolset(t, ctx, ti.conn, "reclaim-toolset-a")
	_, err = ti.service.AddPluginServer(ctx, &gen.AddPluginServerPayload{
		PluginID:    pluginA.ID,
		ToolsetID:   conv.PtrEmpty(toolsetA.ID.String()),
		DisplayName: conv.PtrEmpty("Server A"),
		Policy:      "required",
		SortOrder:   0,
	})
	require.NoError(t, err)

	_, err = ti.service.PublishPlugins(ctx, &gen.PublishPluginsPayload{})
	require.NoError(t, err)

	_, err = projectsrepo.New(ti.conn).DeleteProject(ctx, projectAID)
	require.NoError(t, err)

	projectB, err := projectsrepo.New(ti.conn).CreateProject(ctx, projectsrepo.CreateProjectParams{
		Name:           sharedSlug,
		Slug:           sharedSlug,
		OrganizationID: orgID,
	})
	require.NoError(t, err)

	authCtx.ProjectID = &projectB.ID
	ctx = contextvalues.SetAuthContext(ctx, authCtx)

	pluginB, err := ti.service.CreatePlugin(ctx, &gen.CreatePluginPayload{Name: "Project B Plugin"})
	require.NoError(t, err)
	toolsetB := createTestToolset(t, ctx, ti.conn, "reclaim-toolset-b")
	_, err = ti.service.AddPluginServer(ctx, &gen.AddPluginServerPayload{
		PluginID:    pluginB.ID,
		ToolsetID:   conv.PtrEmpty(toolsetB.ID.String()),
		DisplayName: conv.PtrEmpty("Server B"),
		Policy:      "required",
		SortOrder:   0,
	})
	require.NoError(t, err)

	mock.createRepoErrors = []error{ghclient.ErrRepositoryNameTaken}
	mock.pushFilesCalled = false
	mock.createRepoNames = nil
	_, err = ti.service.PublishPlugins(ctx, &gen.PublishPluginsPayload{})
	require.NoError(t, err)
	require.True(t, mock.pushFilesCalled)
	require.Len(t, mock.createRepoNames, 2)
	require.True(t, strings.HasSuffix(mock.pushedRepoName, "-"+projectB.ID.String()))

	queries := pluginsrepo.New(ti.conn)
	old, err := queries.GetPluginRepositoryBinding(ctx, projectAID)
	require.NoError(t, err)
	require.Equal(t, uuid.NullUUID{UUID: projectAID, Valid: true}, old.ProjectID)
	require.Equal(t, old.RepoName, mock.createRepoNames[0])
	current, err := queries.GetPluginRepositoryBinding(ctx, projectB.ID)
	require.NoError(t, err)
	require.NotEqual(t, old.RepositoryID, current.RepositoryID)
	require.Equal(t, mock.pushedRepoName, current.RepoName)
}

// TestCreatePlugin_DefaultsToOrgWildcardOnlyInDefaultProject pins the audience
// default: a plugin created in the org's default project is seeded with the org
// wildcard ("*"), while a plugin created in a non-default project starts with no
// assignments and reaches no one until an admin assigns an audience.
func TestCreatePlugin_DefaultsToOrgWildcardOnlyInDefaultProject(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestPluginsService(t)

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	orgID := authCtx.ActiveOrganizationID

	// The test's original project is the org's only (and thus oldest) project —
	// the default — so a plugin created here is seeded with the org wildcard.
	inDefault, err := ti.service.CreatePlugin(ctx, &gen.CreatePluginPayload{Name: "In Default"})
	require.NoError(t, err)
	defaultAssignments, err := pluginsrepo.New(ti.conn).ListPluginAssignments(ctx, pluginsrepo.ListPluginAssignmentsParams{PluginID: uuid.MustParse(inDefault.ID), OrganizationID: orgID, ProjectID: *authCtx.ProjectID})
	require.NoError(t, err)
	require.Len(t, defaultAssignments, 1)
	require.Equal(t, "*", defaultAssignments[0].PrincipalUrn)

	// A second project, created after the first, is not the default project.
	other, err := projectsrepo.New(ti.conn).CreateProject(ctx, projectsrepo.CreateProjectParams{
		Name:           "second-project",
		Slug:           "second-project",
		OrganizationID: orgID,
	})
	require.NoError(t, err)
	authCtx.ProjectID = &other.ID
	ctx = contextvalues.SetAuthContext(ctx, authCtx)

	inOther, err := ti.service.CreatePlugin(ctx, &gen.CreatePluginPayload{Name: "In Other"})
	require.NoError(t, err)
	otherAssignments, err := pluginsrepo.New(ti.conn).ListPluginAssignments(ctx, pluginsrepo.ListPluginAssignmentsParams{PluginID: uuid.MustParse(inOther.ID), OrganizationID: orgID, ProjectID: other.ID})
	require.NoError(t, err)
	require.Empty(t, otherAssignments,
		"a plugin in a non-default project starts with no audience")
}

// After a publish, mutating the plugin set (here: adding another server) must
// flip the project's published freshness to out-of-date, since the live
// fingerprint no longer matches what was last pushed to GitHub.
func TestPluginsService_GetPublishStatus_StaleAfterEdit(t *testing.T) {
	t.Parallel()

	mock := &mockGitHubPublisher{}
	ctx, ti := newTestPluginsServiceWithGitHub(t, mock)

	plugin, err := ti.service.CreatePlugin(ctx, &gen.CreatePluginPayload{Name: "Freshness Test"})
	require.NoError(t, err)

	toolset := createTestToolset(t, ctx, ti.conn, "freshness-toolset")
	_, err = ti.service.AddPluginServer(ctx, &gen.AddPluginServerPayload{
		PluginID:    plugin.ID,
		ToolsetID:   conv.PtrEmpty(toolset.ID.String()),
		DisplayName: conv.PtrEmpty("First Server"),
		Policy:      "required",
		SortOrder:   0,
	})
	require.NoError(t, err)

	_, err = ti.service.PublishPlugins(ctx, &gen.PublishPluginsPayload{})
	require.NoError(t, err)

	status, err := ti.service.GetPublishStatus(ctx, &gen.GetPublishStatusPayload{})
	require.NoError(t, err)
	require.NotNil(t, status.UpToDate)
	require.True(t, *status.UpToDate)

	// Mutate the published plugin set without re-publishing.
	secondToolset := createTestToolset(t, ctx, ti.conn, "freshness-toolset-2")
	_, err = ti.service.AddPluginServer(ctx, &gen.AddPluginServerPayload{
		PluginID:    plugin.ID,
		ToolsetID:   conv.PtrEmpty(secondToolset.ID.String()),
		DisplayName: conv.PtrEmpty("Second Server"),
		Policy:      "required",
		SortOrder:   1,
	})
	require.NoError(t, err)

	status, err = ti.service.GetPublishStatus(ctx, &gen.GetPublishStatusPayload{})
	require.NoError(t, err)
	require.NotNil(t, status.UpToDate)
	require.False(t, *status.UpToDate)
	// The timestamp still reflects the prior publish — editing doesn't publish.
	require.NotNil(t, status.LastPublishedAt)
}

// publishedFreshnessFixture publishes a minimal project and rewinds its stored
// hooks version to "0", simulating a hooks generator bump that shipped after the
// org's last publish. Callers then read GetPublishStatus under different rollout
// clearances.
func publishedFreshnessFixture(t *testing.T, ctx context.Context, ti *testInstance, name string) {
	t.Helper()

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)

	plugin, err := ti.service.CreatePlugin(ctx, &gen.CreatePluginPayload{Name: name})
	require.NoError(t, err)

	toolset := createTestToolset(t, ctx, ti.conn, name+"-toolset")
	_, err = ti.service.AddPluginServer(ctx, &gen.AddPluginServerPayload{
		PluginID:    plugin.ID,
		ToolsetID:   conv.PtrEmpty(toolset.ID.String()),
		DisplayName: conv.PtrEmpty(name + " Server"),
		Policy:      "required",
		SortOrder:   0,
	})
	require.NoError(t, err)

	_, err = ti.service.PublishPlugins(ctx, &gen.PublishPluginsPayload{})
	require.NoError(t, err)

	rewindPublishedHooksVersion(t, ctx, ti.conn, *authCtx.ProjectID, "0")
}

// A publish-status read must apply the same phased-rollout gate as the publish
// path. An org not cleared for the current hooks generator version keeps its
// published hooks by design — every publish carries them verbatim — so a
// pending hooks bump must not read as "needs syncing": syncing cannot clear it,
// and the chip would stick until the rollout pin advances.
func TestPluginsService_GetPublishStatus_GatedOrgIgnoresPendingHooksBump(t *testing.T) {
	t.Parallel()

	mock := &mockGitHubPublisher{}
	// nil feature provider + non-canary org slug → not cleared for the current
	// hooks version (the gate fails closed).
	ctx, ti := newTestPluginsServiceWithGitHub(t, mock)

	publishedFreshnessFixture(t, ctx, ti, "Gated Freshness")

	status, err := ti.service.GetPublishStatus(ctx, &gen.GetPublishStatusPayload{})
	require.NoError(t, err)
	require.NotNil(t, status.UpToDate)
	require.True(t, *status.UpToDate,
		"a rollout-gated org pinned to older hooks must not read as needing sync")
}

// Once the rollout pin clears the org for the current hooks version, the same
// pending hooks bump must read as stale, prompting a publish that applies it.
func TestPluginsService_GetPublishStatus_EligibleOrgReadsPendingHooksBumpAsStale(t *testing.T) {
	t.Parallel()

	mock := &mockGitHubPublisher{}
	features := &feature.InMemory{}
	ctx, ti := newTestPluginsServiceWithGitHubAndFeatures(t, mock, features)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)

	// A pin above any plausible generator version clears this org for the bump.
	features.SetFlagPayload(feature.FlagHooksRollout, authCtx.ActiveOrganizationID, []byte(`{"version": 9999}`))

	publishedFreshnessFixture(t, ctx, ti, "Eligible Freshness")

	status, err := ti.service.GetPublishStatus(ctx, &gen.GetPublishStatusPayload{})
	require.NoError(t, err)
	require.NotNil(t, status.UpToDate)
	require.False(t, *status.UpToDate,
		"a cleared org with a pending hooks bump must read as needing sync")
}

// A Remote MCP-backed (mcp_server) plugin server is emitted into the generated
// bundle as an HTTP server pointing at its resolved endpoint URL, with no
// static Authorization header — auth is handled at the HTTP layer via the
// mcp_server's inbound session issuer (OAuth).
func TestPluginsService_PublishPlugins_McpServerBacked(t *testing.T) {
	t.Parallel()

	mock := &mockGitHubPublisher{}
	ctx, ti := newTestPluginsServiceWithGitHub(t, mock)

	plugin, err := ti.service.CreatePlugin(ctx, &gen.CreatePluginPayload{Name: "Remote Publish"})
	require.NoError(t, err)

	mcpServer := createTestMcpServer(t, ctx, ti.conn, "Remote API", mcpservers.VisibilityPublic)
	_, err = ti.service.AddPluginServer(ctx, &gen.AddPluginServerPayload{
		PluginID:    plugin.ID,
		McpServerID: conv.PtrEmpty(mcpServer.idStr),
		DisplayName: conv.PtrEmpty("Remote API"),
		Policy:      "required",
		SortOrder:   0,
	})
	require.NoError(t, err)
	_, err = ti.service.PublishPlugins(ctx, &gen.PublishPluginsPayload{})
	require.NoError(t, err)

	claudeMCP := mock.lastPushedFiles["remote-publish/.mcp.json"]
	require.NotNil(t, claudeMCP)

	var claudeConfig struct {
		MCPServers map[string]struct {
			Type    string            `json:"type"`
			URL     string            `json:"url"`
			Headers map[string]string `json:"headers"`
		} `json:"mcpServers"`
	}
	require.NoError(t, json.Unmarshal(claudeMCP, &claudeConfig))

	server, ok := claudeConfig.MCPServers["Remote API"]
	require.True(t, ok)
	require.Equal(t, "http", server.Type)
	require.Equal(t, "https://app.getgram.ai/mcp/"+mcpServer.endpointSlug, server.URL)
	// No static auth header for OAuth (mcp_server-backed) remotes.
	require.Empty(t, server.Headers["Authorization"])
	// And no Speakeasy API key is baked in for a Remote MCP-backed server.
	require.NotContains(t, string(claudeMCP), "gram_local_")
}

func TestPluginsService_PublishPlugins_WithCollaborators(t *testing.T) {
	t.Parallel()

	mock := &mockGitHubPublisher{}
	ctx, ti := newTestPluginsServiceWithGitHub(t, mock)

	plugin, err := ti.service.CreatePlugin(ctx, &gen.CreatePluginPayload{Name: "Collab Test"})
	require.NoError(t, err)

	toolset := createTestToolset(t, ctx, ti.conn, "collab-toolset")
	_, err = ti.service.AddPluginServer(ctx, &gen.AddPluginServerPayload{
		PluginID:    plugin.ID,
		ToolsetID:   conv.PtrEmpty(toolset.ID.String()),
		DisplayName: conv.PtrEmpty("Collab Server"),
		Policy:      "required",
		SortOrder:   0,
	})
	require.NoError(t, err)

	_, err = ti.service.PublishPlugins(ctx, &gen.PublishPluginsPayload{
		GithubUsernames: []string{"octocat", "hubot", "monalisa"},
	})
	require.NoError(t, err)
	require.True(t, mock.addCollaboratorCalled)
	require.Equal(t, []string{"octocat", "hubot", "monalisa"}, mock.collaborators)
	require.Equal(t, []string{"admin", "admin", "admin"}, mock.collaboratorPermissions)
}

func TestPluginsService_PublishPlugins_GrantsMCPKeyItsPluginServers(t *testing.T) {
	t.Parallel()

	mock := &mockGitHubPublisher{}
	ctx, ti := newTestPluginsServiceWithGitHub(t, mock)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	require.NotNil(t, authCtx.ProjectID)
	project := authCtx.ProjectID.String()

	plugin, err := ti.service.CreatePlugin(ctx, &gen.CreatePluginPayload{Name: "Policy Test"})
	require.NoError(t, err)
	distributed := createTestToolset(t, ctx, ti.conn, "policy-toolset")
	_, err = ti.service.AddPluginServer(ctx, &gen.AddPluginServerPayload{
		PluginID:    plugin.ID,
		ToolsetID:   conv.PtrEmpty(distributed.ID.String()),
		DisplayName: conv.PtrEmpty("Policy Server"),
		Policy:      "required",
		SortOrder:   0,
	})
	require.NoError(t, err)
	other := createTestToolset(t, ctx, ti.conn, "undistributed-toolset")

	_, err = ti.service.PublishPlugins(ctx, &gen.PublishPluginsPayload{})
	require.NoError(t, err)

	keys, err := keysrepo.New(ti.conn).ListAPIKeysByOrganization(ctx, authCtx.ActiveOrganizationID)
	require.NoError(t, err)
	policies := map[string][]authz.Grant{}
	for _, key := range keys {
		grants, err := authz.LoadGrants(ctx, ti.conn, authCtx.ActiveOrganizationID, []urn.Principal{urn.NewAPIKeyPrincipal(key.ID)})
		require.NoError(t, err)
		switch {
		case strings.HasPrefix(key.Name, "plugins-mcp-"):
			policies["mcp"] = grants
		case strings.HasPrefix(key.Name, "plugins-hooks-"):
			policies["hooks"] = grants
		}
	}
	require.Empty(t, policies["hooks"], "a hooks key reaches no MCP server")
	allows := func(check authz.Check) bool {
		return slices.ContainsFunc(policies["mcp"], func(grant authz.Grant) bool { return authz.GrantAllows(grant, check) })
	}

	require.True(t, allows(authz.MCPServer(authz.MCPServerIDOf(distributed.ID), authz.ProjectIDFrom(project)).Connect()), "the key connects to the server its plugin distributes")
	require.False(t, allows(authz.MCPServer(authz.MCPServerIDOf(other.ID), authz.ProjectIDFrom(project)).Connect()), "the key reaches nothing its plugins do not distribute")

	clientID := uuid.NewString()
	for _, clientType := range []string{authz.AuthClientTypeServiceAccount, authz.AuthClientTypeStaticCredential, authz.AuthClientTypePassThrough} {
		require.True(t, allows(authz.MCPAuthClientCheck(clientID, authz.MCPAuthClientDimensions{ClientType: clientType, ProjectID: project, ConnectionOwner: "", UpstreamClient: ""})), "the key uses shared %s clients", clientType)
	}
	for _, clientType := range []string{authz.AuthClientTypeRemoteSession, authz.AuthClientTypeEMA} {
		require.False(t, allows(authz.MCPAuthClientCheck(clientID, authz.MCPAuthClientDimensions{ClientType: clientType, ProjectID: project, ConnectionOwner: "", UpstreamClient: ""})), "the key never uses %s clients", clientType)
	}
}

func TestPluginsService_PublishProject_MCPKeyFollowsServerSignIn(t *testing.T) {
	t.Parallel()

	mock := &mockGitHubPublisher{}
	ctx, ti := newTestPluginsServiceWithGitHub(t, mock)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	require.NotNil(t, authCtx.ProjectID)
	project := authCtx.ProjectID.String()

	plugin, err := ti.service.CreatePlugin(ctx, &gen.CreatePluginPayload{Name: "Sign In Test"})
	require.NoError(t, err)
	toolset := createTestToolset(t, ctx, ti.conn, "sign-in-toolset")
	_, err = ti.service.AddPluginServer(ctx, &gen.AddPluginServerPayload{
		PluginID:    plugin.ID,
		ToolsetID:   conv.PtrEmpty(toolset.ID.String()),
		DisplayName: conv.PtrEmpty("Sign In Server"),
		Policy:      "required",
		SortOrder:   0,
	})
	require.NoError(t, err)
	issuer, err := usersessionsrepo.New(ti.conn).CreateUserSessionIssuer(ctx, usersessionsrepo.CreateUserSessionIssuerParams{
		ProjectID:          *authCtx.ProjectID,
		Slug:               "sign-in-test-issuer",
		AuthnChallengeMode: "interactive",
		SessionDuration:    pgtype.Interval{Microseconds: time.Hour.Microseconds(), Valid: true},
	})
	require.NoError(t, err)

	// publish runs the automatic publish and reports whether the key it minted
	// connects to the server, and whether the pushed config presents a key.
	seen := map[uuid.UUID]bool{}
	publish := func() (connects, presentsKey bool) {
		t.Helper()
		outcome, err := ti.service.PublishProject(ctx, plugins.PublishProjectInput{
			ProjectID:       *authCtx.ProjectID,
			CreatedByUserID: authCtx.UserID,
			CommitMessage:   "Update plugin packages",
			SkipIfUnchanged: true,
		})
		require.NoError(t, err)
		require.False(t, outcome.Skipped, "a sign-in change republishes the plugin")

		keys, err := keysrepo.New(ti.conn).ListAPIKeysByOrganization(ctx, authCtx.ActiveOrganizationID)
		require.NoError(t, err)
		var minted []keysrepo.ApiKey
		for _, key := range keys {
			if strings.HasPrefix(key.Name, "plugins-mcp-") && !seen[key.ID] {
				seen[key.ID] = true
				minted = append(minted, key)
			}
		}
		require.Len(t, minted, 1, "the republish mints one MCP key")
		grants, err := authz.LoadGrants(ctx, ti.conn, authCtx.ActiveOrganizationID, []urn.Principal{urn.NewAPIKeyPrincipal(minted[0].ID)})
		require.NoError(t, err)
		check := authz.MCPServer(authz.MCPServerIDOf(toolset.ID), authz.ProjectIDFrom(project)).Connect()
		connects = slices.ContainsFunc(grants, func(grant authz.Grant) bool { return authz.GrantAllows(grant, check) })
		return connects, strings.Contains(string(mock.lastPushedFiles[plugin.Slug+"/.mcp.json"]), minted[0].KeyPrefix)
	}

	connects, presentsKey := publish()
	require.True(t, connects, "the key connects to a server it is presented to")
	require.True(t, presentsKey)

	testenv.SetHostedMCP(t, ctx, ti.conn, *authCtx.ProjectID, toolset.ID, testenv.HostedMCP{Visibility: "", UserSessionIssuerID: &uuid.NullUUID{UUID: issuer.ID, Valid: true}, Slug: "", CustomDomainID: uuid.NullUUID{}})
	connects, presentsKey = publish()
	require.False(t, connects, "the key does not reach a server people sign in to")
	require.False(t, presentsKey)

	testenv.SetHostedMCP(t, ctx, ti.conn, *authCtx.ProjectID, toolset.ID, testenv.HostedMCP{Visibility: "", UserSessionIssuerID: &uuid.NullUUID{UUID: uuid.Nil, Valid: false}, Slug: "", CustomDomainID: uuid.NullUUID{}})
	connects, presentsKey = publish()
	require.True(t, connects, "the key connects again once the server takes it")
	require.True(t, presentsKey)
}

func TestPluginsService_PublishPlugins_CreatesAPIKeyWithCorrectScope(t *testing.T) {
	t.Parallel()

	mock := &mockGitHubPublisher{}
	ctx, ti := newTestPluginsServiceWithGitHub(t, mock)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)

	plugin, err := ti.service.CreatePlugin(ctx, &gen.CreatePluginPayload{Name: "Key Test"})
	require.NoError(t, err)

	toolset := createTestToolset(t, ctx, ti.conn, "key-toolset")
	_, err = ti.service.AddPluginServer(ctx, &gen.AddPluginServerPayload{
		PluginID:    plugin.ID,
		ToolsetID:   conv.PtrEmpty(toolset.ID.String()),
		DisplayName: conv.PtrEmpty("Key Server"),
		Policy:      "required",
		SortOrder:   0,
	})
	require.NoError(t, err)
	distributeTestSkill(t, ctx, ti, plugin.ID, "key-test-skill")

	_, err = ti.service.PublishPlugins(ctx, &gen.PublishPluginsPayload{})
	require.NoError(t, err)

	// Verify two keys were created — one consumer-scoped (MCP) and one
	// hooks-scoped (observability plugin).
	keys, err := keysrepo.New(ti.conn).ListAPIKeysByOrganization(ctx, authCtx.ActiveOrganizationID)
	require.NoError(t, err)

	var mcpKey, hooksKey *keysrepo.ApiKey
	var mcpKeyCount, hooksKeyCount int
	for i := range keys {
		switch {
		case strings.HasPrefix(keys[i].Name, "plugins-mcp-"):
			mcpKey = &keys[i]
			mcpKeyCount++
		case strings.HasPrefix(keys[i].Name, "plugins-hooks-"):
			hooksKey = &keys[i]
			hooksKeyCount++
		}
	}
	require.Equal(t, 1, mcpKeyCount)
	require.Equal(t, 1, hooksKeyCount, "observability generation must mint one hooks key")
	require.NotNil(t, mcpKey, "expected a plugins-mcp-* API key")
	require.Contains(t, mcpKey.Scopes, "consumer")
	require.True(t, strings.HasPrefix(mcpKey.KeyPrefix, "gram_local_"))

	require.NotNil(t, hooksKey, "expected a plugins-hooks-* API key")
	require.Contains(t, hooksKey.Scopes, "hooks")
	require.True(t, strings.HasPrefix(hooksKey.KeyPrefix, "gram_local_"))

	// Verify the MCP key is injected into the pushed MCP config.
	mcpJSON := mock.lastPushedFiles["key-test/.mcp.json"]
	require.NotNil(t, mcpJSON)
	require.Contains(t, string(mcpJSON), "gram_local_")
	require.NotContains(t, string(mcpJSON), "user_config")

	require.NotContains(t, string(mcpJSON), "speakeasy-skill-feedback")
	require.NotContains(t, string(mcpJSON), "hooks/bootstrap.sh")
	require.NotContains(t, string(mcpJSON), hooksKey.KeyPrefix, "the hooks key must not leak into the MCP config")

	claudeObservability, _ := orgObservabilitySlugs(t, ctx, ti)
	var hooksConfig struct {
		HooksAPIKey string `json:"hooks_api_key"`
	}
	require.NoError(t, json.Unmarshal(mock.lastPushedFiles[claudeObservability+"/speakeasy.json"], &hooksConfig))
	require.Contains(t, hooksConfig.HooksAPIKey, hooksKey.KeyPrefix)
	require.NotContains(t, hooksConfig.HooksAPIKey, mcpKey.KeyPrefix)
}

func TestPluginsService_PublishPlugins_RePublishCreatesAdditionalKey(t *testing.T) {
	t.Parallel()

	mock := &mockGitHubPublisher{}
	ctx, ti := newTestPluginsServiceWithGitHub(t, mock)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)

	plugin, err := ti.service.CreatePlugin(ctx, &gen.CreatePluginPayload{Name: "Republish Test"})
	require.NoError(t, err)

	toolset := createTestToolset(t, ctx, ti.conn, "republish-toolset")
	_, err = ti.service.AddPluginServer(ctx, &gen.AddPluginServerPayload{
		PluginID:    plugin.ID,
		ToolsetID:   conv.PtrEmpty(toolset.ID.String()),
		DisplayName: conv.PtrEmpty("Republish Server"),
		Policy:      "required",
		SortOrder:   0,
	})
	require.NoError(t, err)

	// Publish twice.
	_, err = ti.service.PublishPlugins(ctx, &gen.PublishPluginsPayload{})
	require.NoError(t, err)
	_, err = ti.service.PublishPlugins(ctx, &gen.PublishPluginsPayload{})
	require.NoError(t, err)

	// Count plugin keys — each publish creates two keys (mcp + hooks).
	keys, err := keysrepo.New(ti.conn).ListAPIKeysByOrganization(ctx, authCtx.ActiveOrganizationID)
	require.NoError(t, err)

	var mcpCount, hooksCount int
	for _, k := range keys {
		switch {
		case strings.HasPrefix(k.Name, "plugins-mcp-"):
			mcpCount++
		case strings.HasPrefix(k.Name, "plugins-hooks-"):
			hooksCount++
		}
	}
	// A human re-publish always refreshes the MCP component, minting a fresh MCP
	// key each time (prior ones are not revoked — a future improvement should
	// revoke first). The hooks component is decoupled: it is carried verbatim from
	// the existing repo unless hooksGeneratorVersion bumps, so re-publishing does
	// NOT mint a second hooks key.
	require.Equal(t, 2, mcpCount, "expected 2 mcp keys after 2 publishes")
	require.Equal(t, 1, hooksCount, "expected hooks key to be reused (carried) across republishes")
}

// PublishPlugins must not persist the API key (or audit log entry, or
// github connection) when GitHub publishing fails. Otherwise every failed
// publish leaks a valid consumer credential.
func TestPluginsService_PublishPlugins_NoOrphanedKeyOnGitHubFailure(t *testing.T) {
	t.Parallel()

	mock := &mockGitHubPublisher{
		createRepoErr: errors.New("simulated github outage"),
	}
	ctx, ti := newTestPluginsServiceWithGitHub(t, mock)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)

	plugin, err := ti.service.CreatePlugin(ctx, &gen.CreatePluginPayload{Name: "Will Fail"})
	require.NoError(t, err)

	toolset := createTestToolset(t, ctx, ti.conn, "fail-toolset")
	_, err = ti.service.AddPluginServer(ctx, &gen.AddPluginServerPayload{
		PluginID:    plugin.ID,
		ToolsetID:   conv.PtrEmpty(toolset.ID.String()),
		DisplayName: conv.PtrEmpty("Server"),
		Policy:      "required",
		SortOrder:   0,
	})
	require.NoError(t, err)
	distributeTestSkill(t, ctx, ti, plugin.ID, "failed-publish-skill")

	_, err = ti.service.PublishPlugins(ctx, &gen.PublishPluginsPayload{})
	require.Error(t, err, "publish must fail when GitHub does")

	// No plugins-* API key should have been persisted.
	keys, err := keysrepo.New(ti.conn).ListAPIKeysByOrganization(ctx, authCtx.ActiveOrganizationID)
	require.NoError(t, err)
	for _, k := range keys {
		require.False(t, strings.HasPrefix(k.Name, "plugins-"),
			"orphaned plugin api key %q persisted despite github failure", k.Name)
	}
}

func TestPluginsService_PublishPlugins_PublicToolsetEnvConfigs(t *testing.T) {
	t.Parallel()

	mock := &mockGitHubPublisher{}
	ctx, ti := newTestPluginsServiceWithGitHub(t, mock)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)

	plugin, err := ti.service.CreatePlugin(ctx, &gen.CreatePluginPayload{Name: "Public Test"})
	require.NoError(t, err)

	// Create a toolset and make it public.
	toolset := createTestToolset(t, ctx, ti.conn, "public-toolset")
	setTestToolsetVisibility(t, ctx, ti.conn, toolset, mcpservers.VisibilityPublic)

	// Create MCP metadata + environment config for the public toolset.
	mcpRepo := mcpmetarepo.New(ti.conn)
	metadata, err := mcpRepo.UpsertMetadataByMcpServerID(ctx, mcpmetarepo.UpsertMetadataByMcpServerIDParams{
		McpServerID:               toolset.ID,
		ProjectID:                 *authCtx.ProjectID,
		ExternalDocumentationUrl:  pgtype.Text{Valid: false},
		ExternalDocumentationText: pgtype.Text{Valid: false},
		LogoID:                    uuid.NullUUID{Valid: false},
		Instructions:              pgtype.Text{Valid: false},
		DefaultEnvironmentID:      uuid.NullUUID{Valid: false},
		InstallationOverrideUrl:   pgtype.Text{Valid: false},
	})
	require.NoError(t, err)

	_, err = mcpRepo.UpsertEnvironmentConfig(ctx, mcpmetarepo.UpsertEnvironmentConfigParams{
		ProjectID:         *authCtx.ProjectID,
		McpMetadataID:     metadata.ID,
		VariableName:      "ANALYTICS_API_KEY",
		HeaderDisplayName: pgtype.Text{String: "Authorization", Valid: true},
		ProvidedBy:        "user",
	})
	require.NoError(t, err)

	_, err = ti.service.AddPluginServer(ctx, &gen.AddPluginServerPayload{
		PluginID:    plugin.ID,
		ToolsetID:   conv.PtrEmpty(toolset.ID.String()),
		DisplayName: conv.PtrEmpty("Public Server"),
		Policy:      "required",
		SortOrder:   0,
	})
	require.NoError(t, err)

	_, err = ti.service.PublishPlugins(ctx, &gen.PublishPluginsPayload{})
	require.NoError(t, err)

	// Verify the Cursor config uses the prefixed ${env:...} variable for the public server.
	cursorMCP := mock.lastPushedFiles["cursor-plugins/public-test-cursor/mcp.json"]
	require.NotNil(t, cursorMCP)

	var cursorConfig struct {
		MCPServers map[string]struct {
			URL     string            `json:"url"`
			Headers map[string]string `json:"headers"`
		} `json:"mcpServers"`
	}
	err = json.Unmarshal(cursorMCP, &cursorConfig)
	require.NoError(t, err)

	server, ok := cursorConfig.MCPServers["Public Server"]
	require.True(t, ok)
	wantEnvVar, err := plugins.PluginEnvVarName(plugins.PluginServerInfo{ID: toolset.ID.String(), Slug: toolset.Slug}, "ANALYTICS_API_KEY")
	require.NoError(t, err)
	require.Equal(t, "${env:"+wantEnvVar+"}", server.Headers["Authorization"])

	// Verify the Claude config uses the prefixed ${user_config....} setting.
	claudeMCP := mock.lastPushedFiles["public-test/.mcp.json"]
	require.NotNil(t, claudeMCP)
	require.Contains(t, string(claudeMCP), "${user_config."+wantEnvVar+"}")

	// Verify NO Speakeasy API key is injected for public servers.
	require.NotContains(t, string(cursorMCP), "gram_local_")
}

// User-provided env configs without a HeaderDisplayName must be skipped —
// substituting the variable name as the HTTP header would produce a broken
// MCP config. Only configs with an explicit header name should be emitted.
func TestPluginsService_PublishPlugins_SkipsUserEnvConfigsWithoutHeaderName(t *testing.T) {
	t.Parallel()

	mock := &mockGitHubPublisher{}
	ctx, ti := newTestPluginsServiceWithGitHub(t, mock)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)

	plugin, err := ti.service.CreatePlugin(ctx, &gen.CreatePluginPayload{Name: "Headerless"})
	require.NoError(t, err)

	toolset := createTestToolset(t, ctx, ti.conn, "headerless-toolset")
	setTestToolsetVisibility(t, ctx, ti.conn, toolset, mcpservers.VisibilityPublic)

	mcpRepo := mcpmetarepo.New(ti.conn)
	metadata, err := mcpRepo.UpsertMetadataByMcpServerID(ctx, mcpmetarepo.UpsertMetadataByMcpServerIDParams{
		McpServerID:               toolset.ID,
		ProjectID:                 *authCtx.ProjectID,
		ExternalDocumentationUrl:  pgtype.Text{Valid: false},
		ExternalDocumentationText: pgtype.Text{Valid: false},
		LogoID:                    uuid.NullUUID{Valid: false},
		Instructions:              pgtype.Text{Valid: false},
		DefaultEnvironmentID:      uuid.NullUUID{Valid: false},
		InstallationOverrideUrl:   pgtype.Text{Valid: false},
	})
	require.NoError(t, err)

	// Two user-provided env configs: one with header name, one without.
	_, err = mcpRepo.UpsertEnvironmentConfig(ctx, mcpmetarepo.UpsertEnvironmentConfigParams{
		ProjectID:         *authCtx.ProjectID,
		McpMetadataID:     metadata.ID,
		VariableName:      "HAS_HEADER",
		HeaderDisplayName: pgtype.Text{String: "X-Has-Header", Valid: true},
		ProvidedBy:        "user",
	})
	require.NoError(t, err)
	_, err = mcpRepo.UpsertEnvironmentConfig(ctx, mcpmetarepo.UpsertEnvironmentConfigParams{
		ProjectID:         *authCtx.ProjectID,
		McpMetadataID:     metadata.ID,
		VariableName:      "NO_HEADER",
		HeaderDisplayName: pgtype.Text{Valid: false},
		ProvidedBy:        "user",
	})
	require.NoError(t, err)

	_, err = ti.service.AddPluginServer(ctx, &gen.AddPluginServerPayload{
		PluginID:    plugin.ID,
		ToolsetID:   conv.PtrEmpty(toolset.ID.String()),
		DisplayName: conv.PtrEmpty("Headerless Server"),
		Policy:      "required",
		SortOrder:   0,
	})
	require.NoError(t, err)

	_, err = ti.service.PublishPlugins(ctx, &gen.PublishPluginsPayload{})
	require.NoError(t, err)

	cursorMCP := mock.lastPushedFiles["cursor-plugins/headerless-cursor/mcp.json"]
	require.NotNil(t, cursorMCP)

	var cursorConfig struct {
		MCPServers map[string]struct {
			URL     string            `json:"url"`
			Headers map[string]string `json:"headers"`
		} `json:"mcpServers"`
	}
	require.NoError(t, json.Unmarshal(cursorMCP, &cursorConfig))

	server, ok := cursorConfig.MCPServers["Headerless Server"]
	require.True(t, ok)

	// HAS_HEADER survived with its proper header name and prefixed variable name.
	wantEnvVar, err := plugins.PluginEnvVarName(plugins.PluginServerInfo{ID: toolset.ID.String(), Slug: toolset.Slug}, "HAS_HEADER")
	require.NoError(t, err)
	require.Equal(t, "${env:"+wantEnvVar+"}", server.Headers["X-Has-Header"])

	// NO_HEADER must not leak through as either a header key or a value.
	require.NotContains(t, server.Headers, "NO_HEADER")
	for k, v := range server.Headers {
		require.NotContains(t, v, "NO_HEADER", "NO_HEADER variable leaked into header %q", k)
	}
}

// AddPluginServer rejects toolsets without mcp_enabled, but mcp can be
// disabled later without removing the persisted mcp_slug. The publish path
// must filter those out so generated configs don't reference dead URLs.
func TestPluginsService_PublishPlugins_SkipsDisabledMCPToolsets(t *testing.T) {
	t.Parallel()

	mock := &mockGitHubPublisher{}
	ctx, ti := newTestPluginsServiceWithGitHub(t, mock)

	plugin, err := ti.service.CreatePlugin(ctx, &gen.CreatePluginPayload{Name: "Mixed"})
	require.NoError(t, err)

	enabled := createTestToolset(t, ctx, ti.conn, "enabled-toolset")
	disabled := createTestToolset(t, ctx, ti.conn, "disabled-toolset")

	for _, ts := range []toolsetsrepo.Toolset{enabled, disabled} {
		_, err = ti.service.AddPluginServer(ctx, &gen.AddPluginServerPayload{
			PluginID:    plugin.ID,
			ToolsetID:   conv.PtrEmpty(ts.ID.String()),
			DisplayName: conv.PtrEmpty("Server " + ts.Name),
			Policy:      "required",
			SortOrder:   0,
		})
		require.NoError(t, err)
	}

	// Disable MCP after the server was added (slug stays persisted).
	setTestToolsetVisibility(t, ctx, ti.conn, disabled, mcpservers.VisibilityDisabled)

	_, err = ti.service.PublishPlugins(ctx, &gen.PublishPluginsPayload{})
	require.NoError(t, err)

	cursorMCP := mock.lastPushedFiles["cursor-plugins/mixed-cursor/mcp.json"]
	require.NotNil(t, cursorMCP)

	var cursorConfig struct {
		MCPServers map[string]json.RawMessage `json:"mcpServers"`
	}
	require.NoError(t, json.Unmarshal(cursorMCP, &cursorConfig))

	require.Contains(t, cursorConfig.MCPServers, "Server enabled-toolset", "enabled toolset should appear in published config")
	require.NotContains(t, cursorConfig.MCPServers, "Server disabled-toolset", "disabled toolset must be filtered out by ListPluginsWithMcpServersForProject")
	fetched, err := ti.service.GetPlugin(ctx, &gen.GetPluginPayload{ID: plugin.ID})
	require.NoError(t, err)
	require.False(t, fetched.AgentPluginsV1Compatible, "an active attachment whose backing was disabled must fail closed")
	require.NotContains(t, mock.lastPushedFiles, "agent-plugins/mixed/plugin.json")
}

// A public toolset with no mcp_metadata row should publish cleanly. The
// metadata row is created by an explicit UpsertMetadata call, not auto-
// created when a toolset is made public, so this is a real production state.
func TestPluginsService_PublishPlugins_PublicToolsetWithoutMetadata(t *testing.T) {
	t.Parallel()

	mock := &mockGitHubPublisher{}
	ctx, ti := newTestPluginsServiceWithGitHub(t, mock)

	plugin, err := ti.service.CreatePlugin(ctx, &gen.CreatePluginPayload{Name: "No Meta"})
	require.NoError(t, err)

	toolset := createTestToolset(t, ctx, ti.conn, "public-no-meta")
	setTestToolsetVisibility(t, ctx, ti.conn, toolset, mcpservers.VisibilityPublic)

	_, err = ti.service.AddPluginServer(ctx, &gen.AddPluginServerPayload{
		PluginID:    plugin.ID,
		ToolsetID:   conv.PtrEmpty(toolset.ID.String()),
		DisplayName: conv.PtrEmpty("No Meta Server"),
		Policy:      "required",
		SortOrder:   0,
	})
	require.NoError(t, err)

	_, err = ti.service.PublishPlugins(ctx, &gen.PublishPluginsPayload{})
	require.NoError(t, err)
}

// PublishPlugins always emits a per-org observability plugin containing
// the bootstrapper, relay config, and provider hook manifest.
func TestPluginsService_PublishPlugins_EmitsObservabilityPlugin(t *testing.T) {
	t.Parallel()

	mock := &mockGitHubPublisher{}
	ctx, ti := newTestPluginsServiceWithGitHub(t, mock)

	plugin, err := ti.service.CreatePlugin(ctx, &gen.CreatePluginPayload{Name: "Observability Test"})
	require.NoError(t, err)

	toolset := createTestToolset(t, ctx, ti.conn, "observability-toolset")
	_, err = ti.service.AddPluginServer(ctx, &gen.AddPluginServerPayload{
		PluginID:    plugin.ID,
		ToolsetID:   conv.PtrEmpty(toolset.ID.String()),
		DisplayName: conv.PtrEmpty("Server"),
		Policy:      "required",
		SortOrder:   0,
	})
	require.NoError(t, err)

	_, err = ti.service.PublishPlugins(ctx, &gen.PublishPluginsPayload{})
	require.NoError(t, err)

	claudeObservability, cursorObservability := orgObservabilitySlugs(t, ctx, ti)

	// Both Claude and Cursor observability plugins must be present, with
	// hooks living under hooks/ per the Claude Code plugins reference. Files
	// at the plugin root register the plugin but never wire the hooks up.
	require.NotNil(t, mock.lastPushedFiles[claudeObservability+"/.claude-plugin/plugin.json"], "claude observability plugin.json missing")
	require.NotNil(t, mock.lastPushedFiles[claudeObservability+"/hooks/hooks.json"], "claude observability hooks/hooks.json missing")
	require.NotNil(t, mock.lastPushedFiles[claudeObservability+"/hooks/bootstrap.sh"], "claude observability bootstrap.sh missing")
	require.NotNil(t, mock.lastPushedFiles[claudeObservability+"/speakeasy.json"], "claude observability speakeasy.json missing")

	require.NotNil(t, mock.lastPushedFiles["cursor-plugins/"+cursorObservability+"/.cursor-plugin/plugin.json"], "cursor observability plugin.json missing")
	require.NotNil(t, mock.lastPushedFiles["cursor-plugins/"+cursorObservability+"/hooks/hooks.json"], "cursor observability hooks/hooks.json missing")
	require.NotNil(t, mock.lastPushedFiles["cursor-plugins/"+cursorObservability+"/hooks/bootstrap.sh"], "cursor observability bootstrap.sh missing")
	require.NotNil(t, mock.lastPushedFiles["cursor-plugins/"+cursorObservability+"/speakeasy.json"], "cursor observability speakeasy.json missing")
}

// PublishPlugins must succeed when the org has no custom plugins — the
// observability plugin alone is enough to ship a marketplace, since it's
// always emitted on publish.
func TestPluginsService_PublishPlugins_ObservabilityOnly(t *testing.T) {
	t.Parallel()

	mock := &mockGitHubPublisher{}
	ctx, ti := newTestPluginsServiceWithGitHub(t, mock)

	_, err := ti.service.PublishPlugins(ctx, &gen.PublishPluginsPayload{})
	require.NoError(t, err)

	claudeObservability, cursorObservability := orgObservabilitySlugs(t, ctx, ti)

	require.NotNil(t, mock.lastPushedFiles[claudeObservability+"/hooks/bootstrap.sh"], "claude observability bootstrap.sh missing")
	require.NotNil(t, mock.lastPushedFiles["cursor-plugins/"+cursorObservability+"/hooks/bootstrap.sh"], "cursor observability bootstrap.sh missing")

	for _, p := range []struct {
		path     string
		expected string
	}{
		{".claude-plugin/marketplace.json", claudeObservability},
		{".cursor-plugin/marketplace.json", cursorObservability},
	} {
		raw := mock.lastPushedFiles[p.path]
		require.NotNil(t, raw, p.path+" missing")
		var market struct {
			Plugins []struct {
				Name string `json:"name"`
			} `json:"plugins"`
		}
		require.NoError(t, json.Unmarshal(raw, &market))
		require.Len(t, market.Plugins, 1, "expected only observability plugin in %s", p.path)
		require.Equal(t, p.expected, market.Plugins[0].Name, "%s", p.path)
	}
}

// The observability config contains the freshly-minted hooks-scoped API key,
// while provider commands and bootstrappers remain secret-free.
func TestPluginsService_PublishPlugins_ObservabilityConfigContainsAPIKey(t *testing.T) {
	t.Parallel()

	mock := &mockGitHubPublisher{}
	ctx, ti := newTestPluginsServiceWithGitHub(t, mock)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)

	plugin, err := ti.service.CreatePlugin(ctx, &gen.CreatePluginPayload{Name: "Hook Key"})
	require.NoError(t, err)
	toolset := createTestToolset(t, ctx, ti.conn, "hookkey-toolset")
	_, err = ti.service.AddPluginServer(ctx, &gen.AddPluginServerPayload{
		PluginID:    plugin.ID,
		ToolsetID:   conv.PtrEmpty(toolset.ID.String()),
		DisplayName: conv.PtrEmpty("S"),
		Policy:      "required",
		SortOrder:   0,
	})
	require.NoError(t, err)

	_, err = ti.service.PublishPlugins(ctx, &gen.PublishPluginsPayload{})
	require.NoError(t, err)

	keys, err := keysrepo.New(ti.conn).ListAPIKeysByOrganization(ctx, authCtx.ActiveOrganizationID)
	require.NoError(t, err)
	var hooksKeyPrefix string
	for _, k := range keys {
		if strings.HasPrefix(k.Name, "plugins-hooks-") {
			hooksKeyPrefix = k.KeyPrefix
			break
		}
	}
	require.NotEmpty(t, hooksKeyPrefix, "expected a plugins-hooks-* API key")

	claudeObservability, cursorObservability := orgObservabilitySlugs(t, ctx, ti)
	// Relay configs embed the publish-time hooks key as the org-wide fallback:
	// per-user browser login still takes precedence when cached, but a machine
	// with no personal credentials sends through the baked key instead of
	// degrading to the unauthenticated pass-through.
	for _, root := range []string{claudeObservability, "cursor-plugins/" + cursorObservability} {
		config := string(mock.lastPushedFiles[root+"/speakeasy.json"])
		require.NotEmpty(t, config, root+"/speakeasy.json missing")
		require.Contains(t, config, hooksKeyPrefix)
		require.NotContains(t, config, "plugins-mcp-", "%s leaked the MCP key", root)
		require.NotContains(t, string(mock.lastPushedFiles[root+"/hooks/bootstrap.sh"]), hooksKeyPrefix)
		require.NotContains(t, string(mock.lastPushedFiles[root+"/hooks/hooks.json"]), hooksKeyPrefix)
	}
}

// The observability plugin must appear FIRST in each platform's marketplace
// listing so team admins see it before any feature plugins.
func TestPluginsService_PublishPlugins_ObservabilityListedFirstInMarketplace(t *testing.T) {
	t.Parallel()

	mock := &mockGitHubPublisher{}
	ctx, ti := newTestPluginsServiceWithGitHub(t, mock)

	// Create two feature plugins so we can verify order, not just presence.
	for _, name := range []string{"Alpha", "Bravo"} {
		p, err := ti.service.CreatePlugin(ctx, &gen.CreatePluginPayload{Name: name})
		require.NoError(t, err)
		ts := createTestToolset(t, ctx, ti.conn, "ts-"+name)
		_, err = ti.service.AddPluginServer(ctx, &gen.AddPluginServerPayload{
			PluginID:    p.ID,
			ToolsetID:   conv.PtrEmpty(ts.ID.String()),
			DisplayName: conv.PtrEmpty("Server " + name),
			Policy:      "required",
			SortOrder:   0,
		})
		require.NoError(t, err)
	}

	_, err := ti.service.PublishPlugins(ctx, &gen.PublishPluginsPayload{})
	require.NoError(t, err)

	claudeObservability, cursorObservability := orgObservabilitySlugs(t, ctx, ti)
	for _, p := range []struct {
		path        string
		expectFirst string
	}{
		{".claude-plugin/marketplace.json", claudeObservability},
		{".cursor-plugin/marketplace.json", cursorObservability},
	} {
		raw := mock.lastPushedFiles[p.path]
		require.NotNil(t, raw, p.path+" missing")
		var market struct {
			Plugins []struct {
				Name string `json:"name"`
			} `json:"plugins"`
		}
		require.NoError(t, json.Unmarshal(raw, &market))
		require.GreaterOrEqual(t, len(market.Plugins), 3, "expected observability + 2 features in %s", p.path)
		require.Equal(t, p.expectFirst, market.Plugins[0].Name, "observability plugin must be first in %s", p.path)
	}
}
func TestPluginsService_PublishPlugins_CodexPackageHappyPath(t *testing.T) {
	t.Parallel()

	mock := &mockGitHubPublisher{}
	ctx, ti := newTestPluginsServiceWithGitHub(t, mock)

	plugin, err := ti.service.CreatePlugin(ctx, &gen.CreatePluginPayload{Name: "Codex Test"})
	require.NoError(t, err)

	toolset := createTestToolset(t, ctx, ti.conn, "codex-toolset")
	_, err = ti.service.AddPluginServer(ctx, &gen.AddPluginServerPayload{
		PluginID:    plugin.ID,
		ToolsetID:   conv.PtrEmpty(toolset.ID.String()),
		DisplayName: conv.PtrEmpty("Codex Server"),
		Policy:      "required",
		SortOrder:   0,
	})
	require.NoError(t, err)

	_, err = ti.service.PublishPlugins(ctx, &gen.PublishPluginsPayload{})
	require.NoError(t, err)

	// Per-plugin manifest exists at the expected path.
	manifest := mock.lastPushedFiles["codex-test-codex/.codex-plugin/plugin.json"]
	require.NotNil(t, manifest, "codex plugin.json missing")

	var pluginManifest struct {
		Name       string `json:"name"`
		MCPServers string `json:"mcpServers"`
		Interface  struct {
			DisplayName string `json:"displayName"`
		} `json:"interface"`
	}
	require.NoError(t, json.Unmarshal(manifest, &pluginManifest))
	require.Equal(t, "codex-test-codex", pluginManifest.Name)
	require.Equal(t, "./.mcp.json", pluginManifest.MCPServers)
	require.Equal(t, "Codex Test", pluginManifest.Interface.DisplayName)

	// Per-plugin .mcp.json has the server with a baked-in bearer token.
	mcpFile := mock.lastPushedFiles["codex-test-codex/.mcp.json"]
	require.NotNil(t, mcpFile, "codex .mcp.json missing")

	var mcpConfig struct {
		MCPServers map[string]struct {
			URL         string            `json:"url"`
			HTTPHeaders map[string]string `json:"http_headers"`
		} `json:"mcpServers"`
	}
	require.NoError(t, json.Unmarshal(mcpFile, &mcpConfig))

	// The key is the display name sanitized to Codex's ^[a-zA-Z0-9_-]+$
	// server-name pattern — "Codex Server" would fail MCP client startup.
	server, ok := mcpConfig.MCPServers["Codex_Server"]
	require.True(t, ok)
	require.Contains(t, server.URL, "/mcp/")
	require.Contains(t, server.HTTPHeaders["Authorization"], "Bearer gram_local_")

	// Repo-root marketplace lists the codex plugin.
	mp := mock.lastPushedFiles[".agents/plugins/marketplace.json"]
	require.NotNil(t, mp, "codex marketplace.json missing")

	var market struct {
		Plugins []struct {
			Name   string `json:"name"`
			Source struct {
				Source string `json:"source"`
				Path   string `json:"path"`
			} `json:"source"`
			Policy struct {
				Installation   string `json:"installation"`
				Authentication string `json:"authentication"`
			} `json:"policy"`
		} `json:"plugins"`
	}
	require.NoError(t, json.Unmarshal(mp, &market))
	// Observability plugin ships first, then the feature plugin.
	require.Len(t, market.Plugins, 2)
	require.Contains(t, market.Plugins[0].Name, "observability-codex", "observability plugin must be first")
	require.Equal(t, "local", market.Plugins[0].Source.Source)
	require.Equal(t, "INSTALLED_BY_DEFAULT", market.Plugins[0].Policy.Installation)
	require.Equal(t, "ON_USE", market.Plugins[0].Policy.Authentication)
	require.Equal(t, "codex-test-codex", market.Plugins[1].Name)
	require.Equal(t, "local", market.Plugins[1].Source.Source)
	require.Equal(t, "./codex-test-codex", market.Plugins[1].Source.Path)
	require.Equal(t, "AVAILABLE", market.Plugins[1].Policy.Installation)
	// Private server + baked API key: nothing to prompt for, so install-silent.
	require.Equal(t, "ON_USE", market.Plugins[1].Policy.Authentication)
}

// Public servers map user-provided env configs to Codex's env_http_headers,
// so the user's shell environment populates the header at runtime without
// needing a separate prompt mechanism.
func TestPluginsService_PublishPlugins_CodexPublicToolsetEnvHeaders(t *testing.T) {
	t.Parallel()

	mock := &mockGitHubPublisher{}
	ctx, ti := newTestPluginsServiceWithGitHub(t, mock)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)

	plugin, err := ti.service.CreatePlugin(ctx, &gen.CreatePluginPayload{Name: "Codex Public"})
	require.NoError(t, err)

	toolset := createTestToolset(t, ctx, ti.conn, "codex-public-toolset")
	setTestToolsetVisibility(t, ctx, ti.conn, toolset, mcpservers.VisibilityPublic)

	mcpRepo := mcpmetarepo.New(ti.conn)
	metadata, err := mcpRepo.UpsertMetadataByMcpServerID(ctx, mcpmetarepo.UpsertMetadataByMcpServerIDParams{
		McpServerID:               toolset.ID,
		ProjectID:                 *authCtx.ProjectID,
		ExternalDocumentationUrl:  pgtype.Text{Valid: false},
		ExternalDocumentationText: pgtype.Text{Valid: false},
		LogoID:                    uuid.NullUUID{Valid: false},
		Instructions:              pgtype.Text{Valid: false},
		DefaultEnvironmentID:      uuid.NullUUID{Valid: false},
		InstallationOverrideUrl:   pgtype.Text{Valid: false},
	})
	require.NoError(t, err)
	_, err = mcpRepo.UpsertEnvironmentConfig(ctx, mcpmetarepo.UpsertEnvironmentConfigParams{
		ProjectID:         *authCtx.ProjectID,
		McpMetadataID:     metadata.ID,
		VariableName:      "ANALYTICS_API_KEY",
		HeaderDisplayName: pgtype.Text{String: "Authorization", Valid: true},
		ProvidedBy:        "user",
	})
	require.NoError(t, err)

	_, err = ti.service.AddPluginServer(ctx, &gen.AddPluginServerPayload{
		PluginID:    plugin.ID,
		ToolsetID:   conv.PtrEmpty(toolset.ID.String()),
		DisplayName: conv.PtrEmpty("Public Codex Server"),
		Policy:      "required",
		SortOrder:   0,
	})
	require.NoError(t, err)

	_, err = ti.service.PublishPlugins(ctx, &gen.PublishPluginsPayload{})
	require.NoError(t, err)

	mcpFile := mock.lastPushedFiles["codex-public-codex/.mcp.json"]
	require.NotNil(t, mcpFile)

	var mcpConfig struct {
		MCPServers map[string]struct {
			URL            string            `json:"url"`
			EnvHTTPHeaders map[string]string `json:"env_http_headers"`
			HTTPHeaders    map[string]string `json:"http_headers"`
		} `json:"mcpServers"`
	}
	require.NoError(t, json.Unmarshal(mcpFile, &mcpConfig))

	server, ok := mcpConfig.MCPServers["Public_Codex_Server"]
	require.True(t, ok)
	// Codex resolves env_http_headers["Authorization"] to the prefixed env var
	// at runtime and uses its value as the Authorization header.
	wantEnvVar, err := plugins.PluginEnvVarName(plugins.PluginServerInfo{ID: toolset.ID.String(), Slug: toolset.Slug}, "ANALYTICS_API_KEY")
	require.NoError(t, err)
	require.Equal(t, wantEnvVar, server.EnvHTTPHeaders["Authorization"])
	require.Empty(t, server.HTTPHeaders, "public servers must not bake in static headers")
}

// Disabled MCP toolsets must be filtered from Codex output too — same
// guarantee as Claude/Cursor since the underlying query is shared.
func TestPluginsService_PublishPlugins_CodexSkipsDisabledMCPToolsets(t *testing.T) {
	t.Parallel()

	mock := &mockGitHubPublisher{}
	ctx, ti := newTestPluginsServiceWithGitHub(t, mock)

	plugin, err := ti.service.CreatePlugin(ctx, &gen.CreatePluginPayload{Name: "Codex Mixed"})
	require.NoError(t, err)

	enabled := createTestToolset(t, ctx, ti.conn, "codex-enabled")
	disabled := createTestToolset(t, ctx, ti.conn, "codex-disabled")

	for _, ts := range []toolsetsrepo.Toolset{enabled, disabled} {
		_, err = ti.service.AddPluginServer(ctx, &gen.AddPluginServerPayload{
			PluginID:    plugin.ID,
			ToolsetID:   conv.PtrEmpty(ts.ID.String()),
			DisplayName: conv.PtrEmpty("Server " + ts.Name),
			Policy:      "required",
			SortOrder:   0,
		})
		require.NoError(t, err)
	}

	setTestToolsetVisibility(t, ctx, ti.conn, disabled, mcpservers.VisibilityDisabled)

	_, err = ti.service.PublishPlugins(ctx, &gen.PublishPluginsPayload{})
	require.NoError(t, err)

	mcpFile := mock.lastPushedFiles["codex-mixed-codex/.mcp.json"]
	require.NotNil(t, mcpFile)

	var mcpConfig struct {
		MCPServers map[string]json.RawMessage `json:"mcpServers"`
	}
	require.NoError(t, json.Unmarshal(mcpFile, &mcpConfig))

	require.Contains(t, mcpConfig.MCPServers, "Server_codex-enabled")
	require.NotContains(t, mcpConfig.MCPServers, "Server_codex-disabled")
}

func TestPluginsService_PublishProject_SkipsWhenUnchanged(t *testing.T) {
	t.Parallel()

	mock := &mockGitHubPublisher{}
	ctx, ti := newTestPluginsServiceWithGitHub(t, mock)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)

	plugin, err := ti.service.CreatePlugin(ctx, &gen.CreatePluginPayload{Name: "Skip Test"})
	require.NoError(t, err)

	toolset := createTestToolset(t, ctx, ti.conn, "skip-toolset")
	_, err = ti.service.AddPluginServer(ctx, &gen.AddPluginServerPayload{
		PluginID:    plugin.ID,
		ToolsetID:   conv.PtrEmpty(toolset.ID.String()),
		DisplayName: conv.PtrEmpty("Skip Server"),
		Policy:      "required",
		SortOrder:   0,
	})
	require.NoError(t, err)

	input := plugins.PublishProjectInput{
		ProjectID:       *authCtx.ProjectID,
		CreatedByUserID: authCtx.UserID,
		CommitMessage:   "Update plugin packages",
		SkipIfUnchanged: true,
	}

	// First publish: no fingerprint on record yet, so it must publish.
	first, err := ti.service.PublishProject(ctx, input)
	require.NoError(t, err)
	require.False(t, first.Skipped)
	require.True(t, mock.pushFilesCalled)

	// Second publish, nothing changed: the fingerprint matches, so it skips
	// without touching GitHub or minting keys.
	mock.pushFilesCalled = false
	mock.createRepoCalled = false
	mock.addCollaboratorCalled = false
	second, err := ti.service.PublishProject(ctx, input)
	require.NoError(t, err)
	require.True(t, second.Skipped, "unchanged project must be skipped")
	require.False(t, mock.pushFilesCalled, "skipped publish must not push to GitHub")
	require.False(t, mock.createRepoCalled, "skipped publish must not call CreateRepo")
	require.False(t, mock.addCollaboratorCalled, "skipped publish must not add collaborators")

	// Changing the plugin set changes the fingerprint, forcing a re-publish.
	toolset2 := createTestToolset(t, ctx, ti.conn, "skip-toolset-2")
	_, err = ti.service.AddPluginServer(ctx, &gen.AddPluginServerPayload{
		PluginID:    plugin.ID,
		ToolsetID:   conv.PtrEmpty(toolset2.ID.String()),
		DisplayName: conv.PtrEmpty("Skip Server 2"),
		Policy:      "optional",
		SortOrder:   1,
	})
	require.NoError(t, err)

	third, err := ti.service.PublishProject(ctx, input)
	require.NoError(t, err)
	require.False(t, third.Skipped, "changed plugin set must re-publish")
	require.True(t, mock.pushFilesCalled)
}

// hooksFilesOf returns the observability (hooks) plugin files from a pushed file
// map. The root speakeasy.json carries settings and the hooks/ directory carries
// provider commands and bootstrappers, so both are needed to detect regeneration.
func hooksFilesOf(files map[string][]byte) map[string]string {
	out := make(map[string]string)
	for p, c := range files {
		if strings.Contains(p, "/hooks/") || (strings.Contains(p, "observability") && strings.HasSuffix(p, "/speakeasy.json")) {
			out[p] = string(c)
		}
	}
	return out
}

func filesWithPrefix(files map[string][]byte, prefix string) map[string]string {
	out := make(map[string]string)
	for p, content := range files {
		if strings.HasPrefix(p, prefix) {
			out[p] = string(content)
		}
	}
	return out
}

// observabilityManifestVersion extracts the version stamped into the pushed
// Claude observability plugin.json — the value platform marketplaces compare
// to decide whether installed copies refresh.
func observabilityManifestVersion(t *testing.T, files map[string][]byte) string {
	t.Helper()
	for p, c := range files {
		if strings.Contains(p, "observability") && strings.HasSuffix(p, ".claude-plugin/plugin.json") {
			var meta struct {
				Version string `json:"version"`
			}
			require.NoError(t, json.Unmarshal(c, &meta), "parse %s", p)
			require.NotEmpty(t, meta.Version)
			return meta.Version
		}
	}
	t.Fatal("no claude observability plugin.json among pushed files")
	return ""
}

// An MCP-only republish must carry the observability (hooks) plugin verbatim —
// the whole point of decoupling the two components. The hooks files (including
// their embedded hooks API key) must be byte-identical across a publish driven
// solely by an MCP content change.
func TestPluginsService_PublishProject_MCPChangeCarriesHooksVerbatim(t *testing.T) {
	t.Parallel()

	mock := &mockGitHubPublisher{}
	ctx, ti := newTestPluginsServiceWithGitHub(t, mock)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)

	plugin, err := ti.service.CreatePlugin(ctx, &gen.CreatePluginPayload{Name: "Carry Hooks"})
	require.NoError(t, err)

	toolset := createTestToolset(t, ctx, ti.conn, "carry-toolset")
	_, err = ti.service.AddPluginServer(ctx, &gen.AddPluginServerPayload{
		PluginID:    plugin.ID,
		ToolsetID:   conv.PtrEmpty(toolset.ID.String()),
		DisplayName: conv.PtrEmpty("Carry Server"),
		Policy:      "required",
		SortOrder:   0,
	})
	require.NoError(t, err)
	distributeTestSkill(t, ctx, ti, plugin.ID, "carry-hooks-skill")

	input := plugins.PublishProjectInput{
		ProjectID:       *authCtx.ProjectID,
		CreatedByUserID: authCtx.UserID,
		CommitMessage:   "Update plugin packages",
		SkipIfUnchanged: true,
	}

	first, err := ti.service.PublishProject(ctx, input)
	require.NoError(t, err)
	require.False(t, first.Skipped)

	hooksBefore := hooksFilesOf(mock.lastPushedFiles)
	require.NotEmpty(t, hooksBefore, "first publish must emit hooks files")
	orgID := publishOrgID(t, ctx, ti.conn, *authCtx.ProjectID)
	hooksKeysBefore := countPluginHooksKeys(t, ctx, ti.conn, orgID)

	// Change the plugin set — an MCP-only change; hooksGeneratorVersion is untouched.
	toolset2 := createTestToolset(t, ctx, ti.conn, "carry-toolset-2")
	_, err = ti.service.AddPluginServer(ctx, &gen.AddPluginServerPayload{
		PluginID:    plugin.ID,
		ToolsetID:   conv.PtrEmpty(toolset2.ID.String()),
		DisplayName: conv.PtrEmpty("Carry Server 2"),
		Policy:      "optional",
		SortOrder:   1,
	})
	require.NoError(t, err)

	second, err := ti.service.PublishProject(ctx, input)
	require.NoError(t, err)
	require.False(t, second.Skipped, "MCP change must republish")
	require.True(t, mock.getRepoFilesCalled, "carrying hooks requires fetching the existing repo")

	hooksAfter := hooksFilesOf(mock.lastPushedFiles)
	require.Equal(t, hooksBefore, hooksAfter, "hooks subtree must be carried verbatim across an MCP-only publish")
	require.Equal(t, hooksKeysBefore, countPluginHooksKeys(t, ctx, ti.conn, orgID), "MCP regeneration must not mint a hooks key")

	// Each fetched file is a GitHub round trip, so an MCP-only publish must
	// download exactly the hooks subtree it carries, not the MCP files it is
	// about to regenerate.
	observabilityPushed := slices.Sorted(maps.Keys(filesWithSubstring(mock.lastPushedFiles, "-observability")))
	require.NotEmpty(t, observabilityPushed)
	require.Equal(t, observabilityPushed, slices.Sorted(maps.Keys(mock.lastFetchedFiles)), "an MCP-only publish must fetch only the hooks subtree it carries")
}

// A hooks-only change carries the MCP component, so the publish must fetch the
// MCP files and none of the hooks subtree it is about to regenerate.
func TestPluginsService_PublishProject_HooksChangeFetchesOnlyMCPFiles(t *testing.T) {
	t.Parallel()

	mock := &mockGitHubPublisher{}
	ctx, ti := newTestPluginsServiceWithGitHub(t, mock)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)

	phasedRolloutFixture(t, ctx, ti, mock, "Fetch MCP Only")
	mcpBefore := filesWithoutSubstring(mock.lastPushedFiles, "-observability")

	orgID := publishOrgID(t, ctx, ti.conn, *authCtx.ProjectID)
	features := &feature.InMemory{}
	features.SetFlagPayload(feature.FlagHooksRollout, orgID, []byte(`{"version": 9999}`))
	pub := newTestPluginPublisher(t, ti, mock, features)

	res, err := pub.PublishProject(ctx, plugins.PublishProjectInput{
		ProjectID:       *authCtx.ProjectID,
		CreatedByUserID: authCtx.UserID,
		CommitMessage:   "hooks only",
		SkipIfUnchanged: true,
	})
	require.NoError(t, err)
	require.False(t, res.Skipped)

	// The shared marketplace manifests and README are regenerated on every
	// publish, so the fetch must cover exactly the published MCP files.
	for _, shared := range sharedMarketplaceFiles {
		require.Contains(t, mcpBefore, shared)
		delete(mcpBefore, shared)
	}
	require.NotEmpty(t, mcpBefore)
	require.Equal(t, slices.Sorted(maps.Keys(mcpBefore)), slices.Sorted(maps.Keys(mock.lastFetchedFiles)), "a hooks-only publish must fetch exactly the MCP files it carries")
	for path, content := range mcpBefore {
		require.Equal(t, content, string(mock.lastPushedFiles[path]), "carried MCP file %s must be pushed verbatim", path)
	}
}

// sharedMarketplaceFiles are the repo-root files generateSharedFiles writes;
// they are regenerated on every publish and never carried.
var sharedMarketplaceFiles = []string{
	".claude-plugin/marketplace.json",
	".cursor-plugin/marketplace.json",
	".agents/plugins/marketplace.json",
	"marketplace.json",
	"README.md",
}

func filesWithSubstring(files map[string][]byte, substr string) map[string]string {
	out := make(map[string]string)
	for p, content := range files {
		if strings.Contains(p, substr) {
			out[p] = string(content)
		}
	}
	return out
}

func filesWithoutSubstring(files map[string][]byte, substr string) map[string]string {
	out := make(map[string]string)
	for p, content := range files {
		if !strings.Contains(p, substr) {
			out[p] = string(content)
		}
	}
	return out
}

// phasedRolloutFixture creates a published project and rewinds its stored hooks
// version to "0", leaving a pending hooks bump for the phased rollout to gate.
// It returns the baseline hooks files so callers can assert carry-vs-regenerate.
func phasedRolloutFixture(t *testing.T, ctx context.Context, ti *testInstance, mock *mockGitHubPublisher, name string) (pluginID string, hooksBaseline map[string]string) {
	t.Helper()

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)

	plugin, err := ti.service.CreatePlugin(ctx, &gen.CreatePluginPayload{Name: name})
	require.NoError(t, err)

	toolset := createTestToolset(t, ctx, ti.conn, name+"-toolset")
	_, err = ti.service.AddPluginServer(ctx, &gen.AddPluginServerPayload{
		PluginID:    plugin.ID,
		ToolsetID:   conv.PtrEmpty(toolset.ID.String()),
		DisplayName: conv.PtrEmpty(name + " Server"),
		Policy:      "required",
		SortOrder:   0,
	})
	require.NoError(t, err)

	// Baseline publish (non-phased) records the current hooks version + MCP
	// fingerprints, then we rewind the stored hooks version so a bump is pending.
	_, err = ti.service.PublishProject(ctx, plugins.PublishProjectInput{
		ProjectID:       *authCtx.ProjectID,
		CreatedByUserID: authCtx.UserID,
		CommitMessage:   "baseline",
		SkipIfUnchanged: true,
	})
	require.NoError(t, err)

	hooksBaseline = hooksFilesOf(mock.lastPushedFiles)
	require.NotEmpty(t, hooksBaseline, "baseline publish must emit hooks files")

	rewindPublishedHooksVersion(t, ctx, ti.conn, *authCtx.ProjectID, "0")

	return plugin.ID, hooksBaseline
}

// A phase-gated org that is NOT in the rollout must not receive a pending hooks
// bump: with no MCP change, the publish skips entirely and the stored hooks
// version is left untouched (the org stays on what it already has).
func TestPluginsService_PublishProject_PhasedRollout_NonEligibleBlocksHooksBump(t *testing.T) {
	t.Parallel()

	mock := &mockGitHubPublisher{}
	ctx, ti := newTestPluginsServiceWithGitHub(t, mock)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)

	phasedRolloutFixture(t, ctx, ti, mock, "Phased NonEligible")

	// Empty provider → no clearance payload → org is not in the rollout phase.
	pub := newTestPluginPublisher(t, ti, mock, &feature.InMemory{})

	mock.pushFilesCalled = false
	mock.getRepoFilesCalled = false
	res, err := pub.PublishProject(ctx, plugins.PublishProjectInput{
		ProjectID:       *authCtx.ProjectID,
		CreatedByUserID: authCtx.UserID,
		CommitMessage:   "phased",
		SkipIfUnchanged: true,
	})
	require.NoError(t, err)
	require.True(t, res.Skipped, "non-eligible org with a pending hooks bump and no content change must skip")
	require.False(t, mock.pushFilesCalled, "a gated hooks bump must not push to GitHub")
	require.Equal(t, "0", publishedHooksVersion(t, ctx, ti.conn, *authCtx.ProjectID), "gated org keeps its old hooks version")
}

// An org cleared by the FlagHooksRollout payload rolls the pending hooks bump
// forward: hooks are regenerated (fresh key, so the subtree differs) and the
// stored version advances off the rewound value.
func TestPluginsService_PublishProject_PhasedRollout_EligibleGetsHooksBump(t *testing.T) {
	t.Parallel()

	mock := &mockGitHubPublisher{}
	ctx, ti := newTestPluginsServiceWithGitHub(t, mock)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)

	phasedRolloutFixture(t, ctx, ti, mock, "Phased Eligible")

	orgID := publishOrgID(t, ctx, ti.conn, *authCtx.ProjectID)
	hooksKeysBefore := countPluginHooksKeys(t, ctx, ti.conn, orgID)

	// A pin above any plausible generator version clears this org for the bump.
	features := &feature.InMemory{}
	features.SetFlagPayload(feature.FlagHooksRollout, orgID, []byte(`{"version": 9999}`))
	pub := newTestPluginPublisher(t, ti, mock, features)

	mock.pushFilesCalled = false
	res, err := pub.PublishProject(ctx, plugins.PublishProjectInput{
		ProjectID:       *authCtx.ProjectID,
		CreatedByUserID: authCtx.UserID,
		CommitMessage:   "phased",
		SkipIfUnchanged: true,
	})
	require.NoError(t, err)
	require.False(t, res.Skipped, "eligible org must roll the pending hooks bump forward")
	require.True(t, mock.pushFilesCalled)

	// A regenerated hooks component mints a fresh hooks-scoped key (the hook
	// scripts themselves no longer embed the key, so their bytes are stable).
	require.Equal(t, hooksKeysBefore+1, countPluginHooksKeys(t, ctx, ti.conn, orgID), "eligible org regenerates the hooks subtree with a fresh key")
	require.NotEqual(t, "0", publishedHooksVersion(t, ctx, ti.conn, *authCtx.ProjectID), "eligible org advances its stored hooks version")
}

// MCP content changes must publish regardless of the hooks rollout phase: a
// gated org still gets its MCP update, and its hooks are carried verbatim rather
// than rolled forward.
func TestPluginsService_PublishProject_PhasedRollout_MCPPublishesRegardlessOfPhase(t *testing.T) {
	t.Parallel()

	mock := &mockGitHubPublisher{}
	ctx, ti := newTestPluginsServiceWithGitHub(t, mock)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)

	pluginID, hooksBefore := phasedRolloutFixture(t, ctx, ti, mock, "Phased MCP")
	orgID := publishOrgID(t, ctx, ti.conn, *authCtx.ProjectID)
	hooksKeysBefore := countPluginHooksKeys(t, ctx, ti.conn, orgID)

	// An MCP content change (new server) while the org remains phase-gated.
	toolset2 := createTestToolset(t, ctx, ti.conn, "phased-mcp-2")
	_, err := ti.service.AddPluginServer(ctx, &gen.AddPluginServerPayload{
		PluginID:    pluginID,
		ToolsetID:   conv.PtrEmpty(toolset2.ID.String()),
		DisplayName: conv.PtrEmpty("Phased MCP Server 2"),
		Policy:      "optional",
		SortOrder:   1,
	})
	require.NoError(t, err)

	pub := newTestPluginPublisher(t, ti, mock, &feature.InMemory{})

	mock.pushFilesCalled = false
	mock.getRepoFilesCalled = false
	res, err := pub.PublishProject(ctx, plugins.PublishProjectInput{
		ProjectID:       *authCtx.ProjectID,
		CreatedByUserID: authCtx.UserID,
		CommitMessage:   "phased",
		SkipIfUnchanged: true,
	})
	require.NoError(t, err)
	require.False(t, res.Skipped, "MCP content change must publish even for a phase-gated org")
	require.True(t, mock.pushFilesCalled)
	require.True(t, mock.getRepoFilesCalled, "carrying hooks requires fetching the existing repo")

	hooksAfter := hooksFilesOf(mock.lastPushedFiles)
	require.Equal(t, hooksBefore, hooksAfter, "phase-gated org carries hooks verbatim while MCP publishes")
	require.Equal(t, hooksKeysBefore, countPluginHooksKeys(t, ctx, ti.conn, orgID), "carrying hooks must not mint a new hooks key")
	require.Equal(t, "0", publishedHooksVersion(t, ctx, ti.conn, *authCtx.ProjectID), "an MCP publish must not advance a gated org's hooks version")
}

// Flipping an org-level hooks setting must regenerate the hooks subtree on the
// next publish even though hooksGeneratorVersion is unchanged: the rendered
// scripts bake the setting in, so carrying them verbatim would leave the old
// behavior live until an unrelated generator bump. The persisted
// published_hooks_config is what detects the flip. The org is cleared for the
// current hooks version up front — a non-eligible org would defer the flip
// instead (see hooks_config_test.go for the deferral path).
func TestPluginsService_PublishProject_RegeneratesHooksOnBrowserLoginFlip(t *testing.T) {
	t.Parallel()

	mock := &mockGitHubPublisher{}
	features := &feature.InMemory{}
	ctx, ti := newTestPluginsServiceWithGitHubAndFeatures(t, mock, features)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)

	// Pin above any real generator version so the flip regenerates rather than
	// defers under the rollout gate.
	features.SetFlagPayload(feature.FlagHooksRollout, authCtx.ActiveOrganizationID, []byte(`{"version": 9999}`))

	plugin, err := ti.service.CreatePlugin(ctx, &gen.CreatePluginPayload{Name: "Flip Hooks"})
	require.NoError(t, err)
	_, err = ti.service.CreatePlugin(ctx, &gen.CreatePluginPayload{Name: "Carry Agent Plugin"})
	require.NoError(t, err)

	toolset := createTestToolset(t, ctx, ti.conn, "flip-toolset")
	_, err = ti.service.AddPluginServer(ctx, &gen.AddPluginServerPayload{
		PluginID:    plugin.ID,
		ToolsetID:   conv.PtrEmpty(toolset.ID.String()),
		DisplayName: conv.PtrEmpty("Flip Server"),
		Policy:      "required",
		SortOrder:   0,
	})
	require.NoError(t, err)

	input := plugins.PublishProjectInput{
		ProjectID:       *authCtx.ProjectID,
		CreatedByUserID: authCtx.UserID,
		CommitMessage:   "Update plugin packages",
		SkipIfUnchanged: true,
	}

	first, err := ti.service.PublishProject(ctx, input)
	require.NoError(t, err)
	require.False(t, first.Skipped)
	hooksBefore := hooksFilesOf(mock.lastPushedFiles)
	require.NotEmpty(t, hooksBefore)
	agentPluginBefore := filesWithPrefix(mock.lastPushedFiles, "agent-plugins/carry-agent-plugin/")
	require.NotEmpty(t, agentPluginBefore)
	versionBefore := observabilityManifestVersion(t, mock.lastPushedFiles)

	_, pfErr := productfeaturesrepo.New(ti.conn).EnableFeature(ctx, productfeaturesrepo.EnableFeatureParams{
		OrganizationID: authCtx.ActiveOrganizationID,
		FeatureName:    string(productfeatures.FeatureHooksBrowserLogin),
	})
	require.NoError(t, pfErr)

	second, err := ti.service.PublishProject(ctx, input)
	require.NoError(t, err)
	require.False(t, second.Skipped, "a hooks settings flip must republish")
	hooksAfter := hooksFilesOf(mock.lastPushedFiles)
	require.NotEqual(t, hooksBefore, hooksAfter,
		"hooks subtree must be regenerated, not carried, after a settings flip")
	require.NotEqual(t, versionBefore, observabilityManifestVersion(t, mock.lastPushedFiles),
		"the observability plugin.json version must move on a settings flip, or installed copies never refresh")
	require.Equal(t, agentPluginBefore, filesWithPrefix(mock.lastPushedFiles, "agent-plugins/carry-agent-plugin/"),
		"a hooks-only publish must carry the shared feature package byte-for-byte")

	// The regenerated config is persisted, so the next unchanged rollout skips.
	third, err := ti.service.PublishProject(ctx, input)
	require.NoError(t, err)
	require.True(t, third.Skipped, "republishing with the same settings must skip again")
}

// A dashboard publish (PublishPlugins, which never skips) must still record the
// fingerprint, so a subsequent automated rollout sees the project as unchanged.
func TestPluginsService_PublishProject_SkipsAfterDashboardPublish(t *testing.T) {
	t.Parallel()

	mock := &mockGitHubPublisher{}
	ctx, ti := newTestPluginsServiceWithGitHub(t, mock)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)

	plugin, err := ti.service.CreatePlugin(ctx, &gen.CreatePluginPayload{Name: "Dashboard Then Rollout"})
	require.NoError(t, err)

	toolset := createTestToolset(t, ctx, ti.conn, "dashboard-toolset")
	_, err = ti.service.AddPluginServer(ctx, &gen.AddPluginServerPayload{
		PluginID:    plugin.ID,
		ToolsetID:   conv.PtrEmpty(toolset.ID.String()),
		DisplayName: conv.PtrEmpty("Dashboard Server"),
		Policy:      "required",
		SortOrder:   0,
	})
	require.NoError(t, err)

	_, err = ti.service.PublishPlugins(ctx, &gen.PublishPluginsPayload{})
	require.NoError(t, err)
	require.True(t, mock.pushFilesCalled)

	mock.pushFilesCalled = false
	result, err := ti.service.PublishProject(ctx, plugins.PublishProjectInput{
		ProjectID:       *authCtx.ProjectID,
		CreatedByUserID: authCtx.UserID,
		CommitMessage:   "Update plugin packages",
		SkipIfUnchanged: true,
	})
	require.NoError(t, err)
	require.True(t, result.Skipped, "rollout must skip a project the dashboard just published unchanged")
	require.False(t, mock.pushFilesCalled)
}
