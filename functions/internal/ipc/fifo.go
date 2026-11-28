package ipc

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"syscall"
)

// OwnerOnly is the writerGID that leaves a FIFO writable by its owner alone.
const OwnerOnly = -1

// fifoName is the name of the pipe inside its per-call directory.
const fifoName = "response"

// Mkfifo creates a named pipe in a new private directory under the temporary
// directory, and returns the pipe's path and a cleanup function that removes
// both.
//
// The pipe is readable and writable by its owner. When writerGID is not
// OwnerOnly, members of writerGID may enter the directory and write to the
// pipe, which lets a process running as another user in that group send the
// response. The caller must be a member of writerGID.
//
// The pipe lives in its own directory rather than directly in the temporary
// directory: Linux's fs.protected_fifos refuses to let one user open another
// user's FIFO for writing inside a world-writable sticky directory such as
// /tmp.
func Mkfifo(writerGID int) (string, func() error, error) {
	if runtime.GOOS == "windows" {
		return "", nil, fmt.Errorf("named pipes on Windows are not supported in this implementation")
	}

	dir, err := os.MkdirTemp("", "fifo-")
	if err != nil {
		return "", nil, fmt.Errorf("create fifo dir: %w", err)
	}

	cleanup := func() error {
		if err := os.RemoveAll(dir); err != nil {
			return fmt.Errorf("remove fifo dir %s: %w", dir, err)
		}
		return nil
	}

	path := filepath.Join(dir, fifoName)
	if err := syscall.Mkfifo(path, 0600); err != nil {
		_ = cleanup()
		return "", nil, fmt.Errorf("make fifo %s: %w", path, err)
	}

	if writerGID != OwnerOnly {
		if err := shareWithGroup(dir, path, writerGID); err != nil {
			_ = cleanup()
			return "", nil, err
		}
	}

	return path, cleanup, nil
}

func shareWithGroup(dir string, path string, gid int) error {
	if err := os.Chown(dir, -1, gid); err != nil {
		return fmt.Errorf("set fifo dir group %s: %w", dir, err)
	}
	// Owner has full access, the writer group may only traverse.
	// #nosec G302 -- the group needs search permission to reach the pipe.
	if err := os.Chmod(dir, 0710); err != nil {
		return fmt.Errorf("set fifo dir mode %s: %w", dir, err)
	}

	if err := os.Chown(path, -1, gid); err != nil {
		return fmt.Errorf("set fifo group %s: %w", path, err)
	}
	// Owner reads and writes, the writer group may only write.
	if err := os.Chmod(path, os.ModeNamedPipe|0620); err != nil {
		return fmt.Errorf("set fifo mode %s: %w", path, err)
	}

	return nil
}
