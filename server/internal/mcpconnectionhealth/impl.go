// Package mcpconnectionhealth serves the MCP connection health pages: Connection
// Logs, the sign-in summary, session activity and denied clients for one MCP
// authentication provider in a project.
package mcpconnectionhealth

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"log/slog"
	"slices"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.opentelemetry.io/otel/trace"
	goahttp "goa.design/goa/v3/http"
	"goa.design/goa/v3/security"
	"golang.org/x/sync/singleflight"

	srv "github.com/speakeasy-api/gram/server/gen/http/mcp_connection_health/server"
	gen "github.com/speakeasy-api/gram/server/gen/mcp_connection_health"
	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/auth"
	"github.com/speakeasy-api/gram/server/internal/auth/sessions"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/feature"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionattempts"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionattempts/attemptlog"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionattempts/problems"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionhealth/repo"
	"github.com/speakeasy-api/gram/server/internal/middleware"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/orggateway"
	"github.com/speakeasy-api/gram/server/internal/urn"
	usersessionsrepo "github.com/speakeasy-api/gram/server/internal/usersessions/repo"
)

// LogsEnabled reports whether an organization has the logs product feature on.
type LogsEnabled func(ctx context.Context, organizationID string) (bool, error)

const (
	viewerScopeAll gen.ConnectionViewerScope = "all"
	viewerScopeOwn gen.ConnectionViewerScope = "own"
)

type Service struct {
	tracer      trace.Tracer
	logger      *slog.Logger
	db          *pgxpool.Pool
	ch          driver.Conn
	auth        *auth.Auth
	authz       *authz.Engine
	features    feature.Provider
	logsEnabled LogsEnabled
	now         func() time.Time

	// problemKeys derives the per-organization key that makes the id of a problem
	// about one person opaque while people are hidden. Nil leaves those problems out.
	problemKeys mcpconnectionattempts.DeriveKey

	// problemsDeadline bounds one suspected problems request.
	problemsDeadline time.Duration

	// projectFlights merges concurrent reads of one project's suspected problems.
	projectFlights singleflight.Group

	// flightStarted, flightJoined and flightDone are test seams: a shared read starts, a caller joins one, it ends.
	flightStarted func()
	flightJoined  func()
	flightDone    func()
}

var _ gen.Service = (*Service)(nil)
var _ gen.Auther = (*Service)(nil)

func NewService(
	logger *slog.Logger,
	tracerProvider trace.TracerProvider,
	db *pgxpool.Pool,
	ch driver.Conn,
	sessionManager *sessions.Manager,
	authzEngine *authz.Engine,
	features feature.Provider,
	logsEnabled LogsEnabled,
	problemKeys mcpconnectionattempts.DeriveKey,
) *Service {
	logger = logger.With(attr.SlogComponent("mcpconnectionhealth"))
	return &Service{
		tracer:      tracerProvider.Tracer("github.com/speakeasy-api/gram/server/internal/mcpconnectionhealth"),
		logger:      logger,
		db:          db,
		ch:          ch,
		auth:        auth.New(logger, db, sessionManager, authzEngine),
		authz:       authzEngine,
		features:    features,
		logsEnabled: logsEnabled,
		now:         time.Now,
		problemKeys: problemKeys,

		problemsDeadline: defaultProblemsDeadline,
		projectFlights:   singleflight.Group{},
		flightStarted:    nil,
		flightJoined:     nil,
		flightDone:       nil,
	}
}

func Attach(mux goahttp.Muxer, service *Service) {
	endpoints := gen.NewEndpoints(service)
	endpoints.Use(middleware.MapErrors())
	endpoints.Use(middleware.TraceMethods(service.tracer))
	srv.Mount(mux, srv.New(endpoints, mux, goahttp.RequestDecoder, goahttp.ResponseEncoder, nil, nil))
}

func (s *Service) APIKeyAuth(ctx context.Context, key string, schema *security.APIKeyScheme) (context.Context, error) {
	return s.auth.Authorize(ctx, key, schema)
}

// caller is who is reading and which attempts they may see.
type caller struct {
	organizationID string
	projectID      uuid.UUID

	// ownSubjects is nil for a caller who reads the whole project.
	ownSubjects []string

	// peopleHidden marks a support or impersonated session, or any caller in
	// the shared demo organization: no person, user id, subject, email or
	// network leaves the service, and people and network filters are refused.
	peopleHidden bool

	// demo marks a caller in the shared demo organization, where people are
	// always hidden because anyone can sign in there.
	demo bool

	// problemKey makes the ids of problems about one person opaque while people
	// are hidden; nil when no key could be derived.
	problemKey []byte
}

func (c caller) viewerScope() gen.ConnectionViewerScope {
	if c.ownSubjects == nil {
		return viewerScopeAll
	}
	return viewerScopeOwn
}

// peopleHiddenField is the results' people_hidden: true, or missing for every other caller.
func (c caller) peopleHiddenField() *bool {
	if c.peopleHidden {
		return new(true)
	}
	return nil
}

// errPeopleHidden refuses a read that only exists to name people, as every
// connection read refused support and impersonated sessions before.
func errPeopleHidden() error {
	return oops.E(oops.CodeForbidden, nil, "sensitive content cannot be accessed while impersonating an organization")
}

// errDemoPeopleHidden refuses a read that only exists to name people in the
// shared demo organization.
func errDemoPeopleHidden() error {
	return oops.E(oops.CodeForbidden, nil, "people are not shown in the demo organization")
}

// refuseHidden refuses the Platform MCP's reads, which name people, while people are hidden.
func (c caller) refuseHidden() error {
	switch {
	case c.demo:
		return errDemoPeopleHidden()
	case c.peopleHidden:
		return errPeopleHidden()
	default:
		return nil
	}
}

// problemKeyInfo keeps opaque problem ids cryptographically separate from other uses of the keyring.
const problemKeyInfo = "gram/connection/hidden-problem"

// problemID is the id a caller sees for p. While people are hidden, a problem
// about one person gets an id keyed per organization, so a known user id cannot
// be matched to it; "" when no key is available.
func (c caller) problemID(p problems.Problem) string {
	return problemIDFor(c.peopleHidden, c.problemKey, p)
}

func problemIDFor(peopleHidden bool, key []byte, p problems.Problem) string {
	if !peopleHidden || p.Scope.Kind != problems.ScopePerson {
		return p.ID
	}
	if key == nil {
		return ""
	}
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(p.ID))
	return hex.EncodeToString(mac.Sum(nil)[:problemIDBytes])
}

// problemIDBytes keeps an opaque id as long as a plain one, 32 hex characters.
const problemIDBytes = 16

// shownProblems leaves out, while people are hidden and no key is available,
// the problems about one person, whose ids would name them.
func (c caller) shownProblems(ps []problems.Problem) []problems.Problem {
	if !c.peopleHidden || c.problemKey != nil {
		return ps
	}
	return slices.DeleteFunc(slices.Clone(ps), func(p problems.Problem) bool { return p.Scope.Kind == problems.ScopePerson })
}

// ErrSwitchedOff and ErrRolloutUnknown mark a read refused by the rollout flag:
// off for the caller, or not decided because the flag could not be read. The
// dashboard sees the same not found as any other; in-process callers can tell them apart.
var (
	ErrSwitchedOff    = errors.New("connection health is switched off")
	ErrRolloutUnknown = errors.New("connection health rollout could not be checked")
)

// begin checks the rollout flag and the caller. The flag comes first so a dark
// feature answers not found to everyone.
func (s *Service) begin(ctx context.Context) (caller, error) {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil || authCtx.ProjectID == nil {
		return caller{}, oops.C(oops.CodeUnauthorized)
	}
	switch s.flagEvaluation(ctx, authCtx) {
	case feature.EvaluationEnabled:
	case feature.EvaluationIndeterminate:
		return caller{}, oops.E(oops.CodeNotFound, ErrRolloutUnknown, "%s", oops.CodeNotFound.UserMessage())
	default:
		return caller{}, oops.E(oops.CodeNotFound, ErrSwitchedOff, "%s", oops.CodeNotFound.UserMessage())
	}
	// Anyone can sign in to the demo organization, so its connection data
	// never names one visitor to another.
	demo := authz.IsDemoOrganization(ctx)
	return caller{organizationID: authCtx.ActiveOrganizationID, projectID: *authCtx.ProjectID, ownSubjects: nil, peopleHidden: demo, demo: demo, problemKey: nil}, nil
}

// ConnectionReadPermission names, in the dashboard's words, what reads everyone's
// connection activity in a project. Every reader of connection data, the
// Platform MCP tools included, takes it from here.
const ConnectionReadPermission = "Manage MCP servers on every server of the project, or View tool logs"

// beginLogs adds the read scope. Every member's attempts need mcp:write on every
// server of the project, or log:read; a read limited to serverID also accepts
// mcp:write on that server, gateway or toolset. Otherwise the member reads their
// own attempts and those of agents they own.
func (s *Service) beginLogs(ctx context.Context, serverID *string) (caller, error) {
	c, err := s.begin(ctx)
	if err != nil {
		return caller{}, err
	}
	project := authz.ProjectIDOf(c.projectID)
	var server *authz.MCPServerID
	if serverID != nil {
		grant, ok, err := s.serverGrantID(ctx, c, *serverID)
		if err != nil {
			return caller{}, err
		}
		if ok {
			server = new(authz.MCPServerIDOf(grant))
		}
	}
	scope, err := s.authz.ResolveConnectionReadScope(ctx, project, server)
	if err != nil {
		return caller{}, err //nolint:wrapcheck // authz errors carry the code the caller must see
	}
	if !scope.Unrestricted() {
		c.ownSubjects = []string{urn.NewUserSubject(scope.UserID).String()}
		for _, agentID := range scope.AgentIDs {
			c.ownSubjects = append(c.ownSubjects, urn.NewAgentSubject(agentID).String())
		}
	}
	if scope.PeopleHidden {
		c.peopleHidden = true
	}
	if c.peopleHidden {
		if s.problemKeys != nil {
			key, err := s.problemKeys(problemKeyInfo, c.organizationID)
			if err != nil {
				s.logger.WarnContext(ctx, "derive the hidden problem key; problems about one person are left out", attr.SlogError(err))
			} else {
				c.problemKey = key
			}
		}
	}
	return c, nil
}

// managesAttempt reports whether the caller reads every member's activity on
// each server, gateway, toolset and gateway member the attempt's events name,
// and returns the ids it authorized. An attempt with none, or with any the
// caller does not manage, is not readable this way.
func (s *Service) managesAttempt(ctx context.Context, c caller, scope attemptlog.Scope) (bool, map[string]bool, error) {
	servers, err := attemptlog.ServersOf(ctx, s.ch, scope)
	if err != nil {
		return false, nil, oops.E(oops.CodeUnexpected, err, "list the attempt's servers").LogError(ctx, s.logger)
	}
	project := authz.ProjectIDOf(c.projectID)
	authorized := make(map[string]bool, len(servers))
	managed := false
	for _, serverID := range servers {
		grant, ok, err := s.serverGrantID(ctx, c, serverID)
		if err != nil {
			return false, nil, err
		}
		if !ok {
			// An MCP sign-in's own steps carry its issuer; anything else
			// (a removed server, another project's) is not readable this way.
			issuer, err := s.isProjectIssuer(ctx, c, serverID)
			if err != nil || !issuer {
				return false, nil, err
			}
			authorized[serverID] = true
			continue
		}
		read, err := s.authz.ResolveConnectionReadScope(ctx, project, new(authz.MCPServerIDOf(grant)))
		if isForbidden(err) {
			// A person-delegated assistant turn is refused rather than given
			// its person's own attempts.
			return false, nil, nil
		}
		if err != nil {
			return false, nil, err //nolint:wrapcheck // authz errors carry the code the caller must see
		}
		if !read.Unrestricted() {
			return false, nil, nil
		}
		authorized[serverID] = true
		managed = true
	}
	return managed, authorized, nil
}

// onlyAuthorized reports whether every id in servers was authorized.
func onlyAuthorized(servers []string, authorized map[string]bool) bool {
	for _, id := range servers {
		if !authorized[id] {
			return false
		}
	}
	return true
}

// isForbidden reports whether err is an authorization refusal.
func isForbidden(err error) bool {
	var shareable *oops.ShareableError
	return errors.As(err, &shareable) && shareable.Code == oops.CodeForbidden
}

// isProjectIssuer reports whether id is a live MCP sign-in of the caller's project.
func (s *Service) isProjectIssuer(ctx context.Context, c caller, id string) (bool, error) {
	issuerID, err := uuid.Parse(id)
	if err != nil {
		return false, nil
	}
	_, err = repo.New(s.db).GetProviderIssuer(ctx, repo.GetProviderIssuerParams{
		IssuerID:       issuerID,
		ProjectID:      uuid.NullUUID{UUID: c.projectID, Valid: true},
		OrganizationID: c.organizationID,
	})
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return false, nil
	case err != nil:
		return false, s.unexpected(ctx, err, "load the attempt's MCP sign-in")
	}
	return true, nil
}

// serverGrantID is the id permissions name for a live server, gateway or
// toolset of the caller's project; ok is false for anything else.
func (s *Service) serverGrantID(ctx context.Context, c caller, serverID string) (uuid.UUID, bool, error) {
	id, err := uuid.Parse(serverID)
	if err != nil || id == uuid.Nil {
		return uuid.Nil, false, nil
	}
	// The project's view of the organization gateway has no row; permissions
	// name it by this id, as Connection Logs does.
	if id == orggateway.ProjectGatewayID(c.organizationID, c.projectID) {
		return id, true, nil
	}
	grant, err := repo.New(s.db).GetServerGrantID(ctx, repo.GetServerGrantIDParams{ProjectID: c.projectID, ID: id, OrganizationID: c.organizationID})
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return uuid.Nil, false, nil
	case err != nil:
		return uuid.Nil, false, s.unexpected(ctx, err, "load the server's permissions id")
	}
	return grant, true, nil
}

// loggingOn reports the organization's logs setting.
func (s *Service) loggingOn(ctx context.Context, c caller) (bool, error) {
	enabled, err := s.logsEnabled(ctx, c.organizationID)
	if err != nil {
		return false, s.unexpected(ctx, err, "check whether logs are enabled")
	}
	return enabled, nil
}

// provider loads the issuer the page is for, or not found.
func (s *Service) provider(ctx context.Context, c caller, issuerID string) (repo.GetProviderIssuerRow, error) {
	id, err := uuid.Parse(issuerID)
	if err != nil {
		return repo.GetProviderIssuerRow{}, oops.E(oops.CodeBadRequest, err, "invalid provider id").LogWarn(ctx, s.logger)
	}
	issuer, err := repo.New(s.db).GetProviderIssuer(ctx, repo.GetProviderIssuerParams{
		IssuerID:       id,
		ProjectID:      uuid.NullUUID{UUID: c.projectID, Valid: true},
		OrganizationID: c.organizationID,
	})
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return repo.GetProviderIssuerRow{}, oops.E(oops.CodeNotFound, err, "provider not found").LogWarn(ctx, s.logger)
	case err != nil:
		return repo.GetProviderIssuerRow{}, s.unexpected(ctx, err, "load provider")
	}
	return issuer, nil
}

// rangeQuery is the parsed common part of a provider read.
type rangeQuery struct {
	issuerID string
	serverID *string
	from     string
	to       string
}

// attemptScope builds the ClickHouse scope for a provider read.
func (s *Service) attemptScope(ctx context.Context, c caller, q rangeQuery, now time.Time) (attemptlog.Scope, error) {
	var none attemptlog.Scope
	from, to, err := s.parseRange(ctx, q.from, q.to, now)
	if err != nil {
		return none, err
	}
	issuer, err := s.provider(ctx, c, q.issuerID)
	if err != nil {
		return none, err
	}
	serverID := ""
	if q.serverID != nil {
		parsed, err := uuid.Parse(*q.serverID)
		if err != nil {
			return none, oops.E(oops.CodeBadRequest, err, "invalid server id").LogWarn(ctx, s.logger)
		}
		serverID = parsed.String()
	}
	serverIDs, err := s.issuerServerIDs(ctx, c, issuer.ID)
	if err != nil {
		return none, err
	}
	return attemptlog.Scope{
		OrganizationID:  c.organizationID,
		ProjectID:       c.projectID,
		IssuerID:        issuer.ID,
		IssuerServerIDs: serverIDs,
		ServerID:        serverID,
		AttemptID:       uuid.Nil,
		From:            from,
		To:              to,
		OwnSubjects:     c.ownSubjects,
	}, nil
}

// issuerServerIDs are the servers and gateways in the project attached to the issuer.
func (s *Service) issuerServerIDs(ctx context.Context, c caller, issuerID uuid.UUID) ([]string, error) {
	ids, err := repo.New(s.db).ListIssuerServerIDs(ctx, repo.ListIssuerServerIDsParams{
		ProjectID:      c.projectID,
		IssuerID:       uuid.NullUUID{UUID: issuerID, Valid: true},
		OrganizationID: c.organizationID,
	})
	if err != nil {
		return nil, s.unexpected(ctx, err, "list provider servers")
	}
	// The organization gateway's project view records no issuer on some rows.
	gatewayIssuer, _, err := orggateway.Resolve(ctx, usersessionsrepo.New(s.db), c.organizationID)
	if err != nil {
		return nil, s.unexpected(ctx, err, "resolve organization gateway issuer")
	}
	if gatewayIssuer == issuerID {
		ids = append(ids, orggateway.ProjectGatewayID(c.organizationID, c.projectID))
	}
	serverIDs := make([]string, len(ids))
	for i, id := range ids {
		serverIDs[i] = id.String()
	}
	return serverIDs, nil
}

func (s *Service) parseRange(ctx context.Context, fromValue, toValue string, now time.Time) (time.Time, time.Time, error) {
	from, err := time.Parse(time.RFC3339, fromValue)
	if err != nil {
		return time.Time{}, time.Time{}, oops.E(oops.CodeBadRequest, err, "invalid from time").LogWarn(ctx, s.logger)
	}
	to, err := time.Parse(time.RFC3339, toValue)
	if err != nil {
		return time.Time{}, time.Time{}, oops.E(oops.CodeBadRequest, err, "invalid to time").LogWarn(ctx, s.logger)
	}
	if err := attemptlog.ValidateRange(from, to, now); err != nil {
		return time.Time{}, time.Time{}, oops.E(oops.CodeBadRequest, err, "%s", err.Error()).LogWarn(ctx, s.logger)
	}
	return from.UTC(), to.UTC(), nil
}
