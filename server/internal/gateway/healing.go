package gateway

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"maps"
	"slices"
	"strconv"

	santhosh "github.com/santhosh-tekuri/jsonschema/v6"
	"github.com/santhosh-tekuri/jsonschema/v6/kind"

	"github.com/speakeasy-api/gram/server/internal/attr"
)

const (
	// maxHealingRounds bounds how many times healing parses strings and then
	// validates again. Each round can expose failures inside the values that
	// the previous round parsed.
	maxHealingRounds = 4
	// maxHealingAttempts bounds how many healed bodies one call validates
	// while it searches for a repair.
	maxHealingAttempts = 32
	// maxHealingCandidates bounds how many sets of failing locations one
	// validation error yields.
	maxHealingCandidates = 16
	// maxHealingCombinations bounds how many combinations of failing location
	// sets one validation error visits, including those that repeat a set
	// already found.
	maxHealingCombinations = 4 * maxHealingCandidates
	// maxHealingReverts bounds how many validations healing spends checking
	// whether each repair of a passing body is needed.
	maxHealingReverts = 32
)

// validateAndAttemptHealing validates bodyBytes against toolSchema. When the
// body fails validation, it parses strings that hold JSON at the locations
// that validation reports as failing, and validates again. Values at other
// locations are kept as sent. It returns the body that passed validation, or
// bodyBytes and the first validation error.
func validateAndAttemptHealing(ctx context.Context, logger *slog.Logger, bodyBytes []byte, toolSchema string) (json.RawMessage, error) {
	err := validateToolCallBody(bodyBytes, toolSchema)
	if err == nil { // Validation passed, return the body as is
		return bodyBytes, nil
	}
	if errors.Is(err, errToolSchemaInvalid) || len(bodyBytes) == 0 {
		return bodyBytes, err
	}

	var body any
	if decodeSingleJSONValue(bodyBytes, &body) != nil {
		return bodyBytes, err
	}
	schema, compileErr := compileToolSchema(toolSchema)
	if compileErr != nil {
		return bodyBytes, compileErr
	}

	validate := func(value any) error { return validateToolCallValue(schema, value) }
	budget := maxHealingAttempts
	rounds, ok := searchHealingRounds(body, err, validate, maxHealingRounds, &budget)
	if !ok {
		return bodyBytes, err
	}
	healed := withoutUnneededRepairs(body, rounds, validate)

	healedBytes, marshalErr := json.Marshal(healed)
	if marshalErr != nil {
		logger.WarnContext(ctx, "failed to marshal healed body", attr.SlogError(marshalErr))
		return bodyBytes, err
	}
	logger.InfoContext(ctx, "successfully healed stringified JSON body")
	return healedBytes, nil
}

// searchHealingRounds searches for a sequence of healing rounds after which
// body passes validate. A round parses the JSON strings at one set of
// failing locations from the current validation error, smallest set first. A
// body that still fails after a round is healed again at its own failing
// locations, up to rounds rounds in total. budget bounds the number of
// validations. It returns the location set of each round, in order, and true,
// or false when no sequence passes.
func searchHealingRounds(body any, verr error, validate func(any) error, rounds int, budget *int) ([][][]string, bool) {
	var validationErr *santhosh.ValidationError
	if rounds <= 0 || !errors.As(verr, &validationErr) {
		return nil, false
	}

	for _, locations := range failingLocationSets(validationErr) {
		if *budget <= 0 {
			return nil, false
		}
		healed, changed := parseJSONStringsAt(body, locations)
		if !changed {
			continue
		}
		*budget--
		err := validate(healed)
		if err == nil {
			return [][][]string{locations}, true
		}
		if rest, ok := searchHealingRounds(healed, err, validate, rounds-1, budget); ok {
			return append([][][]string{locations}, rest...), true
		}
	}
	return nil, false
}

// withoutUnneededRepairs returns body healed by rounds, applied in order,
// leaving out each repaired location that the healed body passes validate
// without. Locations are checked in the order they were repaired, so repairs
// made for an alternative that did not pass are checked first. At most
// maxHealingReverts locations are checked; the rest are kept. rounds, applied
// in full, must pass.
func withoutUnneededRepairs(body any, rounds [][][]string, validate func(any) error) any {
	type repair struct {
		round    int
		location []string
	}
	var repairs []repair
	for i, locations := range rounds {
		for _, location := range locations {
			repairs = append(repairs, repair{round: i, location: location})
		}
	}

	apply := func(skipped map[int]struct{}) any {
		healed := body
		for i := range rounds {
			var locations [][]string
			for j, r := range repairs {
				if _, skip := skipped[j]; !skip && r.round == i {
					locations = append(locations, r.location)
				}
			}
			healed, _ = parseJSONStringsAt(healed, locations)
		}
		return healed
	}

	skipped := make(map[int]struct{})
	for j := range repairs {
		if j >= maxHealingReverts {
			break
		}
		skipped[j] = struct{}{}
		if validate(apply(skipped)) != nil {
			delete(skipped, j)
		}
	}
	return apply(skipped)
}

// failingLocationSets returns the sets of locations that validationErr reports
// as failing, smallest first. A set never mixes the failures of two anyOf or
// oneOf alternatives, and a contains error yields sets of only as many items
// as are missing, so a set repairs as few values as the error allows.
func failingLocationSets(validationErr *santhosh.ValidationError) [][][]string {
	sets := collectFailingLocationSets(validationErr)
	slices.SortStableFunc(sets, func(a, b [][]string) int { return cmp.Compare(len(a), len(b)) })
	return sets
}

// collectFailingLocationSets returns the distinct failing location sets of e,
// at most maxHealingCandidates of them. A set holds the instance locations of
// leaf errors only, each once.
func collectFailingLocationSets(e *santhosh.ValidationError) [][][]string {
	if len(e.Causes) == 0 {
		return [][][]string{{e.InstanceLocation}}
	}

	if shortfall, ok := containsShortfall(e); ok {
		return containsLocationSets(e.Causes, shortfall)
	}

	if isAlternativesError(e) {
		sets := newLocationSetCollector()
		for _, cause := range e.Causes {
			for _, set := range collectFailingLocationSets(cause) {
				if !sets.add(set) {
					return sets.sets
				}
			}
		}
		return sets.sets
	}

	// Every cause must be fixed, so each set takes one set from every cause.
	causeSets := make([][][][]string, 0, len(e.Causes))
	for _, cause := range e.Causes {
		causeSets = append(causeSets, collectFailingLocationSets(cause))
	}
	return combineLocationSets(causeSets)
}

// combineLocationSets returns the distinct unions that take one set from each
// entry of causeSets, at most maxHealingCandidates of them, visiting at most
// maxHealingCombinations combinations. Each union is built once from its
// parts. When an entry has no sets, that cause cannot be repaired, so there
// is no union.
func combineLocationSets(causeSets [][][][]string) [][][]string {
	for _, sets := range causeSets {
		if len(sets) == 0 {
			return nil
		}
	}
	choice := make([]int, len(causeSets))
	sets := newLocationSetCollector()
	for visited := 0; visited < maxHealingCombinations; visited++ {
		size := 0
		for i, sets := range causeSets {
			size += len(sets[choice[i]])
		}
		union := make([][]string, 0, size)
		for i, sets := range causeSets {
			union = append(union, sets[choice[i]]...)
		}
		if !sets.add(union) {
			return sets.sets
		}

		// Advance choice like a mixed-radix counter.
		i := len(choice) - 1
		for ; i >= 0; i-- {
			choice[i]++
			if choice[i] < len(causeSets[i]) {
				break
			}
			choice[i] = 0
		}
		if i < 0 {
			return sets.sets
		}
	}
	return sets.sets
}

// locationSetCollector gathers distinct location sets, up to
// maxHealingCandidates. Each stored set holds every location once.
type locationSetCollector struct {
	sets [][][]string
	seen map[string]struct{}
}

func newLocationSetCollector() *locationSetCollector {
	return &locationSetCollector{sets: nil, seen: make(map[string]struct{})}
}

// add stores set when it is new, and reports whether the collector can take
// more sets.
func (c *locationSetCollector) add(set [][]string) bool {
	keys := make(map[string][]string, len(set))
	for _, location := range set {
		keys[locationKey(location)] = location
	}
	sortedKeys := slices.Sorted(maps.Keys(keys))
	encoded, _ := json.Marshal(sortedKeys)
	if _, ok := c.seen[string(encoded)]; !ok {
		c.seen[string(encoded)] = struct{}{}
		unique := make([][]string, 0, len(sortedKeys))
		for _, key := range sortedKeys {
			unique = append(unique, keys[key])
		}
		c.sets = append(c.sets, unique)
	}
	return len(c.sets) < maxHealingCandidates
}

// containsShortfall reports how many more items must match when e reports
// that too few items of an array matched contains. The causes of such an
// error are the items that did not match.
func containsShortfall(e *santhosh.ValidationError) (int, bool) {
	switch k := e.ErrorKind.(type) {
	case *kind.Contains:
		return 1, true
	case *kind.MinContains:
		return max(k.Want-len(k.Got), 1), true
	default:
		return 0, false
	}
}

// containsLocationSets returns location sets that each repair shortfall of
// the items that causes report as not matching: consecutive runs of that many
// items, in order. Repairing only as many items as are missing keeps the
// other items as sent and leaves room under maxContains.
func containsLocationSets(causes []*santhosh.ValidationError, shortfall int) [][][]string {
	sets := newLocationSetCollector()
	for start := 0; start+shortfall <= len(causes); start++ {
		set := make([][]string, 0, shortfall)
		for _, cause := range causes[start : start+shortfall] {
			set = append(set, cause.InstanceLocation)
		}
		if !sets.add(set) {
			break
		}
	}
	return sets.sets
}

// isAlternativesError reports whether e reports that no anyOf or oneOf
// alternative passed. Its causes are then the failures of each alternative.
func isAlternativesError(e *santhosh.ValidationError) bool {
	switch k := e.ErrorKind.(type) {
	case *kind.AnyOf:
		return true
	case *kind.OneOf:
		return k.Subschemas == nil
	default:
		return false
	}
}

// locationKey encodes a JSON value location as a map key: a JSON array of its
// segments. The root, an empty property name and segments that contain any
// character all encode differently.
func locationKey(location []string) string {
	if location == nil {
		location = []string{}
	}
	encoded, _ := json.Marshal(location)
	return string(encoded)
}

// locationTree holds a set of locations as a tree of their segments.
type locationTree struct {
	children map[string]*locationTree
	leaf     bool
}

func newLocationTree(locations [][]string) *locationTree {
	root := &locationTree{children: nil, leaf: false}
	for _, location := range locations {
		node := root
		for _, segment := range location {
			if node.children == nil {
				node.children = make(map[string]*locationTree)
			}
			child, ok := node.children[segment]
			if !ok {
				child = &locationTree{children: nil, leaf: false}
				node.children[segment] = child
			}
			node = child
		}
		node.leaf = true
	}
	return root
}

// parseJSONStringsAt returns value with each string at locations replaced by
// the JSON value it holds, and whether any string was replaced. Each location
// is parsed once. A location that does not hold a string, or whose string is
// not a single JSON value without duplicate object keys, is kept. value is not
// changed: each container on the path to a replaced string is copied once.
func parseJSONStringsAt(value any, locations [][]string) (any, bool) {
	return parseJSONStringsInTree(value, newLocationTree(locations))
}

func parseJSONStringsInTree(value any, node *locationTree) (any, bool) {
	if node.leaf {
		if parsed, ok := parseJSONString(value); ok {
			return parsed, true
		}
	}
	if len(node.children) == 0 {
		return value, false
	}

	switch container := value.(type) {
	case map[string]any:
		var copied map[string]any
		for segment, child := range node.children {
			member, ok := container[segment]
			if !ok {
				continue
			}
			replaced, changed := parseJSONStringsInTree(member, child)
			if !changed {
				continue
			}
			if copied == nil {
				copied = maps.Clone(container)
			}
			copied[segment] = replaced
		}
		if copied == nil {
			return value, false
		}
		return copied, true
	case []any:
		var copied []any
		for segment, child := range node.children {
			index, err := strconv.Atoi(segment)
			if err != nil || index < 0 || index >= len(container) || strconv.Itoa(index) != segment {
				continue
			}
			replaced, changed := parseJSONStringsInTree(container[index], child)
			if !changed {
				continue
			}
			if copied == nil {
				copied = slices.Clone(container)
			}
			copied[index] = replaced
		}
		if copied == nil {
			return value, false
		}
		return copied, true
	default:
		return value, false
	}
}

// parseJSONString returns the JSON value that the string value holds, and
// true, or false when value is not such a string.
func parseJSONString(value any) (any, bool) {
	str, ok := value.(string)
	if !ok {
		return nil, false
	}
	var parsed any
	if decodeSingleJSONValue([]byte(str), &parsed) != nil {
		return nil, false
	}
	if checkNoDuplicateJSONKeys([]byte(str)) != nil {
		return nil, false
	}
	return parsed, true
}
