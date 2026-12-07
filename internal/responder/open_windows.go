package responder

import (
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/windows"

	"github.com/kubilaygulacdi/rapt/internal/safefs"
)

// openIn opens the file at the slash-separated path p of the folder top
// for reading, never through a symlink or other reparse point: each
// directory on the way is checked first, and the opened file's final path
// must be top's own final path and p, both as GetFinalPathNameByHandle
// gives them, so an 8.3 name, a mapped drive or a subst drive in top
// compares as what it stands for, and a directory swapped for a link after
// the folder was listed fails the open instead of leading elsewhere. A
// directory on the way that holds a .git entry, a submodule or a
// repository inside the folder, is errNested; any other failure is
// errGone.
func openIn(top, p string) (*os.File, error) {
	base, err := topPath(top)
	if err != nil {
		return nil, errGone
	}
	segs := strings.Split(p, "/")
	cur := top
	for _, s := range segs[:len(segs)-1] {
		cur = filepath.Join(cur, s)
		st, err := os.Lstat(cur)
		if err != nil || !st.IsDir() || st.Mode()&(os.ModeSymlink|os.ModeIrregular) != 0 {
			return nil, errGone
		}
		if _, err := os.Lstat(filepath.Join(cur, ".git")); err == nil {
			return nil, errNested
		}
	}
	f, err := os.OpenFile(filepath.Join(top, filepath.FromSlash(p)), os.O_RDONLY|safefs.NoFollow, 0)
	if err != nil {
		return nil, errGone
	}
	got, err := finalPath(windows.Handle(f.Fd()))
	if err != nil || !strings.EqualFold(got, base+`\`+filepath.FromSlash(p)) {
		f.Close()
		return nil, errGone
	}
	return f, nil
}

// topPath is the final path of the directory top, opened as a directory
// handle the way openIn opens a file, with no trailing separator.
func topPath(top string) (string, error) {
	name, err := windows.UTF16PtrFromString(top)
	if err != nil {
		return "", err
	}
	h, err := windows.CreateFile(name, 0, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil, windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
	if err != nil {
		return "", err
	}
	defer windows.CloseHandle(h)
	p, err := finalPath(h)
	return strings.TrimRight(p, `\`), err
}

// finalPath is the path GetFinalPathNameByHandle gives h, without its \\?\
// prefix (\\?\UNC\host\share as \\host\share).
func finalPath(h windows.Handle) (string, error) {
	buf := make([]uint16, windows.MAX_LONG_PATH)
	n, err := windows.GetFinalPathNameByHandle(h, &buf[0], uint32(len(buf)), 0)
	if err != nil {
		return "", err
	}
	if int(n) >= len(buf) {
		return "", windows.ERROR_INSUFFICIENT_BUFFER
	}
	got := windows.UTF16ToString(buf[:n])
	if u, ok := strings.CutPrefix(got, `\\?\UNC\`); ok {
		return `\\` + u, nil
	}
	return strings.TrimPrefix(got, `\\?\`), nil
}
