package cli

import (
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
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

// TestNotifySeq: the bell, then OSC 777 on foot, urxvt and VTE terminals,
// else OSC 9; a control character in the text can't end the sequence.
func TestNotifySeq(t *testing.T) {
	for _, c := range []struct {
		env  map[string]string
		text string
		want string
	}{
		{nil, "core-api: needs your OK", "\a\x1b]9;rapt: core-api: needs your OK\x1b\\"},
		{map[string]string{"TERM": "foot"}, "core-api: new", "\a\x1b]777;notify;rapt;rapt: core-api: new\x1b\\"},
		{map[string]string{"VTE_VERSION": "7600"}, "a;b", "\a\x1b]777;notify;rapt;rapt: a b\x1b\\"},
		{nil, "x\a\x1b\\y", "\a\x1b]9;rapt: x  \\y\x1b\\"},
	} {
		if got := notifySeq(func(k string) string { return c.env[k] })(c.text); got != c.want {
			t.Errorf("%v %q: %q, want %q", c.env, c.text, got, c.want)
		}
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
		path := seenFile(Env{Getenv: func(k string) string { return map[string]string{"RAPT_HOME": tm.homes["bora"]}[k] }})
		os.Remove(path)
		saveSeen(path, map[string]int{thread: c.seen})
		bora := newTUI(t, tm, "bora")
		bora.want("✓ core-api · Refund")
		// Bold, and reversed: the selected row.
		if got := strings.Contains(bora.m.View().Content, "\x1b[1;7m core-api · Refund webhook"); got != c.bold {
			t.Errorf("seen at %d: bold %v, want %v", c.seen, got, c.bold)
		}
	}
}
