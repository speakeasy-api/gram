//go:build !linux

package isolation

import (
	"errors"
	"syscall"
)

// errUnsupported is returned off Linux, where the runner only runs for local
// development and never starts as root.
var errUnsupported = errors.New("switching users is only supported on Linux")

// Identity is a Unix user and its primary group.
type Identity struct {
	// UID is the numeric user ID.
	UID uint32

	// GID is the numeric primary group ID.
	GID uint32
}

// LookupUser is not supported off Linux.
func LookupUser(string) (Identity, error) { return Identity{}, errUnsupported }

// Credential returns the credential to start a process as this identity.
func (id Identity) Credential() *syscall.Credential {
	return &syscall.Credential{Uid: id.UID, Gid: id.GID, Groups: []uint32{}, NoSetGroups: false}
}

// SysProcAttr returns process attributes that start a child as this identity.
func (id Identity) SysProcAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{Credential: id.Credential()}
}

// DropRoot is not supported off Linux.
func DropRoot(Identity, uint32) error { return errUnsupported }
