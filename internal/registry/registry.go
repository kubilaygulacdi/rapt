// Package registry is the hub's list of people: who is a member, with which
// key, and who is an admin (docs/design.md §4.2). It reads the hub only
// through hub.Transport and trusts only the pinned admin keys (hub.Pin).
//
// A person's card is versioned: people/<handle>/v<n>.json, with the
// author signature <file>.sig and an admin's countersignature
// <file>.sig.d/<admin>.sig. Each version is judged on its own. Version n
// is valid when:
//   - it is a canonical card of at most MaxCardSize bytes whose handle is
//     its directory and whose version is n, with poke 1, created in UTC, a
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
// MaxPersonFiles entries is flooded. Only a failure to read the hub is an
// error.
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

	"github.com/kubilaygulacdi/poke/internal/hub"
	"github.com/kubilaygulacdi/poke/internal/identity"
)

// Caps, so a hostile hub can't make poke work for long.
const (
	MaxCardSize    = 4 << 10 // bytes in one card; a larger one is invalid
	MaxPersonFiles = 256     // entries in people/<handle>/; more and the handle is flooded
	MaxListed      = 256     // handles People reads; the rest are counted, not shown
	maxVersion     = 1 << 20 // larger version numbers are ignored
)

// Card is one version of a person's people card.
type Card struct {
	Poke      int       `json:"poke"`       // format version, 1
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
	Approved Status = "approved" // valid, see the package doc
	Pending  Status = "pending"  // valid but for an admin countersignature
	Invalid  Status = "invalid"
)

// Version is a card version as the registry found it. Card and Key are
// set unless it is invalid; Reason, our own text, says why it isn't
// approved.
type Version struct {
	N      int
	Path   string
	Status Status
	Reason string
	Card   Card
	Key    identity.PublicKey
	raw    []byte
}

// Person is a handle's cards. Current is the highest valid version.
type Person struct {
	Handle   string
	Flooded  bool       // more than MaxPersonFiles entries: nothing was read
	Current  *Version   // nil if no version is valid
	Versions []*Version // every v<n>.json listed, ascending
}

// Pending returns the pending versions above Current: the ones an admin
// can approve.
func (p Person) Pending() []*Version {
	var out []*Version
	for _, v := range p.Versions {
		if v.Status == Pending && (p.Current == nil || v.N > p.Current.N) {
			out = append(out, v)
		}
	}
	return out
}

// Registry is the people of one hub at the transport's local tip. It reads
// a person on first use and keeps them; load a new one after a Sync.
type Registry struct {
	t      hub.Transport
	hub    string
	admins map[string]identity.PublicKey
	mu     sync.Mutex
	people map[string]Person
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
	r := &Registry{t: t, hub: pin.ID, admins: map[string]identity.PublicKey{}, people: map[string]Person{}}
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

// IsAdmin reports whether handle is one of the pinned admins.
func (r *Registry) IsAdmin(handle string) bool { _, ok := r.admins[handle]; return ok }

// People returns, sorted by handle, the people of the first MaxListed
// handles in people/, and how many more handles there are. Membership
// never depends on it: Member reads the handle it is asked about.
func (r *Registry) People() ([]Person, int, error) {
	names, err := r.t.List("people")
	if err != nil {
		return nil, 0, err
	}
	names = slices.DeleteFunc(names, func(h string) bool { return identity.ValidHandle(h) != nil })
	more := max(0, len(names)-MaxListed)
	var out []Person
	for _, h := range names[:len(names)-more] {
		p, err := r.Person(h)
		if err != nil {
			return nil, 0, err
		}
		out = append(out, p)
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
	names, err := r.t.List("people/" + handle)
	if p.Flooded = errors.Is(err, hub.ErrTooLarge) || len(names) > MaxPersonFiles; p.Flooded || err != nil {
		return p, err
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
		v, err := r.version(handle, n)
		if err != nil {
			return p, err
		}
		p.Versions = append(p.Versions, v)
		if v.Status == Approved {
			p.Current = v
		}
	}
	return p, nil
}

// version reads and judges v<n> of handle's card.
func (r *Registry) version(handle string, n int) (*Version, error) {
	path := cardPath(handle, n)
	v, c := &Version{N: n, Path: path, Status: Invalid}, Card{}
	b, why, err := r.read(path)
	if err != nil {
		return nil, err
	}
	switch {
	case why != "":
		v.Reason = why
	case len(b) > MaxCardSize:
		v.Reason = fmt.Sprintf("larger than %d bytes", MaxCardSize)
	case hub.DecodeCanonical(b, &c) != nil:
		v.Reason = "not a canonical card"
	case c.Poke != 1 || c.Handle != handle || c.Version != n || c.Created.IsZero() || c.Created.Location() != time.UTC || identity.ValidName(c.Name) != nil:
		v.Reason = "a field is wrong: poke, handle, version, created or name"
	default:
		if v.Key, err = identity.ParsePublicKey(c.PublicKey); err != nil {
			v.Reason = "public_key is not a valid key"
		} else if k, ok := r.admins[handle]; ok && k != v.Key {
			v.Reason = "an admin's card must carry the admin's pinned key"
		}
	}
	if v.Reason != "" {
		return v, nil
	}
	if n == 1 && c.Prev != nil {
		v.Reason = "v1 must have prev null"
		return v, nil
	} else if n > 1 {
		prev, why, err := r.read(cardPath(handle, n-1))
		if err != nil {
			return nil, err
		}
		if why == "missing" || c.Prev == nil || *c.Prev != sum(prev) {
			v.Reason = fmt.Sprintf("prev is not the SHA-256 of v%d", n-1)
			return v, nil
		}
	}
	sig, _, err := r.read(path + ".sig")
	if err != nil {
		return nil, err
	}
	if identity.Verify(v.Key, handle, target(r.hub, path, identity.Author), b, sig) != nil {
		v.Reason = "no valid author signature with the card's own key"
		return v, nil
	}
	v.Card, v.raw, v.Status, v.Reason = c, b, Pending, "no admin countersignature"
	for _, a := range slices.Sorted(maps.Keys(r.admins)) {
		sp, err := identity.SigPath(path, identity.Countersign, a)
		cs, _, rerr := r.read(sp)
		if err = errors.Join(err, rerr); err != nil {
			return nil, err
		}
		if identity.Verify(r.admins[a], a, target(r.hub, path, identity.Countersign), b, cs) == nil {
			v.Status, v.Reason = Approved, ""
			break
		}
	}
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
// version above the highest one on the hub, linked to it. So a squatter's
// card or junk never blocks it; it is also how a key is rotated, with no
// old key needed. If another client takes that version first, it tries the
// next. It publishes nothing, and returns "", if id's key is already the
// handle's current key or pending above it.
func (r *Registry) Propose(ctx context.Context, id identity.Identity, created time.Time) (string, error) {
	if k, ok := r.admins[id.Handle]; ok && k != id.PublicKey() {
		return "", fmt.Errorf("%s is an admin of this hub, and an admin's card must carry the pinned admin key", id.Handle)
	}
	for floor, try := 1, 0; try < 5; try++ {
		p, err := r.load(id.Handle)
		if err != nil {
			return "", err
		} else if p.Flooded {
			return "", fmt.Errorf("people/%s has more than %d entries, so poke reads none of them: ask an admin", id.Handle, MaxPersonFiles)
		}
		mine := func(v *Version) bool { return v.Key == id.PublicKey() }
		if p.Current != nil && mine(p.Current) || slices.ContainsFunc(p.Pending(), mine) {
			return "", nil
		}
		n := floor
		if len(p.Versions) > 0 {
			n = max(n, p.Versions[len(p.Versions)-1].N+1)
		}
		if n > maxVersion {
			return "", fmt.Errorf("people/%s has no version numbers left: ask an admin", id.Handle)
		}
		var prev []byte
		if n > 1 {
			if prev, _, err = r.read(cardPath(id.Handle, n-1)); err != nil {
				return "", err
			}
		}
		files, err := newCard(id, r.hub, n, prev, created, false)
		if err == nil {
			err = r.t.Add(ctx, files, fmt.Sprintf("people: %s v%d", id.Handle, n))
		}
		r.mu.Lock()
		delete(r.people, id.Handle)
		r.mu.Unlock()
		if !errors.Is(err, hub.ErrPathTaken) {
			return cardPath(id.Handle, n), err
		}
		floor = n + 1
	}
	return "", errors.New("other clients kept taking the next card version: try again")
}

// Countersign returns admin's countersignature of p's version n, which
// must be pending above p's current version, as the file to publish.
// admin must hold its pinned admin key.
func (r *Registry) Countersign(admin identity.Identity, p Person, n int) (map[string][]byte, error) {
	if k, ok := r.admins[admin.Handle]; !ok || k != admin.PublicKey() {
		return nil, fmt.Errorf("%s is not an admin of this hub, or not with this key", admin.Handle)
	}
	i := slices.IndexFunc(p.Pending(), func(v *Version) bool { return v.N == n })
	if i < 0 {
		return nil, fmt.Errorf("%s has no pending version v%d above its current one", p.Handle, n)
	}
	v, files := p.Pending()[i], map[string][]byte{}
	return files, sign(admin, r.hub, v.Path, identity.Countersign, v.raw, files)
}

// newCard returns the files publishing version n of id's card: the card
// and id's author signature, plus, with self, id's own countersignature.
// prev is v<n-1>'s bytes (ignored for v1).
func newCard(id identity.Identity, hubID string, n int, prev []byte, created time.Time, self bool) (map[string][]byte, error) {
	c := Card{Poke: 1, Handle: id.Handle, Name: id.Name, PublicKey: id.PublicKey().String(), Version: n, Created: created}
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

func cardPath(handle string, n int) string { return fmt.Sprintf("people/%s/v%d.json", handle, n) }

func sum(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}
