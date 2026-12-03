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
func CheckRules(rules []Rule) ([]Warning, error) {
	ordered := slices.SortedStableFunc(slices.Values(rules), func(a, b Rule) int {
		return cmp.Compare(a.Position, b.Position)
	})

	pointers := make([]map[Harness][]string, len(ordered))
	for i, rule := range ordered {
		byHarness := make(map[Harness][]string, len(rule.Profile.Harnesses))
		for _, harness := range rule.Profile.Harnesses {
			rendered, err := renderProfile(rule.Profile, harness, notInferenceEndpoint)
			if err != nil {
				return nil, fmt.Errorf("check rule at position %d: %w", rule.Position, err)
			}
			byHarness[harness] = settingsPointers(rendered)
		}
		pointers[i] = byHarness
	}

	var warnings []Warning
	for i, rule := range ordered {
		setsSomething := false
		allCovered := true
		for harness, own := range pointers[i] {
			for _, pointer := range own {
				setsSomething = true
				if !coveredAbove(ordered[:i], pointers[:i], rule, harness, pointer) {
					allCovered = false
				}
			}
		}
		if hasInferenceEndpoint(rule.Profile) {
			for _, harness := range rule.Profile.Harnesses {
				setsSomething = true
				if !inferenceCoveredAbove(ordered[:i], rule, harness) {
					allCovered = false
				}
			}
		}
		if setsSomething && allCovered {
			warnings = append(warnings, Warning{
				Kind:    WarningRuleContributesNothing,
				Rule:    sourceOf(rule),
				Message: fmt.Sprintf("Rule %d (%s) contributes nothing: higher rules override every value it sets for everyone it matches.", rule.Position+1, rule.Profile.Name),
			})
		}
	}
	return warnings, nil
}

func coveredAbove(above []Rule, abovePointers []map[Harness][]string, rule Rule, harness Harness, pointer string) bool {
	for j, higher := range above {
		if higher.Profile.Layer != rule.Profile.Layer || !audienceIncludes(higher.PrincipalURN, rule.PrincipalURN) {
			continue
		}
		if slices.Contains(abovePointers[j][harness], pointer) {
			return true
		}
	}
	return false
}

// inferenceCoveredAbove reports whether a higher rule with the same layer and
// an including audience sets an inference endpoint for harness.
func inferenceCoveredAbove(above []Rule, rule Rule, harness Harness) bool {
	return slices.ContainsFunc(above, func(higher Rule) bool {
		return higher.Profile.Layer == rule.Profile.Layer &&
			audienceIncludes(higher.PrincipalURN, rule.PrincipalURN) &&
			slices.Contains(higher.Profile.Harnesses, harness) &&
			hasInferenceEndpoint(higher.Profile)
	})
}

// audienceIncludes reports whether everyone in audience inner is known to be
// in audience outer without looking up members.
func audienceIncludes(outer string, inner string) bool {
	return outer == urn.PrincipalWildcard || outer == inner
}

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
