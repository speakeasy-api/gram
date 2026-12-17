package main

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	setupguides "github.com/speakeasy-api/mcp-setup-docs/go"
	"github.com/stretchr/testify/require"
)

var now = time.Date(2026, 12, 10, 7, 0, 0, 0, time.UTC)

const atlassianMeta = `slug: atlassian
title: Atlassian Rovo
speakeasy_add_server: auto
credential_setup:
  options:
    - id: oauth-dcr
      kind: oauth
      client_registration: dynamic
remotes:
  - id: rovo
    url: https://mcp.atlassian.com/v2/mcp
    provenance:
      - source: provider-documentation
        locator: https://support.atlassian.com/start/
        name: Get started
        observed_at: "2026-09-01T00:00:00Z"
provenance:
  - source: provider-documentation
    locator: https://support.atlassian.com/start/
    name: Get started
    observed_at: "2026-11-30T00:00:00Z"
  - source: provider-documentation
    locator: https://support.atlassian.com/auth/
    name: Auth
    observed_at: "2026-11-30T00:00:00Z"
  - source: endpoint-observation
    locator: https://mcp.atlassian.com/v2/mcp
    observed_at: "2025-01-01T00:00:00Z"
`

func readEntry(name string, published bool, record json.RawMessage) (catalogueEntry, error) {
	return readEntryWithIcons(name, published, record, nil, nil)
}

func TestDefaultIcon(t *testing.T) {
	t.Parallel()
	asset := []byte("asset")
	for _, tc := range []struct {
		icons string
		svg   []byte
		png   []byte
		want  bool
	}{
		{`[]`, nil, asset, true},
		{`[{"src":" "}]`, nil, asset, false},
		{`[{"src":"https://example.com/dark.png","theme":"dark"}]`, nil, nil, false},
		{`[{"src":"https://example.com/dark.png","theme":"dark"}]`, asset, nil, true},
		{`[{"src":"https://example.com/light.png","theme":"light"}]`, nil, nil, true},
	} {
		record := json.RawMessage(`{"server":{"icons":` + tc.icons + `}}`)
		e, err := readEntryWithIcons("com.example/mcp", true, record, tc.svg, tc.png)
		require.NoError(t, err)
		require.Equal(t, tc.want, e.HasIcon, tc.icons)
	}
}

func TestIconFindings(t *testing.T) {
	t.Parallel()
	remote, err := readEntry("com.example/remote", true, []byte(`{"server":{"icons":[{"src":"https://example.com/icon.png"}]}}`))
	require.NoError(t, err)
	missing, err := readEntry("com.example/mcp", true, []byte(`{"server":{"title":"Example","icons":[{"src":" "}]}}`))
	require.NoError(t, err)
	findings := iconFindings([]catalogueEntry{remote, missing, {Name: "com.example/hidden"}})
	require.Len(t, findings, 1)
	require.Equal(t, "coverage:icon:com.example/mcp", findings[0].Key())
	require.Contains(t, findings[0].Body, missing.treeURL())
}

func TestLoadGuides(t *testing.T) {
	t.Parallel()
	fsys := fstest.MapFS{
		"atlassian/meta.yaml":  {Data: []byte(atlassianMeta)},
		"draft-only/README.md": {Data: []byte("no meta yet")},
		"untitled/meta.yaml":   {Data: []byte("remotes: []\n")},
	}
	guides, err := loadGuides(fsys)
	require.NoError(t, err)
	require.Len(t, guides, 2)
	require.Equal(t, "atlassian", guides[0].Slug)
	require.True(t, guides[0].dynamicRegistration())
	require.Equal(t, "untitled", guides[1].Slug, "the directory name stands in for a missing slug")

	// A source listed twice keeps its oldest observation.
	sources := guides[0].docSources()
	require.Len(t, sources, 2)
	require.Equal(t, "2026-09-01T00:00:00Z", sources[0].ObservedAt)

	_, err = loadGuides(fstest.MapFS{"bad/meta.yaml": {Data: []byte("remotes: [")}})
	require.ErrorContains(t, err, "parse guide bad")

	// No guides at all, including a checkout root passed instead of its
	// guides directory, is an input error, not "everything is uncovered".
	for _, fsys := range []fstest.MapFS{
		{},
		{"guides/example/meta.yaml": {Data: []byte(atlassianMeta)}},
	} {
		_, err := loadGuides(fsys)
		require.ErrorContains(t, err, "<slug>/meta.yaml")
	}
}

func TestRevalidation(t *testing.T) {
	t.Parallel()
	guides, err := loadGuides(fstest.MapFS{"atlassian/meta.yaml": {Data: []byte(atlassianMeta)}})
	require.NoError(t, err)

	got := revalidationFindings(guides, now, 90*24*time.Hour)
	require.Len(t, got, 1)
	f := got[0]
	require.Equal(t, "revalidation:guide:atlassian", f.Key())
	require.Contains(t, f.Body, "last checked on 2026-09-01, 100 days ago")
	require.Contains(t, f.Body, "[Get started](https://support.atlassian.com/start/)")
	require.NotContains(t, f.Body, "/auth/", "recent sources are not listed")

	require.Empty(t, revalidationFindings(guides, now, 101*24*time.Hour))
}

func testGuide(slug, addServer, registration string, remotes ...guideRemote) guide {
	g := guide{Slug: slug, Title: slug, AddServer: addServer, Remotes: remotes}
	if registration != "" {
		g.CredentialSetup.Options = []guideOption{{ID: "oauth", Kind: "oauth", ClientRegistration: registration}}
	}
	return g
}

func remote(u string) guideRemote { return guideRemote{URL: u} }

func TestPairing(t *testing.T) {
	t.Parallel()
	entries := []catalogueEntry{
		{Name: "com.example/mcp", Published: true, URLs: []string{"https://mcp.example.com/v2/mcp"}},
		{Name: "com.speakeasy/a", Published: true, URLs: []string{"https://catalog.speakeasy.com/a/mcp"}},
		{Name: "com.speakeasy/b", Published: true, URLs: []string{"https://catalog.speakeasy.com/b/mcp"}},
		{Name: "com.regional/mcp", Published: true, URLs: []string{"https://mcp.eu.regional.io/mcp"}},
	}
	guides := []guide{
		// Same host, old path, no alias: not established as the same server.
		testGuide("example", "", "", remote("https://mcp.example.com/v1/mcp")),
		// A shared host only pairs on the exact URL.
		testGuide("m365", "custom-remote", "", remote("https://catalog.speakeasy.com/m365/mcp")),
		testGuide("b", "", "", remote("https://catalog.speakeasy.com/b/mcp/")),
		// Regional endpoints pair even though they are tenanted.
		testGuide("regional", "", "", guideRemote{URL: "https://mcp.eu.regional.io/mcp", Tenanted: true}),
	}
	p := pair(guides, entries)
	require.Empty(t, p.guidesByEntry["com.example/mcp"])
	require.Empty(t, p.guidesByEntry["com.speakeasy/a"])
	require.Equal(t, []string{"b"}, slugs(p.guidesByEntry["com.speakeasy/b"]))
	require.Equal(t, []string{"regional"}, slugs(p.guidesByEntry["com.regional/mcp"]))
	require.Empty(t, p.entriesBySlug["m365"])
}

func slugs(gs []guide) []string {
	var out []string
	for _, g := range gs {
		out = append(out, g.Slug)
	}
	return out
}

func TestDrift(t *testing.T) {
	t.Parallel()
	entries := []catalogueEntry{
		{Name: "com.moved/mcp", Title: "Moved", Published: true, URLs: []string{"https://mcp.moved.com/v2/mcp"}, SupportsDCR: true},
		{Name: "com.manual/mcp", Title: "Manual", Published: true, URLs: []string{"https://mcp.manual.com/mcp"}, SupportsDCR: true},
		{Name: "com.dynamic/mcp", Title: "Dynamic", Published: true, URLs: []string{"https://mcp.dynamic.com/mcp"}, AuthDiscoveryStatus: "complete"},
		{Name: "com.custom/mcp", Title: "Custom", Published: true, URLs: []string{"https://mcp.custom.com/mcp"}},
		{Name: "com.tenanted/mcp", Title: "Tenanted", Published: true, URLs: []string{"https://us.tenanted.com/mcp"}},
		{Name: "com.agrees/mcp", Title: "Agrees", Published: true, URLs: []string{"https://mcp.agrees.com/mcp"}, SupportsDCR: true},
		{Name: "com.hidden/mcp", Title: "Hidden", Published: false, URLs: []string{"https://mcp.hidden.com/mcp"}},
	}
	moved := testGuide("moved", "", "dynamic", remote("https://mcp.moved.com/v1/mcp"))
	moved.Aliases = []string{"com.moved/mcp"}
	guides := []guide{
		moved,
		testGuide("manual", "", "manual", remote("https://mcp.manual.com/mcp")),
		testGuide("dynamic", "", "dynamic", remote("https://mcp.dynamic.com/mcp")),
		testGuide("custom", "custom-remote", "", remote("https://mcp.custom.com/mcp")),
		testGuide("tenanted", "custom-remote", "", guideRemote{URL: "https://us.tenanted.com/mcp", Tenanted: true}),
		testGuide("agrees", "catalog", "dynamic", remote("https://MCP.agrees.com/mcp/")),
		testGuide("hidden", "custom-remote", "", remote("https://mcp.hidden.com/mcp")),
	}
	got := map[string]string{}
	for _, f := range driftFindings(entries, pair(guides, entries)) {
		got[f.Subject] = f.Body
	}
	require.Len(t, got, 4)
	require.Contains(t, got["entry:com.moved/mcp"], "serves `https://mcp.moved.com/v2/mcp`, which the [moved guide]")
	require.NotContains(t, got["entry:com.moved/mcp"], "supportsDcr", "no registration verdict for an endpoint the guide does not document")
	require.Contains(t, got["entry:com.manual/mcp"], "sets `supportsDcr`, but the [manual guide]")
	require.Contains(t, got["entry:com.dynamic/mcp"], "completed auth discovery found none")
	require.Contains(t, got["entry:com.custom/mcp"], "add a custom remote")

	// Without completed discovery a missing supportsDcr is unknown, not a
	// disagreement.
	for _, status := range []string{"", "partial", "unavailable"} {
		e := []catalogueEntry{{Name: "com.dynamic/mcp", Published: true, URLs: []string{"https://mcp.dynamic.com/mcp"}, AuthDiscoveryStatus: status}}
		require.Empty(t, driftFindings(e, pair(guides[2:3], e)), status)
	}

	// Registration is checked against the options the matched remote
	// lists, not every option in the guide.
	g := guide{Slug: "split", Title: "split", Remotes: []guideRemote{
		{URL: "https://a.split.com/mcp", Authentication: []string{"dcr"}},
		{URL: "https://b.split.com/mcp", Authentication: []string{"manual"}},
	}}
	g.CredentialSetup.Options = []guideOption{{ID: "dcr", Kind: "oauth", ClientRegistration: "dynamic"}, {ID: "manual", Kind: "oauth", ClientRegistration: "manual"}}
	for _, tc := range []struct {
		url  string
		want int
	}{{"https://a.split.com/mcp", 0}, {"https://b.split.com/mcp", 1}} {
		e := []catalogueEntry{{Name: "com.split/mcp", Published: true, SupportsDCR: true, URLs: []string{tc.url}}}
		require.Len(t, driftFindings(e, pair([]guide{g}, e)), tc.want, tc.url)
	}
}

func TestDriftTransport(t *testing.T) {
	t.Parallel()
	const httpURL, sseURL = "https://mcp.example.com/mcp", "https://mcp.example.com/sse"
	e, err := readEntry("com.example/mcp", true, json.RawMessage(`{"server":{"remotes":[{"type":"streamable-http","url":"`+httpURL+`"},{"type":"sse","url":"`+sseURL+`"}]}}`))
	require.NoError(t, err)
	require.Equal(t, []string{httpURL}, e.Installable)
	entries := []catalogueEntry{e}

	// A guide documenting only the installable endpoint is not drift: the
	// entry's SSE endpoint is optional.
	httpOnly := []guide{testGuide("example", "", "", guideRemote{URL: httpURL, Transport: "streamable-http"})}
	require.Empty(t, driftFindings(entries, pair(httpOnly, entries)))

	// Plain-HTTP, variable-prefixed and repeated (header-variant) endpoints
	// are not extra endpoints a guide must document.
	e, err = readEntry("com.example/mcp", true, json.RawMessage(`{"server":{"remotes":[`+
		`{"type":"streamable-http","url":"`+httpURL+`"},{"type":"streamable-http","url":"`+httpURL+`/"},`+
		`{"type":"streamable-http","url":"http://mcp.example.com/mcp"},{"type":"streamable-http","url":"{baseUrl}/mcp"}]}}`))
	require.NoError(t, err)
	require.Equal(t, []string{httpURL}, e.Installable)

	// An SSE guide remote at the installable URL does not document it.
	sseOnly := []guide{testGuide("example", "", "", guideRemote{URL: httpURL, Transport: "sse"})}
	got := driftFindings(entries, pair(sseOnly, entries))
	require.Len(t, got, 1)
	require.Contains(t, got[0].Body, "serves `"+httpURL+"`")
}

func TestDriftGuidedTemplate(t *testing.T) {
	t.Parallel()
	// The dashboard's guided setup resolves templates like Okta's, so an
	// alias-paired template endpoint is still compared.
	const name, endpoint = "com.okta/managed-mcp", "https://{yourOktaDomain}/mcp"
	e, err := readEntry(name, true, json.RawMessage(`{"server":{"remotes":[{"type":"streamable-http","url":"`+endpoint+`"}]}}`))
	require.NoError(t, err)
	e.SupportsDCR = true
	for _, tc := range []struct{ url, registration, want string }{
		{endpoint + "-old", "manual", "does not document"},
		{endpoint, "manual", "supportsDcr"},
		{endpoint, "dynamic", ""},
	} {
		g := testGuide("okta", "catalog", tc.registration, remote(tc.url))
		g.Aliases = []string{name}
		got := driftFindings([]catalogueEntry{e}, pair([]guide{g}, []catalogueEntry{e}))
		if tc.want == "" {
			require.Empty(t, got, tc)
			continue
		}
		require.Len(t, got, 1, tc)
		require.Contains(t, got[0].Body, tc.want, tc)
	}
}

func TestBambooHRGuidedTemplateIsInstallable(t *testing.T) {
	t.Parallel()
	const endpoint = "https://{your-subdomain}.bamboohr.com/api/mcp"
	entry, err := readEntry("com.bamboohr/mcp", true, json.RawMessage(`{"server":{"remotes":[{"type":"streamable-http","url":"`+endpoint+`"}]}}`))
	require.NoError(t, err)
	require.Equal(t, []string{endpoint}, entry.Installable)
}

func TestDriftUnresolvedTemplate(t *testing.T) {
	t.Parallel()
	// Templates without a guided installer for this specifier cannot be
	// installed, so a guide need not document them.
	const literal = "https://mcp.example.com/mcp"
	for _, template := range []string{"https://{region}.example.com/mcp", "https://{yourOktaDomain}/mcp"} {
		entry, err := readEntry("com.example/mcp", true, json.RawMessage(`{"server":{"remotes":[{"type":"streamable-http","url":"`+literal+`"},{"type":"streamable-http","url":"`+template+`"}]}}`))
		require.NoError(t, err)
		require.Equal(t, []string{literal}, entry.Installable, template)
		guides := []guide{testGuide("example", "catalog", "", remote(literal))}
		entries := []catalogueEntry{entry}
		require.Empty(t, driftFindings(entries, pair(guides, entries)), template)
	}
}

func TestDriftReviewedNoAuth(t *testing.T) {
	t.Parallel()
	guides, err := loadGuides(fstest.MapFS{"atlassian/meta.yaml": {Data: []byte(atlassianMeta)}})
	require.NoError(t, err)
	for _, tc := range []struct {
		meta string
		want int
	}{
		{`{"authSetup":"none","authDiscoveryStatus":"not_required"}`, 1},
		{`{"authDiscoveryStatus":"partial"}`, 0},
		{`{"authSetup":"none","authDiscoveryStatus":"partial"}`, 0},
	} {
		e, err := readEntry("example/mcp", true, json.RawMessage(`{"_meta":{"com.speakeasy.ai/catalog":`+tc.meta+`}}`))
		require.NoError(t, err)
		e.URLs = guides[0].literalURLs()
		e.Installable = e.URLs
		got := driftFindings([]catalogueEntry{e}, pair(guides, []catalogueEntry{e}))
		require.Len(t, got, tc.want, tc.meta)
		if tc.want > 0 {
			require.Contains(t, got[0].Body, "needing no auth")
		}
	}
}

func TestPairByAlias(t *testing.T) {
	t.Parallel()
	// An alias pairs a guide with an entry whose endpoint moved; the
	// endpoint is reported, but registration for the new endpoint is not
	// established by the old one.
	for _, moved := range []string{"https://new.example.net/mcp", "https://old.example.com/v2/mcp"} {
		g := testGuide("example", "", "manual", remote("https://old.example.com/mcp"))
		g.Aliases = []string{"example/mcp"}
		entries := []catalogueEntry{{Name: "example/mcp", Published: true, SupportsDCR: true, URLs: []string{moved}}}
		p := pair([]guide{g}, entries)
		require.Empty(t, coverageFindings([]guide{g}, entries, p), moved)
		got := driftFindings(entries, p)
		require.Len(t, got, 1, moved)
		require.NotContains(t, got[0].Body, "supportsDcr", moved)
	}

	// Without an alias, a moved path is a coverage gap, not drift.
	guides := []guide{testGuide("example", "", "", remote("https://old.example.com/mcp"))}
	entries := []catalogueEntry{{Name: "example/mcp", Published: true, URLs: []string{"https://old.example.com/v2/mcp"}}}
	p := pair(guides, entries)
	require.Empty(t, driftFindings(entries, p))
	got := coverageFindings(guides, entries, p)
	require.Len(t, got, 2)
	require.Contains(t, got[0].Body, "no matching alias or endpoint found")

	// The guide side must not tell triage to add a server that may already
	// be published under the moved endpoint.
	for _, path := range []string{"/v2/mcp", "/new/mcp"} {
		guides := []guide{testGuide("example", "catalog", "", remote("https://example.org/mcp"))}
		entries := []catalogueEntry{{Name: "example/mcp", Published: true, URLs: []string{"https://example.org" + path}}}
		got := coverageFindings(guides, entries, pair(guides, entries))
		i := slices.IndexFunc(got, func(f finding) bool { return f.Subject == "guide:example" })
		require.NotEqual(t, -1, i, path)
		require.Contains(t, got[i].Body, "no matching alias or endpoint found", path)
		require.Contains(t, got[i].Body, "First check whether a catalogue entry already serves this provider", path)
		require.Equal(t, "Match the example setup guide to a catalogue entry", got[i].Title, path)
	}
}

func TestCoverage(t *testing.T) {
	t.Parallel()
	entries := []catalogueEntry{
		{Name: "com.paired/mcp", Title: "Paired", Published: true, URLs: []string{"https://mcp.paired.com/mcp"}},
		{Name: "com.lonely/mcp", Title: "Lonely", Published: true, URLs: []string{"https://mcp.lonely.com/mcp"}},
		{Name: "com.hidden/mcp", Title: "Hidden", Published: false, URLs: []string{"https://mcp.hidden.com/mcp"}},
		// Installing is just signing in, so no guide is needed.
		{Name: "com.signin/mcp", Title: "Sign-in", Published: true, URLs: []string{"https://mcp.signin.com/mcp"}, SupportsDCR: true},
		// DCR, but listed as needing setup before sign-in works.
		{Name: "aws.api/mcp", Title: "AWS", Published: true, URLs: []string{"https://aws-mcp.us-east-1.api.aws/mcp"}, SupportsDCR: true},
	}
	guides := []guide{
		testGuide("paired", "", "", remote("https://mcp.paired.com/mcp")),
		testGuide("missing", "catalog", "", remote("https://mcp.missing.com/mcp")),
		testGuide("custom", "custom-remote", "", remote("https://mcp.custom.com/mcp")),
		testGuide("tenant", "", "", guideRemote{URL: "https://<org>.tenant.com/mcp"}),
	}
	got := map[string]finding{}
	for _, f := range coverageFindings(guides, entries, pair(guides, entries)) {
		got[f.Subject] = f
	}
	require.Len(t, got, 3)
	require.Equal(t, "Write a setup guide for Lonely", got["entry:com.lonely/mcp"].Title)
	require.Equal(t, "Write a setup guide for AWS", got["entry:aws.api/mcp"].Title)
	require.Contains(t, got["entry:aws.api/mcp"].Body, "IAM role")
	require.Contains(t, got["guide:missing"].Body, "sets `speakeasy_add_server: catalog`")
	require.Contains(t, got["entry:com.lonely/mcp"].Body, "add `com.lonely/mcp` to its `aliases`")

	// Speakeasy-hosted entries ask for a guide to the hosted server and warn
	// against aliasing the provider's own guide.
	hosted := []catalogueEntry{{Name: "com.speakeasy/google-calendar", Title: "Google Calendar", Published: true, URLs: []string{"https://catalog.speakeasy.com/calendar/mcp"}}}
	providerGuide := []guide{testGuide("google-calendar", "custom-remote", "", remote("https://calendarmcp.googleapis.com/mcp/v1"))}
	findings := coverageFindings(providerGuide, hosted, pair(providerGuide, hosted))
	require.Len(t, findings, 1)
	require.Contains(t, findings[0].Body, "served from Speakeasy's hosted catalogue")
	require.Contains(t, findings[0].Body, "do not alias it to this entry")
	require.NotContains(t, findings[0].Body, "add `com.speakeasy/google-calendar` to its `aliases`")

	// A guide whose only entries are unpublished is still a gap.
	for _, tc := range []struct {
		published bool
		want      int
	}{{false, 1}, {true, 0}} {
		const endpoint = "https://example.org/mcp"
		guides := []guide{{Slug: "example", AddServer: "auto", Remotes: []guideRemote{{URL: endpoint}}}}
		entries := []catalogueEntry{{Name: "example/mcp", Published: tc.published, URLs: []string{endpoint}}}
		require.Len(t, coverageFindings(guides, entries, pair(guides, entries)), tc.want)
	}
}

func TestPinnedFindings(t *testing.T) {
	t.Parallel()
	entries := []catalogueEntry{
		{Name: "com.shipped/mcp", Title: "Shipped", Published: true, URLs: []string{"https://mcp.shipped.com/mcp"}},
		{Name: "com.neon/mcp", Title: "Neon", Published: true, URLs: []string{"https://mcp.neon.tech/mcp"}},
		{Name: "com.hidden/mcp", Title: "Hidden", Published: false, URLs: []string{"https://mcp.hidden.com/mcp"}},
		{Name: "com.unguided/mcp", Title: "Unguided", Published: true, URLs: []string{"https://mcp.unguided.com/mcp"}},
	}
	guides := []guide{
		testGuide("shipped", "", "", remote("https://mcp.shipped.com/mcp")),
		testGuide("neon", "", "", remote("https://mcp.neon.tech/mcp")),
		testGuide("hidden", "", "", remote("https://mcp.hidden.com/mcp")),
	}
	p := pair(guides, entries)
	resolve := func(e catalogueEntry) []string {
		if e.Name == "com.shipped/mcp" {
			return []string{"shipped"}
		}
		return nil
	}

	got := pinnedFindings(entries, p, resolve, "v0.3.9")
	require.Len(t, got, 1)
	f := got[0]
	require.Equal(t, checkCoverage, f.Check)
	require.Equal(t, "coverage:module:mcp-setup-docs/go", f.Key(), "the key names no version, so an open ticket survives a bump that still lags")
	require.Contains(t, f.Body, "`v0.3.9`")
	require.Contains(t, f.Body, "first check whether that release embeds its guide", "a guide merged after the release needs the next release, not an alias")
	require.Contains(t, f.Body, "Close this ticket once the summary shows no entries")
	require.Contains(t, f.Body, "`com.neon/mcp`")
	require.NotContains(t, f.Body, "com.shipped/mcp", "the pinned module resolves it")
	require.NotContains(t, f.Body, "com.hidden/mcp", "unpublished entries are not shown in the dashboard")
	require.NotContains(t, f.Body, "com.unguided/mcp", "coverage reports entries with no guide at all")

	// A guide the pinned module resolves under another slug still lags.
	other := func(catalogueEntry) []string { return []string{"neon-old"} }
	require.Len(t, pinnedFindings(entries[1:2], p, other, "v0.3.9"), 1)

	// Nothing lags: no finding.
	all := func(e catalogueEntry) []string { return slugs(p.guidesByEntry[e.Name]) }
	require.Empty(t, pinnedFindings(entries, p, all, "v0.3.9"))

	// Guided setup replaces the guide card on these pages, so a bump would
	// not show the guide: no finding.
	lattice := []catalogueEntry{{Name: "com.latticehq/mcp", Title: "Lattice", Published: true, URLs: []string{"https://api.latticehq.com/mcp"}}}
	latticeGuide := []guide{testGuide("lattice", "", "", remote("https://api.latticehq.com/mcp"))}
	require.Empty(t, pinnedFindings(lattice, pair(latticeGuide, lattice), func(catalogueEntry) []string { return nil }, "v0.3.9"))

	// Another listing of a guided entry's endpoint is guided on its page too.
	listings := []catalogueEntry{
		{Name: "com.greenhouse/mcp", Title: "Greenhouse", Published: true, URLs: []string{"https://mcp.greenhouse.io/mcp"}},
		{Name: "com.greenhouse/official", Title: "Greenhouse (official)", Published: true, URLs: []string{"https://mcp.greenhouse.io/mcp"}},
	}
	greenhouseGuide := []guide{testGuide("greenhouse", "", "", remote("https://mcp.greenhouse.io/mcp"))}
	require.Empty(t, pinnedFindings(listings, pair(greenhouseGuide, listings), func(catalogueEntry) []string { return nil }, "v0.3.9"))
}

// TestPinnedFindingsUsesDashboardURL checks that only the endpoint the
// catalogue page looks guides up by counts, on both sides.
func TestPinnedFindingsUsesDashboardURL(t *testing.T) {
	t.Parallel()
	e := catalogueEntry{
		Name: "com.multi/mcp", Title: "Multi", Published: true,
		URLs:       []string{"https://legacy.multi.com/sse", "https://mcp.multi.com/mcp"},
		PrimaryURL: "https://mcp.multi.com/mcp",
	}
	require.Equal(t, "https://mcp.multi.com/mcp", e.dashboardURL())
	require.Equal(t, "https://a.example/mcp", catalogueEntry{URLs: []string{"https://a.example/mcp"}}.dashboardURL())

	// A guide that only documents the secondary endpoint, with no alias, is
	// never found by the catalogue page, so a bump cannot fix it.
	secondary := []guide{testGuide("multi", "", "", remote("https://legacy.multi.com/sse"))}
	entries := []catalogueEntry{e}
	require.Empty(t, pinnedFindings(entries, pair(secondary, entries), func(catalogueEntry) []string { return nil }, "v0.3.9"))

	// The same guide with the entry's alias is found, so lagging is reported.
	aliased := secondary[0]
	aliased.Aliases = []string{"com.multi/mcp"}
	require.Len(t, pinnedFindings(entries, pair([]guide{aliased}, entries), func(catalogueEntry) []string { return nil }, "v0.3.9"), 1)

	// The readEntry path picks the first HTTPS Streamable HTTP remote.
	got, err := readEntry("com.multi/mcp", true, json.RawMessage(`{"server":{"remotes":[{"type":"sse","url":"https://legacy.multi.com/sse"},{"type":"streamable-http","url":"https://mcp.multi.com/mcp"}]}}`))
	require.NoError(t, err)
	require.Equal(t, "https://mcp.multi.com/mcp", got.PrimaryURL)
	got, err = readEntry("com.sse/mcp", true, json.RawMessage(`{"server":{"remotes":[{"type":"sse","url":"https://sse.example/sse"}]}}`))
	require.NoError(t, err)
	require.Equal(t, "https://sse.example/sse", got.PrimaryURL, "falls back to the first remote")
}

// TestReportShowsCurrentPinnedList checks that the run summary carries the
// current list while the aggregate ticket is open.
func TestReportShowsCurrentPinnedList(t *testing.T) {
	t.Parallel()
	f := finding{Check: checkCoverage, Subject: pinnedSubject, Title: "Bump", Body: "current list: `com.neon/mcp`", Rank: ""}
	r := report{Now: now, Checked: true, Outcomes: []outcome{{Finding: f, Status: statusOpen, Ticket: existingTicket{Identifier: "GRW-1", URL: "https://linear.app/x/GRW-1", Open: true}}}}
	require.Contains(t, r.markdown(), "### Current list for open: [GRW-1]")
	require.Contains(t, r.markdown(), "current list: `com.neon/mcp`")
}

// TestPinnedGuideSlugsResolvesEmbeddedGuides checks the production resolver
// against the module this checkout pins: every embedded guide resolves by
// its own endpoints and by its aliases.
func TestPinnedGuideSlugsResolvesEmbeddedGuides(t *testing.T) {
	t.Parallel()
	all := setupguides.Guides()
	require.NotEmpty(t, all)
	for _, g := range all {
		slug := string(g.Slug)
		for _, r := range g.Remotes {
			if strings.ContainsAny(r.URL, "<>{}") {
				continue
			}
			require.Contains(t, pinnedGuideSlugs(catalogueEntry{Name: "test/none", URLs: []string{r.URL}}), slug, r.URL)
		}
		for _, alias := range g.Aliases {
			require.Contains(t, pinnedGuideSlugs(catalogueEntry{Name: alias}), slug, alias)
		}
	}
	require.Empty(t, pinnedGuideSlugs(catalogueEntry{Name: "test/none", URLs: []string{"https://mcp.invalid/mcp"}}))
}

func TestDecide(t *testing.T) {
	t.Parallel()
	f := func(subject string) finding {
		return finding{Check: checkCoverage, Subject: subject}
	}
	findings := []finding{f("open"), f("snoozed"), f("expired"), f("done"), f("new1"), f("new2")}
	existing := indexTickets([]ticketNode{
		node("GRW-1", "coverage:open", "started", nil, now),
		node("GRW-2", "coverage:snoozed", "canceled", new(now.Add(-29*24*time.Hour)), now),
		node("GRW-3", "coverage:expired", "canceled", new(now.Add(-31*24*time.Hour)), now),
		node("GRW-4", "coverage:done", "completed", nil, now),
		// An open ticket wins over a closed one for the same key.
		node("GRW-5", "coverage:open", "canceled", new(now), now),
		node("GRW-6", "not an audit ticket", "triage", nil, now),
	})
	require.Len(t, existing, 4)

	got := decide(findings, existing, true, now, 2)
	statuses := map[string]outcomeStatus{}
	for _, o := range got {
		statuses[o.Finding.Subject] = o.Status
	}
	require.Equal(t, map[string]outcomeStatus{
		"open":    statusOpen,
		"snoozed": statusSnoozed,
		"expired": statusFile,
		"done":    statusFile,
		"new1":    statusDeferred,
		"new2":    statusDeferred,
	}, statuses)
	require.Equal(t, "GRW-1", got[0].Ticket.Identifier)

	for _, o := range decide(findings, nil, false, now, 2) {
		require.Equal(t, statusUnchecked, o.Status)
	}
}

func node(id, key, state string, canceledAt *time.Time, updatedAt time.Time) ticketNode {
	n := ticketNode{Identifier: id, URL: "https://linear.app/x/" + id, Description: "Body\n\n" + keyLine(key), CanceledAt: canceledAt, UpdatedAt: updatedAt}
	if !strings.Contains(key, ":") {
		n.Description = key
	}
	n.State.Type = state
	return n
}

//go:fix inline

func TestDescriptionCarriesKey(t *testing.T) {
	t.Parallel()
	f := finding{Check: checkDrift, Subject: "entry:app.linear/mcp", Body: "Body"}
	d := description(f, "https://github.com/o/r/actions/runs/1")
	key, ok := footerKey(d + "\n  \n")
	require.True(t, ok)
	require.Equal(t, "drift:entry:app.linear/mcp", key)
	require.Contains(t, d, "[catalogue audit](https://github.com/o/r/actions/runs/1)")

	// Only the footer counts, never a key quoted in the body.
	quoted, footer := keyLine("coverage:guide:other"), keyLine("coverage:guide:real")
	got := indexTickets([]ticketNode{{Identifier: "GRW-1", Description: "Quoted: " + quoted + "\n\n" + footer}})
	require.Contains(t, got, "coverage:guide:real")
	require.NotContains(t, got, "coverage:guide:other")
	require.Empty(t, indexTickets([]ticketNode{{Identifier: "GRW-2", Description: quoted + "\n\nNo footer."}}))
}

func TestReportPreviews(t *testing.T) {
	t.Parallel()
	f := finding{Check: checkCoverage, Subject: "guide:example", Title: "Example", Body: "Example body"}
	unchecked := report{DryRun: true, Outcomes: []outcome{{Finding: f, Status: statusUnchecked}}}
	require.NotContains(t, unchecked.markdown(), "Tickets that would be filed")
	require.Contains(t, unchecked.markdown(), "Findings not checked against Linear")
	checked := report{DryRun: true, Checked: true, Outcomes: []outcome{{Finding: f, Status: statusFile}}}
	require.Contains(t, checked.markdown(), keyLine(f.Key()))

	// A filing run that could not read history still shows the evidence.
	broken := finding{Check: checkDocLinks, Subject: "guide:example", Title: "Broken", Body: "https://example.org/docs returned HTTP 410"}
	failed := report{FilingNote: "could not read earlier tickets", Outcomes: []outcome{{Finding: broken, Status: statusUnchecked}}}
	got := failed.markdown()
	require.Contains(t, got, broken.Body)
	require.Contains(t, got, "Findings not checked against Linear")
	require.NotContains(t, got, "Tickets that would be filed")

	// A filing run that stopped part way keeps the evidence, and tells a
	// create Linear may have accepted apart from one never attempted.
	for _, tc := range []struct {
		status         outcomeStatus
		label, heading string
	}{
		{statusRejected, "filing rejected", "Rejected by Linear (not created)"},
		{statusUnconfirmed, "filing not confirmed", "search Linear for the audit key"},
		{statusUnattempted, "not attempted", "Not attempted because filing stopped"},
	} {
		r := report{Checked: true, FilingNote: "filing stopped", Outcomes: []outcome{{Finding: broken, Status: tc.status}}}
		got := r.markdown()
		require.Contains(t, got, "| "+tc.label+" |")
		require.Contains(t, got, tc.heading)
		require.Contains(t, got, broken.Body)
		require.NotContains(t, got, "| would file |")
	}
	require.NotContains(t, report{Checked: true, Outcomes: []outcome{{Finding: broken, Status: statusFile}}}.markdown(), broken.Body)
}

func TestRunRequiresProjectIDOnlyForFiling(t *testing.T) {
	args := []string{"-guides", t.TempDir(), "-skip-links"}
	t.Setenv(apiKeyEnv, "test-key")
	for _, value := range []string{"", "not-a-project-uuid"} {
		t.Setenv(projectIDEnv, value)
		err := run(t.Context(), args, io.Discard)
		require.ErrorContains(t, err, projectIDEnv+" must be set to a Linear project UUID")
		if value != "" {
			require.NotContains(t, err.Error(), value)
		}
	}

	// The dry run gets past configuration and reaches local guide loading.
	t.Setenv(apiKeyEnv, "")
	t.Setenv(projectIDEnv, "")
	err := run(t.Context(), append(args, "-dry-run"), io.Discard)
	require.ErrorContains(t, err, "<slug>/meta.yaml")
}

type linearRoundTripFunc func(*http.Request) (*http.Response, error)

func (f linearRoundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestResolveTargetProjectID(t *testing.T) {
	t.Parallel()
	const projectID = "test-project-id"
	for _, tc := range []struct {
		name     string
		projects string
		wantErr  bool
	}{
		{name: "project in team", projects: `[{"id":"` + projectID + `"}]`},
		{name: "project outside team", projects: `[]`, wantErr: true},
		{name: "unexpected project", projects: `[{"id":"other-project"}]`, wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			client := &linearClient{team: "GRW", http: &http.Client{Transport: linearRoundTripFunc(func(req *http.Request) (*http.Response, error) {
				var body struct {
					Query     string         `json:"query"`
					Variables map[string]any `json:"variables"`
				}
				require.NoError(t, json.NewDecoder(req.Body).Decode(&body))
				require.Contains(t, body.Query, `$projectID: ID!`)
				require.Contains(t, body.Query, `teams(filter: { key: { eq: $team } })`)
				require.Contains(t, body.Query, `projects(filter: { id: { eq: $projectID } })`)
				require.Equal(t, projectID, body.Variables["projectID"])
				require.Equal(t, "GRW", body.Variables["team"])
				return &http.Response{
					StatusCode: http.StatusOK,
					Body: io.NopCloser(strings.NewReader(`{"data":{
						"teams":{"nodes":[{"id":"team-id","states":{"nodes":[{"id":"triage-id"}]},"projects":{"nodes":` + tc.projects + `}}]},
						"issueLabels":{"nodes":[{"id":"audit-label-id","name":"catalogue-audit","team":{"key":"GRW"}}]}
					}}`)),
				}, nil
			})}}
			got, err := client.resolveTarget(t.Context(), projectID, []string{labelAudit})
			if tc.wantErr {
				require.ErrorContains(t, err, "could not verify the configured Linear project in team GRW")
				require.NotContains(t, err.Error(), projectID)
				require.Empty(t, got)
				return
			}
			require.NoError(t, err)
			require.Equal(t, target{TeamID: "team-id", StateID: "triage-id", ProjectID: projectID, LabelIDs: map[string]string{labelAudit: "audit-label-id"}}, got)
		})
	}
}

func TestCreateAck(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		data     string
		rejected bool
		ok       bool
	}{
		{`{"issueCreate":{"success":true,"issue":{"identifier":"GRW-1","url":"https://linear.app/x/GRW-1"}}}`, false, true},
		{`{"issueCreate":{"success":false,"issue":null}}`, true, false},
		{`{"issueCreate":{"success":null}}`, false, false},
		{`{"issueCreate":null}`, false, false},
		{`{}`, false, false},
		{`{"issueCreate":{"success":true,"issue":null}}`, false, false},
	} {
		var out struct {
			IssueCreate *createAck `json:"issueCreate"`
		}
		require.NoError(t, json.Unmarshal([]byte(tc.data), &out))
		ticket, err := out.IssueCreate.result()
		require.Equal(t, tc.ok, err == nil, tc.data)
		require.Equal(t, tc.rejected, errors.Is(err, errCreateRejected), tc.data)
		if tc.ok {
			require.Equal(t, "GRW-1", ticket.Identifier)
		}
	}
}

func TestNextCursor(t *testing.T) {
	t.Parallel()
	yes, no, cursor, empty := true, false, "c2", ""
	for _, tc := range []struct {
		name string
		page *pageInfo
		want string
		more bool
		err  bool
	}{
		{"last page", &pageInfo{HasNextPage: &no}, "", false, false},
		{"next page", &pageInfo{HasNextPage: &yes, EndCursor: &cursor}, "c2", true, false},
		{"no page info", nil, "", false, true},
		{"no hasNextPage", &pageInfo{EndCursor: &cursor}, "", false, true},
		{"no cursor", &pageInfo{HasNextPage: &yes}, "", false, true},
		{"empty cursor", &pageInfo{HasNextPage: &yes, EndCursor: &empty}, "", false, true},
	} {
		got, more, err := nextCursor(tc.page, map[string]bool{"c1": true})
		require.Equal(t, tc.err, err != nil, tc.name)
		require.Equal(t, tc.want, got, tc.name)
		require.Equal(t, tc.more, more, tc.name)
	}
	// Any cursor already followed is a cycle (A -> B -> A), not just the last.
	_, _, err := nextCursor(&pageInfo{HasNextPage: &yes, EndCursor: &cursor}, map[string]bool{"c2": true, "c3": true})
	require.Error(t, err, "a repeated cursor would loop forever")
}

func TestNormalURLAndLinks(t *testing.T) {
	t.Parallel()
	const host = "https://example.org"
	for _, tc := range []struct {
		a, b string
		same bool
	}{{"/a%2Fb", "/a/b", false}, {"/mcp%2F", "/mcp", false}, {"/mcp/", "/mcp", true}, {"/mcp?x=1", "/mcp", false}} {
		require.Equal(t, tc.same, normalURL(host+tc.a) == normalURL(host+tc.b), tc)
	}
	require.Equal(t, normalURL("HTTPS://Example.ORG/mcp"), normalURL(host+"/mcp"))
	require.Equal(t, site("Docs.Example.org."), site("example.org"))

	for _, tc := range []struct {
		locator string
		want    int
	}{{"HTTPS://example.org/docs", 1}, {"httpx://example.org/docs", 0}, {"https:///docs", 0}, {"http-not-a-url", 0}} {
		g := guide{Provenance: []sourceRecord{{Source: sourceProviderDocs, Locator: tc.locator}}}
		require.Len(t, docLinks([]guide{g}, nil), tc.want, tc.locator)
	}
}

func TestOldestObservationByTime(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ oldest, other string }{
		{"2026-09-01T01:00:00+02:00", "2026-09-01T00:00:00Z"},
		{"2026-09-01T00:00:00Z", "2026-09-01T00:00:00.9Z"},
		{"2026-09-01T00:00:00Z", ""},
	} {
		a := sourceRecord{Source: sourceProviderDocs, Locator: "https://example.org/docs", ObservedAt: tc.oldest}
		b := a
		b.ObservedAt = tc.other
		for _, order := range [][]sourceRecord{{a, b}, {b, a}} {
			g := guide{Provenance: order}
			require.Equal(t, a.ObservedAt, g.docSources()[0].ObservedAt, tc)
		}
	}
}

func TestLinkCheck(t *testing.T) {
	t.Parallel()
	mux := http.NewServeMux()
	mux.HandleFunc("/ok", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	mux.HandleFunc("/gone", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusGone) })
	mux.HandleFunc("/forbidden", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusForbidden) })
	mux.HandleFunc("/moved", func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, "/ok", http.StatusMovedPermanently) })
	mux.HandleFunc("/moved-gone", func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, "/gone", http.StatusFound) })
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	c := &linkChecker{client: srv.Client()}
	got := c.checkAll(t.Context(), []string{srv.URL + "/ok", srv.URL + "/gone", srv.URL + "/forbidden", srv.URL + "/moved", srv.URL + "/moved-gone", srv.URL + "/missing"})
	want := map[string]linkStatus{"/ok": linkOK, "/gone": linkBroken, "/forbidden": linkUnverified, "/moved": linkOK, "/moved-gone": linkBroken, "/missing": linkBroken}
	for path, status := range want {
		require.Equal(t, status, got[srv.URL+path].Status, path)
	}
	require.Equal(t, srv.URL+"/gone", got[srv.URL+"/moved-gone"].Final)
}

func TestClassifyCrossSite(t *testing.T) {
	t.Parallel()
	u := func(s string) *url.URL {
		parsed, err := url.Parse(s)
		require.NoError(t, err)
		return parsed
	}
	require.Equal(t, linkOK, classify("x", u("https://docs.example.com/a"), u("https://www.example.com/b"), 200).Status)
	require.Equal(t, linkMoved, classify("x", u("https://docs.sentry.io/a"), u("https://mcp.sentry.dev/"), 200).Status)
	require.Equal(t, linkBroken, classify("x", u("https://a.com/"), u("https://b.com/"), 404).Status)
}

func TestEmbeddedCatalogueReads(t *testing.T) {
	t.Parallel()
	entries, err := loadEntries()
	require.NoError(t, err)
	require.NotEmpty(t, entries)
	for _, e := range entries {
		require.NotEmpty(t, e.URLs, e.Name)
	}
}
