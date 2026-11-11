package cli

import (
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/kubilaygulacdi/poke/internal/config"
	"github.com/kubilaygulacdi/poke/internal/responder"
)

// repo makes a git work tree at <tmp>/<name>, with origin remote and one
// commit on main, and returns its path.
func repo(t *testing.T, name, remote string) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), name)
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
// admin, Bora registers core-api from her repo, Ada approves it by Bora's
// fingerprint, and then Ada sees Bora as its owner and may poke it.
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
	tm.run("bora", "", exitError, "", "bora is not a member of this hub", "register", "project")
	tm.run("ada", "", exitOK, "", "", "team", "approve", "--fingerprint", tm.fp("bora"), "bora")
	tm.run("bora", "", exitUsage, "", `invalid project slug "Core"`, "register", "project", "--slug", "Core")
	tm.run("bora", "", exitUsage, "", "--allow: invalid handle", "register", "project", "--allow", "ada,", "--description", "x")

	mapping := filepath.Join(tm.homes["bora"], "config", "projects.json")
	out := tm.run("bora", "", exitOK, "", "", "register", "project", "--description", "Payments and refunds API")
	check(t, "register stdout", out, "Proposed projects/core-api/v1.json (owners bora, allow team). It is pending until an admin approves it with\n'poke project approve core-api'; give them your fingerprint, "+tm.fp("bora")+".\n")
	check(t, "register stdout", out, "Mapped core-api to "+core+` (branch "main") in `+mapping+"; this file stays on this machine.\n")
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
	tm.run("ada", "", exitError, "Pending card versions of core-api:\n  v1  by bora  "+tm.fp("bora")+"  owners bora  allow team  \"Payments and refunds API\"\n",
		"not confirmed", "project", "approve", "core-api")
	tm.run("ada", "yes\n", exitError, "", "not confirmed", "project", "approve", "core-api")
	tm.run("ada", "", exitError, "", "no pending version matches", "project", "approve", "--fingerprint", tm.fp("ada"), "core-api")
	tm.run("ada", "", exitOK, "--fingerprint matches bora's key (core-api v1's author).\nApproved core-api v1.", "", "project", "approve", "--fingerprint", tm.fp("bora"), "core-api")

	out = tm.run("ada", "", exitOK, "", "", "project", "list")
	if got := row(t, out, "core-api", "approved"); !slices.Equal(got[:5], []string{"core-api", "approved", "v1", "bora", "team"}) {
		t.Errorf("core-api's row = %q", got)
	}
	if ok, reason, err := tm.registry("ada").CanPoke("ada", "core-api"); !ok || err != nil {
		t.Errorf("CanPoke(ada, core-api) = %v, %q, %v", ok, reason, err)
	}

	// An owner's change needs no approval.
	tm.run("bora", "", exitOK, "Published projects/core-api/v2.json (owners bora, allow bora); it is valid now, since you own the project.", "", "register", "project", "--allow", "bora")
	out = tm.run("ada", "", exitOK, "", "", "project", "list")
	if got := row(t, out, "core-api", "approved"); !slices.Equal(got[:5], []string{"core-api", "approved", "v2", "bora", "bora"}) {
		t.Errorf("core-api's row = %q", got)
	}
	if ok, reason, _ := tm.registry("ada").CanPoke("ada", "core-api"); ok || !strings.Contains(reason, "allow list") {
		t.Errorf("CanPoke(ada, core-api) after allow bora = %v, %q", ok, reason)
	}

	// Bora's key rotation stops the card; her re-claim keeps its fields,
	// and Ada approves it by the new fingerprint.
	tm.register("bora2", "bora")
	tm.run("bora2", "", exitOK, "", "", "hub", "join", "--admin-fingerprint", tm.fp("ada"), tm.remote)
	tm.run("ada", "", exitOK, "", "", "team", "approve", "--fingerprint", tm.fp("bora2"), "bora")
	out = tm.run("ada", "", exitOK, "", "", "project", "list")
	if got := row(t, out, "core-api", "stopped"); strings.Join(got, " ") != "core-api stopped v2: needs re-claim: bora, its author, signed with a key that is no longer theirs - - - -" || strings.Contains(out, " v1") {
		t.Errorf("project list after the rotation:\n%s", out)
	}
	tm.wd["bora2"] = core
	tm.run("bora2", "", exitOK, "Proposed projects/core-api/v3.json (owners bora, allow bora). It is pending", "", "register", "project")
	tm.run("ada", "", exitOK, "Approved core-api v3.", "", "project", "approve", "--fingerprint", tm.fp("bora2"), "core-api")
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
	tm.run("bora", "", exitOK, "Proposed projects/core-api/v2.json", "", "register", "project")
	out := tm.run("ada", "", exitUsage, "  v1  by mallory  "+tm.fp("mallory"), "several versions are pending", "project", "approve", "core-api")
	check(t, "approve stdout", out, "  v2  by bora     "+tm.fp("bora"))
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
	} {
		if got := normalizeRemote(in); got != want {
			t.Errorf("normalizeRemote(%q) = %q, want %q", in, got, want)
		}
	}
}
