package mcpconnectionhealth

import (
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/speakeasy-api/gram/server/internal/mcpconnectionattempts"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionattempts/attemptlog"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionattempts/problems"
)

// headlines are the headline per rule, for a sign-in to Speakeasy and for the rest.
var headlines = map[problems.Rule][2]string{
	problems.RuleSameServer:     {"{people} can't sign in to {scope}", "{people} can't connect to {scope}"},
	problems.RuleSameService:    {"{people} can't sign in to {scope}", "{people} can't connect to {scope}"},
	problems.RuleSameAppVersion: {"{people} on {scope} can't sign in", "{people} on {scope} can't connect"},
	problems.RuleOnePerson:      {"{scope} can't sign in{place}", "{scope} can't connect{place}"},
}

// stoppedHeadline is people's account connections to one server that stopped being accepted.
const stoppedHeadline = "Connections to {server} stopped working for {people}"

// The fact sentences. Each states only what the episodes establish.
const (
	factOn            = "On {servers}."
	factOnAndNoServer = "On {servers}, and before reaching an MCP server."
	factAppSignIn     = "The app's sign-in to Speakeasy fails."
	factAppOrConnect  = "The app's sign-in to Speakeasy fails, or there is no usable account connection for the server."
	factNoConnection  = "There is no usable account connection for the server."
	factServiceSignIn = "Signing in to {service} fails."
	factRefused       = "Requests to {server} are refused."
	factServiceFails  = "Connecting to {service} fails."
	factSavedSignIn   = "The saved credential for {service} is failing."
	factRequestsFail  = "Requests to {server} are failing."
	factAllUse        = "All use {app}."
	factUses          = "Uses {app}."
	factOtherApp      = "Another app worked on {server} in this time."
	factOtherAppSome  = "Another app worked on at least one of {servers} in this time."
	factOtherAppEach  = "Another app worked on each of {servers} in this time."

	factStopped = "Each of these people had calls to {server} work in the {days} days before. Now some of their calls find no usable account connection."
	// AdminLookAdvice is advice, not a fact: the Platform MCP tools leave it out.
	AdminLookAdvice = "An admin may want to look."
)

// savedCredentialReasons fail a saved key or shared credential: nobody signs in.
var savedCredentialReasons = []string{
	mcpconnectionattempts.CodeStaticKeyRejected.String(),
	mcpconnectionattempts.CodeSharedCredentialRejected.String(),
	mcpconnectionattempts.CodeCredentialMisconfigured.String(),
}

// refusedReasons are a service or server refusing a request made once signed in.
var refusedReasons = []string{
	mcpconnectionattempts.CodeProviderRejected.String(),
	mcpconnectionattempts.CodeProviderForbidden.String(),
	mcpconnectionattempts.CodeInsufficientScope.String(),
	mcpconnectionattempts.CodeProviderRateLimited.String(),
}

func fill(template string, values ...string) string {
	return strings.NewReplacer(values...).Replace(template)
}

// headlinePlace names where one person fails: " to Linear", " to 3 MCP servers", or nothing when no server was reached.
const (
	headlineToServer  = " to {server}"
	headlineToServers = " to {count} MCP servers"
)

// stoppedConnections reports a server's people whose account connections all stopped being accepted:
// grouping lists those only on one server, after the server answered them.
func stoppedConnections(p problems.Problem) bool {
	return p.Rule == problems.RuleSameServer && len(p.Episodes) > 0 && !slices.ContainsFunc(p.Episodes, func(e mcpconnectionattempts.FailingPerson) bool { return !problems.MissingConnection(e) })
}

func headline(n names, p problems.Problem, scope string) string {
	part := 1
	if p.Part == mcpconnectionattempts.PartAppSignIn && !slices.ContainsFunc(p.Episodes, problems.MissingConnection) {
		part = 0
	}
	if stoppedConnections(p) {
		return fill(stoppedHeadline, "{server}", scope, "{people}", fmt.Sprintf("%d people", p.People))
	}
	place := ""
	if p.Rule == problems.RuleOnePerson {
		switch places := namedPlaces(p); {
		case reachedServers(p) > 1:
			place = fill(headlineToServers, "{count}", strconv.Itoa(reachedServers(p)))
		case len(places) == 1:
			name := episodeServerName(n, places[0])
			if name == "" {
				name = "an MCP server"
			}
			place = fill(headlineToServer, "{server}", name)
		}
	}
	return fill(headlines[p.Rule][part], "{people}", fmt.Sprintf("%d people", p.People), "{scope}", scope, "{place}", place)
}

// fact states what failed in plain words, using the catalog's own sentences.
func fact(n names, p problems.Problem) string {
	if stoppedConnections(p) {
		return strings.Join(append(sharedAppFact(p, false), fill(factStopped, "{server}", scopeServer(n, p), "{days}", strconv.Itoa(int(problems.RecentUse/(24*time.Hour)))), AdminLookAdvice), " ")
	}
	var out []string
	servers := problemServers(p)
	// Whether the headline or the fact has named the server or servers.
	named := p.Rule == problems.RuleSameServer
	if p.Rule == problems.RuleOnePerson || p.Rule == problems.RuleSameAppVersion {
		if where := serversPhrase(n, p); where != "" {
			on := factOn
			if slices.ContainsFunc(p.Episodes, func(e mcpconnectionattempts.FailingPerson) bool { return !e.OnMCPServer() }) {
				on = factOnAndNoServer
			}
			out = append(out, fill(on, "{servers}", where))
			named = true
		}
	}
	service, server, several := "the service", "the server", "these servers"
	switch {
	case p.Rule == problems.RuleSameService:
		service = hostOf(p.Scope.Key)
		server, several = "servers using "+service, "the servers using "+service
	case servers > 1 && named:
		server = "these servers"
	case servers > 1:
		server, several = "the servers", "the servers"
	case named:
		server = "this server"
	}
	adminSentence := adminCause(p)
	switch stageOf(p) {
	case stageNoConnection:
		if adminSentence == "" {
			out = append(out, factNoConnection)
		}
	case stageAppOrConnect:
		out = append(out, factAppOrConnect)
	case stageAppSignIn:
		out = append(out, factAppSignIn)
	case stageServerAccess:
		switch {
		case adminSentence != "":
			out = append(out, adminSentence)
			adminSentence = ""
		default:
			out = append(out, fill(factSavedSignIn, "{service}", service))
		}
	case stageServiceSignIn, stageRefused, stageServiceFails:
		out = append(out, fill(serviceFact(p), "{service}", service, "{server}", server))
	// What a server returned is not proof it is down: say what was recorded.
	case stageRequests:
		if adminSentence == "" {
			out = append(out, fill(factRequestsFail, "{server}", server))
		} else {
			out = append(out, adminSentence)
			adminSentence = ""
		}
	}
	if adminSentence != "" {
		out = append(out, adminSentence)
	}
	out = append(out, sharedAppFact(p, p.Rule == problems.RuleSameAppVersion)...)
	if p.OtherAppsWorked {
		switch {
		// An app version's servers each have another app working; its people on no server are not about a server.
		case p.Rule == problems.RuleSameAppVersion && reachedServers(p) == 1:
			out = append(out, fill(factOtherApp, "{server}", "this server"))
		case p.Rule == problems.RuleSameAppVersion:
			out = append(out, fill(factOtherAppEach, "{servers}", "these servers"))
		case servers == 1:
			out = append(out, fill(factOtherApp, "{server}", server))
		default:
			out = append(out, fill(factOtherAppSome, "{servers}", several))
		}
	}
	return strings.Join(out, " ")
}

// stage is the step a problem's people fail at, as the fact line words it.
type stage int

const (
	stageNoConnection stage = iota
	stageAppOrConnect
	stageAppSignIn
	stageServerAccess
	stageServiceSignIn
	stageRefused
	stageServiceFails
	stageRequests
)

// stageOf is the step the fact line states for the problem.
func stageOf(p problems.Problem) stage {
	switch {
	case p.Part == mcpconnectionattempts.PartAppSignIn && !slices.ContainsFunc(p.Episodes, func(e mcpconnectionattempts.FailingPerson) bool { return !problems.MissingConnection(e) }):
		return stageNoConnection
	case p.Part == mcpconnectionattempts.PartAppSignIn && slices.ContainsFunc(p.Episodes, problems.MissingConnection):
		return stageAppOrConnect
	case p.Part == mcpconnectionattempts.PartAppSignIn:
		return stageAppSignIn
	case allSavedCredential(p):
		return stageServerAccess
	case p.Part == mcpconnectionattempts.PartServiceSignIn:
		switch serviceFact(p) {
		case factServiceSignIn:
			return stageServiceSignIn
		case factRefused:
			return stageRefused
		case factServiceFails:
			return stageServiceFails
		}
	}
	return stageRequests
}

// alertStages are the fact line's steps as short clauses, for a staff alert's cause.
var alertStages = map[stage]string{
	stageNoConnection:  "no usable account connection",
	stageAppOrConnect:  "the app's sign-in to Speakeasy fails, or there is no usable account connection",
	stageAppSignIn:     "the app's sign-in to Speakeasy fails",
	stageServerAccess:  "the server's access to the service fails",
	stageServiceSignIn: "sign-in to the service fails",
	stageRefused:       "requests are refused",
	stageServiceFails:  "connecting to the service fails",
	stageRequests:      "requests are failing",
}

// alertStopped is factStopped in one sentence, for a staff alert's cause.
const alertStopped = "their calls worked in the {days} days before, and now some find no usable account connection."

// alertHeadline is the headline for a staff alert, with names literal.
func alertHeadline(n names, p problems.Problem) string {
	scope := scopeName(n, p)
	if p.Scope.Kind == problems.ScopeService {
		scope = literal(scope)
	}
	h := headline(n, p, scope)
	if p.People == 1 {
		h = strings.Replace(h, "1 people", "1 person", 1)
	}
	return h
}

// alertServers names the problem's servers, "on `a`", when the headline does not: by id when
// one server's name cannot be read. Empty when it has none, or its scope is a server the headline names.
func alertServers(n names, p problems.Problem, headline, serverID string) string {
	if p.Scope.Kind == problems.ScopeServer {
		if serverID != "" && strings.Contains(headline, "an MCP server") {
			return "on " + literal(serverID)
		}
		return ""
	}
	phrase := serversPhrase(n, p)
	if phrase == "an MCP server" && serverID != "" {
		phrase = literal(serverID)
	}
	if phrase == "" || strings.Contains(headline, phrase) {
		return ""
	}
	return "on " + phrase
}

// alertCause is the step that fails, then the catalog's cause under the fact line's rule, or that reasons differ.
// For connections that stopped, the cause of the refusal behind everyone's, when they share one.
func alertCause(p problems.Problem) string {
	if stoppedConnections(p) {
		out := "Cause: " + fill(alertStopped, "{days}", strconv.Itoa(int(problems.RecentUse/(24*time.Hour))))
		// A missing session's sentence repeats the clause before it.
		if reason := refusalReason(p); reason != "" && reason != mcpconnectionattempts.CodeInvalidRemoteSession.String() {
			if meaning, _ := mcpconnectionattempts.MeaningOf(reason); meaning.WhatHappenedForAdmin != "" {
				out += " " + firstSentence(meaning.WhatHappenedForAdmin) + "."
			}
		}
		return out
	}
	out := "Cause: " + alertStages[stageOf(p)] + "."
	if slices.ContainsFunc(p.Episodes, func(e mcpconnectionattempts.FailingPerson) bool { return e.Reason != p.Episodes[0].Reason }) {
		return out + " Mixed reasons."
	}
	if cause := adminCause(p); cause != "" {
		return out + " " + firstSentence(cause) + "."
	}
	return out
}

// alertFix is who owns the fix: the catalog's advice when everyone shares one reason,
// unclear when reasons point at different owners. For connections that stopped, the owner when a
// refusal is behind everyone's, with that refusal's advice when they share one; else an admin's look.
func alertFix(p problems.Problem) string {
	if stoppedConnections(p) {
		owner := p.WhoFixes.Contact()
		if owner == "" || problems.RefusedRenewals(p) == nil {
			return "Fix: their admin should look"
		}
		if meaning, ok := mcpconnectionattempts.MeaningOf(refusalReason(p)); ok && meaning.WhoFixes == p.WhoFixes {
			if advice := steps(meaning.WhatToDo); advice != "" {
				owner += " (" + advice + ")"
			}
		}
		return "Fix: " + owner
	}
	var owners []mcpconnectionattempts.WhoFixes
	for _, e := range p.Episodes {
		if meaning, ok := mcpconnectionattempts.MeaningOf(e.Reason); ok && !slices.Contains(owners, meaning.WhoFixes) {
			owners = append(owners, meaning.WhoFixes)
		}
	}
	owner := p.WhoFixes.Contact()
	switch {
	case len(owners) > 1:
		return "Fix: unclear, mixed reasons"
	case owner == "":
		return "Fix: unclear"
	}
	if len(p.Episodes) > 0 {
		if meaning, ok := mcpconnectionattempts.MeaningOf(sharedReason(p)); ok {
			if advice := steps(meaning.WhatToDo); advice != "" {
				owner += " (" + advice + ")"
			}
		}
	}
	return "Fix: " + owner
}

// refusalReason is the refusal reason shared by the refused renewals behind everyone in p, empty when
// any differs, is missing, or is not a refusal.
func refusalReason(p problems.Problem) string {
	refused := problems.RefusedRenewals(p)
	if len(refused) == 0 {
		return ""
	}
	reason := refused[0].ProviderRefusalReason
	for _, e := range refused[1:] {
		if e.ProviderRefusalReason != reason {
			return ""
		}
	}
	if !mcpconnectionattempts.NoAccountConnection(mcpconnectionattempts.StepProviderRefresh.String(), reason) {
		return ""
	}
	return reason
}

// firstSentence is the first sentence of a catalog text, without its stop.
func firstSentence(text string) string {
	first, _, _ := strings.Cut(text, ". ")
	return strings.TrimSuffix(strings.TrimSpace(first), ".")
}

// steps is the catalog's advice as one clause: each sentence lower-cased, joined by "; ", no stop.
func steps(todo string) string {
	var out []string
	for sentence := range strings.SplitSeq(strings.TrimSpace(todo), ". ") {
		sentence = strings.TrimSuffix(strings.TrimSpace(sentence), ".")
		if sentence == "" {
			continue
		}
		if !strings.HasPrefix(sentence, "Speakeasy") {
			r, size := utf8.DecodeRuneInString(sentence)
			sentence = string(unicode.ToLower(r)) + sentence[size:]
		}
		out = append(out, sentence)
	}
	return strings.Join(out, "; ")
}

// literal marks a name as code, so a chat renders it as written; a backtick is dropped so it cannot end the mark.
func literal(s string) string {
	s = strings.ReplaceAll(s, "`", "")
	if s == "" {
		return ""
	}
	return "`" + s + "`"
}

// adminCause is the catalog's administrator sentence for the reason every person shares, empty when
// they differ or fail on more than one server: the sentence is about one attempt on one server. Its
// person-facing sentence speaks to the person, so neither the fact line nor staff use it.
func adminCause(p problems.Problem) string {
	if len(p.Episodes) == 0 || problemServers(p) != 1 {
		return ""
	}
	reason := sharedReason(p)
	if reason == "" {
		return ""
	}
	meaning, _ := mcpconnectionattempts.MeaningOf(reason)
	return meaning.WhatHappenedForAdmin
}

// serviceFact names the step the service failures were recorded on: signing in, a
// request refused once signed in, or both. Empty when all are requests, so the
// recorded reason speaks instead.
func serviceFact(p problems.Problem) string {
	signIn, requests, refused := 0, 0, 0
	for _, e := range p.Episodes {
		switch {
		case memberVerdict(e):
		case mcpconnectionattempts.IsRequestStep(e.Step):
			requests++
			if slices.Contains(refusedReasons, e.Reason) {
				refused++
			}
		case mcpconnectionattempts.IsServiceSignIn(e.Step, e.Reason):
			signIn++
		}
	}
	switch {
	case signIn == len(p.Episodes):
		return factServiceSignIn
	case refused == len(p.Episodes):
		return factRefused
	case requests == len(p.Episodes):
		return ""
	default:
		return factServiceFails
	}
}

// memberVerdict is a member's provider_rejected, which may be a sign-in check's verdict, not a request.
func memberVerdict(e mcpconnectionattempts.FailingPerson) bool {
	return e.Step == mcpconnectionattempts.StepDiscoveryMember.String() && e.Reason == mcpconnectionattempts.CodeProviderRejected.String()
}

// scopeServer names the problem's server, or "the server" when it has no name.
func scopeServer(n names, p problems.Problem) string {
	if name := serversPhrase(n, p); name != "" && name != "an MCP server" {
		return name
	}
	return "the server"
}

// sharedAppFact names the app every person uses, unless the headline does.
func sharedAppFact(p problems.Problem, headlineNamesApp bool) []string {
	if p.SharedApp.Family == "" || headlineNamesApp {
		return nil
	}
	app := attemptlog.AppName(p.SharedApp.Family) + " " + p.SharedApp.Version
	switch {
	case p.People > 1:
		return []string{fill(factAllUse, "{app}", app)}
	default:
		return []string{fill(factUses, "{app}", app)}
	}
}

func hostOf(key string) string {
	if u, err := url.Parse(key); err == nil && u.Hostname() != "" {
		return u.Hostname()
	}
	return key
}

func allSavedCredential(p problems.Problem) bool {
	for _, e := range p.Episodes {
		if !slices.Contains(savedCredentialReasons, e.Reason) {
			return false
		}
	}
	return true
}

func sharedReason(p problems.Problem) string {
	reason := p.Episodes[0].Reason
	for _, e := range p.Episodes[1:] {
		if e.Reason != reason {
			return ""
		}
	}
	return reason
}

// problemServers counts the distinct servers the problem's people fail on.
func problemServers(p problems.Problem) int {
	seen := map[string]bool{}
	for _, e := range p.Episodes {
		seen[problems.ServerOf(e)] = true
	}
	return len(seen)
}

// namedPlaces are the first two distinct servers or gateway members the problem's people fail on, the ones its fact names.
func namedPlaces(p problems.Problem) []mcpconnectionattempts.FailingPerson {
	var out []mcpconnectionattempts.FailingPerson
	for _, e := range p.Episodes {
		if !e.OnMCPServer() || slices.ContainsFunc(out, func(o mcpconnectionattempts.FailingPerson) bool {
			return problems.ServerOf(o) == problems.ServerOf(e)
		}) {
			continue
		}
		if out = append(out, e); len(out) == 2 {
			break
		}
	}
	return out
}

// serversPhrase names the problem's servers only where the names tell them apart: "Linear", "Linear and GitHub", "Linear and 2 other MCP servers", "2 MCP servers".
func serversPhrase(n names, p problems.Problem) string {
	reached := reachedServers(p)
	var labels []string
	for _, e := range namedPlaces(p) {
		labels = append(labels, episodeServerName(n, e))
	}
	var named []string
	for _, l := range labels {
		if l != "" {
			named = append(named, l)
		}
	}
	same := len(named) == 2 && named[0] == named[1]
	switch {
	case reached == 0:
		return ""
	case reached == 1 && len(named) == 1:
		return named[0]
	case reached == 1:
		return "an MCP server"
	case len(named) == 0 || same:
		return fmt.Sprintf("%d MCP servers", reached)
	case reached == 2 && len(named) == 2:
		return named[0] + " and " + named[1]
	case reached == 2:
		return named[0] + " and 1 other MCP server"
	default:
		return fmt.Sprintf("%s and %d other MCP servers", named[0], reached-1)
	}
}

// reachedServers counts the distinct servers the problem's people fail on, a gateway member and the same server reached directly being one.
func reachedServers(p problems.Problem) int {
	seen := map[string]bool{}
	for _, e := range p.Episodes {
		if e.OnMCPServer() {
			seen[problems.ServerOf(e)] = true
		}
	}
	return len(seen)
}
