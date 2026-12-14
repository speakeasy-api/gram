package gateway

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/testenv"
)

func TestLocationKeyDistinguishesLocations(t *testing.T) {
	t.Parallel()

	require.NotEqual(t, locationKey(nil), locationKey([]string{""}))
	require.NotEqual(t, locationKey([]string{"a", "b"}), locationKey([]string{"a\x00b"}))
	require.NotEqual(t, locationKey([]string{"a,b"}), locationKey([]string{"a", "b"}))
	require.Equal(t, locationKey(nil), locationKey([]string{}))
}

func TestHealingKeepsValidStringsInsideParsedValue(t *testing.T) {
	t.Parallel()

	schema := `{"properties":{"body":{"type":"object","properties":{"code":{"type":"string"},"inner":{"type":"object"}}}}}`
	input := []byte(`{"body":"{\"code\":\"123\",\"inner\":\"{}\"}"}`)
	got, err := validateAndAttemptHealing(t.Context(), testenv.NewLogger(t), input, schema)
	require.NoError(t, err)
	require.JSONEq(t, `{"body":{"code":"123","inner":{}}}`, string(got))
}

func TestHealingKeepsStringValidInChosenAlternative(t *testing.T) {
	t.Parallel()

	schema := `{"anyOf":[{"properties":{"filter":{"type":"object"},"label":{"type":"string"}}},{"properties":{"label":{"const":"green"}}}]}`
	input := []byte(`{"filter":"{}","label":"\"blue\""}`)
	got, err := validateAndAttemptHealing(t.Context(), testenv.NewLogger(t), input, schema)
	require.NoError(t, err)
	require.JSONEq(t, `{"filter":{},"label":"\"blue\""}`, string(got))
}

func TestHealingKeepsStringAtRootWhenEmptyPropertyFails(t *testing.T) {
	t.Parallel()

	// The failing location is the property with an empty name, not the root.
	schema := `{"properties":{"":{"type":"object"}}}`
	input := []byte(`{"":"{}"}`)
	got, err := validateAndAttemptHealing(t.Context(), testenv.NewLogger(t), input, schema)
	require.NoError(t, err)
	require.JSONEq(t, `{"":{}}`, string(got))
}

func TestHealingRefusesStringWithDuplicateKeys(t *testing.T) {
	t.Parallel()

	schema := `{"properties":{"body":{"type":"object"}}}`
	input := []byte(`{"body":"{\"a\":1,\"a\":2}"}`)
	got, err := validateAndAttemptHealing(t.Context(), testenv.NewLogger(t), input, schema)
	require.Error(t, err)
	require.Equal(t, string(input), string(got))
}

func TestHealingKeepsGatewayAddedFields(t *testing.T) {
	t.Parallel()

	schema := `{"type":"object","additionalProperties":false,"properties":{"body":{"type":"object"}}}`
	input := []byte(`{"body":"{\"a\":1}","gram-request-summary":"\"summary\""}`)
	got, err := validateAndAttemptHealing(t.Context(), testenv.NewLogger(t), input, schema)
	require.NoError(t, err)
	require.JSONEq(t, `{"body":{"a":1},"gram-request-summary":"\"summary\""}`, string(got))
}

func TestHealingParsesStringsInArrayItems(t *testing.T) {
	t.Parallel()

	schema := `{"properties":{"items":{"type":"array","items":{"type":"object"}},"tags":{"type":"array","items":{"type":"string"}}}}`
	input := []byte(`{"items":[{"a":1},"{\"b\":2}"],"tags":["\"x\""]}`)
	got, err := validateAndAttemptHealing(t.Context(), testenv.NewLogger(t), input, schema)
	require.NoError(t, err)
	require.JSONEq(t, `{"items":[{"a":1},{"b":2}],"tags":["\"x\""]}`, string(got))
}

func TestHealingReturnsOriginalBodyWhenNoRepairValidates(t *testing.T) {
	t.Parallel()

	schema := `{"properties":{"body":{"type":"object","required":["id"]}}}`
	input := []byte(`{"body":"{\"name\":\"x\"}"}`)
	got, err := validateAndAttemptHealing(t.Context(), testenv.NewLogger(t), input, schema)
	require.Error(t, err)
	require.Equal(t, string(input), string(got))
}

func TestHealingKeepsStringAcceptedByLaterAlternative(t *testing.T) {
	t.Parallel()

	for _, keyword := range []string{"anyOf", "oneOf"} {
		t.Run(keyword, func(t *testing.T) {
			t.Parallel()

			schema := `{"` + keyword + `":[{"required":["label"],"properties":{"label":{"const":"green"}}},{"properties":{"filter":{"type":"object"},"label":{"type":"string"}}}]}`
			input := []byte(`{"filter":"{}","label":"\"blue\""}`)
			got, err := validateAndAttemptHealing(t.Context(), testenv.NewLogger(t), input, schema)
			require.NoError(t, err)
			require.JSONEq(t, `{"filter":{},"label":"\"blue\""}`, string(got))
		})
	}
}

func TestHealingRepairsOnlyTheItemsContainsNeeds(t *testing.T) {
	t.Parallel()

	schema := `{"properties":{"tags":{"type":"array","contains":{"type":"object"},"maxContains":1}}}`
	input := []byte(`{"tags":["{}","{}"]}`)
	got, err := validateAndAttemptHealing(t.Context(), testenv.NewLogger(t), input, schema)
	require.NoError(t, err)
	require.JSONEq(t, `{"tags":[{},"{}"]}`, string(got))

	schema = `{"properties":{"tags":{"type":"array","contains":{"type":"object"},"minContains":2,"maxContains":2}}}`
	input = []byte(`{"tags":["{}","{}","{}"]}`)
	got, err = validateAndAttemptHealing(t.Context(), testenv.NewLogger(t), input, schema)
	require.NoError(t, err)
	require.JSONEq(t, `{"tags":[{},{},"{}"]}`, string(got))
}

func TestParseJSONStringsAtParsesEachLocationOnce(t *testing.T) {
	t.Parallel()

	value := map[string]any{"a": `"1"`, "b": "keep"}
	got, changed := parseJSONStringsAt(value, [][]string{{"a"}, {"a"}})
	require.True(t, changed)
	require.Equal(t, map[string]any{"a": "1", "b": "keep"}, got)
	require.Equal(t, `"1"`, value["a"], "the input value is not changed")
}

func TestHealingConsidersDistinctAlternativesBeyondRepeatedOnes(t *testing.T) {
	t.Parallel()

	alternatives := ""
	for range maxHealingCandidates + 2 {
		alternatives += `{"properties":{"a":{"const":1}}},`
	}
	schema := `{"anyOf":[` + alternatives + `{"properties":{"b":{"type":"object"}}}]}`
	input := []byte(`{"a":"x","b":"{}"}`)
	got, err := validateAndAttemptHealing(t.Context(), testenv.NewLogger(t), input, schema)
	require.NoError(t, err)
	require.JSONEq(t, `{"a":"x","b":{}}`, string(got))
}

func TestHealingDropsRepairsOfRejectedAlternativeKeepingSharedOnes(t *testing.T) {
	t.Parallel()

	for _, keyword := range []string{"anyOf", "oneOf"} {
		t.Run(keyword, func(t *testing.T) {
			t.Parallel()

			schema := `{"required":["shared"],"properties":{"shared":{"type":"object"}},"` + keyword + `":[{"properties":{"first":{"const":2}}},{"properties":{"second":{"type":"object"}}}]}`
			input := []byte(`{"shared":"{}","first":"1","second":"{}"}`)
			got, err := validateAndAttemptHealing(t.Context(), testenv.NewLogger(t), input, schema)
			require.NoError(t, err)
			require.JSONEq(t, `{"shared":{},"first":"1","second":{}}`, string(got))
		})
	}
}

func TestHealingRepairsContainsShortfallInOneRound(t *testing.T) {
	t.Parallel()

	schema := `{"type":"array","contains":{"type":"object"},"minContains":5,"maxContains":5}`
	input := []byte(`["{}","{}","{}","{}","{}","{}"]`)
	got, err := validateAndAttemptHealing(t.Context(), testenv.NewLogger(t), input, schema)
	require.NoError(t, err)
	require.JSONEq(t, `[{},{},{},{},{},"{}"]`, string(got))
}

func TestHealingRefusesUnrepairableContainsNextToOtherFailures(t *testing.T) {
	t.Parallel()

	// Only two items can match, so minContains cannot be met by repairs.
	schema := `{"properties":{"tags":{"type":"array","contains":{"type":"object"},"minContains":5},"body":{"type":"object"}}}`
	input := []byte(`{"tags":["{}","{}"],"body":"{}"}`)
	got, err := validateAndAttemptHealing(t.Context(), testenv.NewLogger(t), input, schema)
	require.Error(t, err)
	require.Equal(t, string(input), string(got))

	require.Nil(t, combineLocationSets([][][][]string{{{{"a"}}}, {}}))
}
