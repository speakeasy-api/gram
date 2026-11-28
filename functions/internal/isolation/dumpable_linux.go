//go:build linux

package isolation

import (
	"fmt"

	"golang.org/x/sys/unix"
)

// SetNonDumpable marks the calling process as non-dumpable.
//
// The kernel then makes the process's /proc/<pid> entries owned by root and
// refuses ptrace attach from callers without CAP_SYS_PTRACE, so unprivileged
// processes running as the same Unix user cannot read its environ, mem, maps
// or auxv. The runner's environment holds its
// credentials, and user code may run as the same Unix user. Child processes
// are dumpable again after execve, so this does not change how user code
// runs.
func SetNonDumpable() error {
	if err := unix.Prctl(unix.PR_SET_DUMPABLE, 0, 0, 0, 0); err != nil {
		return fmt.Errorf("prctl PR_SET_DUMPABLE: %w", err)
	}
	return nil
}
