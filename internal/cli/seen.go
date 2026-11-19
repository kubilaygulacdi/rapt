package cli

import (
	"encoding/json"
	"errors"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"unicode"

	"github.com/kubilaygulacdi/rapt/internal/config"
	"github.com/kubilaygulacdi/rapt/internal/message"
	"github.com/kubilaygulacdi/rapt/internal/safefs"
)

// seenFile is where the inbox keeps what I opened (inbox.Deps.Seen): by
// thread id, the latest seq new to me it showed then.
func seenFile(env Env) string {
	p, err := config.Resolve(env.Getenv)
	if err != nil {
		return ""
	}
	return filepath.Join(p.Data, "seen.json")
}

// loadSeen reads path; ok false if there is none yet, or none can be.
// Entries that are no thread id are dropped.
func loadSeen(path string) (seen map[string]int, ok bool) {
	seen = map[string]int{}
	f, err := os.OpenFile(path, os.O_RDONLY|safefs.NoFollow, 0)
	if err != nil {
		return seen, path != "" && !errors.Is(err, fs.ErrNotExist)
	}
	defer f.Close()
	_ = json.NewDecoder(f).Decode(&seen)
	maps.DeleteFunc(seen, func(t string, _ int) bool { return !message.ValidThreadID(t) })
	return seen, true
}

// saveSeen merges got into path, each thread's highest seq, the data
// directory 0700 and the file 0600, replaced whole.
func saveSeen(path string, got map[string]int) {
	if path == "" {
		return
	}
	seen, _ := loadSeen(path)
	for t, s := range got {
		seen[t] = max(seen[t], s)
	}
	b, _ := json.Marshal(seen)
	if os.MkdirAll(filepath.Dir(path), 0o700) != nil {
		return
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".seen-*") // 0600
	if err != nil {
		return
	}
	_, err = f.Write(b)
	if err = errors.Join(err, f.Close()); err == nil {
		err = os.Rename(f.Name(), path)
	}
	if err != nil {
		os.Remove(f.Name())
	}
}

// notifySeq is what rapt ui writes for something new that needs me (text,
// rapt's words): the bell, then a desktop notification, OSC 777 where the
// terminal takes that one (foot, urxvt, VTE's), else OSC 9 (iTerm2,
// kitty, WezTerm, Ghostty, Windows Terminal). A terminal that knows
// neither ignores it.
func notifySeq(getenv func(string) string) func(string) string {
	osc777 := getenv("VTE_VERSION") != "" || strings.HasPrefix(getenv("TERM"), "foot") || strings.HasPrefix(getenv("TERM"), "rxvt")
	return func(text string) string {
		text = "rapt: " + strings.Map(func(r rune) rune {
			if unicode.IsControl(r) || r == ';' && osc777 {
				return ' '
			}
			return r
		}, text)
		if osc777 {
			return "\a\x1b]777;notify;rapt;" + text + "\x1b\\"
		}
		return "\a\x1b]9;" + text + "\x1b\\"
	}
}
