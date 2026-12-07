package deviceprofiles

import (
	"context"
	"fmt"

	"github.com/speakeasy-api/gram/server/internal/database"
)

// ToolConfigs holds the settings a person's devices receive, per layer, each
// keyed by harness (the device agent's stable tool id). A layer no profile
// applies to is nil.
type ToolConfigs struct {
	// User is merged into each tool's user settings.
	User map[string]map[string]any

	// Managed is written to each tool's managed settings, which users cannot
	// override.
	Managed map[string]map[string]any
}

// ToolConfig resolves the settings a person's devices receive. principals
// are the person's audience principals, as plugin delivery resolves them.
func ToolConfig(ctx context.Context, db database.DBTX, organizationID string, principals []string) (ToolConfigs, error) {
	configs := ToolConfigs{User: nil, Managed: nil}

	rules, err := LoadMatchingRules(ctx, db, organizationID, principals)
	if err != nil {
		return configs, fmt.Errorf("load matching device profile rules: %w", err)
	}
	if len(rules) == 0 {
		return configs, nil
	}
	resolutions, err := Resolve(rules)
	if err != nil {
		return configs, fmt.Errorf("resolve device profiles: %w", err)
	}

	for _, resolution := range resolutions {
		if len(resolution.Settings) == 0 {
			continue
		}
		target := &configs.User
		if resolution.Layer == LayerManaged {
			target = &configs.Managed
		}
		if *target == nil {
			*target = make(map[string]map[string]any, len(resolutions))
		}
		(*target)[string(resolution.Harness)] = resolution.Settings
	}
	return configs, nil
}
