package skilltree_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/skills/skilltree"
)

func TestIsText(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name        string
		contentType string
		content     []byte
		want        bool
	}{
		{name: "markdown", contentType: "text/markdown; charset=utf-8", content: []byte("# hi"), want: true},
		{name: "yaml", contentType: "application/yaml", content: []byte("a: 1"), want: true},
		{name: "json", contentType: "application/json", content: []byte("{}"), want: true},
		{name: "png", contentType: "image/png", content: []byte{0x89, 'P', 'N', 'G'}, want: false},
		{name: "text type with invalid utf-8", contentType: "text/plain", content: []byte{0xff, 0xfe}, want: false},
		{name: "json structured suffix", contentType: "application/ld+json", content: []byte("{}"), want: true},
		{name: "xml structured suffix", contentType: "application/atom+xml", content: []byte("<feed/>"), want: true},
		{name: "malformed parameters", contentType: "application/json; charset", content: []byte("{}"), want: true},
		{name: "octet stream", contentType: "application/octet-stream", content: []byte("abc"), want: false},
		{name: "yaml structured suffix with parameters", contentType: "application/vnd.example+yaml; charset=utf-8", content: []byte("a: 1"), want: true},
		{name: "python", contentType: "application/x-python", content: []byte("print(1)\n"), want: true},
		{name: "sql with utf-8 charset", contentType: "application/sql; charset=UTF-8", content: []byte("SELECT 'é';"), want: true},
		{name: "sql without charset", contentType: "application/sql", content: []byte("SELECT 1;"), want: true},
		{name: "sql in another charset", contentType: "application/sql; charset=iso-8859-1", content: []byte("SELECT 1;"), want: false},
		{name: "sql with invalid utf-8", contentType: "application/sql", content: []byte{0xff, 0xfe}, want: false},
		{name: "python as bom-less utf-16le", contentType: "application/x-python", content: []byte("p\x00r\x00i\x00n\x00t\x00"), want: false},
		{name: "text with a nul byte", contentType: "text/plain", content: []byte("a\x00b"), want: false},
		{name: "sql declared us-ascii", contentType: "application/sql; charset=us-ascii", content: []byte("SELECT 1;"), want: true},
		{name: "sql declared us-ascii with non-ascii utf-8", contentType: "application/sql; charset=US-ASCII", content: []byte("SELECT 'é';"), want: false},
		{name: "sql as bom-less utf-16le", contentType: "application/sql", content: []byte("S\x00E\x00L\x00E\x00C\x00T\x00 \x001\x00;\x00"), want: false},
		{name: "sql as bom-less utf-16be with utf-8 charset", contentType: "application/sql; charset=utf-8", content: []byte("\x00S\x00E\x00L\x00E\x00C\x00T"), want: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, tc.want, skilltree.IsText(tc.contentType, tc.content))
		})
	}
}
