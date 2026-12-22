package update

import (
	"bytes"
	"crypto/sha256"
	"debug/buildinfo"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
)

// Watch sees that another rapt took the place of the one this process
// runs, as an update does under a rapt that keeps running for days. It
// looks only when asked (Replaced), one goroutine at a time.
type Watch struct {
	path, current string
	ready         chan struct{} // closed once own, seen and err are set

	own, told []byte      // the SHA-256 of this rapt, and of the one Replaced last named
	seen      os.FileInfo // path's file as last looked at
	err       error       // this rapt could not be read: nothing to compare with
}

// NewWatch watches path (Started), where the rapt that runs now, current,
// is. It reads that one in the background.
func NewWatch(path, current string) *Watch {
	w := &Watch{path: path, current: current, ready: make(chan struct{})}
	go func() {
		defer close(w.ready)
		w.own, w.seen, w.err = sum(path)
	}()
	return w
}

// Replaced reports, once for each, whether another rapt is in this one's
// place, and its version, "" unless it is a release. A file that only
// looks new (touched, the same release installed again) is none, and one
// that is gone or no whole rapt yet is looked at again the next time. An
// unchanged file costs one stat; the new rapt is read, never run.
func (w *Watch) Replaced() (to string, ok bool) {
	<-w.ready
	if w.err != nil {
		return "", false
	}
	st, err := os.Stat(w.path)
	if err != nil || os.SameFile(st, w.seen) && st.Size() == w.seen.Size() && st.ModTime().Equal(w.seen.ModTime()) {
		return "", false
	}
	to, err = VersionAt(w.path)
	if err != nil {
		return "", false
	}
	now, st, err := sum(w.path)
	if err != nil {
		return "", false
	}
	w.seen = st
	if bytes.Equal(now, w.own) || bytes.Equal(now, w.told) || to != "" && to == w.current {
		return "", false
	}
	w.told = now
	return to, true
}

// sum is the SHA-256 of the regular file at path, and that file.
func sum(path string) ([]byte, os.FileInfo, error) {
	if st, err := os.Stat(path); err != nil {
		return nil, nil, err
	} else if !st.Mode().IsRegular() {
		return nil, nil, fmt.Errorf("%s is no regular file", path)
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, nil, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, nil, err
	}
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return nil, nil, fmt.Errorf("read %s: %w", path, err)
	}
	return h.Sum(nil), st, nil
}

// mainPath is rapt's main package, which its binaries name.
const mainPath = "github.com/kubilaygulacdi/rapt/cmd/rapt"

// VersionAt is the version of the rapt at path, from what the go command
// wrote in it, "" unless it is a release's (IsRelease), so it can carry no
// text; an error if no rapt is there. Tests replace it.
var VersionAt = func(path string) (string, error) {
	b, err := buildinfo.ReadFile(path)
	if err != nil {
		return "", err
	}
	if b.Path != mainPath {
		return "", errors.New(path + " is no rapt")
	}
	if IsRelease(b.Main.Version) {
		return b.Main.Version, nil
	}
	return "", nil
}

// Started is the path this process was started at, by arg0, its first
// argument: where the one who started it, such as Claude Code, starts it
// the next time, so a package manager's symlink stays one. The running
// executable, if arg0 names another file or none.
func Started(arg0 string) (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", fmt.Errorf("find the running rapt: %w", err)
	}
	p, err := exec.LookPath(arg0)
	if err == nil {
		p, err = filepath.Abs(p)
	}
	if err != nil {
		return exe, nil
	}
	a, aerr := os.Stat(p)
	b, berr := os.Stat(exe)
	if aerr != nil || berr != nil || !os.SameFile(a, b) {
		return exe, nil
	}
	return p, nil
}
