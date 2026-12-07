//go:build unix

package responder

import (
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"
)

// openIn opens the file at the slash-separated path p of the folder top
// for reading, one name at a time from top, never through a symlink: each
// directory with O_NOFOLLOW|O_DIRECTORY relative to the one before
// (openat), so a directory swapped for a symlink after the folder was
// listed fails the open instead of leading elsewhere. A directory on the
// way that holds a .git entry, a submodule or a repository inside the
// folder, is errNested; any other failure is errGone.
func openIn(top, p string) (*os.File, error) {
	segs := strings.Split(p, "/")
	dir, err := unix.Open(top, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, errGone
	}
	for _, s := range segs[:len(segs)-1] {
		next, err := unix.Openat(dir, s, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
		unix.Close(dir)
		if err != nil {
			return nil, errGone
		}
		dir = next
		var st unix.Stat_t
		if unix.Fstatat(dir, ".git", &st, unix.AT_SYMLINK_NOFOLLOW) == nil {
			unix.Close(dir)
			return nil, errNested
		}
	}
	// O_NONBLOCK: a FIFO put there opens at once, and is no regular file.
	fd, err := unix.Openat(dir, segs[len(segs)-1], unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	unix.Close(dir)
	if err != nil {
		return nil, errGone
	}
	return os.NewFile(uintptr(fd), filepath.Join(top, filepath.FromSlash(p))), nil
}
