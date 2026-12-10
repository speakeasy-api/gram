package admin

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/admin"
	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/hooksrollout"
	"github.com/speakeasy-api/gram/server/internal/mcpservers/upstreamclients/selectionbackfill"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/plugins"
	pluginsrepo "github.com/speakeasy-api/gram/server/internal/plugins/repo"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	ghclient "github.com/speakeasy-api/gram/server/internal/thirdparty/github"
)

const testPluginRepositoryInstallation = int64(345)

type migrationGitHubRepository struct {
	installationID int64
	repositoryID   int64
	owner          string
	name           string
}

type migrationGitHub struct {
	verified []migrationGitHubRepository
	created  []migrationGitHubRepository
	verify   func(migrationGitHubRepository) error
	create   func(migrationGitHubRepository) error
}

func (g *migrationGitHub) ForRepository(_ context.Context, installationID, repositoryID int64, owner, name string) (plugins.GitHubRepository, error) {
	repository := migrationGitHubRepository{installationID, repositoryID, owner, name}
	g.verified = append(g.verified, repository)
	return nil, g.verify(repository)
}

// Each create returns a distinct ID, starting at 777.
func (g *migrationGitHub) CreatePrivateRepository(_ context.Context, installationID int64, owner, name string) (int64, error) {
	id := int64(777 + len(g.created))
	repository := migrationGitHubRepository{installationID, id, owner, name}
	g.created = append(g.created, repository)
	if g.create != nil {
		if err := g.create(repository); err != nil {
			return 0, err
		}
	}
	return id, nil
}

// pluginRepositoryOrg is one enterprise organization with a single project.
type pluginRepositoryOrg struct {
	// id is the organization's id.
	id string

	// projectID is the organization's only project.
	projectID uuid.UUID
}

func newPluginRepositoryOrg(t *testing.T, ctx context.Context, db *pgxpool.Pool, name string) *pluginRepositoryOrg {
	t.Helper()
	o := &pluginRepositoryOrg{id: "org_" + uuid.NewString(), projectID: uuid.New()}
	seedOrg(t, ctx, db, orgFixture{id: o.id, name: name, slug: name, accountType: "enterprise"})
	require.NoError(t, selectionbackfill.New(db).SeedProjectFixture(ctx, selectionbackfill.SeedProjectFixtureParams{ID: o.projectID, Slug: "p-" + o.projectID.String()[:8], OrganizationID: o.id}))
	return o
}

func seedPluginRepositoryMigration(t *testing.T, ctx context.Context, db *pgxpool.Pool, slug string) *pluginRepositoryOrg {
	t.Helper()
	org := newPluginRepositoryOrg(t, ctx, db, slug)
	_, err := db.Exec(ctx, //nolint:glint // notestingrawsql: seed legacy encrypted values and snapshots without invoking the new publish path.
		`INSERT INTO plugin_github_connections
		(project_id, organization_id, installation_id, repo_owner, repo_name, marketplace_token_hash, marketplace_token_encrypted,
		 marketplace_token_org_encrypted, published_fingerprint, published_mcp_fingerprints, published_hooks_version, published_hooks_config)
		VALUES ($1, $2, $3, 'publisher', $4, $4, 'sealed-token', 'org-sealed-token', 'legacy', '{"__shared__":"old"}', 'old',
		 '{"published_marketplace_name":"stable-name","server_url":"https://old.example.test"}')`,
		org.projectID, org.id, testPluginRepositoryInstallation, slug)
	require.NoError(t, err)
	return org
}

// clearPluginRepositoryHooks pins the organization to the current hooks
// version, which staff replacement requires.
func clearPluginRepositoryHooks(t *testing.T, ctx context.Context, db *pgxpool.Pool, organizationID string) {
	t.Helper()
	current, err := plugins.CurrentHooksGeneratorVersion()
	require.NoError(t, err)
	require.NoError(t, hooksrollout.NewStore(db).SetOrganizationOverride(ctx, organizationID, current, platformCredentialStaffEmail))
}

type pluginRepositoryConnectionState struct {
	installationID int64
	owner, name    string
	tokenHash      string
	published      bool
}

func readPluginRepositoryConnection(t *testing.T, ctx context.Context, db *pgxpool.Pool, projectID uuid.UUID) pluginRepositoryConnectionState {
	t.Helper()
	var state pluginRepositoryConnectionState
	err := db.QueryRow(ctx, //nolint:glint // notestingrawsql: inspect the stored location, token hash and publication state together.
		`SELECT installation_id, repo_owner, repo_name, marketplace_token_hash, published_fingerprint IS NOT NULL
		FROM plugin_github_connections WHERE project_id = $1`, projectID).Scan(&state.installationID, &state.owner, &state.name, &state.tokenHash, &state.published)
	require.NoError(t, err)
	return state
}

func countPluginRepositoryAudit(t *testing.T, ctx context.Context, db *pgxpool.Pool, projectID uuid.UUID, action audit.Action, condition string, args ...any) int {
	t.Helper()
	var count int
	err := db.QueryRow(ctx, //nolint:glint // notestingrawsql: assert internal audit events and their metadata, which current list queries redact.
		`SELECT count(*) FROM audit_logs WHERE project_id = $1 AND action = $2 AND is_internal AND `+condition,
		append([]any{projectID, string(action)}, args...)...).Scan(&count)
	require.NoError(t, err)
	return count
}

func requirePluginRepositoryError(t *testing.T, err error, code oops.Code) {
	t.Helper()
	var shareable *oops.ShareableError
	require.ErrorAs(t, err, &shareable)
	require.Equal(t, code, shareable.Code)
}

func TestPluginRepositoryMigrationApply(t *testing.T) {
	t.Parallel()
	ctx, svc, db := newTestAdminService(t)
	staff := withPlatformCredentialStaff(ctx)
	seedPlatformCredentialStaff(t, db, platformCredentialStaffEmail, true)
	first := seedPluginRepositoryMigration(t, ctx, db, "plugin-apply-first")
	second := seedPluginRepositoryMigration(t, ctx, db, "plugin-apply-second")
	third := seedPluginRepositoryMigration(t, ctx, db, "plugin-apply-third")
	github := &migrationGitHub{verify: func(repo migrationGitHubRepository) error {
		switch repo.repositoryID {
		case 12:
			return ghclient.ErrRepositoryConflict
		case 13:
			return errors.New("GitHub unavailable")
		default:
			return nil
		}
	}}
	svc.SetPluginRepositoryGitHub(&plugins.GitHubConfig{Client: github, Org: "Publisher", InstallationID: testPluginRepositoryInstallation})
	entry := func(org *pluginRepositoryOrg, id string) *gen.AdminPluginRepositoryMigrationEntry {
		return &gen.AdminPluginRepositoryMigrationEntry{ProjectID: org.projectID.String(), RepositoryID: id, Evidence: "historical record reference"}
	}
	apply := func(dryRun bool, entries ...*gen.AdminPluginRepositoryMigrationEntry) []string {
		t.Helper()
		result, err := svc.ApplyPluginRepositoryMigrations(staff, &gen.ApplyPluginRepositoryMigrationsPayload{DryRun: dryRun, Entries: entries})
		require.NoError(t, err)
		require.Len(t, result.Items, len(entries))
		statuses := make([]string, len(entries))
		for i, item := range result.Items {
			require.Equal(t, entries[i].ProjectID, item.ProjectID)
			statuses[i] = item.Status
		}
		return statuses
	}

	for _, entries := range [][]*gen.AdminPluginRepositoryMigrationEntry{
		{entry(first, "11"), {ProjectID: strings.ToUpper(first.projectID.String()), RepositoryID: "22", Evidence: "record"}},
		{entry(first, "11"), entry(second, "011")},
	} {
		for _, dryRun := range []bool{true, false} {
			_, err := svc.ApplyPluginRepositoryMigrations(staff, &gen.ApplyPluginRepositoryMigrationsPayload{DryRun: dryRun, Entries: entries})
			requirePluginRepositoryError(t, err, oops.CodeBadRequest)
		}
	}
	require.Empty(t, github.verified, "duplicate batches must fail before contacting GitHub or writing any binding")
	require.Equal(t, []string{"verified"}, apply(true, entry(first, "15000000000000001")))
	_, err := pluginsrepo.New(db).GetPluginRepositoryBinding(ctx, first.projectID)
	require.ErrorIs(t, err, pgx.ErrNoRows)
	require.Equal(t, []string{"bound", "conflict", "unavailable"}, apply(false, entry(first, "15000000000000001"), entry(second, "12"), entry(third, "13")))
	calls := len(github.verified)
	require.Equal(t, []string{"already_bound"}, apply(false, entry(first, "15000000000000001")))
	require.Equal(t, []string{"conflict", "conflict"}, apply(false, entry(first, "999"), entry(second, "15000000000000001")))
	require.Len(t, github.verified, calls, "known conflicts and retries do not call GitHub")
	require.Equal(t, migrationGitHubRepository{testPluginRepositoryInstallation, 15000000000000001, "publisher", "plugin-apply-first"}, github.verified[0])
	require.Empty(t, github.created)

	var count int
	err = db.QueryRow(ctx, //nolint:glint // notestingrawsql: assert internal audit events and their metadata, which current list queries redact.
		`SELECT count(*) FROM audit_logs WHERE project_id = $1 AND action = $2 AND is_internal
		AND actor_id = 'sub-operator' AND subject_type = 'plugin_repository' AND acting_surface = 'admin'
		AND metadata ->> 'evidence' = 'historical record reference'`, first.projectID, string(audit.ActionPluginRepositoryBind)).Scan(&count)
	require.NoError(t, err)
	require.Equal(t, 1, count)

	list, err := svc.ListPluginRepositoryMigrations(staff, &gen.ListPluginRepositoryMigrationsPayload{})
	require.NoError(t, err)
	require.Len(t, list.Items, 3)
	var prev string
	for _, row := range list.Items {
		require.Greater(t, row.ProjectID, prev)
		prev = row.ProjectID
		require.Equal(t, "p-"+row.ProjectID[:8], row.ProjectSlug)
		require.Equal(t, row.ProjectSlug, row.ProjectName)
		require.Equal(t, row.ProjectID == first.projectID.String(), row.Bound)
	}
	list, err = svc.ListPluginRepositoryMigrations(staff, &gen.ListPluginRepositoryMigrationsPayload{After: new(prev)})
	require.NoError(t, err)
	require.Empty(t, list.Items)

	// A hard delete removes the project without making its historical GitHub
	// repository ID eligible to be claimed by another project.
	_, err = db.Exec(ctx, "DELETE FROM projects WHERE id = $1", first.projectID) //nolint:glint // notestingrawsql: exercise the foreign key's hard-delete behavior; the project API soft-deletes.
	require.NoError(t, err)
	_, err = pluginsrepo.New(db).GetPluginRepositoryBinding(ctx, first.projectID)
	require.ErrorIs(t, err, pgx.ErrNoRows)
	require.Equal(t, []string{"conflict"}, apply(false, entry(second, "15000000000000001")))
	require.Len(t, github.verified, calls)
}

func TestPluginRepositoryMigrationPagination(t *testing.T) {
	t.Parallel()
	ctx, svc, db := newTestAdminService(t)
	staff := withPlatformCredentialStaff(ctx)
	org := newPluginRepositoryOrg(t, ctx, db, "plugin-repository-pages")
	const lastProjectID = "00000000-0000-0000-0000-000000000101"
	// Model a first publish that already created its binding but has not yet
	// persisted a connection, alongside older connections without a binding.
	_, err := db.Exec(ctx, //nolint:glint // notestingrawsql: seed a complete page of legacy rows with deterministic ordering.
		`WITH created AS (
		INSERT INTO projects (id, organization_id, name, slug)
		SELECT ('00000000-0000-0000-0000-' || lpad(n::text, 12, '0'))::uuid, $1, 'project-' || n, 'project-' || n
		FROM generate_series(1, 101) AS n
		RETURNING id, slug
	)
	INSERT INTO plugin_github_connections (project_id, organization_id, installation_id, repo_owner, repo_name)
	SELECT id, $1, $2, 'publisher', slug FROM created WHERE id <> $3`, org.id, testPluginRepositoryInstallation, lastProjectID)
	require.NoError(t, err)
	require.NoError(t, pluginsrepo.New(db).InsertPluginRepositoryBinding(ctx, pluginsrepo.InsertPluginRepositoryBindingParams{
		ProjectID: uuid.MustParse(lastProjectID), RepositoryID: 123, InstallationID: testPluginRepositoryInstallation,
		RepoOwner: "publisher", RepoName: "binding-only",
	}))
	first, err := svc.ListPluginRepositoryMigrations(staff, &gen.ListPluginRepositoryMigrationsPayload{})
	require.NoError(t, err)
	require.Len(t, first.Items, 100)
	require.NotNil(t, first.NextCursor)
	require.Equal(t, first.Items[99].ProjectID, *first.NextCursor)
	second, err := svc.ListPluginRepositoryMigrations(staff, &gen.ListPluginRepositoryMigrationsPayload{After: first.NextCursor})
	require.NoError(t, err)
	require.Equal(t, []*gen.AdminPluginRepositoryMigration{{ProjectID: lastProjectID, OrganizationID: org.id,
		ProjectName: "project-101", ProjectSlug: "project-101",
		RepoOwner: "publisher", RepoName: "binding-only", Bound: true, RepositoryID: new("123")}}, second.Items)
	require.Nil(t, second.NextCursor)

	t.Run("bounded search applies before pagination", func(t *testing.T) {
		t.Parallel()
		matches, err := svc.ListPluginRepositoryMigrations(staff, &gen.ListPluginRepositoryMigrationsPayload{Search: new("  PUBLISHER/PROJECT-  ")})
		require.NoError(t, err)
		require.Len(t, matches.Items, 8)
		require.Equal(t, "project-1", matches.Items[0].RepoName)
		require.NotNil(t, matches.NextCursor)
		require.Equal(t, matches.Items[7].ProjectID, *matches.NextCursor)

		for _, query := range []string{"PUBLISHER/BINDING-ONLY", "PROJECT-101", lastProjectID} {
			result, err := svc.ListPluginRepositoryMigrations(staff, &gen.ListPluginRepositoryMigrationsPayload{Search: &query})
			require.NoError(t, err)
			require.Equal(t, second.Items, result.Items)
			require.Nil(t, result.NextCursor)
		}
		result, err := svc.ListPluginRepositoryMigrations(staff, &gen.ListPluginRepositoryMigrationsPayload{ProjectID: new(lastProjectID)})
		require.NoError(t, err)
		require.Equal(t, second.Items, result.Items)
		result, err = svc.ListPluginRepositoryMigrations(staff, &gen.ListPluginRepositoryMigrationsPayload{Search: new("project_101")})
		require.NoError(t, err)
		require.Empty(t, result.Items)
	})

	for _, search := range []string{"  ", "a", "a\x00", "a\xff", strings.Repeat("a", 129)} {
		_, err := svc.ListPluginRepositoryMigrations(staff, &gen.ListPluginRepositoryMigrationsPayload{Search: &search})
		requirePluginRepositoryError(t, err, oops.CodeBadRequest)
	}
}

func TestPluginRepositoryMigrationAuthorization(t *testing.T) {
	t.Parallel()
	ctx, svc, db := newTestAdminService(t)
	staff := withPlatformCredentialStaff(ctx)
	seedPlatformCredentialStaff(t, db, platformCredentialStaffEmail, false)
	org := seedPluginRepositoryMigration(t, ctx, db, "plugin-denied")

	_, err := svc.ListPluginRepositoryMigrations(ctx, &gen.ListPluginRepositoryMigrationsPayload{})
	requirePluginRepositoryError(t, err, oops.CodeUnauthorized)
	_, err = svc.ListPluginRepositoryMigrations(staff, &gen.ListPluginRepositoryMigrationsPayload{})
	require.NoError(t, err)
	searched, err := svc.ListPluginRepositoryMigrations(staff, &gen.ListPluginRepositoryMigrationsPayload{Search: new("plugin-denied")})
	require.NoError(t, err)
	require.Len(t, searched.Items, 1)
	require.Equal(t, org.projectID.String(), searched.Items[0].ProjectID)
	entries := []*gen.AdminPluginRepositoryMigrationEntry{{ProjectID: org.projectID.String(), RepositoryID: "123", Evidence: "evidence"}}
	preview, err := svc.ApplyPluginRepositoryMigrations(staff, &gen.ApplyPluginRepositoryMigrationsPayload{Entries: entries, DryRun: true})
	require.NoError(t, err)
	require.Equal(t, "unavailable", preview.Items[0].Status)
	_, err = svc.ApplyPluginRepositoryMigrations(staff, &gen.ApplyPluginRepositoryMigrationsPayload{Entries: make([]*gen.AdminPluginRepositoryMigrationEntry, 51), DryRun: true})
	requirePluginRepositoryError(t, err, oops.CodeBadRequest)
	_, err = svc.ApplyPluginRepositoryMigrations(staff, &gen.ApplyPluginRepositoryMigrationsPayload{Entries: entries})
	requirePluginRepositoryError(t, err, oops.CodeForbidden)
	_, err = svc.ReprovisionPluginRepository(staff, &gen.ReprovisionPluginRepositoryPayload{ProjectID: org.projectID.String(), Reason: "unresolved"})
	requirePluginRepositoryError(t, err, oops.CodeForbidden)
}

func TestPluginRepositoryMigrationGitHubBudget(t *testing.T) {
	t.Parallel()
	ctx, svc, db := newTestAdminService(t)
	staff := withPlatformCredentialStaff(ctx)
	seedPlatformCredentialStaff(t, db, platformCredentialStaffEmail, true)
	org := seedPluginRepositoryMigration(t, ctx, db, "plugin-github-budget")
	clearPluginRepositoryHooks(t, ctx, db, org.id)
	github := &migrationGitHub{verify: func(migrationGitHubRepository) error { return nil }}
	svc.SetPluginRepositoryGitHub(&plugins.GitHubConfig{Client: github, Org: "Publisher", InstallationID: testPluginRepositoryInstallation})

	budget, err := svc.pluginRepositoryGitHubLimit.AllowN(ctx, pluginRepositoryGitHubBudgetKey(testPluginRepositoryInstallation), pluginRepositoryMigrationBatchSize-1)
	require.NoError(t, err)
	require.True(t, budget.Allowed)

	entry := &gen.AdminPluginRepositoryMigrationEntry{ProjectID: org.projectID.String(), RepositoryID: "123", Evidence: "historical records"}
	preview := &gen.ApplyPluginRepositoryMigrationsPayload{DryRun: true, Entries: []*gen.AdminPluginRepositoryMigrationEntry{nil, entry}}
	result, err := svc.ApplyPluginRepositoryMigrations(staff, preview)
	require.NoError(t, err)
	require.Equal(t, "conflict", result.Items[0].Status)
	require.Equal(t, "verified", result.Items[1].Status)

	// The bucket is shared across sessions, and applies draw from it too.
	otherStaff := contextvalues.SetAdminAuthContext(ctx, &contextvalues.AdminAuthContext{SessionID: "other-session", OIDCSubject: "other-operator"})
	result, err = svc.ApplyPluginRepositoryMigrations(otherStaff, preview)
	require.NoError(t, err)
	require.Equal(t, "unavailable", result.Items[1].Status)
	require.Contains(t, result.Items[1].Message, "limit")
	result, err = svc.ApplyPluginRepositoryMigrations(staff, &gen.ApplyPluginRepositoryMigrationsPayload{Entries: []*gen.AdminPluginRepositoryMigrationEntry{entry}})
	require.NoError(t, err)
	require.Equal(t, "unavailable", result.Items[0].Status)
	_, err = svc.ReprovisionPluginRepository(staff, &gen.ReprovisionPluginRepositoryPayload{ProjectID: org.projectID.String(), Reason: "unresolved"})
	requirePluginRepositoryError(t, err, oops.CodeUnavailable)
	require.Len(t, github.verified, 1)
	require.Empty(t, github.created)
	_, err = pluginsrepo.New(db).GetPluginRepositoryBinding(ctx, org.projectID)
	require.ErrorIs(t, err, pgx.ErrNoRows)
}

func TestPluginRepositoryMigrationReprovision(t *testing.T) {
	t.Parallel()
	ctx, svc, db := newTestAdminService(t)
	staff := withPlatformCredentialStaff(ctx)
	seedPlatformCredentialStaff(t, db, platformCredentialStaffEmail, true)
	org := seedPluginRepositoryMigration(t, ctx, db, "plugin-recovery")
	publisherQueries := pluginsrepo.New(db)
	github := &migrationGitHub{verify: func(repository migrationGitHubRepository) error {
		require.Equal(t, int64(777), repository.repositoryID)
		require.Contains(t, repository.name, org.projectID.String())

		// A publish that reads the old location during recovery must see it
		// as unbound and return before any GitHub I/O or snapshot writes.
		oldDestination, err := publisherQueries.GetPluginPublishDestination(ctx, org.projectID)
		require.NoError(t, err)
		require.False(t, oldDestination.Bound)
		require.Equal(t, "plugin-recovery", oldDestination.PluginGithubConnection.RepoName)
		require.NotEmpty(t, oldDestination.PluginGithubConnection.PublishedMcpFingerprints)
		return nil
	}}
	svc.SetPluginRepositoryGitHub(&plugins.GitHubConfig{Client: github, Org: "Publisher", InstallationID: testPluginRepositoryInstallation})
	payload := &gen.ReprovisionPluginRepositoryPayload{ProjectID: org.projectID.String(), Reason: "historical identity unavailable"}

	// A new repository would receive the current hooks on its first publish,
	// so an organization held back by the rollout cannot be reprovisioned.
	_, err := svc.ReprovisionPluginRepository(staff, payload)
	requirePluginRepositoryError(t, err, oops.CodeFailedPrecondition)
	require.Empty(t, github.created)
	clearPluginRepositoryHooks(t, ctx, db, org.id)

	// Simulate another staff migration holding the per-project lock and committing a
	// binding while reprovision waits. Recovery must recheck before creation.
	locked := seedPluginRepositoryMigration(t, ctx, db, "plugin-recovery-locked")
	tx := testenv.BeginTx(t, ctx, db)
	require.NoError(t, pluginsrepo.New(tx).LockPluginRepositoryBinding(ctx, locked.projectID))
	pending := make(chan error, 1)
	go func() {
		_, err := svc.ReprovisionPluginRepository(staff, &gen.ReprovisionPluginRepositoryPayload{ProjectID: locked.projectID.String(), Reason: payload.Reason})
		pending <- err
	}()
	testenv.WaitForQueryBlockedBy(t, ctx, db, testenv.BackendPID(tx), "%pg_advisory_xact_lock%")
	require.NoError(t, pluginsrepo.New(tx).InsertPluginRepositoryBinding(ctx, pluginsrepo.InsertPluginRepositoryBindingParams{
		ProjectID: locked.projectID, RepositoryID: 778, InstallationID: testPluginRepositoryInstallation,
		RepoOwner: "publisher", RepoName: "plugin-recovery-locked",
	}))
	require.NoError(t, tx.Commit(ctx))
	requirePluginRepositoryError(t, <-pending, oops.CodeConflict)
	require.Empty(t, github.created)

	result, err := svc.ReprovisionPluginRepository(staff, payload)
	require.NoError(t, err)
	require.Equal(t, "publish_needed", result.Status)
	require.Len(t, github.created, 1)
	require.Equal(t, github.created, github.verified, "the replacement is the only repository contacted")
	created := github.created[0]
	require.Equal(t, "plugins-"+org.projectID.String()+"-recovery", created.name)
	binding, err := pluginsrepo.New(db).GetPluginRepositoryBinding(ctx, org.projectID)
	require.NoError(t, err)
	require.Equal(t, created.repositoryID, binding.RepositoryID)
	require.Equal(t, created.name, binding.RepoName)
	newDestination, err := publisherQueries.GetPluginPublishDestination(ctx, org.projectID)
	require.NoError(t, err)
	require.True(t, newDestination.Bound)
	require.Equal(t, created.name, newDestination.PluginGithubConnection.RepoName)
	require.Empty(t, newDestination.PluginGithubConnection.PublishedMcpFingerprints)

	var owner, name, tokenHash, tokenEncrypted, tokenOrgEncrypted, hooksSnapshot string
	var cleared bool
	err = db.QueryRow(ctx, //nolint:glint // notestingrawsql: inspect both stored encrypted variants and verify the recovery leaves them unchanged.
		`SELECT repo_owner, repo_name, marketplace_token_hash, marketplace_token_encrypted, marketplace_token_org_encrypted,
		published_hooks_config::text, published_fingerprint IS NULL AND published_mcp_fingerprints IS NULL AND published_hooks_version IS NULL
		FROM plugin_github_connections WHERE project_id = $1`, org.projectID).Scan(&owner, &name, &tokenHash, &tokenEncrypted, &tokenOrgEncrypted, &hooksSnapshot, &cleared)
	require.NoError(t, err)
	require.Equal(t, created.owner, owner)
	require.Equal(t, created.name, name)
	require.Equal(t, "plugin-recovery", tokenHash)
	require.Equal(t, "sealed-token", tokenEncrypted)
	require.Equal(t, "org-sealed-token", tokenOrgEncrypted)
	require.True(t, cleared)
	require.JSONEq(t, `{"published_marketplace_name":"stable-name"}`, hooksSnapshot)
	_, err = svc.ReprovisionPluginRepository(staff, payload)
	requirePluginRepositoryError(t, err, oops.CodeConflict)
	require.Len(t, github.created, 1)

	var count int
	err = db.QueryRow(ctx, //nolint:glint // notestingrawsql: assert internal audit events and their metadata, which current list queries redact.
		`SELECT count(*) FROM audit_logs WHERE project_id = $1 AND action = $2 AND is_internal AND metadata ->> 'evidence' = $3`, org.projectID, string(audit.ActionPluginRepositoryReprovision), payload.Reason).Scan(&count)
	require.NoError(t, err)
	require.Equal(t, 1, count)
}

func TestPluginRepositoryMigrationReprovisionRetry(t *testing.T) {
	t.Parallel()
	ctx, svc, db := newTestAdminService(t)
	staff := withPlatformCredentialStaff(ctx)
	seedPlatformCredentialStaff(t, db, platformCredentialStaffEmail, true)
	org := seedPluginRepositoryMigration(t, ctx, db, "plugin-recovery-retry")
	clearPluginRepositoryHooks(t, ctx, db, org.id)
	preferred := "plugins-" + org.projectID.String() + "-recovery"
	github := &migrationGitHub{
		// Model an ambiguous first attempt: GitHub created the repository at
		// the preferred name, but its identity was never confirmed.
		verify: func(repository migrationGitHubRepository) error {
			if repository.name == preferred {
				return errors.New("verification unavailable after create")
			}
			return nil
		},
	}
	github.create = func(repository migrationGitHubRepository) error {
		if len(github.created) > 1 && repository.name == preferred {
			return ghclient.ErrRepositoryNameTaken
		}
		return nil
	}
	svc.SetPluginRepositoryGitHub(&plugins.GitHubConfig{Client: github, Org: "Publisher", InstallationID: testPluginRepositoryInstallation})
	payload := &gen.ReprovisionPluginRepositoryPayload{ProjectID: org.projectID.String(), Reason: "historical identity unavailable"}

	_, err := svc.ReprovisionPluginRepository(staff, payload)
	requirePluginRepositoryError(t, err, oops.CodeUnavailable)
	_, err = pluginsrepo.New(db).GetPluginRepositoryBinding(ctx, org.projectID)
	require.ErrorIs(t, err, pgx.ErrNoRows)

	result, err := svc.ReprovisionPluginRepository(staff, payload)
	require.NoError(t, err)
	require.Equal(t, "publish_needed", result.Status)
	require.Len(t, github.created, 3)
	fresh := github.created[2]
	require.True(t, strings.HasPrefix(fresh.name, preferred+"-"), fresh.name)
	require.Equal(t, []migrationGitHubRepository{github.created[0], fresh}, github.verified, "a collision is not evidence of repository identity")
	binding, err := pluginsrepo.New(db).GetPluginRepositoryBinding(ctx, org.projectID)
	require.NoError(t, err)
	require.Equal(t, fresh.repositoryID, binding.RepositoryID)
	require.Equal(t, fresh.name, binding.RepoName)

	// Recovery gives up after a bounded number of fresh names.
	exhausted := seedPluginRepositoryMigration(t, ctx, db, "plugin-recovery-exhausted")
	clearPluginRepositoryHooks(t, ctx, db, exhausted.id)
	github.created, github.verified = nil, nil
	github.create = func(migrationGitHubRepository) error { return ghclient.ErrRepositoryNameTaken }
	_, err = svc.ReprovisionPluginRepository(staff, &gen.ReprovisionPluginRepositoryPayload{ProjectID: exhausted.projectID.String(), Reason: payload.Reason})
	requirePluginRepositoryError(t, err, oops.CodeConflict)
	require.Len(t, github.created, pluginRepositoryRecoveryNameAttempts)
	require.Empty(t, github.verified)
	_, err = pluginsrepo.New(db).GetPluginRepositoryBinding(ctx, exhausted.projectID)
	require.ErrorIs(t, err, pgx.ErrNoRows)
}

func TestPluginRepositoryMigrationReprovisionConfiguredDestination(t *testing.T) {
	t.Parallel()
	ctx, svc, db := newTestAdminService(t)
	staff := withPlatformCredentialStaff(ctx)
	seedPlatformCredentialStaff(t, db, platformCredentialStaffEmail, true)
	org := seedPluginRepositoryMigration(t, ctx, db, "plugin-recovery-drift")
	clearPluginRepositoryHooks(t, ctx, db, org.id)
	before := readPluginRepositoryConnection(t, ctx, db, org.projectID)
	payload := &gen.ReprovisionPluginRepositoryPayload{ProjectID: org.projectID.String(), Reason: "historical identity unavailable"}

	// Recovering an unbound project must not move it to the admin process's
	// installation or owner when they differ from the publisher's record.
	for _, config := range []plugins.GitHubConfig{
		{Org: "Publisher", InstallationID: testPluginRepositoryInstallation + 1},
		{Org: "Elsewhere", InstallationID: testPluginRepositoryInstallation},
	} {
		github := &migrationGitHub{verify: func(migrationGitHubRepository) error { return nil }}
		config.Client = github
		svc.SetPluginRepositoryGitHub(&config)
		_, err := svc.ReprovisionPluginRepository(staff, payload)
		requirePluginRepositoryError(t, err, oops.CodeConflict)
		require.Empty(t, github.created)
		require.Empty(t, github.verified)
	}
	require.Equal(t, before, readPluginRepositoryConnection(t, ctx, db, org.projectID))
	_, err := pluginsrepo.New(db).GetPluginRepositoryBinding(ctx, org.projectID)
	require.ErrorIs(t, err, pgx.ErrNoRows)
}

func TestPluginRepositoryMigrationReplace(t *testing.T) {
	t.Parallel()
	ctx, svc, db := newTestAdminService(t)
	staff := withPlatformCredentialStaff(ctx)
	seedPlatformCredentialStaff(t, db, platformCredentialStaffEmail, true)
	org := seedPluginRepositoryMigration(t, ctx, db, "plugin-replace")
	other := seedPluginRepositoryMigration(t, ctx, db, "plugin-replace-other")
	bindings := pluginsrepo.New(db)
	require.NoError(t, bindings.InsertPluginRepositoryBinding(ctx, pluginsrepo.InsertPluginRepositoryBindingParams{
		ProjectID: org.projectID, RepositoryID: 501, InstallationID: testPluginRepositoryInstallation,
		RepoOwner: "publisher", RepoName: "plugin-replace",
	}))
	var verifyErr error
	github := &migrationGitHub{verify: func(migrationGitHubRepository) error { return verifyErr }}
	// The GitHub App was reinstalled, so the configured installation changed.
	const reinstalled = testPluginRepositoryInstallation + 1
	svc.SetPluginRepositoryGitHub(&plugins.GitHubConfig{Client: github, Org: "Publisher", InstallationID: reinstalled})
	entry := func(repositoryID, replace string) *gen.AdminPluginRepositoryMigrationEntry {
		return &gen.AdminPluginRepositoryMigrationEntry{ProjectID: org.projectID.String(), RepositoryID: repositoryID, Evidence: "support ticket reference", ReplaceRepositoryID: &replace}
	}
	apply := func(dryRun bool, entry *gen.AdminPluginRepositoryMigrationEntry) string {
		t.Helper()
		result, err := svc.ApplyPluginRepositoryMigrations(staff, &gen.ApplyPluginRepositoryMigrationsPayload{DryRun: dryRun, Entries: []*gen.AdminPluginRepositoryMigrationEntry{entry}})
		require.NoError(t, err)
		require.Len(t, result.Items, 1)
		return result.Items[0].Status
	}

	list, err := svc.ListPluginRepositoryMigrations(staff, &gen.ListPluginRepositoryMigrationsPayload{ProjectID: new(org.projectID.String())})
	require.NoError(t, err)
	require.Equal(t, "501", *list.Items[0].RepositoryID)

	// Without an explicit replacement, a bound project cannot be redirected.
	require.Equal(t, "conflict", apply(false, &gen.AdminPluginRepositoryMigrationEntry{ProjectID: org.projectID.String(), RepositoryID: "502", Evidence: "record"}))
	require.Equal(t, "conflict", apply(false, &gen.AdminPluginRepositoryMigrationEntry{ProjectID: other.projectID.String(), RepositoryID: "1", Evidence: "record", RepositoryName: new("renamed")}))
	// A stale expectation of the current binding is refused before GitHub.
	require.Equal(t, "conflict", apply(false, entry("600", "999")))
	require.Empty(t, github.verified)

	// Same repository at a new installation and name keeps publication state.
	{
		renamed := entry("501", "501")
		renamed.RepositoryName = new("Plugin-Replace-Renamed")
		require.Equal(t, "verified", apply(true, renamed))
		require.Equal(t, migrationGitHubRepository{reinstalled, 501, "publisher", "plugin-replace-renamed"}, github.verified[0])
		require.Equal(t, "bound", apply(false, renamed))
		require.Equal(t, "already_bound", apply(false, renamed), "a retry after success is not a second replacement")

		binding, err := bindings.GetPluginRepositoryBinding(ctx, org.projectID)
		require.NoError(t, err)
		require.Equal(t, int64(501), binding.RepositoryID)
		require.Equal(t, reinstalled, binding.InstallationID)
		require.Equal(t, "plugin-replace-renamed", binding.RepoName)
		state := readPluginRepositoryConnection(t, ctx, db, org.projectID)
		require.Equal(t, pluginRepositoryConnectionState{reinstalled, "publisher", "plugin-replace-renamed", "plugin-replace", true}, state)
		destination, err := bindings.GetPluginPublishDestination(ctx, org.projectID)
		require.NoError(t, err)
		require.True(t, destination.Bound)
		require.Equal(t, 1, countPluginRepositoryAudit(t, ctx, db, org.projectID, audit.ActionPluginRepositoryReplace,
			`metadata -> 'previous' ->> 'installation_id' = $3 AND metadata ->> 'installation_id' = $4`, "345", "346"))
	}

	// Another repository requires hooks clearance and definitive verification.
	{
		calls := len(github.verified)
		require.Equal(t, "precondition_failed", apply(false, entry("600", "501")))
		require.Len(t, github.verified, calls, "the hooks gate is checked before GitHub")
		clearPluginRepositoryHooks(t, ctx, db, org.id)

		// A transient error never authorizes a rebind; a refusal is a conflict.
		verifyErr = errors.New("GitHub unavailable")
		require.Equal(t, "unavailable", apply(false, entry("600", "501")))
		verifyErr = fmt.Errorf("scoped token: %w", ghclient.ErrRepositoryNotAccessible)
		require.Equal(t, "conflict", apply(false, entry("600", "501")))
		binding, err := bindings.GetPluginRepositoryBinding(ctx, org.projectID)
		require.NoError(t, err)
		require.Equal(t, int64(501), binding.RepositoryID)
		verifyErr = nil

		require.Equal(t, "bound", apply(false, entry("600", "501")))
		binding, err = bindings.GetPluginRepositoryBinding(ctx, org.projectID)
		require.NoError(t, err)
		require.Equal(t, int64(600), binding.RepositoryID)
		require.Equal(t, "plugin-replace-renamed", binding.RepoName)
		state := readPluginRepositoryConnection(t, ctx, db, org.projectID)
		require.Equal(t, "plugin-replace", state.tokenHash)
		require.False(t, state.published, "a different repository starts from an empty publication state")

		// The retired binding keeps its repository ID reserved.
		var retired bool
		err = db.QueryRow(ctx, "SELECT project_id IS NULL FROM plugin_repository_bindings WHERE repository_id = 501").Scan(&retired) //nolint:glint // notestingrawsql: retired bindings have no project and no read query.
		require.NoError(t, err)
		require.True(t, retired)
		calls = len(github.verified)
		result, err := svc.ApplyPluginRepositoryMigrations(staff, &gen.ApplyPluginRepositoryMigrationsPayload{Entries: []*gen.AdminPluginRepositoryMigrationEntry{
			{ProjectID: other.projectID.String(), RepositoryID: "501", Evidence: "record"},
		}})
		require.NoError(t, err)
		require.Equal(t, "conflict", result.Items[0].Status)
		require.Len(t, github.verified, calls)
	}

	// Reprovision replaces only the expected binding.
	{
		_, err := svc.ReprovisionPluginRepository(staff, &gen.ReprovisionPluginRepositoryPayload{ProjectID: org.projectID.String(), Reason: "repository deleted", ReplaceRepositoryID: new("501")})
		requirePluginRepositoryError(t, err, oops.CodeConflict)
		_, err = svc.ReprovisionPluginRepository(staff, &gen.ReprovisionPluginRepositoryPayload{ProjectID: other.projectID.String(), Reason: "repository deleted", ReplaceRepositoryID: new("600")})
		requirePluginRepositoryError(t, err, oops.CodeConflict)
		require.Empty(t, github.created)

		result, err := svc.ReprovisionPluginRepository(staff, &gen.ReprovisionPluginRepositoryPayload{ProjectID: org.projectID.String(), Reason: "repository deleted", ReplaceRepositoryID: new("600")})
		require.NoError(t, err)
		require.Equal(t, "publish_needed", result.Status)
		require.Len(t, github.created, 1)
		created := github.created[0]
		binding, err := bindings.GetPluginRepositoryBinding(ctx, org.projectID)
		require.NoError(t, err)
		require.Equal(t, created.repositoryID, binding.RepositoryID)
		require.Equal(t, reinstalled, binding.InstallationID)
		state := readPluginRepositoryConnection(t, ctx, db, org.projectID)
		require.Equal(t, created.name, state.name)
		require.Equal(t, "plugin-replace", state.tokenHash, "the marketplace install token is preserved")
		require.Equal(t, 1, countPluginRepositoryAudit(t, ctx, db, org.projectID, audit.ActionPluginRepositoryReplace,
			`metadata -> 'previous' ->> 'repository_id' = $3 AND (metadata ->> 'provisioned')::boolean AND metadata ->> 'evidence' = $4`, "600", "repository deleted"))
	}
}

func TestPluginRepositoryMigrationIDs(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, value string }{
		{"empty", ""},
		{"zero", "0"},
		{"negative", "-1"},
		{"leading_plus", "+1"},
		{"fractional", "012.0"},
		{"leading_whitespace", " 1"},
		{"overflow", "9223372036854775808"},
	} {
		t.Run("repository/"+tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := parsePluginRepositoryID(tc.value)
			require.Error(t, err)
		})
	}
	id, err := parsePluginRepositoryID("9223372036854775807")
	require.NoError(t, err)
	require.Equal(t, int64(9223372036854775807), id)
	for _, tc := range []struct{ name, value string }{
		{"empty", ""},
		{"nil_uuid", uuid.Nil.String()},
		{"urn", "urn:uuid:" + uuid.NewString()},
		{"unhyphenated", strings.ReplaceAll(uuid.NewString(), "-", "")},
	} {
		t.Run("project/"+tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := parsePluginRepositoryProjectID(tc.value)
			require.Error(t, err)
		})
	}
}
