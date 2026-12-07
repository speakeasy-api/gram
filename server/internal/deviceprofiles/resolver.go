package deviceprofiles

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/google/uuid"
)

// Profile is a profile with its parsed configurations.
type Profile struct {
	// ID is the profile's id.
	ID uuid.UUID

	// Name is the admin-facing name.
	Name string

	// Layer is the settings layer the profile writes.
	Layer Layer

	// Harnesses are the harnesses the profile configures.
	Harnesses []Harness

	// Configurations are the profile's typed configurations, at most one of
	// each type.
	Configurations []Configuration
}

// Rule assigns a profile to an audience at a position in the organization's
// rule list.
type Rule struct {
	// ID is the rule's id.
	ID uuid.UUID

	// Position is the rule's place in the list; lower positions win.
	Position int32

	// PrincipalURN is the audience, in plugin assignment URN form ("*" is
	// everyone).
	PrincipalURN string

	// Profile is the profile the rule applies.
	Profile Profile
}

// Source says which rule and profile set a resolved value.
type Source struct {
	// RuleID is the rule's id.
	RuleID uuid.UUID

	// Position is the rule's place in the list.
	Position int32

	// PrincipalURN is the rule's audience.
	PrincipalURN string

	// ProfileID is the profile's id.
	ProfileID uuid.UUID

	// ProfileName is the profile's name.
	ProfileName string
}

func sourceOf(rule Rule) Source {
	return Source{
		RuleID:       rule.ID,
		Position:     rule.Position,
		PrincipalURN: rule.PrincipalURN,
		ProfileID:    rule.Profile.ID,
		ProfileName:  rule.Profile.Name,
	}
}

// Resolution is the merged settings for one harness and layer.
type Resolution struct {
	// Harness is the harness the settings are for.
	Harness Harness

	// Layer is the settings layer.
	Layer Layer

	// Settings is the merged harness-native settings tree.
	Settings Settings

	// Provenance maps each resolved JSON Pointer to the rule that set it:
	// "/env/<NAME>" for each environment variable and "/<key>" for every
	// other top-level key, whose whole value comes from one rule. It is for
	// the control plane only and is never sent to devices.
	Provenance map[string]Source

	// Overridden lists the rules that matched but whose every value was
	// replaced by higher rules, top first. Rules that set nothing are not
	// listed.
	Overridden []Source
}

// Resolve merges the matching rules for one person into settings for every
// harness and layer they configure. Rules apply from the top of the list
// down: a higher rule's top-level key replaces a lower rule's whole value,
// except env, which is combined variable by variable with the higher rule
// winning a variable both set. The highest inference endpoint for a harness
// and layer wins outright: lower rules' inference endpoints contribute
// nothing, so one provider's variables never mix with another's. Results are
// sorted by harness, then layer.
func Resolve(rules []Rule) ([]Resolution, error) {
	ordered := slices.SortedStableFunc(slices.Values(rules), func(a, b Rule) int {
		return cmp.Compare(a.Position, b.Position)
	})

	type key struct {
		harness Harness
		layer   Layer
	}
	results := map[key]*Resolution{}
	inferenceSet := map[key]bool{}
	for _, rule := range ordered {
		for _, harness := range rule.Profile.Harnesses {
			k := key{harness: harness, layer: rule.Profile.Layer}
			full, err := renderProfile(rule.Profile, harness, allConfigurations)
			if err != nil {
				return nil, fmt.Errorf("resolve rule at position %d: %w", rule.Position, err)
			}
			rendered := full
			if inferenceSet[k] {
				rendered, err = renderProfile(rule.Profile, harness, notInferenceEndpoint)
				if err != nil {
					return nil, fmt.Errorf("resolve rule at position %d: %w", rule.Position, err)
				}
			}
			if hasInferenceEndpoint(rule.Profile) {
				inferenceSet[k] = true
			}

			result, ok := results[k]
			if !ok {
				result = &Resolution{
					Harness:    harness,
					Layer:      rule.Profile.Layer,
					Settings:   Settings{},
					Provenance: map[string]Source{},
					Overridden: nil,
				}
				results[k] = result
			}

			if mergeBelow(result, rendered, sourceOf(rule)) == 0 && len(full) > 0 {
				result.Overridden = append(result.Overridden, sourceOf(rule))
			}
		}
	}

	out := make([]Resolution, 0, len(results))
	for _, result := range results {
		out = append(out, *result)
	}
	slices.SortFunc(out, func(a, b Resolution) int {
		return cmp.Or(cmp.Compare(a.Harness, b.Harness), cmp.Compare(a.Layer, b.Layer))
	})
	return out, nil
}

// mergeBelow merges a lower rule's rendered settings under what higher rules
// already set, recording provenance for every value it contributes, and
// returns how many values it contributed.
func mergeBelow(result *Resolution, rendered Settings, source Source) int {
	contributed := 0
	for _, settingsKey := range slices.Sorted(maps.Keys(rendered)) {
		value := rendered[settingsKey]
		if settingsKey == settingsEnvKey {
			env, _ := result.Settings[settingsEnvKey].(map[string]any)
			if env == nil {
				env = map[string]any{}
			}
			lower, _ := value.(map[string]any)
			for _, name := range slices.Sorted(maps.Keys(lower)) {
				if _, set := env[name]; set {
					continue
				}
				env[name] = lower[name]
				result.Provenance[EnvPointer(name)] = source
				contributed++
			}
			if len(env) > 0 {
				result.Settings[settingsEnvKey] = env
			}
			continue
		}

		if _, set := result.Settings[settingsKey]; set {
			continue
		}
		result.Settings[settingsKey] = value
		result.Provenance[KeyPointer(settingsKey)] = source
		contributed++
	}
	return contributed
}

// allConfigurations keeps every configuration of a profile.
func allConfigurations(Configuration) bool { return true }

// notInferenceEndpoint keeps every configuration but the inference endpoint.
func notInferenceEndpoint(config Configuration) bool {
	return config.Type() != ConfigurationTypeInferenceEndpoint
}

// onlyInferenceEndpoint keeps only the inference endpoint.
func onlyInferenceEndpoint(config Configuration) bool {
	return config.Type() == ConfigurationTypeInferenceEndpoint
}

// hasInferenceEndpoint reports whether a profile sets an inference endpoint.
func hasInferenceEndpoint(profile Profile) bool {
	return slices.ContainsFunc(profile.Configurations, onlyInferenceEndpoint)
}

// renderProfile renders the configurations of a profile that keep accepts
// for a harness into one settings tree. Validation keeps configuration types
// from setting the same top-level key or environment variable, so a
// collision is a bug.
func renderProfile(profile Profile, harness Harness, keep func(Configuration) bool) (Settings, error) {
	combined := Settings{}
	for _, config := range profile.Configurations {
		if !keep(config) {
			continue
		}
		rendered, err := config.Render(harness)
		if err != nil {
			return nil, fmt.Errorf("render %s of profile %s: %w", config.Type(), profile.ID, err)
		}
		for settingsKey, value := range rendered {
			if settingsKey == settingsEnvKey {
				env, _ := combined[settingsEnvKey].(map[string]any)
				if env == nil {
					env = map[string]any{}
				}
				lower, _ := value.(map[string]any)
				for name, envValue := range lower {
					if _, set := env[name]; set {
						return nil, fmt.Errorf("profile %s sets env %s from two configurations", profile.ID, name)
					}
					env[name] = envValue
				}
				combined[settingsEnvKey] = env
				continue
			}
			if _, set := combined[settingsKey]; set {
				return nil, fmt.Errorf("profile %s sets %s from two configurations", profile.ID, settingsKey)
			}
			combined[settingsKey] = value
		}
	}
	return combined, nil
}

// pointerEscaper escapes a JSON Pointer reference token (RFC 6901).
var pointerEscaper = strings.NewReplacer("~", "~0", "/", "~1")

// KeyPointer is the JSON Pointer of a top-level settings key.
func KeyPointer(settingsKey string) string {
	return "/" + pointerEscaper.Replace(settingsKey)
}

// EnvPointer is the JSON Pointer of an environment variable in settings.
func EnvPointer(name string) string {
	return KeyPointer(settingsEnvKey) + "/" + pointerEscaper.Replace(name)
}
