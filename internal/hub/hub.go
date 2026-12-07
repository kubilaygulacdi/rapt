// Package hub is rapt's transport: the hub, a git repository the team
// brings, that every member clones (docs/design.md §3).
//
// This package moves files. The one trust decision it makes is the hub's
// root: hub init signs hub.json, join verifies that signature, and the
// rapt home pins hub.json's hash and admin keys (see Pin). Everything
// else, people cards first, is checked by internal/registry.
package hub

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/kubilaygulacdi/rapt/internal/identity"
)

// Transport is what later slices use to read and write the hub. Paths are
// hub-relative and must pass CheckPath.
type Transport interface {
	// ID is the hub id, pinned locally when this rapt home joined the hub.
	ID() string
	// Sync fetches the hub and moves the local tip to its main. A main
	// that deletes or changes a file, or rewrote history, is refused with
	// an error matching ErrHistory.
	Sync(ctx context.Context) error
	// Read returns a regular file's exact bytes at the local tip, at most
	// MaxFileSize. The error wraps fs.ErrNotExist for a missing file,
	// ErrNotRegular for anything else at path (a directory, symlink or
	// submodule) and ErrTooLarge for a larger file: the hub's content, not
	// a failure to read it.
	Read(path string) ([]byte, error)
	// Subdirs returns the directories in each of dirs at the local tip
	// whose names keep accepts, as full paths. A missing directory is
	// empty. Each of dirs is read on its own budget, and other names cost
	// only the reading: one over the budget is in tooLarge.
	Subdirs(dirs []string, keep func(name string) bool) (subs, tooLarge []string, err error)
	// ReadDir returns what Read would for each file below dir, by full
	// path, whose path relative to dir keep accepts (isDir false), going
	// down only into the folders it accepts (isDir true), at most max bytes
	// each. A path keep accepts that isn't a regular file is ErrNotRegular.
	// Other names cost only the reading, and a missing directory is empty;
	// more than the transport holds is an error wrapping ErrTooLarge.
	ReadDir(dir string, keep func(rel string, isDir bool) bool, max int) (map[string]File, error)
	// Add publishes new files in one commit. It never replaces a file: if a
	// path exists at the local tip, or at the hub's once a rejected push
	// makes it fetch, it returns a *PathTakenError and publishes nothing.
	// Messages, under threads/, are refused: they go through the approval
	// gate (Git.AddMessage).
	Add(ctx context.Context, files map[string][]byte, msg string) error
}

// MaxFileSize is the largest file Read returns and Add writes.
const MaxFileSize = 1 << 20

var (
	// ErrPathTaken matches, with errors.Is, every *PathTakenError.
	ErrPathTaken = errors.New("hub path is taken")
	// ErrNotRegular and ErrTooLarge: what is at a path can't be read as a
	// file. See Transport.
	ErrNotRegular = errors.New("not a regular file")
	ErrTooLarge   = errors.New("too large")
	// ErrNotJoined: this rapt home has no hub yet.
	ErrNotJoined = errors.New("not in a hub")
	// ErrJoined: this rapt home already has a hub; v1 allows one.
	ErrJoined = errors.New("already in a hub")
	// ErrHistory matches the errors for a hub main that broke the
	// append-only rule. rapt never adopts it.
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

// InfoFile is the hub's genesis file. It never changes: the hub only adds
// files.
const InfoFile = "hub.json"

// Info is hub.json, written once by hub init with its author signature,
// hub.json.sig, by an admin it lists.
type Info struct {
	Rapt    int       `json:"rapt"`    // format version, 1
	ID      string    `json:"id"`      // random; see identity.ValidHubID
	Name    string    `json:"name"`    // the team's name for the hub
	Created time.Time `json:"created"` // UTC, whole seconds
	Admins  []Admin   `json:"admins"`  // hub init makes the caller the one admin
}

// Admin is an admin as hub.json and the pin list it: the key is here, so
// trusting an admin depends on no people card.
type Admin struct {
	Handle    string `json:"handle"`
	PublicKey string `json:"public_key"` // identity.PublicKey text form
}

const maxInfoSize = 16 << 10

// ParseInfo parses hub.json strictly: at most 16 KiB, valid values, and
// exactly the bytes Marshal gives back, so one hub.json has one encoding.
func ParseInfo(b []byte) (Info, error) {
	var in Info
	if len(b) > maxInfoSize {
		return in, fmt.Errorf("hub.json is larger than %d bytes", maxInfoSize)
	}
	if err := DecodeCanonical(b, &in); err != nil {
		return Info{}, fmt.Errorf("parse hub.json: %w", err)
	}
	return in, in.check()
}

func (in Info) check() error {
	errs := []error{identity.ValidHubID(in.ID), identity.ValidName(in.Name)}
	if in.Rapt != 1 {
		errs = append(errs, fmt.Errorf("unsupported format rapt: %d, want 1", in.Rapt))
	}
	if in.Created.IsZero() || in.Created.Location() != time.UTC {
		errs = append(errs, errors.New("created is missing or not UTC (Z)"))
	}
	if len(in.Admins) == 0 {
		errs = append(errs, errors.New("admins is empty"))
	}
	for i, a := range in.Admins {
		_, err := identity.ParsePublicKey(a.PublicKey)
		errs = append(errs, identity.ValidHandle(a.Handle), err)
		if slices.ContainsFunc(in.Admins[:i], func(b Admin) bool { return b.Handle == a.Handle }) {
			errs = append(errs, fmt.Errorf("admin %.40q is listed twice", a.Handle))
		}
	}
	if err := errors.Join(errs...); err != nil {
		return fmt.Errorf("hub.json: %w", err)
	}
	return nil
}

// Marshal encodes in the way hub init writes and signs it.
func (in Info) Marshal() []byte { return EncodeJSON(in) }

// VerifyInfo parses hub.json and checks hub.json.sig: an author signature
// for this hub id and path, by an admin hub.json lists, with the key it
// lists. It returns that admin, the signer. The signature proves only that
// the signer's key wrote the admin list; join pins it only once the user
// confirms the signer's fingerprint, never another admin's.
func VerifyInfo(b, sig []byte) (Info, Admin, error) {
	in, err := ParseInfo(b)
	if err != nil {
		return Info{}, Admin{}, err
	}
	t := identity.Target{Hub: in.ID, Path: InfoFile, Purpose: identity.Author}
	for _, a := range in.Admins {
		k, _ := identity.ParsePublicKey(a.PublicKey) // checked by ParseInfo
		if identity.Verify(k, a.Handle, t, b, sig) == nil {
			return in, a, nil
		}
	}
	return Info{}, Admin{}, errors.New("hub.json.sig is not a valid signature by an admin hub.json lists")
}

// Pin is what a rapt home trusts about its hub, fixed at init or join:
// the hub id, the SHA-256 of hub.json's bytes and the admins' keys, which
// registry.Load parses.
type Pin struct {
	ID     string  `json:"id"`
	SHA256 string  `json:"hub_json_sha256"` // lowercase hex
	Admins []Admin `json:"admins"`
}

func pinOf(in Info, b []byte) Pin {
	sum := sha256.Sum256(b)
	return Pin{ID: in.ID, SHA256: hex.EncodeToString(sum[:]), Admins: in.Admins}
}

// Match checks that b, hub.json as read from the hub, is the pinned one.
func (p Pin) Match(b []byte) error {
	if sum := sha256.Sum256(b); hex.EncodeToString(sum[:]) != p.SHA256 {
		return errors.New("hub.json is not the one pinned when this rapt home joined the hub")
	}
	return nil
}

func (p Pin) check() error {
	if len(p.SHA256) != 2*sha256.Size || strings.Trim(p.SHA256, "0123456789abcdef") != "" || len(p.Admins) == 0 {
		return errors.New("the pin is incomplete: want hub_json_sha256 in lowercase hex, and admins")
	}
	return identity.ValidHubID(p.ID)
}

// Local is this rapt home's hub, saved by hub init or join in
// <config>/hub.json, 0600.
type Local struct {
	URL string `json:"url"` // as given; local paths made absolute
	Pin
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

// EncodeJSON is the encoding of signed hub JSON files: indented by two
// spaces, fields in struct order, a final newline.
func EncodeJSON(v any) []byte {
	b, _ := json.MarshalIndent(v, "", "  ") // plain fields: can't fail
	return append(b, '\n')
}

// DecodeCanonical decodes b into v, a pointer, accepting only the exact
// bytes EncodeJSON gives back for the result. encoding/json alone would
// take keys in any case, a key twice, other spacing and escapes.
func DecodeCanonical(b []byte, v any) error {
	if err := decodeStrict(b, v); err != nil {
		return err
	}
	if !bytes.Equal(EncodeJSON(v), b) {
		return errors.New("not in canonical form (key case or order, a duplicate key, spacing or escaping)")
	}
	return nil
}

var credRe = regexp.MustCompile(`([A-Za-z][A-Za-z0-9+.-]*://)[^/\s]*@`)

// Redact hides the user part of every URL in s, where a token can hide:
// https://user:token@host/x becomes https://***@host/x. Everything rapt
// prints that might hold a URL, git's own messages included, goes through it.
func Redact(s string) string { return credRe.ReplaceAllString(s, "${1}***@") }
