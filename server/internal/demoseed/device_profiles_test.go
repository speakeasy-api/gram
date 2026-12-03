package demoseed

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/deviceprofiles"
)

// The seed writes configurations straight to the database, so it must only
// write ones the management API would accept.
func TestDemoDeviceProfilesAreValid(t *testing.T) {
	t.Parallel()

	names := make(map[string]bool, len(demoDeviceProfiles))
	require.Equal(t, "Default", demoDeviceProfiles[0].name, "Default is listed first")
	for _, profile := range demoDeviceProfiles {
		require.False(t, names[profile.name], "profile names are unique: %s", profile.name)
		names[profile.name] = true

		layer, err := deviceprofiles.ParseLayer(profile.layer)
		require.NoError(t, err, profile.key)
		for _, config := range profile.configurations {
			body, err := json.Marshal(config.body)
			require.NoError(t, err)
			parsed, err := deviceprofiles.ParseConfiguration(deviceprofiles.ConfigurationType(config.typ), layer, body)
			require.NoError(t, err, "%s %s", profile.key, config.typ)
			_, err = parsed.Render(deviceprofiles.HarnessClaudeCode)
			require.NoError(t, err, "%s %s", profile.key, config.typ)
		}
	}
}
