package localfixture

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	ghclient "github.com/speakeasy-api/gram/server/internal/thirdparty/github"
)

func TestInMemoryGitHubPublisherCreatesEmptyMainBranch(t *testing.T) {
	t.Parallel()

	publisher := NewInMemoryGitHubPublisher()
	id, err := publisher.CreatePrivateRepository(t.Context(), 1, "local", "fixture")
	require.NoError(t, err)
	require.Positive(t, id)
	otherID, err := publisher.CreatePrivateRepository(t.Context(), 1, "local", "other-fixture")
	require.NoError(t, err)
	require.NotEqual(t, id, otherID)
	_, err = publisher.CreatePrivateRepository(t.Context(), 1, "LOCAL", "FIXTURE")
	require.ErrorIs(t, err, ghclient.ErrRepositoryNameTaken)
	_, err = publisher.ForRepository(t.Context(), 1, otherID, "local", "fixture")
	require.ErrorIs(t, err, ghclient.ErrRepoNotFound)
	repo, err := publisher.ForRepository(t.Context(), 1, id, "local", "fixture")
	require.NoError(t, err)

	files, err := repo.GetRepoFiles(t.Context(), 1, "local", "fixture", "main", nil)
	require.NoError(t, err)
	require.Empty(t, files)
	require.NoError(t, repo.AddCollaborator(t.Context(), 1, "local", "fixture", "test-user", "admin"))
	has, err := repo.HasDirectCollaborator(t.Context(), 1, "LOCAL", "FIXTURE")
	require.NoError(t, err)
	require.True(t, has)
	_, err = repo.PushFiles(t.Context(), 1, "local", "other-fixture", "main", "publish", nil)
	require.ErrorIs(t, err, ghclient.ErrRepositoryConflict)
	_, err = repo.GetRepoFiles(t.Context(), 2, "local", "fixture", "main", nil)
	require.ErrorIs(t, err, ghclient.ErrRepositoryConflict)
}

func TestInMemoryGitHubPublisherStoresDefensiveCopies(t *testing.T) {
	t.Parallel()

	publisher := NewInMemoryGitHubPublisher()
	files := map[string][]byte{"platform-mcp/.mcp.json": []byte(`{"mcpServers":{}}`)}
	_, err := publisher.PushFiles(t.Context(), 1, "local", "fixture", "main", "publish", files)
	require.NoError(t, err)

	files["platform-mcp/.mcp.json"][0] = 'x'
	stored, err := publisher.GetRepoFiles(t.Context(), 1, "local", "fixture", "main", nil)
	require.NoError(t, err)
	require.JSONEq(t, `{"mcpServers":{}}`, string(stored["platform-mcp/.mcp.json"]))

	stored["platform-mcp/.mcp.json"][0] = 'x'
	content, err := publisher.GetFileContent(t.Context(), 1, "local", "fixture", "main", "platform-mcp/.mcp.json")
	require.NoError(t, err)
	require.JSONEq(t, `{"mcpServers":{}}`, string(content))
}

func TestPersistentGitHubPublisherSharesRepositoriesAcrossInstances(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	writer, err := NewPersistentGitHubPublisher(root)
	require.NoError(t, err)
	reader, err := NewPersistentGitHubPublisher(root)
	require.NoError(t, err)

	files := map[string][]byte{"platform-mcp/.mcp.json": []byte(`{"mcpServers":{}}`)}
	id, err := writer.CreatePrivateRepository(t.Context(), 1, "local", "fixture")
	require.NoError(t, err)
	_, err = reader.ForRepository(t.Context(), 1, id, "local", "fixture")
	require.NoError(t, err)
	_, err = reader.ForRepository(t.Context(), 2, id, "local", "fixture")
	require.ErrorIs(t, err, ghclient.ErrRepoNotFound)
	_, err = writer.PushFiles(t.Context(), 1, "local", "fixture", "main", "publish", files)
	require.NoError(t, err)
	require.NoError(t, writer.AddCollaborator(t.Context(), 1, "local", "fixture", "admin", "push"))

	stored, err := reader.MainBranchFiles(t.Context(), "local", "fixture")
	require.NoError(t, err)
	require.JSONEq(t, `{"mcpServers":{}}`, string(stored["platform-mcp/.mcp.json"]))
	hasCollaborator, err := reader.HasDirectCollaborator(t.Context(), 1, "local", "fixture")
	require.NoError(t, err)
	require.True(t, hasCollaborator)

	entries, err := os.ReadDir(root)
	require.NoError(t, err)
	require.Len(t, entries, 2)
	for _, entry := range entries {
		info, err := entry.Info()
		require.NoError(t, err)
		require.Equal(t, os.FileMode(0o600), info.Mode().Perm())
	}
}

func TestPersistentGitHubPublisherRejectsCreateOverPublishedFiles(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	publisher, err := NewPersistentGitHubPublisher(root)
	require.NoError(t, err)
	_, err = publisher.PushFiles(t.Context(), 1, "local", "fixture", "main", "publish", map[string][]byte{
		"platform-mcp/.mcp.json": []byte(`{"mcpServers":{}}`),
	})
	require.NoError(t, err)

	_, err = publisher.CreatePrivateRepository(t.Context(), 1, "local", "fixture")
	require.ErrorIs(t, err, ghclient.ErrRepositoryNameTaken)
	stored, err := publisher.MainBranchFiles(t.Context(), "local", "fixture")
	require.NoError(t, err)
	require.Contains(t, stored, "platform-mcp/.mcp.json")
}

func TestPersistentGitHubPublisherReadsLegacyMixedCaseState(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	// Seed the exact case-sensitive layout used before canonical keys.
	const (
		owner  = "LocalOrg"
		name   = "FixtureRepo"
		branch = "main"
	)
	legacySnapshot := filepath.Join(root, "repositories-"+hashKey("LocalOrg/FixtureRepo/main")+".json")
	legacyMarker := filepath.Join(root, "collaborator-"+hashKey("LocalOrg/FixtureRepo/")+"-"+hashKey("admin")+".marker")
	require.NoError(t, os.WriteFile(legacySnapshot, []byte(`{"README.md":"bGVnYWN5"}`), 0o600))
	require.NoError(t, os.WriteFile(legacyMarker, nil, 0o600))

	publisher, err := NewPersistentGitHubPublisher(root)
	require.NoError(t, err)
	// An opaque legacy filename cannot be found using another spelling. Even
	// if that spelling creates a canonical snapshot, legacy data stays readable.
	_, err = publisher.CreatePrivateRepository(t.Context(), 1, "localorg", "fixturerepo")
	require.NoError(t, err)
	_, err = publisher.CreatePrivateRepository(t.Context(), 1, owner, name)
	require.ErrorIs(t, err, ghclient.ErrRepositoryNameTaken)
	files, err := publisher.MainBranchFiles(t.Context(), owner, name)
	require.NoError(t, err)
	require.Equal(t, []byte("legacy"), files["README.md"])

	id := fixtureRepositoryID(1, "localorg/fixturerepo/main")
	_, err = publisher.ForRepository(t.Context(), 2, id, owner, name)
	require.ErrorIs(t, err, ghclient.ErrRepoNotFound)
	repo, err := publisher.ForRepository(t.Context(), 1, id, owner, name)
	require.NoError(t, err)
	content, err := repo.GetFileContent(t.Context(), 1, "localorg", "fixturerepo", branch, "README.md")
	require.NoError(t, err)
	require.Equal(t, []byte("legacy"), content)
	has, err := repo.HasDirectCollaborator(t.Context(), 1, "localorg", "fixturerepo")
	require.NoError(t, err)
	require.True(t, has)

	_, err = repo.PushFiles(t.Context(), 1, "localorg", "fixturerepo", branch, "republish", map[string][]byte{"README.md": []byte("current")})
	require.NoError(t, err)
	files, err = publisher.MainBranchFiles(t.Context(), owner, name)
	require.NoError(t, err)
	require.Equal(t, []byte("current"), files["README.md"])
	files, err = publisher.MainBranchFiles(t.Context(), "localorg", "fixturerepo")
	require.NoError(t, err)
	require.Empty(t, files)
}

func TestPersistentGitHubPublisherRemovesOnlyStaleTemporaryFiles(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	stale := filepath.Join(root, ".publisher-stale.tmp")
	recent := filepath.Join(root, ".publisher-recent.tmp")
	require.NoError(t, os.WriteFile(stale, []byte("stale"), 0o600))
	require.NoError(t, os.WriteFile(recent, []byte("recent"), 0o600))
	staleTime := time.Now().Add(-2 * time.Hour)
	require.NoError(t, os.Chtimes(stale, staleTime, staleTime))

	_, err := NewPersistentGitHubPublisher(root)
	require.NoError(t, err)
	require.NoFileExists(t, stale)
	require.FileExists(t, recent)
}
