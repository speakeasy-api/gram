package jsonyaml_test

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/scanners/jsonyaml"
)

func TestReformat_DecodesEscapes(t *testing.T) {
	t.Parallel()
	out := jsonyaml.Reformat(`{"b":"line one\nline \"two\"","a":1}`)
	require.Equal(t, "b: |-\n  line one\n  line \"two\"\na: 1\n", out)
}

func TestReformat_LeavesNonJSONAlone(t *testing.T) {
	t.Parallel()
	for _, in := range []string{"", "plain text", `{"open": `, "api_key: abc"} {
		require.Equal(t, in, jsonyaml.Reformat(in))
	}
}

func TestReformat_KeepsTrailingText(t *testing.T) {
	t.Parallel()
	require.Equal(t, "a: 1\n then prose", jsonyaml.Reformat(`{"a":1} then prose`))
}

func TestRemapSpan(t *testing.T) {
	t.Parallel()
	source := `{"x":"tok","y":"a\nb tok"}`
	scanned := jsonyaml.Reformat(source)

	second := len(scanned) - len("tok\n")
	start, end, ok := jsonyaml.RemapSpan(source, scanned, "tok", second)
	require.True(t, ok)
	require.Equal(t, "tok", source[start:end])
	require.Equal(t, len(source)-len(`tok"}`), start, "maps the second occurrence to the second occurrence")

	_, _, ok = jsonyaml.RemapSpan(source, scanned, "a\nb", 0)
	require.False(t, ok, "a match spanning a JSON escape has no span in the source")

	_, _, ok = jsonyaml.RemapSpan(source, scanned, "", 0)
	require.False(t, ok)
}

// An escaped copy of a value does not stop its intact copy from mapping.
func TestRemapSpan_IntactCopyBesideEscapedCopy(t *testing.T) {
	t.Parallel()
	source := `{"a":"Kc1\u0048d9","b":"Kc1Hd9"}`
	scanned := jsonyaml.Reformat(source)
	require.Equal(t, "a: Kc1Hd9\nb: Kc1Hd9\n", scanned)

	start, end, ok := jsonyaml.RemapSpan(source, scanned, "Kc1Hd9", strings.LastIndex(scanned, "Kc1Hd9"))
	require.True(t, ok)
	require.Equal(t, strings.LastIndex(source, "Kc1Hd9"), start)
	require.Equal(t, "Kc1Hd9", source[start:end])

	_, _, ok = jsonyaml.RemapSpan(source, scanned, "Kc1Hd9", strings.Index(scanned, "Kc1Hd9"))
	require.False(t, ok, "the escaped copy has no span in the source")
}

// Deeply nested compact JSON grows past the output budget as block YAML, so
// Reformat keeps the source text.
func TestReformat_KeepsSourceOverBudget(t *testing.T) {
	t.Parallel()
	in := strings.Repeat(`{"a":`, 1500) + "1" + strings.Repeat("}", 1500)
	require.Equal(t, in, jsonyaml.Reformat(in))
}
