package cli

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/kubilaygulacdi/rapt/internal/config"
	"github.com/kubilaygulacdi/rapt/internal/hub"
	"github.com/kubilaygulacdi/rapt/internal/identity"
	"github.com/kubilaygulacdi/rapt/internal/registry"
	"github.com/kubilaygulacdi/rapt/internal/responder"
)

// realTempDir is t.TempDir() with its symlinks resolved, as git and rapt
// report it: on macOS the temp directory is under /var, a link to
// /private/var.
func realTempDir(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

// repo makes a git work tree at <tmp>/<name>, with origin remote and one
// commit on main, and returns its real path.
func repo(t *testing.T, name, remote string) string {
	t.Helper()
	dir := filepath.Join(realTempDir(t), name)
	for _, args := range [][]string{{"init", "-q", "-b", "main", dir}, {"-C", dir, "remote", "add", "origin", remote},
		{"-C", dir, "commit", "-q", "--allow-empty", "-m", "init"}} {
		cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "commit.gpgSign=false"}, args...)...)
		cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + dir, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null"}
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	return dir
}

// TestProjectFlow is the two-person flow on a local bare hub: Ada is the
// admin, Bora registers core-api from his repo before she approved him,
// she approves him, then it by his fingerprint, and then Ada sees Bora as its owner and may ask it.
func TestProjectFlow(t *testing.T) {
	tm := newTeam(t, "ada", "bora")
	tm.run("ada", "", exitOK, "", "", "hub", "init", tm.remote)
	tm.run("bora", "", exitOK, "", "", "hub", "join", "--admin-fingerprint", tm.fp("ada"), tm.remote)
	core := repo(t, "core-api", "https://bora:secret-token@example.com/team/core-api.git")
	if err := os.Mkdir(filepath.Join(core, "src"), 0o700); err != nil {
		t.Fatal(err)
	}

	tm.run("bora", "", exitError, "", "no working directory", "register", "project")
	tm.wd["bora"] = t.TempDir()
	tm.run("bora", "", exitError, "", "is not in a git work tree", "register", "project")
	tm.wd["bora"] = filepath.Join(core, "src")
	tm.run("bora", "", exitUsage, "", `invalid project slug "Core"`, "register", "project", "--slug", "Core")
	tm.run("bora", "", exitUsage, "", "--allow: invalid handle", "register", "project", "--allow", "ada,", "--description", "x")

	// Not approved yet, Bora registers all the same: the claim waits for
	// Ada to approve him first, then it.
	mapping := filepath.Join(tm.homes["bora"], "config", "projects.json")
	out := tm.run("bora", "", exitOK, "", "", "register", "project", "--description", "Payments and refunds API")
	check(t, "register stdout", out, "Proposed projects/core-api/v1.json (owners bora, allow team). An admin approves you first, with 'rapt team approve bora',\nthen it, with 'rapt project approve core-api'; give them your fingerprint, "+tm.fp("bora")+".\n")
	check(t, "register stdout", out, "Mapped core-api to "+core+` (branch "main") in `+mapping+"; this file stays on this machine.\n")
	tm.run("bora", "", exitOK, "already says this; nothing was published", "", "register", "project")
	out = tm.run("ada", "", exitOK, "SLUG", "", "project", "list")
	if got := row(t, out, "core-api", "waiting"); len(got) < 5 || !slices.Equal(got[:5], []string{"core-api", "waiting", "v1", "bora", "team"}) {
		t.Errorf("core-api's row while bora waits = %q", got)
	}
	tm.run("ada", "", exitError, "", "bora's claim to core-api waits for you to approve bora first, with 'rapt team approve bora'", "project", "approve", "--fingerprint", tm.fp("bora"), "core-api")
	tm.run("ada", "", exitOK, "", "", "team", "approve", "--fingerprint", tm.fp("bora"), "bora")
	tm.run("bora", "", exitOK, "already says this; nothing was published", "", "register", "project")
	m, err := responder.LoadProjects(config.Paths{Config: filepath.Join(tm.homes["bora"], "config")})
	if want := map[string]responder.LocalProject{"core-api": {Path: core, Branch: "main"}}; err != nil || !maps.Equal(m, want) {
		t.Errorf("bora's mapping = %v, %v; want %v", m, err, want)
	}

	out = tm.run("ada", "", exitOK, "SLUG", "", "project", "list")
	if got, want := row(t, out, "core-api", "pending"), []string{"core-api", "pending", "v1", "bora", "team", `"Payments`, "and", "refunds", `API"`, `"https://example.com/team/core-api"`}; !slices.Equal(got, want) {
		t.Errorf("core-api's row = %q, want %q", got, want)
	}
	if strings.Contains(out, "secret-token") {
		t.Error("the remote's token reached the hub")
	}
	tm.run("bora", "", exitError, "", "only an admin", "project", "approve", "core-api")
	tm.run("ada", "", exitError, "", "has no project card version pending", "project", "approve", "web")
	if out := tm.run("ada", "", exitError, "Pending card versions of core-api:\n  v1  by bora  owners bora  allow team  \"Payments and refunds API\"\n",
		"not confirmed", "project", "approve", "core-api"); strings.Contains(out, "SHA256:") {
		t.Errorf("approving shows the hub's fingerprint, which the admin must have from the author:\n%s", out)
	}
	tm.run("ada", "yes\n", exitError, "", "not confirmed", "project", "approve", "core-api")
	tm.run("ada", "", exitError, "", "no pending version matches", "project", "approve", "--fingerprint", tm.fp("ada"), "core-api")
	tm.run("ada", "", exitOK, "--fingerprint matches bora's key (core-api v1's author).\nApproved core-api v1.", "", "project", "approve", "--fingerprint", tm.fp("bora"), "core-api")

	out = tm.run("ada", "", exitOK, "", "", "project", "list")
	if got := row(t, out, "core-api", "approved"); !slices.Equal(got[:5], []string{"core-api", "approved", "v1", "bora", "team"}) {
		t.Errorf("core-api's row = %q", got)
	}
	if ok, reason, err := tm.registry("ada").CanAsk("ada", "core-api"); !ok || err != nil {
		t.Errorf("CanAsk(ada, core-api) = %v, %q, %v", ok, reason, err)
	}

	// An owner's change needs no approval.
	tm.run("bora", "", exitOK, "Published projects/core-api/v2.json (owners bora, allow bora); it is valid now, since you own the project.", "", "register", "project", "--allow", "bora")
	out = tm.run("ada", "", exitOK, "", "", "project", "list")
	if got := row(t, out, "core-api", "approved"); !slices.Equal(got[:5], []string{"core-api", "approved", "v2", "bora", "bora"}) {
		t.Errorf("core-api's row = %q", got)
	}
	if ok, reason, _ := tm.registry("ada").CanAsk("ada", "core-api"); ok || !strings.Contains(reason, "allow list") {
		t.Errorf("CanAsk(ada, core-api) after allow bora = %v, %q", ok, reason)
	}

	// Bora's key rotation: her v1 claim no longer counts, so no card is in
	// use; her re-claim has to say owners and allow, and Ada approves it by
	// the new fingerprint.
	tm.register("bora2", "bora")
	tm.run("bora2", "", exitOK, "", "", "hub", "join", "--admin-fingerprint", tm.fp("ada"), tm.remote)
	tm.run("ada", "", exitOK, "", "", "team", "approve", "--fingerprint", tm.fp("bora2"), "bora")
	out = tm.run("ada", "", exitOK, "", "", "project", "list")
	for _, n := range []string{"v1", "v2"} {
		if got := row(t, out, "core-api", "invalid "+n); strings.Join(got[2:], " ") != n+": bora, its author, signed with a key that is no longer theirs - - - -" {
			t.Errorf("project list after the rotation:\n%s", out)
		}
	}
	tm.wd["bora2"] = core
	tm.run("bora2", "", exitUsage, "", "no card in use to start from: pass --owners and --allow", "register", "project")
	tm.run("bora2", "", exitOK, "Proposed projects/core-api/v3.json (owners bora, allow bora). It is pending", "", "register", "project", "--owners", "bora", "--allow", "bora")
	tm.run("ada", "", exitOK, "No card was in use before: each is a first claim.\n", "", "project", "approve", "--fingerprint", tm.fp("bora2"), "core-api")
	if got := row(t, tm.run("ada", "", exitOK, "", "", "project", "list"), "core-api", "approved"); !slices.Equal(got[:5], []string{"core-api", "approved", "v3", "bora", "bora"}) {
		t.Errorf("core-api's row = %q", got)
	}
}

// TestProjectSquatFlow: Mallory claims core-api first; Bora's claim goes
// on top, and Ada approves Bora's by her fingerprint.
func TestProjectSquatFlow(t *testing.T) {
	tm := newTeam(t, "ada", "bora", "mallory")
	tm.run("ada", "", exitOK, "", "", "hub", "init", tm.remote)
	for _, name := range []string{"bora", "mallory"} {
		tm.run(name, "", exitOK, "", "", "hub", "join", "--admin-fingerprint", tm.fp("ada"), tm.remote)
		tm.run("ada", "", exitOK, "", "", "team", "approve", "--fingerprint", tm.fp(name), name)
		tm.wd[name] = repo(t, "core-api", "git@example.com:"+name+"/core-api.git")
	}
	tm.run("mallory", "", exitOK, "Proposed projects/core-api/v1.json", "", "register", "project")
	tm.run("bora", "", exitOK, "Proposed projects/core-api/v2.json", "", "register", "project", "--owners", "bora", "--allow", "team")
	out := tm.run("ada", "", exitUsage, "  v1  by mallory  owners mallory", "several versions are pending", "project", "approve", "core-api")
	check(t, "approve stdout", out, "  v2  by bora     owners bora")
	if strings.Contains(out, "SHA256:") {
		t.Errorf("approving shows the hub's fingerprints:\n%s", out)
	}
	tm.run("ada", "", exitOK, "Approved core-api v2.", "", "project", "approve", "--fingerprint", tm.fp("bora"), "core-api")
	out = tm.run("ada", "", exitOK, "", "", "project", "list")
	if got := row(t, out, "core-api", "approved"); !slices.Equal(got, []string{"core-api", "approved", "v2", "bora", "team", `""`, `"example.com:bora/core-api"`}) {
		t.Errorf("core-api's row = %q", got)
	}
	tm.run("mallory", "", exitError, "", "project core-api belongs to bora: only an owner can change its card", "register", "project")
}

func TestNormalizeRemote(t *testing.T) {
	for in, want := range map[string]string{
		"https://example.com/team/core-api.git":        "https://example.com/team/core-api",
		"https://user:tok@example.com/team/x/?a=b#c":   "https://example.com/team/x",
		"ssh://git@example.com:2222/team/core-api.git": "ssh://example.com:2222/team/core-api",
		"git@example.com:team/core-api.git":            "example.com:team/core-api",
		"/srv/git/core-api.git":                        "",
		"file:///srv/git/core-api":                     "",
		"../core-api":                                  "",
		"":                                             "",
		"https://example.com/café":                     "https://example.com/caf%C3%A9",
		"example.com:café":                             "",
		"user:tok@host.example:team/repo.git":          "",
		"https:u:tok@host.example/a":                   "",
		"a@b@host.example:team/repo":                   "",
		"host.example:team/repo@tok":                   "",
		"https://a@tok@host.example/team/x":            "https://host.example/team/x",
		"https://u:p@host.example/a/b.git?x=1":         "https://host.example/a/b",
		"C:/Users/ada/work/core-api":                   "",
		`C:\Users\ada\work\core-api`:                   "",
		"c:repo":                                       "",
		`\\server\share\core-api`:                      "",
		`host.example:team\core-api`:                   "",
	} {
		if got := normalizeRemote(in); got != want {
			t.Errorf("normalizeRemote(%q) = %q, want %q", in, got, want)
		}
	}
}

// TestProjectReclaimFlow (re-review 1): Cem rotates his key, and Mallory,
// who has his old one, plants v2 naming herself owner, signed with it. That
// stops the card. Bora's re-claim starts from v1, the last card in use,
// not from v2; and approve shows Ada what a claim widens.
func TestProjectReclaimFlow(t *testing.T) {
	tm := newTeam(t, "ada", "bora", "cem", "mallory")
	tm.run("ada", "", exitOK, "", "", "hub", "init", tm.remote)
	for _, name := range []string{"bora", "cem", "mallory"} {
		tm.run(name, "", exitOK, "", "", "hub", "join", "--admin-fingerprint", tm.fp("ada"), tm.remote)
		tm.run("ada", "", exitOK, "", "", "team", "approve", "--fingerprint", tm.fp(name), name)
	}
	tm.wd["bora"] = repo(t, "core-api", "https://example.com/team/core-api.git")
	tm.run("bora", "", exitOK, "", "", "register", "project", "--owners", "bora,cem", "--allow", "bora,cem", "--description", "Payments")
	tm.run("ada", "", exitOK, "Approved core-api v1.", "", "project", "approve", "--fingerprint", tm.fp("bora"), "core-api")

	v1, err := hubRead(tm, "ada", "projects/core-api/v1.json")
	if err != nil {
		t.Fatal(err)
	}
	prev := fmt.Sprintf("%x", sha256.Sum256(v1))
	b := hub.EncodeJSON(registry.ProjectCard{Rapt: 1, Slug: "core-api", Owners: []string{"bora", "mallory"}, Version: 2, Created: time.Now().UTC().Truncate(time.Second), Prev: &prev})
	raw, err := hubRead(tm, "ada", hub.InfoFile)
	info, ierr := hub.ParseInfo(raw)
	if err = errors.Join(err, ierr); err != nil {
		t.Fatal(err)
	}
	tm.register("cem2", "cem")
	tm.run("cem2", "", exitOK, "", "", "hub", "join", "--admin-fingerprint", tm.fp("ada"), tm.remote)
	tm.run("ada", "", exitOK, "", "", "team", "approve", "--fingerprint", tm.fp("cem2"), "cem")
	sig, err := tm.ids["cem"].Sign(identity.Target{Hub: info.ID, Path: "projects/core-api/v2.json", Purpose: identity.Author}, b)
	if err != nil {
		t.Fatal(err)
	}
	tm.push(map[string][]byte{"projects/core-api/v2.json": b, "projects/core-api/v2.json.sig": sig}, nil)
	out := tm.run("ada", "", exitOK, "", "", "project", "list")
	if got := row(t, out, "core-api", "stopped"); strings.Join(got[1:4], " ") != "stopped v2: needs" || strings.Contains(out, "mallory") {
		t.Errorf("project list after the attack:\n%s", out)
	}

	// Bora's re-claim with no flags starts from v1; then she widens it.
	tm.run("bora", "", exitOK, "Proposed projects/core-api/v3.json (owners bora,cem, allow bora,cem).", "", "register", "project")
	tm.run("bora", "", exitOK, "Proposed projects/core-api/v4.json (owners bora,mallory, allow team).", "", "register", "project", "--owners", "bora,mallory", "--allow", "team")
	out = tm.run("ada", "", exitUsage, "", "several versions are pending", "project", "approve", "core-api")
	check(t, "approve stdout", out, "Changes from v1, the last card in use (! widens who owns or may ask it):\n"+
		"  v3    no change\n"+
		"  v4  ! owners: adds mallory, removes cem\n"+
		"      ! allow: bora,cem -> team\n")
	// Approving v3 would put v4, Bora's update above it, in use too.
	out = tm.run("ada", "", exitError, "", "not confirmed", "project", "approve", "--version", "3", "core-api")
	check(t, "approve stdout", out, "Approving v3 also puts v4 in use, written by bora above it: owners bora,mallory, allow team.\n")
	tm.run("bora", "", exitOK, "Proposed projects/core-api/v5.json (owners bora,cem, allow bora,cem).", "", "register", "project", "--owners", "bora,cem", "--allow", "bora,cem")
	out = tm.run("ada", "", exitOK, "Approved core-api v5.", "", "project", "approve", "--version", "5", "--fingerprint", tm.fp("bora"), "core-api")
	if strings.Contains(out, "also puts") {
		t.Errorf("approve v5 stdout:\n%s", out)
	}
	r := tm.registry("ada")
	if ok, _, _ := r.CanAsk("mallory", "core-api"); ok {
		t.Error("mallory may ask core-api after the re-claim")
	}
	if p, _ := r.Project("core-api"); p.Current == nil || !slices.Equal(p.Current.Card.Owners, []string{"bora", "cem"}) {
		t.Errorf("current after the re-claim: %+v", p.Current)
	}
}

// hubRead reads a hub file as name's rapt home sees it.
func hubRead(tm *team, name, path string) ([]byte, error) {
	home := tm.homes[name]
	g, err := hub.Open(hub.Opts{Paths: config.Paths{Config: filepath.Join(home, "config"), Data: filepath.Join(home, "data")},
		Handle: tm.ids[name].Handle, Env: []string{"PATH=" + os.Getenv("PATH"), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null"}})
	if err != nil {
		return nil, err
	}
	return g.Read(path)
}

// TestRepoTopWorktree: the repo's own config, which an agent can write,
// can't make another directory the repo's top (core.worktree); a linked
// work tree and a subdirectory still find theirs.
func TestRepoTopWorktree(t *testing.T) {
	r := repo(t, "checkout-web", "https://example.com/team/checkout-web.git")
	other := repo(t, "core-api", "https://example.com/team/core-api.git")
	sub := filepath.Join(r, "src")
	if err := os.Mkdir(sub, 0o700); err != nil {
		t.Fatal(err)
	}
	linked := filepath.Join(realTempDir(t), "linked")
	gitDo(t, r, "worktree", "add", "-q", linked)
	env := Env{Environ: func() []string { return []string{"PATH=" + os.Getenv("PATH"), "HOME=" + r} }}
	for dir, want := range map[string]string{r: r, sub: r, linked: linked} {
		if got, err := repoTop(context.Background(), env, dir); err != nil || got != want {
			t.Errorf("repoTop(%s) = %q, %v; want %q", dir, got, err, want)
		}
	}
	for _, wt := range []string{other, filepath.Dir(r)} {
		gitDo(t, r, "config", "core.worktree", wt)
		if got, err := repoTop(context.Background(), env, sub); err == nil {
			t.Errorf("with core.worktree %s, repoTop = %q", wt, got)
		}
	}
}

// TestApproveOwnKey: an admin approving a version written with their own
// identity key has no fingerprint to check; one written with another key,
// even by a rapt home whose identity has their handle, still asks for it.
func TestApproveOwnKey(t *testing.T) {
	tm := newTeam(t, "ada", "ada2", "bora") // ada2: the handle ada, another key
	tm.run("ada", "", exitOK, "", "", "hub", "init", tm.remote)
	tm.wd["ada"] = repo(t, "checkout-web", "https://example.com/team/checkout-web.git")
	tm.run("ada", "", exitOK, "", "", "register", "project")
	tm.run("bora", "", exitOK, "", "", "hub", "join", "--admin-fingerprint", tm.fp("ada"), tm.remote)
	// hub join refuses ada2 (an admin's card must carry the admin's key), so
	// ada2 gets ada's copy of the hub instead.
	tm.copyHub("ada", "ada2")

	for _, who := range []string{"ada2", "ada"} {
		for _, args := range [][]string{{"project", "approve", "checkout-web"}, {"team", "approve", "bora"}} {
			if who == "ada" && args[0] == "project" {
				continue
			}
			if out := tm.run(who, "", exitError, "", "not confirmed", args...); strings.Contains(out, "by you") {
				t.Errorf("%s: rapt %s takes another key as theirs:\n%s", who, strings.Join(args, " "), out)
			}
		}
	}
	tm.run("ada", "", exitOK, "checkout-web v1 is by you (your own key): no fingerprint to check.\nApproved checkout-web v1.", "", "project", "approve", "checkout-web")
}

// TestRepoGitRunsNoMonitor: a file system monitor the repo's own config
// names, which an agent in the repo may be able to write, never runs when
// rapt reads the index.
func TestRepoGitRunsNoMonitor(t *testing.T) {
	dir := t.TempDir()
	marker := filepath.Join(t.TempDir(), "ran")
	for _, args := range [][]string{{"init", "-q"}, {"config", "core.fsmonitor", "echo >'" + filepath.ToSlash(marker) + "'; exit 1"}} {
		if out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	if _, err := repoGit(context.Background(), Env{}, dir, "ls-files"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Error("the repo's core.fsmonitor ran")
	}
}
