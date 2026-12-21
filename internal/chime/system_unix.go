//go:build unix

package chime

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sync"
	"time"

	"github.com/kubilaygulacdi/rapt/internal/safefs"
)

// player is an audio player that plays a WAV file named last on its
// command line.
type player struct {
	path string
	args []string
}

// players are the ones rapt tries on goos, in order, at fixed system
// paths only: never one found through PATH or the working directory.
// PipeWire's, PulseAudio's, then ALSA's on Linux and the BSDs; macOS's own.
// One may be at several of them (/bin a link to /usr/bin): System keeps
// the first.
func players(goos string) []player {
	if goos == "darwin" {
		return []player{{"/usr/bin/afplay", nil}}
	}
	var ps []player
	for _, p := range []player{
		{"pw-play", []string{"--media-role", "Notification"}},
		{"paplay", nil},
		{"aplay", []string{"-q"}},
	} {
		for _, dir := range []string{"/usr/bin", "/bin"} {
			ps = append(ps, player{filepath.Join(dir, p.path), p.args})
		}
	}
	return ps
}

// System is the ways this system has to play the chime: its trusted audio
// players, each once however many paths lead to it, each of which plays a copy of the chime that rapt writes to
// dir (rapt's data directory, created 0700 if need be; the file 0600) the
// first time one plays. None is installed for it: with none, there is no
// way, and the caller rings the bell.
func System(dir string) []Way {
	f := &file{dir: dir}
	var ways []Way
	for _, p := range found(players(runtime.GOOS), 0) {
		ways = append(ways, f.way(p))
	}
	return ways
}

// found is the players of ps that are trusted for uid, each once: one
// whose file, its symlinks followed, an earlier one has already is left
// out, as /bin/pw-play is where /bin links to /usr/bin.
func found(ps []player, uid int) []player {
	var out []player
	seen := map[string]bool{}
	for _, p := range ps {
		real, err := filepath.EvalSymlinks(p.path)
		if err != nil || seen[real] || !trusted(p.path, uid) {
			continue
		}
		seen[real] = true
		out = append(out, p)
	}
	return out
}

// trusted reports whether path, its symlinks followed, is an executable
// regular file that uid owns, as its directory is, neither writable by
// group or others.
func trusted(path string, uid int) bool {
	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		return false
	}
	st, err := os.Stat(real)
	if err != nil || !st.Mode().IsRegular() || st.Mode().Perm()&0o111 == 0 {
		return false
	}
	dir, err := os.Stat(filepath.Dir(real))
	if err != nil {
		return false
	}
	for _, s := range []fs.FileInfo{st, dir} {
		if !safefs.OwnedBy(s, uid) || s.Mode().Perm()&0o022 != 0 {
			return false
		}
	}
	return true
}

// file is the chime's copy on disk, written once.
type file struct {
	dir  string
	once sync.Once
	path string
	err  error
}

// get writes wav to dir/chime.wav, replacing whatever is there, once.
func (f *file) get(wav []byte) (string, error) {
	f.once.Do(func() {
		if f.dir == "" {
			f.err = errors.New("no data directory")
			return
		}
		f.path, f.err = filepath.Join(f.dir, "chime.wav"), write(f.dir, wav)
	})
	return f.path, f.err
}

func write(dir string, wav []byte) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create %s: %w", dir, err)
	}
	t, err := os.CreateTemp(dir, ".chime-*") // 0600
	if err != nil {
		return fmt.Errorf("write the chime: %w", err)
	}
	_, err = t.Write(wav)
	if err = errors.Join(err, t.Close()); err == nil {
		err = os.Rename(t.Name(), filepath.Join(dir, "chime.wav"))
	}
	if err != nil {
		os.Remove(t.Name())
		return fmt.Errorf("write the chime: %w", err)
	}
	return nil
}

// way plays the chime's file with p: its output discarded, nothing on its
// standard input, in /, stopped once ctx is done.
func (f *file) way(p player) Way {
	return func(ctx context.Context, wav []byte) (func() error, error) {
		path, err := f.get(wav)
		if err != nil {
			return nil, err
		}
		cmd := exec.CommandContext(ctx, p.path, append(p.args[:len(p.args):len(p.args)], path)...)
		cmd.Dir = "/"
		cmd.WaitDelay = time.Second
		if err := cmd.Start(); err != nil {
			return nil, fmt.Errorf("run %s: %w", p.path, err)
		}
		return cmd.Wait, nil
	}
}
