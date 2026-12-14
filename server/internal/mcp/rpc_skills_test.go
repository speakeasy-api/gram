package mcp_test

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/auth/chatsessions"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/feature"
	keysrepo "github.com/speakeasy-api/gram/server/internal/keys/repo"
	"github.com/speakeasy-api/gram/server/internal/mcp/mcpskills"
	"github.com/speakeasy-api/gram/server/internal/mcp/mcpversions"
	"github.com/speakeasy-api/gram/server/internal/mcpidentity"
	mcpserversrepo "github.com/speakeasy-api/gram/server/internal/mcpservers/repo"
	oauthrepo "github.com/speakeasy-api/gram/server/internal/oauth/repo"
	"github.com/speakeasy-api/gram/server/internal/oops"
	skillsrepo "github.com/speakeasy-api/gram/server/internal/skills/repo"
	"github.com/speakeasy-api/gram/server/internal/telemetry"
	"github.com/speakeasy-api/gram/server/internal/testenv/testrepo"
	toolsetsrepo "github.com/speakeasy-api/gram/server/internal/toolsets/repo"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

// skillsFixture is one public hosted toolset in the test user's project,
// wrapped by one enabled MCP server, with the Skills extension flag on for the
// owning organization, plus the ids a test needs to link skills to it.
type skillsFixture struct {
	authCtx        *contextvalues.AuthContext
	projectID      uuid.UUID
	organizationID string
	toolsetID      uuid.UUID
	serverID       uuid.UUID
	projectSlug    string
	mcpSlug        string
}

// uri is the skill URI the fixture's endpoint serves the named skill at.
func (f *skillsFixture) uri(name string) string {
	return mcpskills.SkillURI(f.projectSlug, name)
}

func newSkillsFixture(t *testing.T, ctx context.Context, ti *testInstance) *skillsFixture {
	t.Helper()

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	require.NotNil(t, authCtx.ProjectID)
	require.NotNil(t, authCtx.ProjectSlug)

	slug := "skills-" + uuid.NewString()[:8]
	toolset := createPublicMCPToolset(t, ctx, ti, authCtx, slug)
	ti.features.SetFlag(feature.FlagSkillsOverMCP, authCtx.ActiveOrganizationID, true)

	return &skillsFixture{
		authCtx:        authCtx,
		projectID:      *authCtx.ProjectID,
		organizationID: authCtx.ActiveOrganizationID,
		toolsetID:      toolset.ID,
		// The canonical server shares the toolset id and serves its legacy slug.
		serverID:    toolset.ID,
		projectSlug: *authCtx.ProjectSlug,
		mcpSlug:     toolset.McpSlug.String,
	}
}

func skillContent(name, description string) string {
	return fmt.Sprintf("---\nname: %s\ndescription: %s\n---\n\n# %s\n", name, description, name)
}

func rawSHA256(content string) string {
	digest := sha256.Sum256([]byte(content))
	return hex.EncodeToString(digest[:])
}

// servedSkill links one skill with one spec-valid version to the fixture's
// server. It returns the skill's id and the served content.
func servedSkill(t *testing.T, ctx context.Context, ti *testInstance, f *skillsFixture, name string) (uuid.UUID, string) {
	t.Helper()

	return servedSkillOn(t, ctx, ti, f, name, f.serverID)
}

// servedSkillOn is servedSkill with the skill linked to the given server.
func servedSkillOn(t *testing.T, ctx context.Context, ti *testInstance, f *skillsFixture, name string, serverID uuid.UUID) (uuid.UUID, string) {
	t.Helper()

	return servedSkillAt(t, ctx, ti, f, name, mcpskills.MCPServerTarget(serverID))
}

// servedSkillAt is servedSkill with the skill linked to the given target.
func servedSkillAt(t *testing.T, ctx context.Context, ti *testInstance, f *skillsFixture, name string, target mcpskills.Target) (uuid.UUID, string) {
	t.Helper()

	content := skillContent(name, "Serves "+name+".")
	skillsQueries := skillsrepo.New(ti.conn)
	skill, err := skillsQueries.CreateSkill(ctx, skillsrepo.CreateSkillParams{
		ProjectID: f.projectID, Name: name, DisplayName: name, Summary: pgtype.Text{},
	})
	require.NoError(t, err)

	_, err = skillsQueries.CreateSkillVersion(ctx, skillsrepo.CreateSkillVersionParams{
		Content: content, CanonicalSha256: rawSHA256(content), RawSha256: rawSHA256(content), Description: pgtype.Text{},
		Metadata: []byte("{}"), SpecValid: true, ValidationErrors: []byte("[]"), CreatedByUserID: f.authCtx.UserID,
		ProjectID: f.projectID, SkillID: skill.ID,
	})
	require.NoError(t, err)

	_, err = mcpskills.CreateLink(ctx, ti.conn, mcpskills.NewLink{
		OrganizationID:  f.organizationID,
		ProjectID:       f.projectID,
		SkillID:         skill.ID,
		PinnedVersionID: nil,
		Target:          target,
		CreatedByUserID: f.authCtx.UserID,
	})
	require.NoError(t, err)

	return skill.ID, content
}

// makeDiscoverBody builds a 2026-07-28 server/discover request, which
// carries its declaration in `_meta` alongside the MCP-Protocol-Version header.
func makeDiscoverBody(t *testing.T) []byte {
	t.Helper()

	return makeMetaRPCBody(t, mcpversions.MethodServerDiscover, map[string]any{
		"_meta": map[string]any{
			"io.modelcontextprotocol/protocolVersion":    mcpversions.Version20260728,
			"io.modelcontextprotocol/clientInfo":         map[string]any{"name": "skills-client", "version": "1.0.0"},
			"io.modelcontextprotocol/clientCapabilities": map[string]any{},
		},
	})
}

// requireRPCResult decodes a successful response and returns its result.
func requireRPCResult(t *testing.T, w *httptest.ResponseRecorder) map[string]json.RawMessage {
	t.Helper()

	require.Equal(t, http.StatusOK, w.Code, "body=%s", w.Body.String())
	rpc := decodeRPCResponse(t, w)
	require.NotContains(t, rpc, "error", "body=%s", w.Body.String())

	var result map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(rpc["result"], &result))
	return result
}

// requireRPCErrorCode asserts the response carries a JSON-RPC error with the
// given code.
func requireRPCErrorCode(t *testing.T, w *httptest.ResponseRecorder, code oops.MCPCode) {
	t.Helper()

	rpc := decodeRPCResponse(t, w)
	require.Contains(t, rpc, "error", "body=%s", w.Body.String())

	var rpcErr struct {
		Code    oops.MCPCode `json:"code"`
		Message string       `json:"message"`
	}
	require.NoError(t, json.Unmarshal(rpc["error"], &rpcErr))
	require.Equal(t, code, rpcErr.Code, "body=%s", w.Body.String())
}

// requireSkillsCapability asserts the capabilities map declares the Skills
// extension with no optional features, and that the resources capability it
// depends on is declared too.
func requireSkillsCapability(t *testing.T, rawCapabilities json.RawMessage) {
	t.Helper()

	var capabilities map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(rawCapabilities, &capabilities))
	require.Contains(t, capabilities, "resources")
	require.Contains(t, capabilities, "extensions")

	var extensions map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(capabilities["extensions"], &extensions))
	require.JSONEq(t, `{}`, string(extensions[mcpversions.ExtensionSkills]))
}

// wireSkill is a SEP-2640 skill entry as a client decodes it.
type wireSkill struct {
	URI         string         `json:"uri"`
	Frontmatter map[string]any `json:"frontmatter"`
	Resources   []struct {
		URI    string `json:"uri"`
		Digest string `json:"digest"`
		Size   int    `json:"size"`
	} `json:"resources"`
}

func requireWireSkill(t *testing.T, f *skillsFixture, skill wireSkill, name, content string) {
	t.Helper()

	uri := f.uri(name)
	require.Equal(t, uri, skill.URI)
	require.Equal(t, name, skill.Frontmatter["name"])
	require.Equal(t, "Serves "+name+".", skill.Frontmatter["description"])
	require.NotContains(t, skill.Frontmatter, "allowed-tools")
	require.Len(t, skill.Resources, 1)
	require.Equal(t, uri, skill.Resources[0].URI)
	require.Equal(t, "sha256:"+rawSHA256(content), skill.Resources[0].Digest)
	require.Equal(t, len(content), skill.Resources[0].Size)
}

func TestServePublic_Skills_InitializeAdvertisesExtensionWhenFlagOn(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestMCPService(t)
	f := newSkillsFixture(t, ctx, ti)

	w, err := servePublicHTTP(t, ctx, ti, f.mcpSlug, makeInitializeBody(), "", nil)
	require.NoError(t, err)
	result := requireRPCResult(t, w)
	requireSkillsCapability(t, result["capabilities"])
}

func TestServePublic_Skills_InitializeOmitsExtensionWhenFlagOff(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestMCPService(t)
	f := newSkillsFixture(t, ctx, ti)
	ti.features.SetFlag(feature.FlagSkillsOverMCP, f.organizationID, false)

	w, err := servePublicHTTP(t, ctx, ti, f.mcpSlug, makeInitializeBody(), "", nil)
	require.NoError(t, err)
	result := requireRPCResult(t, w)

	var capabilities map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(result["capabilities"], &capabilities))
	require.Contains(t, capabilities, "resources")
	require.NotContains(t, capabilities, "extensions")
}

func TestServePublic_Skills_DiscoverAdvertisesExtension(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestMCPService(t)
	f := newSkillsFixture(t, ctx, ti)

	w, err := servePublicHTTP(t, ctx, ti, f.mcpSlug, makeDiscoverBody(t), "", map[string]string{
		mcpversions.HTTPHeader: mcpversions.Version20260728,
		"Mcp-Method":           mcpversions.MethodServerDiscover,
	})
	require.NoError(t, err)
	result := requireRPCResult(t, w)
	requireSkillsCapability(t, result["capabilities"])
}

func TestServePublic_Skills_ListServesLinkedSkills(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestMCPService(t)
	f := newSkillsFixture(t, ctx, ti)
	_, linkedContent := servedSkill(t, ctx, ti, f, "linked-skill")
	otherToolset := createPublicMCPToolset(t, ctx, ti, f.authCtx, "other-"+f.mcpSlug)
	servedSkillOn(t, ctx, ti, f, "elsewhere-skill", otherToolset.ID)

	w, err := servePublicHTTP(t, ctx, ti, f.mcpSlug, makeMetaRPCBody(t, mcpversions.MethodSkillsList, map[string]any{}), "", nil)
	require.NoError(t, err)
	result := requireRPCResult(t, w)
	require.JSONEq(t, `"complete"`, string(result["resultType"]))
	requireCacheHints(t, decodeRPCResponse(t, w)["result"], "private")

	var skills []wireSkill
	require.NoError(t, json.Unmarshal(result["skills"], &skills))
	require.Len(t, skills, 1, "only the skill linked to the endpoint's server is served")
	requireWireSkill(t, f, skills[0], "linked-skill", linkedContent)
	require.NotContains(t, result, "nextCursor")
}

func TestServePublic_Skills_OtherServerServesNothing(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestMCPService(t)
	f := newSkillsFixture(t, ctx, ti)
	servedSkill(t, ctx, ti, f, "unreachable-skill")
	bare := createPublicMCPToolset(t, ctx, ti, f.authCtx, "bare-"+f.mcpSlug)

	w, err := servePublicHTTP(t, ctx, ti, bare.McpSlug.String, makeMetaRPCBody(t, mcpversions.MethodSkillsList, map[string]any{}), "", nil)
	require.NoError(t, err)
	require.JSONEq(t, `[]`, string(requireRPCResult(t, w)["skills"]), "skills are linked to servers, so another server serves none of them")

	w, err = servePublicHTTP(t, ctx, ti, bare.McpSlug.String, makeMetaRPCBody(t, mcpversions.MethodSkillsGet, map[string]any{"uri": f.uri("unreachable-skill")}), "", nil)
	require.NoError(t, err)
	requireRPCErrorCode(t, w, oops.MCPCodeInvalidParams)
}

func TestServePublic_Skills_ListAcceptsEmptyCursorAndRejectsUnknownOne(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestMCPService(t)
	f := newSkillsFixture(t, ctx, ti)

	w, err := servePublicHTTP(t, ctx, ti, f.mcpSlug, makeMetaRPCBody(t, mcpversions.MethodSkillsList, map[string]any{"cursor": ""}), "", nil)
	require.NoError(t, err)
	result := requireRPCResult(t, w)
	require.JSONEq(t, `[]`, string(result["skills"]))

	w, err = servePublicHTTP(t, ctx, ti, f.mcpSlug, makeMetaRPCBody(t, mcpversions.MethodSkillsList, map[string]any{"cursor": "page-2"}), "", nil)
	require.NoError(t, err)
	requireRPCErrorCode(t, w, oops.MCPCodeInvalidParams)
}

func TestServePublic_Skills_GetByURI(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestMCPService(t)
	f := newSkillsFixture(t, ctx, ti)
	_, content := servedSkill(t, ctx, ti, f, "get-skill")

	w, err := servePublicHTTP(t, ctx, ti, f.mcpSlug, makeMetaRPCBody(t, mcpversions.MethodSkillsGet, map[string]any{"uri": f.uri("get-skill")}), "", nil)
	require.NoError(t, err)
	result := requireRPCResult(t, w)
	require.JSONEq(t, `"complete"`, string(result["resultType"]))
	requireCacheHints(t, decodeRPCResponse(t, w)["result"], "private")

	var skill wireSkill
	require.NoError(t, json.Unmarshal(result["skill"], &skill))
	requireWireSkill(t, f, skill, "get-skill", content)

	w, err = servePublicHTTP(t, ctx, ti, f.mcpSlug, makeMetaRPCBody(t, mcpversions.MethodSkillsGet, map[string]any{"uri": f.uri("missing-skill")}), "", nil)
	require.NoError(t, err)
	requireRPCErrorCode(t, w, oops.MCPCodeInvalidParams)
}

func TestServePublic_Skills_ReadServesMarkdownAndRecordsOneActivationPerSession(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestMCPService(t)
	f := newSkillsFixture(t, ctx, ti)
	skillID, content := servedSkill(t, ctx, ti, f, "read-skill")
	uri := f.uri("read-skill")
	body := makeMetaRPCBody(t, mcpversions.MethodResourcesRead, map[string]any{"uri": uri})
	sessionA := "skills-session-" + uuid.NewString()[:8]
	sessionB := "skills-session-" + uuid.NewString()[:8]

	for _, session := range []string{sessionA, sessionA, sessionB} {
		w, err := servePublicHTTP(t, ctx, ti, f.mcpSlug, body, "", map[string]string{"Mcp-Session-Id": session})
		require.NoError(t, err)
		result := requireRPCResult(t, w)
		requireCacheHints(t, decodeRPCResponse(t, w)["result"], "private")

		var contents []struct {
			URI      string `json:"uri"`
			MimeType string `json:"mimeType"`
			Text     string `json:"text"`
		}
		require.NoError(t, json.Unmarshal(result["contents"], &contents))
		require.Len(t, contents, 1)
		require.Equal(t, uri, contents[0].URI)
		require.Equal(t, "text/markdown", contents[0].MimeType)
		require.Equal(t, content, contents[0].Text)
		require.Equal(t, rawSHA256(content), rawSHA256(contents[0].Text), "the served bytes are the ones the digest covers")
	}

	observations, err := testrepo.New(ti.conn).ListMCPSkillObservations(ctx, testrepo.ListMCPSkillObservationsParams{
		ProjectID: f.projectID, Provider: mcpskills.ObservationProvider,
	})
	require.NoError(t, err)
	require.Len(t, observations, 2, "a re-read in the same session is not a second activation")
	for _, observation := range observations {
		require.Equal(t, skillID, observation.SkillID.UUID)
		require.True(t, observation.SkillVersionID.Valid)
		require.True(t, observation.ReconciledAt.Valid)
		require.Equal(t, f.authCtx.UserID, observation.UserID.String)
		require.Equal(t, uri, observation.SourcePath.String)
	}
	require.Equal(t, sessionA, observations[0].SessionID.String)
	require.Equal(t, sessionB, observations[1].SessionID.String)
}

func TestServePublic_Skills_ListsAndReadsSupportingFilesWithoutActivation(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestMCPService(t)
	f := newSkillsFixture(t, ctx, ti)
	content := skillContent("pdf-tools", "Work with PDFs.")
	skillsQueries := skillsrepo.New(ti.conn)
	skill, err := skillsQueries.CreateSkill(ctx, skillsrepo.CreateSkillParams{
		ProjectID: f.projectID, Name: "pdf-tools", DisplayName: "pdf-tools", Summary: pgtype.Text{},
	})
	require.NoError(t, err)
	version, err := skillsQueries.CreateSkillVersion(ctx, skillsrepo.CreateSkillVersionParams{
		Content: content, CanonicalSha256: rawSHA256(content), RawSha256: rawSHA256(content), Description: pgtype.Text{},
		Metadata: []byte("{}"), SpecValid: true, ValidationErrors: []byte("[]"), CreatedByUserID: f.authCtx.UserID,
		ProjectID: f.projectID, SkillID: skill.ID,
	})
	require.NoError(t, err)
	script := "print('fill')\n"
	logo := []byte{0x89, 'P', 'N', 'G', 0x00, 0xff}
	for _, file := range []struct {
		path, contentType string
		content           []byte
	}{
		{path: "scripts/fill.py", contentType: "text/x-python; charset=utf-8", content: []byte(script)},
		{path: "assets/logo.png", contentType: "image/png", content: logo},
	} {
		require.NoError(t, skillsQueries.CreateSkillVersionFile(ctx, skillsrepo.CreateSkillVersionFileParams{
			Path: file.path, Content: file.content, Sha256: rawSHA256(string(file.content)), SizeBytes: int64(len(file.content)),
			ContentType: file.contentType, ProjectID: f.projectID, SkillID: skill.ID, SkillVersionID: version.ID,
		}))
	}
	_, err = mcpskills.CreateLink(ctx, ti.conn, mcpskills.NewLink{
		OrganizationID: f.organizationID, ProjectID: f.projectID, SkillID: skill.ID, PinnedVersionID: nil,
		Target: mcpskills.MCPServerTarget(f.serverID), CreatedByUserID: f.authCtx.UserID,
	})
	require.NoError(t, err)
	session := map[string]string{"Mcp-Session-Id": "skills-session-" + uuid.NewString()[:8]}

	w, err := servePublicHTTP(t, ctx, ti, f.mcpSlug, makeMetaRPCBody(t, mcpversions.MethodSkillsGet, map[string]any{"uri": f.uri("pdf-tools")}), "", session)
	require.NoError(t, err)
	var got wireSkill
	require.NoError(t, json.Unmarshal(requireRPCResult(t, w)["skill"], &got))
	scriptURI := mcpskills.SkillFileURI(f.projectSlug, "pdf-tools", "scripts/fill.py")
	logoURI := mcpskills.SkillFileURI(f.projectSlug, "pdf-tools", "assets/logo.png")
	require.Len(t, got.Resources, 3)
	require.Equal(t, f.uri("pdf-tools"), got.Resources[0].URI)
	require.Equal(t, "sha256:"+rawSHA256(content), got.Resources[0].Digest, "the SKILL.md digest is unchanged by supporting files")
	require.Equal(t, logoURI, got.Resources[1].URI)
	require.Equal(t, scriptURI, got.Resources[2].URI)
	require.Equal(t, "sha256:"+rawSHA256(script), got.Resources[2].Digest)
	require.Equal(t, len(script), got.Resources[2].Size)

	type readContent struct {
		URI      string `json:"uri"`
		MimeType string `json:"mimeType"`
		Text     string `json:"text"`
		Blob     string `json:"blob"`
	}
	read := func(uri string) readContent {
		t.Helper()
		w, err := servePublicHTTP(t, ctx, ti, f.mcpSlug, makeMetaRPCBody(t, mcpversions.MethodResourcesRead, map[string]any{"uri": uri}), "", session)
		require.NoError(t, err)
		var contents []readContent
		require.NoError(t, json.Unmarshal(requireRPCResult(t, w)["contents"], &contents))
		require.Len(t, contents, 1)
		return contents[0]
	}

	text := read(scriptURI)
	require.Equal(t, scriptURI, text.URI)
	require.Equal(t, "text/x-python; charset=utf-8", text.MimeType)
	require.Equal(t, script, text.Text)
	require.Empty(t, text.Blob)

	binary := read(logoURI)
	require.Equal(t, "image/png", binary.MimeType)
	require.Empty(t, binary.Text)
	require.Equal(t, base64.StdEncoding.EncodeToString(logo), binary.Blob)

	// An empty file still carries exactly one of text and blob, which MCP
	// requires of every resource content.
	for _, file := range []struct{ path, contentType, field, absent string }{
		{path: "scripts/__init__.py", contentType: "text/x-python", field: "text", absent: "blob"},
		{path: "assets/empty.bin", contentType: "application/octet-stream", field: "blob", absent: "text"},
	} {
		require.NoError(t, skillsQueries.CreateSkillVersionFile(ctx, skillsrepo.CreateSkillVersionFileParams{
			Path: file.path, Content: []byte{}, Sha256: rawSHA256(""), SizeBytes: 0,
			ContentType: file.contentType, ProjectID: f.projectID, SkillID: skill.ID, SkillVersionID: version.ID,
		}))
		w, err := servePublicHTTP(t, ctx, ti, f.mcpSlug, makeMetaRPCBody(t, mcpversions.MethodResourcesRead, map[string]any{"uri": mcpskills.SkillFileURI(f.projectSlug, "pdf-tools", file.path)}), "", session)
		require.NoError(t, err)
		var contents []map[string]json.RawMessage
		require.NoError(t, json.Unmarshal(requireRPCResult(t, w)["contents"], &contents))
		require.Len(t, contents, 1)
		require.JSONEq(t, `""`, string(contents[0][file.field]), "path=%s", file.path)
		require.NotContains(t, contents[0], file.absent, "path=%s", file.path)
	}

	observations, err := testrepo.New(ti.conn).ListMCPSkillObservations(ctx, testrepo.ListMCPSkillObservationsParams{
		ProjectID: f.projectID, Provider: mcpskills.ObservationProvider,
	})
	require.NoError(t, err)
	require.Empty(t, observations, "reading a supporting file is not a skill activation")

	w, err = servePublicHTTP(t, ctx, ti, f.mcpSlug, makeMetaRPCBody(t, mcpversions.MethodResourcesRead, map[string]any{"uri": mcpskills.SkillFileURI(f.projectSlug, "pdf-tools", "scripts/missing.py")}), "", session)
	require.NoError(t, err)
	requireRPCErrorCode(t, w, oops.MCPCodeInvalidParams)
}

func TestServePublic_Skills_ReadWritesSkillLoadToToolUsageLogs(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestMCPService(t)
	f := newSkillsFixture(t, ctx, ti)
	skillID, _ := servedSkill(t, ctx, ti, f, "logged-skill")
	body := makeMetaRPCBody(t, mcpversions.MethodResourcesRead, map[string]any{"uri": f.uri("logged-skill")})
	session := "skills-session-" + uuid.NewString()[:8]

	for range 2 {
		w, err := servePublicHTTP(t, ctx, ti, f.mcpSlug, body, "", map[string]string{"Mcp-Session-Id": session})
		require.NoError(t, err)
		requireRPCResult(t, w)
	}

	// Every load is a row, even a re-read the activation record dedupes. The
	// skill name survives the tool IO scrub (tool IO logs are off here), which
	// is what classifies the row as a skill on the tool-usage pages.
	requireTelemetryRowCount(t, `gram_project_id = ? AND event_source = ? AND skill_name = ? AND gram_urn = ?
		AND toolset_slug != '' AND toString(attributes.gram.mcp.skill.id) = ?
		AND toString(attributes.gram.mcp.skill.version_id) != '' AND startsWith(toString(attributes.gram.mcp.skill.digest), 'sha256:')
		AND toString(attributes.http.response.status_code) = '200'`,
		2, f.projectID.String(), string(telemetry.EventSourceResourceRead), "logged-skill", urn.NewSkill(skillID).String(), skillID.String())
}

func TestServePublic_Skills_ReadUnknownURIIsInvalidParams(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestMCPService(t)
	f := newSkillsFixture(t, ctx, ti)
	servedSkill(t, ctx, ti, f, "other-skill")

	w, err := servePublicHTTP(t, ctx, ti, f.mcpSlug, makeMetaRPCBody(t, mcpversions.MethodResourcesRead, map[string]any{"uri": f.uri("missing-skill")}), "", nil)
	require.NoError(t, err)
	requireRPCErrorCode(t, w, oops.MCPCodeInvalidParams)

	observations, err := testrepo.New(ti.conn).ListMCPSkillObservations(ctx, testrepo.ListMCPSkillObservationsParams{
		ProjectID: f.projectID, Provider: mcpskills.ObservationProvider,
	})
	require.NoError(t, err)
	require.Empty(t, observations)
}

func TestServePublic_Skills_AnonymousCallerIsServedNothing(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestMCPService(t)
	f := newSkillsFixture(t, ctx, ti)
	servedSkill(t, ctx, ti, f, "members-only")
	uri := f.uri("members-only")

	// The public toolset answers without credentials; a request context
	// without the test session is an anonymous caller.
	anonymous := t.Context()

	w, err := servePublicHTTP(t, anonymous, ti, f.mcpSlug, makeInitializeBody(), "", nil)
	require.NoError(t, err)
	requireSkillsCapability(t, requireRPCResult(t, w)["capabilities"])

	w, err = servePublicHTTP(t, anonymous, ti, f.mcpSlug, makeMetaRPCBody(t, mcpversions.MethodSkillsList, map[string]any{}), "", nil)
	require.NoError(t, err)
	require.JSONEq(t, `[]`, string(requireRPCResult(t, w)["skills"]))

	w, err = servePublicHTTP(t, anonymous, ti, f.mcpSlug, makeMetaRPCBody(t, mcpversions.MethodSkillsGet, map[string]any{"uri": uri}), "", nil)
	require.NoError(t, err)
	requireRPCErrorCode(t, w, oops.MCPCodeInvalidParams)

	w, err = servePublicHTTP(t, anonymous, ti, f.mcpSlug, makeMetaRPCBody(t, mcpversions.MethodResourcesRead, map[string]any{"uri": uri}), "", nil)
	require.NoError(t, err)
	requireRPCErrorCode(t, w, oops.MCPCodeInvalidParams)
}

func TestServePublic_Skills_APIKeyCallerIsServedNothing(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestMCPService(t)
	f := newSkillsFixture(t, ctx, ti)
	// Linked to the endpoint: it reaches any live member of the
	// organization.
	servedSkill(t, ctx, ti, f, "keyed-out")
	uri := f.uri("keyed-out")

	// A project API key created by the test user. The key authenticates and
	// carries its creator's user id, but it is not that person.
	apiKey := ti.createTestAPIKey(ctx, t)
	keyed := t.Context()

	w, err := servePublicHTTP(t, keyed, ti, f.mcpSlug, makeInitializeBody(), apiKey, nil)
	require.NoError(t, err)
	requireSkillsCapability(t, requireRPCResult(t, w)["capabilities"])

	w, err = servePublicHTTP(t, keyed, ti, f.mcpSlug, makeMetaRPCBody(t, mcpversions.MethodSkillsList, map[string]any{}), apiKey, nil)
	require.NoError(t, err)
	require.JSONEq(t, `[]`, string(requireRPCResult(t, w)["skills"]), "an API key is not served its creator's skills")

	w, err = servePublicHTTP(t, keyed, ti, f.mcpSlug, makeMetaRPCBody(t, mcpversions.MethodSkillsGet, map[string]any{"uri": uri}), apiKey, nil)
	require.NoError(t, err)
	requireRPCErrorCode(t, w, oops.MCPCodeInvalidParams)

	w, err = servePublicHTTP(t, keyed, ti, f.mcpSlug, makeMetaRPCBody(t, mcpversions.MethodResourcesRead, map[string]any{"uri": uri}), apiKey, nil)
	require.NoError(t, err)
	requireRPCErrorCode(t, w, oops.MCPCodeInvalidParams)

	observations, err := testrepo.New(ti.conn).ListMCPSkillObservations(ctx, testrepo.ListMCPSkillObservationsParams{
		ProjectID: f.projectID, Provider: mcpskills.ObservationProvider,
	})
	require.NoError(t, err)
	require.Empty(t, observations, "nothing is recorded as the key creator's activation")

	// The same skill is served to the user whose session the key was made
	// from, so the exclusion is about the credential, not the fixture.
	w, err = servePublicHTTP(t, ctx, ti, f.mcpSlug, makeMetaRPCBody(t, mcpversions.MethodSkillsList, map[string]any{}), "", nil)
	require.NoError(t, err)
	var skills []wireSkill
	require.NoError(t, json.Unmarshal(requireRPCResult(t, w)["skills"], &skills))
	require.Len(t, skills, 1)
}

// An assistant token's user claim attributes the assistant's work; it is not
// that member signing in, so the assistant is not served the member's skills.
func TestServePublic_Skills_AssistantCallerIsServedNothing(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestMCPService(t)
	f := newSkillsFixture(t, ctx, ti)
	servedSkill(t, ctx, ti, f, "assistant-out")

	assistant := mcpidentity.NewValidatorBoundary().StampAssistant(ctx)
	w, err := servePublicHTTP(t, assistant, ti, f.mcpSlug, makeMetaRPCBody(t, mcpversions.MethodSkillsList, map[string]any{}), "", nil)
	require.NoError(t, err)
	require.JSONEq(t, `[]`, string(requireRPCResult(t, w)["skills"]), "an assistant is not served its user's skills")

	// The same session without the assistant credential is served.
	w, err = servePublicHTTP(t, ctx, ti, f.mcpSlug, makeMetaRPCBody(t, mcpversions.MethodSkillsList, map[string]any{}), "", nil)
	require.NoError(t, err)
	var skills []wireSkill
	require.NoError(t, json.Unmarshal(requireRPCResult(t, w)["skills"], &skills))
	require.Len(t, skills, 1)
}

// chatSessionToken mints a chat-session token for the fixture's project with
// the given caller claims, the way chatSessions.create does.
func chatSessionToken(t *testing.T, ti *testInstance, f *skillsFixture, userID, apiKeyID string, sessionID *string, externalUserID *string) string {
	t.Helper()

	token, _, err := ti.chatSessionsManager.GenerateToken(t.Context(), chatsessions.ChatSessionClaims{
		OrgID:            f.organizationID,
		ProjectID:        f.projectID.String(),
		OrganizationSlug: f.authCtx.OrganizationSlug,
		ProjectSlug:      f.projectSlug,
		ExternalUserID:   externalUserID,
		APIKeyID:         apiKeyID,
		UserID:           userID,
		SessionID:        sessionID,
		AccountType:      "",
		RegisteredClaims: jwt.RegisteredClaims{},
	}, "http://localhost", 3600)
	require.NoError(t, err)
	return token
}

// The playground authenticates with a chat-session token minted from the
// signed-in user's dashboard session. That token proves the user, so it is
// served the user's skills like the dashboard session itself.
func TestServePublic_Skills_DashboardChatSessionIsServed(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestMCPService(t)
	f := newSkillsFixture(t, ctx, ti)
	_, content := servedSkill(t, ctx, ti, f, "playground-skill")
	uri := f.uri("playground-skill")

	sessionID := "dashboard-session-" + uuid.NewString()[:8]
	token := chatSessionToken(t, ti, f, f.authCtx.UserID, "", &sessionID, nil)
	anonymous := t.Context()

	w, err := servePublicHTTP(t, anonymous, ti, f.mcpSlug, makeMetaRPCBody(t, mcpversions.MethodSkillsList, map[string]any{}), token, nil)
	require.NoError(t, err)
	var skills []wireSkill
	require.NoError(t, json.Unmarshal(requireRPCResult(t, w)["skills"], &skills))
	require.Len(t, skills, 1)
	requireWireSkill(t, f, skills[0], "playground-skill", content)

	w, err = servePublicHTTP(t, anonymous, ti, f.mcpSlug, makeMetaRPCBody(t, mcpversions.MethodResourcesRead, map[string]any{"uri": uri}), token, nil)
	require.NoError(t, err)
	requireRPCResult(t, w)
}

// A chat-session token minted from an API key carries the key creator's user
// id as attribution, and an embedder's token names its user only by an
// external id the embedder chose. Neither proves the caller.
func TestServePublic_Skills_NonDashboardChatSessionIsServedNothing(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestMCPService(t)
	f := newSkillsFixture(t, ctx, ti)
	servedSkill(t, ctx, ti, f, "embed-out")

	key, err := keysrepo.New(ti.conn).CreateAPIKey(ctx, keysrepo.CreateAPIKeyParams{OrganizationID: f.organizationID, ProjectID: uuid.NullUUID{UUID: f.projectID, Valid: true}, CreatedByUserID: f.authCtx.UserID, Name: "embedded-chat", KeyPrefix: "test", KeyHash: uuid.NewString(), Scopes: []string{"chat"}})
	require.NoError(t, err)
	externalUserID := "embedded-user"
	cases := map[string]string{
		"key minted":          chatSessionToken(t, ti, f, f.authCtx.UserID, key.ID.String(), nil, nil),
		"key minted with sid": chatSessionToken(t, ti, f, f.authCtx.UserID, key.ID.String(), conv.PtrEmpty("sid"), nil),
		"external user only":  chatSessionToken(t, ti, f, "", "", nil, &externalUserID),
		"user without sid":    chatSessionToken(t, ti, f, f.authCtx.UserID, "", nil, nil),
	}
	for name, token := range cases {
		w, err := servePublicHTTP(t, t.Context(), ti, f.mcpSlug, makeMetaRPCBody(t, mcpversions.MethodSkillsList, map[string]any{}), token, nil)
		require.NoError(t, err, name)
		require.JSONEq(t, `[]`, string(requireRPCResult(t, w)["skills"]), name)
	}
}

func TestServePublic_Skills_FlagOffAnswersMethodNotFound(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestMCPService(t)
	f := newSkillsFixture(t, ctx, ti)
	servedSkill(t, ctx, ti, f, "gated-skill")
	ti.features.SetFlag(feature.FlagSkillsOverMCP, f.organizationID, false)
	uri := f.uri("gated-skill")

	for _, method := range []string{mcpversions.MethodSkillsList, mcpversions.MethodSkillsGet} {
		w, err := servePublicHTTP(t, ctx, ti, f.mcpSlug, makeMetaRPCBody(t, method, map[string]any{"uri": uri}), "", nil)
		require.NoError(t, err)
		requireRPCErrorCode(t, w, oops.MCPCodeMethodNotFound)
	}

	// With the extension off a skill:// URI is an ordinary resource URI, and
	// the toolset has no resource at it.
	w, err := servePublicHTTP(t, ctx, ti, f.mcpSlug, makeMetaRPCBody(t, mcpversions.MethodResourcesRead, map[string]any{"uri": uri}), "", nil)
	require.NoError(t, err)
	requireRPCErrorCode(t, w, oops.MCPCodeResourceNotFound)

	observations, err := testrepo.New(ti.conn).ListMCPSkillObservations(ctx, testrepo.ListMCPSkillObservationsParams{
		ProjectID: f.projectID, Provider: mcpskills.ObservationProvider,
	})
	require.NoError(t, err)
	require.Empty(t, observations)
}

func TestServePublic_Skills_ResourcesListExcludesSkills(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestMCPService(t)
	f := newSkillsFixture(t, ctx, ti)
	servedSkill(t, ctx, ti, f, "listed-skill")

	w, err := servePublicHTTP(t, ctx, ti, f.mcpSlug, makeMetaRPCBody(t, mcpversions.MethodResourcesList, map[string]any{}), "", nil)
	require.NoError(t, err)
	result := requireRPCResult(t, w)
	require.JSONEq(t, `[]`, string(result["resources"]))
}

// setSkillsAudience stores the fixture server's skills audience.
func setSkillsAudience(t *testing.T, ctx context.Context, ti *testInstance, f *skillsFixture, audience mcpskills.Audience) {
	t.Helper()

	_, err := mcpserversrepo.New(ti.conn).SetMCPServerSkillsAudience(ctx, mcpserversrepo.SetMCPServerSkillsAudienceParams{
		SkillsAudience: conv.ToPGTextEmpty(string(audience)),
		ID:             f.serverID,
		ProjectID:      f.projectID,
	})
	require.NoError(t, err)
}

// A public server whose owner chose to serve all users hands its linked
// skills to callers who are not members, such as end users who signed in
// through the organization's own OAuth provider and so reach the server as
// anonymous Speakeasy sessions.
func TestServePublic_Skills_AllUsersAudienceServesAnonymousCaller(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestMCPService(t)
	f := newSkillsFixture(t, ctx, ti)
	skillID, content := servedSkill(t, ctx, ti, f, "for-everyone")
	uri := f.uri("for-everyone")
	setSkillsAudience(t, ctx, ti, f, mcpskills.AudienceAllUsers)

	anonymous := t.Context()
	session := "skills-session-" + uuid.NewString()[:8]
	headers := map[string]string{"Mcp-Session-Id": session}

	w, err := servePublicHTTP(t, anonymous, ti, f.mcpSlug, makeMetaRPCBody(t, mcpversions.MethodSkillsList, map[string]any{}), "", headers)
	require.NoError(t, err)
	var skills []wireSkill
	require.NoError(t, json.Unmarshal(requireRPCResult(t, w)["skills"], &skills))
	require.Len(t, skills, 1)
	requireWireSkill(t, f, skills[0], "for-everyone", content)

	w, err = servePublicHTTP(t, anonymous, ti, f.mcpSlug, makeMetaRPCBody(t, mcpversions.MethodSkillsGet, map[string]any{"uri": uri}), "", headers)
	require.NoError(t, err)
	requireRPCResult(t, w)

	w, err = servePublicHTTP(t, anonymous, ti, f.mcpSlug, makeMetaRPCBody(t, mcpversions.MethodResourcesRead, map[string]any{"uri": uri}), "", headers)
	require.NoError(t, err)
	var contents []struct {
		Text string `json:"text"`
	}
	require.NoError(t, json.Unmarshal(requireRPCResult(t, w)["contents"], &contents))
	require.Len(t, contents, 1)
	require.Equal(t, content, contents[0].Text)

	observations, err := testrepo.New(ti.conn).ListMCPSkillObservations(ctx, testrepo.ListMCPSkillObservationsParams{
		ProjectID: f.projectID, Provider: mcpskills.ObservationProvider,
	})
	require.NoError(t, err)
	require.Len(t, observations, 1, "the load is recorded by session")
	require.Equal(t, skillID, observations[0].SkillID.UUID)
	require.False(t, observations[0].UserID.Valid, "an anonymous load names no user")
	require.Equal(t, session, observations[0].SessionID.String)
}

// Switching back to members only stops serving non-members at once.
func TestServePublic_Skills_MembersAudienceAgainServesAnonymousNothing(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestMCPService(t)
	f := newSkillsFixture(t, ctx, ti)
	servedSkill(t, ctx, ti, f, "taken-back")
	setSkillsAudience(t, ctx, ti, f, mcpskills.AudienceAllUsers)
	setSkillsAudience(t, ctx, ti, f, mcpskills.AudienceMembers)

	w, err := servePublicHTTP(t, t.Context(), ti, f.mcpSlug, makeMetaRPCBody(t, mcpversions.MethodSkillsList, map[string]any{}), "", nil)
	require.NoError(t, err)
	require.JSONEq(t, `[]`, string(requireRPCResult(t, w)["skills"]))
}

// The wider audience covers the server's own links only: another server's
// skills stay with that server.
func TestServePublic_Skills_AllUsersAudienceServesOnlyOwnLinks(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestMCPService(t)
	f := newSkillsFixture(t, ctx, ti)
	other := newSkillsFixture(t, ctx, ti)
	servedSkillOn(t, ctx, ti, f, "elsewhere", other.serverID)
	setSkillsAudience(t, ctx, ti, f, mcpskills.AudienceAllUsers)

	w, err := servePublicHTTP(t, t.Context(), ti, f.mcpSlug, makeMetaRPCBody(t, mcpversions.MethodSkillsList, map[string]any{}), "", nil)
	require.NoError(t, err)
	require.JSONEq(t, `[]`, string(requireRPCResult(t, w)["skills"]))
}

// A server that admits callers on a pass-through OAuth token never validates
// that token itself, so its wider audience reaches only callers who also
// hold a credential Speakeasy validated: any bearer string must not unlock
// its skills.
func TestServePublic_Skills_AllUsersAudienceRefusesUnverifiedPassThroughToken(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestMCPService(t)
	f := newSkillsFixture(t, ctx, ti)
	servedSkill(t, ctx, ti, f, "behind-upstream-oauth")
	setSkillsAudience(t, ctx, ti, f, mcpskills.AudienceAllUsers)

	metadata, err := oauthrepo.New(ti.conn).CreateExternalOAuthServerMetadata(ctx, oauthrepo.CreateExternalOAuthServerMetadataParams{
		ProjectID: f.projectID,
		Slug:      "external-oauth-" + uuid.NewString()[:8],
		Metadata: []byte(`{"issuer":"https://test-oauth-server.example.com",` +
			`"authorization_endpoint":"https://test-oauth-server.example.com/authorize",` +
			`"token_endpoint":"https://test-oauth-server.example.com/token",` +
			`"response_types_supported":["code"],"grant_types_supported":["authorization_code"]}`),
		AuthorizationServerIssuer: pgtype.Text{String: "", Valid: false},
	})
	require.NoError(t, err)
	toolsets := toolsetsrepo.New(ti.conn)
	toolset, err := toolsets.GetToolsetByIDAndProject(ctx, toolsetsrepo.GetToolsetByIDAndProjectParams{ID: f.toolsetID, ProjectID: f.projectID})
	require.NoError(t, err)
	_, err = toolsets.UpdateToolsetExternalOAuthServer(ctx, toolsetsrepo.UpdateToolsetExternalOAuthServerParams{
		ExternalOauthServerID: uuid.NullUUID{UUID: metadata.ID, Valid: true},
		Slug:                  toolset.Slug,
		ProjectID:             f.projectID,
	})
	require.NoError(t, err)

	w, err := servePublicHTTP(t, t.Context(), ti, f.mcpSlug, makeMetaRPCBody(t, mcpversions.MethodSkillsList, map[string]any{}), "not-a-validated-token", nil)
	require.NoError(t, err)
	require.JSONEq(t, `[]`, string(requireRPCResult(t, w)["skills"]))
}
