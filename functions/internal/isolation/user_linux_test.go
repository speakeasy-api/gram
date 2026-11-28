//go:build linux

package isolation

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func writeStatus(t *testing.T, body string) string {
	t.Helper()

	path := filepath.Join(t.TempDir(), "status")
	require.NoError(t, os.WriteFile(path, []byte(body), 0600))
	return path
}

const droppedStatus = `Name:	gram-runner
Uid:	10000	10000	10000	10000
Gid:	10000	10000	10000	10000
Groups:	10001
NoNewPrivs:	1
CapInh:	0000000000000000
CapPrm:	00000000000000e0
CapEff:	00000000000000e0
CapBnd:	00000000000000e0
CapAmb:	0000000000000000
`

func TestThreadStatus_AcceptsDroppedRunner(t *testing.T) {
	t.Parallel()

	status, err := readStatus(writeStatus(t, droppedStatus))
	require.NoError(t, err)
	require.NoError(t, status.check(Identity{UID: 10000, GID: 10000}, 10001))
}

func TestThreadStatus_RejectsUndroppedState(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		from string
		to   string
	}{
		{name: "saved uid still root", from: "Uid:	10000	10000	10000	10000", to: "Uid:	10000	10000	0	10000"},
		{name: "wrong gid", from: "Gid:	10000	10000	10000	10000", to: "Gid:	0	0	0	0"},
		{name: "extra effective capability", from: "CapEff:	00000000000000e0", to: "CapEff:	00000000000000e1"},
		{name: "extra permitted capability", from: "CapPrm:	00000000000000e0", to: "CapPrm:	00000000000000e1"},
		{name: "extra supplementary group", from: "Groups:	10001", to: "Groups:	10001 0"},
		{name: "no supplementary group", from: "Groups:	10001", to: "Groups:	"},
		{name: "bounding set not dropped", from: "CapBnd:	00000000000000e0", to: "CapBnd:	000001ffffffffff"},
		{name: "inheritable capability", from: "CapInh:	0000000000000000", to: "CapInh:	0000000000000080"},
		{name: "ambient capability", from: "CapAmb:	0000000000000000", to: "CapAmb:	0000000000000080"},
		{name: "no_new_privs unset", from: "NoNewPrivs:	1", to: "NoNewPrivs:	0"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			body := replaceOnce(t, droppedStatus, tc.from, tc.to)
			status, err := readStatus(writeStatus(t, body))
			require.NoError(t, err)
			require.Error(t, status.check(Identity{UID: 10000, GID: 10000}, 10001))
		})
	}
}

func TestReadStatus_ParsesOwnThreads(t *testing.T) {
	t.Parallel()

	status, err := readStatus("/proc/self/status")
	require.NoError(t, err)
	require.Len(t, status.uids, 4)
	require.Contains(t, status.caps, "CapEff")
	require.NotEmpty(t, status.noNewPrivs)
}

func TestDropRoot_RefusesBeforeChangingState(t *testing.T) {
	t.Parallel()

	// Both preconditions are checked before any state changes, so this is
	// safe to run as root too: a root identity is refused either way.
	want := "not running as root"
	if os.Geteuid() == 0 {
		want = "runner identity must not be root"
	}
	require.ErrorContains(t, DropRoot(Identity{UID: 0, GID: 0}, 10001), want)
}

func replaceOnce(t *testing.T, s, from, to string) string {
	t.Helper()

	i := strings.Index(s, from)
	require.GreaterOrEqual(t, i, 0, "status fixture has no %q", from)
	return s[:i] + to + s[i+len(from):]
}
