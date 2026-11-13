// Package drafts keeps local, unapproved messages in <data>/drafts, one file
// per message version: drafts/<thread>/<seq>-<kind>.v<version>.md. That is
// the hub's file name without the hub's year folder, which only the hub
// knows. A file holds exactly message.Render's bytes, so the bytes a human
// approves are the bytes that get signed.
//
// A draft never leaves the machine: this package has no hub, git or network
// code. Every save and delete is audited before it takes effect; if the
// audit append fails, nothing changes. Saves and deletes hold a flock on
// drafts/.lock, so those from several processes run one at a time.
package drafts

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"github.com/kubilaygulacdi/poke/internal/audit"
	"github.com/kubilaygulacdi/poke/internal/config"
	"github.com/kubilaygulacdi/poke/internal/message"
	"github.com/kubilaygulacdi/poke/internal/safefs"
)

const (
	tempPrefix = ".draft-" // starts the name of a draft being written
	lockFile   = ".lock"
)

// Dir returns the drafts directory, <data>/drafts.
func Dir(p config.Paths) string { return filepath.Join(p.Data, "drafts") }

// Store is a drafts directory and the audit log its changes go to.
type Store struct {
	dir string
	log *audit.Log
}

// New returns the store in dir, auditing to log. It creates nothing.
func New(dir string, log *audit.Log) *Store { return &Store{dir: dir, log: log} }

// Save stores m as a draft, replacing the draft of the same thread, seq and
// version if there is one. It writes and syncs a temp file (0600) in the
// thread's directory (0700), appends draft.created, or draft.edited naming
// the hash it replaces, and only then renames the temp file into place. If
// the append fails, Save fails and the drafts are as they were. A crash in
// between leaves an audit entry without its draft, never the reverse.
func (s *Store) Save(m message.Message) error { return s.save(m, m.Seq) }

// Move moves the draft m to seq: Save at seq, auditing draft.edited naming
// the bytes it replaces, then removing the draft at m.Seq. A draft at seq
// is an error, never replaced. It returns the moved draft.
func (s *Store) Move(m message.Message, seq int) (message.Message, error) {
	from := m.Seq
	m.Seq = seq
	return m, s.save(m, from)
}

// save is Save, of a draft that was at seq from.
func (s *Store) save(m message.Message, from int) error {
	data, err := message.Render(m) // validates m, so m.Thread is safe in a path
	if err != nil {
		return fmt.Errorf("save draft: %w", err)
	}
	return s.locked("save draft", true, func() error {
		dir := filepath.Join(s.dir, m.Thread)
		if err := os.Mkdir(dir, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
			return err
		}
		if err := checkDir(dir); err != nil {
			return err
		}
		safefs.RemoveStaleTemps(dir, tempPrefix, os.Getuid()) // the lock rules out a save in progress
		name := fileName(m)
		entry := audit.Entry{
			Event: audit.DraftCreated, Thread: m.Thread, MsgID: m.ID,
			Path: path.Join("drafts", m.Thread, name), ContentSHA256: sum(data),
		}
		have, err := s.find(m.Thread, m.Seq, m.Version)
		switch {
		case err != nil:
			return err
		case have != "" && have != name:
			return fmt.Errorf("%q holds seq %d version %d as another kind", path.Join(m.Thread, have), m.Seq, m.Version)
		case have != "" && from != m.Seq:
			return fmt.Errorf("%q holds seq %d version %d already", path.Join(m.Thread, have), m.Seq, m.Version)
		case from != m.Seq:
			if have, err = s.existing(m.Thread, from, m.Version); err != nil {
				return err
			}
		}
		if have != "" {
			old, err := readFile(filepath.Join(dir, have))
			if err != nil {
				return err
			}
			entry.Event, entry.Detail = audit.DraftEdited, "replaces sha256:"+sum(old)
		}

		tmp, err := writeTemp(dir, data)
		if err != nil {
			return err
		}
		defer os.Remove(tmp) // fails harmlessly once renamed
		if _, err := s.log.Append(entry); err != nil {
			return err
		}
		if err := os.Rename(tmp, filepath.Join(dir, name)); err != nil {
			return err
		}
		if from != m.Seq {
			if err := os.Remove(filepath.Join(dir, have)); err != nil {
				return err
			}
		}
		safefs.SyncDir(dir)
		return nil
	})
}

// Load returns the draft of a thread's seq at a version. A missing draft is
// an error wrapping fs.ErrNotExist.
func (s *Store) Load(thread string, seq, version int) (message.Message, error) {
	name, err := s.existing(thread, seq, version)
	if err != nil {
		return message.Message{}, fmt.Errorf("load draft: %w", err)
	}
	m, err := s.read(thread, name)
	if err != nil {
		return message.Message{}, fmt.Errorf("load draft: %w", err)
	}
	return m, nil
}

// List returns every draft, by thread, seq and version. A file in a thread
// directory that is not a valid draft is an error, not skipped.
func (s *Store) List() ([]message.Message, error) {
	if err := checkDir(s.dir); errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	} else if err != nil {
		return nil, fmt.Errorf("list drafts: %w", err)
	}
	threads, err := os.ReadDir(s.dir)
	if err != nil {
		return nil, fmt.Errorf("list drafts: %w", err)
	}
	var out []message.Message
	for _, t := range threads {
		if !t.IsDir() || !message.ValidThreadID(t.Name()) {
			continue // the lock file, or a symlink, which is never followed
		}
		dir := filepath.Join(s.dir, t.Name())
		if err := checkDir(dir); err != nil {
			return nil, fmt.Errorf("list drafts: %w", err)
		}
		files, err := os.ReadDir(dir)
		if err != nil {
			return nil, fmt.Errorf("list drafts: %w", err)
		}
		for _, f := range files {
			if strings.HasPrefix(f.Name(), tempPrefix) {
				continue // a save in progress, or one a crash cut short
			}
			m, err := s.read(t.Name(), f.Name())
			if err != nil {
				return nil, fmt.Errorf("list drafts: %w", err)
			}
			out = append(out, m)
		}
	}
	slices.SortFunc(out, func(a, b message.Message) int {
		return cmp.Or(strings.Compare(a.Thread, b.Thread), cmp.Compare(a.Seq, b.Seq), cmp.Compare(a.Version, b.Version))
	})
	return out, nil
}

// Delete removes a draft. Like Save it audits first, draft.deleted with the
// hash of the bytes it removes: if the append fails, the draft stays. A
// draft that no longer parses can still be deleted.
func (s *Store) Delete(thread string, seq, version int) error {
	return s.locked("delete draft", false, func() error {
		name, err := s.existing(thread, seq, version)
		if err != nil {
			return err
		}
		file := filepath.Join(s.dir, thread, name)
		data, err := readFile(file)
		if err != nil {
			return err
		}
		m, _ := message.Parse(data) // only for the id, which is optional in the entry
		if _, err := s.log.Append(audit.Entry{
			Event: audit.DraftDeleted, Thread: thread, MsgID: m.ID,
			Path: path.Join("drafts", thread, name), ContentSHA256: sum(data),
		}); err != nil {
			return err
		}
		if err := os.Remove(file); err != nil {
			return err
		}
		safefs.SyncDir(filepath.Dir(file))
		return nil
	})
}

// locked runs fn holding an exclusive flock on drafts/.lock, creating the
// drafts directory first if create is set. op prefixes its errors.
func (s *Store) locked(op string, create bool, fn func() error) error {
	err := func() error {
		if create {
			if err := os.MkdirAll(s.dir, 0o700); err != nil {
				return err
			}
		}
		if err := checkDir(s.dir); err != nil {
			return err
		}
		f, err := os.OpenFile(filepath.Join(s.dir, lockFile), os.O_RDWR|os.O_CREATE|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0o600)
		if err != nil {
			return err
		}
		defer f.Close() // releases the lock
		if err := safefs.Lock(f, syscall.LOCK_EX); err != nil {
			return err
		}
		return fn()
	}()
	if err != nil {
		return fmt.Errorf("%s: %w", op, err)
	}
	return nil
}

// checkDir refuses a drafts or thread directory that is a symlink, isn't the
// user's own, or that group or others can access: drafts are unapproved
// text, possibly with secrets the scanner has not flagged yet.
func checkDir(dir string) error { return safefs.CheckDir(dir, os.Getuid(), 0o077, false) }

// find returns the file name of the draft of a thread's seq at a version,
// or "" if there is none. It rejects a thread that is not a thread id, so
// callers' input never escapes the drafts directory.
func (s *Store) find(thread string, seq, version int) (string, error) {
	if !message.ValidThreadID(thread) || seq < 1 || version < 1 {
		return "", fmt.Errorf("thread %q seq %d version %d cannot be a draft", thread, seq, version)
	}
	dir := filepath.Join(s.dir, thread)
	for _, d := range []string{s.dir, dir} {
		if err := checkDir(d); errors.Is(err, fs.ErrNotExist) {
			return "", nil
		} else if err != nil {
			return "", err
		}
	}
	files, err := os.ReadDir(dir)
	if err != nil {
		return "", err
	}
	prefix, suffix := fmt.Sprintf("%03d-", seq), fmt.Sprintf(".v%d.md", version)
	var found string
	for _, f := range files {
		if n := f.Name(); strings.HasPrefix(n, prefix) && strings.HasSuffix(n, suffix) {
			if found != "" {
				return "", fmt.Errorf("thread %s has two drafts of seq %d version %d", thread, seq, version)
			}
			found = n
		}
	}
	return found, nil
}

// existing is find, with a missing draft an error wrapping fs.ErrNotExist.
func (s *Store) existing(thread string, seq, version int) (string, error) {
	name, err := s.find(thread, seq, version)
	if err == nil && name == "" {
		err = fmt.Errorf("no draft of %s seq %d version %d: %w", thread, seq, version, fs.ErrNotExist)
	}
	return name, err
}

// read parses the draft thread/name and checks that it is where Save would
// have put it.
func (s *Store) read(thread, name string) (message.Message, error) {
	data, err := readFile(filepath.Join(s.dir, thread, name))
	if err != nil {
		return message.Message{}, err
	}
	m, err := message.Parse(data)
	if err == nil && (m.Thread != thread || fileName(m) != name) {
		err = fmt.Errorf("its front matter belongs in %s/%s", m.Thread, fileName(m))
	}
	if err != nil {
		return message.Message{}, fmt.Errorf("draft %q: %w", path.Join(thread, name), err)
	}
	return m, nil
}

// fileName is m's hub file name, such as 001-request.v1.md. The year only
// names the hub folder, which drafts don't have.
func fileName(m message.Message) string { return path.Base(message.LocationOf(0, m).Path()) }

// writeTemp writes data to a new synced temp file in dir, mode 0600, and
// returns its path.
func writeTemp(dir string, data []byte) (string, error) {
	f, err := os.CreateTemp(dir, tempPrefix+"*") // O_EXCL, 0600
	if err != nil {
		return "", err
	}
	_, err = f.Write(data)
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		os.Remove(f.Name())
		return "", err
	}
	return f.Name(), nil
}

// readFile reads a regular file of at most message.MaxSize bytes. As
// defence in depth, it opens with O_NOFOLLOW and O_NONBLOCK, so a symlink or
// a FIFO in the directory can neither redirect nor hang it.
func readFile(name string) ([]byte, error) {
	f, err := os.OpenFile(name, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if st, err := f.Stat(); err != nil || !st.Mode().IsRegular() {
		return nil, fmt.Errorf("%q is not a regular file", name)
	}
	data, err := io.ReadAll(io.LimitReader(f, message.MaxSize+1))
	if err == nil && len(data) > message.MaxSize {
		err = fmt.Errorf("%q is larger than a message can be (%d bytes)", name, message.MaxSize)
	}
	return data, err
}

func sum(data []byte) string {
	s := sha256.Sum256(data)
	return hex.EncodeToString(s[:])
}
