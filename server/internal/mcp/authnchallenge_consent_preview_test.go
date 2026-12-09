package mcp

import (
	"bytes"
	"encoding/json"
	"fmt"
	"html/template"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/consentpage"
	"github.com/speakeasy-api/gram/server/internal/mcp/mcproute"
)

func TestConsentPageClientProvenance(t *testing.T) {
	t.Parallel()

	longName := strings.Repeat("界", 64) + " suffix"
	longOrigin := "https://" + strings.Repeat("a", 60) + "." + strings.Repeat("b", 60) + ".example.test:8443"
	longRedirect := longOrigin + "/callback?value=" + strings.Repeat("x", 128) + "&mode=web"
	unicodeOrigin := "https://bücher.example:8443"
	exactBudgetUnicodeRedirect := unicodeOrigin + "/callback?value=" + strings.Repeat("x", 53)
	longUnicodeRedirect := unicodeOrigin + "/callback?value=" + strings.Repeat("x", 128)
	oversizedOrigin := "https://app.example.com:" + strings.Repeat("8", 4096)
	longNativeScheme := "com.example." + strings.Repeat("a", 100) + ".app"
	oversizedNativeScheme := "com.example." + strings.Repeat("a", 512) + ".distinguishing-app"
	loopbackRedirect := "http://127.0.0.1:3118/callback?value=" + strings.Repeat("a", 512)

	for _, tt := range []struct {
		name, redirect, redirectPreview, verifiedOrigin, clientName, displayName string
		inspect, firstParty, focused                                             bool
	}{
		{name: "web", redirect: "https://app.example.com/oauth/callback?source=mcp&mode=web"},
		{name: "issuer-owner registration with padded name", clientName: strings.Repeat(" ", 96) + "Operator-chosen name", displayName: "Operator-chosen name", redirect: "https://operator.example.com/callback"},
		{name: "client name with interior spacing", clientName: "Example" + strings.Repeat(" ", 96) + "Client", displayName: "Example Client", redirect: "https://app.example.com/callback", focused: true},
		{name: "client name with only whitespace", clientName: " \t \n", displayName: "No usable name provided", redirect: "https://app.example.com/callback"},
		{name: "web with long callback host", redirect: longRedirect, redirectPreview: longOrigin + "/…"},
		{name: "focused gateway", redirect: longRedirect, redirectPreview: longOrigin + "/…", clientName: longName, focused: true},
		{name: "web with short Unicode callback", redirect: unicodeOrigin + "/callback"},
		{name: "web with Unicode callback at preview limit", redirect: exactBudgetUnicodeRedirect},
		{name: "focused gateway with Unicode callback at preview limit", redirect: exactBudgetUnicodeRedirect, focused: true},
		{name: "web with long Unicode callback", redirect: longUnicodeRedirect, redirectPreview: string([]rune(longUnicodeRedirect)[:96]) + "…"},
		{name: "oversized authority without suffix", redirect: oversizedOrigin, redirectPreview: oversizedOrigin[:272] + "…"},
		{name: "oversized authority with suffix", redirect: oversizedOrigin + "/callback?mode=web", redirectPreview: oversizedOrigin[:272] + "…", focused: true},
		{name: "native custom scheme", redirect: "com.example.app:/oauth/callback"},
		{name: "native callback authority", redirect: longNativeScheme + "://app-one.example.test:8443/callback", redirectPreview: longNativeScheme + "://app-one.example.test:8443/…"},
		{name: "native callback authority with oversized scheme", redirect: oversizedNativeScheme + "://app-two.example.test:8443/callback", redirectPreview: oversizedNativeScheme[:31] + "…" + oversizedNativeScheme[len(oversizedNativeScheme)-32:] + "://app-two.example.test:8443/cal…", focused: true},
		{name: "long native scheme", redirect: longNativeScheme + ":/oauth/callback", redirectPreview: longNativeScheme + ":/…"},
		{name: "oversized native scheme", redirect: oversizedNativeScheme + ":/oauth/callback", redirectPreview: oversizedNativeScheme[:238] + "…" + oversizedNativeScheme[len(oversizedNativeScheme)-32:] + ":", focused: true},
		{name: "verified origin with native loopback", redirect: loopbackRedirect, redirectPreview: loopbackRedirect[:96] + "…", verifiedOrigin: "client.example.com", clientName: longName},
		{name: "dashboard inspect", redirect: "https://dashboard.example.com/callback", inspect: true},
		{name: "first-party connection", firstParty: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			clientName := tt.clientName
			if clientName == "" {
				clientName = "Example <Client>"
			}
			account := "reviewer@example.test"
			if tt.focused {
				account = strings.Repeat("a", 96) + "@example.test"
			}
			data := consentTemplateData{
				ClientName:             clientName,
				ClientIDOrigin:         tt.verifiedOrigin,
				RedirectURI:            tt.redirect,
				DashboardInspectClient: tt.inspect,
				FirstParty:             tt.firstParty,
				MCPSlug:                "example-server",
				MCPRouteBase:           mcproute.MCP,
				SubjectDisplay:         account,
			}
			if tt.focused {
				data.Gateway = &gatewayConsentView{Focus: &gatewayServer{Name: "Example member", Status: gatewayServerNotConnected, cardIDs: []string{"example-service"}}}
			} else if !tt.firstParty {
				data.RemoteSessionCards = []remoteSessionCard{{IssuerDisplay: "Example service", Connected: true}}
				data.SessionDurationOptions = []sessionDurationOption{{Hours: 24, Label: "1 day"}}
			}
			var page bytes.Buffer
			require.NoError(t, consentTemplate.Execute(&page, data))

			// The decision information belongs in the header, outside any disclosure.
			_, afterHeader, ok := strings.Cut(page.String(), "<header ")
			require.True(t, ok)
			header, _, ok := strings.Cut(afterHeader, "</header>")
			require.True(t, ok)
			require.NotContains(t, header, ">Configuration</span")
			if tt.clientName == longName {
				require.Contains(t, header, "<span>"+strings.Repeat("界", 64)+"…</span>")
				require.Regexp(t, `Show full client name</summary>\s*<div class="mt-1">`+longName+`</div>\s*</details>`, header)
			} else {
				require.NotContains(t, header, "Show full client name")
			}
			if !tt.firstParty {
				displayName := tt.displayName
				if displayName == "" {
					displayName = clientName
				}
				escapedName := template.HTMLEscapeString(displayName)
				require.Contains(t, header, escapedName)
				require.Equal(t, 1, strings.Count(page.String(), escapedName), "the name should appear only in the header")
				if tt.focused {
					require.Contains(t, header, "Redirect after gateway approval")
					require.NotContains(t, header, "Will redirect to")
				} else {
					require.Contains(t, header, "Will redirect to")
				}
				escapedRedirect := template.HTMLEscapeString(tt.redirect)
				if tt.redirectPreview != "" {
					require.Contains(t, header, "<span>"+tt.redirectPreview+"</span>")
					_, disclosure, ok := strings.Cut(header, "Show full redirect address</summary>")
					require.True(t, ok)
					require.Contains(t, disclosure, `<div class="mt-1">`+escapedRedirect+`</div>`)
				} else {
					require.NotContains(t, header, "Show full redirect address")
					require.Contains(t, header, "<span>"+escapedRedirect+"</span>")
				}
			} else {
				require.NotContains(t, header, "Client name")
				require.NotContains(t, header, "Will redirect to")
			}
			if tt.inspect || tt.firstParty {
				require.NotContains(t, header, "(unverified)")
			} else {
				require.Contains(t, header, "Client name (unverified)")
			}
			if tt.verifiedOrigin != "" {
				require.Contains(t, header, "Client verified from")
				require.Contains(t, header, tt.verifiedOrigin)
			} else {
				require.NotContains(t, header, "Client verified from")
			}
			require.Contains(t, page.String(), account)
			switch {
			case tt.focused:
				require.Regexp(t, `(?s)<p class="[^"]*\bbreak-words\b[^"]*">\s*<span data-consent-subject-mode>Signing in as</span>`, page.String())
				require.Contains(t, page.String(), "finish giving the client access")
				require.NotContains(t, page.String(), ">Configuration</span")
			case !tt.firstParty:
				require.Contains(t, page.String(), "to approve access for the client")
				require.Contains(t, page.String(), ">Configuration</span")
			}
		})
	}
}

// TestConsentPagePreview renders every shape of the consent page, asserting
// only that each one executes — the fixtures are the catalogue of states the
// page has to hold up in, and a new state belongs here before it ships.
//
// It doubles as the visual-review aid: point GRAM_CONSENT_PREVIEW_DIR at a
// directory and the rendered pages land there instead of in a temp dir.
//
//	GRAM_CONSENT_PREVIEW_DIR=/tmp/consent go test ./internal/mcp/ -run TestConsentPagePreview
//
// then serve that directory and open index.html.
func TestConsentPagePreview(t *testing.T) {
	t.Parallel()

	outDir := os.Getenv("GRAM_CONSENT_PREVIEW_DIR")
	if outDir == "" {
		outDir = t.TempDir()
	}

	base := consentTemplateData{
		ClientName:     "Claude Code",
		MCPSlug:        "speakeasy-team-datadog",
		MCPRouteBase:   mcproute.MCP,
		State:          "12b256a1-a7b9-44f7-af8b-0ce000000000",
		CSRFToken:      "csrf",
		SubjectDisplay: "adam@speakeasy.com",
		RedirectURI:    "http://localhost:3118/callback",
		ScriptURL:      "/consent-page.js",
		ConsentEnabled: true,
		SessionDurationOptions: []sessionDurationOption{
			{Hours: 24, Label: "1 day"},
			{Hours: 336, Label: "2 weeks (maximum)", Selected: true},
		},
	}

	connectedCard := remoteSessionCard{
		ClientID:      "client-datadog",
		IssuerSlug:    "datadog",
		IssuerDisplay: "mcp.datadoghq.com",
		Connected:     true,
		CanRefresh:    true,
	}
	expiredCard := remoteSessionCard{
		ClientID:      "client-jira",
		IssuerSlug:    "jira",
		IssuerDisplay: "Atlassian Jira",
		Expired:       true,
	}
	disconnectedCard := remoteSessionCard{
		ClientID:      "client-slack",
		IssuerSlug:    "slack",
		IssuerDisplay: "Slack",
	}

	chainedCard := func(check, message string) remoteSessionCard {
		return remoteSessionCard{
			ClientID:      "client-supabase",
			IssuerSlug:    "supabase",
			IssuerDisplay: "Supabase",
			Chained:       true,
			ChainCheck:    check,
			ChainMessage:  message,
		}
	}

	withIsland := func(d consentTemplateData) consentTemplateData {
		d.ShowToolsIsland = true
		d.ConsentToolsURL = "/mcp/example/connect/mcp"
		d.ConsentToolsScriptURL = "/consent-tools.js"
		return d
	}
	withCards := func(d consentTemplateData, cards ...remoteSessionCard) consentTemplateData {
		d.RemoteSessionCards = cards
		for _, c := range cards {
			if c.Connected || c.ChainCheck == chainCheckConnected {
				d.ConnectedCardCount++
			}
		}
		return d
	}

	variants := []struct {
		name string
		data consentTemplateData
	}{
		{"no-services", base},
		{"tool-definition-diff", func() consentTemplateData {
			d := withIsland(base)
			d.ClientName = "Coding assistant"
			d.MCPSlug = "team-tools"
			before := &connectionCatalog{Tools: []*toolListEntry{
				{Name: "issues--search", Description: "Search issues by title", InputSchema: json.RawMessage(`{"type":"object","properties":{"query":{"type":"string"},"limit":{"type":"integer","maximum":10}},"required":["query"]}`)},
				{Name: "issues--archive", Description: "Archive a resolved issue", InputSchema: json.RawMessage(`{"type":"object","properties":{"id":{"type":"string"}},"required":["id"]}`)},
			}}
			var inventory consentToolInventory
			for _, tool := range []*toolListEntry{
				{Name: "issues--search", Description: "Search issues by title and description", InputSchema: json.RawMessage(`{"type":"object","properties":{"query":{"type":"string"},"limit":{"type":"integer","maximum":100}},"required":["query"]}`)},
				{Name: "issues--assign", Description: "Assign an issue to a team member", InputSchema: json.RawMessage(`{"type":"object","properties":{"id":{"type":"string"},"assignee":{"type":"string"}},"required":["id","assignee"]}`)},
			} {
				inventory.Tools = append(inventory.Tools, consentInventoryTool{Name: tool.Name, Definition: tool, DefinitionHash: consentEvidenceHash(tool)})
			}
			changes, err := compareCatalogInventory(before, inventory)
			require.NoError(t, err)
			d.CatalogChanges = &changes
			return d
		}()},

		{"no-services-tool-picker", withIsland(base)},
		{"single-service-connected", withIsland(withCards(base, connectedCard))},
		// The only way a single unlinked service renders at all: auto-connect
		// already fired and the upstream leg was denied or failed, so the latch
		// keeps the user on a page they can act on. A first visit 303s straight
		// to the provider and never reaches the template.
		{"single-service-auto-connect-failed", func() consentTemplateData {
			d := withCards(base, disconnectedCard)
			d.ConsentEnabled = false
			return d
		}()},
		{"multi-service-mixed", withIsland(withCards(base, connectedCard, expiredCard, disconnectedCard))},
		// The script settles a pending check in place; a static preview has no
		// server to answer it, so the pending card reads neutral.
		{"identity-chained-pending", withIsland(withCards(base, connectedCard, chainedCard(chainCheckPending, "")))},
		{"identity-chained-connected", withIsland(withCards(base, connectedCard, chainedCard(chainCheckConnected, "")))},
		{"identity-chained-rejected", withIsland(withCards(base, connectedCard, chainedCard(chainCheckRejected, "Supabase didn't accept your identity provider sign-in. Ask your administrator, or use your own Supabase account.")))},
		{"loopback-warning", func() consentTemplateData {
			d := withIsland(withCards(base, connectedCard))
			d.ClientIDOrigin = "claude.ai"
			d.LoopbackRedirectWarning = true
			return d
		}()},
		{"first-party-incomplete", func() consentTemplateData {
			d := withCards(base, connectedCard, disconnectedCard)
			d.FirstParty = true
			d.ClientName = "Speakeasy"
			d.RedirectURI = ""
			d.SessionDurationOptions = nil
			return d
		}()},
		{"first-party-auto-close", func() consentTemplateData {
			d := withCards(base, connectedCard)
			d.FirstParty = true
			d.ClientName = "Speakeasy"
			d.RedirectURI = ""
			d.SessionDurationOptions = nil
			d.AutoClose = true
			return d
		}()},
		{"agent-selection", func() consentTemplateData {
			d := withIsland(withCards(base, connectedCard))
			d.AgentSelectionEnabled = true
			d.AgentOptions = []consentAgentOption{
				{ID: "01998c1e-0000-7000-8000-000000000001", Name: "Build agent"},
				{ID: "01998c1e-0000-7000-8000-000000000002", Name: "Support triage agent"},
			}
			d.AgentSetupURL = "https://app.example.com/example/agent-management"
			return d
		}()},
		{"agent-selection-no-eligible-agents", func() consentTemplateData {
			d := withIsland(base)
			d.AgentSelectionEnabled = true
			d.AgentSetupURL = "https://app.example.com/example/agent-management"
			return d
		}()},
	}

	// The stylesheet's @font-face urls point at the server's font route, which
	// nothing serves here — copy the embedded files to that path under the
	// output directory so a plain static server resolves them.
	fontDir := filepath.Join(outDir, "mcp", "consent-fonts")
	require.NoError(t, os.MkdirAll(fontDir, 0o750))
	fonts, err := consentpage.FontNames()
	require.NoError(t, err)
	for _, name := range fonts {
		data, ok := consentpage.Font(name)
		require.True(t, ok, name)
		require.NoError(t, os.WriteFile(filepath.Join(fontDir, name), data, 0o600))
	}

	// The pages load the real consent script at the ScriptURL above, so the
	// served preview exercises the actual interactions (agent selection sync,
	// section hiding, button relabeling) rather than a static rendering.
	require.NoError(t, os.WriteFile(filepath.Join(outDir, "consent-page.js"), consentScriptData, 0o600))

	require.NoError(t, os.WriteFile(filepath.Join(outDir, "consent-tools.js"), consentToolsScriptData, 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(outDir, strings.TrimPrefix(consentToolsScriptURL, "/")), consentToolsScriptData, 0o600))

	var index strings.Builder
	index.WriteString("<!doctype html><meta charset=\"utf-8\"><title>Consent page variants</title>")
	index.WriteString("<style>body{font-family:system-ui;margin:3rem;line-height:2}</style><h1>Consent page variants</h1><ul>")

	for _, v := range variants {
		data := v.data
		data.Styles = consentpage.Styles
		var page bytes.Buffer
		require.NoError(t, consentTemplate.Execute(&page, data), v.name)
		require.NoError(t, os.WriteFile(filepath.Join(outDir, v.name+".html"), page.Bytes(), 0o600))
		fmt.Fprintf(&index, `<li><a href="%s.html">%s</a></li>`, template.HTMLEscapeString(v.name), template.HTMLEscapeString(v.name))
	}
	// The automatic check is a separate template, but belongs to this same
	// catalogue so it receives the fonts and scripts above in a fresh directory.
	reuse := httptest.NewRecorder()
	require.NoError(t, renderConsentReuse(reuse, &ResolvedMcpEndpoint{RouteBase: "mcp", Slug: "example"}, AuthnChallengeState{ID: "preview-state", CSRFToken: "preview-csrf"}))
	require.NoError(t, os.WriteFile(filepath.Join(outDir, "reuse.html"), reuse.Body.Bytes(), 0o600))
	index.WriteString(`<li><a href="reuse.html">Checking sign-in status</a></li></ul>`)
	require.NoError(t, os.WriteFile(filepath.Join(outDir, "index.html"), []byte(index.String()), 0o600))

	t.Logf("wrote %d consent page variants to %s", len(variants)+1, outDir)
}
