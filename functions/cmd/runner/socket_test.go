//go:build unix

package main

import (
	"net"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func listenUnix(t *testing.T, path string) {
	t.Helper()

	var lc net.ListenConfig
	l, err := lc.Listen(t.Context(), "unix", path)
	require.NoError(t, err)
	t.Cleanup(func() { _ = l.Close() })
	require.NoError(t, os.Chmod(path, os.ModeSocket|0777))
}

func TestRestrictSocket_Socket(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "api")
	listenUnix(t, path)

	require.NoError(t, restrictSocket(path, os.Getuid(), os.Getgid()))

	info, err := os.Stat(path)
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0600), info.Mode().Perm())
}

func TestRestrictSocket_SymlinkToSocket(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	target := filepath.Join(dir, "real")
	listenUnix(t, target)
	link := filepath.Join(dir, "api")
	require.NoError(t, os.Symlink(target, link))

	require.NoError(t, restrictSocket(link, os.Getuid(), os.Getgid()))

	info, err := os.Stat(target)
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0600), info.Mode().Perm())
}

func TestRestrictSocket_MissingIsNoop(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	require.NoError(t, restrictSocket(filepath.Join(dir, "api"), os.Getuid(), os.Getgid()))

	dangling := filepath.Join(dir, "dangling")
	require.NoError(t, os.Symlink(filepath.Join(dir, "nowhere"), dangling))
	require.NoError(t, restrictSocket(dangling, os.Getuid(), os.Getgid()))
}

func TestRestrictSocket_RefusesNonSocket(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	file := filepath.Join(dir, "api")
	require.NoError(t, os.WriteFile(file, []byte("x"), 0600))
	require.ErrorContains(t, restrictSocket(file, os.Getuid(), os.Getgid()), "not a socket")

	require.ErrorContains(t, restrictSocket(dir, os.Getuid(), os.Getgid()), "not a socket")
}
