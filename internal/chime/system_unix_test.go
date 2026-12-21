//go:build unix

package chime

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// TestPlayers: only absolute system paths, never a bare name PATH would
// resolve; macOS's own player there.
func TestPlayers(t *testing.T) {
	for _, goos := range []string{"linux", "darwin", "freebsd"} {
		ps := players(goos)
		if len(ps) == 0 {
			t.Errorf("%s: none", goos)
		}
		for _, p := range ps {
			if !filepath.IsAbs(p.path) || !strings.HasPrefix(p.path, "/usr/bin/") && !strings.HasPrefix(p.path, "/bin/") {
				t.Errorf("%s: %s is no system path", goos, p.path)
			}
		}
	}
	if ps := players("darwin"); ps[0].path != "/usr/bin/afplay" {
		t.Errorf("darwin: %v", ps)
	}
	if ps := players("linux"); filepath.Base(ps[0].path) != "pw-play" {
		t.Errorf("linux: %v first", ps[0])
	}
}

// TestFound: each trusted player once, in order, however many paths lead
// to its file: through a linked directory or a symlink to it; an
// untrusted or missing one is left out.
func TestFound(t *testing.T) {
	root := t.TempDir()
	os.Chmod(root, 0o755)
	usr := filepath.Join(root, "usr")
	os.Mkdir(usr, 0o755)
	os.Symlink(usr, filepath.Join(root, "bin")) // /bin -> /usr/bin
	for _, n := range []string{"cat", "paplay", "open"} {
		os.WriteFile(filepath.Join(usr, n), []byte("#!/bin/sh\n"), 0o755)
	}
	os.Chmod(filepath.Join(usr, "open"), 0o777)
	os.Symlink("cat", filepath.Join(usr, "pw-play")) // pw-play -> pw-cat
	at := func(dir, n string) player { return player{filepath.Join(root, dir, n), nil} }
	ps := []player{
		at("usr", "pw-play"), at("bin", "pw-play"), at("usr", "cat"),
		at("usr", "open"), at("usr", "none"),
		at("usr", "paplay"), at("bin", "paplay"),
	}
	var got []string
	for _, p := range found(ps, os.Getuid()) {
		got = append(got, strings.TrimPrefix(p.path, root))
	}
	if want := []string{"/usr/pw-play", "/usr/paplay"}; !slices.Equal(got, want) {
		t.Errorf("found %q, want %q", got, want)
	}
}

// TestTrusted: an executable owned by the given uid in a directory it
// owns, neither writable by others, through a symlink too; not one others
// may write, not a directory, nor a missing file, nor one another uid owns.
func TestTrusted(t *testing.T) {
	dir := t.TempDir()
	os.Chmod(dir, 0o755)
	exe := filepath.Join(dir, "player")
	os.WriteFile(exe, []byte("#!/bin/sh\n"), 0o755)
	os.Symlink(exe, filepath.Join(dir, "link"))
	open := filepath.Join(dir, "open")
	os.WriteFile(open, []byte("#!/bin/sh\n"), 0o755)
	os.Chmod(open, 0o777)
	plain := filepath.Join(dir, "plain")
	os.WriteFile(plain, nil, 0o644)
	me := os.Getuid()
	for _, c := range []struct {
		path string
		uid  int
		want bool
	}{
		{exe, me, true},
		{filepath.Join(dir, "link"), me, true},
		{exe, me + 1, false},
		{open, me, false},
		{plain, me, false},
		{dir, me, false},
		{filepath.Join(dir, "none"), me, false},
	} {
		if got := trusted(c.path, c.uid); got != c.want {
			t.Errorf("%s as %d: %v, want %v", filepath.Base(c.path), c.uid, got, c.want)
		}
	}
	os.Chmod(dir, 0o777)
	if trusted(exe, me) {
		t.Error("in a directory others may write: trusted")
	}
	os.Chmod(dir, 0o755)
}

// TestFileWay: a player gets its arguments, then the chime's file, which
// rapt wrote once, 0600 in a 0700 directory it made; it runs in /, with
// nothing to read. It never plays a sound here: the player is a script.
func TestFileWay(t *testing.T) {
	bin, data := t.TempDir(), filepath.Join(t.TempDir(), "data")
	out := filepath.Join(bin, "out")
	sh := filepath.Join(bin, "player")
	os.WriteFile(sh, []byte("#!/bin/sh\npwd > "+out+"\nfor a; do echo \"$a\" >> "+out+"; done\nwc -c < /dev/stdin >> "+out+"\n"), 0o700)
	f := &file{dir: data}
	wait, err := f.way(player{sh, []string{"-q"}})(context.Background(), WAV())
	if err != nil {
		t.Fatal(err)
	}
	if err := wait(); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(out)
	wav := filepath.Join(data, "chime.wav")
	if got, want := strings.Fields(string(b)), []string{"/", "-q", wav, "0"}; !slices.Equal(got, want) {
		t.Errorf("ran with %q, want %q", got, want)
	}
	if b, _ := os.ReadFile(wav); string(b) != string(WAV()) {
		t.Error("the file is not the chime")
	}
	for p, mode := range map[string]os.FileMode{wav: 0o600, data: 0o700} {
		if st, err := os.Stat(p); err != nil || st.Mode().Perm() != mode {
			t.Errorf("%s: %v %v, want %v", p, st.Mode(), err, mode)
		}
	}
	if _, err := (&file{}).way(player{sh, nil})(context.Background(), WAV()); err == nil {
		t.Error("no data directory: began")
	}
	if _, err := f.way(player{filepath.Join(bin, "none"), nil})(context.Background(), WAV()); err == nil {
		t.Error("no player: began")
	}
}
