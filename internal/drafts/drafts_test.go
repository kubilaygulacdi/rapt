package drafts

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
	"time"

	"github.com/kubilaygulacdi/poke/internal/audit"
	"github.com/kubilaygulacdi/poke/internal/message"
)

const thread = "T-7f3k9q"

func note(seq, version int, body string) message.Message {
	m := message.Message{
		ID: message.NewID(time.Now()), Thread: thread, Kind: message.KindNote, Seq: seq, Version: version,
		From: "bora", To: message.To{Project: "checkout-web", Owners: []string{"ada"}},
		Created: time.Date(2026, 11, 10, 16, 30, 11, 0, time.UTC), Body: body,
	}
	if version > 1 {
		m.Supersedes = message.NewID(time.Now())
	}
	return m
}

func newStore(t *testing.T) (*Store, *audit.Log, string) {
	t.Helper()
	data := filepath.Join(t.TempDir(), "data")
	log := audit.New(filepath.Join(data, "audit.jsonl"))
	return New(filepath.Join(data, "drafts"), log), log, data
}

func hash(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

func TestRoundTrip(t *testing.T) {
	s, log, data := newStore(t)
	m := note(4, 1, "Out until Monday.\n")
	if err := s.Save(m); err != nil {
		t.Fatal(err)
	}
	got, err := s.Load(thread, 4, 1)
	if err != nil || !reflect.DeepEqual(got, m) {
		t.Fatalf("Load = %+v, %v; want %+v", got, err, m)
	}
	file := filepath.Join(data, "drafts", thread, "004-note.v1.md")
	v1, err := os.ReadFile(file)
	if want, _ := message.Render(m); err != nil || string(v1) != string(want) {
		t.Fatalf("the file is not message.Render's bytes: %v", err)
	}
	for p, want := range map[string]fs.FileMode{
		filepath.Join(data, "drafts"): fs.ModeDir | 0o700, filepath.Dir(file): fs.ModeDir | 0o700, file: 0o600,
	} {
		if st, err := os.Stat(p); err != nil || st.Mode()&(fs.ModeDir|fs.ModePerm) != want {
			t.Errorf("%s: %v, want mode %v", p, err, want)
		}
	}

	m.Body = "Out until Tuesday.\n"
	if err := s.Save(m); err != nil {
		t.Fatal(err)
	}
	v2, _ := os.ReadFile(file)
	other := note(5, 1, "Back.\n")
	if err := s.Save(other); err != nil {
		t.Fatal(err)
	}
	if list, err := s.List(); err != nil || len(list) != 2 || !reflect.DeepEqual(list[0], m) || list[1].Seq != 5 {
		t.Errorf("List = %+v, %v", list, err)
	}
	if err := s.Delete(thread, 4, 1); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Load(thread, 4, 1); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("Load after Delete: %v, want fs.ErrNotExist", err)
	}

	entries, err := log.Read()
	if err != nil || len(entries) != 4 {
		t.Fatalf("audit log: %d entries, %v", len(entries), err)
	}
	path := "drafts/T-7f3k9q/004-note.v1.md"
	for i, want := range []audit.Entry{
		{Event: audit.DraftCreated, Path: path, ContentSHA256: hash(v1)},
		{Event: audit.DraftEdited, Path: path, ContentSHA256: hash(v2), Detail: "replaces sha256:" + hash(v1)},
		{Event: audit.DraftCreated, Path: "drafts/T-7f3k9q/005-note.v1.md", ContentSHA256: hash(mustRender(t, other))},
		{Event: audit.DraftDeleted, Path: path, ContentSHA256: hash(v2)},
	} {
		e := entries[i]
		if e.Event != want.Event || e.Path != want.Path || e.ContentSHA256 != want.ContentSHA256 ||
			e.Detail != want.Detail || e.Thread != thread || e.MsgID == "" {
			t.Errorf("entry %d = %+v, want %+v", i, e, want)
		}
	}
}

func mustRender(t *testing.T, m message.Message) []byte {
	data, err := message.Render(m)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// TestAtomicWrite checks that an edit lands as a new file renamed into
// place, not a rewrite of the old one, and leaves no temp file behind.
func TestAtomicWrite(t *testing.T) {
	s, _, data := newStore(t)
	m := note(1, 1, "first\n")
	m.Kind = message.KindNote
	if err := s.Save(m); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(data, "drafts", thread, "001-note.v1.md")
	before, _ := os.Stat(file)
	m.Body = "second\n"
	if err := s.Save(m); err != nil {
		t.Fatal(err)
	}
	after, _ := os.Stat(file)
	if os.SameFile(before, after) {
		t.Error("Save rewrote the draft in place instead of renaming a new file over it")
	}
	if names := dirNames(t, filepath.Dir(file)); len(names) != 1 {
		t.Errorf("thread directory holds %v, want only the draft", names)
	}
}

func dirNames(t *testing.T, dir string) []string {
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names
}

// TestAuditRequired checks that no draft changes without its audit entry.
func TestAuditRequired(t *testing.T) {
	s, _, data := newStore(t)
	logPath := filepath.Join(data, "audit.jsonl")

	// No log can be written: a new draft is not saved.
	if err := os.MkdirAll(logPath, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := s.Save(note(1, 1, "never saved\n")); err == nil {
		t.Fatal("Save succeeded without an audit entry")
	}
	if names := dirNames(t, filepath.Join(data, "drafts", thread)); len(names) != 0 {
		t.Errorf("a failed Save left %v", names)
	}

	// The log refuses appends: an edit and a delete leave the draft as it was.
	if err := os.Remove(logPath); err != nil {
		t.Fatal(err)
	}
	m := note(1, 1, "kept\n")
	if err := s.Save(m); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(logPath, 0o644); err != nil {
		t.Fatal(err)
	}
	edited := m
	edited.Body = "lost\n"
	if err := s.Save(edited); err == nil || !strings.Contains(err.Error(), "too open") {
		t.Errorf("Save with a failing log: %v", err)
	}
	if err := s.Delete(thread, 1, 1); err == nil {
		t.Error("Delete succeeded without an audit entry")
	}
	if got, err := s.Load(thread, 1, 1); err != nil || got.Body != "kept\n" {
		t.Errorf("draft after failed edit and delete: %q, %v", got.Body, err)
	}
	if names := dirNames(t, filepath.Join(data, "drafts", thread)); len(names) != 1 {
		t.Errorf("thread directory holds %v, want only the draft", names)
	}
}

func TestRejects(t *testing.T) {
	s, _, data := newStore(t)
	if err := s.Save(note(1, 1, "")); err == nil {
		t.Error("Save accepted an invalid message")
	}
	if err := s.Save(note(2, 1, "a note\n")); err != nil {
		t.Fatal(err)
	}
	closing := note(2, 1, "a close\n")
	closing.Kind = message.KindClose
	if err := s.Save(closing); err == nil || !strings.Contains(err.Error(), "another kind") {
		t.Errorf("Save of another kind at the same seq and version: %v", err)
	}
	for _, th := range []string{"../../etc", "T-7f3k9q/..", ""} {
		if _, err := s.Load(th, 1, 1); err == nil || errors.Is(err, fs.ErrNotExist) {
			t.Errorf("Load(%q): %v, want a rejection", th, err)
		}
	}
	if err := os.WriteFile(filepath.Join(data, "drafts", thread, "003-note.v1.md"), []byte("junk"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := s.List(); err == nil {
		t.Error("List skipped a file that is not a draft")
	}
	if err := os.Chmod(filepath.Join(data, "drafts"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := s.Save(note(4, 1, "x\n")); err == nil || !strings.Contains(err.Error(), "too open") {
		t.Errorf("Save into a 0755 drafts directory: %v", err)
	}
}
