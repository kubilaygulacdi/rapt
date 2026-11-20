package ccgate

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// Settings are the directories where Claude Code reads hooks: Home, its
// user directory ($CLAUDE_CONFIG_DIR, else ~/.claude); Roots, the
// directory it runs in and its repo's top; Managed, the managed settings'
// directory ("" for none).
type Settings struct {
	Home, Managed string
	Roots         []string
}

// maxFile is the largest file Check reads; a larger one counts as holding
// a hook.
const maxFile = 1 << 20

// Check reads every settings file, plugin file, agent and skill of s that
// could hold a hook, and returns their fingerprint (names, sizes, times and
// contents) and the first that names an Elicitation hook, "" if none
// does. Its test is plain: the word Elicitation anywhere in the file.
func (s Settings) Check() (seen, hook string) {
	h := sha256.New()
	look := func(p string) {
		st, err := os.Stat(p)
		if err != nil || st.IsDir() {
			return
		}
		b, err := os.ReadFile(p)
		if err != nil || len(b) > maxFile || bytes.Contains(b, []byte("Elicitation")) {
			hook = cmp.Or(hook, p)
		}
		fmt.Fprintf(h, "%q %d %d %x\n", p, st.Size(), st.ModTime().UnixNano(), sha256.Sum256(b))
	}
	walk := func(dir string, want func(string) bool) {
		if dir == "" {
			return
		}
		_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
			switch {
			case err != nil:
				return nil
			case d.IsDir() && (d.Name() == ".git" || d.Name() == "node_modules"):
				return filepath.SkipDir
			case !d.IsDir() && want(p):
				look(p)
			}
			return nil
		})
	}
	json := func(p string) bool { return strings.HasSuffix(p, ".json") }
	// A plugin declares hooks in hooks/hooks.json or in its plugin.json,
	// which may name another file: not seen here.
	plugin := func(p string) bool {
		n := filepath.Base(p)
		return n == "plugin.json" || json(p) && filepath.Base(filepath.Dir(p)) == "hooks"
	}
	md := func(p string) bool { return strings.HasSuffix(p, ".md") }
	dirs := []string{s.Home}
	for _, r := range s.Roots {
		dirs = append(dirs, filepath.Join(r, ".claude"))
	}
	for _, d := range dirs {
		if !filepath.IsAbs(d) {
			continue
		}
		look(filepath.Join(d, "settings.json"))
		look(filepath.Join(d, "settings.local.json"))
		walk(filepath.Join(d, "agents"), md)
		walk(filepath.Join(d, "skills"), md)
	}
	if s.Home != "" {
		walk(filepath.Join(s.Home, "plugins"), plugin)
	}
	if s.Managed != "" {
		look(filepath.Join(s.Managed, "managed-settings.json"))
		walk(filepath.Join(s.Managed, "managed-settings.d"), json)
	}
	return fmt.Sprintf("%x", h.Sum(nil)), hook
}
