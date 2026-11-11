package cli

import (
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/kubilaygulacdi/poke/internal/config"
	"github.com/kubilaygulacdi/poke/internal/hub"
	"github.com/kubilaygulacdi/poke/internal/identity"
	"github.com/kubilaygulacdi/poke/internal/registry"
)

// TestTeamFlow is the two-person flow on a local bare hub, with a poke home
// each: Ada inits, Bora joins with Ada's fingerprint and is pending, Ada
// approves, and Bora is a member on both sides. Carol confirms on a
// terminal instead.
func TestTeamFlow(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("skipping: the team commands need git on PATH")
	}
	ada, bora, carol := t.TempDir(), t.TempDir(), t.TempDir()
	remote := filepath.Join(t.TempDir(), "team.git")
	run := func(home, typed string, wantCode int, wantOut, wantErr string, args ...string) string {
		t.Helper()
		var code int
		var stdout, stderr string
		if typed == "" {
			code, stdout, stderr = runHome(t, home, args...)
		} else {
			code, stdout, stderr = runTTY(t, home, strings.NewReader(typed), args...)
		}
		if code != wantCode || !strings.Contains(stdout, wantOut) || !strings.Contains(stderr, wantErr) {
			t.Fatalf("%s: poke %s: code %d, stdout:\n%s\nstderr: %s\nwant code %d, stdout with %q, stderr with %q",
				filepath.Base(home), strings.Join(args, " "), code, stdout, stderr, wantCode, wantOut, wantErr)
		}
		return stdout
	}
	fps := map[string]string{}
	for home, h := range map[string]string{ada: "ada", bora: "bora", carol: "carol"} {
		run(home, "", exitOK, "", "", "register", "user", "--handle", h, "--name", strings.ToUpper(h[:1])+h[1:])
		id, err := identity.Load(filepath.Join(home, "config", "identity"))
		if err != nil {
			t.Fatal(err)
		}
		fps[h] = id.PublicKey().Fingerprint()
	}
	notJoined := func(home string) {
		t.Helper()
		for _, p := range []string{filepath.Join(home, "config", "hub.json"), filepath.Join(home, "data", "hub.git")} {
			if _, err := os.Stat(p); !errors.Is(err, fs.ErrNotExist) {
				t.Fatalf("a refused join left %s", p)
			}
		}
	}
	// row is handle's row in team list, split into fields.
	row := func(out, handle, status string) []string {
		for l := range strings.Lines(out) {
			if f := strings.Fields(l); f[0] == handle && strings.Contains(l, status) {
				return f
			}
		}
		t.Fatalf("team list has no %s row for %s:\n%s", status, handle, out)
		return nil
	}

	out := run(ada, "", exitOK, "Created the hub.", "", "hub", "init", "--name", "Team", remote)
	check(t, "init stdout", out, "poke hub join --admin-fingerprint "+fps["ada"]+" "+remote+"\n")
	out = run(ada, "", exitOK, "HANDLE", "", "team", "list")
	if got, want := row(out, "ada", "approved"), []string{"ada", "Ada", "approved", "v1", fps["ada"], "admin"}; !slices.Equal(got, want) {
		t.Errorf("ada's row = %q, want %q", got, want)
	}

	// No confirmation, a wrong fingerprint, or no typed yes: nothing stored.
	out = run(bora, "", exitError, "  admin  ada  "+fps["ada"]+"\n", "not confirmed, so nothing was stored", "hub", "join", remote)
	check(t, "join stdout", out, "The hub at "+remote+":\n  id  ")
	notJoined(bora)
	run(bora, "", exitError, "", "matches no fingerprint above; nothing was stored", "hub", "join", "--admin-fingerprint", fps["bora"], remote)
	notJoined(bora)
	run(bora, "no\n", exitError, "Type yes to trust this hub", "not confirmed", "hub", "join", remote)
	notJoined(bora)

	run(bora, "", exitOK, "--admin-fingerprint matches "+fps["ada"]+".\nJoined the hub.", "", "hub", "join", "--admin-fingerprint", fps["ada"], remote)
	run(carol, "yes\n", exitOK, "Joined the hub.", "", "hub", "join", remote)
	for _, home := range []string{ada, bora} {
		out = run(home, "", exitOK, "", "", "team", "list")
		if got, want := row(out, "bora", "pending"), []string{"bora", "Bora", "pending", "v1", fps["bora"]}; !slices.Equal(got, want) {
			t.Errorf("bora's row = %q, want %q", got, want)
		}
	}

	run(bora, "", exitError, "", "only an admin", "team", "approve", "bora")
	run(ada, "", exitError, "", "has no pending people card", "team", "approve", "dan")
	run(ada, "", exitError, "Pending people card people/bora/v1.json:\n  handle       bora\n  name         Bora\n  fingerprint  "+fps["bora"]+"\n",
		"not confirmed", "team", "approve", "bora")
	run(ada, "", exitError, "", "matches no fingerprint", "team", "approve", "--fingerprint", fps["carol"], "bora")
	run(ada, "", exitOK, "Approved bora (v1).", "", "team", "approve", "--fingerprint", fps["bora"], "bora")
	run(ada, "yes\n", exitOK, "Approved carol (v1).", "", "team", "approve", "carol")
	run(ada, "", exitError, "", "has no pending people card", "team", "approve", "bora")

	for _, home := range []string{ada, bora} {
		out = run(home, "", exitOK, "", "", "team", "list")
		if got, want := row(out, "bora", "approved"), []string{"bora", "Bora", "approved", "v1", fps["bora"]}; !slices.Equal(got, want) {
			t.Errorf("bora's row = %q, want %q", got, want)
		}
		g, err := hub.Open(hub.Opts{Paths: config.Paths{Config: filepath.Join(home, "config"), Data: filepath.Join(home, "data")},
			Handle: "ada", Env: []string{"PATH=" + os.Getenv("PATH"), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null"}})
		if err != nil {
			t.Fatal(err)
		}
		r, err := registry.Load(g, g.Config().Pin)
		if err != nil {
			t.Fatal(err)
		}
		if k, ok := r.Member("bora"); !ok || k.Fingerprint() != fps["bora"] || len(r.Members()) != 3 || len(r.Pending()) != 0 {
			t.Errorf("%s's registry: bora %v, members %d, pending %d", home, ok, len(r.Members()), len(r.Pending()))
		}
	}
	// Joining again, as after losing the poke home but not the key, adds
	// nothing.
	if err := os.RemoveAll(filepath.Join(bora, "data")); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(bora, "config", "hub.json")); err != nil {
		t.Fatal(err)
	}
	run(bora, "", exitOK, "Joined the hub.", "", "hub", "join", "--admin-fingerprint", fps["ada"], remote)
	run(ada, "", exitOK, "Synced: 0 new files", "", "hub", "sync")
}
