// Package hub is poke's transport: the hub, a git repository the team
// brings, that every member clones (docs/design.md §3).
//
// This package moves files and trusts nothing it reads beyond parsing it.
// hub.json is written unsigned for now; slice 5 (the registry) signs and
// verifies it, and every other trust decision lives there too.
package hub

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/kubilaygulacdi/poke/internal/identity"
)

// Transport is what later slices use to read and write the hub. Paths are
// hub-relative and must pass CheckPath.
type Transport interface {
	// ID is the hub id, pinned locally when this poke home joined the hub.
	ID() string
	// Sync fetches the hub and moves the local tip to its main. A main
	// that deletes or changes a file, or rewrote history, is refused with
	// an error matching ErrHistory.
	Sync(ctx context.Context) error
	// Read returns a regular file's exact bytes at the local tip, at most
	// MaxFileSize. A missing file is an error wrapping fs.ErrNotExist.
	Read(path string) ([]byte, error)
	// List returns the sorted names of the files and directories in a
	// directory at the local tip. A missing directory is empty.
	List(dir string) ([]string, error)
	// Add publishes new files in one commit. It never replaces a file: if a
	// path exists at the local tip, or at the hub's once a rejected push
	// makes it fetch, it returns a *PathTakenError and publishes nothing.
	Add(ctx context.Context, files map[string][]byte, msg string) error
}

// MaxFileSize is the largest file Read returns and Add writes.
const MaxFileSize = 1 << 20

var (
	// ErrPathTaken matches, with errors.Is, every *PathTakenError.
	ErrPathTaken = errors.New("hub path is taken")
	// ErrNotJoined: this poke home has no hub yet.
	ErrNotJoined = errors.New("not in a hub")
	// ErrJoined: this poke home already has a hub; v1 allows one.
	ErrJoined = errors.New("already in a hub")
	// ErrHistory matches the errors for a hub main that broke the
	// append-only rule. poke never adopts it.
	ErrHistory = errors.New("hub history is no longer append-only")

	errRewritten = historyError("hub history was rewritten (force-push or branch deletion)")
)

type historyError string

func (e historyError) Error() string        { return string(e) }
func (e historyError) Is(target error) bool { return target == ErrHistory }

// PathTakenError names a path Add found already on the hub, usually because
// another client added it first.
type PathTakenError struct{ Path string }

func (e *PathTakenError) Error() string        { return "hub path " + e.Path + " is taken" }
func (e *PathTakenError) Is(target error) bool { return target == ErrPathTaken }

// CheckPath accepts a hub path: identity.ValidHubPath, the rule signatures
// use, plus no segment starting with ".git" in any case, since git gives
// those names meaning (the repository itself, attributes, submodules).
func CheckPath(p string) error {
	if err := identity.ValidHubPath(p); err != nil {
		return err
	}
	for seg := range strings.SplitSeq(p, "/") {
		if len(seg) >= 4 && strings.EqualFold(seg[:4], ".git") {
			return fmt.Errorf("invalid hub path %.80q: names starting with .git are reserved for git", p)
		}
	}
	return nil
}

// Info is the hub's own hub.json, written by hub init. It is unsigned until
// slice 5, so nothing may trust it beyond parsing it.
type Info struct {
	Poke    int       `json:"poke"`    // format version, 1
	ID      string    `json:"id"`      // random; see identity.ValidHubID
	Name    string    `json:"name"`    // the team's name for the hub
	Admins  []string  `json:"admins"`  // handles; hub init makes the caller one
	Created time.Time `json:"created"` // UTC, whole seconds
}

const maxInfoSize = 16 << 10

// ParseInfo parses hub.json strictly: at most 16 KiB, one JSON object, no
// unknown fields, and valid values.
func ParseInfo(b []byte) (Info, error) {
	var in Info
	if len(b) > maxInfoSize {
		return in, fmt.Errorf("hub.json is larger than %d bytes", maxInfoSize)
	}
	if err := decodeStrict(b, &in); err != nil {
		return Info{}, fmt.Errorf("parse hub.json: %w", err)
	}
	return in, in.check()
}

func (in Info) check() error {
	errs := []error{identity.ValidHubID(in.ID), identity.ValidName(in.Name)}
	if in.Poke != 1 {
		errs = append(errs, fmt.Errorf("unsupported format poke: %d, want 1", in.Poke))
	}
	if in.Created.IsZero() {
		errs = append(errs, errors.New("created is missing"))
	}
	if len(in.Admins) == 0 {
		errs = append(errs, errors.New("admins is empty"))
	}
	for i, a := range in.Admins {
		errs = append(errs, identity.ValidHandle(a))
		if slices.Contains(in.Admins[:i], a) {
			errs = append(errs, fmt.Errorf("admin %s is listed twice", a))
		}
	}
	if err := errors.Join(errs...); err != nil {
		return fmt.Errorf("hub.json: %w", err)
	}
	return nil
}

// Marshal encodes in the way hub init writes it. Slice 5 signs this.
func (in Info) Marshal() []byte {
	b, _ := json.MarshalIndent(in, "", "  ") // plain fields: can't fail
	return append(b, '\n')
}

// Local is this poke home's hub, saved by hub init or join in
// <config>/hub.json, 0600.
type Local struct {
	URL    string    `json:"url"`    // as given; local paths made absolute
	ID     string    `json:"id"`     // pinned from hub.json at init or join
	Joined time.Time `json:"joined"` // UTC
}

// decodeStrict decodes exactly one JSON value into v, refusing unknown
// fields and trailing data.
func decodeStrict(b []byte, v any) error {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return err
	}
	if _, err := dec.Token(); err != io.EOF {
		return errors.New("trailing data after the JSON object")
	}
	return nil
}

var credRe = regexp.MustCompile(`([A-Za-z][A-Za-z0-9+.-]*://)[^/\s]*@`)

// Redact hides the user part of every URL in s, where a token can hide:
// https://user:token@host/x becomes https://***@host/x. Everything poke
// prints that might hold a URL, git's own messages included, goes through it.
func Redact(s string) string { return credRe.ReplaceAllString(s, "${1}***@") }
