// Package safefs holds the file-system checks poke makes before it trusts a
// private file or directory, and the small helpers its packages share to
// write them. Callers pass the uid that must own things (os.Getuid() in
// production), so tests can pretend to be another user.
package safefs

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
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

// CheckDir refuses dir unless it is a directory that uid owns with none of
// the permission bits in mask set. With follow, a symlink to such a
// directory is accepted, as ssh does; without, a symlink is refused.
func CheckDir(dir string, uid int, mask fs.FileMode, follow bool) error {
	stat := os.Lstat
	if follow {
		stat = os.Stat
	}
	st, err := stat(dir)
	switch {
	case err != nil:
		return err
	case st.Mode()&fs.ModeSymlink != 0:
		return fmt.Errorf("%s is a symlink; poke does not follow it", dir)
	case !st.IsDir():
		return fmt.Errorf("%s is not a directory", dir)
	}
	return CheckOwner(dir, st, uid, mask)
}

// RemoveStaleTemps deletes the temp files named prefix* that an interrupted
// write left in dir. They may hold private data. Only uid's own regular
// files are removed. Call it only when no write can be in progress.
func RemoveStaleTemps(dir, prefix string, uid int) {
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if st, err := e.Info(); err == nil && strings.HasPrefix(e.Name(), prefix) &&
			st.Mode().IsRegular() && OwnedBy(st, uid) {
			os.Remove(filepath.Join(dir, e.Name()))
		}
	}
}

// SyncDir makes a new, renamed or removed directory entry durable. It is
// best effort: some filesystems refuse fsync on a directory.
func SyncDir(dir string) {
	if d, err := os.Open(dir); err == nil {
		_ = d.Sync()
		d.Close()
	}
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
