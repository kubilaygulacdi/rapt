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
// (GetFinalPathNameByHandle) must be <top>\<p>, so a directory swapped
// for a link after the folder was listed fails the open instead of
// leading elsewhere. A directory on the way that holds a .git entry, a
// submodule or a repository inside the folder, is errNested; any other
// failure is errGone.
func openIn(top, p string) (*os.File, error) {
	real, err := filepath.EvalSymlinks(top)
	if err != nil {
		return nil, errGone
	}
	segs := strings.Split(p, "/")
	cur := real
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
	want := filepath.Join(real, filepath.FromSlash(p))
	f, err := os.OpenFile(want, os.O_RDONLY|safefs.NoFollow, 0)
	if err != nil {
		return nil, errGone
	}
	buf := make([]uint16, windows.MAX_LONG_PATH)
	n, err := windows.GetFinalPathNameByHandle(windows.Handle(f.Fd()), &buf[0], uint32(len(buf)), 0)
	got := ""
	if err == nil && int(n) < len(buf) {
		got = windows.UTF16ToString(buf[:n])
	}
	if u, ok := strings.CutPrefix(got, `\\?\UNC\`); ok {
		got = `\\` + u
	} else {
		got = strings.TrimPrefix(got, `\\?\`)
	}
	if got == "" || !strings.EqualFold(got, want) {
		f.Close()
		return nil, errGone
	}
	return f, nil
}
