package plugins_test

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/plugins"
	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/audit/audittest"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/plugins"
	"github.com/speakeasy-api/gram/server/internal/plugins/repo"
	projectsrepo "github.com/speakeasy-api/gram/server/internal/projects/repo"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	ghclient "github.com/speakeasy-api/gram/server/internal/thirdparty/github"
)

func TestPublishRefusesUnverifiedRepositoryNames(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		errs []error
	}{
		{"other identity conflict", []error{plugins.ErrGitHubRepoConflict}},
		// The preferred and project-suffixed names, then three random names.
		{"every name taken", slices.Repeat([]error{ghclient.ErrRepositoryNameTaken}, 5)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			mock := &mockGitHubPublisher{createRepoErrors: tc.errs}
			ctx, ti := newTestPluginsServiceWithGitHub(t, mock)
			f := newAutoSyncFixtureFor(t, ctx, ti, mock)
			p, err := ti.service.CreatePlugin(ctx, &gen.CreatePluginPayload{Name: "Bound plugin"})
			require.NoError(t, err)
			f.addServer(t, ctx, p, "binding-server", "Test Server", 0)
			_, err = ti.service.PublishPlugins(ctx, &gen.PublishPluginsPayload{GithubUsernames: []string{"test-user"}})
			require.ErrorIs(t, err, plugins.ErrGitHubRepoConflict)
			require.Len(t, mock.createRepoNames, len(tc.errs))
			require.Empty(t, mock.scopedRepoName)
			require.False(t, mock.pushFilesCalled)
			require.False(t, mock.addCollaboratorCalled)
			require.False(t, mock.getRepoFilesCalled)
			_, err = repo.New(ti.conn).GetPluginRepositoryBinding(ctx, f.projectID)
			require.ErrorIs(t, err, pgx.ErrNoRows)
		})
	}
}

func TestPublishFirstProvisioningReusesConcurrentBinding(t *testing.T) {
	t.Parallel()
	pushErr := errors.New("stop after checking the selected repository")
	mock := &mockGitHubPublisher{pushFilesErr: pushErr}
	ctx, ti := newTestPluginsServiceWithGitHub(t, mock)
	f := newAutoSyncFixtureFor(t, ctx, ti, mock)
	plugin, err := ti.service.CreatePlugin(ctx, &gen.CreatePluginPayload{Name: "Bound plugin"})
	require.NoError(t, err)
	f.addServer(t, ctx, plugin, "binding-server", "Test Server", 0)

	tx := testenv.BeginTx(t, ctx, ti.conn)
	q := repo.New(tx)
	require.NoError(t, q.LockPluginRepositoryBinding(ctx, f.projectID))
	done := make(chan error, 1)
	go func() {
		_, err := ti.service.PublishPlugins(ctx, &gen.PublishPluginsPayload{})
		done <- err
	}()
	select {
	case err := <-done:
		t.Fatalf("publishing must wait for the staff migration lock; returned %v", err)
	case <-time.After(250 * time.Millisecond):
	}

	require.NoError(t, q.InsertPluginRepositoryBinding(ctx, repo.InsertPluginRepositoryBindingParams{
		ProjectID: f.projectID, RepositoryID: 987, RepoOwner: "test-org", RepoName: "already-created", InstallationID: 12345,
	}))
	require.NoError(t, tx.Commit(ctx))
	require.ErrorIs(t, <-done, pushErr)
	require.Empty(t, mock.createRepoNames)
	require.Equal(t, int64(987), mock.scopedRepoID)
	require.Equal(t, "already-created", mock.pushedRepoName)
}

type blockedRepositoryCreator struct {
	*mockGitHubPublisher
	started chan struct{}
	release chan struct{}
}

func (m *blockedRepositoryCreator) CreatePrivateRepository(ctx context.Context, installationID int64, owner, name string) (int64, error) {
	close(m.started)
	select {
	case <-m.release:
		return m.mockGitHubPublisher.CreatePrivateRepository(ctx, installationID, owner, name)
	case <-ctx.Done():
		return 0, fmt.Errorf("wait for repository creation: %w", ctx.Err())
	}
}

func TestPublishFirstProvisioningDoesNotHoldDatabaseTransaction(t *testing.T) {
	t.Parallel()
	pushErr := errors.New("stop after provisioning")
	mock := &blockedRepositoryCreator{
		mockGitHubPublisher: &mockGitHubPublisher{pushFilesErr: pushErr},
		started:             make(chan struct{}), release: make(chan struct{}),
	}
	release := sync.OnceFunc(func() { close(mock.release) })
	defer release()
	ctx, ti := newTestPluginsServiceWithGitHub(t, mock)
	f := newAutoSyncFixtureFor(t, ctx, ti, mock.mockGitHubPublisher)
	plugin, err := ti.service.CreatePlugin(ctx, &gen.CreatePluginPayload{Name: "Bound plugin"})
	require.NoError(t, err)
	f.addServer(t, ctx, plugin, "binding-server", "Test Server", 0)

	done := make(chan error, 1)
	go func() {
		_, err := ti.service.PublishPlugins(ctx, &gen.PublishPluginsPayload{})
		done <- err
	}()
	select {
	case <-mock.started:
	case err := <-done:
		t.Fatalf("publish stopped before repository creation: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for repository creation")
	}

	// The advisory locks are still held while GitHub is blocked, but the
	// owning connection must be idle, without an open transaction.
	const lockActivity = `
		SELECT count(DISTINCT l.pid), count(DISTINCT l.pid) FILTER (WHERE a.xact_start IS NOT NULL)
		FROM pg_locks l JOIN pg_stat_activity a ON l.pid = a.pid
		WHERE l.locktype = 'advisory' AND l.granted AND a.datname = current_database()
	`
	var holders, inTransaction int
	err = ti.conn.QueryRow(ctx, lockActivity).Scan(&holders, &inTransaction) //nolint:glint // notestingrawsql: inspect PostgreSQL runtime lock and transaction state.
	require.NoError(t, err)
	require.Equal(t, 1, holders)
	require.Zero(t, inTransaction)

	// A second caller waits without taking another long-lived connection.
	waitCtx, cancel := context.WithTimeout(ctx, 300*time.Millisecond)
	defer cancel()
	_, err = ti.service.PublishPlugins(waitCtx, &gen.PublishPluginsPayload{})
	require.ErrorIs(t, err, context.DeadlineExceeded)
	// Cancellation may discard/reset the waiter's pool connection asynchronously.
	// Only the blocked publisher may retain a connection after cleanup completes.
	require.Eventually(t, func() bool { return ti.conn.Stat().AcquiredConns() == 1 }, 5*time.Second, 10*time.Millisecond)
	release()
	require.ErrorIs(t, <-done, pushErr)
}

type blockedRepositoryPush struct {
	*mockGitHubPublisher
	started chan struct{}
	release chan struct{}
}

func (m *blockedRepositoryPush) ForRepository(ctx context.Context, installationID, repositoryID int64, owner, name string) (plugins.GitHubRepository, error) {
	if _, err := m.mockGitHubPublisher.ForRepository(ctx, installationID, repositoryID, owner, name); err != nil {
		return nil, fmt.Errorf("open mock repository: %w", err)
	}
	return m, nil
}

func (m *blockedRepositoryPush) PushFiles(ctx context.Context, installationID int64, owner, name, branch, message string, files map[string][]byte) (string, error) {
	close(m.started)
	select {
	case <-m.release:
		return m.mockGitHubPublisher.PushFiles(ctx, installationID, owner, name, branch, message, files)
	case <-ctx.Done():
		return "", fmt.Errorf("wait for repository push: %w", ctx.Err())
	}
}

func TestPublishFirstPushDoesNotBlockUnrelatedProvisioning(t *testing.T) {
	t.Parallel()
	mock := &blockedRepositoryPush{
		mockGitHubPublisher: &mockGitHubPublisher{},
		started:             make(chan struct{}),
		release:             make(chan struct{}),
	}
	release := sync.OnceFunc(func() { close(mock.release) })
	defer release()
	ctx, ti := newTestPluginsServiceWithGitHub(t, mock)
	first := newAutoSyncFixtureFor(t, ctx, ti, mock.mockGitHubPublisher)
	plugin, err := ti.service.CreatePlugin(ctx, &gen.CreatePluginPayload{Name: "First plugin"})
	require.NoError(t, err)
	first.addServer(t, ctx, plugin, "first-server", "First server", 0)

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	otherProject, err := projectsrepo.New(ti.conn).CreateProject(ctx, projectsrepo.CreateProjectParams{
		Name: "Other project", Slug: "other-project", OrganizationID: authCtx.ActiveOrganizationID,
	})
	require.NoError(t, err)
	otherAuth := *authCtx
	otherAuth.ProjectID = &otherProject.ID
	otherAuth.ProjectSlug = &otherProject.Slug
	otherCtx := contextvalues.SetAuthContext(ctx, &otherAuth)
	otherMock := &mockGitHubPublisher{}
	other := newAutoSyncFixtureFor(t, otherCtx, ti, otherMock)
	otherPlugin, err := ti.service.CreatePlugin(otherCtx, &gen.CreatePluginPayload{Name: "Other plugin"})
	require.NoError(t, err)
	other.addServer(t, otherCtx, otherPlugin, "other-server", "Other server", 0)
	otherPublisher := newTestPluginPublisher(t, ti, otherMock, nil)

	pushCtx, cancelPush := context.WithTimeout(ctx, 15*time.Second)
	defer cancelPush()
	done := make(chan error, 1)
	go func() {
		_, err := ti.service.PublishPlugins(pushCtx, &gen.PublishPluginsPayload{})
		done <- err
	}()
	select {
	case <-mock.started:
	case err := <-done:
		t.Fatalf("publish stopped before pushing: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for first push")
	}

	// The first push must still exclude writes to its own project.
	tx := testenv.BeginTx(t, ctx, ti.conn)
	locked, err := repo.New(tx).TryLockPluginRepositoryBinding(ctx, first.projectID)
	require.NoError(t, err)
	require.False(t, locked)
	require.NoError(t, tx.Rollback(ctx))

	otherPublishCtx, cancelOther := context.WithTimeout(ctx, 5*time.Second)
	defer cancelOther()
	_, err = otherPublisher.PublishProject(otherPublishCtx, plugins.PublishProjectInput{
		ProjectID: otherProject.ID, CreatedByUserID: authCtx.UserID, IncludePausedPlugins: true,
	})
	require.NoError(t, err, "unrelated provisioning should finish while the first push is blocked")
	require.Len(t, otherMock.createRepoNames, 1)

	release()
	require.NoError(t, <-done)
}

func TestPublishNameFallbackRetriedFromBinding(t *testing.T) {
	t.Parallel()
	pushErr := errors.New("simulated push failure")
	mock := &mockGitHubPublisher{
		createRepoErrors: []error{ghclient.ErrRepositoryNameTaken},
		pushFilesErr:     pushErr,
	}
	ctx, ti := newTestPluginsServiceWithGitHub(t, mock)
	f := newAutoSyncFixtureFor(t, ctx, ti, mock)
	p, err := ti.service.CreatePlugin(ctx, &gen.CreatePluginPayload{Name: "Bound plugin"})
	require.NoError(t, err)
	f.addServer(t, ctx, p, "binding-server", "Test Server", 0)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	authCtx.ProjectSlug = conv.PtrEmpty(strings.Repeat("slug", 24))
	ctx = contextvalues.SetAuthContext(ctx, authCtx)
	preferred := strings.ToLower(authCtx.OrganizationSlug + "-" + *authCtx.ProjectSlug + "-plugins")
	require.Greater(t, len(preferred), 100)
	suffix := "-" + f.projectID.String()
	fallback := preferred[:100-len(suffix)] + suffix
	payload := &gen.PublishPluginsPayload{GithubUsernames: []string{"test-user"}}

	_, err = ti.service.PublishPlugins(ctx, payload)
	require.ErrorIs(t, err, pushErr)
	require.Equal(t, []string{preferred[:100], fallback}, mock.createRepoNames)
	require.Equal(t, fallback, mock.pushedRepoName)
	require.False(t, mock.addCollaboratorCalled)
	queries := repo.New(ti.conn)
	_, err = queries.GetGitHubConnection(ctx, f.projectID)
	require.ErrorIs(t, err, pgx.ErrNoRows)
	binding, err := queries.GetPluginRepositoryBinding(ctx, f.projectID)
	require.NoError(t, err)
	require.Equal(t, fallback, binding.RepoName)
	require.Positive(t, binding.RepositoryID)

	// Neither a failed first publish nor a subsequent slug change can move the
	// project off the repo it already created and bound.
	authCtx.ProjectSlug = conv.PtrEmpty("renamed-project")
	ctx = contextvalues.SetAuthContext(ctx, authCtx)
	mock.pushFilesErr = nil
	result, err := ti.service.PublishPlugins(ctx, payload)
	require.NoError(t, err)
	require.Equal(t, "https://github.com/test-org/"+fallback, result.RepoURL)
	require.Equal(t, fallback, mock.pushedRepoName)
	require.Equal(t, fallback, mock.scopedRepoName)
	require.Equal(t, fallback, mock.collaboratorRepoName)
	require.Equal(t, binding.RepositoryID, mock.scopedRepoID)
	conn, err := queries.GetGitHubConnection(ctx, f.projectID)
	require.NoError(t, err)
	require.Equal(t, fallback, conn.RepoName)
	_, err = ti.service.PublishPlugins(ctx, payload)
	require.NoError(t, err)
	require.Equal(t, fallback, mock.pushedRepoName)
	require.Equal(t, []string{preferred[:100], fallback}, mock.createRepoNames)
}

func TestPublishRegeneratesOnVerifiedReplacement(t *testing.T) {
	t.Parallel()
	ctx, f := newAutoSyncFixture(t, "replacement")
	queries := repo.New(f.ti.conn)
	binding, err := queries.GetPluginRepositoryBinding(ctx, f.projectID)
	require.NoError(t, err)
	const replacement = "verified-replacement"
	replacementID := mockGitHubRepositoryIDs.Add(1)
	_, err = f.ti.conn.Exec(ctx, //nolint:glint // notestingrawsql: simulate a staff-driven repository replacement without invoking the admin service.
		`UPDATE plugin_repository_bindings SET repo_name = $2, repository_id = $3 WHERE project_id = $1`, f.projectID, replacement, replacementID)
	require.NoError(t, err)
	_, err = f.ti.conn.Exec(ctx, //nolint:glint // notestingrawsql: simulate the state reset performed by staff recovery without invoking the admin service.
		`UPDATE plugin_github_connections SET repo_name = $2, published_fingerprint = NULL, published_mcp_fingerprints = NULL, published_hooks_version = NULL, published_hooks_config = '{"hooks_verified_absent":true,"observability_desired":true}'::jsonb WHERE project_id = $1`, f.projectID, replacement)
	require.NoError(t, err)
	f.mock.createRepoNames = nil
	f.mock.getRepoFilesCalled = false
	f.mock.getRepoFilesErr = ghclient.ErrRepoNotFound
	f.mock.lastPushedFiles = nil

	result := f.automaticPublish(t, ctx)
	require.False(t, result.Skipped)
	require.Equal(t, "https://github.com/test-org/"+replacement, result.RepoURL)
	require.Empty(t, f.mock.createRepoNames)
	require.False(t, f.mock.getRepoFilesCalled)
	require.Equal(t, replacement, f.mock.pushedRepoName)
	require.Equal(t, replacementID, f.mock.scopedRepoID)
	require.NotEqual(t, binding.RepositoryID, f.mock.scopedRepoID)
	conn, err := queries.GetGitHubConnection(ctx, f.projectID)
	require.NoError(t, err)
	require.Equal(t, replacement, conn.RepoName)
	require.NotEmpty(t, conn.PublishedMcpFingerprints)
	require.NotEmpty(t, conn.PublishedHooksVersion.String)
}

func TestPublishRefusesUnverifiedLegacyConnection(t *testing.T) {
	t.Parallel()
	ctx, f := newAutoSyncFixture(t, "binding")
	// A pre-migration project has publication metadata but no trusted repository ID.
	_, err := f.ti.conn.Exec(ctx, //nolint:glint // notestingrawsql: simulate a legacy connection with no binding before testing the fail-closed publish path.
		"DELETE FROM plugin_repository_bindings WHERE project_id = $1", f.projectID)
	require.NoError(t, err)
	f.mock.createRepoCalled = false
	f.mock.pushFilesCalled = false
	f.mock.getRepoFilesCalled = false
	_, err = f.ti.service.PublishPlugins(ctx, &gen.PublishPluginsPayload{GithubUsernames: []string{"test-user"}})
	require.ErrorIs(t, err, plugins.ErrGitHubRepoConflict)
	require.False(t, f.mock.createRepoCalled)
	require.False(t, f.mock.getRepoFilesCalled)
	require.False(t, f.mock.pushFilesCalled)
	require.False(t, f.mock.addCollaboratorCalled)
}

// unbindProject simulates a connection created before repository bindings.
func unbindProject(t *testing.T, ctx context.Context, f *autoSyncFixture) {
	t.Helper()
	_, err := f.ti.conn.Exec(ctx, //nolint:glint // notestingrawsql: simulate a legacy connection with no binding.
		"DELETE FROM plugin_repository_bindings WHERE project_id = $1", f.projectID)
	require.NoError(t, err)
}

func TestPublishRecoversFromInterruptedFirstPublish(t *testing.T) {
	t.Parallel()
	lostResponse := errors.New("connection reset after the repository was created")
	mock := &mockGitHubPublisher{createRepoErrors: []error{ghclient.ErrRepositoryNameTaken, lostResponse}}
	ctx, ti := newTestPluginsServiceWithGitHub(t, mock)
	f := newAutoSyncFixtureFor(t, ctx, ti, mock)
	p, err := ti.service.CreatePlugin(ctx, &gen.CreatePluginPayload{Name: "Bound plugin"})
	require.NoError(t, err)
	f.addServer(t, ctx, p, "binding-server", "Test Server", 0)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	preferred := strings.ToLower(authCtx.OrganizationSlug + "-" + *authCtx.ProjectSlug + "-plugins")
	fallback := preferred + "-" + f.projectID.String()
	payload := &gen.PublishPluginsPayload{GithubUsernames: []string{"test-user"}}

	// GitHub created the fallback but the response was lost: nothing is bound.
	_, err = ti.service.PublishPlugins(ctx, payload)
	require.ErrorIs(t, err, lostResponse)
	require.Equal(t, []string{preferred, fallback}, mock.createRepoNames)
	queries := repo.New(ti.conn)
	_, err = queries.GetPluginRepositoryBinding(ctx, f.projectID)
	require.ErrorIs(t, err, pgx.ErrNoRows)
	_, err = queries.GetGitHubConnection(ctx, f.projectID)
	require.ErrorIs(t, err, pgx.ErrNoRows)
	require.False(t, mock.pushFilesCalled)

	// Both derived names are now taken. The retry creates a fresh name rather
	// than adopting either existing repository.
	mock.createRepoNames = nil
	mock.createRepoErrors = []error{ghclient.ErrRepositoryNameTaken, ghclient.ErrRepositoryNameTaken}
	result, err := ti.service.PublishPlugins(ctx, payload)
	require.NoError(t, err)
	require.Len(t, mock.createRepoNames, 3)
	require.Equal(t, []string{preferred, fallback}, mock.createRepoNames[:2])
	fresh := mock.createRepoNames[2]
	require.Regexp(t, "^"+regexp.QuoteMeta(preferred)+"-[0-9a-f]{16}$", fresh)
	require.LessOrEqual(t, len(fresh), 100)
	binding, err := queries.GetPluginRepositoryBinding(ctx, f.projectID)
	require.NoError(t, err)
	require.Equal(t, fresh, binding.RepoName)
	require.Equal(t, binding.RepositoryID, mock.scopedRepoID)
	require.Equal(t, "https://github.com/test-org/"+fresh, result.RepoURL)
}

func TestPublishSkipsNameRecordedByAnotherProject(t *testing.T) {
	t.Parallel()
	mock := &mockGitHubPublisher{}
	ctx, ti := newTestPluginsServiceWithGitHub(t, mock)
	f := newAutoSyncFixtureFor(t, ctx, ti, mock)
	p, err := ti.service.CreatePlugin(ctx, &gen.CreatePluginPayload{Name: "Bound plugin"})
	require.NoError(t, err)
	f.addServer(t, ctx, p, "binding-server", "Test Server", 0)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	preferred := strings.ToLower(authCtx.OrganizationSlug + "-" + *authCtx.ProjectSlug + "-plugins")

	// Another active project's connection holds the name, though GitHub
	// would accept it (the repository was deleted or renamed).
	other, err := projectsrepo.New(ti.conn).CreateProject(ctx, projectsrepo.CreateProjectParams{
		Name: "Other project", Slug: "other-project", OrganizationID: authCtx.ActiveOrganizationID,
	})
	require.NoError(t, err)
	_, err = repo.New(ti.conn).UpsertGitHubConnection(ctx, repo.UpsertGitHubConnectionParams{
		ProjectID: other.ID, OrganizationID: conv.ToPGText(authCtx.ActiveOrganizationID), InstallationID: 12345,
		RepoOwner: "test-org", RepoName: preferred, PublishedMcpFingerprints: nil, PublishedHooksVersion: conv.ToPGTextEmpty(""), PublishedHooksConfig: nil,
	})
	require.NoError(t, err)

	result, err := ti.service.PublishPlugins(ctx, &gen.PublishPluginsPayload{GithubUsernames: []string{"test-user"}})
	require.NoError(t, err)
	fallback := preferred + "-" + f.projectID.String()
	require.Equal(t, []string{fallback}, mock.createRepoNames)
	require.Equal(t, "https://github.com/test-org/"+fallback, result.RepoURL)
	conn, err := repo.New(ti.conn).GetGitHubConnection(ctx, f.projectID)
	require.NoError(t, err)
	require.Equal(t, fallback, conn.RepoName)
}

func TestPublishFirstBindingIsAudited(t *testing.T) {
	t.Parallel()
	mock := &mockGitHubPublisher{}
	ctx, ti := newTestPluginsServiceWithGitHub(t, mock)
	f := newAutoSyncFixtureFor(t, ctx, ti, mock)
	p, err := ti.service.CreatePlugin(ctx, &gen.CreatePluginPayload{Name: "Bound plugin"})
	require.NoError(t, err)
	f.addServer(t, ctx, p, "binding-server", "Test Server", 0)

	_, err = ti.service.PublishPlugins(ctx, &gen.PublishPluginsPayload{})
	require.NoError(t, err)
	binding, err := repo.New(ti.conn).GetPluginRepositoryBinding(ctx, f.projectID)
	require.NoError(t, err)

	record, err := audittest.LatestAuditLogByAction(ctx, ti.conn, audit.ActionPluginRepositoryBind)
	require.NoError(t, err)
	require.Equal(t, f.projectID.String(), record.SubjectID)
	require.Equal(t, f.userID, record.ActorID)
	require.Contains(t, string(record.Metadata), strconv.FormatInt(binding.RepositoryID, 10))

	// Later publishes reuse the binding and record nothing more.
	_, err = ti.service.PublishPlugins(ctx, &gen.PublishPluginsPayload{})
	require.NoError(t, err)
	count, err := audittest.AuditLogCountByAction(ctx, ti.conn, audit.ActionPluginRepositoryBind)
	require.NoError(t, err)
	require.EqualValues(t, 1, count)
}

func TestPublishAfterReplacementRequiresManualSyncForPausedPlugins(t *testing.T) {
	t.Parallel()
	ctx, f := newAutoSyncFixture(t, "replaced")
	_, err := f.setAutoSync(ctx, f.paused, false)
	require.NoError(t, err)
	const replacement = "verified-replacement"
	_, err = f.ti.conn.Exec(ctx, //nolint:glint // notestingrawsql: simulate a staff-driven repository replacement without invoking the admin service.
		`UPDATE plugin_repository_bindings SET repo_name = $2, repository_id = $3 WHERE project_id = $1`, f.projectID, replacement, mockGitHubRepositoryIDs.Add(1))
	require.NoError(t, err)
	_, err = f.ti.conn.Exec(ctx, //nolint:glint // notestingrawsql: simulate the state reset performed by staff recovery without invoking the admin service.
		`UPDATE plugin_github_connections SET repo_name = $2, published_fingerprint = NULL, published_mcp_fingerprints = NULL, published_hooks_version = NULL, published_hooks_config = '{"hooks_verified_absent":true,"observability_desired":true}'::jsonb WHERE project_id = $1`, f.projectID, replacement)
	require.NoError(t, err)
	f.mock.lastPushedFiles = nil

	f.addServer(t, ctx, f.paused, "replacement-paused-draft", "Unreleased paused draft", 1)
	for _, usernames := range [][]string{nil, {"example-collaborator"}} {
		_, err = f.ti.service.PublishPlugins(ctx, &gen.PublishPluginsPayload{IncludePausedPlugins: new(false), GithubUsernames: usernames})
		requireFailedPrecondition(t, err, "intentional manual sync")
		require.Empty(t, f.mock.lastPushedFiles, "setup and collaborator actions must not recover paused drafts")
	}
	_, err = f.ti.service.PublishPlugins(ctx, &gen.PublishPluginsPayload{})
	require.NoError(t, err)
	require.Contains(t, string(f.mock.lastPushedFiles[f.paused.Slug+"/.mcp.json"]), "Unreleased paused draft")
	require.NotEmpty(t, pluginFilesOf(f.mock.lastPushedFiles, f.paused.Slug), "a paused plugin must not drop out of the replacement repository")
	require.NotEmpty(t, pluginFilesOf(f.mock.lastPushedFiles, f.active.Slug))
	stored := f.storedFingerprints(t, ctx)
	require.Contains(t, stored, f.paused.Slug)
	require.Contains(t, stored, f.active.Slug)
}

func TestHeldPluginRepositoryFailureIsAnAPIError(t *testing.T) {
	t.Parallel()
	ctx, f := newAutoSyncFixture(t, "held-error")
	_, err := f.setAutoSync(ctx, f.paused, false)
	require.NoError(t, err)
	f.addServer(t, ctx, f.paused, "held-error-paused-two", "Paused Two", 1)
	f.mock.forRepositoryErr = fmt.Errorf("mint installation token: %w", ghclient.ErrRepositoryNotAccessible)

	_, err = f.ti.service.PublishProject(ctx, plugins.PublishProjectInput{
		ProjectID: f.projectID, CreatedByUserID: f.userID, CommitMessage: "Update plugin packages", SkipIfUnchanged: true,
	})
	var oopsErr *oops.ShareableError
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, oops.CodeConflict, oopsErr.Code)
	require.ErrorIs(t, err, ghclient.ErrRepositoryNotAccessible)
}

func TestPublishStatusOmitsInstallURLForUnboundRepository(t *testing.T) {
	t.Parallel()
	ctx, f := newAutoSyncFixture(t, "unbound-status")
	bound, err := f.ti.service.GetPublishStatus(ctx, &gen.GetPublishStatusPayload{})
	require.NoError(t, err)
	require.True(t, bound.Connected)
	require.NotNil(t, bound.MarketplaceURL)

	unbindProject(t, ctx, f)
	status, err := f.ti.service.GetPublishStatus(ctx, &gen.GetPublishStatusPayload{})
	require.NoError(t, err)
	require.True(t, status.Configured)
	require.False(t, status.Connected)
	require.Nil(t, status.MarketplaceURL)
	require.Nil(t, status.RepoURL)
	require.Nil(t, status.UpToDate)
	require.Equal(t, new(true), status.ConfigurationWriteAllowed)

	supportStatus, err := f.ti.service.GetPublishStatus(pluginSupportSessionContext(t, ctx), &gen.GetPublishStatusPayload{})
	require.NoError(t, err)
	require.False(t, supportStatus.Connected)
	require.Equal(t, new(false), supportStatus.ConfigurationWriteAllowed)

	_, _, err = f.ti.service.DownloadCodexInstallScript(ctx, &gen.DownloadCodexInstallScriptPayload{})
	require.ErrorIs(t, err, plugins.ErrGitHubRepoConflict)
}

func TestPublicationEvidenceIsStaleForUnboundRepository(t *testing.T) {
	t.Parallel()
	ctx, f := newAutoSyncFixture(t, "unbound-evidence")
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	evidence, err := f.ti.service.ResolvePublicationEvidence(ctx, authCtx.ActiveOrganizationID, f.projectID, []string{f.active.Slug})
	require.NoError(t, err)
	require.Len(t, evidence, 1)
	require.NotNil(t, evidence[0].Fresh)
	require.True(t, *evidence[0].Fresh)

	unbindProject(t, ctx, f)
	evidence, err = f.ti.service.ResolvePublicationEvidence(ctx, authCtx.ActiveOrganizationID, f.projectID, []string{f.active.Slug})
	require.NoError(t, err)
	require.Len(t, evidence, 1)
	require.False(t, evidence[0].NotConfigured)
	require.NotNil(t, evidence[0].Fresh)
	require.False(t, *evidence[0].Fresh)
}
