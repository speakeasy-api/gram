package toolconfig_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/toolconfig"
)

func TestToolCallEnv_LayerPrecedence(t *testing.T) {
	t.Parallel()

	env := toolconfig.ToolCallEnv{
		SystemEnv:   toolconfig.CIEnvFrom(map[string]string{"A": "sys-a", "B": "sys-b", "C": "sys-c"}),
		SavedConfig: toolconfig.CIEnvFrom(map[string]string{"B": "saved-b", "C": "saved-c", "D": "saved-d"}),
		UserConfig:  toolconfig.CIEnvFrom(map[string]string{"C": "user-c", "E": "user-e"}),
	}

	merged := env.Merged()
	require.Equal(t, "sys-a", merged.Get("a"))
	require.Equal(t, "saved-b", merged.Get("b"))
	require.Equal(t, "user-c", merged.Get("c"))
	require.Equal(t, "saved-d", merged.Get("d"))
	require.Equal(t, "user-e", merged.Get("e"))

	require.False(t, env.HasUserValue("A"))
	require.False(t, env.HasUserValue("B"))
	require.True(t, env.HasUserValue("C"))
	require.True(t, env.HasUserValue("E"))
	require.False(t, env.HasUserValue(""))

	require.Equal(t, "sys-a", env.ConfiguredGet("A"))
	require.Equal(t, "saved-b", env.ConfiguredGet("B"))
	require.Equal(t, "saved-c", env.ConfiguredGet("C"))
	require.Empty(t, env.ConfiguredGet("E"))

	require.Equal(t, "saved-b", env.UserOrSavedGet("B"))
	require.Equal(t, "user-c", env.UserOrSavedGet("C"))
	require.Equal(t, "user-e", env.UserOrSavedGet("E"))
	require.Empty(t, env.UserOrSavedGet("A"))
}

func TestToolCallEnv_NilSafety(t *testing.T) {
	t.Parallel()

	var empty toolconfig.ToolCallEnv
	require.False(t, empty.HasUserValue("KEY"))
	require.Empty(t, empty.ConfiguredGet("KEY"))
	require.Empty(t, empty.UserOrSavedGet("KEY"))
	require.Empty(t, empty.Merged().All())

	savedOnly := toolconfig.ToolCallEnv{
		SavedConfig: toolconfig.CIEnvFrom(map[string]string{"KEY": "saved"}),
	}
	require.False(t, savedOnly.HasUserValue("KEY"))
	require.Equal(t, "saved", savedOnly.ConfiguredGet("KEY"))
}

// An empty value is not a value to the layer getters, but Merged keeps it: an
// empty entry in a higher layer still replaces a lower layer's value there.
func TestToolCallEnv_EmptyValues(t *testing.T) {
	t.Parallel()

	env := toolconfig.ToolCallEnv{
		SystemEnv:   toolconfig.CIEnvFrom(map[string]string{"A": "sys-a", "B": "sys-b"}),
		SavedConfig: toolconfig.CIEnvFrom(map[string]string{"A": "", "C": "saved-c"}),
		UserConfig:  toolconfig.CIEnvFrom(map[string]string{"B": "", "C": ""}),
	}

	require.False(t, env.HasUserValue("B"))
	require.False(t, env.HasUserValue("C"))
	require.Equal(t, "sys-a", env.ConfiguredGet("A"))
	require.Equal(t, "saved-c", env.ConfiguredGet("C"))
	require.Equal(t, "saved-c", env.UserOrSavedGet("C"))
	require.Empty(t, env.UserOrSavedGet("A"))

	merged := env.Merged()
	require.Empty(t, merged.Get("A"))
	require.Empty(t, merged.Get("B"))
	require.Empty(t, merged.Get("C"))
}

func TestCaseInsensitiveEnv_StoredSecretNames(t *testing.T) {
	t.Parallel()

	env := toolconfig.NewCaseInsensitiveEnv()
	require.Empty(t, env.StoredSecretNames())

	env.Set("REGION", "eu")
	env.SetStoredSecret("API_KEY", "sealed")
	env.SetStoredSecret("EMPTY_SECRET", "")
	require.Equal(t, []string{"API_KEY"}, env.StoredSecretNames())
	require.True(t, env.Has("empty_secret"), "an empty secret is still declared")

	// A later plain value under the same name, in any case, replaces the
	// secret, so the secret is no longer in use.
	env.Set("api_key", "plain")
	require.Equal(t, "plain", env.Get("API_KEY"))
	require.Empty(t, env.StoredSecretNames())

	// A later secret replaces a plain value and is reported under the name it
	// is stored as.
	env.SetStoredSecret("region", "sealed")
	require.Equal(t, []string{"region"}, env.StoredSecretNames())

	env.Delete("REGION")
	require.Empty(t, env.StoredSecretNames())

	var missing *toolconfig.CaseInsensitiveEnv
	require.Empty(t, missing.StoredSecretNames())
}
