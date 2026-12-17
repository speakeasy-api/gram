package main

import (
	"fmt"
	"net/url"
	"slices"
	"sort"
	"strings"
	"time"
)

// Checks, in the order their tickets are filed when a run has more findings
// than its cap. Disagreements and broken links mislead readers today;
// revalidation and coverage are housekeeping.
const (
	checkDrift        = "drift"
	checkDocLinks     = "doc-links"
	checkRevalidation = "revalidation"
	checkCoverage     = "coverage"
)

var checkOrder = map[string]int{checkDrift: 0, checkDocLinks: 1, checkRevalidation: 2, checkCoverage: 3}

// checkLabels maps each check to the Linear label its tickets carry, next to
// labelAudit.
var checkLabels = map[string]string{
	checkDrift:        "catalogue-drift",
	checkDocLinks:     "catalogue-doc-links",
	checkRevalidation: "catalogue-revalidation",
	checkCoverage:     "catalogue-coverage",
}

// finding is one problem that needs a ticket.
type finding struct {
	Check string
	// Subject names what the finding is about, e.g. "guide:atlassian" or
	// "entry:app.linear/mcp". Check and Subject together are the ticket's
	// dedupe key.
	Subject string
	Title   string
	// Body is the ticket description, without the audit footer.
	Body string
	// Rank orders findings within a check.
	Rank string
}

func (f finding) Key() string {
	return f.Check + ":" + f.Subject
}

func sortFindings(fs []finding) {
	sort.SliceStable(fs, func(i, j int) bool {
		a, b := fs[i], fs[j]
		if checkOrder[a.Check] != checkOrder[b.Check] {
			return checkOrder[a.Check] < checkOrder[b.Check]
		}
		if a.Rank != b.Rank {
			return a.Rank < b.Rank
		}
		return a.Subject < b.Subject
	})
}

// revalidationFindings asks for a guide to be re-checked when its oldest
// provider documentation was last observed staleAfter ago or more.
func revalidationFindings(guides []guide, now time.Time, staleAfter time.Duration) []finding {
	var out []finding
	for _, g := range guides {
		var stale []sourceRecord
		var oldest time.Time
		for _, r := range g.docSources() {
			t, ok := observedAt(r)
			if !ok || now.Sub(t) < staleAfter {
				continue
			}
			stale = append(stale, r)
			if oldest.IsZero() || t.Before(oldest) {
				oldest = t
			}
		}
		if len(stale) == 0 {
			continue
		}
		days := int(staleAfter.Hours() / 24)
		var b strings.Builder
		fmt.Fprintf(&b, "The [%s setup guide](%s) relies on provider documentation that was last checked on %s, %d days ago.\n\n",
			g.Title, g.metaURL(), oldest.Format(time.DateOnly), int(now.Sub(oldest).Hours()/24))
		b.WriteString("Re-read these sources, update the guide wherever the provider's setup has changed, and refresh `observed_at` on each source you checked:\n\n")
		for _, r := range stale {
			t, _ := observedAt(r)
			fmt.Fprintf(&b, "- %s, checked %s\n", linkText(r.Name, r.Locator), t.Format(time.DateOnly))
		}
		fmt.Fprintf(&b, "\nSources are flagged once they are %d days old.", days)
		out = append(out, finding{
			Check:   checkRevalidation,
			Subject: "guide:" + g.Slug,
			Title:   "Revalidate the " + g.Title + " setup guide",
			Body:    b.String(),
			Rank:    oldest.UTC().Format("2006-01-02T15:04:05.000000000Z"),
		})
	}
	return out
}

// driftFindings reports published entries whose setup guide disagrees with
// them: an endpoint the guide does not document, a different client
// registration method, or a guide that sends readers to a custom remote.
func driftFindings(entries []catalogueEntry, p pairing) []finding {
	var out []finding
	for _, e := range entries {
		guides := p.guidesByEntry[e.Name]
		if !e.Published || len(guides) == 0 {
			continue
		}
		var problems []string
		for _, g := range guides {
			// Only the entry's Streamable HTTP endpoints must be documented,
			// and only by a guide remote that is not on another transport:
			// an SSE remote at the same URL is not the endpoint the
			// dashboard installs, and an entry's SSE endpoint is optional.
			documented := map[string]guideRemote{}
			for _, r := range g.Remotes {
				if r.documentsInstallable() {
					documented[normalURL(r.URL)] = r
				}
			}
			ref := fmt.Sprintf("[%s guide](%s)", g.Title, g.metaURL())
			for _, u := range e.installableURLs() {
				r, ok := documented[normalURL(u)]
				if !ok {
					// Paired by alias only: the endpoint discrepancy is the
					// finding, and the guide says nothing about how this
					// endpoint registers clients.
					problems = append(problems, fmt.Sprintf("The entry serves `%s`, which the %s does not document.", u, ref))
					continue
				}
				// supportsDcr is only ever written as true, so its absence is
				// a confirmed "no" only after completed discovery or a
				// reviewed no-auth endpoint. Otherwise it is unknown and not
				// a disagreement.
				switch dynamic := g.remoteDynamicRegistration(r); {
				case e.SupportsDCR && !dynamic:
					problems = append(problems, fmt.Sprintf("The entry sets `supportsDcr`, but the %s does not document dynamic client registration for `%s`.", ref, u))
				case dynamic && e.noDCRConfirmed() && e.AuthDiscoveryStatus == "complete":
					problems = append(problems, fmt.Sprintf("The %s documents dynamic client registration for `%s`, but the entry's completed auth discovery found none (`supportsDcr` is not set).", ref, u))
				case dynamic && e.noDCRConfirmed():
					problems = append(problems, fmt.Sprintf("The %s documents dynamic client registration for `%s`, but the entry records it as needing no auth (`authSetup: none`).", ref, u))
				}
			}
			if g.AddServer == "custom-remote" && !g.tenanted() {
				problems = append(problems, fmt.Sprintf("The %s tells readers to add a custom remote (`speakeasy_add_server: custom-remote`), but the entry is published in the catalogue.", ref))
			}
		}
		if len(problems) == 0 {
			continue
		}
		var b strings.Builder
		fmt.Fprintf(&b, "The [%s catalogue entry](%s) (`%s`) and its setup guide disagree:\n\n", e.Title, e.treeURL(), e.Name)
		for _, p := range problems {
			b.WriteString("- " + p + "\n")
		}
		b.WriteString("\nWork out which side is current from the provider's documentation (`mise run catalogue:discover` checks the live auth metadata), then fix the other. Catalogue changes follow the `authoring-catalogue-entries` skill in aicp.")
		out = append(out, finding{
			Check:   checkDrift,
			Subject: "entry:" + e.Name,
			Title:   "Reconcile the " + e.Title + " catalogue entry with its setup guide",
			Body:    b.String(),
			Rank:    e.Name,
		})
	}
	return out
}

// setupBeyondSignIn lists entries that support dynamic client registration
// but still need setup before signing in works, with the reason. The
// catalogue does not record such prerequisites, so they are listed here.
var setupBeyondSignIn = map[string]string{
	"aws.api/mcp": "users must grant OAuth permissions to their IAM role or user first",
}

// coverageFindings reports published entries without a setup guide, and
// guides for a shared endpoint that the catalogue does not serve. An entry
// that supports dynamic client registration installs with a plain sign-in,
// so it has nothing for a guide to explain and is not a gap, unless it is
// listed in setupBeyondSignIn.
func coverageFindings(guides []guide, entries []catalogueEntry, p pairing) []finding {
	var out []finding
	for _, e := range entries {
		setup, needsSetup := setupBeyondSignIn[e.Name]
		if !e.Published || (e.SupportsDCR && !needsSetup) || len(p.guidesByEntry[e.Name]) > 0 {
			continue
		}
		body := fmt.Sprintf("[%s](%s) (`%s`) is published in the MCP catalogue, but no setup guide in [mcp-setup-docs](%s) matches it: no matching alias or endpoint found (%s).\n\nWrite a guide for it, following that repository's guide workflow. If a guide already covers this server under another endpoint, add `%s` to its `aliases` and update its endpoint.",
			e.Title, e.treeURL(), e.Name, guidesRepoURL, codeList(e.URLs), e.Name)
		if e.speakeasyHosted() {
			body = fmt.Sprintf("[%s](%s) (`%s`) is published in the MCP catalogue and served from Speakeasy's hosted catalogue (%s), but no setup guide in [mcp-setup-docs](%s) documents it.\n\nWrite a guide for Speakeasy's hosted server, following that repository's guide workflow; the Microsoft 365 guide is an example. A guide for the provider's own MCP server documents a different server, so do not alias it to this entry or change this entry's endpoint to match it. `%s` is only reachable on Speakeasy's network, so it not resolving publicly does not mean the endpoint is broken.",
				e.Title, e.treeURL(), e.Name, codeList(e.URLs), guidesRepoURL, catalogueDomain)
		}
		if needsSetup {
			body += "\n\nSigning in is not enough on its own: " + setup + ". The guide should cover that step."
		}
		out = append(out, finding{
			Check:   checkCoverage,
			Subject: "entry:" + e.Name,
			Title:   "Write a setup guide for " + e.Title,
			Body:    body,
			Rank:    "entry:" + e.Name,
		})
	}
	for _, g := range guides {
		fixed := g.fixedURLs()
		if len(fixed) == 0 || g.AddServer == "custom-remote" {
			continue
		}
		var hidden []string
		published := false
		for _, e := range p.entriesBySlug[g.Slug] {
			if e.Published {
				published = true
			} else {
				hidden = append(hidden, e.Name)
			}
		}
		if published {
			continue
		}
		var b strings.Builder
		title := "Publish the " + g.Title + " catalogue entry"
		if len(hidden) > 0 {
			fmt.Fprintf(&b, "The [%s setup guide](%s) documents a shared endpoint (%s), but its catalogue entry (%s) is not published, so readers cannot find it.", g.Title, g.metaURL(), codeList(fixed), codeList(hidden))
		} else {
			title = "Match the " + g.Title + " setup guide to a catalogue entry"
			fmt.Fprintf(&b, "The [%s setup guide](%s) documents a shared endpoint (%s), but no MCP catalogue entry matches it: no matching alias or endpoint found.", g.Title, g.metaURL(), codeList(fixed))
		}
		if g.AddServer == "catalog" || g.AddServer == "auto" {
			fmt.Fprintf(&b, " The guide sets `speakeasy_add_server: %s`, so readers may look for it in the catalogue.", g.AddServer)
		}
		if len(hidden) > 0 {
			b.WriteString("\n\nPublish the entry if it is ready, following the `authoring-catalogue-entries` skill in aicp, or set `speakeasy_add_server: custom-remote` in the guide if it should stay out of the catalogue.")
		} else {
			b.WriteString("\n\nFirst check whether a catalogue entry already serves this provider under another endpoint, for example after the provider moved its endpoint. If one does, add the entry's name to the guide's `aliases` and reconcile the endpoint on whichever side is out of date. Only if none exists, add a catalogue entry following the `authoring-catalogue-entries` skill in aicp, or set `speakeasy_add_server: custom-remote` in the guide if it should stay out of the catalogue.")
		}
		out = append(out, finding{
			Check:   checkCoverage,
			Subject: "guide:" + g.Slug,
			Title:   title,
			Body:    b.String(),
			Rank:    "guide:" + g.Slug,
		})
	}
	return out
}

// docLinkFindings reports documentation links that are gone (404 or 410) or
// now redirect to a different site.
func docLinkFindings(guides []guide, entries []catalogueEntry, results map[string]linkResult) []finding {
	var out []finding
	for _, g := range guides {
		var lines []string
		for _, r := range g.docSources() {
			if line, bad := badLinkLine(results[r.Locator]); bad {
				lines = append(lines, line)
			}
		}
		if len(lines) == 0 {
			continue
		}
		body := fmt.Sprintf("Documentation sources in the [%s setup guide](%s) no longer resolve:\n\n%s\n\nFind each page's current location and update its `locator` (and `observed_at`), or remove the source if the provider no longer publishes it.",
			g.Title, g.metaURL(), strings.Join(lines, "\n"))
		out = append(out, finding{
			Check:   checkDocLinks,
			Subject: "guide:" + g.Slug,
			Title:   "Fix documentation links in the " + g.Title + " setup guide",
			Body:    body,
			Rank:    "guide:" + g.Slug,
		})
	}
	for _, e := range entries {
		if e.DocumentationURL == "" {
			continue
		}
		line, bad := badLinkLine(results[e.DocumentationURL])
		if !bad {
			continue
		}
		body := fmt.Sprintf("The documentation URL of the [%s catalogue entry](%s) (`%s`) no longer resolves:\n\n%s\n\nPoint `documentationUrl` at the provider's current page, following the `authoring-catalogue-entries` skill in aicp.",
			e.Title, e.treeURL(), e.Name, line)
		out = append(out, finding{
			Check:   checkDocLinks,
			Subject: "entry:" + e.Name,
			Title:   "Fix the documentation link for the " + e.Title + " catalogue entry",
			Body:    body,
			Rank:    "entry:" + e.Name,
		})
	}
	return out
}

// docLinks lists every documentation URL the link check fetches, once each.
func docLinks(guides []guide, entries []catalogueEntry) []string {
	var urls []string
	for _, g := range guides {
		for _, r := range g.docSources() {
			if isWebURL(r.Locator) {
				urls = append(urls, r.Locator)
			}
		}
	}
	for _, e := range entries {
		if isWebURL(e.DocumentationURL) {
			urls = append(urls, e.DocumentationURL)
		}
	}
	slices.Sort(urls)
	return slices.Compact(urls)
}

// isWebURL reports whether s is an absolute http(s) URL with a host.
func isWebURL(s string) bool {
	u, err := url.Parse(s)
	if err != nil {
		return false
	}
	scheme := strings.ToLower(u.Scheme)
	return (scheme == "http" || scheme == "https") && u.Hostname() != ""
}

func badLinkLine(r linkResult) (string, bool) {
	switch r.Status {
	case linkBroken:
		return fmt.Sprintf("- `%s` returns %d", r.URL, r.Code), true
	case linkMoved:
		return fmt.Sprintf("- `%s` now redirects to another site: `%s`", r.URL, r.Final), true
	case linkOK, linkUnverified:
		return "", false
	}
	return "", false
}

func linkText(name, locator string) string {
	if name == "" {
		return "<" + locator + ">"
	}
	return "[" + name + "](" + locator + ")"
}

// catalogueDomain serves Speakeasy's hosted MCP servers. It matches the
// server's default GRAM_REMOTE_MCP_CATALOG_DOMAIN (server/cmd/gram/flags_catalog.go).
const catalogueDomain = "catalog.speakeasy.com"

// speakeasyHosted reports whether any of the entry's endpoints is served from
// Speakeasy's hosted catalogue rather than by the provider.
func (e catalogueEntry) speakeasyHosted() bool {
	for _, raw := range e.URLs {
		u, err := url.Parse(raw)
		if err != nil {
			continue
		}
		host := strings.ToLower(u.Hostname())
		if host == catalogueDomain || strings.HasSuffix(host, "."+catalogueDomain) {
			return true
		}
	}
	return false
}

// pinnedSubject is the dedupe subject of the pinned-module finding. It is
// one finding however many guides lag, since one module bump fixes them all,
// and it names no version so an open ticket is not filed again after a bump
// that still lags.
const pinnedSubject = "module:mcp-setup-docs/go"

// pinnedFindings reports published entries whose catalogue page would show
// a setup guide that mcp-setup-docs publishes, but the module version pinned
// in go.mod does not resolve it for them. resolve returns the guide slugs the
// pinned module finds for an entry. Entries with guided setup are skipped:
// their page never shows the guide card.
func pinnedFindings(entries []catalogueEntry, p pairing, resolve func(catalogueEntry) []string, version string) []finding {
	// The catalogue page decides guided setup by endpoint, so another listing
	// of a guided entry's endpoint is guided too.
	guidedURLs := map[string]bool{}
	for _, e := range entries {
		if hasGuidedSetup(e.Name) {
			for _, u := range e.installableURLs() {
				guidedURLs[normalURL(u)] = true
			}
		}
	}
	guided := func(e catalogueEntry) bool {
		if hasGuidedSetup(e.Name) {
			return true
		}
		for _, u := range e.installableURLs() {
			if guidedURLs[normalURL(u)] {
				return true
			}
		}
		return false
	}
	var lines []string
	for _, e := range entries {
		live := p.guidesByEntry[e.Name]
		if !e.Published || len(live) == 0 || guided(e) {
			continue
		}
		pinned := resolve(e)
		for _, g := range live {
			if !g.findsOnDashboard(e) || slices.Contains(pinned, g.Slug) {
				continue
			}
			lines = append(lines, fmt.Sprintf("- [%s](%s) (`%s`): the [%s guide](%s)", e.Title, e.treeURL(), e.Name, g.Title, g.metaURL()))
		}
	}
	if len(lines) == 0 {
		return nil
	}
	var b strings.Builder
	fmt.Fprintf(&b, "The dashboard reads setup guides from the `%s` module that aicp pins in `go.mod`, currently `%s`. For these published entries, that version does not resolve the guide mcp-setup-docs now publishes, looking it up the way the catalogue page does (by entry name and primary endpoint), so their catalogue pages don't link it:\n\n%s\n\n", modulePath, version, strings.Join(lines, "\n"))
	fmt.Fprintf(&b, "In [mcp-setup-docs](%s), merge the open `Go module regen` PR (or run that workflow) so `go/` embeds the current guides; `Go module release` then tags a new `go/v*` version. Bump aicp's `go.mod` and `setupguides.PinnedVersion` to it together (`go-module-consumer-bump` opens that PR).\n\nIf an entry is still listed after a bump, first check whether that release embeds its guide under `go/generated/guides/`: a guide merged after the release was cut needs the next release, not a guide change. Only if the release embeds the guide does it fail to match the entry; then add the entry's name to the guide's `aliases`. The audit run summary shows the current list while this ticket is open. Close this ticket once the summary shows no entries; closing it earlier files a new one on the next run.", guidesRepoURL)
	return []finding{{
		Check:   checkCoverage,
		Subject: pinnedSubject,
		Title:   "Bump the pinned setup guides module so catalogue pages show current guides",
		Body:    b.String(),
		// Sorts first within coverage: one bump fixes every guide listed.
		Rank: "",
	}}
}

// iconFindings checks Git sources only. It doesn't fetch vendor images or
// infer that a stored icon carried forward in one environment is missing.
func iconFindings(entries []catalogueEntry) []finding {
	var out []finding
	for _, e := range entries {
		if !e.Published || e.HasIcon {
			continue
		}
		out = append(out, finding{
			Check:   checkCoverage,
			Subject: "icon:" + e.Name,
			Title:   "Add a catalogue icon for " + e.Title,
			Body:    fmt.Sprintf("[%s](%s) (`%s`) has no default icon in Git. Follow `authoring-catalogue-entries` to add a verified vendor mark and check it on light and dark tiles. Reuse any open entry PR. If no suitable artwork is available, record where you looked and leave this ticket open. Completing it while the icon is missing lets the next audit file it again.", e.Title, e.treeURL(), e.Name),
			Rank:    "icon:" + e.Name,
		})
	}
	return out
}

func codeList(items []string) string {
	quoted := make([]string, 0, len(items))
	for _, s := range items {
		quoted = append(quoted, "`"+s+"`")
	}
	return strings.Join(quoted, ", ")
}
