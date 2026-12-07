//go:build unix

package safefs

import (
	"fmt"
	"io/fs"
	"os"
	"syscall"
)

// NoFollow is the open flag that refuses a symlink: O_NOFOLLOW.
const NoFollow = syscall.O_NOFOLLOW

// The lock kinds Lock takes: shared, exclusive, and, ored in, don't wait.
const (
	LockSh = syscall.LOCK_SH
	LockEx = syscall.LOCK_EX
	LockNB = syscall.LOCK_NB
)

// CheckOwner refuses path, whose stat is st, unless uid owns it and none of
// the permission bits in mask are set.
func CheckOwner(path string, st fs.FileInfo, uid int, mask fs.FileMode) error {
	if !OwnedBy(st, uid) {
		return fmt.Errorf("%s is not owned by you (uid %d)", path, uid)
	}
	if perm := st.Mode().Perm(); perm&mask != 0 {
		fix := "600"
		if st.IsDir() {
			fix = "700"
		}
		return fmt.Errorf("permissions %#o for %s are too open: it must be private to you; run: chmod %s %s", perm, path, fix, path)
	}
	return nil
}

// OwnedBy reports whether uid owns the file st describes.
func OwnedBy(st fs.FileInfo, uid int) bool {
	sys, ok := st.Sys().(*syscall.Stat_t)
	return ok && int64(sys.Uid) == int64(uid)
}

// Lock takes a flock on f (syscall.LOCK_EX or LOCK_SH), retrying if a
// signal interrupts the wait. Closing f releases it, as does the process
// dying; Go opens files close-on-exec, so no child process inherits it.
func Lock(f *os.File, how int) error {
	for {
		if err := syscall.Flock(int(f.Fd()), how); err != syscall.EINTR {
			return err
		}
	}
}

// CreatePrivate creates the new file path, mode 0600, failing if it
// exists or is a symlink.
func CreatePrivate(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_RDWR|os.O_CREATE|os.O_EXCL|NoFollow, 0o600)
}

// CheckPrivate accepts f: on Unix CheckOwner's owner and mode check is the
// whole of it.
func CheckPrivate(path string, f *os.File) error {
	return nil
}

// Links is how many names (hard links) the open file f has.
func Links(f *os.File) (uint64, error) {
	st, err := f.Stat()
	if err != nil {
		return 0, err
	}
	s, ok := st.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, fmt.Errorf("stat %s: no link count", f.Name())
	}
	return uint64(s.Nlink), nil
}
