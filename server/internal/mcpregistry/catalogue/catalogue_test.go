package catalogue_test

import (
	"fmt"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/mcpregistry"
	"github.com/speakeasy-api/gram/server/internal/mcpregistry/catalogue"
)

const (
	plainEntry   = `{"published":true,"defaultVersion":"1.0.0"}`
	plainVersion = `{"server":{"name":"example.test/mcp","description":"Example","version":"1.0.0","remotes":[{"type":"streamable-http","url":"https://mcp.example.test/mcp"}]}}`
	svgIcon      = `<?xml version="1.0"?><svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 1 1"></svg>`
)

// TestEmbeddedCatalogueIsValid is the CI gate for authored entries.
func TestEmbeddedCatalogueIsValid(t *testing.T) {
	t.Parallel()
	entries, err := catalogue.Load()
	require.NoError(t, err)
	require.NotEmpty(t, entries)
	v, err := mcpregistry.LoadValidator()
	require.NoError(t, err)
	require.Empty(t, catalogue.Validate(entries, v))
	require.Len(t, catalogue.Version(), 12)
}

func manySecrets(n int) string {
	slots := make([]string, 0, n)
	for i := range n {
		slots = append(slots, fmt.Sprintf(`{"key":"s%d","description":"x","required":false,"kind":"oauth_client","issuer":"x"}`, i))
	}
	return strings.Join(slots, ",")
}

func TestLoadFSReadsAnEntry(t *testing.T) {
	t.Parallel()
	entries, err := catalogue.LoadFS(fstest.MapFS{
		"example.test/mcp/entry.json":          {Data: []byte(`{"published":false,"defaultVersion":"2.0.0","secrets":[{"key":"oauth_client","description":"OAuth app from the vendor console.","required":true,"kind":"oauth_client","issuer":"example_Vendor-prod"}]}`)},
		"example.test/mcp/versions/1.0.0.json": {Data: []byte(plainVersion)},
		"example.test/mcp/versions/2.0.0.json": {Data: []byte(`{"server":{"name":"example.test/mcp","description":"Example","version":"2.0.0","remotes":[{"type":"streamable-http","url":"https://mcp.example.test/v2"}]}}`)},
		"example.test/mcp/icon.svg":            {Data: []byte(svgIcon)},
		"example.test/mcp/icon-dark.svg":       {Data: []byte(svgIcon)},
	})
	require.NoError(t, err)
	require.Len(t, entries, 1)
	e := entries[0]
	require.Equal(t, "example.test/mcp", e.Name)
	require.False(t, e.Published)
	require.Equal(t, "2.0.0", e.DefaultVersion)
	require.Len(t, e.Versions, 2)
	require.Contains(t, string(e.Default()), "/v2")
	require.Equal(t, []catalogue.SecretSlot{{Key: "oauth_client", Description: "OAuth app from the vendor console.", Required: true, Kind: "oauth_client", Issuer: "example_Vendor-prod"}}, e.Secrets)
	require.NotNil(t, e.Icons.Light)
	require.NotNil(t, e.Icons.Dark)
}

func TestLoadFSRejectsMistakes(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		files fstest.MapFS
		want  string
	}{
		"missing published": {
			files: fstest.MapFS{
				"example.test/mcp/entry.json":          {Data: []byte(`{"defaultVersion":"1.0.0"}`)},
				"example.test/mcp/versions/1.0.0.json": {Data: []byte(plainVersion)},
			},
			want: "published is required",
		},
		"unknown entry field": {
			files: fstest.MapFS{
				"example.test/mcp/entry.json":          {Data: []byte(`{"published":true,"defaultVersion":"1.0.0","title":"x"}`)},
				"example.test/mcp/versions/1.0.0.json": {Data: []byte(plainVersion)},
			},
			want: "unknown field",
		},
		"default version missing": {
			files: fstest.MapFS{
				"example.test/mcp/entry.json":          {Data: []byte(`{"published":true,"defaultVersion":"9.9.9"}`)},
				"example.test/mcp/versions/1.0.0.json": {Data: []byte(plainVersion)},
			},
			want: `defaultVersion "9.9.9"`,
		},
		"no versions": {
			files: fstest.MapFS{
				"example.test/mcp/entry.json": {Data: []byte(plainEntry)},
			},
			want: "has no versions",
		},
		"name does not match directory": {
			files: fstest.MapFS{
				"example.test/other/entry.json":          {Data: []byte(plainEntry)},
				"example.test/other/versions/1.0.0.json": {Data: []byte(plainVersion)},
			},
			want: "must match the entry directory",
		},
		"version does not match file name": {
			files: fstest.MapFS{
				"example.test/mcp/entry.json":          {Data: []byte(`{"published":true,"defaultVersion":"1.0.1"}`)},
				"example.test/mcp/versions/1.0.1.json": {Data: []byte(plainVersion)},
			},
			want: "must match the file name",
		},
		"unexpected file": {
			files: fstest.MapFS{
				"example.test/mcp/entry.json":          {Data: []byte(plainEntry)},
				"example.test/mcp/versions/1.0.0.json": {Data: []byte(plainVersion)},
				"example.test/mcp/notes.md":            {Data: []byte("hi")},
			},
			want: "unexpected file",
		},
		"file outside an entry": {
			files: fstest.MapFS{
				"example.test/stray.json": {Data: []byte("{}")},
			},
			want: "not inside an entry directory",
		},
		"nested entry": {
			files: fstest.MapFS{
				"example.test/mcp/entry.json":                {Data: []byte(plainEntry)},
				"example.test/mcp/versions/1.0.0.json":       {Data: []byte(plainVersion)},
				"example.test/mcp/inner/entry.json":          {Data: []byte(plainEntry)},
				"example.test/mcp/inner/versions/1.0.0.json": {Data: []byte(plainVersion)},
			},
			want: "nested inside entry",
		},
		"bad secret key": {
			files: fstest.MapFS{
				"example.test/mcp/entry.json":          {Data: []byte(`{"published":true,"defaultVersion":"1.0.0","secrets":[{"key":"Client-Secret","description":"x","required":true,"kind":"oauth_client","issuer":"x"}]}`)},
				"example.test/mcp/versions/1.0.0.json": {Data: []byte(plainVersion)},
			},
			want: "secrets[0].key must match",
		},
		"too many secrets": {
			files: fstest.MapFS{
				"example.test/mcp/entry.json":          {Data: []byte(`{"published":true,"defaultVersion":"1.0.0","secrets":[` + manySecrets(21) + `]}`)},
				"example.test/mcp/versions/1.0.0.json": {Data: []byte(plainVersion)},
			},
			want: "at most 20 secrets",
		},
		"duplicate secret key": {
			files: fstest.MapFS{
				"example.test/mcp/entry.json":          {Data: []byte(`{"published":true,"defaultVersion":"1.0.0","secrets":[{"key":"a","description":"x","required":true,"kind":"oauth_client","issuer":"x"},{"key":"a","description":"y","required":false,"kind":"oauth_client","issuer":"x"}]}`)},
				"example.test/mcp/versions/1.0.0.json": {Data: []byte(plainVersion)},
			},
			want: "declared twice",
		},
		"secret without kind": {
			files: fstest.MapFS{
				"example.test/mcp/entry.json":          {Data: []byte(`{"published":true,"defaultVersion":"1.0.0","secrets":[{"key":"a","description":"x","required":true}]}`)},
				"example.test/mcp/versions/1.0.0.json": {Data: []byte(plainVersion)},
			},
			want: "secrets[0].kind",
		},
		"value secret not supported yet": {
			files: fstest.MapFS{
				"example.test/mcp/entry.json":          {Data: []byte(`{"published":true,"defaultVersion":"1.0.0","secrets":[{"key":"a","description":"x","required":true,"kind":"value"}]}`)},
				"example.test/mcp/versions/1.0.0.json": {Data: []byte(plainVersion)},
			},
			want: "not supported yet",
		},
		"oauth client secret without issuer": {
			files: fstest.MapFS{
				"example.test/mcp/entry.json":          {Data: []byte(`{"published":true,"defaultVersion":"1.0.0","secrets":[{"key":"a","description":"x","required":true,"kind":"oauth_client"}]}`)},
				"example.test/mcp/versions/1.0.0.json": {Data: []byte(plainVersion)},
			},
			want: "secrets[0].issuer",
		},
		"oauth client secret with a bad issuer slug": {
			files: fstest.MapFS{
				"example.test/mcp/entry.json":          {Data: []byte(`{"published":true,"defaultVersion":"1.0.0","secrets":[{"key":"a","description":"x","required":true,"kind":"oauth_client","issuer":"Not A Slug"}]}`)},
				"example.test/mcp/versions/1.0.0.json": {Data: []byte(plainVersion)},
			},
			want: "secrets[0].issuer",
		},
		"icon is not svg": {
			files: fstest.MapFS{
				"example.test/mcp/entry.json":          {Data: []byte(plainEntry)},
				"example.test/mcp/versions/1.0.0.json": {Data: []byte(plainVersion)},
				"example.test/mcp/icon.svg":            {Data: []byte(`<html></html>`)},
			},
			want: "root element must be svg",
		},
		"icon with unclosed root": {
			files: fstest.MapFS{
				"example.test/mcp/entry.json":          {Data: []byte(plainEntry)},
				"example.test/mcp/versions/1.0.0.json": {Data: []byte(plainVersion)},
				"example.test/mcp/icon.svg":            {Data: []byte(`<svg xmlns="http://www.w3.org/2000/svg"><g></g>`)},
			},
			want: "not a well-formed SVG document",
		},
		"dark icon with two roots": {
			files: fstest.MapFS{
				"example.test/mcp/entry.json":          {Data: []byte(plainEntry)},
				"example.test/mcp/versions/1.0.0.json": {Data: []byte(plainVersion)},
				"example.test/mcp/icon-dark.svg":       {Data: []byte(svgIcon + `<svg xmlns="http://www.w3.org/2000/svg"></svg>`)},
			},
			want: "exactly one root element",
		},
		"icon with mismatched tags": {
			files: fstest.MapFS{
				"example.test/mcp/entry.json":          {Data: []byte(plainEntry)},
				"example.test/mcp/versions/1.0.0.json": {Data: []byte(plainVersion)},
				"example.test/mcp/icon.svg":            {Data: []byte(`<svg xmlns="http://www.w3.org/2000/svg"><g></path></svg>`)},
			},
			want: "not a well-formed SVG document",
		},
		"icon with declaration after root": {
			files: fstest.MapFS{
				"example.test/mcp/entry.json":          {Data: []byte(plainEntry)},
				"example.test/mcp/versions/1.0.0.json": {Data: []byte(plainVersion)},
				"example.test/mcp/icon.svg":            {Data: []byte(`<svg xmlns="http://www.w3.org/2000/svg"></svg><?xml version="1.0"?>`)},
			},
			want: "only have an XML declaration before the svg element",
		},
		"icon svg in a foreign namespace": {
			files: fstest.MapFS{
				"example.test/mcp/entry.json":          {Data: []byte(plainEntry)},
				"example.test/mcp/versions/1.0.0.json": {Data: []byte(plainVersion)},
				"example.test/mcp/icon.svg":            {Data: []byte(`<svg xmlns="https://example.test/not-svg"></svg>`)},
			},
			want: "must be in the http://www.w3.org/2000/svg namespace",
		},
		"icon with doctype": {
			files: fstest.MapFS{
				"example.test/mcp/entry.json":          {Data: []byte(plainEntry)},
				"example.test/mcp/versions/1.0.0.json": {Data: []byte(plainVersion)},
				"example.test/mcp/icon.svg":            {Data: []byte(`<!DOCTYPE svg [<!ENTITY x "y">]><svg xmlns="http://www.w3.org/2000/svg"></svg>`)},
			},
			want: "must not contain a DOCTYPE",
		},
		"icon with script":            unsafeIcon(`<script>alert(1)</script>`),
		"icon with event handler":     unsafeIcon(`<rect width="1" height="1" onclick="alert(1)"/>`),
		"icon with foreignObject":     unsafeIcon(`<foreignObject><div xmlns="http://www.w3.org/1999/xhtml">x</div></foreignObject>`),
		"icon with external href":     unsafeIcon(`<use href="https://evil.example.test/x.svg#a"/>`),
		"icon with xlink href":        unsafeIcon(`<a xmlns:xlink="http://www.w3.org/1999/xlink" xlink:href="javascript:alert(1)"><rect width="1" height="1"/></a>`),
		"icon with external url fill": unsafeIcon(`<rect width="1" height="1" fill="url(https://evil.example.test/p.svg#g)"/>`),
		"icon with style import":      unsafeIcon(`<style>@import url(https://evil.example.test/x.css);</style>`),
		"icon with image":             unsafeIcon(`<image href="https://evil.example.test/x.png" width="1" height="1"/>`),
		"name only in a case-variant key": {
			files: fstest.MapFS{
				"example.test/mcp/entry.json":          {Data: []byte(plainEntry)},
				"example.test/mcp/versions/1.0.0.json": {Data: []byte(`{"server":{"name":"example.test/other","Name":"example.test/mcp","description":"Example","version":"1.0.0","remotes":[{"type":"streamable-http","url":"https://mcp.example.test/mcp"}]}}`)},
			},
			want: `server.name "example.test/other" must match the entry directory`,
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, err := catalogue.LoadFS(tc.files)
			require.ErrorContains(t, err, tc.want)
		})
	}
}

// unsafeIcon is an otherwise valid entry whose icon contains body.
func unsafeIcon(body string) struct {
	files fstest.MapFS
	want  string
} {
	return struct {
		files fstest.MapFS
		want  string
	}{
		files: fstest.MapFS{
			"example.test/mcp/entry.json":          {Data: []byte(plainEntry)},
			"example.test/mcp/versions/1.0.0.json": {Data: []byte(plainVersion)},
			"example.test/mcp/icon.svg":            {Data: []byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 1 1">` + body + `</svg>`)},
		},
		want: "icon must be a static SVG",
	}
}

func TestLoadFSAcceptsAStaticIcon(t *testing.T) {
	t.Parallel()
	icon := `<?xml version="1.0" encoding="UTF-8"?>
<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" width="24" height="24">
  <title>Example</title>
  <defs><clipPath id="c"><rect width="24" height="24" rx="4"/></clipPath></defs>
  <g clip-path="url(#c)" fill="#1A2B3C">
    <path d="M2 2h20v20H2z" fill-rule="evenodd"/>
    <circle cx="12" cy="12" r="5" fill="currentColor" stroke="#fff" stroke-width="1.5"/>
  </g>
</svg>`
	entries, err := catalogue.LoadFS(fstest.MapFS{
		"example.test/mcp/entry.json":          {Data: []byte(plainEntry)},
		"example.test/mcp/versions/1.0.0.json": {Data: []byte(plainVersion)},
		"example.test/mcp/icon.svg":            {Data: []byte(icon)},
	})
	require.NoError(t, err)
	require.Len(t, entries, 1)
}

func TestValidateAppliesContractAndOktaUniqueness(t *testing.T) {
	t.Parallel()
	v, err := mcpregistry.LoadValidator()
	require.NoError(t, err)

	entries, err := catalogue.LoadFS(fstest.MapFS{
		"example.test/a/entry.json":          {Data: []byte(plainEntry)},
		"example.test/a/versions/1.0.0.json": {Data: []byte(`{"server":{"name":"example.test/a","description":"A","version":"1.0.0","remotes":[{"type":"streamable-http","url":"https://a.example.test/mcp"}]},"_meta":{"com.speakeasy.ai/okta":{"oinNames":["shared"]}}}`)},
		"example.test/b/entry.json":          {Data: []byte(plainEntry)},
		"example.test/b/versions/1.0.0.json": {Data: []byte(`{"server":{"name":"example.test/b","description":"B","version":"1.0.0","remotes":[{"type":"streamable-http","url":"https://b.example.test/mcp"}]},"_meta":{"com.speakeasy.ai/okta":{"oinNames":["shared"]}}}`)},
		"example.test/c/entry.json":          {Data: []byte(plainEntry)},
		"example.test/c/versions/1.0.0.json": {Data: []byte(`{"server":{"name":"example.test/c","version":"1.0.0"}}`)},
	})
	require.NoError(t, err)
	errs := catalogue.Validate(entries, v)
	require.NotEmpty(t, errs)
	var joined string
	for _, err := range errs {
		joined += err.Error() + "\n"
	}
	require.Contains(t, joined, `example.test/b: Okta OIN name "shared" is already claimed by example.test/a`)
	require.Contains(t, joined, "example.test/c@1.0.0")
}

func TestValidateAppliesAuthoringRules(t *testing.T) {
	t.Parallel()
	v, err := mcpregistry.LoadValidator()
	require.NoError(t, err)
	// Each case is a historical 0.9.0 next to a valid default, so the rules
	// must apply to every version, not only the default.
	cases := map[string]struct {
		record string
		want   string
	}{
		"remotes omitted":                           {`{"server":{"name":"example.test/mcp","description":"Example","version":"0.9.0"}}`, "server.remotes must include an https:// streamable-http endpoint"},
		"remotes empty":                             {`{"server":{"name":"example.test/mcp","description":"Example","version":"0.9.0","remotes":[]}}`, "server.remotes must include an https:// streamable-http endpoint"},
		"remotes in a case-variant key":             {`{"server":{"name":"example.test/mcp","description":"Example","version":"0.9.0","Remotes":[{"type":"streamable-http","url":"https://mcp.example.test/mcp"}]}}`, "server.remotes must include an https:// streamable-http endpoint"},
		"case-variant remotes beside valid remotes": {`{"server":{"name":"example.test/mcp","description":"Example","version":"0.9.0","remotes":[{"type":"streamable-http","url":"https://mcp.example.test/mcp"}],"Remotes":{}}}`, "server.Remotes differs from server.remotes only in case"},
		"case-variant remote url":                   {`{"server":{"name":"example.test/mcp","description":"Example","version":"0.9.0","remotes":[{"type":"streamable-http","url":"https://mcp.example.test/mcp","URL":"https://other.example.test/mcp"}]}}`, "server.remotes[0].URL differs from server.remotes[0].url only in case"},
		"case-variant icon src":                     {`{"server":{"name":"example.test/mcp","description":"Example","version":"0.9.0","icons":[{"src":"https://mcp.example.test/icon.svg","Src":5}],"remotes":[{"type":"streamable-http","url":"https://mcp.example.test/mcp"}]}}`, "native catalogue read: decode native registry record"},
		"case-variant catalog metadata":             {`{"server":{"name":"example.test/mcp","description":"Example","version":"0.9.0","remotes":[{"type":"streamable-http","url":"https://mcp.example.test/mcp"}]},"_meta":{"com.speakeasy.ai/catalog":{"supportsCimd":true,"SupportsCimd":"yes"}}}`, "native catalogue read: decode native registry record"},
		"only an sse remote":                        {`{"server":{"name":"example.test/mcp","description":"Example","version":"0.9.0","remotes":[{"type":"sse","url":"https://mcp.example.test/sse"}]}}`, "server.remotes must include an https:// streamable-http endpoint"},
		"only a plain http remote":                  {`{"server":{"name":"example.test/mcp","description":"Example","version":"0.9.0","remotes":[{"type":"streamable-http","url":"http://mcp.example.test/mcp"}]}}`, "server.remotes must include an https:// streamable-http endpoint"},
		"publication metadata":                      {`{"server":{"name":"example.test/mcp","description":"Example","version":"0.9.0","remotes":[{"type":"streamable-http","url":"https://mcp.example.test/mcp"}]},"_meta":{"com.speakeasy.ai/registry":{"publishedAt":"2026-01-01T00:00:00Z"}}}`, "_meta.com.speakeasy.ai/registry is managed by the server"},
		"backend-owned icon metadata":               {`{"server":{"name":"example.test/mcp","description":"Example","version":"0.9.0","remotes":[{"type":"streamable-http","url":"https://mcp.example.test/mcp"}]},"_meta":{"com.speakeasy.ai/icons":{}}}`, "_meta.com.speakeasy.ai/icons is managed by the server"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			entries, err := catalogue.LoadFS(fstest.MapFS{
				"example.test/mcp/entry.json":          {Data: []byte(plainEntry)},
				"example.test/mcp/versions/1.0.0.json": {Data: []byte(plainVersion)},
				"example.test/mcp/versions/0.9.0.json": {Data: []byte(tc.record)},
			})
			require.NoError(t, err)
			var joined string
			for _, err := range catalogue.Validate(entries, v) {
				joined += err.Error() + "\n"
			}
			require.Contains(t, joined, "example.test/mcp@0.9.0: "+tc.want)
		})
	}

	// One valid remote and no backend-owned metadata passes.
	entries, err := catalogue.LoadFS(fstest.MapFS{
		"example.test/mcp/entry.json":          {Data: []byte(plainEntry)},
		"example.test/mcp/versions/1.0.0.json": {Data: []byte(plainVersion)},
	})
	require.NoError(t, err)
	require.Empty(t, catalogue.Validate(entries, v))
}
