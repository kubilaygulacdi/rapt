package ccgate

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/kubilaygulacdi/rapt/internal/proctree"
)

// Mods tells whether a plugin's hook modules (a hooks file's "modules":
// JavaScript Claude Code loads, a "mod") could answer rapt's dialog. Only
// an Elicitation or ElicitationResult hook can answer an MCP elicitation,
// and a mod handles one only as a settings hook event, with the classic.
// prefix (classic.Elicitation, or a pattern such as classic.*). rapt can't
// read the JavaScript; Claude Code can, without running it: 'claude plugin
// validate --json <plugin>' lists each module's hooks. A module counts as
// a hook if a pattern it hooks could match either event (elicits), if its
// path leaves the plugin's folder, if the report lists no hooks for it, or if validate fails, times out or can't
// run. The verdict is kept in Cache by the plugin's files (every file's
// name and contents), the modules named and the claude run, so a changed
// plugin, or another claude, is validated again.
type Mods struct {
	// Claude is the absolute path of the claude whose validate runs; ""
	// for none: every module counts.
	Claude string
	// Cache is a directory in rapt's data directory, where verdicts are
	// kept (0700, its files 0600); "" keeps none.
	Cache string
	// Timeout is how long validate may run, validateFor if 0.
	Timeout time.Duration
}

// validateFor is how long 'claude plugin validate' may run by default: it
// takes about a second.
const validateFor = 30 * time.Second

// maxPlugin is the most of a plugin's files Mods reads for its
// fingerprint; a plugin with more counts, unvalidated. maxReport is the
// most of validate's output it reads.
const (
	maxPlugin = 256 << 20
	maxFiles  = 50_000
	maxReport = 16 << 20
)

// module is a hook module a plugin's JSON file names: that file, and the
// module as written there.
type module struct{ file, name string }

// verdict is whether a plugin's modules could answer rapt's dialog, and
// What: the event pattern a module hooks that could ("" if rapt can't
// tell). Kept as JSON in Mods.Cache.
type verdict struct {
	Hook bool   `json:"hook"`
	What string `json:"what"`
}

// report is the part of 'claude plugin validate --json' Mods reads: each
// file it validated, and the modules that file names with what they hook.
type report struct {
	Manifest *section  `json:"manifest"`
	Contents []section `json:"contents"`
}

type section struct {
	File    string `json:"file"`
	Modules []struct {
		Module string `json:"module"`
		Uses   *struct {
			Events *[]any `json:"events"`
		} `json:"uses"`
		Hooks []struct {
			Pattern any `json:"pattern"`
		} `json:"hooks"`
	} `json:"modules"`
}

// check is the verdict on the modules mods of the plugin at root: kept, or
// validated now.
func (m *Mods) check(root string, mods []module) verdict {
	can := verdict{Hook: true}
	if m == nil || !filepath.IsAbs(m.Claude) || !filepath.IsAbs(root) {
		return can
	}
	sum, ok := pluginSum(root)
	if !ok {
		return can
	}
	for _, x := range mods { // a module outside the plugin isn't in its fingerprint
		rel, err := filepath.Rel(root, filepath.Join(filepath.Dir(x.file), x.name))
		if filepath.IsAbs(x.name) || err != nil || !filepath.IsLocal(rel) {
			return can
		}
	}
	key := sha256.New()
	fmt.Fprintf(key, "rapt plugin mods 2\n%q\n%q\n%s\n", root, m.Claude, sum)
	// The claude run: its real path, size and time, and its directory's
	// time, which an update that replaces a wrapper script's target there
	// changes too. A claude that is a wrapper running a program elsewhere,
	// changed in place without touching either, keeps the verdict of the
	// one before until the plugin changes.
	if real, err := filepath.EvalSymlinks(m.Claude); err == nil {
		if st, err := os.Stat(real); err == nil {
			fmt.Fprintf(key, "%q %d %d\n", real, st.Size(), st.ModTime().UnixNano())
		}
		if st, err := os.Stat(filepath.Dir(real)); err == nil {
			fmt.Fprintf(key, "dir %d\n", st.ModTime().UnixNano())
		}
	}
	names := make([]string, 0, len(mods))
	for _, x := range mods {
		names = append(names, fmt.Sprintf("%q %q", x.file, x.name))
	}
	slices.Sort(names)
	fmt.Fprintln(key, strings.Join(names, "\n"))
	name := ""
	if filepath.IsAbs(m.Cache) {
		name = filepath.Join(m.Cache, fmt.Sprintf("%x.json", key.Sum(nil)))
		if v, ok := kept(name); ok {
			return v
		}
	}
	out, ok := m.validate(root)
	if !ok { // not run to its end: not kept, run again next time
		return can
	}
	v := judge(out, mods)
	if name != "" {
		keep(name, v)
	}
	return v
}

// validate runs 'claude plugin validate --json root' and returns its
// output; ok false if it didn't run to its end (it couldn't start, timed
// out, was killed, or wrote too much). Exit status 1 is a validation
// error, such as a reserved plugin name, and still reports the modules.
func (m *Mods) validate(root string) (out []byte, ok bool) {
	ctx, cancel := context.WithTimeout(context.Background(), cmp.Or(m.Timeout, validateFor))
	defer cancel()
	cmd := exec.CommandContext(ctx, m.Claude, "plugin", "validate", "--json", root)
	cmd.Dir = root
	cmd.Env = append(os.Environ(), "CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1")
	var stdout limited
	stdout.max = maxReport
	cmd.Stdout, cmd.Stderr = &stdout, io.Discard
	tree, err := proctree.Start(cmd, proctree.Options{Group: true, Grace: time.Second})
	if err != nil {
		return nil, false
	}
	err = cmd.Wait()
	tree.Close()
	var exit *exec.ExitError
	switch {
	case ctx.Err() != nil || stdout.over:
		return nil, false
	case err == nil:
	case errors.As(err, &exit) && exit.ExitCode() == 1:
	default:
		return nil, false
	}
	return stdout.Bytes(), true
}

// limited keeps what is written to it up to max bytes, and notes more.
type limited struct {
	bytes.Buffer
	max  int
	over bool
}

func (l *limited) Write(p []byte) (int, error) {
	if l.Len()+len(p) > l.max {
		l.over = true
		return 0, fmt.Errorf("more than %d bytes", l.max)
	}
	return l.Buffer.Write(p)
}

// judge is the verdict validate's output out gives on mods: a module it
// reports nothing for, or out unread, counts.
func judge(out []byte, mods []module) verdict {
	var r report
	if err := json.Unmarshal(out, &r); err != nil {
		return verdict{Hook: true}
	}
	secs := r.Contents
	if r.Manifest != nil {
		secs = append(secs, *r.Manifest)
	}
	for _, x := range mods {
		found := false
		for _, s := range secs {
			if !sameFile(s.File, x.file) {
				continue
			}
			for _, md := range s.Modules {
				if md.Module != x.name || md.Uses == nil || md.Uses.Events == nil {
					continue
				}
				found = true
				pats := slices.Clone(*md.Uses.Events)
				for _, h := range md.Hooks {
					pats = append(pats, h.Pattern)
				}
				for _, p := range pats {
					s, ok := p.(string)
					if !ok {
						return verdict{Hook: true}
					}
					if elicits(s) {
						return verdict{Hook: true, What: plainPattern(s)}
					}
				}
			}
		}
		if !found {
			return verdict{Hook: true}
		}
	}
	return verdict{}
}

// sameFile reports whether a and b, absolute paths, name the same file.
func sameFile(a, b string) bool {
	if !filepath.IsAbs(a) || !filepath.IsAbs(b) {
		return false
	}
	ra, err1 := filepath.EvalSymlinks(a)
	rb, err2 := filepath.EvalSymlinks(b)
	return err1 == nil && err2 == nil && ra == rb
}

// events are the namespaces of mod events rapt knows (Claude Code 2.1.337),
// none of which holds a settings hook event: "tool.*" can't match one.
var events = []string{"agent", "command", "session", "tool", "turn", "ui"}

// elicits reports whether p, an event pattern a mod hooks, could match
// classic.Elicitation or classic.ElicitationResult, in any case, read as
// a name, a glob or an unanchored regex alike. It could if it holds
// "elicit"; if it is no plain name (anything but letters, digits, '.',
// '_' and '-'), unless it is a namespace rapt knows and ".*" ("tool.*");
// or if it is a plain name that, '.' any character, is part of
// "classic.elicitationresult" ("classic"). So "tool.call", "tool.*" and
// "classic.Stop" can't; "*", "classic.*", "foo.*", "classic" and "a|b"
// could.
func elicits(p string) bool {
	l := strings.ToLower(p)
	if strings.Contains(l, "elicit") {
		return true
	}
	if ns, ok := strings.CutSuffix(l, ".*"); ok && slices.Contains(events, ns) {
		return false
	}
	if strings.ContainsFunc(l, func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '.' || r == '_' || r == '-')
	}) {
		return true
	}
	const target = "classic.elicitationresult"
	for i := 0; i+len(l) <= len(target); i++ {
		match := true
		for j := 0; j < len(l) && match; j++ {
			match = l[j] == '.' || l[j] == target[i+j]
		}
		if match {
			return true
		}
	}
	return false
}

// patternRe is a pattern rapt names in its line: short and plain.
var patternRe = regexp.MustCompile(`^[0-9A-Za-z._*?|^$()\[\]{}+\\/-]{1,40}$`)

// plainPattern is p as rapt names it, "" if it is not plain.
func plainPattern(p string) string {
	if patternRe.MatchString(p) {
		return p
	}
	return ""
}

// kept is the verdict kept in the file name, if one is.
func kept(name string) (verdict, bool) {
	st, err := os.Lstat(name)
	if err != nil || !st.Mode().IsRegular() || st.Size() > 4096 {
		return verdict{}, false
	}
	b, err := os.ReadFile(name)
	var v verdict
	if err != nil || json.Unmarshal(b, &v) != nil {
		return verdict{}, false
	}
	return v, true
}

// keep writes v to the file name, 0600, in a 0700 directory.
func keep(name string, v verdict) {
	b, err := json.Marshal(v)
	if err != nil || os.MkdirAll(filepath.Dir(name), 0o700) != nil {
		return
	}
	tmp := name + ".new"
	if os.WriteFile(tmp, b, 0o600) != nil || os.Rename(tmp, name) != nil {
		os.Remove(tmp)
	}
}

// pluginSum is the fingerprint of every file of the plugin at root: name
// and contents, directories followed through symlinks, each once; ok false
// if it can't read one or holds more than maxPlugin bytes or maxFiles
// files.
func pluginSum(root string) (sum string, ok bool) {
	h := sha256.New()
	done := map[string]bool{}
	total, files := int64(0), 0
	ok = true
	var in func(dir, rel string, depth int)
	in = func(dir, rel string, depth int) {
		real, err := filepath.EvalSymlinks(dir)
		if err != nil || depth > 64 {
			ok = false
			return
		}
		if done[real] {
			fmt.Fprintf(h, "dir %q again\n", rel)
			return
		}
		done[real] = true
		ents, err := os.ReadDir(real)
		if err != nil {
			ok = false
			return
		}
		for _, e := range ents {
			if !ok {
				return
			}
			p, r := filepath.Join(dir, e.Name()), filepath.Join(rel, e.Name())
			st, err := os.Stat(p)
			switch {
			case err != nil:
				fmt.Fprintf(h, "unreadable %q\n", r) // a dangling link
			case st.IsDir():
				fmt.Fprintf(h, "dir %q\n", r)
				in(p, r, depth+1)
			case !st.Mode().IsRegular():
				fmt.Fprintf(h, "other %q %v\n", r, st.Mode().Type())
			default:
				files++
				total += st.Size()
				if files > maxFiles || total > maxPlugin {
					ok = false
					return
				}
				b, err := os.ReadFile(p)
				if err != nil {
					ok = false
					return
				}
				fmt.Fprintf(h, "file %q %x\n", r, sha256.Sum256(b))
			}
		}
	}
	in(root, ".", 0)
	return fmt.Sprintf("%x", h.Sum(nil)), ok
}

// pluginName is the name of the plugin at root, from its manifest, if it
// is a plain plugin name; "" if not.
func pluginName(root string) string {
	for _, p := range []string{filepath.Join(root, ".claude-plugin", "plugin.json"), filepath.Join(root, "plugin.json")} {
		b, err := os.ReadFile(p)
		var m struct {
			Name string `json:"name"`
		}
		if err == nil && json.Unmarshal(b, &m) == nil && nameRe.MatchString(m.Name) {
			return m.Name
		}
	}
	return ""
}

// nameRe is a plugin name rapt names in its line.
var nameRe = regexp.MustCompile(`^[0-9A-Za-z][0-9A-Za-z._-]{0,63}$`)
