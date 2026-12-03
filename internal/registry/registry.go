// Package registry is the hub's list of people and projects: who is a
// member, with which key, who is an admin, and who owns and may ask each
// project (docs/design.md §4.2, §4.3). It reads the hub only through
// hub.Transport and trusts only the pinned admin keys (hub.Pin). People
// cards and project cards share one machinery: versioned, append-only card
// files, each version judged on its own; project.go has the project rules.
//
// A person's card is versioned: people/<handle>/v<n>.json, with the
// author signature <file>.sig and an admin's countersignature
// <file>.sig.d/<admin>.sig. Each version is judged on its own. Version n
// is valid when:
//   - it is a canonical card of at most MaxCardSize bytes whose handle is
//     its directory and whose version is n, with rapt 1, created in UTC, a
//     valid name and a valid key;
//   - for an admin's handle, its key is that admin's pinned key;
//   - prev links it to the file one version below: null for v1, otherwise
//     the hex SHA-256 of v<n-1>.json's bytes, whatever that version's
//     status (v<n-1> must exist; one that isn't a regular file of at most
//     hub.MaxFileSize counts as empty);
//   - its author signature verifies with the card's own key;
//   - a pinned admin's countersignature verifies.
//
// A version that meets all but the last is pending; any other is invalid.
// The member's key is the one in the highest valid version, so neither an
// older version nor a pending or invalid one ever counts, and junk can't
// block a later version. Hub content never fails a load: a file that can't
// be read makes its version invalid, and a handle with more than
// MaxPersonFiles entries is flooded: nothing is read, and it has no key.
// Only a failure to read the hub is an error.
package registry

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/kubilaygulacdi/rapt/internal/hub"
	"github.com/kubilaygulacdi/rapt/internal/identity"
)

// Caps, so a hostile hub can't make rapt work for long.
const (
	MaxCardSize    = 4 << 10 // bytes in one card; a larger one is invalid
	MaxPersonFiles = 256     // entries in a card directory (people/<handle>/, projects/<slug>/); more and it is flooded
	MaxListed      = 256     // handles People (slugs Projects) reads; the rest are counted, not shown
	maxVersion     = 1 << 20 // larger version numbers are ignored
)

// Card is one version of a person's people card.
type Card struct {
	Rapt      int       `json:"rapt"`       // format version, 1
	Handle    string    `json:"handle"`     // must be the directory's name
	Name      string    `json:"name"`       // display name, identity.ValidName
	PublicKey string    `json:"public_key"` // identity.PublicKey text form
	Version   int       `json:"version"`    // n in v<n>.json
	Created   time.Time `json:"created"`    // UTC
	Prev      *string   `json:"prev"`       // hex SHA-256 of v<n-1>.json's bytes; null for v1
}

// Status is where a card version stands.
type Status string

const (
	Approved Status = "approved" // valid, see the package doc; for a project, it became current
	Pending  Status = "pending"  // valid but for an admin countersignature
	Stopped  Status = "stopped"  // a project version that left the project with no current card (project.go)
	Waiting  Status = "waiting"  // a project claim whose author is not approved yet: it counts for nothing (project.go)
	Invalid  Status = "invalid"
)

// entry is a card version as the registry found it. Card, Author and Key
// are set unless it is invalid; Reason, our own text, says why it isn't
// approved.
type entry[C any] struct {
	N      int
	Path   string
	Status Status
	Reason string
	Card   C
	Author string             // whose author signature verified
	Key    identity.PublicKey // the author's key
	raw    []byte
}

// Version is a people card version. Its Key is the card's own.
type Version = entry[Card]

// versions are the versions in a card directory.
type versions[C any] struct {
	Flooded  bool        // more than MaxPersonFiles entries: nothing was read
	Current  *entry[C]   // the card in use: the last version approved, unless a later one stopped it
	Settled  int         // the last version approved or stopped; versions up to it are history
	Versions []*entry[C] // every v<n>.json listed, ascending
}

// Pending returns the pending versions above Settled: the ones an admin
// can approve.
func (vs versions[C]) Pending() []*entry[C] {
	var out []*entry[C]
	for _, v := range vs.Versions {
		if v.Status == Pending && v.N > vs.Settled {
			out = append(out, v)
		}
	}
	return out
}

// next is the version a proposal takes: 1 + the end of the unbroken run
// v1, v2, … on the hub, whatever their status. A junk version beyond a gap,
// however high, takes no number from anyone.
func (vs versions[C]) next() int {
	n := 1
	for _, v := range vs.Versions { // ascending
		if v.N == n {
			n++
		}
	}
	return n
}

// Person is a handle's cards.
type Person struct {
	Handle string
	versions[Card]
}

// Registry is the people of one hub at the transport's local tip. It reads
// a person on first use and keeps them; load a new one after a Sync.
type Registry struct {
	t        hub.Transport
	hub      string
	admins   map[string]identity.PublicKey
	mu       sync.Mutex // guards people; never held while taking pmu
	people   map[string]Person
	pmu      sync.Mutex // guards projects; loading one reads people
	projects map[string]Project
}

// Load checks that t's hub.json is the one pinned and returns its
// registry. Only the pinned admin keys count as countersigners.
func Load(t hub.Transport, pin hub.Pin) (*Registry, error) {
	b, err := t.Read(hub.InfoFile)
	if err == nil {
		err = pin.Match(b)
	}
	if err != nil {
		return nil, err
	}
	r := &Registry{t: t, hub: pin.ID, admins: map[string]identity.PublicKey{}, people: map[string]Person{}, projects: map[string]Project{}}
	for _, a := range pin.Admins {
		if r.admins[a.Handle], err = identity.ParsePublicKey(a.PublicKey); err != nil {
			return nil, fmt.Errorf("pinned admin %s: %w", a.Handle, err)
		}
	}
	return r, nil
}

// Person reads handle's cards, people/<handle>/ and nothing else.
func (r *Registry) Person(handle string) (Person, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if p, ok := r.people[handle]; ok {
		return p, nil
	}
	p, err := r.load(handle)
	if err == nil {
		r.people[handle] = p
	}
	return p, err
}

// Member returns handle's key, from its highest valid card version.
func (r *Registry) Member(handle string) (identity.PublicKey, bool, error) {
	p, err := r.Person(handle)
	if err != nil || p.Current == nil {
		return identity.PublicKey{}, false, err
	}
	return p.Current.Key, true, nil
}

// AdminKey is handle's pinned admin key, if handle is a pinned admin.
func (r *Registry) AdminKey(handle string) (identity.PublicKey, bool) {
	k, ok := r.admins[handle]
	return k, ok
}

// IsAdmin reports whether handle is one of the pinned admins.
func (r *Registry) IsAdmin(handle string) bool { _, ok := r.admins[handle]; return ok }

// People returns, sorted by handle, the people of the first MaxListed
// handles in people/, and how many more handles there are. Membership
// never depends on it: Member reads the handle it is asked about.
func (r *Registry) People() ([]Person, int, error) {
	return list(r, "people", func(h string) bool { return identity.ValidHandle(h) == nil }, r.Person)
}

// list returns get of the first MaxListed valid names in dir, sorted, and
// how many more there are.
func list[T any](r *Registry, dir string, valid func(string) bool, get func(string) (T, error)) ([]T, int, error) {
	names, err := r.t.List(dir)
	if err != nil {
		return nil, 0, err
	}
	names = slices.DeleteFunc(names, func(n string) bool { return !valid(n) })
	more := max(0, len(names)-MaxListed)
	var out []T
	for _, n := range names[:len(names)-more] {
		x, err := get(n)
		if err != nil {
			return nil, 0, err
		}
		out = append(out, x)
	}
	return out, more, nil
}

// Members is People with a valid card.
func (r *Registry) Members() ([]Person, int, error) {
	return r.filter(func(p Person) bool { return p.Current == nil })
}

// Pending is People with a version an admin can approve.
func (r *Registry) Pending() ([]Person, int, error) {
	return r.filter(func(p Person) bool { return len(p.Pending()) == 0 })
}

func (r *Registry) filter(drop func(Person) bool) ([]Person, int, error) {
	ps, more, err := r.People()
	return slices.DeleteFunc(ps, drop), more, err
}

// load reads people/<handle>/.
func (r *Registry) load(handle string) (Person, error) {
	p := Person{Handle: handle}
	if identity.ValidHandle(handle) != nil {
		return p, nil
	}
	var err error
	p.versions, err = loadVersions(r, "people/"+handle, func(n int, _ *Version) (*Version, error) { return r.version(handle, n) })
	return p, err
}

// loadVersions reads the card versions in dir, ascending; judge judges v<n>
// given the current version so far. An approved version becomes current, a
// stopped one leaves none. A directory with more than MaxPersonFiles
// entries, or too many to list, is flooded.
func loadVersions[C any](r *Registry, dir string, judge func(n int, below *entry[C]) (*entry[C], error)) (versions[C], error) {
	var vs versions[C]
	names, err := r.t.List(dir)
	if vs.Flooded = errors.Is(err, hub.ErrTooLarge) || err == nil && len(names) > MaxPersonFiles; vs.Flooded {
		return vs, nil // hub content: no version counts, and the load goes on
	} else if err != nil {
		return vs, err
	}
	var ns []int
	for _, name := range names {
		s, _ := strings.CutPrefix(name, "v")
		s, ok := strings.CutSuffix(s, ".json")
		if n, err := strconv.Atoi(s); ok && err == nil && n >= 1 && n <= maxVersion && strconv.Itoa(n) == s {
			ns = append(ns, n)
		}
	}
	slices.Sort(ns)
	for _, n := range ns {
		v, err := judge(n, vs.Current)
		if err != nil {
			return vs, err
		}
		vs.Versions = append(vs.Versions, v)
		switch v.Status {
		case Approved:
			vs.Current, vs.Settled = v, n
		case Stopped:
			vs.Current, vs.Settled = nil, n
		}
	}
	return vs, nil
}

// version reads and judges v<n> of handle's card.
func (r *Registry) version(handle string, n int) (*Version, error) {
	dir := "people/" + handle
	path := vpath(dir, n)
	v, c := &Version{N: n, Path: path, Status: Invalid}, Card{}
	b, why, err := r.readCard(path, &c)
	if err != nil {
		return nil, err
	}
	switch {
	case why != "":
		v.Reason = why
	case c.Rapt != 1 || c.Handle != handle || c.Version != n || c.Created.IsZero() || c.Created.Location() != time.UTC || identity.ValidName(c.Name) != nil:
		v.Reason = "a field is wrong: rapt, handle, version, created or name"
	default:
		var kerr error
		if v.Key, kerr = identity.ParsePublicKey(c.PublicKey); kerr != nil {
			v.Reason = "public_key is not a valid key"
		} else if k, ok := r.admins[handle]; ok && k != v.Key {
			v.Reason = "an admin's card must carry the admin's pinned key"
		}
	}
	if v.Reason == "" {
		v.Reason, err = r.checkPrev(dir, n, c.Prev)
	}
	var sig []byte
	if err == nil && v.Reason == "" {
		sig, _, err = r.read(path + ".sig")
	}
	if err == nil && v.Reason == "" && identity.Verify(v.Key, handle, target(r.hub, path, identity.Author), b, sig) != nil {
		v.Reason = "no valid author signature with the card's own key"
	}
	if err != nil {
		return nil, err
	} else if v.Reason != "" {
		return v, nil
	}
	v.Author = handle
	return accept(r, v, c, b, true)
}

// readCard reads the card at path into c. One the hub's content makes
// unreadable comes back with why: missing, not a regular file, too large,
// not canonical.
func (r *Registry) readCard(path string, c any) ([]byte, string, error) {
	b, why, err := r.read(path)
	switch {
	case err != nil || why != "":
	case len(b) > MaxCardSize:
		why = fmt.Sprintf("larger than %d bytes", MaxCardSize)
	case hub.DecodeCanonical(b, c) != nil:
		why = "not a canonical card"
	}
	return b, why, err
}

// checkPrev says why prev doesn't link v<n> in dir to the file one version
// below: null for v1, otherwise the hex SHA-256 of v<n-1>.json's bytes,
// whatever that version's status. "" if it does.
func (r *Registry) checkPrev(dir string, n int, prev *string) (string, error) {
	if n == 1 && prev != nil {
		return "v1 must have prev null", nil
	} else if n == 1 {
		return "", nil
	}
	b, why, err := r.read(vpath(dir, n-1))
	if err == nil && (why == "missing" || prev == nil || *prev != sum(b)) {
		return fmt.Sprintf("prev is not the SHA-256 of v%d", n-1), nil
	}
	return "", err
}

// accept makes v, card c of bytes b with a valid author signature,
// approved, or, if it needs an admin and no pinned admin countersigned it,
// pending.
func accept[C any](r *Registry, v *entry[C], c C, b []byte, needAdmin bool) (*entry[C], error) {
	v.Card, v.raw, v.Status, v.Reason = c, b, Approved, ""
	if !needAdmin {
		return v, nil
	}
	for _, a := range slices.Sorted(maps.Keys(r.admins)) {
		sp, err := identity.SigPath(v.Path, identity.Countersign, a)
		cs, _, rerr := r.read(sp)
		if err = errors.Join(err, rerr); err != nil {
			return nil, err
		}
		if identity.Verify(r.admins[a], a, target(r.hub, v.Path, identity.Countersign), b, cs) == nil {
			return v, nil
		}
	}
	v.Status, v.Reason = Pending, "no admin countersignature"
	return v, nil
}

// read reads a hub file. One the hub's content makes unreadable comes back
// as nil and why: missing, not a regular file, too large. Only a failure
// to read the hub is an error.
func (r *Registry) read(path string) ([]byte, string, error) {
	b, err := r.t.Read(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil, "missing", nil
	case errors.Is(err, hub.ErrNotRegular):
		return nil, "not a regular file", nil
	case errors.Is(err, hub.ErrTooLarge):
		return nil, "too large", nil
	}
	return b, "", err
}

// Genesis returns the files of a new hub's admin card: v1, signed and
// countersigned by admin. hub init publishes them with hub.json.
func Genesis(admin identity.Identity, in hub.Info) (map[string][]byte, error) {
	return newCard(admin, in.ID, 1, nil, in.Created, true)
}

// Propose publishes id's card, pending until an admin approves it, as the
// version after the unbroken run v1, v2, … on the hub, linked to it. So a squatter's
// card or junk never blocks it; it is also how a key is rotated, with no
// old key needed. If another client takes that version first, it tries the
// next. It publishes nothing, and returns "", if id's key is already the
// handle's current key or pending above it.
func (r *Registry) Propose(ctx context.Context, id identity.Identity, created time.Time) (string, error) {
	if k, ok := r.admins[id.Handle]; ok && k != id.PublicKey() {
		return "", fmt.Errorf("%s is an admin of this hub, and an admin's card must carry the pinned admin key", id.Handle)
	}
	defer func() { r.mu.Lock(); delete(r.people, id.Handle); r.mu.Unlock() }()
	return propose(r, ctx, "people/"+id.Handle, func() (versions[Card], bool, error) {
		p, err := r.load(id.Handle)
		// A card of mine that says what id says: my key and my name. A
		// new name is a new version, which an admin approves as any.
		mine := func(v *Version) bool { return v.Key == id.PublicKey() && v.Card.Name == id.Name }
		return p.versions, p.Current != nil && mine(p.Current) || slices.ContainsFunc(p.Pending(), mine), err
	}, func(n int, prev []byte) (map[string][]byte, error) {
		return newCard(id, r.hub, n, prev, created, false)
	})
}

// propose publishes the files mk makes for version n of the card in dir,
// given v<n-1>'s bytes: n is versions.next. If n is taken (by another
// client, or by something List doesn't show), it tries the next. state reads the card's versions as they are, and whether there is
// nothing to publish; then propose publishes nothing and returns "".
func propose[C any](r *Registry, ctx context.Context, dir string, state func() (versions[C], bool, error),
	mk func(n int, prev []byte) (map[string][]byte, error)) (string, error) {
	for floor, try := 1, 0; try < 5; try++ {
		vs, done, err := state()
		if err != nil {
			return "", err
		} else if vs.Flooded {
			return "", fmt.Errorf("%s has more than %d entries, so rapt reads none of them: ask an admin", dir, MaxPersonFiles)
		} else if done {
			return "", nil
		}
		n := max(floor, vs.next())
		if n > maxVersion {
			return "", fmt.Errorf("%s has no version numbers left: ask an admin", dir)
		}
		var prev []byte
		if n > 1 {
			if prev, _, err = r.read(vpath(dir, n-1)); err != nil {
				return "", err
			}
		}
		files, err := mk(n, prev)
		if err == nil {
			err = r.t.Add(ctx, files, fmt.Sprintf("%s v%d", strings.Replace(dir, "/", ": ", 1), n))
		}
		if !errors.Is(err, hub.ErrPathTaken) {
			return vpath(dir, n), err
		}
		floor = n + 1
	}
	return "", errors.New("other clients kept taking the next card version: try again")
}

// Countersign returns admin's countersignature of p's version n, which
// must be pending above p's current version, as the file to publish.
// admin must hold its pinned admin key.
func (r *Registry) Countersign(admin identity.Identity, p Person, n int) (map[string][]byte, error) {
	return countersign(r, admin, p.Handle, p.versions, n)
}

func countersign[C any](r *Registry, admin identity.Identity, name string, vs versions[C], n int) (map[string][]byte, error) {
	if k, ok := r.admins[admin.Handle]; !ok || k != admin.PublicKey() {
		return nil, fmt.Errorf("%s is not an admin of this hub, or not with this key", admin.Handle)
	}
	i := slices.IndexFunc(vs.Pending(), func(v *entry[C]) bool { return v.N == n })
	if i < 0 {
		return nil, fmt.Errorf("%s has no pending version v%d above its current one", name, n)
	}
	v, files := vs.Pending()[i], map[string][]byte{}
	return files, sign(admin, r.hub, v.Path, identity.Countersign, v.raw, files)
}

// newCard returns the files publishing version n of id's card: the card
// and id's author signature, plus, with self, id's own countersignature.
// prev is v<n-1>'s bytes (ignored for v1).
func newCard(id identity.Identity, hubID string, n int, prev []byte, created time.Time, self bool) (map[string][]byte, error) {
	c := Card{Rapt: 1, Handle: id.Handle, Name: id.Name, PublicKey: id.PublicKey().String(), Version: n, Created: created}
	if n > 1 {
		h := sum(prev)
		c.Prev = &h
	}
	path, b := cardPath(id.Handle, n), hub.EncodeJSON(c)
	files := map[string][]byte{path: b}
	err := sign(id, hubID, path, identity.Author, b, files)
	if err == nil && self {
		err = sign(id, hubID, path, identity.Countersign, b, files)
	}
	return files, err
}

// sign adds to files id's signature, for purpose p, of b, the card at path.
func sign(id identity.Identity, hubID, path string, p identity.Purpose, b []byte, files map[string][]byte) error {
	sig, err := id.Sign(target(hubID, path, p), b)
	sp, perr := identity.SigPath(path, p, id.Handle)
	if err = errors.Join(err, perr); err == nil {
		files[sp] = sig
	}
	return err
}

func target(hubID, path string, p identity.Purpose) identity.Target {
	return identity.Target{Hub: hubID, Path: path, Purpose: p}
}

func cardPath(handle string, n int) string { return vpath("people/"+handle, n) }

func vpath(dir string, n int) string { return fmt.Sprintf("%s/v%d.json", dir, n) }

func sum(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}
