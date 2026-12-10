package orgencryptiontest_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/orgencryption/orgencryptiontest"
)

func TestOwnedWriteViolationsFindsWritesOutsideTheOwner(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	owner := filepath.Join(root, "owner", "credential_queries.sql")
	write := func(path, contents string) {
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
		require.NoError(t, os.WriteFile(path, []byte(contents), 0o600))
	}
	write(owner, "-- name: SetCredentials :exec\nUPDATE widgets SET credentials_encrypted = @value WHERE id = @id;\n")
	write(filepath.Join(root, "other", "queries.sql"), `-- name: ReadCredentials :one
SELECT credentials_encrypted FROM widgets WHERE id = @id;

-- name: WriteCredentials :exec
UPDATE widgets AS w SET credentials_org_encrypted = NULL WHERE w.id = @id;

-- name: WriteOtherTable :exec
UPDATE gadgets SET credentials_encrypted = @value WHERE id = @id;

-- name: CommentOnly :exec
-- UPDATE widgets SET credentials_encrypted = NULL
UPDATE widgets SET name = @name WHERE id = @id;

-- name: WriteThroughOnly :exec
UPDATE ONLY widgets AS w SET credentials_encrypted = NULL WHERE w.id = @id;

-- name: WriteAfterReturningCTE :exec
WITH touched AS (UPDATE gadgets SET name = 'x' WHERE id = @id RETURNING id)
UPDATE widgets SET credentials_encrypted = NULL WHERE id IN (SELECT id FROM touched);

-- name: WriteThroughStar :exec
UPDATE widgets * SET credentials_encrypted = NULL WHERE id = @id;

-- name: SeedPlaceholder :exec
INSERT INTO widgets (id, credentials_encrypted) VALUES (@id, 'placeholder');
`)

	offenders, err := orgencryptiontest.OwnedWriteViolations(orgencryptiontest.ColumnOwnership{
		Root:    root,
		Owner:   owner,
		Table:   "widgets",
		Columns: []string{"credentials_encrypted", "credentials_org_encrypted"},
		Exempt:  map[string]string{"SeedPlaceholder": "fixed placeholder"},
	})
	require.NoError(t, err)
	other := filepath.Join(root, "other", "queries.sql")
	require.Equal(t, []string{
		other + ": WriteCredentials",
		other + ": WriteThroughOnly",
		other + ": WriteAfterReturningCTE",
		other + ": WriteThroughStar",
	}, offenders)
}
