package wake

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestGuard(t *testing.T) {
	tmp := t.TempDir()
	root, out, home := filepath.Join(tmp, "core-api"), filepath.Join(tmp, "elsewhere"), filepath.Join(tmp, "core-api", ".rapt-home")
	for _, d := range []string{filepath.Join(root, "internal", "refunds"), filepath.Join(root, "config"), out, filepath.Join(home, "data")} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for _, f := range []string{filepath.Join(root, "internal", "refunds", "refund.go"), filepath.Join(root, "config", "app.yml"), filepath.Join(out, "secret.txt"), filepath.Join(home, "data", "key.pem")} {
		if err := os.WriteFile(f, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	links := runtime.GOOS != "windows" // symlinks need a privilege there
	if links {
		for link, to := range map[string]string{"out-file": filepath.Join(out, "secret.txt"), "out-dir": out, "in-dir": filepath.Join(root, "internal")} {
			if err := os.Symlink(to, filepath.Join(root, link)); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.Symlink(root, filepath.Join(tmp, "root-link")); err != nil {
			t.Fatal(err)
		}
	}
	rapt := []string{filepath.Join(home, "config"), filepath.Join(home, "data")}
	// What the responder's snapshot would leave out: config/ here.
	deniedPath := func(p string) bool {
		rel, err := filepath.Rel(resolve(root), p)
		return err == nil && (rel == "config" || strings.HasPrefix(rel, "config"+string(filepath.Separator)))
	}
	denied := func(p string, searched func(string) bool) string {
		if deniedPath(p) {
			return "denied"
		}
		why := ""
		if searched != nil { // what a Grep of directory p reads
			filepath.WalkDir(p, func(f string, d os.DirEntry, err error) error {
				rel, _ := filepath.Rel(p, f)
				if err == nil && !d.IsDir() && searched(filepath.ToSlash(rel)) && deniedPath(f) {
					why = "holds " + rel
				}
				return nil
			})
		}
		return why
	}
	call := func(tool, cwd, input string) string {
		return `{"tool_name":"` + tool + `","cwd":` + quote(cwd) + `,"tool_input":` + input + `}`
	}
	in := func(name, path string) string { return `{"` + name + `":` + quote(path) + `}` }
	sub := filepath.Join(root, "internal")
	tests := []struct {
		name, root, input string
		links, ok         bool
	}{
		{"Read in the repo", root, call("Read", root, in("file_path", filepath.Join(root, "internal", "refunds", "refund.go"))), false, true},
		{"Read relative to cwd", root, call("Read", sub, in("file_path", filepath.Join("refunds", "refund.go"))), false, true},
		{"Read a file not there yet", root, call("Read", root, in("file_path", filepath.Join(root, "new.go"))), false, true},
		{"Read the root", root, call("Read", root, in("file_path", root)), false, true},
		{"Read outside", root, call("Read", root, in("file_path", filepath.Join(out, "secret.txt"))), false, false},
		{"Read outside by ..", root, call("Read", root, in("file_path", filepath.Join(root, "internal")+string(filepath.Separator)+filepath.Join("..", "..", "elsewhere", "secret.txt"))), false, false},
		{"Read a .. that stays inside", root, call("Read", sub, in("file_path", strings.Join([]string{"refunds", "..", "refunds", "refund.go"}, string(filepath.Separator)))), false, false},
		{"Read relative from a cwd outside", root, call("Read", out, in("file_path", "secret.txt")), false, false},
		{"Read rapt's data inside the repo", root, call("Read", root, in("file_path", filepath.Join(home, "data", "key.pem"))), false, false},
		{"Read rapt's data, relative", root, call("Read", home, in("file_path", filepath.Join("data", "key.pem"))), false, false},
		{"Read from home", root, call("Read", root, in("file_path", "~/.ssh/id_ed25519")), false, false},
		{"Read without a path", root, call("Read", root, `{}`), false, false},
		{"Read a symlink out", root, call("Read", root, in("file_path", filepath.Join(root, "out-file"))), true, false},
		{"Read through a dir symlink out", root, call("Read", root, in("file_path", filepath.Join(root, "out-dir", "secret.txt"))), true, false},
		{"Read a .. after a dir symlink out", root, call("Read", root, in("file_path", strings.Join([]string{root, "out-dir", "..", "core-api", "README.md"}, string(filepath.Separator)))), true, false},
		{"Read an absolute path with ..", root, call("Read", root, in("file_path", strings.Join([]string{root, "internal", "..", "internal", "refunds", "refund.go"}, string(filepath.Separator)))), false, false},
		{"Read through a dir symlink in", root, call("Read", root, in("file_path", filepath.Join(root, "in-dir", "refunds", "refund.go"))), true, true},
		{"root through a symlink", filepath.Join(tmp, "root-link"), call("Read", root, in("file_path", filepath.Join(root, "internal", "refunds", "refund.go"))), true, true},
		{"Grep in cwd", root, call("Grep", sub, `{"pattern":"Refund"}`), false, true},
		{"Grep with a glob", root, call("Grep", root, `{"pattern":"x","path":"internal","glob":"*.{go,md}"}`), false, true},
		{"Grep from a cwd outside", root, call("Grep", out, `{"pattern":"x"}`), false, false},
		{"Grep outside", root, call("Grep", root, `{"pattern":"x","path":`+quote(out)+`}`), false, false},
		{"Grep with a glob that leaves", root, call("Grep", root, `{"pattern":"x","glob":"../elsewhere/*"}`), false, false},
		{"Grep with an absolute glob", root, call("Grep", root, `{"pattern":"x","glob":"/etc/*"}`), false, false},
		{"Glob in the repo", root, call("Glob", root, `{"pattern":"**/*.go"}`), false, true},
		{"Glob an absolute pattern", root, call("Glob", root, `{"pattern":"/etc/**"}`), false, false},
		{"Glob a pattern from home", root, call("Glob", root, `{"pattern":"~/.ssh/*"}`), false, false},
		{"Glob a pattern with ..", root, call("Glob", root, `{"pattern":"**/../../*"}`), false, false},
		{"Glob a brace pattern with ..", root, call("Glob", root, `{"pattern":"{..,x}/secret"}`), false, false},
		{"Glob a name with .. in it", root, call("Glob", root, `{"pattern":"a..b/*"}`), false, false},
		{"Grep with a brace glob with ..", root, call("Grep", root, `{"pattern":"x","glob":"{..,x}/*"}`), false, false},
		{"Glob outside", root, call("Glob", root, `{"pattern":"*","path":`+quote(out)+`}`), false, false},
		{"Bash", root, call("Bash", root, `{"command":"cat /etc/passwd"}`), false, false},
		{"Write", root, call("Write", root, in("file_path", filepath.Join(root, "x.go"))), false, false},
		{"no root", "", call("Read", root, in("file_path", filepath.Join(root, "new.go"))), false, false},
		{"a relative root", "core-api", call("Read", root, in("file_path", filepath.Join(root, "new.go"))), false, false},
		{"not JSON", root, `Read /etc/passwd`, false, false},
		{"Read a denied file", root, call("Read", root, in("file_path", filepath.Join(root, "config", "app.yml"))), false, false},
		{"Read in a denied dir, relative", root, call("Read", filepath.Join(root, "config"), in("file_path", "app.yml")), false, false},
		{"Grep a denied dir", root, call("Grep", root, `{"pattern":"x","path":"config"}`), false, false},
		{"Grep lines in a dir", root, call("Grep", root, `{"pattern":"x","path":"internal","output_mode":"content"}`), false, false},
		{"Grep lines in cwd", root, call("Grep", root, `{"pattern":"x","output_mode":"content"}`), false, false},
		{"Grep lines in a file", root, call("Grep", root, `{"pattern":"x","path":`+quote(filepath.Join("internal", "refunds", "refund.go"))+`,"output_mode":"content"}`), false, true},
		{"Grep counts in a dir", root, call("Grep", root, `{"pattern":"x","path":"internal","output_mode":"count"}`), false, true},
		{"Grep counts in a dir that holds a denied file", root, call("Grep", root, `{"pattern":"x","output_mode":"count"}`), false, false},
		{"Grep files in a dir that holds a denied file", root, call("Grep", root, `{"pattern":"^db_password: a","path":"."}`), false, false},
		{"Grep there, a glob that keeps it out", root, call("Grep", root, `{"pattern":"x","glob":"*.go"}`), false, true},
		{"Grep there, braces that keep it out", root, call("Grep", root, `{"pattern":"x","glob":"*.{go,md}"}`), false, true},
		{"Grep there, a glob that keeps it", root, call("Grep", root, `{"pattern":"x","glob":"*.yml"}`), false, false},
		{"Grep there, braces that keep it", root, call("Grep", root, `{"pattern":"x","glob":"*.{go,YML}"}`), false, false},
		{"Grep there, globs, one keeps it", root, call("Grep", root, `{"pattern":"x","glob":"*.go *.yml"}`), false, false},
		{"Grep there, a glob that names its dir", root, call("Grep", root, `{"pattern":"x","glob":"conf*"}`), false, false},
		{"Grep there, a glob of a path", root, call("Grep", root, `{"pattern":"x","glob":"internal/*.go"}`), false, false},
		{"Grep there, only a negated glob", root, call("Grep", root, `{"pattern":"x","glob":"!*.go"}`), false, false},
		{"Read git's config", root, call("Read", root, in("file_path", filepath.Join(root, ".git", "config"))), false, false},
		{"Read git's config, relative", root, call("Read", root, in("file_path", filepath.Join(".git", "config"))), false, false},
		{"Grep in git's directory", root, call("Grep", root, `{"pattern":"token","path":".git"}`), false, false},
		{"Glob into git's directory", root, call("Glob", root, `{"pattern":"**/.git/**"}`), false, false},
		{"Glob for git directories", root, call("Glob", root, `{"pattern":".git"}`), false, false},
		{"Read a UNC share", root, call("Read", root, in("file_path", `\\attacker.example@SSL\share\notes.md`)), false, false},
		{"Grep a UNC share", root, call("Grep", root, `{"pattern":"x","path":"//attacker.example/share"}`), false, false},
		{"rapt_request in the research agent", root, `{"tool_name":"mcp__rapt__rapt_request","agent_type":"rapt-research","tool_input":{"thread":"T-7f3k9q"}}`, false, true},
		{"rapt_draft_answer in the research agent", "", `{"tool_name":"mcp__rapt__rapt_draft_answer","agent_type":"rapt-research","tool_input":{}}`, false, true},
		{"rapt_request in the main session", root, `{"tool_name":"mcp__rapt__rapt_request","tool_input":{"thread":"T-7f3k9q"}}`, false, false},
		{"rapt_read_incoming in the research agent", root, `{"tool_name":"mcp__rapt__rapt_read_incoming","agent_type":"rapt-research","tool_input":{"thread":"T-7f3k9q"}}`, false, true},
		{"rapt_read_incoming in the main session", root, `{"tool_name":"mcp__rapt__rapt_read_incoming","tool_input":{"thread":"T-7f3k9q"}}`, false, false},
		{"rapt_draft_answer in another agent", root, `{"tool_name":"mcp__rapt__rapt_draft_answer","agent_type":"Explore","tool_input":{}}`, false, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.links && !links {
				t.Skip("no symlinks")
			}
			err := Guard(strings.NewReader(tt.input), tt.root, rapt, denied)
			if (err == nil) != tt.ok {
				t.Errorf("Guard = %v, want ok %v", err, tt.ok)
			}
			if err != nil && !strings.HasPrefix(err.Error(), "rapt: ") {
				t.Errorf("the reason %q doesn't say it is rapt's", err)
			}
			if runtime.GOOS == "windows" && strings.Contains(tt.name, "UNC") && (err == nil || !strings.Contains(err.Error(), "on another drive or host")) {
				t.Errorf("Guard = %v, want a UNC path refused before it is looked up", err)
			}
		})
	}
}

func TestLeaves(t *testing.T) {
	for p, want := range map[string]bool{
		"": false, "**/*.go": false, "*.{go,md}": false, "a..b/*": false, "internal/**": false,
		"/etc/*": true, `\x`: true, "~/x": true, "../x": true, `a\..\x`: true, "a/../../x": true,
	} {
		if got := leaves(p); got != want {
			t.Errorf("leaves(%q) = %v, want %v", p, got, want)
		}
	}
	if runtime.GOOS == "windows" {
		for _, p := range []string{`C:x`, `C:\x`, `\\server\share\x`} {
			if !leaves(p) {
				t.Errorf("leaves(%q) = false", p)
			}
		}
	}
}

// TestFar: on Windows a path on another drive, a UNC share or a device
// path is refused by its names alone, before any file system call could
// reach another host.
func TestFar(t *testing.T) {
	root := `C:\Users\ada\core-api`
	for _, c := range []struct {
		goos, root, p string
		want          bool
	}{
		{"windows", root, `C:\Users\ada\core-api\x.go`, false},
		{"windows", root, `c:\users\ada\core-api\x.go`, false},
		{"windows", root, `C:\Windows\x`, false}, // same drive: Rel refuses it after
		{"windows", root, `D:\x`, true},
		{"windows", root, `\\attacker.example@SSL\share\notes.md`, true},
		{"windows", root, `//attacker.example/share/x`, true},
		{"windows", root, `\/attacker.example\share\x`, true},
		{"windows", root, `\\?\UNC\attacker.example\share\x`, true},
		{"windows", root, `\\?\C:\Users\ada\core-api\x`, true},
		{"windows", root, `\\.\pipe\x`, true},
		{"windows", root, `\??\C:\x`, true},
		{"windows", `\\files\team\core-api`, `\\FILES\team\core-api\x`, false},
		{"windows", `\\files\team\core-api`, `\\files\other\x`, true},
		{"windows", `\\?\UNC\files\team\a`, `\\?\UNC\other\team\a`, true},
		{"linux", "/home/ada/core-api", "//attacker.example/share/x", false},
	} {
		if got := far(c.goos, c.root, c.p); got != c.want {
			t.Errorf("far(%s, %q, %q) = %v, want %v", c.goos, c.root, c.p, got, c.want)
		}
	}
}

// quote is s as a JSON string.
func quote(s string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(s) + `"`
}

// TestRel: Rel is a path below a directory, relative to it with /, in any
// case on Windows and macOS, keeping the path's own case.
func TestRel(t *testing.T) {
	sep := string(filepath.Separator)
	dir := filepath.Join(sep+"home", "ada", "core-api")
	kdir := filepath.Join(sep+"home", "ada", "\u212Aore-api") // K as the Kelvin sign
	if rel, ok := Rel("darwin", kdir, filepath.Join(sep+"home", "ada", "kore-api", "src", "x")); rel != "src/x" || !ok {
		t.Errorf("Rel under a Kelvin-sign dir = %q, %v", rel, ok)
	}
	if rel, ok := Rel("darwin", filepath.Join(sep+"home", "ada", "kore-api"), filepath.Join(kdir, "src", "x")); rel != "src/x" || !ok {
		t.Errorf("Rel of a Kelvin-sign path = %q, %v", rel, ok)
	}
	for _, c := range []struct {
		goos, p, rel string
		ok           bool
	}{
		{"linux", dir, ".", true},
		{"linux", filepath.Join(dir, "src", "Job.go"), "src/Job.go", true},
		{"linux", filepath.Join(sep+"home", "ada", "CORE-API", ".env"), "", false},
		{"darwin", filepath.Join(sep+"home", "ada", "CORE-API", ".env"), ".env", true},
		{"windows", filepath.Join(sep+"HOME", "ada", "core-api", "Src", "x"), "Src/x", true},
		{"darwin", filepath.Join(sep+"home", "ada", "core-api2", "x"), "", false},
		// The Kelvin sign folds to k but is longer: names compare whole.
		{"darwin", filepath.Join(sep+"home", "ada", "\u212Aore-api", "src", "x"), "", false},
		{"darwin", filepath.Join(sep+"home", "ada", "core-api", "\u212A", "x"), "\u212A/x", true},
		{"linux", filepath.Join(sep+"home", "ada"), "", false},
	} {
		if rel, ok := Rel(c.goos, dir, c.p); rel != c.rel || ok != c.ok {
			t.Errorf("Rel(%s, %s) = %q, %v; want %q, %v", c.goos, c.p, rel, ok, c.rel, c.ok)
		}
	}
	for p, want := range map[[2]string]bool{{"linux", ".git/config"}: true, {"linux", "a/.GIT/config"}: false, {"darwin", "a/.GIT/config"}: true,
		{"windows", `a\.Git\x`}: true, {"linux", ".github/x"}: false, {"linux", "x.git"}: false} {
		if got := gitDir(p[0], p[1]); got != want {
			t.Errorf("gitDir(%s, %q) = %v, want %v", p[0], p[1], got, want)
		}
	}
}

// TestGuardReadThread: the main session that calls rapt_read_incoming is
// told to have the research subagent read the thread; rapt_request's
// refusal stays as it was.
func TestGuardReadThread(t *testing.T) {
	for tool, want := range map[string]string{
		"mcp__rapt__rapt_read_incoming": "rapt: only the rapt-research subagent reads a thread asked of your project: start it with the thread id and ask it to read the thread and tell you what was asked and what your side answered",
		"mcp__rapt__rapt_request":       "rapt: only the rapt-research subagent reads incoming requests and drafts their answers: start it and give it only the thread id",
	} {
		err := Guard(strings.NewReader(`{"tool_name":"`+tool+`","tool_input":{"thread":"T-7f3k9q"}}`), t.TempDir(), nil, nil)
		if err == nil || err.Error() != want {
			t.Errorf("%s in the main session: %v, want %q", tool, err, want)
		}
	}
}
