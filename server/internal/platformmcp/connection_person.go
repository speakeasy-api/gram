package platformmcp

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/speakeasy-api/gram/server/internal/mcpconnectionattempts"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionattempts/attemptlog"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionhealth"
	"github.com/speakeasy-api/gram/server/internal/sessionlifetime"
)

// ExplainMCPConnectionInput names whose connection to which server to explain.
type ExplainMCPConnectionInput struct {
	// ProjectID replaces ProjectSlug before the handler runs.
	ProjectID        string `json:"-"`
	ProjectSlug      string `json:"project_slug" jsonschema:"the project's slug, as list_projects returns it"`
	ServerID         string `json:"server_id,omitempty" jsonschema:"the MCP server's mcp_id, or a gateway's ID; required unless attempt_reference is given"`
	PersonReference  string `json:"person_reference,omitempty" jsonschema:"opaque person reference from explain_connection_problem or list_access_members; omit to explain your own connection"`
	AttemptReference string `json:"attempt_reference,omitempty" jsonschema:"a Connection Logs attempt reference; explains that attempt's person and server instead of server_id and person_reference"`
}

// ConnectionEvent is one recorded ending.
type ConnectionEvent struct {
	Outcome   string `json:"outcome"`
	Step      string `json:"step"`
	At        string `json:"at"`
	Reference string `json:"reference,omitempty"`
	Reason    string `json:"reason,omitempty"`
	// SubReason is the finer label recorded with the reason, when there is one.
	SubReason string `json:"sub_reason,omitempty"`
	// WhatHappened is the sentence Speakeasy shows for this reason: the person's words
	// for your own connection, the administrator's for someone else's.
	WhatHappened string `json:"what_happened"`
	// Technical is a precise fact for people who read every connection log.
	Technical  string `json:"technical,omitempty"`
	InProgress bool   `json:"in_progress,omitempty"`
}

// ConnectionFailing is an open run of failures on a connection.
type ConnectionFailing struct {
	Part          string `json:"part"`
	Service       string `json:"service,omitempty"`
	Reason        string `json:"reason"`
	WhatHappened  string `json:"what_happened"`
	OpeningReason string `json:"opening_reason,omitempty"`
	FailingSince  string `json:"failing_since"`
	// FailingSinceStart is failing_since's kind: first_failure when it is when the failing
	// started, earliest_seen when it is only the earliest failure recorded.
	FailingSinceStart string `json:"failing_since_start"`
	LastFailureAt     string `json:"last_failure_at"`
	Failures          uint64 `json:"failures"`
	LastWorkedAt      string `json:"last_worked_at,omitempty"`
}

// PersonMCPConnection is one app's connection, or one gateway member's.
type PersonMCPConnection struct {
	App    ConnectionApp     `json:"app"`
	Member *ConnectionMember `json:"member,omitempty"`
	// ViaGateway is the gateway this connection went through, in a report on one of its members.
	ViaGateway *ConnectionPlace `json:"via_gateway,omitempty"`
	Latest     ConnectionEvent  `json:"latest"`
	// EarlierDifferentReason is a different reason an earlier failure gave since this last worked.
	EarlierDifferentReason *ConnectionEvent    `json:"earlier_different_reason,omitempty"`
	LastWorkedAt           string              `json:"last_worked_at,omitempty"`
	Failing                []ConnectionFailing `json:"failing"`
	// UpstreamHost is the provider's host, for people who read every connection log.
	UpstreamHost string `json:"upstream_host,omitempty"`
	// SignInProvider names the Authorization Server on the latest attempt's ending, for people who read every connection log.
	SignInProvider string `json:"sign_in_provider,omitempty"`
}

// SetupChange is a recorded configuration change after the connection started failing.
type SetupChange struct {
	At              string `json:"at"`
	Change          string `json:"change"`
	ByAdministrator bool   `json:"by_administrator"`
}

// SignInDeadline is when an app's sign-in to Speakeasy for this server ends.
type SignInDeadline struct {
	App string `json:"app,omitempty"`
	// Kind is by (a fixed date), idle (ends after a time without use, and by a date at the latest) or ended.
	Kind           string `json:"kind"`
	Date           string `json:"date"`
	IdleLimit      string `json:"idle_limit,omitempty"`
	Says           string `json:"says"`
	LegacyFixedEnd bool   `json:"legacy_fixed_end,omitempty"`
}

// ServiceDeadline is when a connection to a service behind the server needs connecting again.
type ServiceDeadline struct {
	Service string `json:"service"`
	// Kind is by, may_end_by, no_set_end, idle, ended or unknown.
	Kind      string `json:"kind"`
	Date      string `json:"date,omitempty"`
	IdleLimit string `json:"idle_limit,omitempty"`
	Says      string `json:"says"`
}

// ExplainMCPConnectionOutput is what was recorded about one person's connection to one server.
type ExplainMCPConnectionOutput struct {
	ProjectSlug    string `json:"project_slug"`
	LoggingEnabled bool   `json:"logging_enabled"`
	RecordedSince  string `json:"recorded_since,omitempty"`
	// About is "you", or the person's name and masked email.
	About       string                `json:"about"`
	MaskedEmail string                `json:"masked_email,omitempty"`
	Server      ConnectionPlace       `json:"server"`
	Removed     bool                  `json:"server_removed,omitempty"`
	Connections []PersonMCPConnection `json:"connections"`
	// ConnectionsTruncated reports more connections than are listed.
	ConnectionsTruncated bool `json:"connections_truncated,omitempty"`
	// ConnectionsNotShown reports that connections through a gateway, or on a gateway
	// member, you can't see are left out.
	ConnectionsNotShown bool `json:"connections_not_shown,omitempty"`
	// SetupChangedAfterFailure lists configuration changes on the server, its members,
	// sign-in or services after the earliest open failure.
	SetupChangedAfterFailure []SetupChange `json:"setup_changed_after_failure,omitempty"`
	// SetupChangesTruncated reports more changes than are listed.
	SetupChangesTruncated bool              `json:"setup_changes_truncated,omitempty"`
	SignIns               []SignInDeadline  `json:"sign_ins"`
	SignInsTruncated      bool              `json:"sign_ins_truncated,omitempty"`
	SignInsUnknown        string            `json:"sign_ins_unknown,omitempty"`
	Services              []ServiceDeadline `json:"service_connections"`
	ServicesUnknown       string            `json:"service_connections_unknown,omitempty"`
	// DeadlineNote applies to every deadline.
	DeadlineNote string `json:"deadline_note,omitempty"`
	Message      string `json:"message,omitempty"`
}

// stepLabels are plain names for the recorded steps.
var stepLabels = map[string]string{
	"inbound_authorize": "the app starting to sign in", "inbound_sign_in": "signing in to Speakeasy", "inbound_consent": "approving the connection",
	"inbound_token": "the app getting its sign-in", "provider_sign_in": "signing in to the service", "provider_token": "finishing the service sign-in",
	"provider_refresh": "renewing the service sign-in", "sign_in_renewal": "renewing the company sign-in", "upstream_ema": "company-managed sign-in to the service",
	"mcp_request": "a request", "discovery_listing": "listing the gateway's servers", "discovery_member": "listing this server's tools",
}

// failingPartLabel names the part a run of failures broke as the problem tools do.
func failingPartLabel(part mcpconnectionattempts.Part) string {
	if part == mcpconnectionattempts.PartAppSignIn {
		return partLabel("speakeasy")
	}
	return partLabel("service")
}

// changeSubjects are plain names for what an audited configuration change was made to.
var changeSubjects = map[string]string{
	"mcp-server": "The MCP server", "toolset": "The MCP server", "remote-mcp": "The MCP server",
	"remote-mcp-server-header": "The MCP server's request headers", "mcp-endpoint": "The MCP server's address", "tunneled-mcp": "The MCP server's private network connection",
	"meta-mcp":            "The gateway",
	"user-session-issuer": "The MCP sign-in", "user-session-issuer-cimd-client": "The MCP sign-in", "user-session-client": "The MCP sign-in", "user-session-consent": "The MCP sign-in", "user-session": "The MCP sign-in",
	"remote-session-issuer": "The service connection", "remote-session-client": "The service connection", "remote-session": "The service connection", "auth-client": "The service connection",
	"identity-provider-connection": "The identity provider connection", "environment": "An environment",
}

// changeVerbs are plain words for a one-word change.
var changeVerbs = map[string]string{
	"create": "was added", "add": "was added", "duplicate": "was added", "delete": "was removed", "remove": "was removed",
	"revoke": "was revoked", "disable": "was turned off", "enable": "was turned on",
}

// changeActions name the setting for known changes that the subject and verb alone would blur.
var changeActions = map[string]string{
	"mcp-server:update-upstream-auth-requirement":           "The MCP server's service sign-in requirement was changed.",
	"mcp-server:update-scope-pin":                           "The MCP server's pinned sign-in scopes were changed.",
	"auth-client:update-audience":                           "The service connection's audience was changed.",
	"auth-client:update-headers":                            "The service connection's request headers were changed.",
	"auth-client:attach-mcp-server":                         "The service connection was attached to the MCP server.",
	"auth-client:detach-mcp-server":                         "The service connection was detached from the MCP server.",
	"remote-session-client:attach-mcp-server":               "The service connection was attached to the MCP server.",
	"remote-session-client:detach-mcp-server":               "The service connection was detached from the MCP server.",
	"remote-session-client:attach-user-session-issuer":      "The service connection was linked to the MCP sign-in.",
	"remote-session-client:detach-user-session-issuer":      "The service connection was unlinked from the MCP sign-in.",
	"remote-session-client:revoke-sessions":                 "The service connection's sign-ins were revoked.",
	"remote-session-client:enable-identity-chaining":        "Identity chaining was turned on for the service connection.",
	"remote-session-client:disable-identity-chaining":       "Identity chaining was turned off for the service connection.",
	"remote-session-client:update-identity-chaining-scopes": "The service connection's identity chaining scopes were changed.",
	"tunneled-mcp:rotate-key":                               "The MCP server's private network connection key was rotated.",
}

// changeLabel says an audited configuration change in plain words, never the audit action's name.
func changeLabel(action string) string {
	if label, ok := changeActions[action]; ok {
		return label
	}
	subject, tail, _ := strings.Cut(action, ":")
	noun, ok := changeSubjects[subject]
	if !ok {
		noun = "A setting"
	}
	verb, ok := changeVerbs[tail]
	if !ok {
		verb = "was changed"
	}
	return noun + " " + verb + "."
}

// sharedCauseReasons are reasons recorded for the service and the MCP server alike;
// the person's sentence names only the service, so the administrator's names both.
var sharedCauseReasons = map[string]bool{
	"provider_rate_limited": true, "provider_unavailable": true, "provider_server_error": true, "provider_unreachable": true,
}

// sentence is the recorded sentence for reason, for the reader.
func sentence(reason string, self, readsAll bool) (string, string) {
	meaning, ok := mcpconnectionattempts.MeaningOf(reason)
	if !ok {
		return "The record names a reason this version of Speakeasy does not describe.", ""
	}
	what := meaning.WhatHappened
	if !self || sharedCauseReasons[reason] {
		what = meaning.WhatHappenedForAdmin
	}
	technical := ""
	if readsAll {
		technical = meaning.Technical
	}
	return what, technical
}

func eventOf(e mcpconnectionattempts.Ending, reference uuid.UUID, subReason string, inProgress, self, readsAll bool) ConnectionEvent {
	event := ConnectionEvent{
		Outcome: string(e.Outcome), Step: stepLabels[e.Step], At: e.At.UTC().Format(time.RFC3339),
		Reference: "", Reason: e.Reason, SubReason: subReason, WhatHappened: "", Technical: "", InProgress: inProgress,
	}
	if reference != uuid.Nil {
		event.Reference = reference.String()
	}
	switch {
	// A connected ending with a reason is qualified, as a renewal that could not confirm access.
	case e.Outcome == mcpconnectionattempts.OutcomeConnected && e.Reason != "":
		event.WhatHappened, event.Technical = sentence(e.Reason, self, readsAll)
	case e.Outcome == mcpconnectionattempts.OutcomeConnected:
		event.WhatHappened = "Connected."
	case inProgress:
		event.WhatHappened = "This attempt was still going when it was read."
	case e.Reason == "":
		event.Outcome = "didnt_finish"
		event.WhatHappened = "This attempt didn't finish, and the record doesn't say why."
	default:
		event.WhatHappened, event.Technical = sentence(e.Reason, self, readsAll)
	}
	return event
}

func formatDate(t time.Time) string { return t.UTC().Format("Mon 2 Jan 2006 15:04 UTC") }

// formatLength says a duration exactly, largest unit first: "2 days 12 hours", "1 hour 30 minutes".
func formatLength(d time.Duration) string {
	var parts []string
	for _, unit := range []struct {
		size time.Duration
		name string
	}{{24 * time.Hour, "day"}, {time.Hour, "hour"}, {time.Minute, "minute"}, {time.Second, "second"}} {
		if n := int64(d / unit.size); n > 0 {
			parts = append(parts, plural(n, unit.name))
			d -= time.Duration(n) * unit.size
		}
	}
	if len(parts) == 0 {
		return "0 seconds"
	}
	return strings.Join(parts, " ")
}

func plural(n int64, unit string) string {
	if n == 1 {
		return "1 " + unit
	}
	return fmt.Sprintf("%d %ss", n, unit)
}

// signInDeadline says when one sign-in ends, in words that stay true while the app renews it.
func signInDeadline(l sessionlifetime.SignInLifetime, self bool) SignInDeadline {
	who := "You'll"
	if !self {
		who = "They'll"
	}
	d := SignInDeadline{App: "", Kind: string(l.Kind), Date: l.At.UTC().Format(time.RFC3339), IdleLimit: "", Says: "", LegacyFixedEnd: l.Legacy}
	switch l.Kind {
	case sessionlifetime.SignInEnded:
		d.Says = "This sign-in ended on " + formatDate(l.At) + "."
	case sessionlifetime.SignInIdle:
		d.IdleLimit = formatLength(l.Idle)
		d.Says = "It signs out after " + d.IdleLimit + " without use, and " + strings.ToLower(who[:1]) + who[1:] + " need to sign in again by " + formatDate(l.At) + " at the latest."
	case sessionlifetime.SignInBy:
		d.Says = who + " need to sign in again by " + formatDate(l.At) + "."
	}
	return d
}

func serviceDeadline(name string, r sessionlifetime.Reconnect) ServiceDeadline {
	d := ServiceDeadline{Service: name, Kind: string(r.Kind), Date: "", IdleLimit: "", Says: ""}
	if !r.At.IsZero() {
		d.Date = r.At.UTC().Format(time.RFC3339)
	}
	if r.Idle > 0 {
		d.IdleLimit = formatLength(r.Idle)
	}
	switch r.Kind {
	case sessionlifetime.ReconnectBy:
		d.Says = "Needs connecting again by " + formatDate(r.At) + "."
	case sessionlifetime.ReconnectMayEndBy:
		d.Says = "Renews on its own. The service's current limit is " + formatDate(r.At) + ", which renewing may extend."
	case sessionlifetime.ReconnectNoSetEnd:
		// The record does not say whether it renews, only that nothing sets an end.
		d.Says = "Has no set end."
	case sessionlifetime.ReconnectIdle:
		d.Says = "Has no set end, but ends after " + d.IdleLimit + " without use."
	case sessionlifetime.ReconnectEnded:
		d.Says = "Ended on " + formatDate(r.At) + "."
	case sessionlifetime.ReconnectUnknown:
		d.Says = "Its end date isn't recorded."
	}
	if r.Idle > 0 && (r.Kind == sessionlifetime.ReconnectBy || r.Kind == sessionlifetime.ReconnectMayEndBy) {
		d.Says += " It also ends after " + d.IdleLimit + " without use."
	}
	return d
}

var deadlinesUnknown = map[string]string{
	mcpconnectionhealth.DeadlinesSharedSignIn: "This server shares its sign-in with other servers or gateways, so a sign-in can't be tied to it.",
	mcpconnectionhealth.DeadlinesNoSignIn:     "This server has no Speakeasy sign-in.",
	mcpconnectionhealth.DeadlinesNotPermitted: "Other people's sign-in deadlines are shown only to organization administrators.",
}

// ExplainMCPConnection reports what was recorded about one person's connection to one server.
func (s *ConnectionHealthService) ExplainMCPConnection(ctx context.Context, principal Principal, input ExplainMCPConnectionInput) (ExplainMCPConnectionOutput, error) {
	scoped, project, err := s.resolve(ctx, principal, input.ProjectID)
	if err != nil {
		return ExplainMCPConnectionOutput{}, err
	}
	query := mcpconnectionhealth.PersonQuery{ServerID: uuid.Nil, UserID: "", AttemptID: uuid.Nil}
	if ref := strings.TrimSpace(input.AttemptReference); ref != "" {
		id, err := uuid.Parse(ref)
		if err != nil || id == uuid.Nil {
			return ExplainMCPConnectionOutput{}, connectionHealthRefusal("invalid_request", "attempt_reference is not a Connection Logs reference.")
		}
		query.AttemptID = id
	} else {
		id, err := uuid.Parse(strings.TrimSpace(input.ServerID))
		if err != nil || id == uuid.Nil {
			return ExplainMCPConnectionOutput{}, connectionHealthRefusal("invalid_request", "Name the server with server_id: an mcp_id from find_mcp, or a gateway's ID.")
		}
		query.ServerID = id
		if ref := strings.TrimSpace(input.PersonReference); ref != "" {
			userID, err := s.references.Decode(ref, principal, subjectKindAccessMember, s.now())
			if err != nil {
				return ExplainMCPConnectionOutput{}, connectionHealthRefusal("invalid_request", "That person_reference has expired or is not one you were given. Read the problem or the member again for a fresh one.")
			}
			query.UserID = userID
		}
	}
	report, err := s.health.GetPersonReport(scoped, query)
	switch {
	case errors.Is(err, mcpconnectionhealth.ErrServerNotFound):
		return ExplainMCPConnectionOutput{}, connectionHealthRefusal("not_found", "No MCP server or gateway with that server_id is in this project, or it isn't one you can see. Use an mcp_id from find_mcp, or a gateway's ID.")
	case errors.Is(err, mcpconnectionhealth.ErrAttemptNotAvailable):
		return ExplainMCPConnectionOutput{}, connectionHealthRefusal("not_found", "No attempt with that reference is available to you. Attempts are kept for 30 days, and reading someone else's needs "+ConnectionLogPermission+".")
	case errors.Is(err, mcpconnectionhealth.ErrAgentAttempt):
		return ExplainMCPConnectionOutput{}, connectionHealthRefusal("not_supported", "That attempt was made by an agent or workload. This tool explains people's connections only.")
	case errors.Is(err, mcpconnectionhealth.ErrPersonNotVisible):
		return ExplainMCPConnectionOutput{}, connectionHealthRefusal("not_found", "No connection matching that is visible to you. Reading someone else's connections needs "+ConnectionLogPermission+".")
	case err != nil:
		return ExplainMCPConnectionOutput{}, healthError(err)
	}
	return personOutput(project.Slug, report), nil
}

func personOutput(projectSlug string, r *mcpconnectionhealth.PersonReport) ExplainMCPConnectionOutput {
	out := ExplainMCPConnectionOutput{
		ProjectSlug: projectSlug, LoggingEnabled: r.LoggingEnabled, RecordedSince: "", About: "you", MaskedEmail: "",
		Server: ConnectionPlace{Name: "", MCPID: "", GatewayID: "", Member: nil}, Removed: r.ServerDeleted,
		Connections: []PersonMCPConnection{}, ConnectionsTruncated: false, ConnectionsNotShown: r.ConnectionsHidden, SetupChangedAfterFailure: nil, SetupChangesTruncated: false, SignIns: []SignInDeadline{}, SignInsTruncated: r.SignIns.Truncated,
		SignInsUnknown: deadlinesUnknown[r.SignInsUnknown], Services: []ServiceDeadline{}, ServicesUnknown: deadlinesUnknown[r.ServicesUnknown],
		DeadlineNote: "", Message: "",
	}
	switch {
	case r.Server == nil:
	case r.Server.Kind == "gateway":
		out.Server.Name, out.Server.GatewayID = plainPtr(r.Server.Name), r.Server.ID
	default:
		out.Server.Name, out.Server.MCPID = plainPtr(r.Server.Name), r.Server.ID
	}
	out.ConnectionsTruncated, out.SetupChangesTruncated = r.ConnectionsTruncated, r.ChangesTruncated
	if !r.Self && r.Person != nil {
		out.About = plainPtr(r.Person.Name)
		if r.Person.Email != nil {
			out.MaskedEmail = maskSubject(*r.Person.Email)
		}
		if out.About == "" {
			out.About = "this person"
		}
	}
	if !r.RecordedSince.IsZero() {
		out.RecordedSince = r.RecordedSince.UTC().Format(time.RFC3339)
	}
	for _, c := range r.Connections {
		conn := PersonMCPConnection{
			App:    ConnectionApp{Name: plainText(attemptlog.AppName(c.ClientFamily)), Version: plainText(c.ClientVersion)},
			Member: nil, ViaGateway: nil, Latest: eventOf(c.Ending, c.Reference, c.SubReason, c.InProgress, r.Self, r.ReadsAll),
			EarlierDifferentReason: nil, LastWorkedAt: "", Failing: []ConnectionFailing{}, UpstreamHost: "", SignInProvider: "",
		}
		if c.MemberID != "" {
			conn.Member = &ConnectionMember{Name: plainText(r.Names[c.MemberID]), MCPID: c.MemberID}
		}
		// In a report on a server, a connection made through a gateway names that gateway.
		if r.Server != nil && c.ServerID != r.Server.ID && c.ServerID != "" {
			conn.ViaGateway = &ConnectionPlace{Name: plainText(r.Names[c.ServerID]), MCPID: "", GatewayID: c.ServerID, Member: nil}
			conn.Member = nil
		}
		if c.EarlierReason != "" {
			what, technical := sentence(c.EarlierReason, r.Self, r.ReadsAll)
			conn.EarlierDifferentReason = &ConnectionEvent{Outcome: "failed", Step: "", At: "", Reference: "", Reason: c.EarlierReason, SubReason: "", WhatHappened: what, Technical: technical, InProgress: false}
		}
		if !c.LastConnectedAt.IsZero() {
			conn.LastWorkedAt = c.LastConnectedAt.UTC().Format(time.RFC3339)
		}
		if r.ReadsAll {
			conn.UpstreamHost = plainText(c.ProviderHost)
			conn.SignInProvider = plainText(r.SignInProviders[c.SignInProviderID])
		}
		for _, f := range c.Failing {
			what, _ := sentence(f.Reason, r.Self, r.ReadsAll)
			failing := ConnectionFailing{
				Part: failingPartLabel(f.Part), Service: registrationName(r, f.ServiceClientID), Reason: f.Reason, WhatHappened: what, OpeningReason: f.OpeningReason,
				FailingSince: f.OpenedAt.UTC().Format(time.RFC3339), FailingSinceStart: string(cmp.Or(f.Start, mcpconnectionattempts.StartFirstFailure)), LastFailureAt: f.LastFailureAt.UTC().Format(time.RFC3339), Failures: f.Failures, LastWorkedAt: "",
			}
			if !f.LastWorkedAt.IsZero() {
				failing.LastWorkedAt = f.LastWorkedAt.UTC().Format(time.RFC3339)
			}
			conn.Failing = append(conn.Failing, failing)
		}
		out.Connections = append(out.Connections, conn)
	}
	for _, change := range r.ChangedAfterFailure {
		out.SetupChangedAfterFailure = append(out.SetupChangedAfterFailure, SetupChange{At: change.At.UTC().Format(time.RFC3339), Change: changeLabel(change.Action), ByAdministrator: change.ByAdmin})
	}
	apps := len(r.SignIns.SignIns)
	for _, signIn := range r.SignIns.SignIns {
		d := signInDeadline(signIn.Lifetime, r.Self)
		if apps > 1 {
			d.App = fmt.Sprintf("app %d of %d", len(out.SignIns)+1, apps)
		}
		out.SignIns = append(out.SignIns, d)
	}
	for _, service := range r.Services {
		out.Services = append(out.Services, serviceDeadline(registrationName(r, service.ServiceClientID.String()), service.Reconnect))
	}
	if len(out.SignIns) > 0 || len(out.Services) > 0 {
		out.DeadlineNote = "Any of these can end sooner if an administrator, the directory or the service ends the sign-in."
	}
	switch {
	case !r.LoggingEnabled:
		out.Message = connectionLogsOff
	case len(out.Connections) == 0 && r.ConnectionsHidden:
		out.Message = "No recorded attempts are visible to you on this server: some were made through a route you can't see. That does not mean the connection works."
	case len(out.Connections) == 0:
		out.Message = "No connection attempts to this server were recorded for " + strings.ToLower(aboutWho(out)) + " since " + formatDate(r.RecordedSince) + ". That does not mean the connection works."
	}
	return out
}

func aboutWho(out ExplainMCPConnectionOutput) string {
	if out.About == "you" {
		return "You"
	}
	return "This person"
}

func registrationName(r *mcpconnectionhealth.PersonReport, id string) string {
	for _, registration := range r.Registrations {
		if registration.ID.String() == id {
			return plainText(registration.Name)
		}
	}
	if id == "" {
		return ""
	}
	return "a service connection"
}
