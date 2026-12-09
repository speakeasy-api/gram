package mcpregistry

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestOnlyCatalogIconsDiffer(t *testing.T) {
	t.Parallel()
	const base = `{"server":{"name":"a","description":"d"},"_meta":{"com.speakeasy.ai/catalog":{"authSetup":"automatic"}}}`
	tests := []struct {
		name    string
		old     string
		updated string
		want    bool
	}{
		{name: "unchanged", old: base, updated: base, want: true},
		{name: "icon added", old: base, updated: `{"server":{"name":"a","description":"d"},"_meta":{"com.speakeasy.ai/catalog":{"authSetup":"automatic"},"com.speakeasy.ai/icons":{"default":{"src":"x"}}}}`, want: true},
		{name: "first icon added", old: `{"server":{"name":"a"}}`, updated: `{"server":{"name":"a"},"_meta":{"com.speakeasy.ai/icons":{"default":{"src":"x"}}}}`, want: true},
		{name: "last icon removed", old: `{"server":{"name":"a"},"_meta":{"com.speakeasy.ai/icons":{"default":{"src":"x"}}}}`, updated: `{"server":{"name":"a"},"_meta":{}}`, want: true},
		{name: "empty metadata dropped without icons", old: `{"server":{"name":"a"},"_meta":{}}`, updated: `{"server":{"name":"a"}}`, want: false},
		{name: "description changed", old: base, updated: `{"server":{"name":"a","description":"e"},"_meta":{"com.speakeasy.ai/catalog":{"authSetup":"automatic"}}}`, want: false},
		{name: "server icons changed", old: base, updated: `{"server":{"name":"a","description":"d","icons":[{"src":"https://example.com/x.png"}]},"_meta":{"com.speakeasy.ai/catalog":{"authSetup":"automatic"}}}`, want: false},
		{name: "other metadata changed", old: base, updated: `{"server":{"name":"a","description":"d"},"_meta":{"com.speakeasy.ai/catalog":{"authSetup":"manual"}}}`, want: false},
		{name: "malformed metadata", old: base, updated: `{"server":{"name":"a","description":"d"},"_meta":null}`, want: false},
		{name: "malformed record", old: base, updated: `[]`, want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, tt.want, onlyCatalogIconsDiffer(json.RawMessage(tt.old), json.RawMessage(tt.updated)))
		})
	}
}
