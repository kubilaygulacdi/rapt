// Package registry is the hub's list of people: who is a member, with which
// key, and who is an admin (docs/design.md §4.2). It reads the hub only
// through hub.Transport and trusts only the pinned admin keys (hub.Pin).
//
// A person's card is versioned: people/<handle>/v<n>.json, with the
// author signature <file>.sig, made with the key the card declares, and an
// admin's countersignature <file>.sig.d/<admin>.sig. Version n is valid
// when it is a canonical card for <handle> and n, its author signature
// verifies with its own key, a pinned admin's countersignature verifies,
// and it links to the previous valid version: v1 has prev null, and vn
// (n > 1) needs v<n-1> valid and prev the SHA-256 of v<n-1>'s bytes. The
// member's key is the one in the highest valid version. The first version
// that isn't valid is pending (it lacks only the countersignature) or
// invalid, and is never used; nothing after it is read, since it could
// never link to a valid version.
package registry

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"slices"
	"time"

	"github.com/kubilaygulacdi/poke/internal/hub"
	"github.com/kubilaygulacdi/poke/internal/identity"
)

// Caps on what Load reads, so a hostile hub can't make it work for long.
const (
	MaxPeople   = 256     // entries in people/; more is an error
	MaxVersions = 64      // versions read per person; later ones are ignored
	MaxCardSize = 4 << 10 // bytes in one card; a larger one is invalid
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
	Invalid  Status = "invalid"  // malformed, badly signed or not linked
)

// Version is a card version as Load found it. Card and Key are set only if
// it is approved or pending; Reason, our own text, says why it is not
// approved.
type Version struct {
	Path   string
	Status Status
	Reason string
	Card   Card
	Key    identity.PublicKey
	raw    []byte
}

// Person is a handle's cards: Current is the highest valid version, Next
// the first one that isn't valid. Either may be nil.
type Person struct {
	Handle        string
	Current, Next *Version
}

// Registry is the people of one hub, as validated by Load.
type Registry struct {
	hub    string
	admins map[string]identity.PublicKey
	people map[string]Person
}

// Load reads and validates every people card at t's local tip. pin is
// what the poke home pinned for t: hub.json must still match it, and only
// its admin keys count as countersigners.
func Load(t hub.Transport, pin hub.Pin) (*Registry, error) {
	b, err := t.Read(hub.InfoFile)
	if err == nil {
		err = pin.Match(b)
	}
	if err != nil {
		return nil, err
	}
	r := &Registry{hub: pin.ID, admins: map[string]identity.PublicKey{}, people: map[string]Person{}}
	for _, a := range pin.Admins {
		if r.admins[a.Handle], err = identity.ParsePublicKey(a.PublicKey); err != nil {
			return nil, fmt.Errorf("pinned admin %s: %w", a.Handle, err)
		}
	}
	names, err := t.List("people")
	if err != nil {
		return nil, err
	}
	if len(names) > MaxPeople {
		return nil, fmt.Errorf("the hub has %d entries in people/, more than poke reads (%d)", len(names), MaxPeople)
	}
	for _, h := range names {
		if identity.ValidHandle(h) != nil {
			continue // not a person's directory
		}
		// From v1 up to the first version that isn't valid.
		p := &Person{Handle: h}
		for n := 1; n <= MaxVersions && p.Next == nil; n++ {
			v, err := r.version(t, h, n, p.Current)
			if err != nil {
				return nil, err
			} else if v == nil {
				break
			} else if v.Status == Approved {
				p.Current = v
			} else {
				p.Next = v
			}
		}
		if p.Current != nil || p.Next != nil {
			r.people[h] = *p
		}
	}
	return r, nil
}

// version reads and checks v<n> of handle's card. prev is v<n-1>, valid,
// or nil for v1. It returns nil if there is no v<n>, and an error only if
// the hub can't be read.
func (r *Registry) version(t hub.Transport, handle string, n int, prev *Version) (*Version, error) {
	path := fmt.Sprintf("people/%s/v%d.json", handle, n)
	b, err := readOpt(t, path)
	if b == nil || err != nil {
		return nil, err
	}
	v, c := &Version{Path: path, Status: Invalid, raw: b}, Card{}
	switch {
	case len(b) > MaxCardSize:
		v.Reason = fmt.Sprintf("larger than %d bytes", MaxCardSize)
	case hub.DecodeCanonical(b, &c) != nil:
		v.Reason = "not a canonical card"
	case c.Poke != 1 || c.Handle != handle || c.Version != n || c.Created.IsZero() || identity.ValidName(c.Name) != nil:
		v.Reason = "a field is wrong: poke, handle, version, created or name"
	case prev == nil && c.Prev != nil || prev != nil && (c.Prev == nil || *c.Prev != sum(prev.raw)):
		v.Reason = fmt.Sprintf("prev does not link to v%d", n-1)
	default:
		if v.Key, err = identity.ParsePublicKey(c.PublicKey); err != nil {
			v.Reason = "public_key is not a valid key"
		}
	}
	if v.Reason != "" {
		return v, nil
	}
	sig, err := readOpt(t, path+".sig")
	if err != nil {
		return nil, err
	}
	if identity.Verify(v.Key, handle, identity.Target{Hub: r.hub, Path: path, Purpose: identity.Author}, b, sig) != nil {
		v.Reason = "no valid author signature with the card's own key"
		return v, nil
	}
	v.Card, v.Status, v.Reason = c, Pending, "no admin countersignature"
	for _, a := range slices.Sorted(maps.Keys(r.admins)) {
		sp, err := identity.SigPath(path, identity.Countersign, a)
		cs, rerr := readOpt(t, sp)
		if err = errors.Join(err, rerr); err != nil {
			return nil, err
		}
		if identity.Verify(r.admins[a], a, identity.Target{Hub: r.hub, Path: path, Purpose: identity.Countersign}, b, cs) == nil {
			v.Status, v.Reason = Approved, ""
			break
		}
	}
	return v, nil
}

// Member returns handle's key, from its highest valid card version.
func (r *Registry) Member(handle string) (identity.PublicKey, bool) {
	if p := r.people[handle]; p.Current != nil {
		return p.Current.Key, true
	}
	return identity.PublicKey{}, false
}

// IsAdmin reports whether handle is one of the pinned admins.
func (r *Registry) IsAdmin(handle string) bool { _, ok := r.admins[handle]; return ok }

// Person returns handle's cards.
func (r *Registry) Person(handle string) (Person, bool) { p, ok := r.people[handle]; return p, ok }

// People returns everyone with a card, approved, pending or invalid,
// sorted by handle.
func (r *Registry) People() []Person {
	var out []Person
	for _, h := range slices.Sorted(maps.Keys(r.people)) {
		out = append(out, r.people[h])
	}
	return out
}

// Members returns the people with a valid card, sorted by handle.
func (r *Registry) Members() []Person {
	return slices.DeleteFunc(r.People(), func(p Person) bool { return p.Current == nil })
}

// Pending returns the people with a version waiting for an admin, sorted
// by handle.
func (r *Registry) Pending() []Person {
	return slices.DeleteFunc(r.People(), func(p Person) bool { return p.Next == nil || p.Next.Status != Pending })
}

// Genesis returns the files of a new hub's admin card: v1, signed and
// countersigned by admin. hub init publishes them with hub.json.
func Genesis(admin identity.Identity, in hub.Info) (map[string][]byte, error) {
	return newCard(admin, in.ID, 1, nil, in.Created, true)
}

// Propose returns the files that publish id's card, pending until an admin
// approves it: v1 for a new handle, or the next version for a new key (a
// rotation, which needs no old key). It returns no files if id's key is
// already the handle's current one or its pending one.
func (r *Registry) Propose(id identity.Identity, created time.Time) (map[string][]byte, error) {
	p, ok := r.people[id.Handle]
	key := id.PublicKey()
	switch {
	case !ok:
		return newCard(id, r.hub, 1, nil, created, false)
	case p.Current != nil && p.Current.Key == key, p.Next != nil && p.Next.Status == Pending && p.Next.Key == key:
		return nil, nil
	case p.Next != nil:
		return nil, fmt.Errorf("%s is %s (%s) with another key, and a new version could only follow it: ask an admin", p.Next.Path, p.Next.Status, p.Next.Reason)
	}
	return newCard(id, r.hub, p.Current.Card.Version+1, p.Current.raw, created, false)
}

// Countersign returns admin's countersignature of v, a pending version, as
// the file to publish. admin must hold its pinned admin key.
func (r *Registry) Countersign(admin identity.Identity, v *Version) (map[string][]byte, error) {
	if k, ok := r.admins[admin.Handle]; !ok || k != admin.PublicKey() {
		return nil, fmt.Errorf("%s is not an admin of this hub, or not with this key", admin.Handle)
	}
	if v == nil || v.Status != Pending {
		return nil, errors.New("no pending card version to approve")
	}
	files := map[string][]byte{}
	return files, sign(admin, r.hub, v.Path, identity.Countersign, v.raw, files)
}

// newCard returns the files publishing version n of id's card: the card
// and id's author signature, plus, with self, id's own countersignature.
// prev is v<n-1>'s bytes, nil for v1.
func newCard(id identity.Identity, hubID string, n int, prev []byte, created time.Time, self bool) (map[string][]byte, error) {
	c := Card{Poke: 1, Handle: id.Handle, Name: id.Name, PublicKey: id.PublicKey().String(), Version: n, Created: created}
	if prev != nil {
		h := sum(prev)
		c.Prev = &h
	}
	path, b := fmt.Sprintf("people/%s/v%d.json", id.Handle, n), hub.EncodeJSON(c)
	files := map[string][]byte{path: b}
	err := sign(id, hubID, path, identity.Author, b, files)
	if err == nil && self {
		err = sign(id, hubID, path, identity.Countersign, b, files)
	}
	return files, err
}

// sign adds to files id's signature, for purpose p, of b, the card at path.
func sign(id identity.Identity, hubID, path string, p identity.Purpose, b []byte, files map[string][]byte) error {
	sig, err := id.Sign(identity.Target{Hub: hubID, Path: path, Purpose: p}, b)
	sp, perr := identity.SigPath(path, p, id.Handle)
	if err = errors.Join(err, perr); err == nil {
		files[sp] = sig
	}
	return err
}

// readOpt reads a hub file, returning nil if it doesn't exist.
func readOpt(t hub.Transport, path string) ([]byte, error) {
	b, err := t.Read(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	return b, err
}

func sum(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}
