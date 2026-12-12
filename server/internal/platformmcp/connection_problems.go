package platformmcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	gen "github.com/speakeasy-api/gram/server/gen/mcp_connection_health"
	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionhealth"
	"github.com/speakeasy-api/gram/server/internal/oops"
	usersrepo "github.com/speakeasy-api/gram/server/internal/users/repo"
)

// ConnectionHealthReader is the dashboard's connection health read, which the
// connection tools call as the caller. The context carries the caller's grants
// and an auth context naming the project, as a dashboard request does.
type ConnectionHealthReader interface {
	ListProjectSuspectedProblems(ctx context.Context, payload *gen.ListProjectSuspectedProblemsPayload) (*gen.ListProjectSuspectedProblemsResult, error)
	GetProjectSuspectedProblem(ctx context.Context, problemID string) (*gen.GetSuspectedProblemResult, error)
	GetPersonReport(ctx context.Context, query mcpconnectionhealth.PersonQuery) (*mcpconnectionhealth.PersonReport, error)
	ListProjectSuspectedProblemsOn(ctx context.Context, serverID string) (mcpconnectionhealth.ServerProblems, error)
	GetSignInSuspectedProblem(ctx context.Context, payload *gen.GetSuspectedProblemPayload) (*gen.GetSuspectedProblemResult, error)
	ViewerScope(ctx context.Context) (gen.ConnectionViewerScope, error)
}

// ConnectionHealthService serves the connection tools. They report what was
// recorded; they never say how to fix it.
type ConnectionHealthService struct {
	health     ConnectionHealthReader
	reader     *PostgresReader
	references *subjectReferenceCodec
	budget     OperationBudget
	now        func() time.Time
}

// WithConnectionHealth enables the connection tools. Without a reference key
// they stay unavailable: people are only ever named through opaque references.
func (r *PostgresReader) WithConnectionHealth(health ConnectionHealthReader, budget OperationBudget, referenceKeyMaterial string) *PostgresReader {
	codec, err := newSubjectReferenceCodec(referenceKeyMaterial)
	if r == nil || health == nil || err != nil {
		return r
	}
	r.connectionHealth = &ConnectionHealthService{health: health, reader: r, references: codec, budget: budget, now: time.Now}
	return r
}

// ConnectionHealth is the connection tools' service, or nil when they are unavailable.
func (r *PostgresReader) ConnectionHealth() *ConnectionHealthService {
	if r == nil {
		return nil
	}
	return r.connectionHealth
}

const (
	maxConnectionProblems      = 25
	maxConnectionProblemPeople = 20
	maxConnectionProblemList   = 20
	maxConnectionText          = 300
)

// connectionHealthRefusal is a readable reason a connection read gave no answer.
func connectionHealthRefusal(code, message string) error {
	payload, err := json.Marshal(operationBudgetResult{Code: code, Reason: "", SetupCategory: "", Actions: nil, Message: message})
	if err != nil {
		payload = []byte(`{"code":"` + code + `"}`)
	}
	return &ToolRefusalError{Code: code, Payload: string(payload)}
}

// ConnectionLogPermission names, in the dashboard's words, what reads other people's
// connection activity. The connection health service decides it; the tools only say it.
const ConnectionLogPermission = mcpconnectionhealth.ConnectionReadPermission

// discoveryConnectionLog lists the tools to anyone holding either scope that can open
// other people's connection activity.
var discoveryConnectionLog = []authz.Scope{authz.ScopeMCPWrite, authz.ScopeLogRead}

const (
	connectionHealthNotEnabled = "Connection health is not switched on for you or your organization yet, so these tools cannot read connections. This says nothing about connection logging or whether connections work."
	connectionNotFound         = "Nothing matching that is in this project, or it isn't one you can see."
	connectionRolloutUnknown   = "Speakeasy could not check whether connection health is switched on for you. Try again later. This says nothing about whether connections work."
	connectionHealthSlow       = "Reading connections took too long. Try again in a minute."
	connectionLogsOff          = "Connection logging is off for this organization, so no connection attempts are recorded. Nothing here means the connections are healthy."
	problemNotFound            = "No suspected problem with that id is listed for the project now. It may have cleared, or the page it came from groups it differently from the project; list_connection_problems shows the current ones."
	connectionNeedsLogRead     = "Seeing other people's connection problems needs " + ConnectionLogPermission + ". Without it you can only check your own connections."
	invalidConnectionServerID  = "mcp_id is not an MCP server or gateway ID. Use an mcp_id from find_mcp, or a gateway's ID, with no prefix."
)

// connectionServerID is a server or gateway ID in its canonical form, or false for one that is not an ID at all.
func connectionServerID(value string) (string, bool) {
	value = strings.TrimSpace(value)
	// Parse alone also takes braced and prefixed forms; only the plain form is an ID.
	id, err := uuid.Parse(value)
	if len(value) != 36 || err != nil || id == uuid.Nil {
		return "", false
	}
	return id.String(), true
}

// healthError turns the dashboard read's errors into the tools' own.
func healthError(err error) error {
	if err == nil {
		return nil
	}
	switch {
	case errors.Is(err, mcpconnectionhealth.ErrSwitchedOff):
		return connectionHealthRefusal(unavailableCode, connectionHealthNotEnabled)
	case errors.Is(err, mcpconnectionhealth.ErrRolloutUnknown):
		return connectionHealthRefusal("try_again", connectionRolloutUnknown)
	}
	shareable, ok := errors.AsType[*oops.ShareableError](err)
	if !ok {
		return fmt.Errorf("read connection health: %w", err)
	}
	switch shareable.Code {
	case oops.CodeNotFound:
		return connectionHealthRefusal("not_found", connectionNotFound)
	case oops.CodeUnavailable:
		return connectionHealthRefusal("try_again", connectionHealthSlow)
	case oops.CodeForbidden, oops.CodeUnauthorized:
		return ErrForbidden
	case oops.CodeBadRequest:
		return connectionHealthRefusal("invalid_request", "That request is not valid. Check the ids and try again.")
	default:
		return fmt.Errorf("read connection health: %w", err)
	}
}

// projectContext is ctx as a dashboard request in the project: the caller's
// grants, with the project the read is scoped to, and the caller's stored email,
// so the rollout flag answers for them as it does on their dashboard.
func (s *ConnectionHealthService) projectContext(ctx context.Context, project ResolvedProject) (context.Context, error) {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil {
		return ctx, ErrUnavailable
	}
	inProject := *authCtx
	inProject.ProjectID = &project.ID
	inProject.ProjectSlug = &project.Slug
	if inProject.Email == nil && inProject.UserID != "" {
		user, err := usersrepo.New(s.reader.db).GetUser(ctx, inProject.UserID)
		switch {
		case err == nil && !user.DeletedAt.Valid:
			inProject.Email = &user.Email
		case err != nil && !errors.Is(err, pgx.ErrNoRows) && ctx.Err() == nil:
			// The email only picks the rollout flag's person; without it the organization decides.
			s.reader.logger.WarnContext(ctx, "load connection reader email", attr.SlogError(err))
		}
	}
	return contextvalues.SetAuthContext(ctx, &inProject), nil
}

// resolve checks the caller may read the project and returns the context its reads run in.
func (s *ConnectionHealthService) resolve(ctx context.Context, principal Principal, projectID string) (context.Context, ResolvedProject, error) {
	if s == nil || s.health == nil || s.reader == nil {
		return ctx, ResolvedProject{}, ErrUnavailable
	}
	if err := s.budget.Allow(ctx, principal); err != nil {
		return ctx, ResolvedProject{}, err
	}
	project, err := s.reader.ResolveProjectRead(ctx, principal, FindMCPInput{ProjectID: projectID, ProjectSlug: "", Query: "", Cursor: "", Limit: 0, Readiness: ""})
	if err != nil {
		return ctx, ResolvedProject{}, err
	}
	scoped, err := s.projectContext(ctx, project)
	return scoped, project, err
}

// requireReadsAll refuses a caller who may not read everyone's connections in the
// project, before anything else is read, the logging setting included.
func (s *ConnectionHealthService) requireReadsAll(scoped context.Context) error {
	viewer, err := s.health.ViewerScope(scoped)
	if err != nil {
		return healthError(err)
	}
	if viewer != "all" {
		return connectionHealthRefusal("permission_denied", connectionNeedsLogRead)
	}
	return nil
}

// plainText keeps names and labels as one short line of data, so a name cannot
// carry layout or hidden characters into an answer. An email address in it is
// masked: a person's display name can be their email.
func plainText(value string) string {
	cleaned := strings.Map(func(r rune) rune {
		switch {
		case r == '\n' || r == '\r' || r == '\t':
			return ' '
		case unicode.IsControl(r) || unicode.Is(unicode.Cf, r):
			return -1
		}
		return r
	}, value)
	// Addresses are never parsed: every run of text between whitespace outside double
	// quotes that holds an @ is masked whole, so a quoted local part with spaces or an
	// address list stays one run and nothing of it shows.
	var runs []string
	run, quoted := strings.Builder{}, false
	for _, r := range cleaned + " " {
		if r == '"' {
			quoted = !quoted
		}
		if unicode.IsSpace(r) && !quoted {
			if run.Len() > 0 {
				runs = append(runs, run.String())
				run.Reset()
			}
			continue
		}
		run.WriteRune(r)
	}
	if run.Len() > 0 {
		runs = append(runs, run.String())
	}
	for i, r := range runs {
		if strings.Contains(r, "@") {
			runs[i] = maskSubject(r)
		}
	}
	cleaned = strings.Join(runs, " ")
	if runes := []rune(cleaned); len(runes) > maxConnectionText {
		cleaned = string(runes[:maxConnectionText]) + "…"
	}
	return cleaned
}

func plainPtr(value *string) string {
	if value == nil {
		return ""
	}
	return plainText(*value)
}

// problemRules are the dashboard's sentences for why a problem is listed. They name no
// step: one part can fail at signing in, at connecting an account or at a request.
var problemRules = map[gen.SuspectedProblemRule]string{
	"same_service":     "2 or more people got the same kind of failure from one service and have had no success since.",
	"same_server":      "2 or more people got the same kind of failure on one server and have had no success since.",
	"same_app_version": "2 or more people on one app version got the same kind of failure and have had no success since.",
	"one_person":       "One person got the same kind of failure for 24 hours and has had no success since.",
}

// failureSources are the dashboard's "Came from" labels.
var failureSources = map[gen.ConnectionFailureSource]string{
	"service":           "The service",
	"server":            "The MCP server",
	"app":               "The AI app",
	"identity_provider": "The identity provider",
	"speakeasy_setting": "A Speakeasy setting",
	"speakeasy":         "Speakeasy",
}

// partLabel says which part of the connection failed.
func partLabel(part gen.SuspectedProblemPart) string {
	if part == "speakeasy" {
		return "the app connecting to Speakeasy"
	}
	return "connecting to the service"
}

// ConnectionPlace is a server, gateway or toolset a problem or connection touched.
type ConnectionPlace struct {
	Name string `json:"name,omitempty"`
	// MCPID is set for an MCP server: pass it to get_mcp_diagnostics or get_mcp_readiness.
	MCPID string `json:"mcp_id,omitempty"`
	// GatewayID is set for a gateway.
	GatewayID string `json:"gateway_id,omitempty"`
	// Member is the gateway member server, when the failure was on one.
	Member *ConnectionMember `json:"member,omitempty"`
}

// ConnectionMember is a server behind a gateway.
type ConnectionMember struct {
	Name string `json:"name,omitempty"`
	// MCPID is the member MCP server's ID.
	MCPID string `json:"mcp_id,omitempty"`
}

func placeOf(server, member *gen.ConnectionServer) *ConnectionPlace {
	if server == nil {
		return nil
	}
	place := &ConnectionPlace{Name: plainPtr(server.Name), MCPID: "", GatewayID: "", Member: nil}
	switch server.Kind {
	case "mcp":
		place.MCPID = server.ID
	case "gateway", "meta":
		place.GatewayID = server.ID
	}
	if member != nil {
		place.Member = &ConnectionMember{Name: plainPtr(member.Name), MCPID: member.ID}
	}
	return place
}

// ConnectionApp is an AI app as Connection Logs names it.
type ConnectionApp struct {
	Name    string `json:"name"`
	Version string `json:"version,omitempty"`
}

func appOf(app *gen.ConnectionApp) ConnectionApp {
	if app == nil {
		return ConnectionApp{Name: "", Version: ""}
	}
	return ConnectionApp{Name: plainText(app.Name), Version: plainPtr(app.Version)}
}

// ConnectionProblem is one suspected problem as the project's list shows it.
type ConnectionProblem struct {
	ProblemID string `json:"problem_id"`
	Headline  string `json:"headline"`
	Fact      string `json:"fact"`
	Rule      string `json:"rule"`
	Part      string `json:"part"`
	Since     string `json:"since"`
	// SinceStart says whether Since is when it started (first_failure), or only the earliest
	// failure recorded (earliest_seen).
	SinceStart   string `json:"since_start"`
	LastFailedAt string `json:"last_failed_at"`
	PeopleCount  int64  `json:"people_count"`
	// Server is the MCP server or gateway whose page lists the problem, when there is one.
	Server *ConnectionPlace `json:"server,omitempty"`
}

func problemOf(id string, rule gen.SuspectedProblemRule, part gen.SuspectedProblemPart, headline, fact, since string, sinceStart *gen.SuspectedProblemStart, last string, people int64) ConnectionProblem {
	// The tools report facts only; the dashboard's fact can end with advice.
	fact = strings.ReplaceAll(fact, mcpconnectionhealth.ConnectLinkAdvice, "")
	return ConnectionProblem{
		ProblemID: id, Headline: plainText(headline), Fact: plainText(fact),
		Rule: problemRules[rule], Part: partLabel(part),
		Since: since, SinceStart: string(conv.PtrValOr(sinceStart, "first_failure")), LastFailedAt: last, PeopleCount: people, Server: nil,
	}
}

// ListConnectionProblemsInput names the project, and optionally one server.
type ListConnectionProblemsInput struct {
	// ProjectID replaces ProjectSlug before the handler runs.
	ProjectID   string `json:"-"`
	ProjectSlug string `json:"project_slug" jsonschema:"the project's slug, as list_projects returns it"`
	MCPID       string `json:"mcp_id,omitempty" jsonschema:"optional MCP server or gateway ID; keeps the problems with a failure on it, directly or as a gateway member"`
}

// ListConnectionProblemsOutput is the project's suspected connection problems.
type ListConnectionProblemsOutput struct {
	ProjectSlug    string              `json:"project_slug"`
	LoggingEnabled bool                `json:"logging_enabled"`
	Problems       []ConnectionProblem `json:"problems"`
	Total          int64               `json:"total"`
	// Truncated reports more problems than were read or returned.
	Truncated bool `json:"truncated,omitempty"`
	// Message explains an empty list that does not mean nothing is failing.
	Message string `json:"message,omitempty"`
}

// ListConnectionProblems is the project's suspected problems, as the project Overview lists them.
func (s *ConnectionHealthService) ListConnectionProblems(ctx context.Context, principal Principal, input ListConnectionProblemsInput) (ListConnectionProblemsOutput, error) {
	serverID, ok := "", true
	if input.MCPID != "" {
		serverID, ok = connectionServerID(input.MCPID)
	}
	if !ok {
		return ListConnectionProblemsOutput{}, connectionHealthRefusal("invalid_request", invalidConnectionServerID)
	}
	scoped, project, err := s.resolve(ctx, principal, input.ProjectID)
	if err != nil {
		return ListConnectionProblemsOutput{}, err
	}
	if err := s.requireReadsAll(scoped); err != nil {
		return ListConnectionProblemsOutput{}, err
	}
	output := ListConnectionProblemsOutput{ProjectSlug: project.Slug, LoggingEnabled: false, Problems: []ConnectionProblem{}, Total: 0, Truncated: false, Message: ""}
	var listed *gen.ListProjectSuspectedProblemsResult
	if serverID != "" {
		var on mcpconnectionhealth.ServerProblems
		on, err = s.health.ListProjectSuspectedProblemsOn(scoped, serverID)
		listed = on.ListProjectSuspectedProblemsResult
	} else {
		limit := 100
		listed, err = s.health.ListProjectSuspectedProblems(scoped, &gen.ListProjectSuspectedProblemsPayload{Limit: &limit, SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil})
	}
	if err != nil {
		return ListConnectionProblemsOutput{}, healthError(err)
	}
	output.LoggingEnabled = listed.LoggingEnabled
	switch {
	case listed.ViewerScope != "all":
		return ListConnectionProblemsOutput{}, connectionHealthRefusal("permission_denied", connectionNeedsLogRead)
	case !listed.LoggingEnabled:
		output.Message = connectionLogsOff
		return output, nil
	}
	for _, p := range listed.Problems {
		problem := problemOf(p.ID, p.Rule, p.Part, p.Headline, p.Fact, p.Since, p.SinceStart, p.LastFailedAt, p.PeopleCount)
		if p.Server != nil {
			problem.Server = &ConnectionPlace{Name: plainPtr(p.Server.Name), MCPID: p.Server.ID, GatewayID: "", Member: nil}
		}
		output.Problems = append(output.Problems, problem)
	}
	output.Total = listed.ProblemsTotal
	output.Truncated = len(output.Problems) > maxConnectionProblems || int64(len(listed.Problems)) < listed.ProblemsTotal
	output.Problems = output.Problems[:min(len(output.Problems), maxConnectionProblems)]
	switch {
	case len(output.Problems) == 0 && output.Total > 0:
		output.Message = fmt.Sprintf("%d suspected problems have a failure on this server, but none is among the problems one read returns, so they are not listed. There are suspected problems here.", output.Total)
	case len(output.Problems) == 0:
		output.Message = "No suspected problems right now. A problem is listed when 2 or more people fail the same way, or one person fails for 24 hours; a single person's recent failure is not listed here."
	}
	return output, nil
}

// ExplainConnectionProblemInput names one problem from list_connection_problems.
type ExplainConnectionProblemInput struct {
	// ProjectID replaces ProjectSlug before the handler runs.
	ProjectID   string `json:"-"`
	ProjectSlug string `json:"project_slug" jsonschema:"the project's slug, as list_projects returns it"`
	ProblemID   string `json:"problem_id" jsonschema:"the problem_id list_connection_problems returned"`
	SignInID    string `json:"sign_in_id,omitempty" jsonschema:"optional MCP sign-in ID the problem was listed under, as the dashboard passes it; reads the problem as that sign-in's page groups it"`
}

// ConnectionProblemReason is a failure reason the problem's episodes recorded, as the
// first or the latest failure of a person's connection.
type ConnectionProblemReason struct {
	Reason string `json:"reason"`
	// WhatHappened is the sentence Connection Logs shows administrators for this reason.
	WhatHappened string `json:"what_happened"`
}

// ConnectionProblemPerson is one person failing in a problem.
type ConnectionProblemPerson struct {
	Name        string `json:"name,omitempty"`
	MaskedEmail string `json:"masked_email,omitempty"`
	// PersonReference names the person to explain_mcp_connection. It expires.
	PersonReference string          `json:"person_reference,omitempty"`
	Kind            string          `json:"kind"`
	Apps            []ConnectionApp `json:"apps"`
	// MoreApps reports apps the person used that are not listed.
	MoreApps bool `json:"more_apps,omitempty"`
	// ServersTotal counts the person's servers before the list was cut.
	Servers       []ConnectionPlace `json:"servers"`
	ServersTotal  int64             `json:"servers_total"`
	FirstFailedAt string            `json:"first_failed_at"`
	// FirstFailedStart is first_failed_at's kind, as SinceStart is since's.
	FirstFailedStart string `json:"first_failed_start"`
	Attempts         int64  `json:"attempts"`
}

// ConnectionProblemServer is one server a problem's failures were on.
type ConnectionProblemServer struct {
	ConnectionPlace
	Attempts int64 `json:"attempts"`
}

// ConnectionProblemDetail is one problem with who and what it covers.
type ConnectionProblemDetail struct {
	ConnectionProblem
	// FailureCameFrom is the recorded party that returned the failures, when all agree.
	FailureCameFrom string `json:"failure_came_from,omitempty"`
	// LastConnectedAt is when the part that broke was last seen working. For a server
	// it is when the server last answered anyone, which may not be these people.
	LastConnectedAt string                    `json:"last_connected_at,omitempty"`
	Reasons         []ConnectionProblemReason `json:"reasons"`
	People          []ConnectionProblemPerson `json:"people"`
	PeopleTotal     int64                     `json:"people_total"`
	Servers         []ConnectionProblemServer `json:"servers"`
	ServersTotal    int64                     `json:"servers_total"`
	// ReasonsTruncated reports more recorded reasons than are listed.
	ReasonsTruncated bool `json:"reasons_truncated,omitempty"`
	// ServerCount is how many MCP servers or gateways the problem's failures reached, when it is known.
	ServerCount *int64 `json:"server_count,omitempty"`
	AsOf        string `json:"as_of"`
}

// ExplainConnectionProblemOutput is one problem, or why there is none.
type ExplainConnectionProblemOutput struct {
	ProjectSlug    string                   `json:"project_slug"`
	LoggingEnabled bool                     `json:"logging_enabled"`
	Found          bool                     `json:"found"`
	Problem        *ConnectionProblemDetail `json:"problem,omitempty"`
	Message        string                   `json:"message,omitempty"`
}

// ExplainConnectionProblem is one problem's facts: its people, servers, apps and recorded reasons.
func (s *ConnectionHealthService) ExplainConnectionProblem(ctx context.Context, principal Principal, input ExplainConnectionProblemInput) (ExplainConnectionProblemOutput, error) {
	scoped, project, err := s.resolve(ctx, principal, input.ProjectID)
	if err != nil {
		return ExplainConnectionProblemOutput{}, err
	}
	output := ExplainConnectionProblemOutput{ProjectSlug: project.Slug, LoggingEnabled: false, Found: false, Problem: nil, Message: ""}
	// Permission first, so nothing else is read or said to a caller without it.
	if err := s.requireReadsAll(scoped); err != nil {
		return ExplainConnectionProblemOutput{}, err
	}
	id := strings.TrimSpace(input.ProblemID)
	if id == "" {
		return ExplainConnectionProblemOutput{}, connectionHealthRefusal("invalid_request", "Name a problem_id from list_connection_problems.")
	}
	var got *gen.GetSuspectedProblemResult
	if signIn := strings.TrimSpace(input.SignInID); signIn != "" {
		got, err = s.health.GetSignInSuspectedProblem(scoped, &gen.GetSuspectedProblemPayload{UserSessionIssuerID: signIn, ID: id, ServerID: nil, SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil})
		// An unknown, removed or other project's sign-in: one answer, with nothing said about logging.
		if shareable, ok := errors.AsType[*oops.ShareableError](err); ok && !errors.Is(err, mcpconnectionhealth.ErrSwitchedOff) && !errors.Is(err, mcpconnectionhealth.ErrRolloutUnknown) && (shareable.Code == oops.CodeNotFound || shareable.Code == oops.CodeBadRequest) {
			return ExplainConnectionProblemOutput{}, connectionHealthRefusal("not_found", "No MCP sign-in with that sign_in_id is in this project. Leave sign_in_id out to read the problem as the project groups it.")
		}
	} else {
		got, err = s.health.GetProjectSuspectedProblem(scoped, id)
	}
	if err != nil {
		return ExplainConnectionProblemOutput{}, healthError(err)
	}
	output.LoggingEnabled = got.LoggingEnabled
	switch {
	case got.ViewerScope != "all":
		return ExplainConnectionProblemOutput{}, connectionHealthRefusal("permission_denied", connectionNeedsLogRead)
	case !got.LoggingEnabled:
		output.Message = connectionLogsOff
		return output, nil
	case !got.Found || got.Problem == nil:
		output.Message = problemNotFound
		return output, nil
	}
	p := got.Problem
	detail := &ConnectionProblemDetail{
		ConnectionProblem: problemOf(p.ID, p.Rule, p.Part, p.Headline, p.Fact, p.Since, p.SinceStart, p.LastFailedAt, p.PeopleCount),
		FailureCameFrom:   "",
		LastConnectedAt:   "",
		Reasons:           make([]ConnectionProblemReason, 0, len(p.Messages)),
		People:            make([]ConnectionProblemPerson, 0, min(len(p.People), maxConnectionProblemPeople)),
		PeopleTotal:       p.PeopleTotal,
		Servers:           make([]ConnectionProblemServer, 0, len(p.Servers)),
		ServersTotal:      p.ServersTotal,
		ServerCount:       nil,
		ReasonsTruncated:  false,
		AsOf:              p.AsOf,
	}
	if p.Source != nil {
		detail.FailureCameFrom = failureSources[*p.Source]
	}
	detail.ServerCount = p.ServerCount
	if p.ServerLink != nil {
		detail.Server = &ConnectionPlace{Name: plainPtr(p.ServerLink.Name), MCPID: p.ServerLink.ID, GatewayID: "", Member: nil}
	}
	if p.LastConnectedAt != nil {
		detail.LastConnectedAt = *p.LastConnectedAt
	}
	detail.ReasonsTruncated = len(p.Messages) > maxConnectionProblemList
	for _, m := range p.Messages[:min(len(p.Messages), maxConnectionProblemList)] {
		what := m.Message
		if m.AdminMessage != nil && *m.AdminMessage != "" {
			what = *m.AdminMessage
		}
		// The sentences are the catalog's own; the reason is a recorded code. Both are kept to plain text anyway.
		detail.Reasons = append(detail.Reasons, ConnectionProblemReason{Reason: plainText(m.Reason), WhatHappened: plainText(what)})
	}
	now := s.now()
	for _, person := range p.People[:min(len(p.People), maxConnectionProblemPeople)] {
		view := ConnectionProblemPerson{Name: "", MaskedEmail: "", PersonReference: "", Kind: "", Apps: []ConnectionApp{}, MoreApps: person.AppsTotal > int64(len(person.Apps)), Servers: []ConnectionPlace{}, ServersTotal: person.ServersTotal, FirstFailedAt: person.FirstFailedAt, FirstFailedStart: string(conv.PtrValOr(person.FirstFailedStart, "first_failure")), Attempts: person.Attempts}
		if person.Person != nil {
			view.Kind = person.Person.Kind
			view.Name = plainPtr(person.Person.Name)
			if person.Person.Email != nil {
				view.MaskedEmail = maskSubject(*person.Person.Email)
			}
			if person.Person.UserID != nil && *person.Person.UserID != "" {
				if reference, err := s.references.Encode(principal, subjectKindAccessMember, *person.Person.UserID, now); err == nil {
					view.PersonReference = reference
				}
			}
		}
		for _, app := range person.Apps {
			view.Apps = append(view.Apps, appOf(app))
		}
		for _, place := range person.Servers {
			if converted := placeOf(place.Server, place.Member); converted != nil {
				view.Servers = append(view.Servers, *converted)
			}
		}
		detail.People = append(detail.People, view)
	}
	for _, server := range p.Servers[:min(len(p.Servers), maxConnectionProblemList)] {
		if converted := placeOf(server.Server, server.Member); converted != nil {
			detail.Servers = append(detail.Servers, ConnectionProblemServer{ConnectionPlace: *converted, Attempts: server.Attempts})
		}
	}
	output.Found, output.Problem = true, detail
	return output, nil
}
