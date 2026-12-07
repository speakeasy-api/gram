package commandsearch

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/command_search"
	"github.com/speakeasy-api/gram/server/internal/agentmanagement"
	agentsrepo "github.com/speakeasy-api/gram/server/internal/agents/repo"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/commandsearch/repo"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/productfeatures"
	"github.com/speakeasy-api/gram/server/internal/testenv"
)

type fakeStore struct {
	mu                sync.Mutex
	calls             map[string]int
	blocked           string
	blockedStarted    chan struct{}
	blockedStartOnce  sync.Once
	blockedErr        error
	assistantParams   repo.ListCommandIndexAssistantsParams
	mcpParams         repo.ListCommandIndexMCPServersParams
	skillParams       repo.ListCommandIndexSkillsParams
	environmentParams repo.ListCommandIndexEnvironmentsParams
	assistants        []repo.ListCommandIndexAssistantsRow
	mcpServers        []repo.ListCommandIndexMCPServersRow
	skills            []repo.ListCommandIndexSkillsRow
	environments      []repo.ListCommandIndexEnvironmentsRow
	gateways          []repo.ListCommandIndexGatewaysRow
	plugins           []repo.ListCommandIndexPluginsRow
	rules             []repo.ListCommandIndexCustomRulesRow
	people            []repo.ListCommandIndexPeopleRow
	agentIdentities   []repo.ListCommandIndexAgentIdentitiesRow
}

func (f *fakeStore) call(ctx context.Context, kind string) error {
	f.mu.Lock()
	f.calls[kind]++
	blocked := f.blocked == kind
	f.mu.Unlock()
	if blocked {
		if f.blockedStarted != nil {
			f.blockedStartOnce.Do(func() { close(f.blockedStarted) })
		}
		<-ctx.Done()
		if f.blockedErr != nil {
			return f.blockedErr
		}
		return fmt.Errorf("wait for blocked fake query: %w", ctx.Err())
	}
	return nil
}

func (f *fakeStore) ListCommandIndexPeople(ctx context.Context, _ repo.ListCommandIndexPeopleParams) ([]repo.ListCommandIndexPeopleRow, error) {
	return f.people, f.call(ctx, "person")
}
func (f *fakeStore) ListCommandIndexAgentIdentities(ctx context.Context, params repo.ListCommandIndexAgentIdentitiesParams) ([]repo.ListCommandIndexAgentIdentitiesRow, error) {
	if err := f.call(ctx, "agent_identity"); err != nil {
		return nil, err
	}
	start := 0
	if params.CursorName.Valid && params.CursorID.Valid {
		for start < len(f.agentIdentities) {
			row := f.agentIdentities[start]
			name := strings.ToLower(row.Name)
			if name > params.CursorName.String || (name == params.CursorName.String && row.ID.String() > params.CursorID.UUID.String()) {
				break
			}
			start++
		}
	}
	end := min(start+int(params.ResultLimit), len(f.agentIdentities))
	return f.agentIdentities[start:end], nil
}

func (f *fakeStore) ListCommandIndexAssistants(ctx context.Context, params repo.ListCommandIndexAssistantsParams) ([]repo.ListCommandIndexAssistantsRow, error) {
	f.mu.Lock()
	f.assistantParams = params
	f.mu.Unlock()
	return f.assistants, f.call(ctx, "assistant")
}
func (f *fakeStore) ListCommandIndexMCPServers(ctx context.Context, params repo.ListCommandIndexMCPServersParams) ([]repo.ListCommandIndexMCPServersRow, error) {
	f.mu.Lock()
	f.mcpParams = params
	f.mu.Unlock()
	return f.mcpServers, f.call(ctx, "mcp")
}
func (f *fakeStore) ListCommandIndexSkills(ctx context.Context, params repo.ListCommandIndexSkillsParams) ([]repo.ListCommandIndexSkillsRow, error) {
	f.mu.Lock()
	f.skillParams = params
	f.mu.Unlock()
	return f.skills, f.call(ctx, "skill")
}
func (f *fakeStore) ListCommandIndexEnvironments(ctx context.Context, params repo.ListCommandIndexEnvironmentsParams) ([]repo.ListCommandIndexEnvironmentsRow, error) {
	f.mu.Lock()
	f.environmentParams = params
	f.mu.Unlock()
	return f.environments, f.call(ctx, "environment")
}
func (f *fakeStore) ListCommandIndexGateways(ctx context.Context, _ repo.ListCommandIndexGatewaysParams) ([]repo.ListCommandIndexGatewaysRow, error) {
	return f.gateways, f.call(ctx, "gateway")
}
func (f *fakeStore) ListCommandIndexPlugins(ctx context.Context, _ repo.ListCommandIndexPluginsParams) ([]repo.ListCommandIndexPluginsRow, error) {
	return f.plugins, f.call(ctx, "plugin")
}
func (f *fakeStore) ListCommandIndexCustomRules(ctx context.Context, _ repo.ListCommandIndexCustomRulesParams) ([]repo.ListCommandIndexCustomRulesRow, error) {
	return f.rules, f.call(ctx, "rule")
}

type fakeAuthz struct {
	denied   authz.Scope
	allow    func(authz.Check) bool
	allowCtx func(context.Context, authz.Check) (bool, error)
	batches  *checkBatches
}

type checkBatches struct {
	mu  sync.Mutex
	all [][]authz.Check
}

func (f fakeAuthz) Decide(ctx context.Context, checks ...authz.Check) (authz.Decisions, error) {
	if f.batches != nil {
		f.batches.mu.Lock()
		f.batches.all = append(f.batches.all, checks)
		f.batches.mu.Unlock()
	}
	decisions := authz.Decisions{AllAllowed: len(checks) > 0, Each: make([]authz.Decision, len(checks))}
	for i, check := range checks {
		allowed := check.Scope != f.denied
		switch {
		case f.allowCtx != nil:
			var err error
			if allowed, err = f.allowCtx(ctx, check); err != nil {
				return authz.Decisions{AllAllowed: false, Each: nil}, err
			}
		case f.allow != nil:
			allowed = f.allow(check)
		}
		reason := authz.ReasonNone
		if !allowed {
			reason = authz.ReasonNotGranted
		}
		decisions.Each[i] = authz.Decision{Allowed: allowed, Enforced: true, Reason: reason}
		decisions.AllAllowed = decisions.AllAllowed && allowed
	}
	return decisions, nil
}
func (fakeAuthz) RequirePluginWrite(context.Context, string, string) error { return nil }

func ctxFor(projectID uuid.UUID) context.Context {
	return contextvalues.SetAuthContext(context.Background(), &contextvalues.AuthContext{ProjectID: &projectID, ActiveOrganizationID: "org_test"})
}

type fakeFeatures struct {
	enabled bool
	err     error
}

func (f fakeFeatures) IsFeatureEnabled(context.Context, string, productfeatures.Feature) (bool, error) {
	return f.enabled, f.err
}

type fakeAgentIdentityAuth struct {
	permissions func(agentsrepo.Agent) agentmanagement.AgentPermissions
}

func (fakeAgentIdentityAuth) RequireHuman(context.Context, agentsrepo.DBTX) (agentmanagement.HumanContext, error) {
	return agentmanagement.HumanContext{}, nil
}
func (f fakeAgentIdentityAuth) Permissions(_ context.Context, _ agentmanagement.HumanContext, agent agentsrepo.Agent) (agentmanagement.AgentPermissions, error) {
	if f.permissions != nil {
		return f.permissions(agent), nil
	}
	return agentmanagement.AgentPermissions{Read: true}, nil
}

func service(t *testing.T, store *fakeStore, authorizer fakeAuthz) *Service {
	t.Helper()
	return &Service{logger: testenv.NewLogger(t), repo: store, agentAuth: fakeAgentIdentityAuth{}, authz: authorizer, features: fakeFeatures{enabled: true}, budget: time.Second}
}
func storeWithAllKinds() *fakeStore {
	ids := []uuid.UUID{uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New()}
	return &fakeStore{
		calls:        map[string]int{},
		assistants:   []repo.ListCommandIndexAssistantsRow{{ID: ids[0], Name: "Assistant"}},
		mcpServers:   []repo.ListCommandIndexMCPServersRow{{ID: ids[1], Name: pgtype.Text{String: "MCP Server", Valid: true}, Slug: pgtype.Text{String: "mcp-server", Valid: true}, RouteID: ids[1]}},
		skills:       []repo.ListCommandIndexSkillsRow{{ID: ids[2], DisplayName: "Skill", Name: "skill"}},
		environments: []repo.ListCommandIndexEnvironmentsRow{{ID: ids[3], Name: "Environment", Slug: "environment"}},
		gateways:     []repo.ListCommandIndexGatewaysRow{{ID: ids[4], Name: "Gateway"}},
		plugins:      []repo.ListCommandIndexPluginsRow{{ID: ids[5], Name: "Plugin", Slug: "plugin"}},
		rules:        []repo.ListCommandIndexCustomRulesRow{{ID: ids[6], Title: "Rule", RuleID: "custom.rule", Severity: "medium"}},
	}
}

func TestSearchCompleteStableAndOneQueryPerKind(t *testing.T) {
	t.Parallel()

	store := storeWithAllKinds()
	svc := service(t, store, fakeAuthz{})
	a, err := svc.Search(ctxFor(uuid.New()), &gen.SearchPayload{Q: "ru"})
	require.NoError(t, err)
	b, err := svc.Search(ctxFor(uuid.New()), &gen.SearchPayload{Q: "ru"})
	require.NoError(t, err)
	require.Len(t, a.Items, 7)
	a.GeneratedAt, b.GeneratedAt = "", ""
	require.Equal(t, a, b)
	for _, kind := range allKinds {
		require.Equal(t, 2, store.calls[kind])
	}
}

func TestSearchSkipsUnauthorizedKind(t *testing.T) {
	t.Parallel()

	store := storeWithAllKinds()
	result, err := service(t, store, fakeAuthz{denied: authz.ScopeOrgAdmin}).Search(ctxFor(uuid.New()), &gen.SearchPayload{Q: "ru"})
	require.NoError(t, err)
	require.Zero(t, store.calls["rule"])
	for _, item := range result.Items {
		require.NotEqual(t, "rule", item.Kind)
	}
}

func TestSearchDeadlineReturnsExactPartialMetadata(t *testing.T) {
	t.Parallel()

	store := storeWithAllKinds()
	store.blocked = "gateway"
	store.blockedStarted = make(chan struct{})
	svc := service(t, store, fakeAuthz{})
	svc.budget = 100 * time.Millisecond
	type searchResult struct {
		result *gen.Commandresourceindex
		err    error
	}
	done := make(chan searchResult, 1)
	go func() {
		result, err := svc.Search(ctxFor(uuid.New()), &gen.SearchPayload{Q: "ga"})
		done <- searchResult{result: result, err: err}
	}()
	<-store.blockedStarted
	got := <-done
	require.NoError(t, got.err)
	require.True(t, got.result.Partial)
	require.True(t, got.result.TimedOut)
	require.False(t, got.result.Truncated)
	require.Empty(t, got.result.TruncatedKinds)
	require.Equal(t, []string{"gateway"}, got.result.FailedKinds)
	require.Len(t, got.result.Items, 6)
}

func TestSearchPluginUsesIDSelectorAndSlugKeyword(t *testing.T) {
	t.Parallel()

	store := storeWithAllKinds()
	result, err := service(t, store, fakeAuthz{}).Search(ctxFor(uuid.New()), &gen.SearchPayload{Q: "pl"})
	require.NoError(t, err)
	for _, item := range result.Items {
		if item.Kind == "plugin" {
			require.Equal(t, store.plugins[0].ID.String(), item.RouteSelector)
			require.Equal(t, []string{"plugin"}, item.Keywords)
			return
		}
	}
	t.Fatal("plugin not found")
}

func TestSearchAuthorizesPeopleForOrganizationOrProjectReaders(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name        string
		orgRead     bool
		projectRead bool
		wantCalls   int
	}{
		{name: "organization reader", orgRead: true, wantCalls: 1},
		{name: "project reader", projectRead: true, wantCalls: 1},
		{name: "neither", wantCalls: 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			store := storeWithAllKinds()
			authorizer := fakeAuthz{allow: func(check authz.Check) bool {
				switch check.Scope {
				case authz.ScopeOrgRead:
					return tc.orgRead
				case authz.ScopeProjectRead:
					return tc.projectRead
				default:
					return true
				}
			}}
			_, err := service(t, store, authorizer).Search(ctxFor(uuid.New()), &gen.SearchPayload{Q: "pe"})
			require.NoError(t, err)
			require.Equal(t, tc.wantCalls, store.calls["person"])
		})
	}
}

func TestMakePrefixBoundsUsesSingleNormalizedLowerRange(t *testing.T) {
	t.Parallel()

	require.Equal(t, prefixBounds{lower: "api", lowerCeiling: "apj"}, makePrefixBounds("  API  "))
}

func TestSearchPassesTenantAndNormalizedPrefixBoundsToProjectQueries(t *testing.T) {
	t.Parallel()

	store := storeWithAllKinds()
	projectID := uuid.New()
	_, err := service(t, store, fakeAuthz{}).Search(ctxFor(projectID), &gen.SearchPayload{Q: "API"})
	require.NoError(t, err)
	require.Equal(t, repo.ListCommandIndexAssistantsParams{ProjectID: projectID, LowerBound: "api", LowerCeiling: "apj", ResultLimit: rowAuthorizedQueryLimit}, store.assistantParams)
	require.Equal(t, repo.ListCommandIndexEnvironmentsParams{ProjectID: projectID, LowerBound: "api", LowerCeiling: "apj", ResultLimit: int32(perKindQueryLimit)}, store.environmentParams)
	require.Equal(t, repo.ListCommandIndexMCPServersParams{ProjectID: projectID, LowerBound: "api", LowerCeiling: "apj", ResultLimit: rowAuthorizedQueryLimit}, store.mcpParams)
	require.Equal(t, repo.ListCommandIndexSkillsParams{ProjectID: projectID, LowerBound: "api", LowerCeiling: "apj", ResultLimit: int32(perKindQueryLimit)}, store.skillParams)
}

func TestSearchRejectsQueryOutsideNormalizedLengthBounds(t *testing.T) {
	t.Parallel()

	for _, query := range []string{"  ", strings.Repeat("a", 129)} {
		store := storeWithAllKinds()
		_, err := service(t, store, fakeAuthz{}).Search(ctxFor(uuid.New()), &gen.SearchPayload{Q: query})
		require.Error(t, err)
		for _, kind := range allKinds {
			require.Zero(t, store.calls[kind])
		}
	}
}

func TestMatchRankExactThenAliasPrefixThenNamePrefix(t *testing.T) {
	t.Parallel()

	query := "cat"
	require.Equal(t, 0, matchRank(&gen.Commandresourceindexitem{Name: "Other", Keywords: []string{"CAT"}}, query))
	require.Equal(t, 1, matchRank(&gen.Commandresourceindexitem{Name: "Other", Keywords: []string{"catalog"}}, query))
	require.Equal(t, 2, matchRank(&gen.Commandresourceindexitem{Name: "Catalog"}, query))
}

func TestSearchFiltersAgentIdentityRowsBeforeApplyingResultLimit(t *testing.T) {
	t.Parallel()

	store := &fakeStore{calls: map[string]int{}}
	readable := map[uuid.UUID]bool{}
	for i := range perKindQueryLimit + 4 {
		id := uuid.New()
		store.agentIdentities = append(store.agentIdentities, repo.ListCommandIndexAgentIdentitiesRow{ID: id, OrganizationID: "org_test", OwnerUserID: "owner", Name: fmt.Sprintf("Agent %02d", i)})
		if i >= perKindQueryLimit {
			readable[id] = true
		}
	}
	svc := service(t, store, fakeAuthz{})
	svc.agentAuth = fakeAgentIdentityAuth{permissions: func(agent agentsrepo.Agent) agentmanagement.AgentPermissions {
		return agentmanagement.AgentPermissions{Read: readable[agent.ID]}
	}}

	result, err := svc.Search(ctxFor(uuid.New()), &gen.SearchPayload{Q: "ag"})
	require.NoError(t, err)
	var identities int
	for _, item := range result.Items {
		if item.Kind == "agent_identity" {
			identities++
		}
	}
	require.Equal(t, 4, identities)
	require.NotContains(t, result.TruncatedKinds, "agent_identity")
}

func TestSearchPaginatesPastDeniedAgentIdentityRows(t *testing.T) {
	t.Parallel()

	store := &fakeStore{calls: map[string]int{}}
	readableID := uuid.New()
	for i := range agentSearchBatchSize + 1 {
		id := uuid.New()
		if i == agentSearchBatchSize {
			id = readableID
		}
		store.agentIdentities = append(store.agentIdentities, repo.ListCommandIndexAgentIdentitiesRow{
			ID: id, OrganizationID: "org_test", OwnerUserID: "owner", Name: fmt.Sprintf("Agent %03d", i),
		})
	}
	svc := service(t, store, fakeAuthz{})
	svc.agentAuth = fakeAgentIdentityAuth{permissions: func(agent agentsrepo.Agent) agentmanagement.AgentPermissions {
		return agentmanagement.AgentPermissions{Read: agent.ID == readableID}
	}}

	result, err := svc.Search(ctxFor(uuid.New()), &gen.SearchPayload{Q: "ag"})
	require.NoError(t, err)
	require.Equal(t, []string{readableID.String()}, itemIDs(result.Items, "agent_identity"))
	require.Equal(t, 2, store.calls["agent_identity"])
}

func TestSearchFiltersAssistantRowsBeforeApplyingResultLimit(t *testing.T) {
	t.Parallel()

	projectID := uuid.New()
	hidden, visible := uuid.New(), uuid.New()
	store := storeWithAllKinds()
	store.assistants = []repo.ListCommandIndexAssistantsRow{{ID: hidden, Name: "Assistant hidden"}, {ID: visible, Name: "Assistant visible"}}
	batches := &checkBatches{}
	authorizer := fakeAuthz{batches: batches, allow: func(check authz.Check) bool {
		if check.Scope != authz.ScopeAssistantRead {
			return true
		}
		require.Equal(t, map[string]string{authz.SelectorKeyProjectID: projectID.String()}, check.Dimensions)
		return check.ResourceID == visible.String()
	}}
	result, err := service(t, store, authorizer).Search(ctxFor(projectID), &gen.SearchPayload{Q: "as"})
	require.NoError(t, err)
	require.Equal(t, []string{visible.String()}, itemIDs(result.Items, "assistant"))
	var assistantBatches [][]authz.Check
	for _, batch := range batches.all {
		if len(batch) > 0 && batch[0].Scope == authz.ScopeAssistantRead {
			assistantBatches = append(assistantBatches, batch)
		}
	}
	require.Len(t, assistantBatches, 1, "both assistant rows are decided in one call")
	require.Len(t, assistantBatches[0], 2)
}

func TestSearchFiltersMCPAndGatewayRowsOneByOne(t *testing.T) {
	t.Parallel()

	projectID := uuid.New()
	store := storeWithAllKinds()
	mcpID := store.mcpServers[0].ID.String()
	gatewayID := store.gateways[0].ID.String()
	batches := &checkBatches{}
	authorizer := fakeAuthz{batches: batches, allow: func(check authz.Check) bool {
		return check.Scope != authz.ScopeMCPRead || check.ResourceID == mcpID
	}}
	result, err := service(t, store, authorizer).Search(ctxFor(projectID), &gen.SearchPayload{Q: "mc"})
	require.NoError(t, err)
	require.False(t, result.Partial)
	require.Equal(t, 1, store.calls["gateway"])
	require.Equal(t, 1, store.calls["mcp"])
	require.Contains(t, itemKinds(result.Items), "mcp")
	require.NotContains(t, itemKinds(result.Items), "gateway")

	var checked []string
	for _, batch := range batches.all {
		for _, check := range batch {
			if check.Scope != authz.ScopeMCPRead {
				continue
			}
			require.Equal(t, map[string]string{authz.SelectorKeyProjectID: projectID.String()}, check.Dimensions)
			checked = append(checked, check.ResourceID)
		}
	}
	require.ElementsMatch(t, []string{mcpID, gatewayID}, checked)
}

func itemIDs(items []*gen.Commandresourceindexitem, kind string) []string {
	ids := make([]string, 0)
	for _, item := range items {
		if item.Kind == kind {
			ids = append(ids, item.ID)
		}
	}
	return ids
}

func itemKinds(items []*gen.Commandresourceindexitem) []string {
	kinds := make([]string, 0, len(items))
	for _, item := range items {
		kinds = append(kinds, item.Kind)
	}
	return kinds
}

func TestDeadlineAdapterErrorClassificationPreservesOrdinaryErrors(t *testing.T) {
	t.Parallel()

	require.True(t, deadlineInterruptedAdapter(context.DeadlineExceeded, context.Canceled))
	require.True(t, deadlineInterruptedAdapter(context.DeadlineExceeded, context.DeadlineExceeded))
	require.False(t, deadlineInterruptedAdapter(context.DeadlineExceeded, fmt.Errorf("database unavailable")))
}

func TestSearchReportsPerKindTruncationWithoutFailure(t *testing.T) {
	t.Parallel()

	store := storeWithAllKinds()
	store.environments = make([]repo.ListCommandIndexEnvironmentsRow, perKindQueryLimit)
	for i := range store.environments {
		store.environments[i] = repo.ListCommandIndexEnvironmentsRow{ID: uuid.New(), Name: fmt.Sprintf("Environment %02d", i), Slug: fmt.Sprintf("environment-%02d", i)}
	}
	result, err := service(t, store, fakeAuthz{}).Search(ctxFor(uuid.New()), &gen.SearchPayload{Q: "en"})
	require.NoError(t, err)
	require.True(t, result.Truncated)
	require.Equal(t, []string{"environment"}, result.TruncatedKinds)
	require.False(t, result.Partial)
	require.Empty(t, result.FailedKinds)
	require.Len(t, result.Items, perKindLimit+6)
}

func TestSearchReportsGlobalTruncatedKinds(t *testing.T) {
	t.Parallel()

	store := storeWithAllKinds()
	store.environments = make([]repo.ListCommandIndexEnvironmentsRow, perKindLimit)
	store.gateways = make([]repo.ListCommandIndexGatewaysRow, perKindLimit)
	store.plugins = make([]repo.ListCommandIndexPluginsRow, perKindLimit)
	store.rules = make([]repo.ListCommandIndexCustomRulesRow, perKindLimit)
	for i := range perKindLimit {
		name := fmt.Sprintf("Match %02d", i)
		store.environments[i] = repo.ListCommandIndexEnvironmentsRow{ID: uuid.New(), Name: name, Slug: fmt.Sprintf("environment-%02d", i)}
		store.gateways[i] = repo.ListCommandIndexGatewaysRow{ID: uuid.New(), Name: name}
		store.plugins[i] = repo.ListCommandIndexPluginsRow{ID: uuid.New(), Name: name, Slug: fmt.Sprintf("plugin-%02d", i)}
		store.rules[i] = repo.ListCommandIndexCustomRulesRow{ID: uuid.New(), Title: name, RuleID: fmt.Sprintf("rule.%02d", i), Severity: "medium"}
	}
	result, err := service(t, store, fakeAuthz{}).Search(ctxFor(uuid.New()), &gen.SearchPayload{Q: "ma"})
	require.NoError(t, err)
	require.True(t, result.Truncated)
	require.Equal(t, []string{"assistant", "mcp", "plugin", "rule", "skill"}, result.TruncatedKinds)
	require.False(t, result.Partial)
	require.Empty(t, result.FailedKinds)
	require.Len(t, result.Items, globalLimit)
}

func TestSearchSkillsFeatureGateAndFailure(t *testing.T) {
	t.Parallel()

	t.Run("disabled omits skills", func(t *testing.T) {
		t.Parallel()
		store := storeWithAllKinds()
		svc := service(t, store, fakeAuthz{})
		svc.features = fakeFeatures{enabled: false}
		result, err := svc.Search(ctxFor(uuid.New()), &gen.SearchPayload{Q: "sk"})
		require.NoError(t, err)
		require.Zero(t, store.calls["skill"])
		for _, item := range result.Items {
			require.NotEqual(t, "skill", item.Kind)
		}
	})

	t.Run("check error fails before authorization or queries", func(t *testing.T) {
		t.Parallel()
		store := storeWithAllKinds()
		svc := service(t, store, fakeAuthz{allow: func(authz.Check) bool { t.Fatal("authorization must not run"); return false }})
		svc.features = fakeFeatures{err: errors.New("feature store unavailable")}
		_, err := svc.Search(ctxFor(uuid.New()), &gen.SearchPayload{Q: "sk"})
		require.ErrorContains(t, err, "check skills feature")
		for _, kind := range allKinds {
			require.Zero(t, store.calls[kind])
		}
	})
}

func TestReservedMCPRoutesUseUUID(t *testing.T) {
	t.Parallel()
	for _, slug := range []string{"add", "catalog", "deployments", "sources", "organization-gateway", "gateway", "x"} {
		require.True(t, isReservedMCPRoute(slug))
	}
	require.False(t, isReservedMCPRoute("custom-server"))
}

func TestSearchPreflightDeadlineIsRequestError(t *testing.T) {
	t.Parallel()

	started := make(chan struct{})
	var once sync.Once
	authorizer := fakeAuthz{allowCtx: func(ctx context.Context, _ authz.Check) (bool, error) {
		once.Do(func() { close(started) })
		<-ctx.Done()
		return false, fmt.Errorf("wait for preflight deadline: %w", ctx.Err())
	}}
	svc := service(t, storeWithAllKinds(), authorizer)
	svc.budget = 100 * time.Millisecond
	done := make(chan error, 1)
	go func() {
		_, err := svc.Search(ctxFor(uuid.New()), &gen.SearchPayload{Q: "ga"})
		done <- err
	}()
	<-started
	require.Error(t, <-done)
}
