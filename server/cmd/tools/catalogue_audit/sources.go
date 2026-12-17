package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"slices"
	"sort"
	"strings"
	"time"

	setupguides "github.com/speakeasy-api/mcp-setup-docs/go"
	"golang.org/x/net/publicsuffix"
	"gopkg.in/yaml.v3"

	"github.com/speakeasy-api/gram/server/internal/mcpregistry/catalogue"
	pinned "github.com/speakeasy-api/gram/server/internal/setupguides"
)

// modulePath and pinnedVersion identify the setup guides export this
// checkout embeds, the one the dashboard serves.
const (
	modulePath    = pinned.ModulePath
	pinnedVersion = pinned.PinnedVersion
)

// pinnedGuideSlugs returns the guides the pinned module resolves for an
// entry the way the catalogue page asks the server for them
// (server/internal/externalmcp/setupdocs.go): by the entry's one
// dashboardURL, and by the entry's name as an alias. Other match kinds are
// ignored there too.
func pinnedGuideSlugs(e catalogueEntry) []string {
	var out []string
	add := func(matches []setupguides.Match, kind setupguides.MatchKind) {
		for _, m := range matches {
			if m.Kind == kind && !slices.Contains(out, string(m.Ref.Guide)) {
				out = append(out, string(m.Ref.Guide))
			}
		}
	}
	if u := e.dashboardURL(); u != "" {
		add(setupguides.ByURL(u), setupguides.MatchEndpoint)
	}
	add(setupguides.Resolve(e.Name), setupguides.MatchAlias)
	return out
}

// dashboardURL is the one endpoint the catalogue page looks a guide up by:
// the first HTTPS Streamable HTTP remote, else the first remote
// (primaryRemoteUrl in client/dashboard/src/pages/catalog/CatalogDetail.tsx).
// Entries built in tests without remote types fall back to the first URL.
func (e catalogueEntry) dashboardURL() string {
	if e.PrimaryURL != "" {
		return e.PrimaryURL
	}
	if len(e.URLs) > 0 {
		return e.URLs[0]
	}
	return ""
}

// findsOnDashboard reports whether the catalogue page would find this guide
// for the entry once the pin includes it: the guide lists the entry's name
// as an alias or documents its dashboardURL.
func (g guide) findsOnDashboard(e catalogueEntry) bool {
	if slices.Contains(g.Aliases, e.Name) {
		return true
	}
	want := normalURL(e.dashboardURL())
	for _, u := range g.literalURLs() {
		if normalURL(u) == want {
			return true
		}
	}
	return false
}

// guidedSetupEntries are the catalogue entries whose catalogue page shows
// guided setup instead of the setup guide card, so no module bump makes a
// guide appear there. Keep in sync with setupProviderEntries and
// catalogServerHasGuidedSetup in
// client/dashboard/src/pages/mcp/x/setup/provider-setup.ts; the templated
// account providers are in guidedTemplates.
var guidedSetupEntries = map[string]bool{
	"com.slack/mcp":             true,
	"com.github/mcp":            true,
	"com.salesforce/hosted-mcp": true,
	"com.clay/mcp":              true,
	"com.greenhouse/mcp":        true,
	"com.latticehq/mcp":         true,
	"com.bamboohr/mcp":          true,
	"com.netsuite/mcp":          true,
	"com.airtable/mcp":          true,
	"com.hackerrank/mcp":        true,
	"co.omni/mcp":               true,
}

func hasGuidedSetup(name string) bool {
	return guidedSetupEntries[name] || guidedTemplates[name] != ""
}

const (
	guidesRepoURL    = "https://github.com/speakeasy-api/mcp-setup-docs"
	catalogueTreeURL = "https://github.com/speakeasy-api/aicp/tree/main/server/internal/mcpregistry/catalogue/entries/"

	sourceProviderDocs = "provider-documentation"

	transportStreamableHTTP = "streamable-http"
)

// installableURLs are the entry endpoints a guide must document. Entries
// built in tests without remote types fall back to every URL.
func (e catalogueEntry) installableURLs() []string {
	if e.Installable == nil {
		return e.URLs
	}
	return e.Installable
}

// documentsInstallable reports whether a guide remote can stand for the
// Streamable HTTP endpoint the dashboard installs. A remote with no transport
// is taken as Streamable HTTP, the schema's default use.
func (r guideRemote) documentsInstallable() bool {
	return r.Transport == "" || r.Transport == transportStreamableHTTP
}

// sourceRecord is one provenance record in a guide's meta.yaml.
type sourceRecord struct {
	Source     string `yaml:"source"`
	Locator    string `yaml:"locator"`
	Name       string `yaml:"name"`
	ObservedAt string `yaml:"observed_at"`
}

type guideOption struct {
	ID                 string `yaml:"id"`
	Kind               string `yaml:"kind"`
	ClientRegistration string `yaml:"client_registration"`
}

type guideRemote struct {
	ID        string `yaml:"id"`
	URL       string `yaml:"url"`
	Transport string `yaml:"transport"`
	// Authentication lists the credential option IDs this endpoint supports.
	Authentication []string       `yaml:"authentication"`
	Tenanted       bool           `yaml:"tenanted"`
	Provenance     []sourceRecord `yaml:"provenance"`
}

// guide is the part of an mcp-setup-docs guide's meta.yaml the audit reads.
// See schema/guide.v1.schema.json in that repository.
type guide struct {
	Slug string `yaml:"slug"`
	// Aliases are other names the guide is resolved by, including catalogue
	// entry names such as "com.datadoghq/mcp".
	Aliases         []string `yaml:"aliases"`
	Title           string   `yaml:"title"`
	AddServer       string   `yaml:"speakeasy_add_server"`
	CredentialSetup struct {
		Options []guideOption `yaml:"options"`
	} `yaml:"credential_setup"`
	Remotes    []guideRemote  `yaml:"remotes"`
	Provenance []sourceRecord `yaml:"provenance"`
}

// loadGuides reads every guides/<slug>/meta.yaml. A directory without one is
// not a published guide yet and is skipped; a file that does not parse fails
// the run. Finding no guides at all fails it too: it almost always means the
// wrong directory, and would make every catalogue entry look uncovered.
func loadGuides(fsys fs.FS) ([]guide, error) {
	dirs, err := fs.ReadDir(fsys, ".")
	if err != nil {
		return nil, fmt.Errorf("list guides: %w", err)
	}
	var guides []guide
	var errs []error
	for _, d := range dirs {
		if !d.IsDir() {
			continue
		}
		data, err := fs.ReadFile(fsys, path.Join(d.Name(), "meta.yaml"))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("read guide %s: %w", d.Name(), err))
			continue
		}
		var g guide
		if err := yaml.Unmarshal(data, &g); err != nil {
			errs = append(errs, fmt.Errorf("parse guide %s: %w", d.Name(), err))
			continue
		}
		if g.Slug == "" {
			g.Slug = d.Name()
		}
		if g.Title == "" {
			g.Title = g.Slug
		}
		guides = append(guides, g)
	}
	if len(errs) > 0 {
		return nil, errors.Join(errs...)
	}
	if len(guides) == 0 {
		return nil, errors.New("no setup guides found: expected <slug>/meta.yaml directories (pass the guides directory of an mcp-setup-docs checkout)")
	}
	return guides, nil
}

func (g guide) metaURL() string {
	return guidesRepoURL + "/blob/main/guides/" + g.Slug + "/meta.yaml"
}

// literalURLs are the guide's endpoints with no placeholder to fill in,
// including regional (tenanted) ones such as Datadog's sites.
func (g guide) literalURLs() []string {
	var urls []string
	for _, r := range g.Remotes {
		if !strings.ContainsAny(r.URL, "<>{}") {
			urls = append(urls, r.URL)
		}
	}
	return urls
}

// fixedURLs are the guide's endpoints that every reader shares: literal and
// not tenanted.
func (g guide) fixedURLs() []string {
	var urls []string
	for _, r := range g.Remotes {
		if !r.Tenanted && !strings.ContainsAny(r.URL, "<>{}") {
			urls = append(urls, r.URL)
		}
	}
	return urls
}

// tenanted reports whether any of the guide's endpoints is reader-specific.
// Tenanted guides always send readers to a custom remote by design.
func (g guide) tenanted() bool {
	for _, r := range g.Remotes {
		if r.Tenanted || strings.ContainsAny(r.URL, "<>{}") {
			return true
		}
	}
	return false
}

// docSources returns the guide's provider-documentation records, once per
// locator, keeping the oldest valid observation of each.
func (g guide) docSources() []sourceRecord {
	byLocator := map[string]sourceRecord{}
	var order []string
	add := func(records []sourceRecord) {
		for _, r := range records {
			if r.Source != sourceProviderDocs || r.Locator == "" {
				continue
			}
			prev, seen := byLocator[r.Locator]
			if !seen {
				order = append(order, r.Locator)
				byLocator[r.Locator] = r
				continue
			}
			t, ok := observedAt(r)
			if !ok {
				continue
			}
			if pt, pok := observedAt(prev); !pok || t.Before(pt) {
				byLocator[r.Locator] = r
			}
		}
	}
	add(g.Provenance)
	for _, r := range g.Remotes {
		add(r.Provenance)
	}
	out := make([]sourceRecord, 0, len(order))
	for _, l := range order {
		out = append(out, byLocator[l])
	}
	return out
}

// dynamicRegistration reports whether the guide documents OAuth dynamic
// client registration for any endpoint.
func (g guide) dynamicRegistration() bool {
	for _, o := range g.CredentialSetup.Options {
		if o.Kind == "oauth" && o.ClientRegistration == "dynamic" {
			return true
		}
	}
	return false
}

// remoteDynamicRegistration reports whether the guide documents OAuth dynamic
// client registration for one endpoint, using the credential options that
// endpoint lists. An endpoint that lists none falls back to the guide's
// options.
func (g guide) remoteDynamicRegistration(r guideRemote) bool {
	if len(r.Authentication) == 0 {
		return g.dynamicRegistration()
	}
	for _, o := range g.CredentialSetup.Options {
		if slices.Contains(r.Authentication, o.ID) && o.Kind == "oauth" && o.ClientRegistration == "dynamic" {
			return true
		}
	}
	return false
}

func observedAt(r sourceRecord) (time.Time, bool) {
	t, err := time.Parse(time.RFC3339, r.ObservedAt)
	if err != nil {
		return time.Time{}, false
	}
	return t, true
}

// catalogueEntry is the part of an entry's default version the audit reads.
type catalogueEntry struct {
	Name      string
	Title     string
	Published bool
	HasIcon   bool
	URLs      []string
	// Installable are the Streamable HTTP endpoints, the ones the dashboard
	// installs. Other transports (SSE) are optional for a guide to document.
	Installable []string
	// PrimaryURL is the endpoint the catalogue page looks guides up by; see
	// dashboardURL.
	PrimaryURL       string
	DocumentationURL string
	SupportsDCR      bool
	// AuthDiscoveryStatus is "complete" only when catalogue:discover
	// confirmed the auth fields. Without it, a missing supportsDcr means
	// unknown, not "no".
	AuthDiscoveryStatus string
	AuthSetup           string
}

// noDCRConfirmed reports whether the entry's missing supportsDcr is a
// confirmed "no": auth discovery completed, or the endpoint was reviewed as
// needing no auth at all (authSetup none, authDiscoveryStatus not_required).
func (e catalogueEntry) noDCRConfirmed() bool {
	if e.SupportsDCR {
		return false
	}
	return e.AuthDiscoveryStatus == "complete" || (e.AuthSetup == "none" && e.AuthDiscoveryStatus == "not_required")
}

func (e catalogueEntry) treeURL() string {
	return catalogueTreeURL + e.Name
}

// loadEntries reads the catalogue embedded in this checkout.
func loadEntries() ([]catalogueEntry, error) {
	entries, err := catalogue.Load()
	if err != nil {
		return nil, fmt.Errorf("load catalogue: %w", err)
	}
	out := make([]catalogueEntry, 0, len(entries))
	for _, e := range entries {
		ce, err := readEntryWithIcons(e.Name, e.Published, e.Default(), e.Icons.Light, e.ServerIcon)
		if err != nil {
			return nil, err
		}

		out = append(out, ce)
	}
	return out, nil
}

// guidedTemplates lists the templated endpoints the dashboard's guided
// setup resolves, by registry specifier. Keep in sync with
// client/dashboard/src/pages/catalog/snowflake-install.ts and the guided
// provider setup endpoint templates (used by account-provider.ts).
var guidedTemplates = map[string]string{
	"com.bamboohr/mcp":         "https://{your-subdomain}.bamboohr.com/api/mcp",
	"com.okta/managed-mcp":     "https://{yourOktaDomain}/mcp",
	"com.snowflake/cortex-mcp": "https://{account_url}/api/v2/databases/{mcp_database}/schemas/{mcp_schema}/mcp-servers/{mcp_server_name}",
}

func readEntryWithIcons(name string, published bool, record json.RawMessage, lightSVG, bundledPNG []byte) (catalogueEntry, error) {
	var rec struct {
		Server struct {
			Title string `json:"title"`
			Icons []struct {
				Src   string `json:"src"`
				Theme string `json:"theme"`
			} `json:"icons"`
			Remotes []struct {
				Type string `json:"type"`
				URL  string `json:"url"`
			} `json:"remotes"`
		} `json:"server"`
		Meta struct {
			Catalog struct {
				DocumentationURL    string `json:"documentationUrl"`
				SupportsDCR         bool   `json:"supportsDcr"`
				AuthDiscoveryStatus string `json:"authDiscoveryStatus"`
				AuthSetup           string `json:"authSetup"`
			} `json:"com.speakeasy.ai/catalog"`
		} `json:"_meta"`
	}
	if err := json.Unmarshal(record, &rec); err != nil {
		return catalogueEntry{}, fmt.Errorf("decode %s default version: %w", name, err)
	}
	urls := make([]string, 0, len(rec.Server.Remotes))
	var installable []string
	var primary string
	seen := map[string]bool{}
	for _, r := range rec.Server.Remotes {
		if r.URL == "" {
			continue
		}
		urls = append(urls, r.URL)
		if primary == "" && r.Type == transportStreamableHTTP && strings.HasPrefix(r.URL, "https://") {
			primary = r.URL
		}
		// Mirrors the dashboard's filterToHttpRemotes
		// (client/dashboard/src/pages/catalog/remotes.ts): Streamable HTTP
		// endpoints starting with https://, and the same URL listed twice
		// (header variants) counts once. A templated URL only counts when a
		// guided installer resolves it for this entry.
		if r.Type != transportStreamableHTTP || !strings.HasPrefix(r.URL, "https://") {
			continue
		}
		if strings.ContainsAny(r.URL, "{}") && guidedTemplates[name] != r.URL {
			continue
		}
		if key := normalURL(r.URL); !seen[key] {
			seen[key] = true
			installable = append(installable, r.URL)
		}
	}
	if installable == nil {
		// Nothing installable: keep an empty, non-nil list so the drift
		// check does not fall back to every URL.
		installable = []string{}
	}
	if primary == "" && len(urls) > 0 {
		primary = urls[0]
	}
	title := rec.Server.Title
	if title == "" {
		title = name
	}
	// The seed only injects the PNG into versions without server icons.
	// Otherwise the dashboard receives the first source, not a theme search.
	hasFallback := len(bundledPNG) > 0
	if icons := rec.Server.Icons; len(icons) > 0 {
		hasFallback = icons[0].Theme != "dark" && strings.TrimSpace(icons[0].Src) != ""
	}
	return catalogueEntry{
		Name:                name,
		Title:               title,
		Published:           published,
		HasIcon:             len(lightSVG) > 0 || hasFallback,
		URLs:                urls,
		Installable:         installable,
		PrimaryURL:          primary,
		DocumentationURL:    rec.Meta.Catalog.DocumentationURL,
		SupportsDCR:         rec.Meta.Catalog.SupportsDCR,
		AuthDiscoveryStatus: rec.Meta.Catalog.AuthDiscoveryStatus,
		AuthSetup:           rec.Meta.Catalog.AuthSetup,
	}, nil
}

// normalURL is the endpoint comparison key the product uses to look up a
// guide (the setup-docs SDK's NormalizeURL). The path keeps its escaping, so
// /a%2Fb and /a/b stay different. Other equivalent spellings may not pair by
// endpoint alone; a guide alias still establishes identity.
func normalURL(raw string) string {
	return setupguides.NormalizeURL(raw)
}

// site is the registrable domain of a host, so docs.example.com and
// www.example.com count as the same site.
func site(host string) string {
	host = strings.TrimSuffix(strings.ToLower(host), ".")
	s, err := publicsuffix.EffectiveTLDPlusOne(host)
	if err != nil {
		return host
	}
	return s
}

// pairing links guides and catalogue entries that describe the same server.
type pairing struct {
	guidesByEntry map[string][]guide
	entriesBySlug map[string][]catalogueEntry
}

// pair matches a guide and an entry when the guide lists the entry's name as
// an alias or when they share an endpoint URL. An endpoint that moved without
// an alias does not pair, so it shows up as a coverage gap rather than drift.
func pair(guides []guide, entries []catalogueEntry) pairing {
	p := pairing{guidesByEntry: map[string][]guide{}, entriesBySlug: map[string][]catalogueEntry{}}
	for _, g := range guides {
		urls := map[string]bool{}
		for _, u := range g.literalURLs() {
			urls[normalURL(u)] = true
		}
		for _, e := range entries {
			matched := slices.Contains(g.Aliases, e.Name)
			for _, u := range e.URLs {
				if urls[normalURL(u)] {
					matched = true
					break
				}
			}
			if matched {
				p.guidesByEntry[e.Name] = append(p.guidesByEntry[e.Name], g)
				p.entriesBySlug[g.Slug] = append(p.entriesBySlug[g.Slug], e)
			}
		}
	}
	return p
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
