package demoprivacy_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/demoprivacy"
)

func TestVisibility_NilHidesNothing(t *testing.T) {
	t.Parallel()

	var v *demoprivacy.Visibility
	require.False(t, v.Active())
	require.False(t, v.Hides("user-b"))
	require.False(t, v.HidesPrincipal("user:user-b"))
}

func TestVisibility_HidesOnlyIdentitiesOutsideCallerAndMembers(t *testing.T) {
	t.Parallel()

	v := demoprivacy.NewForTest("caller-id", "Caller@Example.com", "member-id", "member@demo.example")

	tests := []struct {
		name       string
		identifier string
		hidden     bool
	}{
		{name: "empty identifier", identifier: "", hidden: false},
		{name: "caller user id", identifier: "caller-id", hidden: false},
		{name: "caller email in another case", identifier: " caller@EXAMPLE.com", hidden: false},
		{name: "member user id", identifier: "member-id", hidden: false},
		{name: "member email", identifier: "MEMBER@demo.example", hidden: false},
		{name: "other user id", identifier: "visitor-b", hidden: true},
		{name: "other email", identifier: "visitor-b@example.com", hidden: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, tt.hidden, v.Hides(tt.identifier))
		})
	}

	require.True(t, v.HidesPrincipal("user:visitor-b"))
	require.False(t, v.HidesPrincipal("user:member-id"))
	require.False(t, v.HidesPrincipal("role:admin"))
	require.True(t, v.HidesAny("member-id", "visitor-b"))
	require.False(t, v.HidesPtr(nil))
}
