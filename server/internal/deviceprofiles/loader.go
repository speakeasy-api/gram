package deviceprofiles

import (
	"context"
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
	rows, err := repo.New(db).ListMatchingRuleProfiles(ctx, repo.ListMatchingRuleProfilesParams{
		OrganizationID: organizationID,
		PrincipalUrns:  principals,
	})
	if err != nil {
		return nil, fmt.Errorf("list matching device profile rules: %w", err)
	}

	profileIDs := make([]uuid.UUID, 0, len(rows))
	for _, row := range rows {
		profileIDs = append(profileIDs, row.ProfileID)
	}
	configurations, err := loadConfigurations(ctx, db, organizationID, profileIDs)
	if err != nil {
		return nil, err
	}

	rules := make([]Rule, 0, len(rows))
	for _, row := range rows {
		profile, err := buildProfile(row.ProfileID, row.ProfileName, row.Layer, row.Harnesses, configurations[row.ProfileID])
		if err != nil {
			return nil, err
		}
		rules = append(rules, Rule{ID: row.RuleID, Position: row.Position, PrincipalURN: row.PrincipalUrn, Profile: profile})
	}
	return rules, nil
}

// LoadRules loads the organization's whole rule list, with profiles and
// parsed configurations, top first.
func LoadRules(ctx context.Context, db database.DBTX, organizationID string) ([]Rule, error) {
	queries := repo.New(db)

	ruleRows, err := queries.ListRules(ctx, organizationID)
	if err != nil {
		return nil, fmt.Errorf("list device profile rules: %w", err)
	}
	profileRows, err := queries.ListProfiles(ctx, organizationID)
	if err != nil {
		return nil, fmt.Errorf("list device profiles: %w", err)
	}

	profileIDs := make([]uuid.UUID, 0, len(profileRows))
	for _, row := range profileRows {
		profileIDs = append(profileIDs, row.ID)
	}
	configurations, err := loadConfigurations(ctx, db, organizationID, profileIDs)
	if err != nil {
		return nil, err
	}

	profiles := make(map[uuid.UUID]Profile, len(profileRows))
	for _, row := range profileRows {
		profile, err := buildProfile(row.ID, row.Name, row.Layer, row.Harnesses, configurations[row.ID])
		if err != nil {
			return nil, err
		}
		profiles[row.ID] = profile
	}

	rules := make([]Rule, 0, len(ruleRows))
	for _, row := range ruleRows {
		profile, ok := profiles[row.ProfileID]
		if !ok {
			// The rule points at a deleted profile; it applies nothing.
			continue
		}
		rules = append(rules, Rule{ID: row.ID, Position: row.Position, PrincipalURN: row.PrincipalUrn, Profile: profile})
	}
	return rules, nil
}

// loadConfigurations returns the stored configurations of the given profiles,
// grouped by profile. They are parsed in buildProfile, where the profile's
// layer is known.
func loadConfigurations(ctx context.Context, db database.DBTX, organizationID string, profileIDs []uuid.UUID) (map[uuid.UUID][]repo.DeviceAgentProfileConfiguration, error) {
	out := map[uuid.UUID][]repo.DeviceAgentProfileConfiguration{}
	if len(profileIDs) == 0 {
		return out, nil
	}

	rows, err := repo.New(db).ListProfileConfigurations(ctx, repo.ListProfileConfigurationsParams{
		OrganizationID: organizationID,
		ProfileIds:     profileIDs,
	})
	if err != nil {
		return nil, fmt.Errorf("list device profile configurations: %w", err)
	}
	for _, row := range rows {
		out[row.ProfileID] = append(out[row.ProfileID], row)
	}
	return out, nil
}

// buildProfile turns stored profile columns into a Profile. Harnesses this
// server does not support are dropped, so a newer server's profiles still
// resolve on an older one.
func buildProfile(id uuid.UUID, name string, layer string, harnesses []string, rows []repo.DeviceAgentProfileConfiguration) (Profile, error) {
	parsedLayer, err := ParseLayer(layer)
	if err != nil {
		return Profile{}, fmt.Errorf("parse stored layer of profile %s: %w", id, err)
	}

	configurations := make([]Configuration, 0, len(rows))
	for _, row := range rows {
		config, err := ParseConfiguration(ConfigurationType(row.Type), parsedLayer, row.Body)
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
