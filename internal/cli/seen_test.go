package cli

import (
	"context"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/kubilaygulacdi/rapt/internal/chime"
)

// TestSeen: what I opened is kept across sessions, each thread's highest
// seq, in a 0600 file in a 0700 directory made by the first write; none
// kept yet is ok false, and an entry that is no thread id is dropped.
func TestSeen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "data", "seen.json")
	if seen, ok := loadSeen(path); ok || len(seen) != 0 {
		t.Fatalf("none kept: %v %v", seen, ok)
	}
	saveSeen(path, map[string]int{"T-7f3k9q": 2, "T-91aa2b": 1})
	saveSeen(path, map[string]int{"T-7f3k9q": 1, "T-91aa2b": 3})
	seen, ok := loadSeen(path)
	if want := map[string]int{"T-7f3k9q": 2, "T-91aa2b": 3}; !ok || !maps.Equal(seen, want) {
		t.Errorf("kept %v %v, want %v", seen, ok, want)
	}
	for p, mode := range map[string]os.FileMode{path: 0o600, filepath.Dir(path): 0o700} {
		if st, err := os.Stat(p); err != nil || st.Mode().Perm() != mode {
			t.Errorf("%s: %v %v, want %v", p, st.Mode(), err, mode)
		}
	}
	if err := os.WriteFile(path, []byte(`{"T-7f3k9q":2,"../x":9}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if seen, _ := loadSeen(path); !maps.Equal(seen, map[string]int{"T-7f3k9q": 2}) {
		t.Errorf("kept %v", seen)
	}
}

// TestOpened: opened.json keeps each document as last shown, beside
// seen.json and like it; an entry that is no message's path is dropped, and
// one that learned nothing is still kept.
func TestOpened(t *testing.T) {
	path := filepath.Join(t.TempDir(), "data", "opened.json")
	if _, ok := loadOpened(path); ok {
		t.Fatal("none kept, yet ok")
	}
	saveOpened(path, nil)
	if got, ok := loadOpened(path); !ok || len(got) != 0 {
		t.Fatalf("nothing learned: %v %v", got, ok)
	}
	const one, two = "threads/2026/T-7f3k9q/001-document.v1.md", "threads/2026/T-7f3k9q/002-document.v1.md"
	saveOpened(path, map[string]string{one: "a", "../x": "c"})
	saveOpened(path, map[string]string{one: "b", two: "a"})
	if got, _ := loadOpened(path); !maps.Equal(got, map[string]string{one: "b", two: "a"}) {
		t.Errorf("kept %v", got)
	}
	if st, err := os.Stat(path); err != nil || st.Mode().Perm() != 0o600 {
		t.Errorf("%v %v, want 0600", st, err)
	}
}

// No test plays a sound: rapt's chime never stands for the bell here
// unless a test says so.
func init() {
	newRinger = func(func(string) string) func() bool { return func() bool { return false } }
}

// TestNotifySeq: the sound, then OSC 777 on foot, urxvt and VTE terminals,
// else OSC 9; a control character in the text can't end the sequence. The
// sound is the bell, unless rapt's chime stands for it: then no bell.
func TestNotifySeq(t *testing.T) {
	for _, c := range []struct {
		env   map[string]string
		chime bool
		text  string
		want  string
	}{
		{nil, false, "core-api: needs your OK", "\a\x1b]9;rapt: core-api: needs your OK\x1b\\"},
		{map[string]string{"TERM": "foot"}, false, "core-api: new", "\a\x1b]777;notify;rapt;rapt: core-api: new\x1b\\"},
		{map[string]string{"VTE_VERSION": "7600"}, false, "a;b", "\a\x1b]777;notify;rapt;rapt: a b\x1b\\"},
		{nil, false, "x\a\x1b\\y", "\a\x1b]9;rapt: x  \\y\x1b\\"},
		{nil, true, "core-api: needs your OK", "\x1b]9;rapt: core-api: needs your OK\x1b\\"},
		{map[string]string{"TERM": "foot"}, true, "x\ay", "\x1b]777;notify;rapt;rapt: x y\x1b\\"},
	} {
		rings := 0
		was := newRinger
		newRinger = func(func(string) string) func() bool { return func() bool { rings++; return c.chime } }
		got := notifySeq(func(k string) string { return c.env[k] })(c.text)
		newRinger = was
		if got != c.want || rings != 1 {
			t.Errorf("%v chime %v %q: %q after %d rings, want %q after 1", c.env, c.chime, c.text, got, rings, c.want)
		}
	}
}

// TestRinger: rapt's ringer finds the system's ways once, at the first
// notification, not when rapt ui starts, given rapt's data directory; a
// chime plays then, and not again within the cooldown; with no way, the
// bell.
func TestRinger(t *testing.T) {
	home := t.TempDir()
	getenv := func(k string) string { return map[string]string{"RAPT_HOME": home}[k] }
	var dirs []string
	plays := 0
	r := ringer(getenv, func(dir string) []chime.Way {
		dirs = append(dirs, dir)
		return []chime.Way{func(context.Context, []byte) (func() error, error) {
			plays++
			return func() error { return nil }, nil
		}}
	})
	if len(dirs) != 0 {
		t.Fatal("looked for ways before a notification")
	}
	for range 3 {
		if !r() {
			t.Error("no chime")
		}
	}
	if want := []string{filepath.Join(home, "data")}; !slices.Equal(dirs, want) || plays != 1 {
		t.Errorf("ways found for %q, %d plays; want %q, 1", dirs, plays, want)
	}
	none := ringer(func(string) string { return "" }, func(string) []chime.Way { return nil })
	if none() {
		t.Error("no way: no bell")
	}
}

// TestTUISeen: Bora answered Ada's request. His row is new to him only
// while he has not opened the thread since Ada's request, the last message
// from her side: his own answer is not new to him.
func TestTUISeen(t *testing.T) {
	tm, thread, _, _ := reviewThread(t)
	for _, c := range []struct {
		seen int
		bold bool
	}{{0, true}, {1, false}} {
		path := dataFile(Env{Getenv: func(k string) string { return map[string]string{"RAPT_HOME": tm.homes["bora"]}[k] }}, "seen.json")
		os.Remove(path)
		saveSeen(path, map[string]int{thread: c.seen})
		bora := newTUI(t, tm, "bora")
		bora.want("○ Refund")
		// Bold, and reversed: the selected row.
		if got := strings.Contains(bora.m.View().Content, "\x1b[1;7m Refund webhook"); got != c.bold {
			t.Errorf("seen at %d: bold %v, want %v", c.seen, got, c.bold)
		}
	}
}
