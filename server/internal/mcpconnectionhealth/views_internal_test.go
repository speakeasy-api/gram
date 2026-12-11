package mcpconnectionhealth

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestSignInProviderName(t *testing.T) {
	t.Parallel()

	require.Equal(t, "Okta", signInProviderName(" Okta ", "https://login.example.com"))
	require.Equal(t, "login.example.com/realms/staff", signInProviderName("", "https://login.example.com/realms/staff"))
	require.Equal(t, "login.example.com/realms/partners", signInProviderName("", "https://login.example.com/realms/partners/"))
	require.Equal(t, "login.example.com:8443", signInProviderName("", "http://login.example.com:8443"))
}
