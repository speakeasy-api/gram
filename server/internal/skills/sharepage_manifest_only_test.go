package skills_test

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/skills"
	"github.com/speakeasy-api/gram/server/internal/customdomains"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/skills/repo"
)

// sharedSkillWithFiles creates and shares a skill whose version carries the
// given supporting files, returning its manifest and share token.
func sharedSkillWithFiles(t *testing.T, ctx context.Context, ti *testInstance, name string, files map[string][]byte) (manifest, token string) {
	t.Helper()

	manifest = skillManifest(name, "A skill directory.", "# Body")
	created, err := ti.service.Create(ctx, &gen.CreatePayload{Content: manifest, SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil})
	require.NoError(t, err)
	for filePath, content := range files {
		require.NoError(t, ti.repo.CreateSkillVersionFile(ctx, repo.CreateSkillVersionFileParams{
			Path: filePath, Content: content, Sha256: "unused", SizeBytes: int64(len(content)), ContentType: "application/octet-stream",
			ProjectID: ti.projectID, SkillID: uuid.MustParse(created.Skill.ID), SkillVersionID: uuid.MustParse(created.Version.ID),
		}))
	}
	link, err := ti.service.Share(ctx, &gen.SharePayload{SkillID: created.Skill.ID, SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil})
	require.NoError(t, err)
	return manifest, link.Token
}

// Public share links serve SKILL.md only, even when the shared version has
// supporting files: neither the page, the raw download nor getShared exposes
// them.
func TestSharedSkillWithSupportingFilesServesManifestOnly(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	manifest, token := sharedSkillWithFiles(t, ctx, ti, "shared-with-files", map[string][]byte{
		"scripts/secret-helper.py": []byte("print('do not share')\n"),
		"references/INTERNAL.md":   []byte("# Internal notes\n"),
		"assets/confidential-logo": {0x89, 'P', 'N', 'G'},
	})
	domain := &customdomains.Context{OrganizationID: ti.authContext.ActiveOrganizationID, Domain: "mcp.customer.example", DomainID: uuid.New()}

	rr, err := serveSharedSkillRequest(t, ctx, ti.service.ServeSharedSkillPage, token, domain)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, rr.Code)
	page := rr.Body.String()
	require.Contains(t, page, "/shared/skills/"+token+"/SKILL.md")
	for _, leaked := range []string{"secret-helper.py", "INTERNAL.md", "confidential-logo", ".zip"} {
		require.NotContains(t, page, leaked)
	}

	rr, err = serveSharedSkillRequest(t, ctx, ti.service.ServeSharedSkillMarkdown, token, domain)
	require.NoError(t, err)
	body, err := io.ReadAll(rr.Body)
	require.NoError(t, err)
	require.Equal(t, manifest, string(body))

	shared, err := ti.service.GetShared(ctx, &gen.GetSharedPayload{Token: token})
	require.NoError(t, err)
	require.Equal(t, manifest, shared.Content)
}

// TestSharedSkillRoutesRejectInvalidTokens checks that every route taking a
// share token refuses a malformed one as not found, and never redirects it.
func TestSharedSkillRoutesRejectInvalidTokens(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	domain := &customdomains.Context{OrganizationID: "org-" + uuid.NewString(), Domain: "mcp.example.test", DomainID: uuid.New()}
	tokens := map[string]string{
		"bad charset":    strings.Repeat("a", 40) + "!",
		"needs escaping": strings.Repeat("a", 40) + "/../" + strings.Repeat("b", 4),
		"encoded slash":  strings.Repeat("a", 40) + "%2F" + strings.Repeat("b", 4),
	}
	for tokenName, token := range tokens {
		for _, domainCtx := range []*customdomains.Context{nil, domain} {
			rr, err := serveSharedSkillRequest(t, ctx, ti.service.ServeSharedSkillMarkdown, token, domainCtx)
			requireOopsCode(t, err, oops.CodeNotFound)
			require.Empty(t, rr.Header().Get("Location"), "SKILL.md with a %s token must not redirect", tokenName)

			rr, err = serveSharedSkillRequest(t, ctx, ti.service.ServeSharedSkillPage, token, domainCtx)
			require.NoError(t, err)
			require.Equal(t, http.StatusNotFound, rr.Code, "page with a %s token", tokenName)
			require.Empty(t, rr.Header().Get("Location"), "page with a %s token must not redirect", tokenName)
		}
	}
}
