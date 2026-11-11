package registry

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io/fs"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/kubilaygulacdi/poke/internal/hub"
	"github.com/kubilaygulacdi/poke/internal/identity"
)

const hubID = "0123456789abcdefghij"

var created = time.Date(2026, 11, 11, 10, 0, 0, 0, time.UTC)

// fakeHub is a Transport over a map of files.
type fakeHub map[string][]byte

func (f fakeHub) ID() string                 { return hubID }
func (f fakeHub) Sync(context.Context) error { return nil }

func (f fakeHub) Read(p string) ([]byte, error) {
	if b, ok := f[p]; ok {
		return b, nil
	}
	return nil, fmt.Errorf("read hub file %s: %w", p, fs.ErrNotExist)
}

func (f fakeHub) List(dir string) ([]string, error) {
	names := map[string]bool{}
	for p := range f {
		if rest, ok := strings.CutPrefix(p, dir+"/"); ok {
			name, _, _ := strings.Cut(rest, "/")
			names[name] = true
		}
	}
	return slices.Sorted(maps.Keys(names)), nil
}

func (f fakeHub) Add(_ context.Context, files map[string][]byte, _ string) error {
	for p := range files {
		if _, ok := f[p]; ok {
			return &hub.PathTakenError{Path: p}
		}
	}
	maps.Copy(f, files)
	return nil
}

var _ hub.Transport = fakeHub{}

func newID(t *testing.T, handle string) identity.Identity {
	t.Helper()
	id, _, err := identity.Create(filepath.Join(t.TempDir(), "identity"), handle, strings.ToUpper(handle[:1])+handle[1:])
	if err != nil {
		t.Fatal(err)
	}
	return id
}

// genesis is a hub as hub init leaves it, with admin as its admin, and the
// pin a joiner makes of it.
func genesis(t *testing.T, admin identity.Identity) (fakeHub, hub.Pin) {
	t.Helper()
	in := hub.Info{Poke: 1, ID: hubID, Name: "Team", Created: created,
		Admins: []hub.Admin{{Handle: admin.Handle, PublicKey: admin.PublicKey().String()}}}
	b := in.Marshal()
	files, err := Genesis(admin, in)
	if err != nil {
		t.Fatal(err)
	}
	files[hub.InfoFile] = b
	sum := sha256.Sum256(b)
	return files, hub.Pin{ID: hubID, SHA256: hex.EncodeToString(sum[:]), Admins: in.Admins}
}

func load(t *testing.T, f fakeHub, pin hub.Pin) *Registry {
	t.Helper()
	r, err := Load(f, pin)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	return r
}

func mustAdd(t *testing.T, f fakeHub, files map[string][]byte, err error) {
	t.Helper()
	if err == nil {
		err = f.Add(context.Background(), files, "")
	}
	if err != nil {
		t.Fatal(err)
	}
}

// signAs adds id's signature, for purpose p, of the hub file at path.
func signAs(t *testing.T, f fakeHub, id identity.Identity, path string, p identity.Purpose) {
	t.Helper()
	files := map[string][]byte{}
	mustAdd(t, f, files, sign(id, hubID, path, p, f[path], files))
}

// card writes version n of a card for handle with key, as edit leaves it,
// linked to the file at prev ("" for none), unsigned. It returns the path.
func card(t *testing.T, f fakeHub, handle string, key identity.PublicKey, n int, prev string, edit func(*Card)) string {
	t.Helper()
	c := Card{Poke: 1, Handle: handle, Name: "Some One", PublicKey: key.String(), Version: n, Created: created}
	if prev != "" {
		h := sum(f[prev])
		c.Prev = &h
	}
	if edit != nil {
		edit(&c)
	}
	path := fmt.Sprintf("people/%s/v%d.json", handle, n)
	mustAdd(t, f, map[string][]byte{path: hub.EncodeJSON(c)}, nil)
	return path
}

// raw writes b as version n of handle's card, signed by id and
// countersigned by admin: valid in every way but its bytes.
func raw(t *testing.T, f fakeHub, id, admin identity.Identity, n int, b []byte) {
	t.Helper()
	path := fmt.Sprintf("people/%s/v%d.json", id.Handle, n)
	mustAdd(t, f, map[string][]byte{path: b}, nil)
	signAs(t, f, id, path, identity.Author)
	signAs(t, f, admin, path, identity.Countersign)
}

func TestValidity(t *testing.T) {
	ada, ada2 := newID(t, "ada"), newID(t, "ada")
	bora, bora2, bora3, carol := newID(t, "bora"), newID(t, "bora"), newID(t, "bora"), newID(t, "carol")
	const A, C = identity.Author, identity.Countersign
	// ok writes version n of id's card, linked to prev, signed by id and
	// countersigned by ada.
	ok := func(t *testing.T, f fakeHub, id identity.Identity, n int, prev string) string {
		p := card(t, f, id.Handle, id.PublicKey(), n, prev, nil)
		signAs(t, f, id, p, A)
		signAs(t, f, ada, p, C)
		return p
	}
	// bad writes bora's v1, as edit leaves it, signed by bora and ada.
	bad := func(edit func(*Card)) func(*testing.T, fakeHub) {
		return func(t *testing.T, f fakeHub) {
			p := card(t, f, "bora", bora.PublicKey(), 1, "", edit)
			signAs(t, f, bora, p, A)
			signAs(t, f, ada, p, C)
		}
	}
	canonical := hub.EncodeJSON(Card{Poke: 1, Handle: "bora", Name: "Bora", PublicKey: bora.PublicKey().String(), Version: 1, Created: created})
	for _, c := range []struct {
		name    string
		build   func(*testing.T, fakeHub)
		key     identity.PublicKey // bora's key; zero: not a member
		current int                // bora's current version
		next    Status             // bora's next version's status
		reason  string             // in its reason
	}{
		{"no card", func(*testing.T, fakeHub) {}, identity.PublicKey{}, 0, "", ""},
		{"approved", func(t *testing.T, f fakeHub) { ok(t, f, bora, 1, "") }, bora.PublicKey(), 1, "", ""},
		{"no countersignature", func(t *testing.T, f fakeHub) {
			signAs(t, f, bora, card(t, f, "bora", bora.PublicKey(), 1, "", nil), A)
		}, identity.PublicKey{}, 0, Pending, "countersignature"},
		{"countersigned by a member who isn't an admin", func(t *testing.T, f fakeHub) {
			ok(t, f, carol, 1, "")
			p := card(t, f, "bora", bora.PublicKey(), 1, "", nil)
			signAs(t, f, bora, p, A)
			signAs(t, f, carol, p, C)
		}, identity.PublicKey{}, 0, Pending, "countersignature"},
		{"countersigned as the admin with another key", func(t *testing.T, f fakeHub) {
			p := card(t, f, "bora", bora.PublicKey(), 1, "", nil)
			signAs(t, f, bora, p, A)
			signAs(t, f, ada2, p, C)
		}, identity.PublicKey{}, 0, Pending, "countersignature"},
		{"author signature by another key", func(t *testing.T, f fakeHub) {
			p := card(t, f, "bora", bora.PublicKey(), 1, "", nil)
			signAs(t, f, bora2, p, A)
			signAs(t, f, ada, p, C)
		}, identity.PublicKey{}, 0, Invalid, "author signature"},
		{"no author signature", func(t *testing.T, f fakeHub) {
			signAs(t, f, ada, card(t, f, "bora", bora.PublicKey(), 1, "", nil), C)
		}, identity.PublicKey{}, 0, Invalid, "author signature"},
		{"signed for another hub", func(t *testing.T, f fakeHub) {
			p := card(t, f, "bora", bora.PublicKey(), 1, "", nil)
			files := map[string][]byte{}
			mustAdd(t, f, files, sign(bora, "zzzzzzzzzzzzzzzzzzzz", p, A, f[p], files))
			signAs(t, f, ada, p, C)
		}, identity.PublicKey{}, 0, Invalid, "author signature"},
		{"card for another handle", bad(func(c *Card) { c.Handle = "carol" }), identity.PublicKey{}, 0, Invalid, "field"},
		{"version not its file's", bad(func(c *Card) { c.Version = 2 }), identity.PublicKey{}, 0, Invalid, "field"},
		{"format 2", bad(func(c *Card) { c.Poke = 2 }), identity.PublicKey{}, 0, Invalid, "field"},
		{"no created", bad(func(c *Card) { c.Created = time.Time{} }), identity.PublicKey{}, 0, Invalid, "field"},
		{"escape in name", bad(func(c *Card) { c.Name = "Bo\x1b[2Jra" }), identity.PublicKey{}, 0, Invalid, "field"},
		{"weak key", bad(func(c *Card) { c.PublicKey = "ed25519:" + strings.Repeat("A", 43) + "=" }), identity.PublicKey{}, 0, Invalid, "public_key"},
		{"v1 with prev", bad(func(c *Card) { h := sum(nil); c.Prev = &h }), identity.PublicKey{}, 0, Invalid, "prev"},
		{"duplicate key", func(t *testing.T, f fakeHub) {
			raw(t, f, bora, ada, 1, []byte(strings.Replace(string(canonical), `  "name": "Bora",`, `  "name": "Eve",`+"\n"+`  "name": "Bora",`, 1)))
		}, identity.PublicKey{}, 0, Invalid, "canonical"},
		{"case-folded key", func(t *testing.T, f fakeHub) {
			raw(t, f, bora, ada, 1, []byte(strings.Replace(string(canonical), `"public_key":`, `"Public_Key":`, 1)))
		}, identity.PublicKey{}, 0, Invalid, "canonical"},
		{"too large", func(t *testing.T, f fakeHub) {
			raw(t, f, bora, ada, 1, append(canonical, strings.Repeat(" ", MaxCardSize)...))
		}, identity.PublicKey{}, 0, Invalid, "larger than"},
		{"key rotation", func(t *testing.T, f fakeHub) {
			ok(t, f, bora2, 2, ok(t, f, bora, 1, ""))
		}, bora2.PublicKey(), 2, "", ""},
		{"v2 without prev", func(t *testing.T, f fakeHub) {
			ok(t, f, bora, 1, "")
			ok(t, f, bora2, 2, "")
		}, bora.PublicKey(), 1, Invalid, "prev"},
		{"broken prev chain", func(t *testing.T, f fakeHub) {
			ok(t, f, bora, 1, "")
			p := card(t, f, "bora", bora2.PublicKey(), 2, "", func(c *Card) { h := sum([]byte("another v1")); c.Prev = &h })
			signAs(t, f, bora2, p, A)
			signAs(t, f, ada, p, C)
		}, bora.PublicKey(), 1, Invalid, "prev"},
		{"version gap", func(t *testing.T, f fakeHub) {
			ok(t, f, bora2, 3, ok(t, f, bora, 1, ""))
		}, bora.PublicKey(), 1, "", ""},
		{"a higher pending version doesn't win", func(t *testing.T, f fakeHub) {
			p := card(t, f, "bora", bora3.PublicKey(), 3, ok(t, f, bora2, 2, ok(t, f, bora, 1, "")), nil)
			signAs(t, f, bora3, p, A)
		}, bora2.PublicKey(), 2, Pending, "countersignature"},
		{"a higher invalid version doesn't win", func(t *testing.T, f fakeHub) {
			p := card(t, f, "bora", bora3.PublicKey(), 3, ok(t, f, bora2, 2, ok(t, f, bora, 1, "")), nil)
			signAs(t, f, bora2, p, A)
			signAs(t, f, ada, p, C)
		}, bora2.PublicKey(), 2, Invalid, "author signature"},
		{"nothing after a pending version counts", func(t *testing.T, f fakeHub) {
			v2 := card(t, f, "bora", bora2.PublicKey(), 2, ok(t, f, bora, 1, ""), nil)
			signAs(t, f, bora2, v2, A)
			ok(t, f, bora3, 3, v2)
		}, bora.PublicKey(), 1, Pending, "countersignature"},
	} {
		t.Run(c.name, func(t *testing.T) {
			f, pin := genesis(t, ada)
			c.build(t, f)
			r := load(t, f, pin)
			key, isMember := r.Member("bora")
			p, _ := r.Person("bora")
			var cur int
			if p.Current != nil {
				cur = p.Current.Card.Version
			}
			var next Status
			var reason string
			if p.Next != nil {
				next, reason = p.Next.Status, p.Next.Reason
			}
			if key != c.key || isMember != (c.key != identity.PublicKey{}) || cur != c.current || next != c.next || !strings.Contains(reason, c.reason) {
				t.Errorf("bora: key %v (member %v), current v%d, next %q (%s); want key %v, current v%d, next %q (%s)",
					key.Fingerprint(), isMember, cur, next, reason, c.key.Fingerprint(), c.current, c.next, c.reason)
			}
			if k, ok := r.Member("ada"); !ok || k != ada.PublicKey() || !r.IsAdmin("ada") || r.IsAdmin("bora") || r.IsAdmin("eve") {
				t.Errorf("ada: member %v, admin %v", ok, r.IsAdmin("ada"))
			}
		})
	}
}

// TestPin: only the pinned admin keys countersign, and hub.json must be the
// pinned one.
func TestPin(t *testing.T) {
	ada, eve := newID(t, "ada"), newID(t, "eve")
	f, pin := genesis(t, ada)
	other := pin
	other.Admins = []hub.Admin{{Handle: "eve", PublicKey: eve.PublicKey().String()}}
	r := load(t, f, other)
	if _, ok := r.Member("ada"); ok || r.IsAdmin("ada") || !r.IsAdmin("eve") || len(r.Pending()) != 1 {
		t.Errorf("with eve pinned as admin, ada's self-countersigned card counts: %+v", r.People())
	}
	other = pin
	other.SHA256 = sum([]byte("another hub.json"))
	if _, err := Load(f, other); err == nil || !strings.Contains(err.Error(), "pinned") {
		t.Errorf("Load with another hub.json pinned = %v", err)
	}
}

func TestCaps(t *testing.T) {
	ada, bora := newID(t, "ada"), newID(t, "bora")
	f, pin := genesis(t, ada)
	for i := range MaxPeople - 1 {
		f[fmt.Sprintf("people/p%03d/v1.json", i)] = []byte("{}")
	}
	load(t, f, pin) // MaxPeople entries
	f["people/zzz/v1.json"] = []byte("{}")
	if _, err := Load(f, pin); err == nil || !strings.Contains(err.Error(), "more than") {
		t.Errorf("Load with %d people = %v, want an error", MaxPeople+1, err)
	}

	// A person's versions past MaxVersions are never read.
	f, pin = genesis(t, ada)
	for n := 1; n <= MaxVersions+1; n++ {
		var prev []byte
		if n > 1 {
			prev = f[fmt.Sprintf("people/bora/v%d.json", n-1)]
		}
		files, err := newCard(bora, hubID, n, prev, created, false)
		mustAdd(t, f, files, err)
		signAs(t, f, ada, fmt.Sprintf("people/bora/v%d.json", n), identity.Countersign)
	}
	if p, _ := load(t, f, pin).Person("bora"); p.Current == nil || p.Current.Card.Version != MaxVersions || p.Next != nil {
		t.Errorf("bora with %d versions: %+v", MaxVersions+1, p)
	}
}

// TestProposeApprove walks join, approval and a rotation through Propose
// and Countersign, the way the commands do.
func TestProposeApprove(t *testing.T) {
	ada, ada2, bora, bora2, bora3 := newID(t, "ada"), newID(t, "ada"), newID(t, "bora"), newID(t, "bora"), newID(t, "bora")
	f, pin := genesis(t, ada)
	propose := func(id identity.Identity) (map[string][]byte, error) {
		return load(t, f, pin).Propose(id, created)
	}
	approve := func(admin identity.Identity) error {
		r := load(t, f, pin)
		p, _ := r.Person("bora")
		files, err := r.Countersign(admin, p.Next)
		if err == nil {
			err = f.Add(context.Background(), files, "")
		}
		return err
	}
	files, err := propose(bora)
	if want := []string{"people/bora/v1.json", "people/bora/v1.json.sig"}; err != nil || !slices.Equal(slices.Sorted(maps.Keys(files)), want) {
		t.Fatalf("Propose(bora) = %v, %v; want %v", slices.Sorted(maps.Keys(files)), err, want)
	}
	mustAdd(t, f, files, nil)
	if files, err := propose(bora); files != nil || err != nil {
		t.Errorf("Propose(bora) when pending = %v, %v; want nothing", files, err)
	}
	r := load(t, f, pin)
	if _, ok := r.Member("bora"); ok || len(r.Pending()) != 1 || r.Pending()[0].Handle != "bora" || len(r.Members()) != 1 {
		t.Errorf("after join: members %+v, pending %+v", r.Members(), r.Pending())
	}
	if err := approve(bora); err == nil {
		t.Error("bora, not an admin, approved her own card")
	}
	if err := approve(ada2); err == nil {
		t.Error("an admin handle with another key approved a card")
	}
	if err := approve(ada); err != nil {
		t.Fatal(err)
	}
	if err := approve(ada); err == nil {
		t.Error("approved a card twice")
	}
	r = load(t, f, pin)
	if k, ok := r.Member("bora"); !ok || k != bora.PublicKey() || len(r.Members()) != 2 || len(r.Pending()) != 0 {
		t.Errorf("after approval: bora %v, members %+v, pending %+v", ok, r.Members(), r.Pending())
	}
	if files, err := propose(bora); files != nil || err != nil {
		t.Errorf("Propose(bora) when approved = %v, %v; want nothing", files, err)
	}

	// Rotation: a new key, no old one needed, pending until approved.
	files, err = propose(bora2)
	mustAdd(t, f, files, err)
	var v2 Card
	if err := hub.DecodeCanonical(f["people/bora/v2.json"], &v2); err != nil || v2.Prev == nil || *v2.Prev != sum(f["people/bora/v1.json"]) {
		t.Errorf("rotation card %s: %v", f["people/bora/v2.json"], err)
	}
	if k, _ := load(t, f, pin).Member("bora"); k != bora.PublicKey() {
		t.Error("a pending rotation took effect")
	}
	if _, err := propose(bora3); err == nil || !strings.Contains(err.Error(), "people/bora/v2.json is pending") {
		t.Errorf("Propose(bora3) while v2 is pending = %v", err)
	}
	if err := approve(ada); err != nil {
		t.Fatal(err)
	}
	if k, _ := load(t, f, pin).Member("bora"); k != bora2.PublicKey() {
		t.Error("an approved rotation did not take effect")
	}
	// An invalid version can't be approved.
	signAs(t, f, bora2, card(t, f, "bora", bora3.PublicKey(), 3, "people/bora/v2.json", nil), identity.Author)
	if err := approve(ada); err == nil {
		t.Error("approved an invalid version")
	}
}
