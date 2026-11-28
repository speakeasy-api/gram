//go:build unix

package ipc_test

import (
	"os"
	"path/filepath"
	"syscall"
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

	// Prefer a supplementary group other than the primary one, so the group
	// change is visible. Fall back to the primary group when there is none.
	gid := os.Getgid()
	groups, err := os.Getgroups()
	require.NoError(t, err)
	for _, g := range groups {
		if g != gid {
			gid = g
			break
		}
	}

	path, cleanup, err := ipc.Mkfifo(gid)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, cleanup()) })

	dirInfo, err := os.Stat(filepath.Dir(path))
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0710), dirInfo.Mode().Perm())
	require.Equal(t, uint32(gid), dirInfo.Sys().(*syscall.Stat_t).Gid)

	info, err := os.Stat(path)
	require.NoError(t, err)
	require.Equal(t, os.ModeNamedPipe, info.Mode().Type())
	require.Equal(t, os.FileMode(0620), info.Mode().Perm())
	require.Equal(t, uint32(gid), info.Sys().(*syscall.Stat_t).Gid)
}
