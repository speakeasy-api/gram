package problems

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
	"github.com/google/uuid"
	"golang.org/x/sync/errgroup"

	"github.com/speakeasy-api/gram/server/internal/mcpconnectionattempts"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionattempts/problems/repo"
)

// ReadScope is whose episodes are grouped.
type ReadScope struct {
	// OrganizationID is the organization. Required.
	OrganizationID string

	// ProjectID keeps one project's episodes. Required unless WholeOrganization.
	ProjectID uuid.UUID

	// WholeOrganization reads every project and organization gateway instead of one project.
	WholeOrganization bool

	// IssuerID, when set, keeps one MCP sign-in's (inbound session issuer's) failures, attributed as Connection Logs does.
	IssuerID uuid.UUID

	// IssuerServerIDs are the servers and gateways attached to IssuerID now.
	IssuerServerIDs []string
}

// Grouped is a read's suspected problems and what they were grouped from.
type Grouped struct {
	// Problems are the suspected problems.
	Problems []Problem

	organizationID string
	episodes       []mcpconnectionattempts.FailingPerson
	upstreams      map[string]Upstream
	served         []mcpconnectionattempts.ServedByFamily
	recordedSince  time.Time
	now            time.Time
}

// Episodes are the episodes the problems were grouped from.
func (g Grouped) Episodes() []mcpconnectionattempts.FailingPerson { return g.episodes }

// Within groups only the episodes keep accepts, with the served rows a read of just those
// episodes selects (their server kinds and ids, as ReadServedByFamily does) and the same upstreams.
func (g Grouped) Within(keep func(mcpconnectionattempts.FailingPerson) bool) []Problem {
	var kept []mcpconnectionattempts.FailingPerson
	kinds, ids := map[string]bool{}, map[string]bool{}
	for _, e := range g.episodes {
		if keep(e) {
			kept = append(kept, e)
			if e.OnMCPServer() {
				kinds[e.ServerKind], ids[e.ServerID] = true, true
			}
		}
	}
	if len(kept) == 0 {
		return nil
	}
	served := slices.DeleteFunc(slices.Clone(g.served), func(s mcpconnectionattempts.ServedByFamily) bool {
		return !kinds[s.ServerKind] || !ids[s.ServerID]
	})
	return recordedFrom(Group(g.organizationID, kept, g.upstreams, served, g.now), g.recordedSince)
}

func recordedFrom(ps []Problem, since time.Time) []Problem {
	for i := range ps {
		ps[i].RecordedSince = since
	}
	return ps
}

// Read returns the suspected problems of the scope at now, or mcpconnectionattempts.ErrLogsOff.
// Episodes count from recordedSince at the earliest; app-version problems need served rows.
// Callers pass recordedSince no earlier than when the organization's logs were last turned back on.
func Read(ctx context.Context, ch driver.Conn, db repo.DBTX, logsEnabled func(context.Context, string) (bool, error), scope ReadScope, recordedSince, now time.Time) (Grouped, error) {
	var none Grouped
	switch {
	case scope.OrganizationID == "":
		return none, errors.New("suspected problems need an organization")
	case scope.ProjectID == uuid.Nil && !scope.WholeOrganization:
		return none, errors.New("suspected problems need a project")
	case scope.ProjectID != uuid.Nil && scope.WholeOrganization:
		return none, errors.New("suspected problems need a project or the whole organization, not both")
	}
	organizationID := scope.OrganizationID
	triedSince := now.Add(-triedWithin)
	if recordedSince.After(triedSince) {
		triedSince = recordedSince
	}
	episodes, err := mcpconnectionattempts.ReadFailingNow(ctx, ch, logsEnabled, mcpconnectionattempts.FailingNowFilter{
		OrganizationID:  organizationID,
		ProjectID:       scope.ProjectID,
		IssuerID:        scope.IssuerID,
		IssuerServerIDs: scope.IssuerServerIDs,
		ProviderHost:    "",
		ServerID:        "",
		TriedSince:      triedSince,
		Subject:         "",
		OwnEvidence:     false,
		StartedFrom:     recordedSince,
		// A problem is never a person's saved sign-in reaching the end of its life.
		WithoutExpiredSignIns: true,
	}, now)
	if err != nil {
		return none, fmt.Errorf("read failing now: %w", err)
	}
	episodes = sinceRecording(episodes, triedSince)
	episodes, err = withoutRemovedGateways(ctx, db, organizationID, scope.ProjectID, episodes)
	if err != nil {
		return none, err
	}
	if len(episodes) == 0 {
		return none, nil
	}

	var upstreams map[string]Upstream
	var served []mcpconnectionattempts.ServedByFamily
	eg, egctx := errgroup.WithContext(ctx)
	eg.Go(func() error {
		var err error
		upstreams, err = readUpstreams(egctx, db, organizationID, scope.ProjectID, episodes)
		return err
	})
	eg.Go(func() error {
		var err error
		served, err = mcpconnectionattempts.ReadServedByFamily(egctx, ch, organizationID, scope.ProjectID, episodes)
		if err != nil {
			return fmt.Errorf("read served by family: %w", err)
		}
		return nil
	})
	if err := eg.Wait(); err != nil {
		return none, fmt.Errorf("read suspected problem inputs: %w", err)
	}
	return Grouped{
		Problems:       recordedFrom(Group(organizationID, episodes, upstreams, served, now), recordedSince),
		organizationID: organizationID, episodes: episodes, upstreams: upstreams, served: served, recordedSince: recordedSince, now: now,
	}, nil
}

// sinceRecording drops episodes last failing before triedSince.
func sinceRecording(episodes []mcpconnectionattempts.FailingPerson, triedSince time.Time) []mcpconnectionattempts.FailingPerson {
	return slices.DeleteFunc(episodes, func(e mcpconnectionattempts.FailingPerson) bool { return e.LastFailureAt.Before(triedSince) })
}

// withoutRemovedGateways drops the episodes on removed gateways: nobody can fix a gateway that is gone.
// Their attempts stay in Connection Logs.
func withoutRemovedGateways(ctx context.Context, db repo.DBTX, organizationID string, projectID uuid.UUID, episodes []mcpconnectionattempts.FailingPerson) ([]mcpconnectionattempts.FailingPerson, error) {
	set := map[uuid.UUID]bool{}
	for _, e := range episodes {
		if id, err := uuid.Parse(e.GatewayID()); err == nil {
			set[id] = true
		}
	}
	if len(set) == 0 {
		return episodes, nil
	}
	rows, err := repo.New(db).ListRemovedGatewayIDs(ctx, repo.ListRemovedGatewayIDsParams{
		OrganizationID: organizationID,
		ProjectID:      uuid.NullUUID{UUID: projectID, Valid: projectID != uuid.Nil},
		Ids:            slices.Collect(maps.Keys(set)),
	})
	if err != nil {
		return nil, fmt.Errorf("list removed gateways: %w", err)
	}
	if len(rows) == 0 {
		return episodes, nil
	}
	removed := make([]string, len(rows))
	for i, id := range rows {
		removed[i] = id.String()
	}
	slices.Sort(removed)
	return slices.DeleteFunc(episodes, func(e mcpconnectionattempts.FailingPerson) bool {
		_, gone := slices.BinarySearch(removed, e.GatewayID())
		return gone
	}), nil
}

// readUpstreams reads the configured upstream of each episode's mcp_servers row.
func readUpstreams(ctx context.Context, db repo.DBTX, organizationID string, projectID uuid.UUID, episodes []mcpconnectionattempts.FailingPerson) (map[string]Upstream, error) {
	set := map[uuid.UUID]bool{}
	for _, e := range episodes {
		if id, err := uuid.Parse(e.BackingServerID()); err == nil {
			set[id] = true
		}
	}
	if len(set) == 0 {
		return map[string]Upstream{}, nil
	}

	rows, err := repo.New(db).ListServerUpstreams(ctx, repo.ListServerUpstreamsParams{OrganizationID: organizationID, ProjectID: uuid.NullUUID{UUID: projectID, Valid: projectID != uuid.Nil}, ServerIds: slices.Collect(maps.Keys(set))})
	if err != nil {
		return nil, fmt.Errorf("list server upstreams: %w", err)
	}
	out := make(map[string]Upstream, len(rows))
	for _, r := range rows {
		out[r.ID.String()] = Upstream{URL: r.Url.String, Issuer: r.Issuer.String}
	}
	return out, nil
}
