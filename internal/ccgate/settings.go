package ccgate

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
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
// directory ("" for none).
type Settings struct {
	Homes, Roots []string
	Managed      string
}

// maxFile is the largest file Check reads; a larger one counts as holding
// a hook.
const maxFile = 8 << 20

// Check reads every file of s that could hold a hook and returns their
// fingerprint (names, sizes, times and contents) and the first that could
// name an Elicitation hook, "" if none could. It reads, in each home and
// root's .claude, and in each .claude of a directory a settings file adds
// (permissions.additionalDirectories): settings.json, settings.local.json
// and every .md under agents, skills and commands; in each home's
// plugins, outside node_modules, the files Claude Code reads a plugin's
// hooks from (pluginFile) and the file a plugin's "hooks" names; and the
// managed settings. Directories are followed through symlinks, each
// once. A .json file could name one if any of its strings, decoded, holds
// "elicitation" in any case, or if it doesn't parse; a .md file if it holds
// that word, or its front matter (mdHook) holds what could spell it
// otherwise: a YAML escape other than those of plainEscapes (\x, \u, \U
// spell letters, a \ before a line break joins two lines' words), a YAML
// tag (!!, !word!, !<…>) or a directive (a line starting with %). Another
// file a plugin names is read as JSON.
func (s Settings) Check() (seen, hook string) {
	h := sha256.New()
	done := map[string]bool{}
	var more []string // additionalDirectories
	var look func(p string, asJSON bool)
	look = func(p string, asJSON bool) {
		real, err := filepath.EvalSymlinks(p)
		if err != nil || done[real] {
			return
		}
		done[real] = true
		st, err := os.Stat(real)
		if err != nil || st.IsDir() {
			return
		}
		f, err := os.Open(real)
		var b []byte
		if err == nil {
			b, err = io.ReadAll(io.LimitReader(f, maxFile+1))
			f.Close()
		}
		fmt.Fprintf(h, "%q %d %d %x\n", p, st.Size(), st.ModTime().UnixNano(), sha256.Sum256(b))
		var named []string
		bad := err != nil || len(b) > maxFile
		if !bad && (asJSON || strings.HasSuffix(p, ".json")) {
			named, bad = jsonHook(b, func(k string, v any) {
				if k == "additionalDirectories" {
					more = append(more, strs(v)...)
				}
			})
		} else if !bad {
			bad = mdHook(b)
		}
		if bad {
			hook = cmp.Or(hook, p)
		}
		for _, n := range named { // a plugin's "hooks" file, from its root or this directory
			if !filepath.IsAbs(n) {
				look(filepath.Join(filepath.Dir(filepath.Dir(p)), n), true)
				look(filepath.Join(filepath.Dir(p), n), true)
			}
		}
	}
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
				if st, err := os.Stat(p); err == nil && st.IsDir() && e.Name() != skip {
					in(p, depth+1)
				} else if err == nil && want(p) { // look skips a directory
					look(p, false)
				}
			}
		}
		in(dir, 0)
	}
	md := func(p string) bool { return strings.HasSuffix(p, ".md") }
	project := func(d string) {
		look(filepath.Join(d, "settings.json"), true)
		look(filepath.Join(d, "settings.local.json"), true)
		for _, sub := range []string{"agents", "skills", "commands"} {
			walk(filepath.Join(d, sub), md, "")
		}
	}
	if s.Managed != "" {
		look(filepath.Join(s.Managed, "managed-settings.json"), true)
		walk(filepath.Join(s.Managed, "managed-settings.d"), func(p string) bool { return strings.HasSuffix(p, ".json") }, "")
	}
	for _, d := range s.Homes {
		if filepath.IsAbs(d) {
			project(d)
			plugins := filepath.Join(d, "plugins")
			walk(plugins, func(p string) bool { return pluginFile(plugins, p) }, "node_modules")
		}
	}
	for _, r := range s.Roots {
		if filepath.IsAbs(r) {
			project(filepath.Join(r, ".claude"))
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
	return fmt.Sprintf("%x", h.Sum(nil)), hook
}

// pluginFile reports whether Check reads p, a file under plugins. Claude
// Code (2.1.332) reads a plugin's hooks from its .claude-plugin/plugin.json,
// a plugin.json at its root and its hooks/hooks.json (and the files its
// "hooks" names, which Check follows), and its agents', skills' and
// commands' front matter; a marketplace's .claude-plugin/marketplace.json
// can hold a plugin's hooks too. Any other file, a package's tsconfig.json
// with comments say, holds none.
func pluginFile(plugins, p string) bool {
	rel, err := filepath.Rel(plugins, p)
	if err != nil {
		return false
	}
	parts := strings.Split(rel, string(filepath.Separator))
	base, dirs := parts[len(parts)-1], parts[:len(parts)-1]
	dir := ""
	if len(dirs) > 0 {
		dir = dirs[len(dirs)-1]
	}
	switch {
	case strings.HasSuffix(base, ".json"):
		return base == "plugin.json" || dir == ".claude-plugin" && base == "marketplace.json" || dir == "hooks" && base == "hooks.json"
	case strings.HasSuffix(base, ".md"):
		return slices.ContainsFunc(dirs, func(d string) bool { return d == "agents" || d == "skills" || d == "commands" })
	}
	return false
}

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
// space only (jsSpace), no sooner than Claude Code's end.
func mdHook(b []byte) bool {
	s := strings.TrimPrefix(string(b), "\ufeff")
	if strings.Contains(strings.ToLower(s), "elicitation") {
		return true
	}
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
