//go:build linux

package isolation_test

import (
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"golang.org/x/sys/unix"

	"github.com/speakeasy-api/gram/functions/internal/isolation"
)

// nonDumpableHelperEnv switches the test binary into helper mode, so that
// SetNonDumpable runs in a child process instead of the test process.
const nonDumpableHelperEnv = "GRAM_ISOLATION_TEST_HELPER"

func TestMain(m *testing.M) {
	if os.Getenv(nonDumpableHelperEnv) == "1" {
		runNonDumpableHelper()
		return
	}
	os.Exit(m.Run())
}

// runNonDumpableHelper marks itself non-dumpable, checks that the runner's own
// reads of /proc/self still work, tells the parent it is ready, and waits for
// stdin to close.
func runNonDumpableHelper() {
	if err := isolation.SetNonDumpable(); err != nil {
		_, _ = os.Stderr.WriteString(err.Error())
		os.Exit(2)
	}

	dumpable, err := unix.PrctlRetInt(unix.PR_GET_DUMPABLE, 0, 0, 0, 0)
	if err != nil || dumpable != 0 {
		_, _ = os.Stderr.WriteString("process is still dumpable")
		os.Exit(3)
	}

	if _, err := os.ReadFile("/proc/self/status"); err != nil {
		_, _ = os.Stderr.WriteString(err.Error())
		os.Exit(4)
	}
	if _, err := os.Executable(); err != nil {
		_, _ = os.Stderr.WriteString(err.Error())
		os.Exit(5)
	}

	_, _ = os.Stdout.WriteString("ready\n")
	buf := make([]byte, 1)
	_, _ = os.Stdin.Read(buf)
}

func TestSetNonDumpable_HidesProcEntriesFromSameUser(t *testing.T) {
	t.Parallel()

	self, err := os.Executable()
	require.NoError(t, err)

	cmd := exec.CommandContext(t.Context(), self) //nolint:gosec // re-runs this test binary in helper mode
	cmd.Env = append(os.Environ(), nonDumpableHelperEnv+"=1", "GRAM_ISOLATION_TEST_MARKER=present")
	stdin, err := cmd.StdinPipe()
	require.NoError(t, err)
	stdout, err := cmd.StdoutPipe()
	require.NoError(t, err)
	stderr := &strings.Builder{}
	cmd.Stderr = stderr
	require.NoError(t, cmd.Start())
	t.Cleanup(func() {
		_ = stdin.Close()
		_ = cmd.Wait()
	})

	ready := make([]byte, len("ready\n"))
	if _, err := io.ReadFull(stdout, ready); err != nil || string(ready) != "ready\n" {
		// Wait for the helper to exit so its stderr is fully written.
		_ = stdin.Close()
		_ = cmd.Wait()
		require.FailNow(t, "helper did not become ready", "read %q: %v\n%s", ready, err, stderr.String())
	}

	procDir, err := os.OpenRoot("/proc/" + strconv.Itoa(cmd.Process.Pid))
	require.NoError(t, err)
	t.Cleanup(func() { _ = procDir.Close() })

	// The test runs as the same user as the helper. Root bypasses these checks,
	// so there is nothing to assert when tests run as root.
	if os.Geteuid() == 0 {
		t.Skip("root can read every process's /proc entries")
	}

	for _, name := range []string{"environ", "mem", "maps", "auxv"} {
		_, err := procDir.ReadFile(name)
		require.Error(t, err, "/proc/<pid>/%s should not be readable", name)
	}

	// World-readable entries such as stat and cmdline stay readable for tools
	// such as ps.
	_, err = procDir.ReadFile("stat")
	require.NoError(t, err)
}
