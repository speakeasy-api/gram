package platformmcp

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestGatewayAddressSlugs(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		in     string
		prefix int
		want   []string
	}{
		{name: "fits whole", in: "Support Gateway", prefix: len("acme-"), want: []string{"support-gateway"}},
		{name: "cut at a word", in: "Engineering Platform Tools Gateway", prefix: len("example-team-"), want: []string{"engineering-platform-tools"}},
		{name: "cut at an underscore", in: "engineering_platform_tools_gateway", prefix: 11, want: []string{"engineering_platform_tools", "engineering_platform_tools_ga"}},
		{name: "word ends at the limit", in: "abc def", prefix: 37, want: []string{"abc"}},
		{name: "word cut keeps too little", in: "a " + strings.Repeat("b", 40), prefix: 20, want: []string{"a-" + strings.Repeat("b", 18)}},
		{name: "repeated hyphens count after trimming", in: "abc---defghijk", prefix: 30, want: []string{"abc---defg"}},
		{name: "one long word", in: strings.Repeat("a", 50), prefix: 10, want: []string{strings.Repeat("a", 30)}},
		{name: "whole word before the full width", in: "Data Engineering Gateway", prefix: 34, want: []string{"data", "data-e"}},
		{name: "no room", in: "Support", prefix: 45, want: nil},
		{name: "empty", in: "!!", prefix: 5, want: nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, tc.want, gatewayAddressSlugs(tc.in, tc.prefix))
		})
	}
}
