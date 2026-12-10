package mcp

import (
	"fmt"
	"html/template"
	"log/slog"
	"net/http"
	"time"

	"github.com/speakeasy-api/gram/server/internal/consentpage"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionattempts"
	"github.com/speakeasy-api/gram/server/internal/oauthui"
	"github.com/speakeasy-api/gram/server/internal/oops"
)

// accountSwitchPageHTML is shown to a person signed in with a personal account
// that has no access to a private server, when the page can send them to sign
// in with their company account. It offers that one action and nothing else.
// Its classes are the authorization error page's, so the shared stylesheet
// already has them.
const accountSwitchPageHTML = `<!doctype html>
<html lang="en">
  <head>
    <meta charset="UTF-8" />
    <meta name="viewport" content="width=device-width, initial-scale=1.0" />
    <meta name="robots" content="noindex, nofollow" />
    <title>Couldn't connect · Speakeasy</title>
    <style>{{.Styles}}</style>
  </head>
  <body class="bg-background text-foreground min-h-screen">
    <main class="mx-auto flex min-h-screen w-full max-w-[52rem] flex-col gap-6 px-4 py-12 sm:py-16">
      <div class="text-foreground">{{template "speakeasyWordmark"}}</div>
      <section class="bg-card border" aria-labelledby="page-title">
        <header class="flex flex-col gap-2 border-b px-6 py-6 sm:px-8">
          <p class="text-eyebrow text-default-destructive">Couldn't connect</p>
          <h1 id="page-title" class="text-display-xs">{{if .ClientName}}{{.ClientName}}{{else}}Your MCP client{{end}}</h1>
          <p class="text-muted-foreground">Your personal account doesn't have access to this MCP server.</p>
          {{if .Reference}}<p class="text-xs text-muted-foreground" data-connection-reference>Reference: <span class="font-mono break-all">{{.Reference}}</span></p>{{end}}
        </header>
        <div class="flex flex-col gap-4 px-6 py-6 sm:px-8">
          <p class="text-sm text-muted-foreground">Sign in with your company account to continue. If that doesn't work, ask your IT administrators for access.</p>
          <form method="POST" action="{{.ActionURL}}">
            <input type="hidden" name="state" value="{{.State}}" />
            <input type="hidden" name="csrf_token" value="{{.CSRFToken}}" />
            <input type="hidden" name="client_id" value="{{.ClientID}}" />
            <button type="submit" name="action" value="switch_account" data-switch-account class="bg-card interact:bg-accent inline-flex min-h-10 w-full items-center justify-center border px-6 py-2 text-center text-sm sm:w-fit">Sign in with your company account</button>
          </form>
        </div>
      </section>
      <p class="text-xs text-muted-foreground">Secured by Speakeasy.</p>
    </main>
  </body>
</html>`

var accountSwitchPageTemplate = template.Must(template.Must(template.New("account-switch").Parse(accountSwitchPageHTML)).Parse(consentpage.LogoTemplate))

// accountSwitchPage is what accountSwitchPageHTML shows.
type accountSwitchPage struct {
	// Styles is the shared authorization page stylesheet.
	Styles template.CSS

	// ClientName is the MCP client's display name, as on the consent page.
	ClientName string

	// Reference is the connection row the person can give their administrator.
	Reference string

	// ActionURL is the consent page's card action endpoint.
	ActionURL string

	// State and CSRFToken authorize the switch for this consent.
	State     string
	CSRFToken string

	// ClientID is the chained service the switch signs in to.
	ClientID string
}

// renderAccountSwitchPage writes the page that offers only the switch to a
// company account.
func renderAccountSwitchPage(w http.ResponseWriter, r *http.Request, endpoint *ResolvedMcpEndpoint, state AuthnChallengeState, clientName, chainedClientID string) error {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Security-Policy", "frame-ancestors 'none'")
	w.Header().Set("X-Frame-Options", "DENY")
	w.WriteHeader(http.StatusForbidden)
	page := accountSwitchPage{
		Styles:     consentpage.Styles,
		ClientName: clientName,
		Reference:  contextvalues.ConnectionReference(r.Context()),
		ActionURL:  endpoint.consentPath() + "/remote-session",
		State:      state.ID,
		CSRFToken:  state.CSRFToken,
		ClientID:   chainedClientID,
	}
	if err := accountSwitchPageTemplate.Execute(w, page); err != nil {
		return fmt.Errorf("render account switch page: %w", err)
	}
	return nil
}

// offerAccountSwitch shows a person whose personal account has no access the
// one way on: signing in with their company account, as the chained card
// offers it. It reports false, writing nothing, when a completed check found
// no switch on offer here. A check that could not run is a retryable outage,
// not a reason to send the person to request access.
func (s *Service) offerAccountSwitch(w http.ResponseWriter, r *http.Request, logger *slog.Logger, endpoint *ResolvedMcpEndpoint, state AuthnChallengeState, t *mcpconnectionattempts.Tracker, clientName string) (bool, error) {
	ctx := r.Context()
	verdict, err := s.accountSwitchOffered(r, endpoint, state, time.Now())
	var cards []remoteSessionCard
	if err == nil && verdict == accountSwitchOK {
		cards, err = s.buildRemoteSessionCards(ctx, endpoint, state, false, nil)
	}
	chained, err := pickAccountSwitch(verdict, cards, err)
	if err != nil {
		t.Refuse(ctx, mcpconnectionattempts.CodeAuthCheckUnavailable, mcpconnectionattempts.Detail("account_switch"))
		return true, fmt.Errorf("offer account switch: %w", oops.WithBrowserReason(oops.E(oops.CodeUnavailable, err, "Speakeasy couldn't check your sign-in. Try again in a moment.").LogError(ctx, logger), oauthui.ReasonUnavailable))
	}
	if chained == "" {
		return false, nil
	}
	t.Refuse(ctx, mcpconnectionattempts.CodeUnmanagedAccount)
	return true, renderAccountSwitchPage(w, r, endpoint, state, clientName, chained)
}

// pickAccountSwitch is the chained service a switch signs in to, "" when a
// completed check found no switch, or the error that kept it from finishing.
func pickAccountSwitch(verdict accountSwitchVerdict, cards []remoteSessionCard, err error) (string, error) {
	if err != nil {
		return "", err
	}
	if verdict != accountSwitchOK {
		return "", nil
	}
	for _, card := range cards {
		if card.Chained {
			return card.ClientID, nil
		}
	}
	return "", nil
}
