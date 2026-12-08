package jsonyaml

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// Findings of one document share one parse of the source, even when every
// match has an escaped copy.
func TestRemapper_ParsesSourceOnce(t *testing.T) {
	t.Parallel()
	source := `{"a":"Kc1\u0048d9","b":"Kc1Hd9","c":"Zq8\u004cr2","d":"Zq8Lr2"}`
	scanned := Reformat(source)
	r := NewRemapper(source, scanned)
	for range 3 {
		for _, m := range []string{"Kc1Hd9", "Zq8Lr2"} {
			start, end, ok := r.Span(m, strings.LastIndex(scanned, m))
			require.True(t, ok)
			require.Equal(t, m, source[start:end])
			_, _, ok = r.Span(m, strings.Index(scanned, m))
			require.False(t, ok)
		}
	}
	require.Equal(t, 1, r.walks)
}
