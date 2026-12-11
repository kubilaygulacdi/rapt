package cli

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io/fs"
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
)

// team is a test hub with one rapt home per person.
type team struct {
	t      *testing.T
	remote string
	homes  map[string]string // name -> RAPT_HOME
	wd     map[string]string // name -> working directory
	ids    map[string]identity.Identity
}

func newTeam(t *testing.T, people ...string) *team {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("skipping: the team commands need git on PATH")
	}
	tm := &team{t: t, remote: filepath.Join(t.TempDir(), "team.git"), homes: map[string]string{}, wd: map[string]string{}, ids: map[string]identity.Identity{}}
	for _, name := range people {
		tm.register(name, strings.TrimRight(name, "0123456789"))
	}
	return tm
}

// register makes a rapt home called name, for handle.
func (tm *team) register(name, handle string) {
	tm.t.Helper()
	home := tm.t.TempDir()
	tm.homes[name] = home
	tm.run(name, "", exitOK, "", "", "register", "user", "--handle", handle, "--name", strings.ToUpper(handle[:1])+handle[1:])
	id, err := identity.Load(filepath.Join(home, "config", "identity"))
	if err != nil {
		tm.t.Fatal(err)
	}
	tm.ids[name] = id
	// The gate in Claude Code is on by default; a team's homes start with
	// it off, and gateEnv turns it on where a test wants it.
	tm.run(name, "", exitOK, "", "", "experiment", "off", "claude-gate")
}

func (tm *team) fp(name string) string { return tm.ids[name].PublicKey().Fingerprint() }

// runTerm is run with stdout on a terminal: what the person reads there.
// 'rapt show' on a terminal shows its short view: pass --full for the
// exact text.
func (tm *team) runTerm(name, typed string, wantCode int, wantOut, wantErr string, args ...string) string {
	tm.t.Helper()
	outTerm = true
	defer func() { outTerm = false }()
	return tm.run(name, typed, wantCode, wantOut, wantErr, args...)
}

// run runs rapt as name; typed, unless "", is what they type on a terminal.
func (tm *team) run(name, typed string, wantCode int, wantOut, wantErr string, args ...string) string {
	tm.t.Helper()
	var code int
	var stdout, stderr string
	if typed == "" {
		code, stdout, stderr = runIn(tm.t, tm.homes[name], tm.wd[name], nil, args...)
	} else {
		code, stdout, stderr = runIn(tm.t, tm.homes[name], tm.wd[name], strings.NewReader(typed), args...)
	}
	if code != wantCode || !strings.Contains(stdout, wantOut) || !strings.Contains(stderr, wantErr) {
		tm.t.Fatalf("%s: rapt %s: code %d, stdout:\n%s\nstderr: %s\nwant code %d, stdout with %q, stderr with %q",
			name, strings.Join(args, " "), code, stdout, stderr, wantCode, wantOut, wantErr)
	}
	return stdout
}

// copyHub gives to's rapt home a copy of from's hub, as private as rapt
// keeps it: for a home hub join would refuse.
func (tm *team) copyHub(from, to string) {
	tm.t.Helper()
	b, err := os.ReadFile(filepath.Join(tm.homes[from], "config", "hub.json"))
	if err == nil {
		err = os.WriteFile(filepath.Join(tm.homes[to], "config", "hub.json"), b, 0o600)
	}
	if err == nil {
		err = os.CopyFS(filepath.Join(tm.homes[to], "data", "hub.git"), os.DirFS(filepath.Join(tm.homes[from], "data", "hub.git")))
	}
	if err == nil {
		err = filepath.WalkDir(filepath.Join(tm.homes[to], "data"), func(p string, d fs.DirEntry, err error) error {
			if err == nil && d.IsDir() {
				err = os.Chmod(p, 0o700)
			}
			return err
		})
	}
	if err != nil {
		tm.t.Fatal(err)
	}
}

// notJoined checks that name's rapt home holds no hub.
func (tm *team) notJoined(name string) {
	tm.t.Helper()
	for _, p := range []string{filepath.Join(tm.homes[name], "config", "hub.json"), filepath.Join(tm.homes[name], "data", "hub.git")} {
		if _, err := os.Stat(p); !errors.Is(err, fs.ErrNotExist) {
			tm.t.Fatalf("a refused join left %s", p)
		}
	}
}

// registry loads the registry as name's rapt home sees it.
func (tm *team) registry(name string) *registry.Registry {
	tm.t.Helper()
	home := tm.homes[name]
	g, err := hub.Open(hub.Opts{Paths: config.Paths{Config: filepath.Join(home, "config"), Data: filepath.Join(home, "data")},
		Handle: tm.ids[name].Handle, Env: []string{"PATH=" + os.Getenv("PATH"), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null"}})
	if err == nil {
		err = g.Sync(context.Background())
	}
	if err != nil {
		tm.t.Fatal(err)
	}
	r, err := registry.Load(g, g.Config().Pin)
	if err != nil {
		tm.t.Fatal(err)
	}
	return r
}

// member checks handle's key as name sees it.
func (tm *team) member(name, handle string, want identity.PublicKey) {
	tm.t.Helper()
	if k, _, err := tm.registry(name).Member(handle); err != nil || k != want {
		tm.t.Errorf("%s sees %s with key %s (%v), want %s", name, handle, k.Fingerprint(), err, want.Fingerprint())
	}
}

// push has a hub writer, outside rapt, commit files and symlinks.
func (tm *team) push(files map[string][]byte, links map[string]string) {
	tm.t.Helper()
	w := tm.t.TempDir()
	git := func(args ...string) {
		cmd := exec.Command("git", append([]string{"-c", "user.name=x", "-c", "user.email=x@example.com", "-c", "init.defaultBranch=main"}, args...)...)
		cmd.Dir, cmd.Env = w, []string{"PATH=" + os.Getenv("PATH"), "HOME=" + w, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null"}
		if out, err := cmd.CombinedOutput(); err != nil {
			tm.t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	git("clone", "-q", tm.remote, ".")
	for p, b := range files {
		os.MkdirAll(filepath.Dir(filepath.Join(w, p)), 0o700)
		if err := os.WriteFile(filepath.Join(w, p), b, 0o600); err != nil {
			tm.t.Fatal(err)
		}
	}
	for p, target := range links {
		os.MkdirAll(filepath.Dir(filepath.Join(w, p)), 0o700)
		if err := os.Symlink(target, filepath.Join(w, p)); err != nil {
			tm.t.Fatal(err)
		}
	}
	git("add", "-A")
	git("commit", "-q", "-m", "by hand")
	git("push", "-q", "origin", "HEAD:main")
}

// row is the team list row for handle with status, split into fields.
func row(t *testing.T, out, handle, status string) []string {
	t.Helper()
	for l := range strings.Lines(out) {
		if f := strings.Fields(l); len(f) > 0 && f[0] == handle && strings.Contains(l, status) {
			return f
		}
	}
	t.Fatalf("team list has no %s row for %s:\n%s", status, handle, out)
	return nil
}

// TestTeamFlow is the two-person flow on a local bare hub, with a rapt home
// each: Ada inits, Bora joins with Ada's fingerprint and is pending, Ada
// approves, and Bora is a member on both sides. Carol confirms by typing
// fingerprints on a terminal instead.
func TestTeamFlow(t *testing.T) {
	tm := newTeam(t, "ada", "bora", "carol")
	out := tm.run("ada", "", exitOK, "Created the hub.", "", "hub", "init", "--name", "Team", tm.remote)
	check(t, "init stdout", out, "rapt hub join --admin-fingerprint "+tm.fp("ada")+" "+tm.remote+"\n")
	out = tm.run("ada", "", exitOK, "HANDLE", "", "team", "list")
	if got, want := row(t, out, "ada", "approved"), []string{"ada", `"Ada"`, "approved", "v1", tm.fp("ada"), "admin"}; !slices.Equal(got, want) {
		t.Errorf("ada's row = %q, want %q", got, want)
	}

	// Unconfirmed: no flag off a terminal, a wrong fingerprint, a bare yes
	// or too short a suffix typed. Nothing is stored.
	out = tm.run("bora", "", exitError, "  admin  ada  "+tm.fp("ada")+"  (signed hub.json)\n", "not confirmed, so nothing was stored", "hub", "join", tm.remote)
	check(t, "join stdout", out, "The hub at "+tm.remote+":\n  id  ")
	check(t, "join stdout", out, "\n  name   \"Team\"\n")
	tm.notJoined("bora")
	tm.run("bora", "", exitError, "", "is not the fingerprint of ada (who signed hub.json); nothing was stored", "hub", "join", "--admin-fingerprint", tm.fp("bora"), tm.remote)
	tm.notJoined("bora")
	for _, typed := range []string{"yes\n", tm.fp("ada")[len(tm.fp("ada"))-15:] + "\n", tm.fp("bora") + "\n"} {
		tm.run("bora", typed, exitError, "Type the fingerprint of ada (who signed hub.json)", "not confirmed", "hub", "join", tm.remote)
		tm.notJoined("bora")
	}

	tm.run("bora", "", exitOK, "--admin-fingerprint matches ada (who signed hub.json).\nJoined the hub.", "", "hub", "join", "--admin-fingerprint", tm.fp("ada"), tm.remote)
	tm.run("carol", tm.fp("ada")[len(tm.fp("ada"))-16:]+"\n", exitOK, "Joined the hub.", "", "hub", "join", tm.remote)
	for _, name := range []string{"ada", "bora"} {
		out = tm.run(name, "", exitOK, "", "", "team", "list")
		if got, want := row(t, out, "bora", "pending"), []string{"bora", `"Bora"`, "pending", "v1", tm.fp("bora")}; !slices.Equal(got, want) {
			t.Errorf("bora's row = %q, want %q", got, want)
		}
	}

	tm.run("bora", "", exitError, "", "only an admin", "team", "approve", "bora")
	tm.run("ada", "", exitError, "", "has no people card version pending", "team", "approve", "dan")
	if out := tm.run("ada", "", exitError, "People card versions of bora:\n  v1  pending  \"Bora\"\n",
		"not confirmed", "team", "approve", "bora"); strings.Contains(out, "SHA256:") {
		t.Errorf("approving shows the hub's fingerprint, which the admin must have from the teammate:\n%s", out)
	}
	tm.run("ada", "", exitError, "", "no version pending above the current one matches", "team", "approve", "--fingerprint", tm.fp("carol"), "bora")
	tm.run("ada", "yes\n", exitError, "", "not confirmed", "team", "approve", "bora")
	tm.run("ada", "", exitOK, "Approved bora v1.", "", "team", "approve", "--fingerprint", tm.fp("bora"), "bora")
	tm.run("ada", tm.fp("carol")[len(tm.fp("carol"))-15:]+"\n", exitError, "", "not confirmed", "team", "approve", "carol")
	tm.run("ada", tm.fp("carol")[len(tm.fp("carol"))-16:]+"\n", exitOK, "Approved carol v1.", "", "team", "approve", "carol")
	tm.run("ada", "", exitError, "", "has no people card version pending", "team", "approve", "bora")

	for _, name := range []string{"ada", "bora"} {
		out = tm.run(name, "", exitOK, "", "", "team", "list")
		if got, want := row(t, out, "bora", "approved"), []string{"bora", `"Bora"`, "approved", "v1", tm.fp("bora")}; !slices.Equal(got, want) {
			t.Errorf("bora's row = %q, want %q", got, want)
		}
		tm.member(name, "bora", tm.ids["bora"].PublicKey())
	}
	// Joining again, as after losing the rapt home but not the key, adds
	// nothing.
	for _, p := range []string{filepath.Join(tm.homes["bora"], "data"), filepath.Join(tm.homes["bora"], "config", "hub.json")} {
		if err := os.RemoveAll(p); err != nil {
			t.Fatal(err)
		}
	}
	tm.run("bora", "", exitOK, "Joined the hub.", "", "hub", "join", "--admin-fingerprint", tm.fp("ada"), tm.remote)
	tm.run("ada", "", exitOK, "Synced: 0 new files", "", "hub", "sync")
}

// TestJoinMultiAdmin: a hub listing Ada's real key next to Mallory's, but
// signed by Mallory, can't be pinned with Ada's fingerprint: join confirms
// the admin who signed hub.json.
func TestJoinMultiAdmin(t *testing.T) {
	tm := newTeam(t, "ada", "bora", "mallory")
	if err := exec.Command("git", "init", "-q", "--bare", "--initial-branch=main", tm.remote).Run(); err != nil {
		t.Fatal(err)
	}
	ada, mal := tm.ids["ada"], tm.ids["mallory"]
	in := hub.Info{Rapt: 1, ID: strings.ToLower(rand.Text()), Name: "Team", Created: time.Now().UTC().Truncate(time.Second),
		Admins: []hub.Admin{{Handle: "ada", PublicKey: ada.PublicKey().String()}, {Handle: "mallory", PublicKey: mal.PublicKey().String()}}}
	b := in.Marshal()
	sig, err := mal.Sign(identity.Target{Hub: in.ID, Path: hub.InfoFile, Purpose: identity.Author}, b)
	if err != nil {
		t.Fatal(err)
	}
	files, err := registry.Genesis(mal, in)
	if err != nil {
		t.Fatal(err)
	}
	files[hub.InfoFile], files[hub.InfoFile+".sig"] = b, sig
	tm.push(files, nil)

	out := tm.run("bora", "", exitError, "", "is not the fingerprint of mallory (who signed hub.json)", "hub", "join", "--admin-fingerprint", tm.fp("ada"), tm.remote)
	check(t, "join stdout", out, "  admin  ada      "+tm.fp("ada")+"\n  admin  mallory  "+tm.fp("mallory")+"  (signed hub.json)\n")
	tm.notJoined("bora")
	tm.run("bora", tm.fp("ada")+"\n", exitError, "", "not confirmed", "hub", "join", tm.remote)
	tm.notJoined("bora")
	tm.run("bora", "", exitOK, "Joined the hub.", "", "hub", "join", "--admin-fingerprint", tm.fp("mallory"), tm.remote)
}

// TestHostileContent: a symlink, a directory or an oversized file at a card
// or signature path makes that version invalid; it never breaks a load.
func TestHostileContent(t *testing.T) {
	tm := newTeam(t, "ada")
	tm.run("ada", "", exitOK, "", "", "hub", "init", tm.remote)
	tm.push(map[string][]byte{
		"people/zed/v1.json":                 make([]byte, 2<<20),
		"people/yan/v1.json/x":               []byte("x"),
		"people/ada/v2.json":                 []byte("{}"),
		"people/ada/v2.json.sig.d/ada.sig/x": []byte("x"),
	}, map[string]string{"people/xia/v1.json": "../ada/v1.json", "people/ada/v2.json.sig": "../../hub.json"})
	out := tm.run("ada", "", exitOK, "", "", "team", "list")
	row(t, out, "ada", "approved v1")
	row(t, out, "ada", "invalid v2: not a canonical card")
	row(t, out, "zed", "invalid v1: too large")
	row(t, out, "yan", "invalid v1: not a regular file")
	tm.member("ada", "ada", tm.ids["ada"].PublicKey())
}

// TestSquatFlow: someone publishes a card for bora first. The real Bora
// still joins, her card goes on top, and Ada approves it by her
// fingerprint; the squatter's version stays below and never counts.
func TestSquatFlow(t *testing.T) {
	tm := newTeam(t, "ada", "bora")
	tm.register("fake", "bora")
	tm.run("ada", "", exitOK, "", "", "hub", "init", tm.remote)
	tm.run("fake", "", exitOK, "Joined the hub.", "", "hub", "join", "--admin-fingerprint", tm.fp("ada"), tm.remote)
	tm.run("bora", "", exitOK, "Joined the hub.", "", "hub", "join", "--admin-fingerprint", tm.fp("ada"), tm.remote)
	out := tm.run("ada", "", exitUsage, "  v1  pending", "several versions are pending", "team", "approve", "bora")
	check(t, "approve stdout", out, "  v2  pending")
	if strings.Contains(out, "SHA256:") {
		t.Errorf("approving shows the hub's fingerprints:\n%s", out)
	}
	tm.run("ada", "", exitOK, "Approved bora v2.", "", "team", "approve", "--fingerprint", tm.fp("bora"), "bora")
	tm.member("ada", "bora", tm.ids["bora"].PublicKey())
	tm.run("ada", "", exitError, "", "has no people card version pending", "team", "approve", "--version", "1", "bora")
}

// TestApproveReplacement: a version that replaces a member's key needs
// --fingerprint, even on a terminal.
func TestApproveReplacement(t *testing.T) {
	tm := newTeam(t, "ada", "bora", "bora2")
	tm.run("ada", "", exitOK, "", "", "hub", "init", tm.remote)
	tm.run("bora", "", exitOK, "", "", "hub", "join", "--admin-fingerprint", tm.fp("ada"), tm.remote)
	tm.run("ada", "", exitOK, "", "", "team", "approve", "--fingerprint", tm.fp("bora"), "bora")
	tm.run("bora2", "", exitOK, "", "", "hub", "join", "--admin-fingerprint", tm.fp("ada"), tm.remote) // a new key for bora
	out := tm.run("ada", tm.fp("bora2")+"\n", exitError, "  v2  pending", "then pass it with --fingerprint", "team", "approve", "bora")
	check(t, "approve stdout", out, "  v1  current")
	if strings.Contains(out, "SHA256:") {
		t.Errorf("approving a new key shows the hub's fingerprints:\n%s", out)
	}
	tm.member("ada", "bora", tm.ids["bora"].PublicKey())
	tm.run("ada", "", exitOK, "Approved bora v2.", "", "team", "approve", "--fingerprint", tm.fp("bora2"), "bora")
	tm.member("bora", "bora", tm.ids["bora2"].PublicKey())
}

// TestApproveRotationOwnKey: a version that replaces a member's key keeps
// its fingerprint prompt even when the new key is the approving admin's
// own: a rotation is checked with its owner, always.
func TestApproveRotationOwnKey(t *testing.T) {
	tm := newTeam(t, "ada", "bora", "bora2", "ada2")
	tm.run("ada", "", exitOK, "", "", "hub", "init", tm.remote)
	tm.run("bora", "", exitOK, "", "", "hub", "join", "--admin-fingerprint", tm.fp("ada"), tm.remote)
	tm.run("ada", "", exitOK, "", "", "team", "approve", "--fingerprint", tm.fp("bora"), "bora")
	tm.run("bora2", "", exitOK, "", "", "hub", "join", "--admin-fingerprint", tm.fp("ada"), tm.remote) // a new key for bora
	// ada2: the admin handle ada, with bora's new key as its own.
	tm.copyHub("ada", "ada2")
	from, to := filepath.Join(tm.homes["bora2"], "config", "identity"), filepath.Join(tm.homes["ada2"], "config", "identity")
	var info map[string]any
	b, err := os.ReadFile(filepath.Join(from, "identity.json"))
	if err == nil {
		err = json.Unmarshal(b, &info)
	}
	if err == nil {
		info["handle"] = "ada"
		b, _ = json.Marshal(info)
		err = os.WriteFile(filepath.Join(to, "identity.json"), b, 0o600)
	}
	if err == nil {
		b, err = os.ReadFile(filepath.Join(from, "key.pem"))
	}
	if err == nil {
		err = os.WriteFile(filepath.Join(to, "key.pem"), b, 0o600)
	}
	if err != nil {
		t.Fatal(err)
	}
	out := tm.run("ada2", tm.fp("bora2")+"\n", exitError, "  v2  pending", "then pass it with --fingerprint", "team", "approve", "bora")
	if strings.Contains(out, "by you") {
		t.Errorf("a rotation to the admin's own key skipped its prompt:\n%s", out)
	}
	tm.member("ada", "bora", tm.ids["bora"].PublicKey())
}
