package flow

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"syscall"

	"github.com/kubilaygulacdi/rapt/internal/identity"
	"github.com/kubilaygulacdi/rapt/internal/message"
	"github.com/kubilaygulacdi/rapt/internal/safefs"
)

// Dismissals records which threads I removed from my lists on this machine.
// It can stay with the inbox snapshot without keeping my signing key.
type Dismissals struct {
	data, scope string
}

// Dismissals returns the local markers for me on this hub.
func (f *Flow) Dismissals() Dismissals {
	if f.Hub == nil || identity.ValidHubID(f.Hub.ID()) != nil || identity.ValidHandle(f.Me.Handle) != nil || !filepath.IsAbs(f.Data) {
		return Dismissals{}
	}
	scope := fmt.Sprintf("%s %s %s", f.Hub.ID(), f.Me.Handle, f.Me.PublicKey())
	return Dismissals{f.Data, fmt.Sprintf("%x", sha256.Sum256([]byte(scope)))}
}

// DismissalsDir holds one local marker per hub, person and thread.
func DismissalsDir(data string) string { return filepath.Join(data, "dismissed") }

func (d Dismissals) path(thread string, create bool) (string, error) {
	if d.data == "" || !message.ValidThreadID(thread) {
		return "", errors.New("no local inbox or invalid thread id")
	}
	if err := safefs.CheckDir(d.data, os.Getuid(), 0o022, false); err != nil {
		return "", err
	}
	dir := DismissalsDir(d.data)
	if create {
		if err := os.Mkdir(dir, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
			return "", err
		}
	}
	if err := safefs.CheckDir(dir, os.Getuid(), 0o077, false); err != nil {
		return "", err
	}
	return filepath.Join(dir, d.scope+"-"+thread), nil
}

// revision hashes the exact signed bytes of each current message, including
// a newer version at an earlier seq. Only the digest goes to disk.
func revision(t message.Thread) ([]byte, error) {
	if len(t.Messages) == 0 {
		return nil, errors.New("empty thread")
	}
	h := sha256.New()
	for _, m := range t.Messages {
		if m.Thread != t.ID {
			return nil, errors.New("message belongs to another thread")
		}
		raw, err := message.Render(m)
		if err != nil {
			return nil, err
		}
		sum := sha256.Sum256(raw)
		h.Write(sum[:])
	}
	return h.Sum(nil), nil
}

// Dismiss records the revision shown to the person, as returned by Status.
// A concurrent reply is never part of that revision.
func (d Dismissals) Dismiss(t message.Thread) error {
	sum, err := revision(t)
	if err != nil {
		return fmt.Errorf("dismiss thread: %w", err)
	}
	path, err := d.path(t.ID, true)
	if err != nil {
		return fmt.Errorf("dismiss thread: %w", err)
	}
	dir := filepath.Dir(path)
	f, err := os.CreateTemp(dir, ".dismiss-*")
	if err != nil {
		return fmt.Errorf("dismiss thread: %w", err)
	}
	_, err = f.Write(sum)
	if err = cmp.Or(err, f.Sync(), f.Close()); err == nil {
		err = os.Rename(f.Name(), path)
	}
	if err != nil {
		os.Remove(f.Name())
		return fmt.Errorf("dismiss thread: %w", err)
	}
	safefs.SyncDir(dir)
	return nil
}

// Dismissed reports whether this exact revision was dismissed. An absent
// or unreadable marker always leaves the thread visible.
func (d Dismissals) Dismissed(t message.Thread) bool {
	path, err := d.path(t.ID, false)
	if err != nil {
		return false
	}
	f, err := os.OpenFile(path, os.O_RDONLY|safefs.NoFollow|syscall.O_NONBLOCK, 0)
	if err != nil {
		return false
	}
	defer f.Close()
	if st, err := f.Stat(); err != nil || !st.Mode().IsRegular() || safefs.CheckOwner(path, st, os.Getuid(), 0o077) != nil {
		return false
	}
	got, err := io.ReadAll(io.LimitReader(f, sha256.Size+1))
	if err != nil || len(got) != sha256.Size {
		return false
	}
	sum, err := revision(t)
	return err == nil && bytes.Equal(got, sum)
}
