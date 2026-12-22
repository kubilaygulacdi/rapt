package cli

import (
	"encoding/json"
	"errors"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"unicode"

	"github.com/kubilaygulacdi/rapt/internal/chime"
	"github.com/kubilaygulacdi/rapt/internal/config"
	"github.com/kubilaygulacdi/rapt/internal/message"
	"github.com/kubilaygulacdi/rapt/internal/safefs"
	"github.com/kubilaygulacdi/rapt/internal/tui/inbox"
)

// dataFile is name in the data directory, "" if it has none: seen.json,
// where the inbox keeps what is not new to me (inbox.Deps.Seen: by thread
// id, a seq), and opened.json, the documents it showed me
// (inbox.Deps.Opened: by hub path, a SHA-256, and again under
// inbox.ShownHeld for one held then), which an older rapt ignores.
func dataFile(env Env, name string) string {
	p, err := config.Resolve(env.Getenv)
	if err != nil {
		return ""
	}
	return filepath.Join(p.Data, name)
}

// loadSeen reads path; ok false if there is none yet, or none can be.
// Entries that are no thread id are dropped.
func loadSeen(path string) (seen map[string]int, ok bool) {
	seen, ok = loadKept[int](path)
	maps.DeleteFunc(seen, func(t string, _ int) bool { return !message.ValidThreadID(t) })
	return seen, ok
}

// loadOpened is loadSeen for opened.json; entries that are no message's
// path, after inbox.ShownHeld or not, are dropped.
func loadOpened(path string) (opened map[string]string, ok bool) {
	opened, ok = loadKept[string](path)
	maps.DeleteFunc(opened, func(p, _ string) bool {
		_, err := message.ParsePath(strings.TrimPrefix(p, inbox.ShownHeld))
		return err != nil
	})
	return opened, ok
}

// loadKept reads the JSON object at path, as loadSeen says.
func loadKept[T any](path string) (kept map[string]T, ok bool) {
	kept = map[string]T{}
	f, err := os.OpenFile(path, os.O_RDONLY|safefs.NoFollow, 0)
	if err != nil {
		return kept, path != "" && !errors.Is(err, fs.ErrNotExist)
	}
	defer f.Close()
	if _ = json.NewDecoder(f).Decode(&kept); kept == nil { // a null
		kept = map[string]T{}
	}
	return kept, true
}

// saveSeen merges got into path, each thread's highest seq (saveKept).
func saveSeen(path string, got map[string]int) {
	seen, _ := loadSeen(path)
	for t, s := range got {
		seen[t] = max(seen[t], s)
	}
	saveKept(path, seen)
}

// saveOpened merges got into path, each document as last shown (saveKept).
func saveOpened(path string, got map[string]string) {
	opened, _ := loadOpened(path)
	maps.Copy(opened, got)
	saveKept(path, opened)
}

// saveKept writes kept to path, the data directory 0700 and the file 0600,
// replaced whole.
func saveKept[T any](path string, kept map[string]T) {
	if path == "" {
		return
	}
	b, _ := json.Marshal(kept)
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
// rapt's words): its sound, then a desktop notification, OSC 777 where the
// terminal takes that one (foot, urxvt, VTE's), else OSC 9 (iTerm2,
// kitty, WezTerm, Ghostty, Windows Terminal). A terminal that knows
// neither ignores it. The sound is rapt's chime (internal/chime) where
// the system can play it, else the bell.
func notifySeq(getenv func(string) string) func(string) string {
	osc777 := getenv("VTE_VERSION") != "" || strings.HasPrefix(getenv("TERM"), "foot") || strings.HasPrefix(getenv("TERM"), "rxvt")
	ring := newRinger(getenv)
	return func(text string) string {
		text = "rapt: " + strings.Map(func(r rune) rune {
			if unicode.IsControl(r) || r == ';' && osc777 {
				return ' '
			}
			return r
		}, text)
		bell := "\a"
		if ring() {
			bell = ""
		}
		if osc777 {
			return bell + "\x1b]777;notify;rapt;" + text + "\x1b\\"
		}
		return bell + "\x1b]9;" + text + "\x1b\\"
	}
}

// newRinger is how notifySeq rings: rapt's chime through the system's
// ways (chime.System). Tests swap it for one that plays nothing.
var newRinger = func(getenv func(string) string) func() bool { return ringer(getenv, chime.System) }

// ringer starts the chime and reports whether it stands for the bell
// (chime.Player.Ring), through the ways system finds at the first
// notification, given rapt's data directory for the chime's file ("" if
// it has none).
func ringer(getenv func(string) string, system func(dir string) []chime.Way) func() bool {
	var once sync.Once
	var p *chime.Player
	return func() bool {
		once.Do(func() {
			dir := ""
			if c, err := config.Resolve(getenv); err == nil {
				dir = c.Data
			}
			p = chime.New(system(dir)...)
		})
		return p.Ring()
	}
}
