package flow

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/kubilaygulacdi/rapt/internal/config"
	"github.com/kubilaygulacdi/rapt/internal/hub"
	"github.com/kubilaygulacdi/rapt/internal/identity"
	"github.com/kubilaygulacdi/rapt/internal/message"
)

func privateDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	return dir
}

func dismissalThread() message.Thread {
	now := time.Now().UTC().Truncate(time.Second)
	m := message.Message{ID: message.NewID(now), Thread: "T-7f3k9q", Seq: 1, Version: 1,
		From: "ada", To: message.To{Project: "core-api", Owners: []string{"bora"}},
		Kind: message.KindDocument, Created: now, Body: "# Refund webhook\n"}
	return message.Thread{ID: m.Thread, Messages: []message.Message{m}}
}

func TestDismissals(t *testing.T) {
	data := privateDir(t)
	open := func(id, handle string) Dismissals {
		p := config.Paths{Config: privateDir(t), Data: data}
		local := hub.Local{Pin: hub.Pin{ID: id, SHA256: strings.Repeat("0", 64), Admins: []hub.Admin{{}}}}
		if err := os.WriteFile(filepath.Join(p.Config, "hub.json"), hub.EncodeJSON(local), 0o600); err != nil {
			t.Fatal(err)
		}
		h, err := hub.Open(hub.Opts{Paths: p, Handle: handle})
		if err != nil {
			t.Fatal(err)
		}
		return (&Flow{Data: data, Hub: h, Me: identity.Identity{Handle: handle}}).Dismissals()
	}
	const id = "abcdefgh12345678"
	d, thread := open(id, "bora"), dismissalThread()
	if d.Dismissed(thread) {
		t.Fatal("dismissed without a marker")
	}
	if _, err := os.Stat(DismissalsDir(data)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("reading created the directory")
	}
	if err := d.Dismiss(thread); err != nil {
		t.Fatal(err)
	}
	if !open(id, "bora").Dismissed(thread) || open(id, "ada").Dismissed(thread) || open("abcdefgh12345679", "bora").Dismissed(thread) {
		t.Fatal("dismissal did not persist for just this person and hub")
	}
	m := thread.Messages[0]
	reply := m
	reply.Seq, reply.ID, reply.InReplyTo, reply.From = 2, message.NewID(m.Created), m.ID, "bora"
	thread.Messages = append(thread.Messages, reply)
	if d.Dismissed(thread) {
		t.Fatal("a reply did not bring the thread back")
	}
	if err := d.Dismiss(thread); err != nil || !d.Dismissed(thread) {
		t.Fatalf("dismiss the new revision: %v", err)
	}
	revised := m
	revised.Version, revised.Supersedes, revised.ID = 2, m.ID, message.NewID(m.Created)
	changed := m
	changed.Body += "Additional text\n"
	for name, first := range map[string]message.Message{"earlier seq revised": revised, "same id, other bytes": changed} {
		thread.Messages[0] = first
		if d.Dismissed(thread) {
			t.Errorf("%s: revision still dismissed", name)
		}
	}
}

func TestDismissMarker(t *testing.T) {
	d, thread := Dismissals{privateDir(t), "scope"}, dismissalThread()
	for _, bad := range []message.Thread{{ID: "../bad", Messages: thread.Messages}, {ID: thread.ID}} {
		if d.Dismiss(bad) == nil || d.Dismissed(bad) {
			t.Error("accepted invalid thread")
		}
	}
	if err := d.Dismiss(thread); err != nil {
		t.Fatal(err)
	}
	path, err := d.path(thread.ID, false)
	if err != nil {
		t.Fatal(err)
	}
	if st, err := os.Stat(path); err != nil || runtime.GOOS != "windows" && st.Mode().Perm() != 0o600 {
		t.Fatalf("marker permissions: %v, %v", st, err)
	}
	sum, err := os.ReadFile(path)
	if err != nil || len(sum) != sha256.Size || bytes.Contains(sum, []byte(thread.Messages[0].Body)) {
		t.Fatalf("want only a digest: %d bytes, %v", len(sum), err)
	}
	for _, corrupt := range [][]byte{nil, make([]byte, sha256.Size), append(sum, 0)} {
		if err := os.WriteFile(path, corrupt, 0o600); err != nil || d.Dismissed(thread) {
			t.Fatalf("corrupt marker: %v", err)
		}
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
	if d.Dismiss(thread) == nil || d.Dismissed(thread) {
		t.Error("failed rename treated as success")
	}
}

func TestDismissSymlinks(t *testing.T) {
	d, thread := Dismissals{privateDir(t), "scope"}, dismissalThread()
	if err := d.Dismiss(thread); err != nil {
		t.Fatal(err)
	}
	path, err := d.path(thread.ID, false)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{path, filepath.Dir(path)} {
		if err := os.Rename(p, p+".saved"); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(p+".saved", p); err != nil {
			t.Skipf("no symlinks: %v", err)
		}
		if d.Dismissed(thread) {
			t.Fatal("followed a symlink")
		}
		if p != path && d.Dismiss(thread) == nil {
			t.Error("wrote through a symlinked directory")
		}
		if err := os.Remove(p); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(p+".saved", p); err != nil {
			t.Fatal(err)
		}
	}
}
