package safefs

import (
	"errors"
	"io/fs"
	"os"
	"syscall"

	"golang.org/x/sys/windows"
)

// NoFollow is the open flag that opens a symlink or other reparse point
// itself, not its target. Unlike O_NOFOLLOW it doesn't fail; a caller's
// regular-file check then refuses what it opened.
// TODO(windows-security): refuse reparse points at open, as O_NOFOLLOW does.
const NoFollow = windows.O_FILE_FLAG_OPEN_REPARSE_POINT

// The lock kinds Lock takes: shared, exclusive, and, ored in, don't wait.
const (
	LockSh = 0
	LockEx = windows.LOCKFILE_EXCLUSIVE_LOCK
	LockNB = windows.LOCKFILE_FAIL_IMMEDIATELY
)

// CheckOwner accepts path: Windows has no Unix owner or modes.
// TODO(windows-security): check the owner and the ACL instead.
func CheckOwner(path string, st fs.FileInfo, uid int, mask fs.FileMode) error {
	return nil
}

// OwnedBy reports true: Windows has no uid.
// TODO(windows-security): compare the file's owner to the user.
func OwnedBy(st fs.FileInfo, uid int) bool {
	return true
}

// Lock locks all of f with LockFileEx, shared or LockEx. With LockNB it
// fails at once, with syscall.EWOULDBLOCK, if f is locked. Closing f
// releases it.
func Lock(f *os.File, how int) error {
	err := windows.LockFileEx(windows.Handle(f.Fd()), uint32(how), 0, ^uint32(0), ^uint32(0), new(windows.Overlapped))
	if errors.Is(err, windows.ERROR_LOCK_VIOLATION) {
		return syscall.EWOULDBLOCK
	}
	return err
}
