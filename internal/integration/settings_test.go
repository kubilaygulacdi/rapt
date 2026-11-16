package integration

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A user's settings file, laid out with 4 spaces, its keys in no order.
const userSettings = `{
    "theme": "dark",
    "permissions": {
        "allow": ["Bash(go test *)", "Bash(a && b)"],
        "deny": ["Read(./.env)"]
    },
    "env": {"EDITOR": "vim"}
}
`

func TestEdit(t *testing.T) {
	o, err := parse([]byte(userSettings))
	if err != nil {
		t.Fatal(err)
	}
	add := func(e string) func(json.RawMessage) (json.RawMessage, error) {
		return func(raw json.RawMessage) (json.RawMessage, error) {
			l, err := strs(raw)
			return marshal(append(l, e)), err
		}
	}
	for path, e := range map[string]string{"permissions.deny": "Read(//home/ada/.config/poke/**)", "sandbox.filesystem.denyRead": "/home/ada/.config/poke"} {
		if err := edit(o, path, add(e)); err != nil {
			t.Fatal(err)
		}
	}
	edit(o, "sandbox.enabled", func(json.RawMessage) (json.RawMessage, error) { return marshal(true), nil })
	got := string(format(o, []byte(userSettings)))
	want := `{
    "theme": "dark",
    "permissions": {
        "allow": [
            "Bash(go test *)",
            "Bash(a && b)"
        ],
        "deny": [
            "Read(./.env)",
            "Read(//home/ada/.config/poke/**)"
        ]
    },
    "env": {
        "EDITOR": "vim"
    },
    "sandbox": {
        "filesystem": {
            "denyRead": [
                "/home/ada/.config/poke"
            ]
        },
        "enabled": true
    }
}
`
	if got != want {
		t.Fatalf("after the edits:\n%s\nwant\n%s", got, want)
	}
	if string(lookup(o, "sandbox.enabled")) != "true" || lookup(o, "sandbox.nope") != nil || lookup(o, "theme.x") != nil {
		t.Errorf("lookup: %s %s %s", lookup(o, "sandbox.enabled"), lookup(o, "sandbox.nope"), lookup(o, "theme.x"))
	}

	// Deleting the last entry of what poke made drops the emptied objects.
	for _, path := range []string{"sandbox.filesystem.denyRead", "sandbox.enabled"} {
		edit(o, path, func(json.RawMessage) (json.RawMessage, error) { return nil, nil })
	}
	if _, ok := o.vals["sandbox"]; ok {
		t.Errorf("an empty sandbox object stayed: %s", o.raw())
	}

	// A value of the wrong type, or a file that is not one JSON object, is refused.
	if err := edit(o, "theme.x", add("y")); err == nil || !strings.Contains(err.Error(), "theme: it is not a JSON object") {
		t.Errorf("edit inside a string: %v", err)
	}
	if err := edit(o, "env", add("y")); err == nil || !strings.Contains(err.Error(), "not a list of strings") {
		t.Errorf("a list edit of an object: %v", err)
	}
	for _, bad := range []string{`{"a": 1,}`, `{"a": 1} {}`, `{"a": 1, "a": 2}`, `[]`, `{"a": 1`, "// comment\n{}"} {
		if _, err := parse([]byte(bad)); err == nil {
			t.Errorf("parse(%q) took it", bad)
		}
	}
	if o, err := parse([]byte(" \n")); err != nil || len(o.keys) != 0 {
		t.Errorf("parse of a blank file: %v %v", o, err)
	}
}

func TestDiff(t *testing.T) {
	var a strings.Builder
	a.WriteString("{\n")
	for i := range 12 {
		fmt.Fprintf(&a, "  \"k%d\": %d,\n", i, i)
	}
	a.WriteString("  \"last\": 0\n}\n")
	b := strings.Replace(strings.Replace(a.String(), "\"k1\": 1", "\"k1\": 10", 1), "\"last\": 0\n", "\"last\": 0,\n  \"new\": 1\n", 1)
	want := `  {
    "k0": 0,
-   "k1": 1,
+   "k1": 10,
    "k2": 2,
    "k3": 3,
    "k4": 4,
  …
    "k9": 9,
    "k10": 10,
    "k11": 11,
-   "last": 0
+   "last": 0,
+   "new": 1
  }
`
	if got := diff([]byte(a.String()), []byte(b)); got != want {
		t.Errorf("diff:\n%s\nwant\n%s", got, want)
	}
	if got := diff(nil, []byte("{}\n")); got != "+ {}\n" {
		t.Errorf("diff from nothing: %q", got)
	}
}

func TestBackup(t *testing.T) {
	dir := t.TempDir()
	real, link := filepath.Join(dir, "dotfiles", "settings.json"), filepath.Join(dir, "settings.json")
	if err := os.MkdirAll(filepath.Dir(real), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(real, []byte("{}\n"), 0o640); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	if err := backup(link, []byte("{\"x\": 1}\n"), []byte("{\"y\": 2}\n")); err == nil || !strings.Contains(err.Error(), "it changed since poke read it") {
		t.Fatalf("backup over a changed file: %v", err)
	}
	if err := backup(link, []byte("{}\n"), []byte("{\"y\": 2}\n")); err != nil {
		t.Fatal(err)
	}
	baks, _ := filepath.Glob(link + ".poke-backup-*")
	if len(baks) != 1 {
		t.Fatalf("backups %v, want one next to %s", baks, link)
	}
	for p, want := range map[string]string{real: "{\"y\": 2}\n", baks[0]: "{}\n"} {
		if b, err := os.ReadFile(p); err != nil || string(b) != want {
			t.Errorf("%s holds %q (%v), want %q", p, b, err, want)
		}
	}
	st, err := os.Lstat(link)
	if err != nil || st.Mode()&os.ModeSymlink == 0 {
		t.Errorf("%s is no longer a symlink: %v %v", link, st.Mode(), err)
	}
	for p, want := range map[string]os.FileMode{real: 0o640, baks[0]: 0o600} {
		if st, err := os.Stat(p); err != nil || st.Mode().Perm() != want {
			t.Errorf("%s: mode %v (%v), want %v", p, st.Mode().Perm(), err, want)
		}
	}
	if err := backup(filepath.Join(dir, "new", "settings.json"), nil, []byte("{}\n")); err != nil {
		t.Errorf("backup of a new file: %v", err)
	}
	if baks, _ := filepath.Glob(filepath.Join(dir, "new", "*.poke-backup-*")); len(baks) != 0 {
		t.Errorf("a new file got backups %v", baks)
	}
}
