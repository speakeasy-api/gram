package deviceprofiles

import (
	"cmp"
	"fmt"
	"slices"

	"github.com/speakeasy-api/gram/server/internal/urn"
)

// WarningKind names a rule list problem.
type WarningKind string

const (
	// WarningRuleContributesNothing marks a rule whose every value is
	// overridden by higher rules for everyone it matches.
	WarningRuleContributesNothing WarningKind = "rule_contributes_nothing"
)

// Warning is a rule list problem shown to admins. It never blocks a save.
type Warning struct {
	// Kind is the kind of problem.
	Kind WarningKind

	// Rule is the rule the warning is about.
	Rule Source

	// Message is a sentence an admin can act on.
	Message string
}

// CheckRules finds rules in an organization's whole rule list that
// contribute nothing: for each harness the rule's profile configures, every
// value it sets is also set by a higher rule with the same layer whose
// audience includes the rule's audience. Only audiences known to include one
// another count: the same audience, or everyone above any audience. A rule's
// inference endpoint is covered by any higher inference endpoint, since the
// highest one wins outright. Rules that set nothing are not reported, so an
// empty catch-all rule stays quiet.
//
// Rules are walked top first while indexing what higher rules set by
// harness, layer and audience, so each value is looked up, not searched for.
func CheckRules(rules []Rule) ([]Warning, error) {
	ordered := slices.SortedStableFunc(slices.Values(rules), func(a, b Rule) int {
		return cmp.Compare(a.Position, b.Position)
	})

	type scope struct {
		harness  Harness
		layer    Layer
		audience string
	}
	setAbove := map[scope]map[string]struct{}{}
	covered := func(harness Harness, rule Rule, pointer string) bool {
		for _, audience := range []string{rule.PrincipalURN, urn.PrincipalWildcard} {
			if _, ok := setAbove[scope{harness: harness, layer: rule.Profile.Layer, audience: audience}][pointer]; ok {
				return true
			}
		}
		return false
	}

	var warnings []Warning
	for _, rule := range ordered {
		own := make(map[Harness][]string, len(rule.Profile.Harnesses))
		for _, harness := range rule.Profile.Harnesses {
			rendered, err := renderProfile(rule.Profile, harness, notInferenceEndpoint)
			if err != nil {
				return nil, fmt.Errorf("check rule at position %d: %w", rule.Position, err)
			}
			pointers := settingsPointers(rendered)
			if hasInferenceEndpoint(rule.Profile) {
				pointers = append(pointers, inferenceEndpointKey)
			}
			own[harness] = pointers
		}

		setsSomething := false
		allCovered := true
		for harness, pointers := range own {
			for _, pointer := range pointers {
				setsSomething = true
				if !covered(harness, rule, pointer) {
					allCovered = false
					break
				}
			}
			if !allCovered {
				break
			}
		}
		if setsSomething && allCovered {
			warnings = append(warnings, Warning{
				Kind:    WarningRuleContributesNothing,
				Rule:    sourceOf(rule),
				Message: fmt.Sprintf("Rule %d (%s) contributes nothing: higher rules override every value it sets for everyone it matches.", rule.Position+1, rule.Profile.Name),
			})
		}

		for harness, pointers := range own {
			k := scope{harness: harness, layer: rule.Profile.Layer, audience: rule.PrincipalURN}
			if setAbove[k] == nil {
				setAbove[k] = map[string]struct{}{}
			}
			for _, pointer := range pointers {
				setAbove[k][pointer] = struct{}{}
			}
		}
	}
	return warnings, nil
}

// inferenceEndpointKey stands for a rule's whole inference endpoint among
// its settings pointers. It is not a JSON Pointer, so it cannot collide.
const inferenceEndpointKey = "#inference_endpoint"

// settingsPointers lists the pointers a rendered settings tree sets, at the
// granularity Resolve merges and records provenance.
func settingsPointers(settings Settings) []string {
	var out []string
	for settingsKey, value := range settings {
		if settingsKey == settingsEnvKey {
			env, _ := value.(map[string]any)
			for name := range env {
				out = append(out, EnvPointer(name))
			}
			continue
		}
		out = append(out, KeyPointer(settingsKey))
	}
	slices.Sort(out)
	return out
}
