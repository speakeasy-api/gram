package email

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestLeakedAPIKeyRevoked_Contract(t *testing.T) {
	t.Parallel()

	tmpl := LeakedAPIKeyRevoked{
		OrganizationName: "Example Organization",
		KeyName:          "CI deploy key",
		KeyPrefix:        "gram_live_abcde",
		FoundURL:         "https://github.com/example/repo/blob/0000000/config.env",
		APIKeysURL:       "https://app.example.com/example/api-keys",
	}

	require.Equal(t, TemplateKeyLeakedAPIKeyRevoked, tmpl.Key())
	require.Equal(t, map[string]string{
		"organization_name": "Example Organization",
		"key_name":          "CI deploy key",
		"key_prefix":        "gram_live_abcde",
		"found_url":         "https://github.com/example/repo/blob/0000000/config.env",
		"api_keys_url":      "https://app.example.com/example/api-keys",
	}, tmpl.Variables())
	require.False(t, tmpl.AddToAudience())
}
