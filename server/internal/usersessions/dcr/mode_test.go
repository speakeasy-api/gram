package dcr_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/usersessions/dcr"
)

func TestResolveMode(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name           string
		stored         string
		valid          bool
		wantMode       dcr.Mode
		wantRecognized bool
	}{
		{name: "null resolves to enabled", stored: "", valid: false, wantMode: dcr.ModeEnabled, wantRecognized: true},
		{name: "enabled", stored: "enabled", valid: true, wantMode: dcr.ModeEnabled, wantRecognized: true},
		{name: "disabled", stored: "disabled", valid: true, wantMode: dcr.ModeDisabled, wantRecognized: true},
		{name: "unrecognized value fails open", stored: "closed", valid: true, wantMode: dcr.ModeEnabled, wantRecognized: false},
		{name: "empty string fails open", stored: "", valid: true, wantMode: dcr.ModeEnabled, wantRecognized: false},
		{name: "case differs fails open", stored: "DISABLED", valid: true, wantMode: dcr.ModeEnabled, wantRecognized: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			mode, recognized := dcr.ResolveMode(tc.stored, tc.valid)
			require.Equal(t, tc.wantMode, mode)
			require.Equal(t, tc.wantRecognized, recognized)
		})
	}
}

func TestIsValidMode(t *testing.T) {
	t.Parallel()

	for _, mode := range dcr.Modes() {
		require.True(t, dcr.IsValidMode(string(mode)), mode)
	}
	require.False(t, dcr.IsValidMode(""))
	require.False(t, dcr.IsValidMode("open"))
	require.Equal(t, []dcr.Mode{dcr.ModeEnabled, dcr.ModeDisabled}, dcr.Modes())
}
