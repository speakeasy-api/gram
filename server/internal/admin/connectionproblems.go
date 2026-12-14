package admin

import (
	"cmp"
	"context"
	"fmt"
	"github.com/speakeasy-api/gram/server/internal/feature"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionattempts/problems"
	mcpserversrepo "github.com/speakeasy-api/gram/server/internal/mcpservers/repo"
	"github.com/speakeasy-api/gram/server/internal/remotesessions"
	"log/slog"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/google/uuid"
	"golang.org/x/sync/singleflight"

	gen "github.com/speakeasy-api/gram/server/gen/admin"
	"github.com/speakeasy-api/gram/server/internal/admin/repo"
	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionattempts"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionattempts/problemalerts"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionhealth"
	"github.com/speakeasy-api/gram/server/internal/oops"
)

const (
	// enterpriseProblemsDeadline bounds the project reads: reads still running then are cut off.
	enterpriseProblemsDeadline = 25 * time.Second

	// enterpriseProblemsStartBudget stops starting project reads, so the ones running can finish.
	enterpriseProblemsStartBudget = 20 * time.Second

	// enterpriseProblemsNamingTimeout bounds naming what was read, so a request ends within 30 seconds.
	enterpriseProblemsNamingTimeout = 5 * time.Second

	// maxEnterpriseProblems is the most problems the list holds.
	maxEnterpriseProblems = 1000
)

// enterpriseProblemsReader reads the enterprise problems once for every concurrent caller.
type enterpriseProblemsReader struct {
	reader   *problemalerts.Reader
	flags    feature.Provider
	deadline time.Duration
	budget   time.Duration
	flight   singleflight.Group
}

// SetConnectionProblems installs the cross-organization suspected problem reader, with the
// flags that choose where serving takes each server's sign-in provider from.
func (s *Service) SetConnectionProblems(reader *problemalerts.Reader, flags feature.Provider) {
	s.connectionProblems = &enterpriseProblemsReader{reader: reader, flags: flags, deadline: enterpriseProblemsDeadline, budget: enterpriseProblemsStartBudget, flight: singleflight.Group{}}
}

// enterpriseProblem is one problem read, before its organization and project are named.
type enterpriseProblem struct {
	organizationID string
	projectID      uuid.UUID
	problem        *gen.AdminEnterpriseConnectionProblem
}

const enterpriseProblemsTooSlow = "connection problems took too long to read, try again in a minute"

func (s *Service) ListEnterpriseConnectionProblems(ctx context.Context, _ *gen.ListEnterpriseConnectionProblemsPayload) (*gen.AdminEnterpriseConnectionProblems, error) {
	if _, ok := contextvalues.GetAdminAuthContext(ctx); !ok {
		return nil, oops.C(oops.CodeUnauthorized)
	}
	if s.connectionProblems == nil {
		return nil, oops.E(oops.CodeUnavailable, nil, "connection problems are unavailable")
	}
	// Concurrent callers share one read, detached from the first caller's cancellation.
	results := s.connectionProblems.flight.DoChan("enterprise", func() (any, error) {
		return s.readEnterpriseProblems(context.WithoutCancel(ctx))
	})
	select {
	case res := <-results:
		if res.Err != nil {
			return nil, res.Err
		}
		list, ok := res.Val.(*gen.AdminEnterpriseConnectionProblems)
		if !ok {
			return nil, oops.E(oops.CodeUnexpected, nil, "read connection problems").LogError(ctx, s.logger)
		}
		return list, nil
	case <-ctx.Done():
		return nil, oops.E(oops.CodeUnavailable, ctx.Err(), enterpriseProblemsTooSlow)
	}
}

// readEnterpriseProblems reads every enterprise project's problems within the deadline and names what it read.
func (s *Service) readEnterpriseProblems(ctx context.Context) (*gen.AdminEnterpriseConnectionProblems, error) {
	started := time.Now()
	readCtx, cancel := context.WithTimeout(ctx, s.connectionProblems.deadline)
	defer cancel()

	now := started.UTC()
	var mu sync.Mutex
	var found []enterpriseProblem
	scan := problemalerts.Scan{Tier: problemalerts.EnterpriseTier, Budget: 0, StartBy: started.Add(s.connectionProblems.budget)}
	res, err := s.connectionProblems.reader.Read(readCtx, now, scan, func(ctx context.Context, p problemalerts.Project) error {
		listed, err := enterpriseProblems(ctx, s.logger, s.db, p, feature.UpstreamIssuerFromAssociations(ctx, s.connectionProblems.flags, p.OrganizationID))
		if err != nil {
			return err
		}
		mu.Lock()
		defer mu.Unlock()
		found = append(found, listed...)
		return nil
	})
	switch {
	case err != nil && readCtx.Err() != nil:
		return nil, oops.E(oops.CodeUnavailable, err, enterpriseProblemsTooSlow).LogWarn(ctx, s.logger)
	case err != nil:
		return nil, oops.E(oops.CodeUnexpected, err, "read connection problems").LogError(ctx, s.logger)
	}
	s.logger.InfoContext(ctx, "enterprise connection problems read",
		attr.SlogConnectionProblemAlertsRead(res.Read),
		attr.SlogConnectionProblemAlertsFailed(res.Failed),
		attr.SlogConnectionProblemAlertsLeftOut(res.LeftOut),
		attr.SlogConnectionProblemAlertsLogsOff(res.LogsOff),
		attr.SlogConnectionProblemAlertsTruncated(res.Truncated),
		attr.SlogConnectionProblemAlertsReported(res.Reported),
		attr.SlogConnectionProblemAlertsDuration(time.Since(started)),
	)

	slices.SortFunc(found, func(a, b enterpriseProblem) int {
		return cmp.Or(cmp.Compare(b.problem.Since, a.problem.Since), cmp.Compare(a.problem.Key, b.problem.Key), cmp.Compare(a.projectID.String(), b.projectID.String()))
	})
	notShown := max(len(found)-maxEnterpriseProblems, 0)
	found = found[:min(len(found), maxEnterpriseProblems)]

	result := &gen.AdminEnterpriseConnectionProblems{
		AsOf:             now.Format(time.RFC3339),
		Problems:         make([]*gen.AdminEnterpriseConnectionProblem, 0, len(found)),
		ProblemsNotShown: int64(notShown),
		ProjectsRead:     int64(res.Read),
		ProjectsNotRead:  int64(res.Failed + res.LeftOut),
		CutShort:         res.Failed+res.LeftOut > 0 || res.Truncated || notShown > 0,
	}
	if len(found) == 0 {
		return result, nil
	}
	// Names are read past the read deadline: the problems found are worth showing.
	namingCtx, cancelNaming := context.WithTimeout(ctx, enterpriseProblemsNamingTimeout)
	defer cancelNaming()
	named, err := s.nameProjects(namingCtx, found)
	if err != nil {
		// The problems are still worth showing: they are named by their ids.
		s.logger.WarnContext(ctx, "name organizations and projects of connection problems", attr.SlogError(err))
		named = nil
	}
	for _, p := range found {
		row, ok := named[p.projectID]
		if named == nil {
			row, ok = repo.AdminListProjectsWithOrganizationsRow{ProjectID: p.projectID, ProjectName: p.projectID.String(), ProjectSlug: "", OrganizationID: p.organizationID, OrganizationName: p.organizationID, OrganizationSlug: ""}, true
		}
		if !ok || row.OrganizationID != p.organizationID {
			// Deleted since it was read.
			continue
		}
		p.problem.OrganizationID, p.problem.OrganizationName, p.problem.OrganizationSlug = row.OrganizationID, row.OrganizationName, row.OrganizationSlug
		p.problem.ProjectID, p.problem.ProjectName, p.problem.ProjectSlug = row.ProjectID.String(), row.ProjectName, row.ProjectSlug
		result.Problems = append(result.Problems, p.problem)
	}
	return result, nil
}

// enterpriseProblems words one project's problems as its dashboard does, with people counted only.
// Names that cannot be read leave generic words and no links to what they name: the problems still show.
// fromAssociations is the organization's upstream-issuer-from-associations flag.
func enterpriseProblems(ctx context.Context, logger *slog.Logger, db repo.DBTX, p problemalerts.Project, fromAssociations bool) ([]enterpriseProblem, error) {
	if len(p.Problems) == 0 {
		return nil, nil
	}
	staff := make([]mcpconnectionhealth.StaffProblem, len(p.Problems))
	for i, problem := range p.Problems {
		staff[i] = mcpconnectionhealth.StaffProblem{Problem: problem, ServerID: problemalerts.OneServer(problem)}
	}
	words, err := mcpconnectionhealth.WordForStaff(ctx, db, p.OrganizationID, p.ProjectID, staff)
	if err != nil {
		logger.WarnContext(ctx, "name what connection problems are about", attr.SlogError(err), attr.SlogOrganizationID(p.OrganizationID), attr.SlogProjectID(p.ProjectID.String()))
	}
	providers, err := signInProviders(ctx, db, p, fromAssociations)
	if err != nil {
		logger.WarnContext(ctx, "read sign-in providers of connection problems", attr.SlogError(err), attr.SlogOrganizationID(p.OrganizationID), attr.SlogProjectID(p.ProjectID.String()))
	}
	placed, err := mcpconnectionhealth.OverviewPlaces(ctx, db, p.OrganizationID, p.ProjectID, p.Grouped, p.Problems)
	if err != nil {
		logger.WarnContext(ctx, "read where the Overview places connection problems", attr.SlogError(err), attr.SlogOrganizationID(p.OrganizationID), attr.SlogProjectID(p.ProjectID.String()))
	}
	out := make([]enterpriseProblem, len(p.Problems))
	for i, problem := range p.Problems {
		view := &gen.AdminEnterpriseConnectionProblem{
			Key:              problemalerts.Key(problem),
			OrganizationID:   "",
			OrganizationName: "",
			OrganizationSlug: "",
			ProjectID:        "",
			ProjectName:      "",
			ProjectSlug:      "",
			// A support session's Overview does not list one-person problems.
			OpensInOverview: placed[i] && problem.Scope.Kind != problems.ScopePerson,
			Server:          nil,
			SignInProvider:  providers[i],
			Headline:        words[i].Headline,
			WhoFixes:        whoFixes(problem.WhoFixes),
			PeopleCount:     int64(problem.People),
			Since:           problem.Since.UTC().Format(time.RFC3339),
			SinceAtLeast:    problem.SinceStart == mcpconnectionattempts.StartEarliestSeen,
			LastFailedAt:    problem.LastFailedAt.UTC().Format(time.RFC3339),
		}
		if words[i].ServerName != "" {
			view.Server = &gen.AdminConnectionProblemServer{ID: staff[i].ServerID, Name: words[i].ServerName}
		}
		out[i] = enterpriseProblem{organizationID: p.OrganizationID, projectID: p.ProjectID, problem: view}
	}
	return out, nil
}

func whoFixes(w mcpconnectionattempts.WhoFixes) string {
	switch w {
	case mcpconnectionattempts.WhoPerson, mcpconnectionattempts.WhoAdmin, mcpconnectionattempts.WhoProvider, mcpconnectionattempts.WhoApp, mcpconnectionattempts.WhoSpeakeasy:
		return string(w)
	case mcpconnectionattempts.WhoNobody:
	}
	return "unknown"
}

// signInProviders is, for each problem signing in to the service, the global sign-in provider every
// failure goes through, nil when there is none, more than one, or a failure that cannot be attributed.
// Each server's provider is chosen as serving chooses it (see consentBackendConfigurations in the mcp
// package): with fromAssociations, the one provider of its live client associations, else its column.
func signInProviders(ctx context.Context, db repo.DBTX, p problemalerts.Project, fromAssociations bool) ([]*gen.AdminConnectionProblemSignInProvider, error) {
	out := make([]*gen.AdminConnectionProblemSignInProvider, len(p.Problems))
	servers := map[uuid.UUID]bool{}
	for _, problem := range p.Problems {
		if problem.Part != mcpconnectionattempts.PartServiceSignIn {
			continue
		}
		for _, e := range problem.Episodes {
			if id, err := uuid.Parse(e.BackingServerID()); err == nil {
				servers[id] = true
			}
		}
	}
	if len(servers) == 0 {
		return out, nil
	}
	columns, err := repo.New(db).AdminListServerSignInProviderColumns(ctx, repo.AdminListServerSignInProviderColumnsParams{ServerIds: slices.Collect(maps.Keys(servers)), ProjectID: p.ProjectID})
	if err != nil {
		return out, fmt.Errorf("list sign-in provider columns: %w", err)
	}
	issuers := make(map[string]uuid.UUID, len(columns))
	for _, row := range columns {
		issuer := row.RemoteSessionIssuerID
		if fromAssociations {
			ids, err := mcpserversrepo.New(db).ListMCPServerAssociationProviders(ctx, mcpserversrepo.ListMCPServerAssociationProvidersParams{ID: row.ServerID, ProjectID: p.ProjectID})
			if err != nil {
				return out, fmt.Errorf("list association providers: %w", err)
			}
			issuer = remotesessions.AssociationIssuerFromProviders(ids).Provider
		}
		if issuer.Valid {
			issuers[row.ServerID.String()] = issuer.UUID
		}
	}
	globals, err := repo.New(db).AdminListGlobalSignInProviders(ctx, slices.Collect(maps.Values(issuers)))
	if err != nil {
		return out, fmt.Errorf("list global sign-in providers: %w", err)
	}
	slugs := make(map[uuid.UUID]string, len(globals))
	for _, row := range globals {
		slugs[row.ID] = row.Slug
	}
	for i, problem := range p.Problems {
		if problem.Part != mcpconnectionattempts.PartServiceSignIn {
			continue
		}
		shared := uuid.Nil
		for j, e := range problem.Episodes {
			issuer, ok := issuers[e.BackingServerID()]
			if !ok || (j > 0 && issuer != shared) {
				shared = uuid.Nil
				break
			}
			shared = issuer
		}
		if slug, ok := slugs[shared]; ok {
			out[i] = &gen.AdminConnectionProblemSignInProvider{ID: shared.String(), Slug: slug}
		}
	}
	return out, nil
}

// nameProjects reads the live projects the problems are in, with their organizations.
func (s *Service) nameProjects(ctx context.Context, found []enterpriseProblem) (map[uuid.UUID]repo.AdminListProjectsWithOrganizationsRow, error) {
	seen := map[uuid.UUID]bool{}
	var projects []uuid.UUID
	var orgs []string
	for _, p := range found {
		if !seen[p.projectID] {
			seen[p.projectID] = true
			projects, orgs = append(projects, p.projectID), append(orgs, p.organizationID)
		}
	}
	rows, err := repo.New(s.db).AdminListProjectsWithOrganizations(ctx, repo.AdminListProjectsWithOrganizationsParams{ProjectIds: projects, OrganizationIds: orgs, AccountType: problemalerts.EnterpriseTier})
	if err != nil {
		return nil, fmt.Errorf("list projects: %w", err)
	}
	out := make(map[uuid.UUID]repo.AdminListProjectsWithOrganizationsRow, len(rows))
	for _, row := range rows {
		out[row.ProjectID] = row
	}
	return out, nil
}
