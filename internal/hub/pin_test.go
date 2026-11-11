package hub

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/kubilaygulacdi/poke/internal/identity"
)

// TestGenesis: init writes hub.json listing the admin's key, signed with
// it, plus setup's files, in one commit, and pins it; join verifies it,
// shows it to setup and pins the same.
func TestGenesis(t *testing.T) {
	needGit(t)
	remote := filepath.Join(t.TempDir(), "team.git")
	id := testID(t, "ada")
	ada, err := Init(ctx, person(t, "ada"), id, remote, "Team", func(_ *Git, in Info, _ Admin) (map[string][]byte, error) {
		return map[string][]byte{"people/ada/v1.json": []byte(in.ID + "\n"), InfoFile: []byte("setup can't replace hub.json")}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	b, sig := []byte(blob(t, remote, InfoFile)), []byte(blob(t, remote, InfoFile+".sig"))
	in, signer, err := VerifyInfo(b, sig)
	if err != nil || signer != in.Admins[0] || in.Name != "Team" || !reflect.DeepEqual(in.Admins, []Admin{{"ada", id.PublicKey().String()}}) {
		t.Fatalf("genesis hub.json %s: %+v, %v", b, in, err)
	}
	if err := identity.Verify(id.PublicKey(), "ada", identity.Target{Hub: in.ID, Path: InfoFile, Purpose: identity.Author}, b, sig); err != nil {
		t.Errorf("hub.json.sig is not ada's: %v", err)
	}
	if got := blob(t, remote, "people/ada/v1.json"); got != in.ID+"\n" {
		t.Errorf("setup's file = %q", got)
	}
	checkHistory(t, remote, 1, ada)
	sum := sha256.Sum256(b)
	want := Pin{ID: in.ID, SHA256: hex.EncodeToString(sum[:]), Admins: in.Admins}
	if !reflect.DeepEqual(ada.Config().Pin, want) {
		t.Errorf("ada's pin = %+v, want %+v", ada.Config().Pin, want)
	}

	var shown Info
	var signed Admin
	bora, err := Join(ctx, person(t, "bora"), remote, func(_ *Git, in Info, signer Admin) (map[string][]byte, error) {
		shown, signed = in, signer
		return map[string][]byte{"people/bora/v1.json": []byte("bora\n")}, nil
	})
	if err != nil || !reflect.DeepEqual(shown, in) || signed != in.Admins[0] || !reflect.DeepEqual(bora.Config().Pin, want) {
		t.Fatalf("Join: %v; setup saw %+v; pin %+v", err, shown, bora.Config().Pin)
	}
	checkHistory(t, remote, 2, bora)
	if got := gitOut(t, remote, "log", "-1", "--format=%s", "main"); got != "hub: join bora" {
		t.Errorf("join commit = %q", got)
	}
	if again, err := Open(bora.opts); err != nil || !reflect.DeepEqual(again.Config().Pin, want) {
		t.Errorf("Open: %+v, %v", again, err)
	}
}

// noJoin checks that a refused join left no hub config and no repo.
func noJoin(t *testing.T, o Opts, why string) {
	t.Helper()
	if _, err := Open(o); !errors.Is(err, ErrNotJoined) {
		t.Errorf("%s: Open = %v, want ErrNotJoined", why, err)
	}
	if _, err := os.Stat(filepath.Join(o.Paths.Data, "hub.git")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("%s left a repo: %v", why, err)
	}
}

// TestJoinUnconfirmed: when setup (the user's confirmation) refuses, join
// stores nothing and publishes nothing.
func TestJoinUnconfirmed(t *testing.T) {
	remote, _, _ := newHub(t)
	carol := person(t, "carol")
	_, err := Join(ctx, carol, remote, func(*Git, Info, Admin) (map[string][]byte, error) {
		return map[string][]byte{"people/carol/v1.json": []byte("x")}, errors.New("not confirmed")
	})
	if err == nil || err.Error() != "not confirmed" {
		t.Errorf("Join = %v, want setup's error", err)
	}
	noJoin(t, carol, "an unconfirmed join")
	checkHistory(t, remote, 1)
}

// TestJoinTampered: a hub whose hub.json changed after it was signed, or
// that has no signature, is refused before setup runs.
func TestJoinTampered(t *testing.T) {
	remote, _, _ := newHub(t)
	b, sig := blob(t, remote, InfoFile), blob(t, remote, InfoFile+".sig")
	for name, files := range map[string]map[string]string{
		"tampered": {InfoFile: strings.Replace(b, `"name": "team"`, `"name": "evil"`, 1), InfoFile + ".sig": sig},
		"unsigned": {InfoFile: b},
	} {
		evil := filepath.Join(t.TempDir(), "evil.git")
		gitOut(t, "", "init", "-q", "--bare", "--initial-branch=main", evil)
		work := t.TempDir()
		gitOut(t, work, "init", "-q", "--initial-branch=main")
		for p, c := range files {
			stage(t, work, "100644", p, c)
		}
		gitOut(t, work, "commit", "-q", "-m", "evil")
		gitOut(t, work, "push", "-q", evil, "main")
		carol := person(t, "carol")
		_, err := Join(ctx, carol, evil, func(*Git, Info, Admin) (map[string][]byte, error) {
			t.Errorf("%s: setup ran", name)
			return nil, nil
		})
		if err == nil || !strings.Contains(err.Error(), "hub.json.sig") {
			t.Errorf("Join(%s) = %v, want a hub.json.sig error", name, err)
		}
		noJoin(t, carol, name)
	}
}

// TestPinnedSync: once pinned, a tip whose hub.json isn't the pinned one is
// never adopted, and Info refuses it.
func TestPinnedSync(t *testing.T) {
	_, ada, bora := newHub(t)
	add(t, ada, "threads/a.md")
	cfg := configFile(bora.opts.Paths)
	b, err := os.ReadFile(cfg)
	if err != nil {
		t.Fatal(err)
	}
	other := sha256.Sum256([]byte("another hub.json"))
	writeFile(t, cfg, strings.Replace(string(b), bora.Config().SHA256, hex.EncodeToString(other[:]), 1), 0o600)
	g, err := Open(bora.opts)
	if err != nil {
		t.Fatal(err)
	}
	before, _ := g.tip(ctx)
	if err := g.Sync(ctx); err == nil || !strings.Contains(err.Error(), "pinned") {
		t.Errorf("Sync = %v, want a pin error", err)
	}
	if after, _ := g.tip(ctx); after != before {
		t.Errorf("Sync moved the tip from %s to %s", before, after)
	}
	if _, err := g.Info(); err == nil || !strings.Contains(err.Error(), "pinned") {
		t.Errorf("Info = %v, want a pin error", err)
	}

	// A config without a pin, as written before hubs were signed, is refused.
	writeFile(t, cfg, `{"url": "/x", "id": "`+bora.ID()+`", "joined": "2026-11-11T10:00:00Z"}`, 0o600)
	if _, err := Open(bora.opts); err == nil || !strings.Contains(err.Error(), "join again") {
		t.Errorf("Open(config without a pin) = %v", err)
	}
}
