package registry

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/kubilaygulacdi/rapt/internal/hub"
	"github.com/kubilaygulacdi/rapt/internal/identity"
)

const hubID = "0123456789abcdefghij"

var (
	created = time.Date(2026, 11, 11, 10, 0, 0, 0, time.UTC)
	ctx     = context.Background()
	errIO   = errors.New("git: the disk is on fire")
)

// fakeHub is a Transport over a map of files. bad paths fail Read with
// their error, as a hostile hub's directory, symlink or huge file does, one
// with ErrTooLarge over hub.MaxFileSize; they are listed unless hidden.
// Paths under failAt fail Read and listing with errIO. onAdd runs once, before the next Add, as
// a client that gets there first.
type fakeHub struct {
	files  map[string][]byte
	bad    map[string]error
	hidden map[string]bool
	failAt string
	onAdd  func()
}

func (f *fakeHub) ID() string                 { return hubID }
func (f *fakeHub) Sync(context.Context) error { return nil }

func (f *fakeHub) Read(p string) ([]byte, error) {
	if f.failAt != "" && strings.HasPrefix(p, f.failAt) {
		return nil, errIO
	} else if err := f.bad[p]; err != nil {
		return nil, fmt.Errorf("read hub file %s: %w", p, err)
	} else if b, ok := f.files[p]; ok {
		return b, nil
	}
	return nil, fmt.Errorf("read hub file %s: %w", p, fs.ErrNotExist)
}

// children lists dir's names as git would, sorted: a name is a folder if
// a path continues below it. Hidden names are left out.
func (f *fakeHub) children(dir string) (map[string]bool, error) {
	if f.failAt != "" && strings.HasPrefix(dir+"/", f.failAt) {
		return nil, errIO
	} else if err := f.bad[dir+"/"]; err != nil { // a directory too large to list
		return nil, err
	}
	names := map[string]bool{} // name: is a folder
	for _, p := range append(slices.Collect(maps.Keys(f.files)), slices.Collect(maps.Keys(f.bad))...) {
		if rest, ok := strings.CutPrefix(p, dir+"/"); ok && rest != "" && !f.hidden[p] {
			name, below, _ := strings.Cut(rest, "/")
			names[name] = names[name] || below != ""
		}
	}
	return names, nil
}

func (f *fakeHub) Subdirs(dirs []string, keep func(string) bool) (subs, tooLarge []string, err error) {
	for _, d := range dirs {
		names, err := f.children(d)
		if errors.Is(err, hub.ErrTooLarge) {
			tooLarge = append(tooLarge, d)
			continue
		} else if err != nil {
			return nil, nil, err
		}
		for _, n := range slices.Sorted(maps.Keys(names)) {
			if names[n] && keep(n) {
				subs = append(subs, d+"/"+n)
			}
		}
	}
	return subs, tooLarge, nil
}

func (f *fakeHub) ReadDir(dir string, keep func(string, bool) bool, max int) (map[string]hub.File, error) {
	out := map[string]hub.File{}
	for level := []string{dir}; len(level) > 0; {
		var next []string
		for _, d := range level {
			names, err := f.children(d)
			if err != nil {
				return nil, err
			}
			for _, n := range slices.Sorted(maps.Keys(names)) {
				p := d + "/" + n
				rel := strings.TrimPrefix(p, dir+"/")
				switch {
				case names[n] && keep(rel, true):
					next = append(next, p)
				case !keep(rel, false):
				case f.bad[p] != nil:
					out[p] = hub.File{Size: hub.MaxFileSize + 1, Err: fmt.Errorf("read hub file %s: %w", p, f.bad[p])}
				case names[n]:
					out[p] = hub.File{Err: hub.ErrNotRegular}
				case len(f.files[p]) > max:
					out[p] = hub.File{Size: len(f.files[p]), Sum: sum(f.files[p]), Err: hub.ErrTooLarge}
				default:
					out[p] = hub.File{Data: f.files[p], Size: len(f.files[p]), Sum: sum(f.files[p])}
				}
			}
		}
		level = next
	}
	return out, nil
}

func (f *fakeHub) Add(_ context.Context, files map[string][]byte, _ string) error {
	if f.onAdd != nil {
		f.onAdd()
		f.onAdd = nil
	}
	for p := range files {
		if _, ok := f.files[p]; ok || f.bad[p] != nil {
			return &hub.PathTakenError{Path: p}
		}
	}
	maps.Copy(f.files, files)
	return nil
}

var _ hub.Transport = &fakeHub{}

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
func genesis(t *testing.T, admin identity.Identity) (*fakeHub, hub.Pin) {
	t.Helper()
	in := hub.Info{Rapt: 1, ID: hubID, Name: "Team", Created: created,
		Admins: []hub.Admin{{Handle: admin.Handle, PublicKey: admin.PublicKey().String()}}}
	b := in.Marshal()
	files, err := Genesis(admin, in)
	if err != nil {
		t.Fatal(err)
	}
	files[hub.InfoFile] = b
	return &fakeHub{files: files, bad: map[string]error{}, hidden: map[string]bool{}},
		hub.Pin{ID: hubID, SHA256: sum(b), Admins: in.Admins}
}

func load(t *testing.T, f *fakeHub, pin hub.Pin) *Registry {
	t.Helper()
	r, err := Load(f, pin)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	return r
}

func person(t *testing.T, r *Registry, handle string) Person {
	t.Helper()
	p, err := r.Person(handle)
	if err != nil {
		t.Fatalf("Person(%s): %v", handle, err)
	}
	return p
}

func put(t *testing.T, f *fakeHub, files map[string][]byte, err error) {
	t.Helper()
	if err == nil {
		err = f.Add(ctx, files, "")
	}
	if err != nil {
		t.Fatal(err)
	}
}

// signAs adds id's signature, for purpose p, of the hub file at path.
func signAs(t *testing.T, f *fakeHub, id identity.Identity, path string, p identity.Purpose) {
	t.Helper()
	files := map[string][]byte{}
	put(t, f, files, sign(id, hubID, path, p, f.files[path], files))
}

// card writes version n of a card for handle with key, as edit leaves it,
// linked to v<n-1> as it is on f, unsigned. It returns the path.
func card(t *testing.T, f *fakeHub, handle string, key identity.PublicKey, n int, edit func(*Card)) string {
	t.Helper()
	c := Card{Rapt: 1, Handle: handle, Name: "Some One", PublicKey: key.String(), Version: n, Created: created}
	if n > 1 {
		h := sum(f.files[cardPath(handle, n-1)])
		c.Prev = &h
	}
	if edit != nil {
		edit(&c)
	}
	put(t, f, map[string][]byte{cardPath(handle, n): hub.EncodeJSON(c)}, nil)
	return cardPath(handle, n)
}

// raw writes b as version n of id's card, signed by id and countersigned
// by admin: valid in every way but its bytes.
func raw(t *testing.T, f *fakeHub, id, admin identity.Identity, n int, b []byte) {
	t.Helper()
	put(t, f, map[string][]byte{cardPath(id.Handle, n): b}, nil)
	signAs(t, f, id, cardPath(id.Handle, n), identity.Author)
	signAs(t, f, admin, cardPath(id.Handle, n), identity.Countersign)
}

const A, C = identity.Author, identity.Countersign

// TestValidity: each version is judged on its own; the highest valid one
// gives bora's key.
func TestValidity(t *testing.T) {
	ada, ada2 := newID(t, "ada"), newID(t, "ada")
	bora, bora2, bora3, carol := newID(t, "bora"), newID(t, "bora"), newID(t, "bora"), newID(t, "carol")
	// ok writes version n of id's card, signed by id and countersigned by ada.
	ok := func(t *testing.T, f *fakeHub, id identity.Identity, n int) {
		p := card(t, f, id.Handle, id.PublicKey(), n, nil)
		signAs(t, f, id, p, A)
		signAs(t, f, ada, p, C)
	}
	// bad writes bora's v1, as edit leaves it, signed by bora and ada.
	bad := func(edit func(*Card)) func(*testing.T, *fakeHub) {
		return func(t *testing.T, f *fakeHub) {
			p := card(t, f, "bora", bora.PublicKey(), 1, edit)
			signAs(t, f, bora, p, A)
			signAs(t, f, ada, p, C)
		}
	}
	canonical := hub.EncodeJSON(Card{Rapt: 1, Handle: "bora", Name: "Bora", PublicKey: bora.PublicKey().String(), Version: 1, Created: created})
	none := identity.PublicKey{}
	for _, c := range []struct {
		name    string
		build   func(*testing.T, *fakeHub)
		key     identity.PublicKey // bora's key; zero: not a member
		current int                // bora's current version
		top     Status             // the highest version's status
		reason  string             // in its reason
	}{
		{"no card", func(*testing.T, *fakeHub) {}, none, 0, "", ""},
		{"approved", func(t *testing.T, f *fakeHub) { ok(t, f, bora, 1) }, bora.PublicKey(), 1, Approved, ""},
		{"no countersignature", func(t *testing.T, f *fakeHub) {
			signAs(t, f, bora, card(t, f, "bora", bora.PublicKey(), 1, nil), A)
		}, none, 0, Pending, "countersignature"},
		{"countersigned by a member who isn't an admin", func(t *testing.T, f *fakeHub) {
			ok(t, f, carol, 1)
			p := card(t, f, "bora", bora.PublicKey(), 1, nil)
			signAs(t, f, bora, p, A)
			signAs(t, f, carol, p, C)
		}, none, 0, Pending, "countersignature"},
		{"countersigned as the admin with another key", func(t *testing.T, f *fakeHub) {
			p := card(t, f, "bora", bora.PublicKey(), 1, nil)
			signAs(t, f, bora, p, A)
			signAs(t, f, ada2, p, C)
		}, none, 0, Pending, "countersignature"},
		{"author signature by another key", func(t *testing.T, f *fakeHub) {
			p := card(t, f, "bora", bora.PublicKey(), 1, nil)
			signAs(t, f, bora2, p, A)
			signAs(t, f, ada, p, C)
		}, none, 0, Invalid, "author signature"},
		{"no author signature", func(t *testing.T, f *fakeHub) {
			signAs(t, f, ada, card(t, f, "bora", bora.PublicKey(), 1, nil), C)
		}, none, 0, Invalid, "author signature"},
		{"signed for another hub", func(t *testing.T, f *fakeHub) {
			p := card(t, f, "bora", bora.PublicKey(), 1, nil)
			files := map[string][]byte{}
			put(t, f, files, sign(bora, "zzzzzzzzzzzzzzzzzzzz", p, A, f.files[p], files))
			signAs(t, f, ada, p, C)
		}, none, 0, Invalid, "author signature"},
		{"card for another handle", bad(func(c *Card) { c.Handle = "carol" }), none, 0, Invalid, "field"},
		{"version not its file's", bad(func(c *Card) { c.Version = 2 }), none, 0, Invalid, "field"},
		{"format 2", bad(func(c *Card) { c.Rapt = 2 }), none, 0, Invalid, "field"},
		{"no created", bad(func(c *Card) { c.Created = time.Time{} }), none, 0, Invalid, "field"},
		{"created not in UTC", bad(func(c *Card) { c.Created = created.In(time.FixedZone("", 3600)) }), none, 0, Invalid, "field"},
		{"escape in name", bad(func(c *Card) { c.Name = "Bo\x1b[2Jra" }), none, 0, Invalid, "field"},
		{"doubled space in name", bad(func(c *Card) { c.Name = "Bora  approved" }), none, 0, Invalid, "field"},
		{"weak key", bad(func(c *Card) { c.PublicKey = "ed25519:" + strings.Repeat("A", 43) + "=" }), none, 0, Invalid, "public_key"},
		{"v1 with prev", bad(func(c *Card) { h := sum(nil); c.Prev = &h }), none, 0, Invalid, "prev"},
		{"duplicate key", func(t *testing.T, f *fakeHub) {
			raw(t, f, bora, ada, 1, []byte(strings.Replace(string(canonical), `  "name": "Bora",`, `  "name": "Eve",`+"\n"+`  "name": "Bora",`, 1)))
		}, none, 0, Invalid, "canonical"},
		{"case-folded key", func(t *testing.T, f *fakeHub) {
			raw(t, f, bora, ada, 1, []byte(strings.Replace(string(canonical), `"public_key":`, `"Public_Key":`, 1)))
		}, none, 0, Invalid, "canonical"},
		{"larger than a card", func(t *testing.T, f *fakeHub) {
			raw(t, f, bora, ada, 1, append(canonical, strings.Repeat(" ", MaxCardSize)...))
		}, none, 0, Invalid, "larger than"},
		{"a directory or symlink", func(t *testing.T, f *fakeHub) {
			f.bad[cardPath("bora", 1)] = hub.ErrNotRegular
		}, none, 0, Invalid, "not a regular file"},
		{"larger than the transport reads", func(t *testing.T, f *fakeHub) {
			f.bad[cardPath("bora", 1)] = hub.ErrTooLarge
		}, none, 0, Invalid, "too large"},
		{"key rotation", func(t *testing.T, f *fakeHub) {
			ok(t, f, bora, 1)
			ok(t, f, bora2, 2)
		}, bora2.PublicKey(), 2, Approved, ""},
		{"v2 without prev", func(t *testing.T, f *fakeHub) {
			ok(t, f, bora, 1)
			p := card(t, f, "bora", bora2.PublicKey(), 2, func(c *Card) { c.Prev = nil })
			signAs(t, f, bora2, p, A)
			signAs(t, f, ada, p, C)
		}, bora.PublicKey(), 1, Invalid, "prev"},
		{"broken prev chain", func(t *testing.T, f *fakeHub) {
			ok(t, f, bora, 1)
			p := card(t, f, "bora", bora2.PublicKey(), 2, func(c *Card) { h := sum([]byte("another v1")); c.Prev = &h })
			signAs(t, f, bora2, p, A)
			signAs(t, f, ada, p, C)
		}, bora.PublicKey(), 1, Invalid, "prev"},
		{"version gap", func(t *testing.T, f *fakeHub) {
			ok(t, f, bora, 1)
			p := card(t, f, "bora", bora2.PublicKey(), 3, func(c *Card) { h := sum(f.files[cardPath("bora", 1)]); c.Prev = &h })
			signAs(t, f, bora2, p, A)
			signAs(t, f, ada, p, C)
		}, bora.PublicKey(), 1, Invalid, "prev"},
		{"a higher pending version doesn't win", func(t *testing.T, f *fakeHub) {
			ok(t, f, bora, 1)
			ok(t, f, bora2, 2)
			signAs(t, f, bora3, card(t, f, "bora", bora3.PublicKey(), 3, nil), A)
		}, bora2.PublicKey(), 2, Pending, "countersignature"},
		{"a higher invalid version doesn't win", func(t *testing.T, f *fakeHub) {
			ok(t, f, bora, 1)
			ok(t, f, bora2, 2)
			p := card(t, f, "bora", bora3.PublicKey(), 3, nil)
			signAs(t, f, bora2, p, A)
			signAs(t, f, ada, p, C)
		}, bora2.PublicKey(), 2, Invalid, "author signature"},
		{"a valid version above a pending one counts", func(t *testing.T, f *fakeHub) {
			ok(t, f, bora, 1)
			signAs(t, f, bora2, card(t, f, "bora", bora2.PublicKey(), 2, nil), A)
			ok(t, f, bora3, 3)
		}, bora3.PublicKey(), 3, Approved, ""},
		{"junk v2 on an approved member", func(t *testing.T, f *fakeHub) {
			ok(t, f, bora, 1)
			put(t, f, map[string][]byte{cardPath("bora", 2): []byte("junk")}, nil)
		}, bora.PublicKey(), 1, Invalid, "canonical"},
		{"a rotation above junk v2", func(t *testing.T, f *fakeHub) {
			ok(t, f, bora, 1)
			put(t, f, map[string][]byte{cardPath("bora", 2): []byte("junk")}, nil)
			ok(t, f, bora2, 3)
		}, bora2.PublicKey(), 3, Approved, ""},
		{"a rotation above an unreadable v2", func(t *testing.T, f *fakeHub) {
			ok(t, f, bora, 1)
			f.bad[cardPath("bora", 2)] = hub.ErrNotRegular
			ok(t, f, bora2, 3) // prev: the SHA-256 of no bytes
		}, bora2.PublicKey(), 3, Approved, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			f, pin := genesis(t, ada)
			c.build(t, f)
			r := load(t, f, pin)
			key, isMember, err := r.Member("bora")
			p := person(t, r, "bora")
			cur, top, reason := 0, Status(""), ""
			if p.Current != nil {
				cur = p.Current.N
			}
			if len(p.Versions) > 0 {
				top, reason = p.Versions[len(p.Versions)-1].Status, p.Versions[len(p.Versions)-1].Reason
			}
			if err != nil || key != c.key || isMember != (c.key != none) || cur != c.current || top != c.top || !strings.Contains(reason, c.reason) {
				t.Errorf("bora: key %v (member %v, %v), current v%d, top %q (%s); want key %v, current v%d, top %q (%s)",
					key.Fingerprint(), isMember, err, cur, top, reason, c.key.Fingerprint(), c.current, c.top, c.reason)
			}
			if k, ok, err := r.Member("ada"); !ok || err != nil || k != ada.PublicKey() || !r.IsAdmin("ada") || r.IsAdmin("bora") {
				t.Errorf("ada: member %v, %v, admin %v", ok, err, r.IsAdmin("ada"))
			}
		})
	}
}

// TestAdminCards: an admin's card must carry the pinned admin key, so no
// one can take over an admin's handle, even with an admin's countersign.
func TestAdminCards(t *testing.T) {
	ada, ada2 := newID(t, "ada"), newID(t, "ada")
	f, pin := genesis(t, ada)
	p := card(t, f, "ada", ada2.PublicKey(), 2, nil)
	signAs(t, f, ada2, p, A)
	signAs(t, f, ada, p, C)
	r := load(t, f, pin)
	if k, _, _ := r.Member("ada"); k != ada.PublicKey() {
		t.Error("a card with another key took over the admin's handle")
	}
	if v := person(t, r, "ada").Versions[1]; v.Status != Invalid || !strings.Contains(v.Reason, "pinned key") {
		t.Errorf("ada's v2: %s (%s)", v.Status, v.Reason)
	}
	if _, err := r.Propose(ctx, ada2, created); err == nil || !strings.Contains(err.Error(), "pinned admin key") {
		t.Errorf("Propose(ada with another key) = %v", err)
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
	if _, ok, _ := r.Member("ada"); ok || r.IsAdmin("ada") || !r.IsAdmin("eve") {
		t.Error("with eve pinned as admin, ada's self-countersigned card counts")
	}
	other = pin
	other.SHA256 = sum([]byte("another hub.json"))
	if _, err := Load(f, other); err == nil || !strings.Contains(err.Error(), "pinned") {
		t.Errorf("Load with another hub.json pinned = %v", err)
	}
}

// TestHubContent: what is on the hub never fails a lookup; only a failure
// to read the hub does. Each handle is read on its own, so junk elsewhere
// costs a lookup nothing.
func TestHubContent(t *testing.T) {
	ada, bora := newID(t, "ada"), newID(t, "bora")
	f, pin := genesis(t, ada)
	if _, err := load(t, f, pin).Propose(ctx, bora, created); err != nil {
		t.Fatal(err)
	}
	for i := range MaxListed {
		f.files[fmt.Sprintf("people/a%03d/v1.json", i)] = []byte("{}")
	}
	f.bad["people/a000/v1.json.sig"] = hub.ErrNotRegular
	f.bad["people/a001/v1.json.sig.d/ada.sig"] = hub.ErrTooLarge
	for i := range MaxPersonFiles + 1 {
		f.files[fmt.Sprintf("people/flood/v%d.json", i+1)] = nil
	}
	f.files["people/Not-A-Handle/v1.json"] = []byte("{}")

	r := load(t, f, pin)
	people, more, err := r.People()
	if err != nil || len(people) != MaxListed || more != 3 {
		t.Errorf("People: %d shown, %d more, %v; want %d, 3 more", len(people), more, err, MaxListed)
	}
	if p := person(t, r, "flood"); !p.Flooded || p.Current != nil {
		t.Errorf("flood: %+v, want flooded", p)
	}
	for _, h := range []string{"a000", "a001"} {
		if p := person(t, r, h); len(p.Versions) != 1 || p.Versions[0].Status != Invalid {
			t.Errorf("%s: %+v", h, p.Versions)
		}
	}
	// bora sorts after the listing cap and is still found.
	if _, ok, err := r.Member("bora"); ok || err != nil || len(person(t, r, "bora").Pending()) != 1 {
		t.Errorf("bora: member %v, %v", ok, err)
	}

	f.failAt = "people/bora/"
	r = load(t, f, pin)
	if _, _, err := r.Member("bora"); !errors.Is(err, errIO) {
		t.Errorf("Member(bora) with the hub unreadable = %v, want the error", err)
	}
	if _, ok, err := r.Member("ada"); !ok || err != nil {
		t.Errorf("Member(ada) = %v, %v; bora's directory is none of its business", ok, err)
	}
}

// TestProposeApprove walks join, approval and rotations through Propose
// and Countersign, as the commands do.
func TestProposeApprove(t *testing.T) {
	ada, ada2, bora, bora2, bora3 := newID(t, "ada"), newID(t, "ada"), newID(t, "bora"), newID(t, "bora"), newID(t, "bora")
	f, pin := genesis(t, ada)
	propose := func(id identity.Identity) string {
		t.Helper()
		path, err := load(t, f, pin).Propose(ctx, id, created)
		if err != nil {
			t.Fatalf("Propose: %v", err)
		}
		return path
	}
	approve := func(admin identity.Identity, n int) error {
		r := load(t, f, pin)
		files, err := r.Countersign(admin, person(t, r, "bora"), n)
		if err == nil {
			err = f.Add(ctx, files, "")
		}
		return err
	}
	key := func() identity.PublicKey { k, _, _ := load(t, f, pin).Member("bora"); return k }
	if got := propose(bora); got != "people/bora/v1.json" || f.files["people/bora/v1.json.sig"] == nil {
		t.Fatalf("Propose(bora) wrote %q", got)
	}
	if got := propose(bora); got != "" {
		t.Errorf("Propose(bora) when pending wrote %q", got)
	}
	if ms, _, _ := load(t, f, pin).Members(); len(ms) != 1 {
		t.Errorf("members before approval: %+v", ms)
	}
	if ps, _, _ := load(t, f, pin).Pending(); len(ps) != 1 || ps[0].Handle != "bora" {
		t.Errorf("pending: %+v", ps)
	}
	if approve(bora, 1) == nil || approve(ada2, 1) == nil {
		t.Error("a non-admin, or the admin's handle with another key, approved a card")
	}
	if err := approve(ada, 1); err != nil || key() != bora.PublicKey() {
		t.Fatalf("approve v1: %v", err)
	}
	if approve(ada, 1) == nil {
		t.Error("approved v1 twice")
	}
	if got := propose(bora); got != "" {
		t.Errorf("Propose(bora) when approved wrote %q", got)
	}

	// Rotation: no old key needed, pending until approved. A second
	// proposal goes on top of a pending one.
	if got := propose(bora2); got != "people/bora/v2.json" || key() != bora.PublicKey() {
		t.Errorf("rotation to bora2 wrote %q, key %v", got, key())
	}
	if got := propose(bora3); got != "people/bora/v3.json" {
		t.Errorf("rotation to bora3 above a pending v2 wrote %q", got)
	}
	if err := approve(ada, 3); err != nil || key() != bora3.PublicKey() {
		t.Fatalf("approve v3: %v", err)
	}
	if approve(ada, 2) == nil {
		t.Error("approved v2, below the current v3")
	}
	// An invalid version can't be approved.
	p := card(t, f, "bora", bora2.PublicKey(), 4, nil)
	signAs(t, f, bora3, p, A)
	if approve(ada, 4) == nil {
		t.Error("approved an invalid version")
	}
}

// TestSquat: a squatter's v1 for bora doesn't keep the real bora out: her
// card goes on top, and the admin approves it by her fingerprint.
func TestSquat(t *testing.T) {
	ada, bora, fake := newID(t, "ada"), newID(t, "bora"), newID(t, "bora")
	f, pin := genesis(t, ada)
	for _, id := range []identity.Identity{fake, bora} {
		if _, err := load(t, f, pin).Propose(ctx, id, created); err != nil {
			t.Fatal(err)
		}
	}
	r := load(t, f, pin)
	p := person(t, r, "bora")
	var v *Version
	for _, c := range p.Pending() {
		if c.Key.Fingerprint() == bora.PublicKey().Fingerprint() {
			v = c
		}
	}
	if v == nil || v.N != 2 || *v.Card.Prev != sum(f.files["people/bora/v1.json"]) {
		t.Fatalf("bora's card: %+v", v)
	}
	files, err := r.Countersign(ada, p, v.N)
	put(t, f, files, err)
	if k, _, _ := load(t, f, pin).Member("bora"); k != bora.PublicKey() {
		t.Error("the real bora isn't the member")
	}
}

// TestProposeRace: when the next version is taken first, by another client
// or by a symlink, Propose takes the one after. A flooded handle can't
// propose.
func TestProposeRace(t *testing.T) {
	ada, bora, carol := newID(t, "ada"), newID(t, "bora"), newID(t, "carol")
	f, pin := genesis(t, ada)
	f.onAdd = func() { f.files["people/bora/v1.json"] = []byte("another client's card") }
	f.bad["people/bora/v2.json"] = hub.ErrNotRegular
	path, err := load(t, f, pin).Propose(ctx, bora, created)
	if err != nil || path != "people/bora/v3.json" {
		t.Fatalf("Propose = %q, %v; want v3", path, err)
	}
	if v := person(t, load(t, f, pin), "bora").Versions; len(v) != 3 || v[2].N != 3 || v[2].Status != Pending {
		t.Errorf("bora's versions: %+v", v)
	}
	for i := range MaxPersonFiles + 1 {
		f.files[fmt.Sprintf("people/carol/v%d.json", i+1)] = nil
	}
	if _, err := load(t, f, pin).Propose(ctx, carol, created); err == nil || !strings.Contains(err.Error(), "more than") {
		t.Errorf("Propose on a flooded handle = %v", err)
	}
}

// TestPrevAndGaps: prev is the SHA-256 of v<n-1>'s real bytes up to
// hub.MaxFileSize, so an approved rotation above a junk card of 5,000
// bytes stays current. A number with only a signature on the hub is used:
// a proposal takes the next one and puts a placeholder at the missing
// v<n-1>.json, in the same commit, to link to; a v<n>.json git can't read
// as a file links as empty. A version linked to a missing one stays
// invalid, as before: a planted owner update can't take a project.
func TestPrevAndGaps(t *testing.T) {
	ada, bora, bora2 := newID(t, "ada"), newID(t, "bora"), newID(t, "bora")
	f, pin := genesis(t, ada)
	members(t, f, pin, ada, bora)
	junk := []byte(strings.Repeat("x", 5000))
	f.files["people/bora/v2.json"] = junk
	files, err := newCard(bora2, hubID, 3, sum(junk), created, false)
	if err == nil {
		err = sign(ada, hubID, cardPath("bora", 3), identity.Countersign, files[cardPath("bora", 3)], files)
	}
	put(t, f, files, err)
	if k, ok, _ := load(t, f, pin).Member("bora"); !ok || k != bora2.PublicKey() {
		t.Errorf("bora's key after a rotation above a 5,000-byte v2 is not the new one")
	}

	carol, cem := newID(t, "carol"), newID(t, "cem")
	f.files["people/carol/v1.json.sig"] = []byte("planted")
	if path, err := load(t, f, pin).Propose(ctx, carol, created); err != nil || path != "people/carol/v2.json" {
		t.Fatalf("Propose above a planted v1.json.sig = %q, %v; want v2", path, err)
	}
	if string(f.files["people/carol/v1.json"]) != string(placeholder) {
		t.Errorf("people/carol/v1.json = %q, want the placeholder", f.files["people/carol/v1.json"])
	}
	f.bad["people/cem/v1.json"] = fs.ErrNotExist // a file entry git can't read as one
	if path, err := load(t, f, pin).Propose(ctx, cem, created); err != nil || path != "people/cem/v2.json" {
		t.Fatalf("Propose above an unreadable v1.json = %q, %v; want v2", path, err)
	}
	for _, id := range []identity.Identity{carol, cem} {
		r := load(t, f, pin)
		files, err := r.Countersign(ada, person(t, r, id.Handle), 2)
		put(t, f, files, err)
		if k, ok, _ := load(t, f, pin).Member(id.Handle); !ok || k != id.PublicKey() {
			t.Errorf("%s's v2, linked as empty to a missing v1, is not current once approved", id.Handle)
		}
	}

	pcard(t, f, "core-api", 1, &bora2, &ada, nil)
	f.files["projects/core-api/v2.json.sig.d/ada.sig"] = []byte("planted")
	if path, err := load(t, f, pin).ProposeProject(ctx, bora2, ProjectCard{Slug: "core-api", Owners: []string{"bora"}, Allow: Allow{"bora"}}, created); err != nil || path != "projects/core-api/v3.json" {
		t.Errorf("ProposeProject above a planted v2.json.sig.d = %q, %v; want v3", path, err)
	}
	if p := project(t, load(t, f, pin), "core-api"); p.Current == nil || p.Current.N != 3 {
		t.Errorf("core-api after the update: %+v, want v3 current", p.Current)
	}

	// Mallory, a co-owner, plants v2.json.sig and an update v3 naming only
	// herself, linked to the missing v2 as empty. v3 is invalid, and Bora's
	// update above it is current.
	mallory := newID(t, "mallory")
	members(t, f, pin, ada, mallory)
	pcard(t, f, "web", 1, &bora2, &ada, func(c *ProjectCard) { c.Owners = []string{"bora", "mallory"} })
	f.files["projects/web/v2.json.sig"] = []byte("planted")
	pcard(t, f, "web", 3, &mallory, nil, func(c *ProjectCard) { c.Owners = []string{"mallory"} })
	if path, err := load(t, f, pin).ProposeProject(ctx, bora2, ProjectCard{Slug: "web", Owners: []string{"bora"}, Allow: Allow{"bora"}}, created); err != nil || path != "projects/web/v4.json" {
		t.Fatalf("ProposeProject = %q, %v; want v4", path, err)
	}
	p := project(t, load(t, f, pin), "web")
	if p.Current == nil || p.Current.N != 4 || !slices.Equal(p.Current.Card.Owners, []string{"bora"}) || p.Versions[1].N != 3 || p.Versions[1].Status != Invalid {
		t.Errorf("web: current %+v, versions %+v; want v4 by bora current, v3 invalid", p.Current, p.Versions)
	}
}
