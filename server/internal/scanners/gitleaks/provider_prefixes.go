package gitleaks

import (
	"regexp"
	"regexp/syntax"
	"slices"
	"strings"
	"unicode"

	"github.com/zricethezav/gitleaks/v8/config"

	"github.com/speakeasy-api/gram/server/internal/scanners"
)

// minProviderPrefix is the shortest provider prefix the generic rule defers
// to. Shorter literals (A3T, gh) are too common at the start of random values.
const minProviderPrefix = 4

// maxPrefixExpansion bounds how many prefixes one rule may expand to, so a
// character class or alternation cannot blow up the allowlist.
const maxPrefixExpansion = 64

// maxClassRunes is the largest character class expanded into separate
// prefixes ([rs]k_, [Aa]). A wider class ([a-z]) ends the prefix.
const maxClassRunes = 4

// genericValueText matches a prefix the generic value pattern can start with.
// Other prefixes (https://, <add key=") can never match, so they are dropped.
var genericValueText = regexp.MustCompile(`^[\w+/~.=-]+$`)

// providerPrefix is a fixed text a rule's secret starts with, as plain text
// and as a regex fragment that keeps the rule's case sensitivity.
type providerPrefix struct {
	text    string
	pattern string
}

// providerFormat is a provider rule's key format: the fixed texts its secret
// starts with (ghp_, xoxb-, sk_live_) and the whole secret pattern.
type providerFormat struct {
	ruleID   string
	prefixes []string
	prefix   *regexp.Regexp
	format   *regexp.Regexp
}

// providerFormats reads the key formats of the rules whose secret starts with
// fixed text. The formats are read from the rules' regexes, so they follow
// gitleaks upgrades and added rules. Rules that never report (SkipReport
// anchors) are left out: they cannot stand in for a generic finding.
func providerFormats(rules map[string]config.Rule) []providerFormat {
	var out []providerFormat
	for id, rule := range rules {
		if id == genericAPIKeyRuleID || rule.Regex == nil || rule.SkipReport {
			continue
		}
		f := ruleFormat(rule)
		if f == nil {
			continue
		}
		out = append(out, *f)
	}
	slices.SortFunc(out, func(a, b providerFormat) int { return strings.Compare(a.ruleID, b.ruleID) })
	return out
}

// dropProviderLookalikes removes generic findings whose value starts with a
// provider's key prefix but does not have that provider's key format, such as
// sk_test_DEMO_KEY_... in docs. A value in the provider's format is kept even
// when the provider rule missed it (an unusual delimiter, say), so a real key
// still has a finding.
func dropProviderLookalikes(findings []scanners.Finding, providers []providerFormat) []scanners.Finding {
	if len(providers) == 0 {
		return findings
	}
	out := findings[:0]
	for _, f := range findings {
		if f.RuleID == GenericAPIKeyRuleID && providerLookalike(f.Match, providers) {
			continue
		}
		out = append(out, f)
	}
	return out
}

// providerLookalike reports whether value starts with a provider's key prefix
// and matches none of the formats of the providers that use that prefix.
func providerLookalike(value string, providers []providerFormat) bool {
	prefixed := false
	for _, p := range providers {
		if !p.prefix.MatchString(value) {
			continue
		}
		if p.format.MatchString(value) {
			return false
		}
		prefixed = true
	}
	return prefixed
}

// ruleFormat returns the key format of a rule whose secret starts with fixed
// text. Only rules whose match starts with the secret count: in a
// label-anchored rule (api_key = test_...) the prefix means something only
// after the label.
func ruleFormat(rule config.Rule) *providerFormat {
	re, err := syntax.Parse(rule.Regex.String(), syntax.Perl)
	if err != nil {
		return nil
	}
	secret := leadingSecret(re, rule.SecretGroup)
	if secret == nil {
		return nil
	}
	set, _ := literalPrefixes(secret)
	var texts, patterns []string
	for _, p := range set {
		if len(p.text) < minProviderPrefix || !strings.ContainsFunc(p.text, unicode.IsLetter) {
			continue
		}
		if !genericValueText.MatchString(p.text) {
			continue
		}
		texts = append(texts, p.text)
		patterns = append(patterns, p.pattern)
	}
	if len(patterns) == 0 {
		return nil
	}
	prefix, err := regexp.Compile(`^(?:` + strings.Join(patterns, "|") + `)`)
	if err != nil {
		return nil
	}
	format, err := regexp.Compile(`^(?:` + secret.String() + `)$`)
	if err != nil {
		return nil
	}
	return &providerFormat{ruleID: rule.RuleID, prefixes: texts, prefix: prefix, format: format}
}

// leadingSecret returns the part of re that gitleaks reports as the secret,
// when the match starts with it. Like gitleaks, group 0 means the first
// capture group, or the whole match when re has none.
func leadingSecret(re *syntax.Regexp, group int) *syntax.Regexp {
	if re.MaxCap() == 0 {
		return re
	}
	subs := []*syntax.Regexp{re}
	if re.Op == syntax.OpConcat {
		subs = re.Sub
	}
	for _, sub := range subs {
		if zeroWidth(sub) {
			continue
		}
		if sub.Op != syntax.OpCapture {
			return nil
		}
		if group == 0 || sub.Cap == group {
			return sub.Sub[0]
		}
		return nil
	}
	return nil
}

func zeroWidth(re *syntax.Regexp) bool {
	switch re.Op {
	case syntax.OpEmptyMatch, syntax.OpWordBoundary, syntax.OpBeginText, syntax.OpBeginLine:
		return true
	default:
		return false
	}
}

// literalPrefixes returns every fixed text a match of re can start with, and
// whether those texts are whole matches (so a following part may extend them).
func literalPrefixes(re *syntax.Regexp) ([]providerPrefix, bool) {
	none := []providerPrefix{{text: "", pattern: ""}}
	if zeroWidth(re) {
		return none, true
	}
	switch re.Op {
	case syntax.OpLiteral:
		text := string(re.Rune)
		if re.Flags&syntax.FoldCase != 0 {
			return []providerPrefix{{text: strings.ToLower(text), pattern: `(?i:` + regexp.QuoteMeta(text) + `)`}}, true
		}
		return []providerPrefix{{text: text, pattern: regexp.QuoteMeta(text)}}, true
	case syntax.OpCapture:
		return literalPrefixes(re.Sub[0])
	case syntax.OpCharClass:
		return classPrefixes(re)
	case syntax.OpConcat:
		set := none
		for _, sub := range re.Sub {
			next, whole := literalPrefixes(sub)
			set = cross(set, next)
			if set == nil {
				return none, false
			}
			if !whole {
				return set, false
			}
		}
		return set, true
	case syntax.OpAlternate:
		var set []providerPrefix
		whole := true
		for _, sub := range re.Sub {
			next, w := literalPrefixes(sub)
			set = append(set, next...)
			whole = whole && w
		}
		if len(set) > maxPrefixExpansion {
			return none, false
		}
		return set, whole
	default:
		return none, false
	}
}

// classPrefixes expands a class of a few runes ([rs], [Aa]) into one prefix
// per rune. Any wider class ends the prefix.
func classPrefixes(re *syntax.Regexp) ([]providerPrefix, bool) {
	var runes []rune
	for i := 0; i+1 < len(re.Rune); i += 2 {
		if int(re.Rune[i+1]-re.Rune[i])+1+len(runes) > maxClassRunes {
			return []providerPrefix{{text: "", pattern: ""}}, false
		}
		for r := re.Rune[i]; r <= re.Rune[i+1]; r++ {
			runes = append(runes, r)
		}
	}
	out := make([]providerPrefix, len(runes))
	for i, r := range runes {
		out[i] = providerPrefix{text: strings.ToLower(string(r)), pattern: regexp.QuoteMeta(string(r))}
	}
	return out, true
}

// cross joins every prefix in a with every prefix in b, or returns nil when
// the result would pass maxPrefixExpansion.
func cross(a, b []providerPrefix) []providerPrefix {
	if len(a)*len(b) > maxPrefixExpansion {
		return nil
	}
	out := make([]providerPrefix, 0, len(a)*len(b))
	for _, x := range a {
		for _, y := range b {
			out = append(out, providerPrefix{text: x.text + y.text, pattern: x.pattern + y.pattern})
		}
	}
	return out
}
