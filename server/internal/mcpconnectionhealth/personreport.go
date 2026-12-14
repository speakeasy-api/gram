package mcpconnectionhealth

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	gen "github.com/speakeasy-api/gram/server/gen/mcp_connection_health"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionattempts"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionattempts/attemptlog"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionhealth/repo"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/orggateway"
	"github.com/speakeasy-api/gram/server/internal/urn"
	usersessionsrepo "github.com/speakeasy-api/gram/server/internal/usersessions/repo"
)

// PersonQuery names whose connection to which server a report is about.
type PersonQuery struct {
	// ServerID is an MCP server or gateway in the project. Ignored with AttemptID.
	ServerID uuid.UUID
	// UserID is the person, empty for the caller. Ignored with AttemptID.
	UserID string
	// AttemptID is a Connection Logs reference: the report is about its person and server.
	AttemptID uuid.UUID
}

// Deadline unknown reasons.
const (
	// DeadlinesSharedSignIn: the server shares its MCP sign-in with other servers, so a sign-in cannot be tied to it.
	DeadlinesSharedSignIn = "shared_sign_in"
	// DeadlinesNoSignIn: the server has no MCP sign-in.
	DeadlinesNoSignIn = "no_sign_in"
	// DeadlinesNotPermitted: deadlines of another person are only for organization administrators.
	DeadlinesNotPermitted = "not_permitted"
)

// ServiceRegistration is a service the server signs in through.
type ServiceRegistration struct {
	ID   uuid.UUID
	Name string
}

// PersonReport is what was recorded about one person's connection to one server.
// It names the person only to a caller who may read everyone's connections.
type PersonReport struct {
	LoggingEnabled bool
	// RecordedSince is the earliest attempt start read.
	RecordedSince time.Time
	// ReadsAll reports a caller with log:read on the project.
	ReadsAll bool
	// Self reports a report about the caller.
	Self bool
	// Person names someone else, for a caller who reads all.
	Person *gen.ConnectionPerson

	Server        *gen.ConnectionServer
	ServerDeleted bool

	Connections []mcpconnectionattempts.PersonConnection
	// ConnectionsTruncated reports more connections than are listed.
	ConnectionsTruncated bool
	// ConnectionsHidden reports connections left out because their gateway or gateway
	// member is one the caller may not see.
	ConnectionsHidden bool
	// Names are the servers and members the connections name, by id.
	Names map[string]string
	// SignInProviders are the sign-in providers the connections name, by id, for a caller who reads all.
	SignInProviders map[string]string

	// ChangedAfterFailure are configuration changes on this server, its members, sign-in
	// or services after the earliest open failure, newest first.
	ChangedAfterFailure []mcpconnectionattempts.Change
	// ChangesTruncated reports more changes than are listed.
	ChangesTruncated bool

	SignIns PersonSignIns
	// SignInsUnknown says why sign-in deadlines were not read, empty when they were.
	SignInsUnknown string

	Services []PersonServiceConnection
	// ServicesUnknown says why service deadlines were not read, empty when they were.
	ServicesUnknown string
	Registrations   []ServiceRegistration
}

// ErrPersonNotVisible is a person the caller may not read.
var ErrPersonNotVisible = errors.New("connection not found")

// ErrServerNotFound is a server or gateway that is not in the project, or not one the caller may read.
var ErrServerNotFound = errors.New("server not found")

// ErrAttemptNotAvailable is an attempt reference that is not kept any more, or not the caller's to read.
var ErrAttemptNotAvailable = errors.New("attempt not available")

// ErrAgentAttempt is an attempt an agent or workload made; the report covers people only.
var ErrAgentAttempt = errors.New("agent attempt")

// maxReportConnections and maxReportChanges bound what one report lists.
const (
	maxReportConnections = 50
	maxReportChanges     = 20
	// maxReportChangeRows bounds the audit entries read for them, newest first.
	maxReportChangeRows = 200
)

// GetPersonReport reads one person's connection to one server for the Platform MCP. ctx
// carries the caller's grants and an auth context naming the project. The caller reads
// their own connection; reading someone else's needs log:read on the project, and their
// sign-in deadlines need organization admin.
func (s *Service) GetPersonReport(ctx context.Context, q PersonQuery) (res *PersonReport, err error) {
	ctx, cancel := s.problemsContext(ctx)
	defer cancel()
	defer func() { err = s.answerProblems(ctx, err) }()
	c, err := s.beginLogs(ctx, nil)
	if err != nil {
		return nil, err
	}
	// The report names one person.
	if err := c.refuseHidden(); err != nil {
		return nil, err
	}
	report := &PersonReport{
		LoggingEnabled: false, RecordedSince: time.Time{}, ReadsAll: c.ownSubjects == nil, Self: true, Person: nil,
		Server: nil, ServerDeleted: false, Connections: nil, ConnectionsTruncated: false, ConnectionsHidden: false, Names: map[string]string{}, SignInProviders: map[string]string{}, ChangedAfterFailure: nil, ChangesTruncated: false,
		SignIns: PersonSignIns{SignIns: nil, Truncated: false}, SignInsUnknown: "", Services: nil, ServicesUnknown: "", Registrations: nil,
	}
	callerID, err := callerUserID(ctx)
	if err != nil {
		return nil, err
	}
	now := s.now()
	if report.LoggingEnabled, err = s.loggingOn(ctx, c); err != nil {
		return nil, err
	}
	userID, serverID := q.UserID, q.ServerID
	if q.AttemptID != uuid.Nil {
		if !report.LoggingEnabled {
			return report, nil
		}
		if userID, serverID, err = s.attemptTarget(ctx, c, report, q.AttemptID, callerID, now); err != nil {
			return nil, err
		}
	}
	if userID == "" {
		userID = callerID
	}
	report.Self = userID == callerID
	if !report.Self && !report.ReadsAll {
		return nil, ErrPersonNotVisible
	}
	subject := urn.NewUserSubject(userID)

	target, err := s.connectionTarget(ctx, c, serverID)
	if err != nil {
		return nil, err
	}
	if err := s.canSeeTarget(ctx, c, report.ReadsAll, serverID, target); err != nil {
		// A reference to a route the caller can't see reads like one that is not kept.
		if q.AttemptID != uuid.Nil && errors.Is(err, ErrServerNotFound) {
			return nil, ErrAttemptNotAvailable
		}
		return nil, err
	}
	report.Server = &gen.ConnectionServer{ID: serverID.String(), Kind: target.Kind, Name: &target.Name}
	report.ServerDeleted = target.Deleted

	if report.LoggingEnabled {
		if err := s.readPersonConnections(ctx, c, report, subject, serverID, now); err != nil {
			return nil, err
		}
	}
	if !report.Self {
		ids := newCollector()
		ids.subject(subject.String())
		n, err := resolve(ctx, s.db, c, ids)
		if err != nil {
			return nil, s.unexpected(ctx, err, "load names")
		}
		report.Person = n.person(subject.String(), true)
	}
	if err := s.readDeadlines(ctx, c, report, target, subject, serverID, now); err != nil {
		return nil, err
	}
	return report, nil
}

// connectionTarget loads the server or gateway, or the project's view of the
// Organization Gateway, which has no stored row. That view signs in through the
// Organization Gateway's MCP sign-in, which every project shares.
func (s *Service) connectionTarget(ctx context.Context, c caller, serverID uuid.UUID) (repo.GetConnectionTargetRow, error) {
	if serverID == orggateway.ProjectGatewayID(c.organizationID, c.projectID) {
		issuer, _, err := orggateway.Resolve(ctx, usersessionsrepo.New(s.db), c.organizationID)
		if err != nil {
			return repo.GetConnectionTargetRow{}, s.unexpected(ctx, err, "resolve organization gateway issuer")
		}
		return repo.GetConnectionTargetRow{
			Kind: "gateway", Name: "Project Gateway", Deleted: false,
			UserSessionIssuerID: uuid.NullUUID{UUID: issuer, Valid: issuer != uuid.Nil}, IssuerMode: "shared", GrantID: uuid.Nil,
		}, nil
	}
	target, err := repo.New(s.db).GetConnectionTarget(ctx, repo.GetConnectionTargetParams{ID: serverID, ProjectID: c.projectID, OrganizationID: c.organizationID})
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return repo.GetConnectionTargetRow{}, ErrServerNotFound
	case err != nil:
		return repo.GetConnectionTargetRow{}, s.unexpected(ctx, err, "load connection target")
	}
	return target, nil
}

func callerUserID(ctx context.Context) (string, error) {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil || authCtx.UserID == "" {
		return "", oops.C(oops.CodeUnauthorized)
	}
	return authCtx.UserID, nil
}

// attemptTarget is the person and server of a Connection Logs reference the caller may
// read. A reference resolves to the person credited with the attempt, as the person
// reads credit it, so a caller who reads only their own follows references from their
// own report even when someone else started the attempt.
func (s *Service) attemptTarget(ctx context.Context, c caller, report *PersonReport, attemptID uuid.UUID, callerID string, now time.Time) (string, uuid.UUID, error) {
	row, _, err := attemptlog.Get(ctx, s.ch, attemptlog.Scope{
		OrganizationID: c.organizationID, ProjectID: c.projectID, IssuerID: uuid.Nil, IssuerServerIDs: nil, ServerID: "",
		AttemptID: attemptID, From: now.Add(-attemptlog.Retention), To: now.Add(detailLookahead), OwnSubjects: nil,
	}, now)
	if err != nil {
		return "", uuid.Nil, s.unexpected(ctx, err, "get connection attempt")
	}
	if row == nil {
		return "", uuid.Nil, ErrAttemptNotAvailable
	}
	// The attempt is the person's who received its ending, as the person reads credit it.
	subject, err := mcpconnectionattempts.CreditedSubject(ctx, s.ch, c.organizationID, attemptID, row.FirstStartedAt.Add(-time.Minute), now.Add(detailLookahead))
	if err != nil {
		return "", uuid.Nil, s.unexpected(ctx, err, "read who an attempt is credited to")
	}
	// Someone else's attempt reads exactly like one that is not kept.
	if c.ownSubjects != nil && subject != urn.NewUserSubject(callerID).String() {
		return "", uuid.Nil, ErrAttemptNotAvailable
	}
	kind, id, _ := strings.Cut(subject, ":")
	server, err := uuid.Parse(row.ServerID)
	switch {
	case kind != string(urn.SessionSubjectKindUser) && kind != "":
		return "", uuid.Nil, ErrAgentAttempt
	case id == "" || err != nil:
		return "", uuid.Nil, ErrAttemptNotAvailable
	}
	// The route the reference names, gateway member included, must be one the caller may see.
	if row.MemberID != "" {
		probe := *report
		visible, err := s.visibleConnections(ctx, c, &probe, server, []mcpconnectionattempts.PersonConnection{{
			ServerKind: "", ServerID: row.ServerID, MemberID: row.MemberID, AppKey: "", ClientFamily: "", ClientVersion: "", Reference: uuid.Nil, StartedAt: time.Time{},
			Ending: mcpconnectionattempts.Ending{Step: "", Outcome: "", Reason: "", At: time.Time{}}, SubReason: "", InProgress: false, ProviderHost: "", SignInProviderID: "", EarlierReason: "", LastConnectedAt: time.Time{}, Failing: nil,
		}})
		if err != nil {
			return "", uuid.Nil, err
		}
		if len(visible) == 0 {
			return "", uuid.Nil, ErrAttemptNotAvailable
		}
	}
	return id, server, nil
}

func (s *Service) readPersonConnections(ctx context.Context, c caller, report *PersonReport, subject urn.SessionSubject, serverID uuid.UUID, now time.Time) error {
	from := now.Add(-attemptlog.Retention)
	since, err := s.logsOnSince(ctx, c.organizationID)
	if err != nil {
		return err
	}
	from = later(from, since)
	report.RecordedSince = from
	connections, err := mcpconnectionattempts.ReadPersonConnections(ctx, s.ch, s.logsEnabled, mcpconnectionattempts.PersonFilter{
		OrganizationID: c.organizationID, ProjectID: c.projectID, Subject: subject.String(), ServerID: serverID.String(), From: from,
	}, now)
	switch {
	case errors.Is(err, mcpconnectionattempts.ErrLogsOff):
		report.LoggingEnabled = false
		return nil
	case err != nil:
		return s.unexpected(ctx, err, "read person connections")
	}
	if connections, err = s.visibleConnections(ctx, c, report, serverID, connections); err != nil {
		return err
	}
	report.ConnectionsTruncated = len(connections) > maxReportConnections
	report.Connections = connections[:min(len(connections), maxReportConnections)]

	ids := newCollector()
	ids.server(serverID.String())
	earliest := time.Time{}
	subjects := []string{serverID.String()}
	for _, conn := range connections {
		ids.server(conn.ServerID)
		ids.server(conn.MemberID)
		if report.ReadsAll {
			ids.provider(conn.SignInProviderID)
		}
		if conn.MemberID != "" {
			subjects = append(subjects, conn.MemberID)
		}
		for _, f := range conn.Failing {
			if earliest.IsZero() || f.OpenedAt.Before(earliest) {
				earliest = f.OpenedAt
			}
			if f.ServiceClientID != "" {
				subjects = append(subjects, f.ServiceClientID)
			}
		}
	}
	n, err := resolve(ctx, s.db, c, ids)
	if err != nil {
		return s.unexpected(ctx, err, "load names")
	}
	for id := range ids.servers {
		if name := n.serverName(id.String()); name != nil {
			report.Names[id.String()] = *name
		}
	}
	maps.Copy(report.SignInProviders, n.providers)
	// Setup changes are audit entries, which only people who read every connection log see.
	if !earliest.IsZero() && report.ReadsAll {
		entries, err := repo.New(s.db).ListRecentChangesOnSubjects(ctx, repo.ListRecentChangesOnSubjectsParams{
			OrganizationID: c.organizationID, SubjectIds: slices.Compact(slices.Sorted(slices.Values(subjects))),
			After: conv.ToPGTimestamptz(earliest), Before: conv.ToPGTimestamptz(now), RowLimit: maxReportChangeRows,
		})
		if err != nil {
			return s.unexpected(ctx, err, "list changes after a failure")
		}
		for _, entry := range entries {
			if !mcpconnectionattempts.IsConfigChange(entry.Action) {
				continue
			}
			if len(report.ChangedAfterFailure) == maxReportChanges {
				report.ChangesTruncated = true
				break
			}
			report.ChangedAfterFailure = append(report.ChangedAfterFailure, mcpconnectionattempts.Change{
				SubjectID: entry.SubjectID, Action: entry.Action, ByAdmin: mcpconnectionattempts.IsAdminActor(entry.ActorType, entry.ActorID, entry.IsInternal), At: entry.CreatedAt.Time,
			})
		}
		report.ChangesTruncated = report.ChangesTruncated || len(entries) == maxReportChangeRows
	}
	return nil
}

func (s *Service) readDeadlines(ctx context.Context, c caller, report *PersonReport, target repo.GetConnectionTargetRow, subject urn.SessionSubject, serverID uuid.UUID, now time.Time) error {
	if !report.Self {
		admin, err := s.authz.Decide(authz.WithoutChallenges(ctx), authz.Org(authz.OrgIDFrom(c.organizationID)).Admin())
		if err != nil || !admin.AllAllowed {
			report.SignInsUnknown, report.ServicesUnknown = DeadlinesNotPermitted, DeadlinesNotPermitted
			return nil //nolint:nilerr // a failed check reads as not permitted
		}
	}
	if !target.UserSessionIssuerID.Valid {
		report.SignInsUnknown, report.ServicesUnknown = DeadlinesNoSignIn, DeadlinesNoSignIn
		return nil
	}
	issuer := target.UserSessionIssuerID.UUID
	exclusive, err := s.signInServesOnly(ctx, c, issuer, serverID)
	if err != nil {
		return err
	}
	if target.IssuerMode == "shared" || !exclusive {
		report.SignInsUnknown = DeadlinesSharedSignIn
	} else {
		signIns, err := ReadPersonSignIns(ctx, s.db, PersonSignInFilter{
			OrganizationID: c.organizationID, ProjectID: uuid.NullUUID{UUID: c.projectID, Valid: true}, IssuerID: issuer, Subject: subject, Resource: "",
		}, now)
		if err != nil {
			return s.unexpected(ctx, err, "read person sign-ins")
		}
		report.SignIns = signIns
	}
	offeredBy := []uuid.UUID{serverID}
	if target.Kind == "gateway" {
		members, err := s.visibleGatewayMembers(ctx, c, serverID)
		if err != nil {
			return err
		}
		offeredBy = append(offeredBy, members...)
	}
	offered, err := repo.New(s.db).ListOfferedServiceRegistrations(ctx, repo.ListOfferedServiceRegistrationsParams{
		ProjectID: c.projectID, OrganizationID: c.organizationID, ServerIds: offeredBy,
	})
	if err != nil {
		return s.unexpected(ctx, err, "list offered service registrations")
	}
	if len(offered) == 0 {
		return nil
	}
	ids := make([]uuid.UUID, 0, len(offered))
	for _, o := range offered {
		ids = append(ids, o.RegistrationID)
		report.Registrations = append(report.Registrations, ServiceRegistration{ID: o.RegistrationID, Name: o.Name})
	}
	gateway := uuid.NullUUID{UUID: uuid.Nil, Valid: false}
	if target.Kind == "gateway" {
		gateway = uuid.NullUUID{UUID: serverID, Valid: true}
	}
	services, err := ReadPersonServiceConnections(ctx, s.db, PersonServiceConnectionFilter{
		OrganizationID: c.organizationID, ProjectID: c.projectID, IssuerID: issuer, GatewayID: gateway, Subject: subject, ServiceClientIDs: ids,
	}, now)
	if err != nil {
		return s.unexpected(ctx, err, "read person service connections")
	}
	report.Services = services
	return nil
}

// canSeeTarget applies the rule the server and gateway pages use: a live MCP server or
// gateway the caller may read. A removed one is named only to people who read every
// connection log, who see it in Connection Logs already; for anyone else it is not found.
// The project's view of the Organization Gateway is the project's to read.
func (s *Service) canSeeTarget(ctx context.Context, c caller, readsAll bool, serverID uuid.UUID, target repo.GetConnectionTargetRow) error {
	if target.Deleted {
		if readsAll {
			return nil
		}
		return ErrServerNotFound
	}
	if serverID == orggateway.ProjectGatewayID(c.organizationID, c.projectID) {
		return nil
	}
	project := authz.ProjectIDOf(c.projectID)
	decision, err := s.authz.Decide(authz.WithoutChallenges(ctx), authz.MCPServer(authz.MCPServerIDOf(target.GrantID), project).Read())
	if err != nil {
		return fmt.Errorf("check the server: %w", err)
	}
	if !decision.AllAllowed {
		return ErrServerNotFound
	}
	return nil
}

// signInServesOnly reports whether the MCP sign-in serves only this server or gateway,
// so its sign-ins, which record no server, are this target's.
func (s *Service) signInServesOnly(ctx context.Context, c caller, issuer, serverID uuid.UUID) (bool, error) {
	ids, err := repo.New(s.db).ListIssuerServerIDs(ctx, repo.ListIssuerServerIDsParams{
		ProjectID: c.projectID, IssuerID: uuid.NullUUID{UUID: issuer, Valid: true}, OrganizationID: c.organizationID,
	})
	if err != nil {
		return false, s.unexpected(ctx, err, "list the MCP sign-in's servers")
	}
	return len(ids) == 1 && ids[0] == serverID, nil
}

// visibleGatewayMembers are the servers currently placed in the gateway that the caller
// may see, by the gateway member list's rule: reading the gateway or the member, unless
// the member is blocked.
func (s *Service) visibleGatewayMembers(ctx context.Context, c caller, gatewayID uuid.UUID) ([]uuid.UUID, error) {
	placements, err := repo.New(s.db).ListGatewayPlacements(ctx, repo.ListGatewayPlacementsParams{ProjectID: c.projectID, GatewayIds: []uuid.UUID{gatewayID}})
	if err != nil {
		return nil, s.unexpected(ctx, err, "load gateway members")
	}
	ids := make([]uuid.UUID, 0, len(placements))
	for _, p := range placements {
		ids = append(ids, p.MemberID)
	}
	if len(ids) == 0 {
		return nil, nil
	}
	live, err := repo.New(s.db).ListLiveServerGrants(ctx, repo.ListLiveServerGrantsParams{ProjectID: c.projectID, Ids: ids})
	if err != nil {
		return nil, s.unexpected(ctx, err, "load gateway members")
	}
	project := authz.ProjectIDOf(c.projectID)
	gatewayRead := authz.MCPServer(authz.MCPServerIDOf(gatewayID), project).Read()
	checks := make([]authz.Check, len(live))
	for i, row := range live {
		checks[i] = authz.Either(gatewayRead, authz.MCPServer(authz.MCPServerIDOf(row.GrantID), project).Read())
	}
	if len(checks) == 0 {
		return nil, nil
	}
	decision, err := s.authz.Decide(authz.WithoutChallenges(ctx), checks...)
	if err != nil {
		return nil, fmt.Errorf("check gateway members: %w", err)
	}
	visible := make([]uuid.UUID, 0, len(live))
	for i, row := range live {
		if decision.Each[i].Allowed {
			visible = append(visible, row.ID)
		}
	}
	return visible, nil
}

// visibleConnections leaves out connections the caller may not see by where they were
// actually made:
//   - through another gateway (a report on one of its members): that gateway must be
//     one the caller may read, or, once removed, the caller must read every log;
//   - on a member of the reported gateway: a current member is seen by reading the
//     gateway or the member, unless the member is blocked; a former member only by
//     reading the member; a removed one only by reading every log.
func (s *Service) visibleConnections(ctx context.Context, c caller, report *PersonReport, targetID uuid.UUID, connections []mcpconnectionattempts.PersonConnection) ([]mcpconnectionattempts.PersonConnection, error) {
	target := targetID.String()
	projectGateway := orggateway.ProjectGatewayID(c.organizationID, c.projectID).String()
	parents, members := map[uuid.UUID]bool{}, map[uuid.UUID]bool{}
	for _, conn := range connections {
		if conn.ServerID != target && conn.ServerID != projectGateway {
			if id, err := uuid.Parse(conn.ServerID); err == nil {
				parents[id] = false
			}
		}
		if conn.ServerID == target {
			if id, err := uuid.Parse(conn.MemberID); err == nil {
				members[id] = false
			}
		}
	}
	if len(parents) == 0 && len(members) == 0 {
		return connections, nil
	}
	queries := repo.New(s.db)
	liveParents, err := queries.ListLiveGateways(ctx, repo.ListLiveGatewaysParams{ProjectID: c.projectID, OrganizationID: c.organizationID, Ids: slices.Collect(maps.Keys(parents))})
	if err != nil {
		return nil, s.unexpected(ctx, err, "load gateways")
	}
	liveMembers, err := queries.ListLiveServerGrants(ctx, repo.ListLiveServerGrantsParams{ProjectID: c.projectID, Ids: slices.Collect(maps.Keys(members))})
	if err != nil {
		return nil, s.unexpected(ctx, err, "load gateway members")
	}
	placements, err := queries.ListGatewayPlacements(ctx, repo.ListGatewayPlacementsParams{ProjectID: c.projectID, GatewayIds: []uuid.UUID{targetID}})
	if err != nil {
		return nil, s.unexpected(ctx, err, "load gateway members")
	}
	placed := map[uuid.UUID]bool{}
	for _, p := range placements {
		placed[p.MemberID] = true
	}
	project := authz.ProjectIDOf(c.projectID)
	gatewayRead := authz.MCPServer(authz.MCPServerIDOf(targetID), project).Read()
	var checks []authz.Check
	var decide []func(bool)
	live := map[uuid.UUID]bool{}
	for _, id := range liveParents {
		live[id] = true
		checks = append(checks, authz.MCPServer(authz.MCPServerIDOf(id), project).Read())
		decide = append(decide, func(allowed bool) { parents[id] = allowed })
	}
	for _, row := range liveMembers {
		live[row.ID] = true
		check := authz.MCPServer(authz.MCPServerIDOf(row.GrantID), project).Read()
		if placed[row.ID] {
			check = authz.Either(gatewayRead, check)
		}
		checks = append(checks, check)
		decide = append(decide, func(allowed bool) { members[row.ID] = allowed })
	}
	if len(checks) > 0 {
		decision, err := s.authz.Decide(authz.WithoutChallenges(ctx), checks...)
		if err != nil {
			return nil, fmt.Errorf("check gateways and members: %w", err)
		}
		for i, set := range decide {
			set(decision.Each[i].Allowed)
		}
	}
	// A removed gateway or member is the full-log reader's, as Connection Logs shows it.
	seen := func(id uuid.UUID, allowed map[uuid.UUID]bool) bool {
		if !live[id] {
			return report.ReadsAll
		}
		return allowed[id]
	}
	visible := make([]mcpconnectionattempts.PersonConnection, 0, len(connections))
	for _, conn := range connections {
		hidden := false
		if parent, err := uuid.Parse(conn.ServerID); err == nil && conn.ServerID != target && conn.ServerID != projectGateway {
			hidden = !seen(parent, parents)
		}
		if member, err := uuid.Parse(conn.MemberID); err == nil && conn.ServerID == target {
			hidden = hidden || !seen(member, members)
		}
		if hidden {
			report.ConnectionsHidden = true
			continue
		}
		visible = append(visible, conn)
	}
	return visible, nil
}
