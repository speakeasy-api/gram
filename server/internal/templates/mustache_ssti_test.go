package templates_test

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/templates"
)

// TestTemplatesService_RenderTemplate_MustachePartialBlocked is the regression
// guard for the prompt-template server-side file read. It exercises the
// templates.renderDirect endpoint (the RenderTemplate service method, through
// its ScopeProjectRead authorization and the real renderer), which is the path
// a read-only consumer key reaches with a caller-supplied template body.
//
// Before the fix, prompt "{{> /etc/hosts}}" returned the file contents in
// result.Prompt, and "{{> /proc/self/environ}}" returned the whole server
// process environment (database credentials, AI-provider keys). After the fix,
// partial tags resolve against an empty provider and render to empty.
func TestTemplatesService_RenderTemplate_MustachePartialBlocked(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestTemplateService(t)

	for _, tc := range []struct {
		name   string
		prompt string
	}{
		{"system file", "{{> /etc/hosts}}"},
		{"process environment", "{{> /proc/self/environ}}"},
		{"path traversal", "{{> ../../../../../../../../etc/hosts}}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			result, err := ti.service.RenderTemplate(ctx, &gen.RenderTemplatePayload{
				Prompt:           tc.prompt,
				Engine:           "mustache",
				Kind:             "prompt",
				Arguments:        map[string]any{},
				ApikeyToken:      nil,
				SessionToken:     nil,
				ProjectSlugInput: nil,
			})
			require.NoError(t, err, "renderDirect should not error")
			require.NotNil(t, result, "result is nil")
			require.Empty(t, strings.TrimSpace(result.Prompt), "partial tag must not read server-side data")
		})
	}

	// Ordinary placeholders must still render through the endpoint, so the fix
	// is not a blanket break.
	result, err := ti.service.RenderTemplate(ctx, &gen.RenderTemplatePayload{
		Prompt:           "Hello {{name}}",
		Engine:           "mustache",
		Kind:             "prompt",
		Arguments:        map[string]any{"name": "world"},
		ApikeyToken:      nil,
		SessionToken:     nil,
		ProjectSlugInput: nil,
	})
	require.NoError(t, err, "render normal placeholder")
	require.Equal(t, "Hello world", result.Prompt, "normal mustache rendering broke")
}
