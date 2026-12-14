package mv_test

import (
	"errors"
	"fmt"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/agent"
	"github.com/speakeasy-api/gram/server/internal/agent/repo"
	"github.com/speakeasy-api/gram/server/internal/mv"
	"github.com/speakeasy-api/gram/server/internal/plugins/naming"
)

func testMarketplaceURL(token string) string {
	return "https://app.getgram.ai/marketplace/" + token + ".git"
}

// testTokens holds the token marketplaceRow gave each project, which
// openTestToken returns, standing in for the stored copy the poll opens.
var testTokens sync.Map

func openTestToken(row repo.GetAgentPluginSetRow) (string, error) {
	stored, ok := testTokens.Load(row.ProjectID)
	if !ok {
		return "", fmt.Errorf("no test token for project %s", row.ProjectID)
	}
	token, ok := stored.(string)
	if !ok {
		return "", fmt.Errorf("test token for project %s is a %T", row.ProjectID, stored)
	}
	return token, nil
}

// build is BuildAgentPluginsView over the test tokens and URL shape.
func build(t *testing.T, rows []repo.GetAgentPluginSetRow, servers map[uuid.UUID][]*gen.AgentPluginServer) *gen.GetPluginsResult {
	t.Helper()
	return buildWithURL(t, rows, testMarketplaceURL, servers)
}

func buildWithURL(t *testing.T, rows []repo.GetAgentPluginSetRow, marketplaceURL func(token string) string, servers map[uuid.UUID][]*gen.AgentPluginServer) *gen.GetPluginsResult {
	t.Helper()
	result, err := mv.BuildAgentPluginsView(rows, openTestToken, marketplaceURL, servers)
	require.NoError(t, err)
	return result
}

// marketplaceRow is a published-marketplace row with no assigned plugin
// (null plugin columns) — the shape the LEFT JOIN produces when the user has
// no assignment in that project.
func marketplaceRow(orgSlug, orgName, projectSlug string, isDefault bool, token string, now time.Time) repo.GetAgentPluginSetRow {
	projectID := uuid.New()
	testTokens.Store(projectID, token)
	return repo.GetAgentPluginSetRow{
		ProjectID:                    projectID,
		ProjectSlug:                  projectSlug,
		OrganizationSlug:             orgSlug,
		OrganizationName:             orgName,
		MarketplaceTokenHash:         pgtype.Text{String: "hash-of-" + token, Valid: token != ""},
		MarketplaceUpdatedAt:         pgtype.Timestamptz{Time: now, Valid: true},
		ObservabilityEnabled:         true,
		ObservabilityDownloadEnabled: true,
		IsDefaultProject:             isDefault,
		PluginID:                     uuid.NullUUID{},
		PluginSlug:                   pgtype.Text{},
		PluginUpdatedAt:              pgtype.Timestamptz{},
	}
}

func withPlugin(row repo.GetAgentPluginSetRow, slug string, now time.Time) repo.GetAgentPluginSetRow {
	row.PluginID = uuid.NullUUID{UUID: uuid.New(), Valid: true}
	row.PluginSlug = pgtype.Text{String: slug, Valid: true}
	row.PluginUpdatedAt = pgtype.Timestamptz{Time: now, Valid: true}
	return row
}

func TestBuildAgentPluginsView_ObservabilityWithoutAssignments(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 5, 29, 12, 0, 0, 0, time.UTC)
	// One published marketplace, user has no assignments → one row, null plugin.
	rows := []repo.GetAgentPluginSetRow{
		marketplaceRow("acme", "Acme Corp", "default", true, "tokA", now),
	}

	result := build(t, rows, nil)

	require.Len(t, result.Marketplaces, 1)
	// Name must equal the published marketplace.json name (naming.MarketplaceName),
	// or Claude Code can't resolve the enabledPlugins entries.
	require.Equal(t, "acme-corp-speakeasy", result.Marketplaces[0].Name)

	// Observability must be present even with zero assignments.
	require.Len(t, result.Plugins, 1)
	require.Equal(t, "acme-corp-observability", result.Plugins[0].Slug)
	require.Equal(t, "acme-corp-speakeasy", result.Plugins[0].MarketplaceName)
}

func TestBuildAgentPluginsView_ObservabilityPlusAssignments(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 5, 29, 12, 0, 0, 0, time.UTC)
	base := marketplaceRow("acme", "Acme Corp", "default", true, "tokA", now)
	rows := []repo.GetAgentPluginSetRow{
		withPlugin(base, "engineering-tools", now),
		withPlugin(base, "sales-tools", now),
	}

	result := build(t, rows, nil)

	require.Len(t, result.Marketplaces, 1)

	slugs := make([]string, 0, len(result.Plugins))
	for _, p := range result.Plugins {
		require.Equal(t, "acme-corp-speakeasy", p.MarketplaceName)
		slugs = append(slugs, p.Slug)
	}
	// Observability first (emitted with the marketplace), then the assigned ones.
	require.Equal(t, []string{"acme-corp-observability", "engineering-tools", "sales-tools"}, slugs)
}

func TestBuildAgentPluginsView_MultipleProjectsYieldDistinctMarketplaces(t *testing.T) {
	t.Parallel()

	// Names are project-scoped: the default project keeps the bare org name, the
	// non-default project is suffixed by its slug. So two published projects in
	// the same org surface as two distinct marketplaces, each with its own token.
	now := time.Date(2026, 5, 29, 12, 0, 0, 0, time.UTC)
	rows := []repo.GetAgentPluginSetRow{
		marketplaceRow("acme", "Acme Corp", "default", true, "tokA", now),
		marketplaceRow("acme", "Acme Corp", "sales", false, "tokB", now),
	}

	result := build(t, rows, nil)

	require.Len(t, result.Marketplaces, 2, "distinct project-scoped names do not collapse")
	byName := map[string]string{}
	for _, m := range result.Marketplaces {
		byName[m.Name] = m.URL
	}
	require.Equal(t, "https://app.getgram.ai/marketplace/tokA.git", byName["acme-corp-speakeasy"], "default project keeps the bare org name")
	require.Equal(t, "https://app.getgram.ai/marketplace/tokB.git", byName["acme-corp-sales-speakeasy"], "non-default project is scoped by slug")

	// Each marketplace gets its own observability plugin, attached to that
	// marketplace's name — not just the right count of plugins.
	obsByMarketplace := map[string]int{}
	for _, p := range result.Plugins {
		require.Equal(t, "acme-corp-observability", p.Slug)
		obsByMarketplace[p.MarketplaceName]++
	}
	require.Equal(t, map[string]int{
		"acme-corp-speakeasy":       1,
		"acme-corp-sales-speakeasy": 1,
	}, obsByMarketplace, "observability must be emitted once per marketplace, against the correct marketplace name")
}

func TestBuildAgentPluginsView_CollapsedProjectPluginsDropped(t *testing.T) {
	t.Parallel()

	// Two projects collide on a name (here both default-flagged, standing in for
	// two equal overrides). The losing project's marketplace isn't served, so its
	// assigned plugins must NOT be emitted — they'd reference the winner's repo,
	// which doesn't contain them.
	now := time.Date(2026, 5, 29, 12, 0, 0, 0, time.UTC)
	winner := marketplaceRow("acme", "Acme Corp", "default", true, "tokA", now)
	loser := marketplaceRow("acme", "Acme Corp", "other", true, "tokB", now)
	rows := []repo.GetAgentPluginSetRow{
		withPlugin(winner, "winner-plugin", now),
		withPlugin(loser, "loser-plugin", now),
	}

	result := build(t, rows, nil)

	require.Len(t, result.Marketplaces, 1)
	slugs := make([]string, 0, len(result.Plugins))
	for _, p := range result.Plugins {
		require.Equal(t, "acme-corp-speakeasy", p.MarketplaceName)
		slugs = append(slugs, p.Slug)
	}
	require.ElementsMatch(t, []string{"acme-corp-observability", "winner-plugin"}, slugs,
		"the collapsed project's plugin must be dropped, not attached to the winner's marketplace")
	require.NotContains(t, slugs, "loser-plugin")
}

func TestBuildAgentPluginsView_SameNameRowsCollapseToDefault(t *testing.T) {
	t.Parallel()

	// Rows that resolve to the SAME name (here, two rows flagged default — the
	// degenerate case, or two equal overrides) still collapse: a marketplace.json
	// name can't appear twice on the device. The first row (lowest pr.id, ordered
	// by the query) wins, so its token is the one kept.
	now := time.Date(2026, 5, 29, 12, 0, 0, 0, time.UTC)
	rows := []repo.GetAgentPluginSetRow{
		marketplaceRow("acme", "Acme Corp", "default", true, "tokA", now),
		marketplaceRow("acme", "Acme Corp", "other", true, "tokB", now),
	}

	result := build(t, rows, nil)

	require.Len(t, result.Marketplaces, 1, "same-named rows collapse to one")
	require.Equal(t, "acme-corp-speakeasy", result.Marketplaces[0].Name)
	require.Equal(t, "https://app.getgram.ai/marketplace/tokA.git", result.Marketplaces[0].URL, "first row's token wins")
}

func TestBuildAgentPluginsView_OmitsObservabilityWhenDisabled(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 5, 29, 12, 0, 0, 0, time.UTC)
	row := marketplaceRow("acme", "Acme Corp", "default", true, "tokA", now)
	row.ObservabilityEnabled = false
	rows := []repo.GetAgentPluginSetRow{
		withPlugin(row, "engineering-tools", now),
	}

	result := build(t, rows, nil)

	require.Len(t, result.Marketplaces, 1)
	slugs := make([]string, 0, len(result.Plugins))
	for _, p := range result.Plugins {
		slugs = append(slugs, p.Slug)
	}
	require.Equal(t, []string{"engineering-tools"}, slugs,
		"a disabled observability plugin must not be synthesized for the device agent")
	require.NotContains(t, slugs, "acme-corp-observability")
}

// A project's published marketplace name is frozen: the org was renamed and the
// project became non-default since it published, both of which move the
// computed name, but the view must keep emitting the name the repo carries.
func TestBuildAgentPluginsView_EmitsFrozenPublishedName(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 5, 29, 12, 0, 0, 0, time.UTC)
	snapshot, err := naming.WithPublishedMarketplaceName([]byte(`{"marketplace_name":"acme-speakeasy","org_name":"Acme"}`), "acme-speakeasy")
	require.NoError(t, err)
	row := marketplaceRow("acme", "Renamed Corp", "tools", false, "tokA", now)
	row.PublishedHooksConfig = snapshot

	result := build(t, []repo.GetAgentPluginSetRow{row}, nil)

	require.Len(t, result.Marketplaces, 1)
	require.Equal(t, "acme-speakeasy", result.Marketplaces[0].Name)
	require.Equal(t, "acme-speakeasy", result.Plugins[0].MarketplaceName)
	// The observability slug follows the org name the hooks were published under.
	require.Equal(t, "acme-observability", result.Plugins[0].Slug)
}

func TestBuildAgentPluginsView_OverrideWinsOverPublishedName(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 5, 29, 12, 0, 0, 0, time.UTC)
	snapshot, err := naming.WithPublishedMarketplaceName(nil, "acme-speakeasy")
	require.NoError(t, err)
	row := marketplaceRow("acme", "Acme", "default", true, "tokA", now)
	row.PublishedHooksConfig = snapshot
	row.MarketplaceNameOverride = pgtype.Text{String: "team-tools", Valid: true}

	result := build(t, []repo.GetAgentPluginSetRow{row}, nil)

	require.Len(t, result.Marketplaces, 1)
	require.Equal(t, "team-tools", result.Marketplaces[0].Name)
}

func TestBuildAgentPluginsView_EmptyRows(t *testing.T) {
	t.Parallel()

	result := build(t, nil, map[uuid.UUID][]*gen.AgentPluginServer{})

	require.Empty(t, result.Marketplaces)
	require.Empty(t, result.Plugins)
	require.Equal(t, "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855", result.Etag)
}

func TestBuildAgentPluginsView_SkipsRowsWithMissingMarketplaceToken(t *testing.T) {
	t.Parallel()

	now := time.Now()
	row := marketplaceRow("acme", "Acme Corp", "default", true, "", now)
	row.MarketplaceTokenHash = pgtype.Text{Valid: false}

	result := build(t, []repo.GetAgentPluginSetRow{row}, nil)

	require.Empty(t, result.Marketplaces)
	require.Empty(t, result.Plugins)
}

func TestAttachAgentPrincipal_ETagTracksPrincipal(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 5, 29, 12, 0, 0, 0, time.UTC)
	rows := []repo.GetAgentPluginSetRow{marketplaceRow("acme", "Acme Corp", "default", true, "tokA", now)}
	human := build(t, rows, nil)
	humanEtag := human.Etag

	attach := func(name string) string {
		result := build(t, rows, nil)
		mv.AttachAgentPrincipal(result, &gen.AgentPollingPrincipal{Urn: "agent:11111111-1111-1111-1111-111111111111", DisplayName: name})
		return result.Etag
	}
	original := attach("CI agent")

	require.Equal(t, humanEtag, build(t, rows, nil).Etag, "human ETag is unaffected")
	require.NotEqual(t, humanEtag, original, "agent ETag covers the principal")
	require.Equal(t, original, attach("CI agent"), "stable for the same principal")
	require.NotEqual(t, original, attach("Renamed agent"), "a rename changes the ETag")
}

func TestBuildAgentPluginsView_ETagIgnoresRowsThatDoNotRender(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 5, 29, 12, 0, 0, 0, time.UTC)
	base := []repo.GetAgentPluginSetRow{
		marketplaceRow("acme", "Acme Corp", "default", true, "tokA", now),
	}

	skipped := marketplaceRow("acme", "Acme Corp", "empty-token", false, "", now.Add(time.Hour))
	skipped.MarketplaceTokenHash = pgtype.Text{Valid: false}

	// Resolves to the same name as base (also default), so it collapses rather
	// than rendering a second marketplace — the case this test pins.
	collapsed := marketplaceRow("acme", "Acme Corp", "other", true, "tokB", now.Add(2*time.Hour))

	baseResult := build(t, base, nil)
	withSkipped := build(t, append(append([]repo.GetAgentPluginSetRow{}, base...), skipped), nil)
	withCollapsed := build(t, append(append([]repo.GetAgentPluginSetRow{}, base...), collapsed), nil)

	require.Equal(t, baseResult.Etag, withSkipped.Etag, "skipped rows should not affect the sync token")
	require.Equal(t, baseResult.Etag, withCollapsed.Etag, "collapsed marketplace rows should not affect the sync token")
	require.Equal(t, baseResult.Marketplaces, withCollapsed.Marketplaces)
	require.Equal(t, baseResult.Plugins, withCollapsed.Plugins)
}

func TestBuildAgentPluginsView_ETagStableAndSensitive(t *testing.T) {
	t.Parallel()

	t0 := time.Date(2026, 5, 29, 12, 0, 0, 0, time.UTC)
	rowsAt := func(ts time.Time) []repo.GetAgentPluginSetRow {
		return []repo.GetAgentPluginSetRow{withPlugin(marketplaceRow("acme", "Acme Corp", "default", true, "tokA", ts), "eng", ts)}
	}

	a := build(t, rowsAt(t0), nil).Etag
	b := build(t, rowsAt(t0), nil).Etag
	require.Equal(t, a, b, "stable for identical input")

	c := build(t, rowsAt(t0.Add(time.Second)), nil).Etag
	require.NotEqual(t, a, c, "changes when a timestamp changes")

	prod := buildWithURL(t, rowsAt(t0), func(tok string) string { return "https://prod/" + tok }, nil).Etag
	staging := buildWithURL(t, rowsAt(t0), func(tok string) string { return "https://staging/" + tok }, nil).Etag
	require.Equal(t, prod, staging, "ETag ignores the deployment-config marketplace URL")
}

func TestBuildAgentPluginsView_UnavailableServersLeaveListsOff(t *testing.T) {
	t.Parallel()
	now := time.Now()
	row := withPlugin(marketplaceRow("acme", "Acme", "default", true, "tok", now), "engineering", now)

	unavailable := build(t, []repo.GetAgentPluginSetRow{row}, nil)
	empty := build(t, []repo.GetAgentPluginSetRow{row}, map[uuid.UUID][]*gen.AgentPluginServer{})

	require.Len(t, unavailable.Plugins, 2)
	require.Len(t, empty.Plugins, 2)
	require.Nil(t, unavailable.Plugins[1].Servers, "unreadable lists are left off, not reported as empty")
	require.NotNil(t, empty.Plugins[1].Servers)
	require.Empty(t, empty.Plugins[1].Servers)
	require.NotEqual(t, unavailable.Etag, empty.Etag,
		"an agent that polled while lists were unreadable must see a change once they recover")
}

func TestBuildAgentPluginsView_ETagTracksServers(t *testing.T) {
	t.Parallel()
	now := time.Now()
	row := withPlugin(marketplaceRow("acme", "Acme", "default", true, "tok", now), "engineering", now)
	rows := []repo.GetAgentPluginSetRow{row}
	with := func(servers ...*gen.AgentPluginServer) string {
		return build(t, rows, map[uuid.UUID][]*gen.AgentPluginServer{row.PluginID.UUID: servers}).Etag
	}

	unlinked := with(&gen.AgentPluginServer{ID: nil, Name: "Linear", DashboardURL: nil})
	require.Equal(t, unlinked, with(&gen.AgentPluginServer{ID: nil, Name: "Linear", DashboardURL: nil}))
	require.NotEqual(t, unlinked, with(&gen.AgentPluginServer{ID: nil, Name: "Linear", DashboardURL: new("https://dashboard.example/linear")}),
		"gaining a dashboard link changes the ETag")
	require.NotEqual(t, unlinked, with(&gen.AgentPluginServer{ID: nil, Name: "GitHub", DashboardURL: nil}),
		"a renamed server changes the ETag")
	require.NotEqual(t, unlinked, with(&gen.AgentPluginServer{ID: new("srv-1"), Name: "Linear", DashboardURL: nil}),
		"gaining a server id changes the ETag, so cached agents pick it up")
}

// ObservabilityPluginRow must pick the same row BuildAgentPluginsView delivers
// observability for, or the Claude upload would hand out a plugin devices
// never receive (DNO-1461).
func TestObservabilityPluginRow_MirrorsViewCollapse(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 5, 29, 12, 0, 0, 0, time.UTC)

	t.Run("same-named later row does not stand in for a disabled owner", func(t *testing.T) {
		t.Parallel()
		owner := marketplaceRow("acme", "Acme Corp", "default", true, "tokA", now)
		owner.ObservabilityEnabled = false
		rows := []repo.GetAgentPluginSetRow{owner, marketplaceRow("acme", "Acme Corp", "other", true, "tokB", now)}

		require.Nil(t, mv.ObservabilityPluginRow(rows))
		for _, p := range build(t, rows, nil).Plugins {
			require.NotEqual(t, "acme-corp-observability", p.Slug, "view agrees: no observability plugin")
		}
	})

	t.Run("distinct-named later row is used", func(t *testing.T) {
		t.Parallel()
		first := marketplaceRow("acme", "Acme Corp", "default", true, "tokA", now)
		first.ObservabilityEnabled = false
		second := marketplaceRow("acme", "Acme Corp", "platform", false, "tokB", now)
		rows := []repo.GetAgentPluginSetRow{first, second}

		got := mv.ObservabilityPluginRow(rows)
		require.NotNil(t, got)
		require.Equal(t, second.ProjectID, got.ProjectID)
	})

	t.Run("unpublished rows are skipped", func(t *testing.T) {
		t.Parallel()
		unpublished := marketplaceRow("acme", "Acme Corp", "default", true, "", now)
		require.Nil(t, mv.ObservabilityPluginRow([]repo.GetAgentPluginSetRow{unpublished}))
	})
}

func TestBuildAgentPluginsView_TokenThatDoesNotOpenFailsTheView(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 5, 29, 12, 0, 0, 0, time.UTC)
	rows := []repo.GetAgentPluginSetRow{marketplaceRow("acme", "Acme Corp", "default", true, "tokA", now)}
	keyRevoked := errors.New("key revoked")

	result, err := mv.BuildAgentPluginsView(rows, func(repo.GetAgentPluginSetRow) (string, error) {
		return "", keyRevoked
	}, testMarketplaceURL, nil)

	require.ErrorIs(t, err, keyRevoked, "a device removes a marketplace a successful poll omits, so the poll fails instead")
	require.Nil(t, result)
}

func TestBuildAgentPluginsView_OpensOnlyServedMarketplaces(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 5, 29, 12, 0, 0, 0, time.UTC)
	winner := marketplaceRow("acme", "Acme Corp", "default", true, "tokA", now)
	collapsed := marketplaceRow("acme", "Acme Corp", "other", true, "tokB", now)

	result, err := mv.BuildAgentPluginsView([]repo.GetAgentPluginSetRow{winner, collapsed}, func(row repo.GetAgentPluginSetRow) (string, error) {
		if row.ProjectID == collapsed.ProjectID {
			return "", errors.New("a collapsed marketplace is not served, so its token is never opened")
		}
		return openTestToken(row)
	}, testMarketplaceURL, nil)

	require.NoError(t, err)
	require.Len(t, result.Marketplaces, 1)
}

func TestBuildAgentPluginsView_ServesAPlaintextTokenAndKeepsItsETagOnceHashed(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 5, 29, 12, 0, 0, 0, time.UTC)
	hashed := marketplaceRow("acme", "Acme Corp", "default", true, "tokA", now)
	legacy := hashed
	legacy.MarketplaceTokenHash = pgtype.Text{Valid: false}
	legacy.MarketplaceToken = pgtype.Text{String: "tokA", Valid: true}

	before := build(t, []repo.GetAgentPluginSetRow{legacy}, nil)
	after := build(t, []repo.GetAgentPluginSetRow{hashed}, nil)

	require.Len(t, before.Marketplaces, 1, "a connection the backfill has not moved is still served")
	require.Equal(t, before.Marketplaces, after.Marketplaces)
	require.Equal(t, before.Etag, after.Etag, "moving a token out of the plaintext column must not make every device re-sync")
}

// Publication evidence is internal: recording a historical provider subset must
// not withdraw an existing shared policy entry or change its wire contract.
func TestBuildAgentPluginsViewHistoricalEvidencePreservesPolicy(t *testing.T) {
	t.Parallel()
	row := marketplaceRow("example", "Example", "default", true, "test-token", time.Now())
	row.PublishedHooksConfig = []byte(`{"org_name":"Historical Example"}`)
	before := build(t, []repo.GetAgentPluginSetRow{row}, nil)
	require.Len(t, before.Plugins, 1)
	row.PublishedHooksConfig = []byte(`{"org_name":"Historical Example","hooks_published_platforms":["claude","cursor","codex"]}`)
	after := build(t, []repo.GetAgentPluginSetRow{row}, nil)
	require.Equal(t, before, after, "proof of existing artifacts must not uninstall managed hooks")
	require.NotNil(t, mv.ObservabilityPluginRow([]repo.GetAgentPluginSetRow{row}))
	_, scoped := reflect.TypeFor[gen.AgentPlugin]().FieldByName("Platforms")
	require.False(t, scoped, "no unsupported device-agent protocol extension")
}

func TestObservabilityPluginRowLegacyPolicyDoesNotAuthorizeDownload(t *testing.T) {
	t.Parallel()
	row := marketplaceRow("example", "Example", "default", true, "token", time.Now())
	row.ObservabilityDownloadEnabled = false
	result := build(t, []repo.GetAgentPluginSetRow{row}, nil)
	require.Len(t, result.Plugins, 1, "unmarked historical policy retains its shared entry")
	require.Nil(t, mv.ObservabilityPluginRow([]repo.GetAgentPluginSetRow{row}), "policy default is not download evidence")
}

func TestObservabilityPluginVerificationRowKeepsFirstMarketplace(t *testing.T) {
	t.Parallel()
	first := marketplaceRow("example", "Example", "default", true, "token-a", time.Now())
	first.ObservabilityDownloadEnabled = false
	second := marketplaceRow("example", "Example", "other", false, "token-b", time.Now())
	rows := []repo.GetAgentPluginSetRow{first, second}
	candidate := mv.ObservabilityPluginVerificationRow(rows)
	require.NotNil(t, candidate)
	require.Equal(t, first.ProjectID, candidate.ProjectID, "verify the ambiguous first choice, not a later proven choice")
	first.ObservabilityEnabled = false
	second.IsDefaultProject = true // Same marketplace name: a disabled owner still wins.
	require.Nil(t, mv.ObservabilityPluginVerificationRow([]repo.GetAgentPluginSetRow{first, second}))
	first.ObservabilityEnabled = true
	first.PublishedHooksConfig = []byte(`{"hooks_published_platforms":["cursor","codex"]}`)
	require.Nil(t, mv.ObservabilityPluginVerificationRow([]repo.GetAgentPluginSetRow{first}), "known Claude absence does not trigger proof I/O")
}

func TestObservabilityPluginVerificationRowsPreservesEligibility(t *testing.T) {
	t.Parallel()
	now := time.Now()
	first := marketplaceRow("example", "Example", "default", true, "token-a", now)
	first.ObservabilityDownloadEnabled = false
	collision := marketplaceRow("example", "Example", "collision", true, "token-b", now)
	later := marketplaceRow("example", "Example", "later", false, "token-c", now)
	later.ObservabilityDownloadEnabled = false
	absent := marketplaceRow("example", "Example", "absent", false, "token-d", now)
	absent.PublishedHooksConfig = []byte(`{"hooks_published_platforms":["cursor"]}`)
	disabled := marketplaceRow("example", "Example", "disabled", false, "token-e", now)
	disabled.ObservabilityEnabled = false
	unpublished := marketplaceRow("example", "Example", "unpublished", false, "", now)
	got := mv.ObservabilityPluginVerificationRows([]repo.GetAgentPluginSetRow{first, collision, later, absent, disabled, unpublished})
	require.Equal(t, []repo.GetAgentPluginSetRow{first, later}, got)
	first.ObservabilityEnabled = false
	got = mv.ObservabilityPluginVerificationRows([]repo.GetAgentPluginSetRow{first, collision, later})
	require.Equal(t, []repo.GetAgentPluginSetRow{later}, got, "disabled collision owner cannot expose a later same-named project")
}
