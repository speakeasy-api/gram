package mcpconnectionhealth

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	gen "github.com/speakeasy-api/gram/server/gen/mcp_connection_health"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionattempts"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionattempts/attemptlog"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionattempts/problems"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionhealth/repo"
	"github.com/speakeasy-api/gram/server/internal/orggateway"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

// serverKinds maps stored server kinds to the API's.
var serverKinds = map[string]string{
	"mcp":                  "mcp",
	"meta":                 "gateway",
	"toolset":              "toolset",
	"authorization_server": "authorization_server",
}

// person is a known user's name and email.
type person struct {
	name  string
	email string
}

// names resolves ids on attempt rows to what the pages show. Ids not found keep no name.
type names struct {
	// servers holds every named row per id: a hosted server shares its id with its toolset.
	servers map[string][]repo.ListServerNamesRow
	people  map[string]person
	// providers are sign-in provider names by id.
	providers map[string]string
	// hidden, set while people are hidden, numbers the people this response
	// names. Every person and network view goes through it.
	hidden *anonymous
}

// anonymous numbers the people of one response in the order it names them:
// "Person 1", "Person 2", and so on. The numbers mean nothing across responses.
type anonymous struct {
	labels map[string]int
	// problemKey is the caller's, for problem ids.
	problemKey []byte
	// unnumbered labels every person "A person": for attempts, which pages and
	// detail sheets show side by side, where per-response numbers would clash.
	unnumbered bool
}

// withoutNumbers is n naming every hidden person "A person".
func (n names) withoutNumbers() names {
	if n.hidden != nil {
		n.hidden.unnumbered = true
	}
	return n
}

// problemID is the id the caller sees for p, as caller.problemID.
func (n names) problemID(p problems.Problem) string {
	if n.hidden == nil {
		return p.ID
	}
	return problemIDFor(true, n.hidden.problemKey, p)
}

func (a *anonymous) number(subjectURN string) int {
	if n, ok := a.labels[subjectURN]; ok {
		return n
	}
	n := len(a.labels) + 1
	a.labels[subjectURN] = n
	return n
}

// collector gathers the ids a response needs names for.
type collector struct {
	servers   map[uuid.UUID]struct{}
	users     map[string]struct{}
	providers map[uuid.UUID]struct{}
}

func newCollector() *collector {
	return &collector{servers: map[uuid.UUID]struct{}{}, users: map[string]struct{}{}, providers: map[uuid.UUID]struct{}{}}
}

func (c *collector) provider(id string) {
	if parsed, err := uuid.Parse(id); err == nil && parsed != uuid.Nil {
		c.providers[parsed] = struct{}{}
	}
}

func (c *collector) server(id string) {
	if parsed, err := uuid.Parse(id); err == nil {
		c.servers[parsed] = struct{}{}
	}
}

func (c *collector) subject(subjectURN string) {
	if kind, id, ok := strings.Cut(subjectURN, ":"); ok && kind == string(urn.SessionSubjectKindUser) && id != "" {
		c.users[id] = struct{}{}
	}
}

func (c *collector) row(r attemptlog.Row) {
	c.server(r.ServerID)
	c.server(r.MemberID)
	c.subject(r.Subject)
}

// resolve loads names from Postgres, scoped to the caller's organization and project.
func resolve(ctx context.Context, db repo.DBTX, c caller, ids *collector) (names, error) {
	out := names{servers: map[string][]repo.ListServerNamesRow{}, people: map[string]person{}, providers: map[string]string{}, hidden: nil}
	if c.peopleHidden {
		out.hidden = &anonymous{labels: map[string]int{}, problemKey: c.problemKey, unnumbered: false}
	}
	queries := repo.New(db)
	if len(ids.servers) > 0 {
		rows, err := queries.ListServerNames(ctx, repo.ListServerNamesParams{ProjectID: c.projectID, Ids: slices.Collect(maps.Keys(ids.servers)), OrganizationID: c.organizationID})
		if err != nil {
			return out, fmt.Errorf("load server names: %w", err)
		}
		for _, row := range rows {
			out.servers[row.ID.String()] = append(out.servers[row.ID.String()], row)
		}
		// The Organization Gateway and its view of this project have no stored row to name them.
		for id, name := range map[uuid.UUID]string{
			orggateway.GatewayID(c.organizationID):                     "Organization Gateway",
			orggateway.ProjectGatewayID(c.organizationID, c.projectID): "Project Gateway",
		} {
			if _, asked := ids.servers[id]; asked {
				out.servers[id.String()] = append(out.servers[id.String()], repo.ListServerNamesRow{ID: id, Name: name, Kind: "gateway", Slug: ""})
			}
		}
	}
	// Names and emails are not even read while people are hidden.
	if len(ids.users) > 0 && out.hidden == nil {
		rows, err := queries.ListMemberNames(ctx, repo.ListMemberNamesParams{OrganizationID: c.organizationID, Ids: slices.Collect(maps.Keys(ids.users))})
		if err != nil {
			return out, fmt.Errorf("load people: %w", err)
		}
		for _, row := range rows {
			out.people[row.ID] = person{name: row.DisplayName, email: row.Email}
		}
	}
	if len(ids.providers) > 0 {
		rows, err := queries.ListSignInProviderNames(ctx, repo.ListSignInProviderNamesParams{ProjectID: uuid.NullUUID{UUID: c.projectID, Valid: true}, OrganizationID: c.organizationID, Ids: slices.Collect(maps.Keys(ids.providers))})
		if err != nil {
			return out, fmt.Errorf("load sign-in providers: %w", err)
		}
		for _, row := range rows {
			out.providers[row.ID.String()] = signInProviderName(row.Name.String, row.Issuer)
		}
	}
	return out, nil
}

// signInProviderName is a provider's display name, else its issuer without the scheme, so
// two unnamed providers on one host read apart.
func signInProviderName(name, issuer string) string {
	if name = strings.TrimSpace(name); name != "" {
		return name
	}
	label := strings.TrimPrefix(strings.TrimPrefix(issuer, "https://"), "http://")
	return strings.TrimSuffix(label, "/")
}

// signInProvider is the named provider of id, nil for none or one the project can't use.
func (n names) signInProvider(id string) *gen.ConnectionSignInProvider {
	name, ok := n.providers[id]
	if id == "" || !ok || name == "" {
		return nil
	}
	return &gen.ConnectionSignInProvider{ID: id, Name: name}
}

func (n names) server(id, storedKind string) *gen.ConnectionServer {
	kind, ok := serverKinds[storedKind]
	if id == "" || !ok {
		return nil
	}
	view := &gen.ConnectionServer{ID: id, Kind: kind, Name: nil}
	if row, found := n.lookup(id, kind); found {
		view.Name = &row.Name
	}
	return view
}

// lookup finds the named row of id, preferring kind, then an MCP server or gateway over its toolset.
func (n names) lookup(id, kind string) (repo.ListServerNamesRow, bool) {
	var best repo.ListServerNamesRow
	found := false
	for _, row := range n.servers[id] {
		if row.Name == "" {
			continue
		}
		if row.Kind == kind {
			return row, true
		}
		if !found || best.Kind == "toolset" {
			best, found = row, true
		}
	}
	return best, found
}

func (n names) member(id string) *gen.ConnectionServer {
	if id == "" {
		return nil
	}
	view := &gen.ConnectionServer{ID: id, Kind: "mcp", Name: nil}
	if row, found := n.lookup(id, "mcp"); found {
		view.Name = &row.Name
		view.Kind = row.Kind
	}
	return view
}

func (n names) serverName(id string) *string {
	if row, found := n.lookup(id, "mcp"); found {
		return &row.Name
	}
	return nil
}

// personKinds are the subject kinds the API names.
var personKinds = map[string]struct{}{
	string(urn.SessionSubjectKindUser):      {},
	string(urn.SessionSubjectKindAgent):     {},
	string(urn.SessionSubjectKindAPIKey):    {},
	string(urn.SessionSubjectKindWorkload):  {},
	string(urn.SessionSubjectKindAnonymous): {},
}

func (n names) person(subjectURN string, withEmail bool) *gen.ConnectionPerson {
	if subjectURN == "" {
		return nil
	}
	kind, id, _ := strings.Cut(subjectURN, ":")
	if _, ok := personKinds[kind]; !ok {
		kind = "other"
	}
	if n.hidden != nil && n.hidden.unnumbered {
		return &gen.ConnectionPerson{SubjectUrn: hiddenSubjectKind, Kind: kind, UserID: nil, Name: new("A person"), Email: nil}
	}
	if n.hidden != nil {
		number := strconv.Itoa(n.hidden.number(subjectURN))
		return &gen.ConnectionPerson{SubjectUrn: hiddenSubjectKind + ":" + number, Kind: kind, UserID: nil, Name: new("Person " + number), Email: nil}
	}
	view := &gen.ConnectionPerson{SubjectUrn: subjectURN, Kind: kind, UserID: nil, Name: nil, Email: nil}
	if kind == string(urn.SessionSubjectKindUser) {
		view.UserID = &id
		if p, found := n.people[id]; found {
			view.Name = conv.PtrEmpty(p.name)
			if withEmail {
				view.Email = conv.PtrEmpty(p.email)
			}
		}
	}
	return view
}

func appView(family, version, appKey string) *gen.ConnectionApp {
	return &gen.ConnectionApp{
		Family:  family,
		Name:    attemptlog.AppName(family),
		Version: conv.PtrEmpty(version),
		AppKey:  conv.PtrEmpty(appKey),
	}
}

// hiddenSubjectKind stands in for a subject's kind in its URN while people are hidden.
const hiddenSubjectKind = "hidden"

func (n names) network(key string) *gen.ConnectionNetwork {
	if key == "" || n.hidden != nil {
		return nil
	}
	return &gen.ConnectionNetwork{Key: key, Label: attemptlog.NetworkLabel(key)}
}

func formatTime(t time.Time) string {
	return t.UTC().Format(time.RFC3339Nano)
}

func (n names) row(r attemptlog.Row) *gen.ConnectionAttemptRow {
	meaning, _ := mcpconnectionattempts.MeaningOf(r.Reason)
	return &gen.ConnectionAttemptRow{
		ID:               r.ID.String(),
		Time:             formatTime(r.Time),
		FirstStartedAt:   formatTime(r.FirstStartedAt),
		Count:            count(r.Count),
		Outcome:          gen.ConnectionOutcome(r.Outcome),
		Step:             gen.ConnectionStepGroup(r.Step),
		Reason:           conv.PtrEmpty(r.Reason),
		Message:          conv.PtrEmpty(meaning.WhatHappenedForAdmin),
		TechnicalMessage: conv.PtrEmpty(meaning.Technical),
		Source:           conv.PtrEmpty(gen.ConnectionFailureSource(attemptlog.SourceOf(r.Reason, attemptlog.Outcome(r.Outcome), r.FailedElsewhere))),
		Person:           n.person(r.Subject, false),
		Network:          n.network(r.Network),
		App:              appView(r.App, r.AppVersion, r.AppKey),
		Server:           n.server(r.ServerID, r.ServerKind),
		Member:           n.member(r.MemberID),
		Service:          conv.PtrEmpty(r.Service),
	}
}

func count(v uint64) int64 {
	out, _ := conv.ClampedUint64ToInt64(v)
	return out
}
