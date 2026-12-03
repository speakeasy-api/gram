package deviceprofiles

import (
	"context"
	"fmt"

	"github.com/speakeasy-api/gram/server/internal/database"
)

// ToolConfig resolves the settings a person's devices receive at one layer,
// keyed by harness (the device agent's stable tool id). principals are the
// person's audience principals, as plugin delivery resolves them. It returns
// nil when no profile applies at that layer.
func ToolConfig(ctx context.Context, db database.DBTX, organizationID string, principals []string, layer Layer) (map[string]map[string]any, error) {
	rules, err := LoadMatchingRules(ctx, db, organizationID, principals)
	if err != nil {
		return nil, fmt.Errorf("load matching device profile rules: %w", err)
	}
	if len(rules) == 0 {
		return nil, nil
	}
	resolutions, err := Resolve(rules)
	if err != nil {
		return nil, fmt.Errorf("resolve device profiles: %w", err)
	}

	var config map[string]map[string]any
	for _, resolution := range resolutions {
		if resolution.Layer != layer || len(resolution.Settings) == 0 {
			continue
		}
		if config == nil {
			config = make(map[string]map[string]any, len(resolutions))
		}
		config[string(resolution.Harness)] = resolution.Settings
	}
	return config, nil
}
