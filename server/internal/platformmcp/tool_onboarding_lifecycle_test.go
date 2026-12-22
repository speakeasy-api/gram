package platformmcp

import (
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"
)

func TestIdentityProviderAttachmentOutputPresentsExactAuthorizationLink(t *testing.T) {
	t.Parallel()

	output := identityProviderAttachmentOutput(
		"project",
		"mcp",
		CatalogIdentityProviderAttachmentResult{Attached: true, ProviderURL: "https://provider.example"},
		"https://dashboard.example/organization/projects/project/mcp/server/inspect",
	)

	require.Equal(t, "open_authorization_url", output.NextAction)
	require.Equal(t, "https://dashboard.example/organization/projects/project/mcp/server/inspect", output.AuthorizationURL)
	require.Contains(t, output.Message, "Open this link to authorize it: "+output.AuthorizationURL)
	require.Contains(t, output.Message, "Connect or Authorize")
	require.NotContains(t, output.Message, "above")
}

func TestIdentityProviderAttachmentReturnsOnlyBoundedResults(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		err     error
		code    string
		message string
	}{
		{
			name:    "unsupported provider contract",
			err:     ErrIdentityProviderAttachmentUnsupported,
			code:    "automatic_identity_provider_attachment_unsupported",
			message: "This MCP server's Authorization Server could not be set up automatically, so nothing was changed: either the server does not advertise exactly one Authorization Server with the OAuth metadata and automatic client registration (dynamic client registration or a client ID metadata document) this needs, or that Authorization Server refused the registration. Explain that to the user and ask how they want to proceed.",
		},
		{
			name:    "existing attachment conflict",
			err:     ErrIdentityProviderAttachmentConflict,
			code:    "identity_provider_attachment_conflict",
			message: "The server or its Authorization Server configuration changed, or the existing OAuth client is not offered on this server. No attachment was made. Check this exact server and configure its User Identity offer before retrying.",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			result, ok := identityProviderAttachmentError(test.err)

			require.True(t, ok)
			require.True(t, result.IsError)
			require.Len(t, result.Content, 1)
			text, ok := result.Content[0].(*mcp.TextContent)
			require.True(t, ok)
			require.JSONEq(t, `{"code":"`+test.code+`","message":"`+test.message+`"}`, text.Text)
		})
	}

	result, ok := identityProviderAttachmentError(ErrIdentityProviderAttachmentUnavailable)
	require.False(t, ok)
	require.Nil(t, result)
}
