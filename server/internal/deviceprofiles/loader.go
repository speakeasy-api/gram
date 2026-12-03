package deviceprofiles

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"slices"

	"github.com/google/uuid"

	"github.com/speakeasy-api/gram/server/internal/database"
	"github.com/speakeasy-api/gram/server/internal/deviceprofiles/repo"
)

// LoadMatchingRules loads the organization's rules whose audience is one of
// principals, with their profiles and parsed configurations, top first. Pass
// the person's plugin delivery principals so rules match the way plugin
// assignments do.
func LoadMatchingRules(ctx context.Context, db database.DBTX, organizationID string, principals []string) ([]Rule, error) {
	if len(principals) == 0 {
		// A nil filter would load the whole list.
		return nil, nil
	}
	return loadRules(ctx, db, organizationID, principals)
}

// LoadRules loads the organization's whole rule list, with profiles and
// parsed configurations, top first. Rules whose profile is deleted apply
// nothing and are left out.
func LoadRules(ctx context.Context, db database.DBTX, organizationID string) ([]Rule, error) {
	return loadRules(ctx, db, organizationID, nil)
}

// storedConfiguration is one element of ListRuleProfiles' configurations
// column.
type storedConfiguration struct {
	// ID is the configuration's id.
	ID uuid.UUID `json:"id"`

	// Type is the configuration type.
	Type string `json:"type"`

	// Body is the stored configuration body.
	Body json.RawMessage `json:"body"`
}

// loadRules reads rules, profiles and configurations in one statement, so
// they all come from the same snapshot. A nil principals loads every rule.
func loadRules(ctx context.Context, db database.DBTX, organizationID string, principals []string) ([]Rule, error) {
	rows, err := repo.New(db).ListRuleProfiles(ctx, repo.ListRuleProfilesParams{
		OrganizationID: organizationID,
		PrincipalUrns:  principals,
	})
	if err != nil {
		return nil, fmt.Errorf("list device profile rules: %w", err)
	}

	rules := make([]Rule, 0, len(rows))
	for _, row := range rows {
		var configurations []storedConfiguration
		if err := json.Unmarshal(row.Configurations, &configurations); err != nil {
			return nil, fmt.Errorf("decode configurations of profile %s: %w", row.ProfileID, err)
		}
		profile, err := buildProfile(row.ProfileID, row.ProfileName, row.Layer, row.Harnesses, configurations)
		if err != nil {
			return nil, err
		}
		rules = append(rules, Rule{ID: row.RuleID, Position: row.Position, PrincipalURN: row.PrincipalUrn, Profile: profile})
	}
	return rules, nil
}

// buildProfile turns stored profile columns into a Profile. Harnesses this
// server does not support are dropped, so a newer server's profiles still
// resolve on an older one.
//
// Bodies are compacted before parsing: Postgres returns jsonb with spaces
// after separators, and the size limit applies to the compact form that was
// checked when the profile was saved.
func buildProfile(id uuid.UUID, name string, layer string, harnesses []string, rows []storedConfiguration) (Profile, error) {
	parsedLayer, err := ParseLayer(layer)
	if err != nil {
		return Profile{}, fmt.Errorf("parse stored layer of profile %s: %w", id, err)
	}

	configurations := make([]Configuration, 0, len(rows))
	for _, row := range rows {
		var body bytes.Buffer
		if err := json.Compact(&body, row.Body); err != nil {
			return Profile{}, fmt.Errorf("compact stored %s configuration %s: %w", row.Type, row.ID, err)
		}
		config, err := ParseConfiguration(ConfigurationType(row.Type), parsedLayer, body.Bytes())
		if err != nil {
			return Profile{}, fmt.Errorf("parse stored %s configuration %s: %w", row.Type, row.ID, err)
		}
		configurations = append(configurations, config)
	}

	parsedHarnesses := make([]Harness, 0, len(harnesses))
	for _, harness := range harnesses {
		if parsed, err := ParseHarness(harness); err == nil && !slices.Contains(parsedHarnesses, parsed) {
			parsedHarnesses = append(parsedHarnesses, parsed)
		}
	}

	return Profile{
		ID:             id,
		Name:           name,
		Layer:          parsedLayer,
		Harnesses:      parsedHarnesses,
		Configurations: configurations,
	}, nil
}
