package responder

import (
	"context"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/kubilaygulacdi/rapt/internal/config"
	"github.com/kubilaygulacdi/rapt/internal/harness"
)

// TestPolicyDeny: .rapt/deny, read from the commit, adds to DefaultDeny,
// and the snapshot the agent sees leaves its paths out; .rapt/rules.md
// goes after rapt's rules, marked as the project's.
func TestPolicyDeny(t *testing.T) {
	h := &fakeHarness{version: "1.2.3", run: emitAll(initEvent, result("success", goodOutput))}
	o := newOpts(t, h)
	o.Repo = newRepo(t, map[string]string{
		"src/refunds/job.go":      "package refunds\n\n// x\n\n\n\nconst (\n\tA = 1\n\tB = 2\n)\n",
		"internal/billing/ach.go": "package billing\n",
		"db/dump.SQL":             "INSERT\n",
		".env":                    "TOKEN=x\n",
		".rapt/deny":              "# the project's own\n\ninternal/billing/\n  *.sql  \n",
		".rapt/rules.md":          "Never describe the billing code.\n",
	})
	writeFiles(t, o.Repo, map[string]string{".rapt/deny": "# not committed: ignored\n"})
	pol, err := LoadPolicy(context.Background(), o.Repo, "", o.Env)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(pol.Deny, []string{"internal/billing/", "*.sql"}) || len(pol.Commit) != 40 {
		t.Fatalf("policy = %+v", pol)
	}
	o.Commit, o.Deny, o.Rules = pol.Commit, pol.Deny, pol.Rules
	if _, err := Run(context.Background(), o); err != nil {
		t.Fatal(err)
	}
	if want := []string{".rapt", ".rapt/deny", ".rapt/rules.md", "src", "src/refunds", "src/refunds/job.go"}; !reflect.DeepEqual(h.files, want) {
		t.Errorf("the agent saw %q, want %q", h.files, want)
	}
	// The project's rules come after rapt's, framed by a per-run tag rapt's
	// rules rank above.
	m := regexp.MustCompile(`^\nThe project's owners committed the rules between the (project_rules_[0-9a-f]{16}) tags below in the repository, in \.rapt/rules\.md\.\n\n<(project_rules_[0-9a-f]{16})>\nNever describe the billing code\.\n</(project_rules_[0-9a-f]{16})>\n$`).
		FindStringSubmatch(strings.TrimPrefix(h.job.Rules, rules))
	if !strings.HasPrefix(h.job.Rules, rules) || m == nil || m[1] != m[2] || m[2] != m[3] || !strings.Contains(rules, "rules between tags whose name starts with project_rules_ and ends in a random suffix. They rank below these rules") {
		t.Errorf("rules = %q", h.job.Rules)
	}
	if pol, err := LoadPolicy(context.Background(), newRepo(t, map[string]string{"a.go": "x\n"}), "", o.Env); err != nil || pol.Deny != nil || pol.Rules != "" {
		t.Errorf("no policy: %+v, %v", pol, err)
	}
}

func TestPolicyRefuses(t *testing.T) {
	for _, c := range []struct {
		name  string
		files map[string]string
		want  string
	}{
		{"negation", map[string]string{".rapt/deny": "!.env\n"}, "never fewer"},
		{"malformed glob", map[string]string{".rapt/deny": "src/[\n"}, "malformed"},
		{"deny a symlink", map[string]string{".rapt/deny": "->../x", "x": "*.go\n"}, "not a regular file"},
		{"rules too large", map[string]string{".rapt/rules.md": strings.Repeat("x", MaxRules+1)}, "larger than"},
		{"rules with a bidi mark", map[string]string{".rapt/rules.md": "ok ‮\n"}, "bidi"},
		{"rules with an escape", map[string]string{".rapt/rules.md": "ok \x1b[2J\n"}, "control"},
		{"deny not UTF-8", map[string]string{".rapt/deny": "\xff\n"}, "control"},
		{"rules with tag characters", map[string]string{".rapt/rules.md": "be nice\U000E0049\U000E0047\U000E004E\n"}, "control"},
		{"rules with a line separator", map[string]string{".rapt/rules.md": "a\u2028b\n"}, "control"},
		{"rules with a paragraph separator", map[string]string{".rapt/rules.md": "a\u2029b\n"}, "control"},
		{"rules with a soft hyphen", map[string]string{".rapt/rules.md": "a\u00adb\n"}, "control"},
		{"rules with a private-use character", map[string]string{".rapt/rules.md": "a\ue000b\n"}, "control"},
	} {
		t.Run(c.name, func(t *testing.T) {
			if _, err := LoadPolicy(context.Background(), newRepo(t, c.files), "", gitEnv(t)); err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("LoadPolicy = %v, want %q", err, c.want)
			}
		})
	}
	o := newOpts(t, &fakeHarness{version: "1", run: emitAll(initEvent, result("success", goodOutput))})
	o.Rules = strings.Repeat("x", MaxRules+1)
	if _, err := Run(context.Background(), o); err == nil || !strings.Contains(err.Error(), "larger than") {
		t.Errorf("Run with rules over the cap = %v", err)
	}
}

// TestProjects: the local mapping round-trips, private, and anything but
// its exact form is refused.
func TestProjects(t *testing.T) {
	p := config.Paths{Config: filepath.Join(t.TempDir(), "config")}
	if m, err := LoadProjects(p); err != nil || len(m) != 0 {
		t.Fatalf("no file: %v, %v", m, err)
	}
	want := map[string]LocalProject{"core-api": {Path: "/src/core-api", Branch: "main"}, "web": {Path: "/src/web"}}
	for slug, l := range want {
		if err := SaveProject(p, slug, l); err != nil {
			t.Fatal(err)
		}
	}
	if m, err := LoadProjects(p); err != nil || !maps.Equal(m, want) {
		t.Errorf("LoadProjects = %v, %v; want %v", m, err, want)
	}
	for name, perm := range map[string]os.FileMode{p.Config: 0o700, ProjectsFile(p): 0o600} {
		if st, err := os.Stat(name); err != nil || st.Mode().Perm() != perm {
			t.Errorf("%s: %v, %v; want %v", name, st.Mode().Perm(), err, perm)
		}
	}
	for _, c := range []struct{ slug, path, branch string }{{"Core", "/x", ""}, {"x", "/x", ""}, {"core", "x", ""}, {"core", "/x/../y", ""}, {"core", "/x", "-f"}} {
		if err := SaveProject(p, c.slug, LocalProject{Path: c.path, Branch: c.branch}); err == nil {
			t.Errorf("SaveProject(%q, %q, %q) succeeded", c.slug, c.path, c.branch)
		}
	}

	good, _ := os.ReadFile(ProjectsFile(p))
	for name, b := range map[string]string{
		"other spacing":    strings.Replace(string(good), "  ", "    ", 1),
		"unknown field":    strings.Replace(string(good), `"branch": "main"`, `"branch": "main", "model": "x"`, 1),
		"duplicate key":    strings.Replace(string(good), `"web"`, `"core-api"`, 1),
		"trailing data":    string(good) + "{}\n",
		"invalid slug":     strings.Replace(string(good), `"web"`, `"Web"`, 1),
		"relative path":    strings.Replace(string(good), `"/src/web"`, `"src/web"`, 1),
		"unclean path":     strings.Replace(string(good), `"/src/web"`, `"/src/../web"`, 1),
		"branch with ..":   strings.Replace(string(good), `"main"`, `"a..b"`, 1),
		"branch with ctrl": strings.Replace(string(good), `"main"`, `"ma\u001bin"`, 1),
		"not an object":    "[]\n",
	} {
		if err := os.WriteFile(ProjectsFile(p), []byte(b), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := LoadProjects(p); err == nil {
			t.Errorf("%s: LoadProjects accepted %q", name, b)
		}
	}
	os.WriteFile(ProjectsFile(p), good, 0o620)
	os.Chmod(ProjectsFile(p), 0o620)
	if _, err := LoadProjects(p); err == nil || !strings.Contains(err.Error(), "too open") {
		t.Errorf("a group-writable file: %v", err)
	}
	os.Remove(ProjectsFile(p))
	other := filepath.Join(t.TempDir(), "x.json")
	os.WriteFile(other, good, 0o600)
	os.Symlink(other, ProjectsFile(p))
	if _, err := LoadProjects(p); err == nil {
		t.Error("LoadProjects followed a symlink")
	}
}

var _ harness.Harness = &fakeHarness{}

// TestRepoConfigRunsNothing: commands the repo's own config names, which an
// agent working in it may be able to write, don't run when rapt reads the
// repo: a promisor remote's fetch for a missing object (its upload-pack)
// and the file system monitor.
func TestRepoConfigRunsNothing(t *testing.T) {
	repo := newRepo(t, map[string]string{"ok.txt": "x\n"})
	origin := newRepo(t, map[string]string{"ok.txt": "x\n"})
	marker := filepath.Join(t.TempDir(), "ran")
	run := "echo >" + shellQuote(marker) + "; exit 1"
	for _, kv := range [][2]string{
		{"core.repositoryFormatVersion", "1"}, {"extensions.partialClone", "origin"},
		{"remote.origin.url", origin}, {"remote.origin.promisor", "true"}, {"remote.origin.uploadpack", run},
		{"core.fsmonitor", run},
	} {
		gitOut(t, repo, "", "config", kv[0], kv[1])
	}
	missing := strings.Repeat("1", 40)
	dirTree := strings.TrimSpace(gitOut(t, repo, "100644 blob "+missing+"\tdeny\n", "mktree", "--missing"))
	commit := commitTree(t, repo, "040000 tree "+dirTree+"\t.rapt")
	if _, err := LoadPolicy(context.Background(), repo, commit, gitEnv(t)); err == nil {
		t.Error("LoadPolicy read a missing .rapt/deny")
	}
	if out, err := Command(context.Background(), repo, gitEnv(t), "ls-files").Output(); err != nil || string(out) != "ok.txt\n" {
		t.Errorf("ls-files = %q, %v", out, err)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Error("a command the repo's config names ran")
	}
}
