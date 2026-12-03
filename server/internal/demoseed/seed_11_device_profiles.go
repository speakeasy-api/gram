package demoseed

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/google/uuid"

	"github.com/speakeasy-api/gram/server/internal/demoseed/repo"
	"github.com/speakeasy-api/gram/server/internal/directory"
)

// demoDataPlatformGroup is the directory group a device profile rule targets.
const demoDataPlatformGroup = "Data Platform"

// demoDeviceProfilePerson is the person rule's audience. It names nobody in
// the roster: the rule shows a single-person override in the list.
const demoDeviceProfilePerson = "email:sam@example.com"

// demoDeviceProfile is one seeded device config profile.
type demoDeviceProfile struct {
	key            string
	name           string
	layer          string
	configurations []demoDeviceProfileConfiguration
}

type demoDeviceProfileConfiguration struct {
	typ  string
	body map[string]any
}

// demoDeviceProfiles lists the profiles with Default first, as the
// dashboard shows them.
var demoDeviceProfiles = []demoDeviceProfile{
	{key: "default", name: "Default", layer: "user", configurations: nil},
	{key: "dev-bedrock", name: "Dev - Bedrock us-east-1", layer: "user", configurations: []demoDeviceProfileConfiguration{{
		typ: "inference_endpoint",
		body: map[string]any{
			"provider": "bedrock", "region": "us-east-1", "aws_profile": "speakeasy-bedrock",
			"models": map[string]any{"main": "us.anthropic.claude-sonnet-4-5-20250929-v1:0", "fast": "us.anthropic.claude-haiku-4-5-20251001-v1:0"},
		},
	}}},
	{key: "data-vertex", name: "Data - Vertex us-east5", layer: "user", configurations: []demoDeviceProfileConfiguration{{
		typ:  "inference_endpoint",
		body: map[string]any{"provider": "vertex", "region": "us-east5", "vertex_project_id": "acme-data-demo"},
	}}},
	{key: "contractors", name: "Contractors", layer: "managed", configurations: []demoDeviceProfileConfiguration{{
		typ: "hard_coded_config",
		body: map[string]any{"permissions": map[string]any{
			"deny": []any{"WebFetch", "Bash(curl:*)", "Read(./.env)"},
		}},
	}}},
	{key: "internal-gateway", name: "Internal gateway", layer: "managed", configurations: []demoDeviceProfileConfiguration{{
		typ:  "inference_endpoint",
		body: map[string]any{"provider": "gateway", "base_url": "https://ai-gateway.acme.example.com"},
	}}},
}

// seedDeviceProfiles writes the device config profiles and the ordered rule
// list behind Device Agent › Profiles. Deleting the profiles cascades to
// their configurations and rules.
func (s *seeder) seedDeviceProfiles(ctx context.Context) error {
	// seedOrg already holds the rule-list lock for this transaction.
	org := s.orgID()
	if err := s.q.DeviceProfilesDelete(ctx, org); err != nil {
		return fmt.Errorf("delete demo device profiles: %w", err)
	}

	profileIDs := make(map[string]uuid.UUID, len(demoDeviceProfiles))
	for _, profile := range demoDeviceProfiles {
		id := s.det("device-profile-" + profile.key)
		profileIDs[profile.key] = id
		if err := s.q.DeviceProfilesInsertProfile(ctx, repo.DeviceProfilesInsertProfileParams{
			ID: id, OrganizationID: org, Name: profile.name, Layer: profile.layer, Harnesses: []string{"claude_code"},
		}); err != nil {
			return fmt.Errorf("insert demo device profile %s: %w", profile.key, err)
		}
		for _, config := range profile.configurations {
			body, err := json.Marshal(config.body)
			if err != nil {
				return fmt.Errorf("encode demo device profile %s %s: %w", profile.key, config.typ, err)
			}
			if err := s.q.DeviceProfilesInsertConfiguration(ctx, repo.DeviceProfilesInsertConfigurationParams{
				ID: s.det("device-profile-config-" + profile.key + "-" + config.typ), OrganizationID: org,
				ProfileID: id, Type: config.typ, Body: body,
			}); err != nil {
				return fmt.Errorf("insert demo device profile %s %s: %w", profile.key, config.typ, err)
			}
		}
	}

	contractors, err := s.q.DeviceProfilesRoleURN(ctx, repo.DeviceProfilesRoleURNParams{OrganizationID: org, Slug: "contractors"})
	if err != nil {
		return fmt.Errorf("find demo contractors role: %w", err)
	}
	dev, err := s.q.DeviceProfilesRoleURN(ctx, repo.DeviceProfilesRoleURNParams{OrganizationID: org, Slug: "dev"})
	if err != nil {
		return fmt.Errorf("find demo dev role: %w", err)
	}
	dataPlatform, err := s.q.DeviceProfilesDirectoryGroupID(ctx, repo.DeviceProfilesDirectoryGroupIDParams{OrganizationID: org, Name: demoDataPlatformGroup})
	if err != nil {
		return fmt.Errorf("find demo data platform group: %w", err)
	}

	rules := []struct{ audience, profile string }{
		{demoDeviceProfilePerson, "internal-gateway"},
		{contractors, "contractors"},
		{dev, "dev-bedrock"},
		{directory.GroupPrincipal(dataPlatform), "data-vertex"},
		{"*", "default"},
	}
	// Fresh rule ids on every reseed: the rule list's version hashes its ids,
	// so a version read before a reseed no longer matches, and a save based
	// on it is refused instead of replacing the reseeded rules.
	for position, rule := range rules {
		if err := s.q.DeviceProfilesInsertRule(ctx, repo.DeviceProfilesInsertRuleParams{
			ID: uuid.New(), OrganizationID: org,
			Position: int32(position), PrincipalUrn: rule.audience, ProfileID: profileIDs[rule.profile],
		}); err != nil {
			return fmt.Errorf("insert demo device profile rule %d: %w", position, err)
		}
	}
	return nil
}

// postflightDeviceProfiles checks every profile, configuration and rule
// landed.
func (s *seeder) postflightDeviceProfiles(ctx context.Context) error {
	counts, err := s.q.PostflightDeviceProfiles(ctx, s.orgID())
	if err != nil {
		return fmt.Errorf("count demo device profiles: %w", err)
	}
	configurations := 0
	for _, profile := range demoDeviceProfiles {
		configurations += len(profile.configurations)
	}
	if counts.Profiles != int64(len(demoDeviceProfiles)) || counts.Configurations != int64(configurations) || counts.Rules != 5 {
		return fmt.Errorf("demo seed postflight: expected %d device profiles, %d configurations and 5 rules, found %d, %d and %d",
			len(demoDeviceProfiles), configurations, counts.Profiles, counts.Configurations, counts.Rules)
	}
	return nil
}
