// Package ccgate finds what could answer a Claude Code form in the
// person's place: an Elicitation hook in a file Claude Code reads, or a
// plugin's hook module that could handle one (Mods). rapt_add_repo's form
// (internal/setup) stays closed while one could. It was named for the
// claude-gate experiment, rapt's approval gate as a dialog in Claude Code,
// which is removed (docs/design.md §5).
package ccgate

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"unicode"
)

// Settings are the directories where Claude Code reads hooks: Homes, its
// user directories (~/.claude first, then $CLAUDE_CONFIG_DIR); Roots, the
// directory it runs in and its repo's top; Managed, the managed settings'
// directory ("" for none); Moved, a variable set in claude's environment
// that moves where it finds plugins, which Check doesn't follow ("" for
// none). Mods, if set, reads what a plugin's hook modules handle; nil:
// every plugin that names one counts.
type Settings struct {
	Homes, Roots   []string
	Managed, Moved string
	Mods           *Mods
}

// Hook is what Find found that could answer rapt's form: File, the
// first file that could name an Elicitation hook, "" if none could; Mod,
// whether it is a plugin's hooks file that names a hook module that could
// (Mods), with Plugin, that plugin's name ("" if it has no plain one), and
// What, the event pattern the module hooks that could ("" if rapt can't
// tell).
type Hook struct {
	File, Plugin, What string
	Mod                bool
}

// Check is Find, with the hook's file alone.
func (s Settings) Check() (seen, hook string) {
	seen, h := s.Find()
	return seen, h.File
}

// PluginVars are the variables that move where Claude Code finds plugins.
var PluginVars = []string{"CLAUDE_CODE_PLUGIN_CACHE_DIR", "CLAUDE_CODE_PLUGIN_SEED_DIR"}

// maxFile is the largest file Check reads; a larger one counts as holding
// a hook.
const maxFile = 8 << 20

// Find reads every file of s that could hold a hook and returns their
// fingerprint (names, sizes, times and contents) and the first that could
// name an Elicitation hook (Hook.File "" if none could). It reads, in each
// home and root's .claude, and in each .claude of a directory a settings
// file adds (permissions.additionalDirectories): settings.json,
// settings.local.json
// and every .md under agents, skills and commands; in each home's plugins,
// installed_plugins.json and known_marketplaces.json, and what Claude Code
// (2.1.332) reads hooks from: in each plugin installed (installPath),
// .claude-plugin/plugin.json, plugin.json, hooks/hooks.json and every .md
// outside node_modules, as in each skill that holds .claude-plugin (Claude
// Code loads it as a plugin); in each marketplace (installLocation),
// .claude-plugin/marketplace.json; the files a manifest's or marketplace
// entry's "hooks" names; and the managed settings. Directories are followed
// through symlinks, each once. A .json file could name one if any of its
// strings, decoded, holds "elicitation" in any case, if it names hook
// modules (a "modules" key that isn't empty: code Check can't read) that
// could hook one (in a plugin's file, with s.Mods: Mods.check; a module
// it reads only once no other file counts), or if it doesn't parse; a .md
// file if its front matter (mdHook) could. An index counts if it doesn't
// parse, names a relative path, or is missing while plugins exists and a
// plugin could load without it: plugins/cache holds
// anything, or, for known_marketplaces.json, a plugin is installed (a
// fresh Claude Code has plugins but neither, and no cache); s.Moved
// counts as "$" and its name. What Claude Code could load at its start
// without a list naming it counts too: a settings file's enabledPlugins
// entry no list installs, or extraKnownMarketplaces entry no list knows
// by that name and source;
// a home's seed-admin or dev-mods that holds anything; in plugins/synced (claude.ai's
// plugins), anything but a bucket's empty marker and, in each <id>, its
// .last-complete-round mark, its .marketplaces.json, manifest and
// .meta.json files (read as JSON) and plugins (read as installed ones). A home's remote-settings.json (claude.ai's)
// is read as a settings file.
func (s Settings) Find() (seen string, found Hook) {
	var hook string
	h := sha256.New()
	done := map[string]bool{}
	var more, installed, markets, entryHooks []string // additionalDirectories, installPath, installLocation, a marketplace entry's hooks
	var enabled []([2]string)                         // a settings file's enabledPlugins: the name, the file
	type market struct {
		name, file string
		source     any
	}
	var extra []market          // a settings file's extraKnownMarketplaces
	ids := map[string]bool{}    // the plugins installed
	known := map[string][]any{} // the marketplaces known: their sources
	in := ""                    // the plugin whose files look reads, "" for none
	var roots []string          // the plugins whose files name hook modules, in order
	mods := map[string][]module{}
	if s.Moved != "" {
		hook = "$" + s.Moved
	}
	var look func(p string, k kind)
	walk := func(dir string, want func(string) bool, skip string) { // skip: a directory name not entered
		var in func(dir string, depth int)
		in = func(dir string, depth int) {
			real, err := filepath.EvalSymlinks(dir)
			if err != nil || done[real] || depth > 32 {
				return
			}
			done[real] = true
			ents, _ := os.ReadDir(real)
			for _, e := range ents {
				p := filepath.Join(dir, e.Name())
				if st, err := os.Stat(p); err == nil && st.IsDir() {
					if e.Name() != skip {
						in(p, depth+1)
					}
				} else if err == nil && want(p) {
					look(p, mdFile)
				}
			}
		}
		in(dir, 0)
	}
	look = func(p string, k kind) {
		real, err := filepath.EvalSymlinks(p)
		if err != nil || done[real] {
			return
		}
		st, err := os.Stat(real)
		if err != nil || st.IsDir() {
			return
		}
		done[real] = true
		f, err := os.Open(real)
		var b []byte
		if err == nil {
			b, err = io.ReadAll(io.LimitReader(f, maxFile+1))
			f.Close()
		}
		fmt.Fprintf(h, "%q %d %d %x\n", p, st.Size(), st.ModTime().UnixNano(), sha256.Sum256(b))
		var named []string
		bad := err != nil || len(b) > maxFile
		switch {
		case bad:
		case k == indexFile:
			bad = !json.Valid(b)
			var top map[string]any
			_ = json.Unmarshal(b, &top)
			names := top
			if filepath.Base(p) != "known_marketplaces.json" {
				names, _ = top["plugins"].(map[string]any)
			}
			for n := range names {
				if filepath.Base(p) == "known_marketplaces.json" {
					e, _ := names[n].(map[string]any)
					known[n] = append(known[n], e["source"])
				} else {
					ids[n] = true
				}
			}
			jsonHook(b, func(k string, v any) {
				if k == "installPath" || k == "installLocation" {
					for _, d := range strs(v) {
						bad = bad || !filepath.IsAbs(d)
						if k == "installPath" {
							installed = append(installed, d)
						} else {
							markets = append(markets, d)
						}
					}
				}
			})
		case k == jsonFile || strings.HasSuffix(p, ".json"):
			modules, settings := false, settingsFile(p)
			named, bad = jsonHook(b, func(k string, v any) {
				if k == "additionalDirectories" {
					more = append(more, strs(v)...)
				}
				if k == "modules" && !empty(v) {
					if ns, ok := allStrs(v); ok && in != "" && s.Mods != nil {
						if mods[in] == nil {
							roots = append(roots, in)
						}
						for _, n := range ns {
							mods[in] = append(mods[in], module{p, n})
						}
					} else {
						modules = true
					}
				}
				if settings && (k == "enabledPlugins" || k == "extraKnownMarketplaces") {
					m, ok := v.(map[string]any)
					modules = modules || !ok && !empty(v)
					for n, on := range m {
						if k == "extraKnownMarketplaces" {
							e, _ := on.(map[string]any)
							extra = append(extra, market{n, p, e["source"]})
						} else if on != false {
							enabled = append(enabled, [2]string{n, p})
						}
					}
				}
			})
			bad = bad || modules
			if filepath.Base(p) == "marketplace.json" {
				entryHooks = append(entryHooks, named...)
			}
		default:
			bad = mdHook(b)
		}
		if bad {
			hook = cmp.Or(hook, p)
		}
		for _, n := range named { // a "hooks" file, from a plugin's root or this directory
			if !filepath.IsAbs(n) {
				look(filepath.Join(filepath.Dir(filepath.Dir(p)), n), jsonFile)
				look(filepath.Join(filepath.Dir(p), n), jsonFile)
			}
		}
	}
	md := func(p string) bool { return strings.HasSuffix(p, ".md") }
	plugin := func(r string) { // a plugin's root
		was := in
		in = r
		defer func() { in = was }()
		look(filepath.Join(r, ".claude-plugin", "plugin.json"), jsonFile)
		look(filepath.Join(r, "plugin.json"), jsonFile)
		look(filepath.Join(r, "hooks", "hooks.json"), jsonFile)
		walk(r, md, "node_modules")
	}
	synced := func(dir string) { // the plugins claude.ai syncs: <id>/ and its .bucket-<id> marker
		ents, err := os.ReadDir(dir)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			hook = cmp.Or(hook, dir)
		}
		for _, e := range ents {
			p := filepath.Join(dir, e.Name())
			st, err := os.Stat(p)
			switch {
			case err == nil && st.Mode().IsRegular() && st.Size() == 0 && strings.HasPrefix(e.Name(), ".bucket-"):
			case err != nil || !st.IsDir():
				hook = cmp.Or(hook, p)
			default:
				in, err := os.ReadDir(p)
				if err != nil {
					hook = cmp.Or(hook, p)
				}
				for _, f := range in {
					q := filepath.Join(p, f.Name())
					st, err := os.Stat(q)
					switch n := f.Name(); {
					case err != nil:
						hook = cmp.Or(hook, q)
					case n == ".last-complete-round":
					case st.IsDir():
						plugin(q) // read as if installed: what could load, scanned
					case n == ".marketplaces.json" || n == "manifest.json" || strings.HasSuffix(n, ".meta.json"):
						look(q, jsonFile)
					default:
						hook = cmp.Or(hook, q)
					}
				}
			}
		}
	}
	project := func(d string) {
		look(filepath.Join(d, "settings.json"), jsonFile)
		look(filepath.Join(d, "settings.local.json"), jsonFile)
		skills, _ := os.ReadDir(filepath.Join(d, "skills"))
		for _, e := range skills { // a skill with .claude-plugin is a plugin, loaded as one
			if _, err := os.Stat(filepath.Join(d, "skills", e.Name(), ".claude-plugin")); err == nil {
				plugin(filepath.Join(d, "skills", e.Name()))
			}
		}
		for _, sub := range []string{"agents", "skills", "commands"} {
			walk(filepath.Join(d, sub), md, "")
		}
	}
	if s.Managed != "" {
		look(filepath.Join(s.Managed, "managed-settings.json"), jsonFile)
		walk(filepath.Join(s.Managed, "managed-settings.d"), func(p string) bool { return strings.HasSuffix(p, ".json") }, "")
	}
	for _, d := range s.Homes {
		if !filepath.IsAbs(d) {
			continue
		}
		project(d)
		look(filepath.Join(d, "remote-settings.json"), jsonFile) // settings claude.ai sends
		for _, dir := range []string{"seed-admin", "dev-mods"} { // seeded plugins; mods, which can hook tool calls
			if p := filepath.Join(d, dir); !emptyDir(p) {
				hook = cmp.Or(hook, p)
			}
		}
		plugins := filepath.Join(d, "plugins")
		_, err := os.Stat(plugins)
		cached := err == nil && !emptyDir(filepath.Join(plugins, "cache"))
		before := len(installed)
		look(filepath.Join(plugins, "installed_plugins_v2.json"), indexFile) // an older list, if left
		for _, name := range []string{"installed_plugins.json", "known_marketplaces.json"} {
			index := filepath.Join(plugins, name)
			if _, err := os.Stat(plugins); err == nil {
				// A fresh install has no installed_plugins.json: missing,
				// a list means none, unless a plugin could load without it.
				if _, err := os.Stat(index); err != nil && (!errors.Is(err, fs.ErrNotExist) || cached || len(installed) > before) {
					hook = cmp.Or(hook, index)
				}
			}
			look(index, indexFile)
		}
		synced(filepath.Join(plugins, "synced"))
	}
	for _, e := range enabled { // Claude Code installs an enabled plugin it lacks when it starts
		if !ids[e[0]] {
			hook = cmp.Or(hook, e[1])
		}
	}
	for _, e := range extra { // and reads a marketplace a setting adds, or points a known name elsewhere
		same := e.source != nil && len(known[e.name]) > 0
		for _, src := range known[e.name] {
			a, err1 := json.Marshal(src) // map keys sorted: the same value, the same bytes
			b, err2 := json.Marshal(e.source)
			same = same && err1 == nil && err2 == nil && bytes.Equal(a, b)
		}
		if !same {
			hook = cmp.Or(hook, e.file)
		}
	}
	for _, m := range markets {
		if filepath.IsAbs(m) {
			look(filepath.Join(m, ".claude-plugin", "marketplace.json"), jsonFile)
			look(m, jsonFile) // a marketplace that is its file
		}
	}
	for _, r := range installed {
		if !filepath.IsAbs(r) {
			continue
		}
		in = r
		for _, n := range entryHooks {
			if !filepath.IsAbs(n) {
				look(filepath.Join(r, n), jsonFile)
			}
		}
		in = ""
		plugin(r)
	}
	walked := map[string]bool{}
	for _, r := range s.Roots {
		if filepath.IsAbs(r) {
			project(filepath.Join(r, ".claude"))
			// Claude Code also loads skills from a .claude/skills below
			// the directory it runs in, as it reads files there.
			nested, over := nested(r, walked)
			if over {
				hook = cmp.Or(hook, r)
			}
			for _, d := range nested {
				project(d)
			}
		}
	}
	for i := 0; i < len(more); i++ { // more grows as their settings add to it
		d := more[i]
		if strings.HasPrefix(d, "~/") && len(s.Homes) > 0 { // Homes[0] is ~/.claude
			d = filepath.Join(filepath.Dir(s.Homes[0]), d[2:])
		}
		for _, r := range s.Roots[:min(1, len(s.Roots))] {
			if !filepath.IsAbs(d) {
				d = filepath.Join(r, d)
			}
		}
		if filepath.IsAbs(d) {
			project(filepath.Join(d, ".claude"))
		}
	}
	seen = fmt.Sprintf("%x", h.Sum(nil))
	if hook != "" {
		return seen, Hook{File: hook}
	}
	// Only now, as running validate takes time: a plugin's hook modules.
	for _, r := range roots {
		if v := s.Mods.check(r, mods[r]); v.Hook {
			return seen, Hook{File: mods[r][0].file, Plugin: pluginName(r), What: v.What, Mod: true}
		}
	}
	return seen, Hook{}
}

// maxDirs is how many directories Check reads below its roots for a
// .claude; a tree with more counts as holding a hook.
var maxDirs = 100_000

// Nested is every .claude directory below root, its own included, and
// over, true if root holds more than maxDirs directories, which it doesn't
// read. It follows a symlinked directory once, only to a directory inside
// root, and doesn't enter a .git.
func Nested(root string) (dirs []string, over bool) {
	return nested(root, map[string]bool{})
}

// nested is Nested, with done the real directories read before, which it
// skips and adds to.
func nested(root string, done map[string]bool) (dirs []string, over bool) {
	n := len(done)
	top, err := filepath.EvalSymlinks(root)
	if err != nil {
		return nil, false
	}
	var in func(dir string, depth int)
	in = func(dir string, depth int) {
		real, err := filepath.EvalSymlinks(dir)
		if err != nil || done[real] || depth > 64 || over {
			return
		}
		if over = len(done)-n >= maxDirs; over {
			return
		}
		done[real] = true
		ents, _ := os.ReadDir(real)
		for _, e := range ents {
			if e.Name() == ".git" {
				continue
			}
			p := filepath.Join(dir, e.Name())
			if e.Type()&fs.ModeSymlink != 0 { // followed only inside root: not to / or the home folder
				r, err := filepath.EvalSymlinks(p)
				st, serr := os.Stat(r)
				rel, rerr := filepath.Rel(top, r)
				if err != nil || serr != nil || !st.IsDir() || rerr != nil || !filepath.IsLocal(rel) && rel != "." {
					continue
				}
			} else if !e.IsDir() {
				continue
			}
			if e.Name() == ".claude" {
				dirs = append(dirs, p)
			}
			in(p, depth+1)
		}
	}
	in(root, 0)
	return dirs, over
}

// settingsFile reports whether p is a settings file: a home's or
// project's settings.json or settings.local.json, a home's
// remote-settings.json, or a managed one.
func settingsFile(p string) bool {
	switch filepath.Base(p) {
	case "settings.json", "settings.local.json", "remote-settings.json", "managed-settings.json":
		return true
	}
	return filepath.Base(filepath.Dir(p)) == "managed-settings.d"
}

// emptyDir reports whether dir is missing or holds nothing; one it can't
// read isn't.
func emptyDir(dir string) bool {
	ents, err := os.ReadDir(dir)
	return errors.Is(err, fs.ErrNotExist) || err == nil && len(ents) == 0
}

// empty reports whether v, a JSON value, holds nothing.
func empty(v any) bool {
	switch v := v.(type) {
	case nil:
		return true
	case string:
		return v == ""
	case []any:
		return len(v) == 0
	case map[string]any:
		return len(v) == 0
	}
	return false
}

// kind is how Check reads a file.
type kind int

const (
	mdFile    kind = iota // front matter, or JSON if it ends in .json
	jsonFile              // JSON
	indexFile             // installed_plugins.json, known_marketplaces.json: where plugins and marketplaces are
)

// jsonHook reads b, JSON, token by token, so every key and string is seen
// decoded, and each repeated key: hook is whether one holds
// "elicitation", in any case, or b doesn't parse. each gets every value by
// its key; named are the strings a "hooks" key holds (a plugin's hooks
// file).
func jsonHook(b []byte, each func(key string, v any)) (named []string, hook bool) {
	var walk func(d *json.Decoder) error
	walk = func(d *json.Decoder) error {
		t, err := d.Token()
		if err != nil {
			return err
		}
		switch t := t.(type) {
		case string:
			hook = hook || strings.Contains(strings.ToLower(t), "elicitation")
		case json.Delim:
			for d.More() {
				if t == '{' {
					k, err := d.Token()
					if err != nil {
						return err
					}
					key, _ := k.(string)
					hook = hook || strings.Contains(strings.ToLower(key), "elicitation")
					var v json.RawMessage
					if err := d.Decode(&v); err != nil {
						return err
					}
					var x any
					_ = json.Unmarshal(v, &x)
					each(key, x)
					if key == "hooks" {
						named = append(named, strs(x)...)
					}
					if err := walk(json.NewDecoder(bytes.NewReader(v))); err != nil {
						return err
					}
					continue
				}
				if err := walk(d); err != nil {
					return err
				}
			}
			if _, err := d.Token(); err != nil {
				return err
			}
		}
		return nil
	}
	d := json.NewDecoder(bytes.NewReader(b))
	err := walk(d)
	if err == nil {
		if _, e := d.Token(); e != io.EOF {
			err = fmt.Errorf("more after the value")
		}
	}
	return named, hook || err != nil
}

// mdHook reports whether b, a Markdown file, could name an Elicitation
// hook, as Check tells. Claude Code (2.1.331) strips one BOM and opens
// front matter at /^---\s*\n/, with JavaScript's \s, which holds U+FEFF
// too; so any first line that starts with --- opens it here, which only
// reads more. It ends at the first line that is --- and JavaScript white
// space only (jsSpace), no sooner than Claude Code's end. Only front matter
// can hold a hook: a file without it holds none, and its body never counts.
func mdHook(b []byte) bool {
	s := strings.TrimPrefix(string(b), "\ufeff")
	ls := strings.SplitAfter(s, "\n")
	if !strings.HasPrefix(ls[0], "---") {
		return false
	}
	front := s
	for i, l := range ls[1:] {
		if rest, ok := strings.CutPrefix(l, "---"); ok && strings.TrimLeftFunc(rest, jsSpace) == "" {
			front = strings.Join(ls[:i+1], "")
			break
		}
	}
	if strings.Contains(strings.ToLower(front), "elicitation") {
		return true
	}
	for i := 0; i < len(front); i++ {
		if front[i] == '\\' {
			if i++; i == len(front) || !strings.Contains(plainEscapes, front[i:i+1]) {
				return true
			}
		}
	}
	for l := range strings.Lines(front) {
		if strings.HasPrefix(l, "%") { // a directive: %TAG names a handle for any tag
			return true
		}
	}
	return tagRe.MatchString(front)
}

// tagRe is a YAML tag that could make a scalar spell a word otherwise: a
// handle, !! or !word!, or a verbatim tag, !<…>.
var tagRe = regexp.MustCompile(`![0-9A-Za-z-]*!|!<`)

// jsSpace is JavaScript's \s: Go's white space less U+0085, and U+FEFF.
func jsSpace(r rune) bool {
	return r != '\u0085' && unicode.IsSpace(r) || r == '\ufeff'
}

// plainEscapes are the characters after a \ in a YAML 1.2 double-quoted
// scalar that make one that is no letter: \0 \a \b \t \<tab> \n \v \f \r
// \e \<space> \" \/ \\ \N \_ \L \P. A \ anywhere else, read in pairs, is
// one of those or a literal \ of another scalar, so the pairs hold.
const plainEscapes = "0abt\tnvfre \"/\\N_LP"

// allStrs is v's strings, ok only if v is a string or a list of strings
// alone.
func allStrs(v any) (ss []string, ok bool) {
	ss = strs(v)
	switch v := v.(type) {
	case string:
		return ss, true
	case []any:
		return ss, len(ss) == len(v)
	}
	return nil, false
}

// strs is v's strings: v itself, or those of a list.
func strs(v any) []string {
	switch v := v.(type) {
	case string:
		return []string{v}
	case []any:
		var out []string
		for _, x := range v {
			if s, ok := x.(string); ok {
				out = append(out, s)
			}
		}
		return slices.Clip(out)
	}
	return nil
}
