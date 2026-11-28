//go:build linux

package isolation

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"os/user"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"unsafe"

	"golang.org/x/sys/unix"
)

// retainedCaps are the only capabilities the runner keeps after it leaves
// root: CAP_SETUID and CAP_SETGID to start function code as the function
// user, and CAP_KILL to stop that code when a call times out or is cancelled.
// Everything else is dropped from the bounding set, so neither the runner nor
// anything it starts can regain it.
var retainedCaps = []uintptr{unix.CAP_KILL, unix.CAP_SETGID, unix.CAP_SETUID}

// retainedCapMask is retainedCaps as a capability bit mask.
const retainedCapMask = uint64(1)<<unix.CAP_KILL | uint64(1)<<unix.CAP_SETGID | uint64(1)<<unix.CAP_SETUID

// Identity is a Unix user and its primary group.
type Identity struct {
	// UID is the numeric user ID.
	UID uint32

	// GID is the numeric primary group ID.
	GID uint32
}

// LookupUser resolves a user name from /etc/passwd to its IDs.
func LookupUser(name string) (Identity, error) {
	u, err := user.Lookup(name)
	if err != nil {
		return Identity{}, fmt.Errorf("look up user %q: %w", name, err)
	}

	uid, err := strconv.ParseUint(u.Uid, 10, 32)
	if err != nil {
		return Identity{}, fmt.Errorf("parse uid of %q: %w", name, err)
	}
	gid, err := strconv.ParseUint(u.Gid, 10, 32)
	if err != nil {
		return Identity{}, fmt.Errorf("parse gid of %q: %w", name, err)
	}

	return Identity{UID: uint32(uid), GID: uint32(gid)}, nil
}

// Credential returns the credential to start a process as this identity, with
// no supplementary groups.
func (id Identity) Credential() *syscall.Credential {
	return &syscall.Credential{
		Uid:         id.UID,
		Gid:         id.GID,
		Groups:      []uint32{},
		NoSetGroups: false,
	}
}

// SysProcAttr returns process attributes that start a child as this
// identity, with no supplementary groups and nothing else changed.
func (id Identity) SysProcAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{
		Chroot:                     "",
		Credential:                 id.Credential(),
		Ptrace:                     false,
		Setsid:                     false,
		Setpgid:                    false,
		Setctty:                    false,
		Noctty:                     false,
		Ctty:                       0,
		Foreground:                 false,
		Pgid:                       0,
		Pdeathsig:                  0,
		Cloneflags:                 0,
		Unshareflags:               0,
		UidMappings:                nil,
		GidMappings:                nil,
		GidMappingsEnableSetgroups: false,
		AmbientCaps:                nil,
		UseCgroupFD:                false,
		CgroupFD:                   0,
		PidFD:                      nil,
	}
}

// DropRoot switches the calling process from root to the runner identity while
// keeping CAP_SETUID, CAP_SETGID and CAP_KILL, which the runner needs to start
// and stop function code running as the function identity. It must be called
// while the process runs as root.
//
// Afterwards the process:
//   - runs as runner.UID and runner.GID, with the function group as its only
//     supplementary group so it can hand files such as response pipes to
//     function code;
//   - has CAP_SETUID, CAP_SETGID and CAP_KILL as its only effective,
//     permitted and bounding capabilities, and no inheritable or ambient ones, so children
//     that exec as a non-root user hold no capabilities;
//   - has no_new_privs set, which children inherit.
//
// Capability sets, the bounding set, keepcaps and no_new_privs are per-thread
// in Linux, so each change is applied to every thread of the Go runtime. That
// requires a binary built without cgo.
func DropRoot(runner Identity, functionGID uint32) error {
	if os.Geteuid() != 0 {
		return errors.New("drop root: not running as root")
	}
	if runner.UID == 0 || runner.GID == 0 {
		return errors.New("drop root: runner identity must not be root")
	}

	if err := allThreadsPrctl(unix.PR_SET_KEEPCAPS, 1); err != nil {
		return fmt.Errorf("set keepcaps: %w", err)
	}

	lastCap, err := lastCapability()
	if err != nil {
		return err
	}
	for c := uintptr(0); c <= lastCap; c++ {
		if slices.Contains(retainedCaps, c) {
			continue
		}
		if err := allThreadsPrctl(unix.PR_CAPBSET_DROP, c); err != nil {
			return fmt.Errorf("drop capability %d from bounding set: %w", c, err)
		}
	}

	if err := syscall.Setgroups([]int{int(functionGID)}); err != nil {
		return fmt.Errorf("set supplementary groups: %w", err)
	}
	if err := syscall.Setgid(int(runner.GID)); err != nil {
		return fmt.Errorf("set gid: %w", err)
	}
	if err := syscall.Setuid(int(runner.UID)); err != nil {
		return fmt.Errorf("set uid: %w", err)
	}

	if err := setRetainedCaps(); err != nil {
		return err
	}

	if err := allThreadsPrctl(unix.PR_SET_KEEPCAPS, 0); err != nil {
		return fmt.Errorf("clear keepcaps: %w", err)
	}
	if err := allThreadsPrctl(unix.PR_SET_NO_NEW_PRIVS, 1); err != nil {
		return fmt.Errorf("set no_new_privs: %w", err)
	}

	return VerifyRunnerThreads(runner, functionGID)
}

// VerifyRunnerThreads checks every thread of the calling process against the
// state DropRoot leaves it in.
func VerifyRunnerThreads(runner Identity, functionGID uint32) error {
	tasks, err := filepath.Glob("/proc/self/task/*/status")
	if err != nil {
		return fmt.Errorf("list threads: %w", err)
	}
	if len(tasks) == 0 {
		return errors.New("list threads: no threads found")
	}

	for _, path := range tasks {
		status, err := readStatus(path)
		switch {
		case errors.Is(err, os.ErrNotExist):
			// The thread exited after it was listed.
			continue
		case err != nil:
			return err
		}
		if err := status.check(runner, functionGID); err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
	}

	return nil
}

func lastCapability() (uintptr, error) {
	raw, err := os.ReadFile("/proc/sys/kernel/cap_last_cap")
	if err != nil {
		return 0, fmt.Errorf("read cap_last_cap: %w", err)
	}
	last, err := strconv.ParseUint(strings.TrimSpace(string(raw)), 10, 8)
	if err != nil {
		return 0, fmt.Errorf("parse cap_last_cap: %w", err)
	}
	return uintptr(last), nil
}

func allThreadsPrctl(option int, arg uintptr) error {
	if _, _, errno := syscall.AllThreadsSyscall(syscall.SYS_PRCTL, uintptr(option), arg, 0); errno != 0 {
		return fmt.Errorf("prctl %d: %w", option, errno)
	}
	return nil
}

func setRetainedCaps() error {
	header := unix.CapUserHeader{Version: unix.LINUX_CAPABILITY_VERSION_3, Pid: 0}
	var data [2]unix.CapUserData
	for _, c := range retainedCaps {
		data[c/32].Effective |= 1 << (c % 32)
		data[c/32].Permitted |= 1 << (c % 32)
	}

	_, _, errno := syscall.AllThreadsSyscall(
		syscall.SYS_CAPSET,
		uintptr(unsafe.Pointer(&header)),  //nolint:gosec // capset(2) takes a pointer to its header
		uintptr(unsafe.Pointer(&data[0])), //nolint:gosec // capset(2) takes a pointer to its data
		0,
	)
	runtime.KeepAlive(&header)
	runtime.KeepAlive(&data)
	if errno != 0 {
		return fmt.Errorf("set capabilities: %w", errno)
	}
	return nil
}

// threadStatus is the part of /proc/<pid>/task/<tid>/status that DropRoot sets.
type threadStatus struct {
	// uids holds the real, effective, saved and filesystem user IDs.
	uids []string

	// gids holds the real, effective, saved and filesystem group IDs.
	gids []string

	// groups holds the supplementary group IDs.
	groups []string

	// caps holds the CapInh, CapPrm, CapEff, CapBnd and CapAmb masks by name.
	caps map[string]uint64

	// noNewPrivs is the NoNewPrivs flag.
	noNewPrivs string
}

func readStatus(path string) (threadStatus, error) {
	f, err := os.Open(filepath.Clean(path))
	if err != nil {
		return threadStatus{}, fmt.Errorf("open %s: %w", path, err)
	}
	defer func() { _ = f.Close() }()

	status := threadStatus{uids: nil, gids: nil, groups: nil, caps: map[string]uint64{}, noNewPrivs: ""}
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		key, value, ok := strings.Cut(scanner.Text(), ":")
		if !ok {
			continue
		}
		value = strings.TrimSpace(value)
		switch key {
		case "Uid":
			status.uids = strings.Fields(value)
		case "Gid":
			status.gids = strings.Fields(value)
		case "Groups":
			status.groups = strings.Fields(value)
		case "CapInh", "CapPrm", "CapEff", "CapBnd", "CapAmb":
			mask, err := strconv.ParseUint(value, 16, 64)
			if err != nil {
				return threadStatus{}, fmt.Errorf("parse %s in %s: %w", key, path, err)
			}
			status.caps[key] = mask
		case "NoNewPrivs":
			status.noNewPrivs = value
		}
	}
	if err := scanner.Err(); err != nil {
		return threadStatus{}, fmt.Errorf("read %s: %w", path, err)
	}

	return status, nil
}

func (s threadStatus) check(runner Identity, functionGID uint32) error {
	uid := strconv.FormatUint(uint64(runner.UID), 10)
	gid := strconv.FormatUint(uint64(runner.GID), 10)
	for _, id := range s.uids {
		if id != uid {
			return fmt.Errorf("uids are %v, want all %s", s.uids, uid)
		}
	}
	for _, id := range s.gids {
		if id != gid {
			return fmt.Errorf("gids are %v, want all %s", s.gids, gid)
		}
	}
	if len(s.uids) == 0 || len(s.gids) == 0 {
		return errors.New("uid or gid missing from status")
	}

	wantGroups := []string{strconv.FormatUint(uint64(functionGID), 10)}
	if !slices.Equal(s.groups, wantGroups) {
		return fmt.Errorf("supplementary groups are %v, want %v", s.groups, wantGroups)
	}

	want := map[string]uint64{
		"CapInh": 0,
		"CapPrm": retainedCapMask,
		"CapEff": retainedCapMask,
		"CapBnd": retainedCapMask,
		"CapAmb": 0,
	}
	for name, mask := range want {
		got, ok := s.caps[name]
		if !ok {
			return fmt.Errorf("%s missing from status", name)
		}
		if got != mask {
			return fmt.Errorf("%s is %#x, want %#x", name, got, mask)
		}
	}

	if s.noNewPrivs != "1" {
		return fmt.Errorf("NoNewPrivs is %q, want 1", s.noNewPrivs)
	}

	return nil
}
