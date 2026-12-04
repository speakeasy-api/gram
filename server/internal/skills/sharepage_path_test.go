package skills_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/skills"
	"github.com/speakeasy-api/gram/server/internal/oops"
)

func TestServeSharedSkillRedirectsOnlyValidTokenFormat(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	created := createSkill(t, ctx, ti, "generated-token-redirect", "Redirects for generated tokens.")
	link, err := ti.service.Share(ctx, &gen.SharePayload{SkillID: created.Skill.ID, SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil})
	require.NoError(t, err)

	invalidTokens := []struct {
		name  string
		token string
	}{
		{name: "parent dot segment", token: ".."},
		{name: "current dot segment", token: "."},
		{name: "parent traversal", token: "../admin"},
		{name: "slash inside long token", token: strings.Repeat("a", 20) + "/../" + strings.Repeat("b", 20)},
		{name: "query delimiter inside long token", token: strings.Repeat("a", 32) + "?next=evil"},
		{name: "fragment delimiter inside long token", token: strings.Repeat("a", 32) + "#frag"},
		{name: "percent encoded dot segment", token: "%2e%2e"},
		{name: "percent encoded dot segment padded", token: strings.Repeat("a", 32) + "%2e%2e"},
		{name: "too short", token: "shorttoken"},
		{name: "too long", token: strings.Repeat("a", 129)},
	}

	for _, tc := range invalidTokens {
		t.Run("page/"+tc.name, func(t *testing.T) {
			t.Parallel()
			rr, err := serveSharedSkillRequest(t, ctx, ti.service.ServeSharedSkillPage, tc.token, nil)
			require.NoError(t, err)
			require.Equal(t, http.StatusNotFound, rr.Code)
			require.Empty(t, rr.Header().Get("Location"))
		})

		t.Run("markdown/"+tc.name, func(t *testing.T) {
			t.Parallel()
			rr, err := serveSharedSkillRequest(t, ctx, ti.service.ServeSharedSkillMarkdown, tc.token, nil)
			requireOopsCode(t, err, oops.CodeNotFound)
			require.Empty(t, rr.Header().Get("Location"))
		})
	}

	t.Run("generated token redirects under shared skills prefix", func(t *testing.T) {
		t.Parallel()
		rr, err := serveSharedSkillRequest(t, ctx, ti.service.ServeSharedSkillPage, link.Token, nil)
		require.NoError(t, err)
		require.Equal(t, http.StatusFound, rr.Code)
		require.Equal(t, "https://app.getgram.test/shared/skills/"+link.Token, rr.Header().Get("Location"))

		rrMD, err := serveSharedSkillRequest(t, ctx, ti.service.ServeSharedSkillMarkdown, link.Token, nil)
		require.NoError(t, err)
		require.Equal(t, http.StatusFound, rrMD.Code)
		require.Equal(t, "https://app.getgram.test/shared/skills/"+link.Token, rrMD.Header().Get("Location"))
	})

	t.Run("token with url-safe base64 symbols redirects under shared skills prefix", func(t *testing.T) {
		t.Parallel()
		token := "-_" + strings.Repeat("a", 39) + "A0"
		for _, handler := range []func(http.ResponseWriter, *http.Request) error{
			ti.service.ServeSharedSkillPage,
			ti.service.ServeSharedSkillMarkdown,
		} {
			rr, err := serveSharedSkillRequest(t, ctx, handler, token, nil)
			require.NoError(t, err)
			require.Equal(t, http.StatusFound, rr.Code)
			require.Equal(t, "https://app.getgram.test/shared/skills/"+token, rr.Header().Get("Location"))
		}
	})
}
