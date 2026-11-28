//go:build unix

package ipc_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/functions/internal/ipc"
)

func TestMkfifo_OwnerOnly(t *testing.T) {
	t.Parallel()

	path, cleanup, err := ipc.Mkfifo(ipc.OwnerOnly)
	require.NoError(t, err)

	dirInfo, err := os.Stat(filepath.Dir(path))
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0700), dirInfo.Mode().Perm())

	info, err := os.Stat(path)
	require.NoError(t, err)
	require.Equal(t, os.ModeNamedPipe, info.Mode().Type())
	require.Equal(t, os.FileMode(0600), info.Mode().Perm())

	require.NoError(t, cleanup())
	_, err = os.Stat(filepath.Dir(path))
	require.ErrorIs(t, err, os.ErrNotExist)
}

func TestMkfifo_SharedWithWriterGroup(t *testing.T) {
	t.Parallel()

	// The caller's own primary group is always one it belongs to.
	gid := os.Getgid()

	path, cleanup, err := ipc.Mkfifo(gid)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, cleanup()) })

	dirInfo, err := os.Stat(filepath.Dir(path))
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0710), dirInfo.Mode().Perm())

	info, err := os.Stat(path)
	require.NoError(t, err)
	require.Equal(t, os.ModeNamedPipe, info.Mode().Type())
	require.Equal(t, os.FileMode(0620), info.Mode().Perm())
}
