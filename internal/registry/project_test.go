package registry

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/kubilaygulacdi/poke/internal/hub"
	"github.com/kubilaygulacdi/poke/internal/identity"
)

// members makes each of ids a member: its card proposed and approved by
// admin.
func members(t *testing.T, f *fakeHub, pin hub.Pin, admin identity.Identity, ids ...identity.Identity) {
	t.Helper()
	for _, id := range ids {
		if _, err := load(t, f, pin).Propose(ctx, id, created); err != nil {
			t.Fatal(err)
		}
		r := load(t, f, pin)
		files, err := r.Countersign(admin, person(t, r, id.Handle), 1)
		put(t, f, files, err)
	}
}

// pcard writes version n of slug's card, owned by bora unless edit says
// otherwise, linked to v<n-1> as it is on f, signed by author and
// countersigned by admin unless they are nil. It returns the path.
func pcard(t *testing.T, f *fakeHub, slug string, n int, author, admin *identity.Identity, edit func(*ProjectCard)) string {
	t.Helper()
	c := ProjectCard{Poke: 1, Slug: slug, Description: "Payments and refunds", Owners: []string{"bora"},
		Remote: "https://example.com/team/" + slug, Version: n, Created: created}
	if n > 1 {
		h := sum(f.files[vpath("projects/"+slug, n-1)])
		c.Prev = &h
	}
	if edit != nil {
		edit(&c)
	}
	p := vpath("projects/"+slug, n)
	put(t, f, map[string][]byte{p: hub.EncodeJSON(c)}, nil)
	if author != nil {
		signAs(t, f, *author, p, A)
	}
	if admin != nil {
		signAs(t, f, *admin, p, C)
	}
	return p
}

func project(t *testing.T, r *Registry, slug string) Project {
	t.Helper()
	p, err := r.Project(slug)
	if err != nil {
		t.Fatalf("Project(%s): %v", slug, err)
	}
	return p
}

func owners(hs ...string) func(*ProjectCard) { return func(c *ProjectCard) { c.Owners = hs } }

// TestProjectValidity: v1 is a claim an admin approves; above a valid
// version, only an owner of it can write the next one, with no admin.
func TestProjectValidity(t *testing.T) {
	ada, bora, carol, mallory, dan := newID(t, "ada"), newID(t, "bora"), newID(t, "carol"), newID(t, "mallory"), newID(t, "dan")
	zed := newID(t, "zed") // never proposes a people card
	ok := func(t *testing.T, f *fakeHub) { pcard(t, f, "core-api", 1, &bora, &ada, nil) }
	bad := func(edit func(*ProjectCard)) func(*testing.T, *fakeHub) {
		return func(t *testing.T, f *fakeHub) { pcard(t, f, "core-api", 1, &bora, &ada, edit) }
	}
	for _, c := range []struct {
		name    string
		build   func(*testing.T, *fakeHub)
		current int      // the current version; 0: none
		owners  []string // its owners
		top     Status   // the highest version's status
		reason  string   // in its reason
	}{
		{"no card", func(*testing.T, *fakeHub) {}, 0, nil, "", ""},
		{"v1 countersigned", ok, 1, []string{"bora"}, Approved, ""},
		{"v1 without an admin countersignature", func(t *testing.T, f *fakeHub) {
			pcard(t, f, "core-api", 1, &bora, nil, nil)
		}, 0, nil, Pending, "countersignature"},
		{"v1 countersigned by a member who isn't an admin", func(t *testing.T, f *fakeHub) {
			pcard(t, f, "core-api", 1, &bora, &carol, nil)
		}, 0, nil, Pending, "countersignature"},
		{"v1 by a member not among its owners", func(t *testing.T, f *fakeHub) {
			pcard(t, f, "core-api", 1, &carol, &ada, nil)
		}, 0, nil, Invalid, "one of its owners"},
		{"v1 owned by a non-member", func(t *testing.T, f *fakeHub) {
			pcard(t, f, "core-api", 1, &bora, &ada, owners("bora", "zed"))
		}, 0, nil, Invalid, "owner zed is not a member"},
		{"v1 owned by a pending member", func(t *testing.T, f *fakeHub) {
			pcard(t, f, "core-api", 1, &dan, &ada, owners("dan"))
		}, 0, nil, Invalid, "owner dan is not a member"},
		{"v1 signed by a non-member owner", func(t *testing.T, f *fakeHub) {
			pcard(t, f, "core-api", 1, &zed, &ada, owners("zed"))
		}, 0, nil, Invalid, "owner zed is not a member"},
		{"v2 by an owner of v1, no admin", func(t *testing.T, f *fakeHub) {
			ok(t, f)
			pcard(t, f, "core-api", 2, &bora, nil, func(c *ProjectCard) { c.Description, c.Allow = "Refunds", Allow{"ada", "carol"} })
		}, 2, []string{"bora"}, Approved, ""},
		{"v2 by a non-owner, even countersigned", func(t *testing.T, f *fakeHub) {
			ok(t, f)
			pcard(t, f, "core-api", 2, &mallory, &ada, owners("mallory"))
		}, 1, []string{"bora"}, Invalid, "owner of v1"},
		{"owner change by an owner", func(t *testing.T, f *fakeHub) {
			ok(t, f)
			pcard(t, f, "core-api", 2, &bora, nil, owners("bora", "carol"))
			pcard(t, f, "core-api", 3, &carol, nil, owners("carol"))
		}, 3, []string{"carol"}, Approved, ""},
		{"a former owner can't change it", func(t *testing.T, f *fakeHub) {
			ok(t, f)
			pcard(t, f, "core-api", 2, &bora, nil, owners("carol"))
			pcard(t, f, "core-api", 3, &bora, nil, owners("bora"))
		}, 2, []string{"carol"}, Invalid, "owner of v2"},
		{"an owner change to a non-member", func(t *testing.T, f *fakeHub) {
			ok(t, f)
			pcard(t, f, "core-api", 2, &bora, nil, owners("zed"))
		}, 1, []string{"bora"}, Invalid, "owner zed is not a member"},
		{"invalid versions are skipped", func(t *testing.T, f *fakeHub) {
			ok(t, f)
			put(t, f, map[string][]byte{"projects/core-api/v2.json": []byte("junk")}, nil)
			pcard(t, f, "core-api", 3, &bora, nil, nil)
		}, 3, []string{"bora"}, Approved, ""},
		{"prev not v1's hash", func(t *testing.T, f *fakeHub) {
			ok(t, f)
			pcard(t, f, "core-api", 2, &bora, nil, func(c *ProjectCard) { h := sum(nil); c.Prev = &h })
		}, 1, []string{"bora"}, Invalid, "prev"},
		{"v1 with prev", bad(func(c *ProjectCard) { h := sum(nil); c.Prev = &h }), 0, nil, Invalid, "prev"},
		{"another slug", bad(func(c *ProjectCard) { c.Slug = "web" }), 0, nil, Invalid, "field"},
		{"version not its file's", bad(func(c *ProjectCard) { c.Version = 2 }), 0, nil, Invalid, "field"},
		{"format 2", bad(func(c *ProjectCard) { c.Poke = 2 }), 0, nil, Invalid, "field"},
		{"created not in UTC", bad(func(c *ProjectCard) { c.Created = created.In(time.FixedZone("", 3600)) }), 0, nil, Invalid, "field"},
		{"no owners", bad(owners()), 0, nil, Invalid, "field"},
		{"owners unsorted", bad(owners("carol", "bora")), 0, nil, Invalid, "field"},
		{"owner twice", bad(owners("bora", "bora")), 0, nil, Invalid, "field"},
		{"too many owners", bad(func(c *ProjectCard) {
			for i := range MaxOwners {
				c.Owners = append(c.Owners, fmt.Sprintf("bz%02d", i))
			}
		}), 0, nil, Invalid, "field"},
		{"allow empty", bad(func(c *ProjectCard) { c.Allow = Allow{} }), 0, nil, Invalid, "field"},
		{"allow not a handle", bad(func(c *ProjectCard) { c.Allow = Allow{"Ada"} }), 0, nil, Invalid, "field"},
		{"bidi mark in description", bad(func(c *ProjectCard) { c.Description = "refunds ‮" }), 0, nil, Invalid, "field"},
		{"description too long", bad(func(c *ProjectCard) { c.Description = strings.Repeat("x", MaxDescription+1) }), 0, nil, Invalid, "field"},
		{"newline in remote", bad(func(c *ProjectCard) { c.Remote = "https://example.com/x\nok" }), 0, nil, Invalid, "field"},
		{"allow in another case", func(t *testing.T, f *fakeHub) {
			raw := strings.Replace(string(hub.EncodeJSON(ProjectCard{Poke: 1, Slug: "core-api", Owners: []string{"bora"}, Version: 1, Created: created})), `"team"`, `"Team"`, 1)
			put(t, f, map[string][]byte{"projects/core-api/v1.json": []byte(raw)}, nil)
			signAs(t, f, bora, "projects/core-api/v1.json", A)
			signAs(t, f, ada, "projects/core-api/v1.json", C)
		}, 0, nil, Invalid, "canonical"},
	} {
		t.Run(c.name, func(t *testing.T) {
			f, pin := genesis(t, ada)
			members(t, f, pin, ada, bora, carol, mallory)
			if _, err := load(t, f, pin).Propose(ctx, dan, created); err != nil { // pending, not a member
				t.Fatal(err)
			}
			c.build(t, f)
			p := project(t, load(t, f, pin), "core-api")
			var top Version
			if len(p.Versions) > 0 {
				v := p.Versions[len(p.Versions)-1]
				top = Version{N: v.N, Status: v.Status, Reason: v.Reason}
			}
			if top.Status != c.top || !strings.Contains(top.Reason, c.reason) {
				t.Errorf("top version %+v, want %s with %q", top, c.top, c.reason)
			}
			switch {
			case c.current == 0 && p.Current != nil:
				t.Errorf("current v%d, want none", p.Current.N)
			case c.current != 0 && (p.Current == nil || p.Current.N != c.current || !slices.Equal(p.Current.Card.Owners, c.owners)):
				t.Errorf("current %+v, want v%d owned by %v", p.Current, c.current, c.owners)
			}
		})
	}
}

// TestProjectSquat: a squatter's v1 claim doesn't keep the real owner out:
// her claim goes on top, the admin approves it, and from then on only she
// can change the card.
func TestProjectSquat(t *testing.T) {
	ada, bora, mallory := newID(t, "ada"), newID(t, "bora"), newID(t, "mallory")
	f, pin := genesis(t, ada)
	members(t, f, pin, ada, bora, mallory)
	propose := func(id identity.Identity, c ProjectCard) (string, error) {
		return load(t, f, pin).ProposeProject(ctx, id, c, created)
	}
	squat := ProjectCard{Slug: "core-api", Owners: []string{"mallory"}}
	real := ProjectCard{Slug: "core-api", Description: "Payments", Owners: []string{"bora"}}
	if p, err := propose(mallory, squat); err != nil || p != "projects/core-api/v1.json" {
		t.Fatalf("mallory's claim: %q, %v", p, err)
	}
	if p, err := propose(bora, real); err != nil || p != "projects/core-api/v2.json" {
		t.Fatalf("bora's claim: %q, %v", p, err)
	}
	if p, err := propose(bora, real); err != nil || p != "" {
		t.Errorf("bora's claim again: %q, %v; want nothing published", p, err)
	}
	r := load(t, f, pin)
	pr := project(t, r, "core-api")
	if ps := pr.Pending(); len(ps) != 2 || ps[0].Author != "mallory" || ps[1].Author != "bora" || ps[1].Key != bora.PublicKey() {
		t.Fatalf("pending: %+v", ps)
	}
	if _, err := r.CountersignProject(bora, pr, 2); err == nil {
		t.Error("a member who isn't an admin countersigned")
	}
	files, err := r.CountersignProject(ada, pr, 2)
	put(t, f, files, err)
	r = load(t, f, pin)
	if pr = project(t, r, "core-api"); pr.Current == nil || pr.Current.N != 2 || pr.Current.Author != "bora" {
		t.Fatalf("current: %+v", pr.Current)
	}
	if _, err := r.CountersignProject(ada, pr, 1); err == nil {
		t.Error("approved the squatter's v1, below the current v2")
	}
	if _, err := propose(mallory, squat); err == nil || !strings.Contains(err.Error(), "belongs to bora") {
		t.Errorf("mallory's change after approval: %v", err)
	}
	real.Owners = []string{"bora", "mallory"}
	if p, err := propose(bora, real); err != nil || p != "projects/core-api/v3.json" {
		t.Fatalf("bora's change: %q, %v", p, err)
	}
	if pr = project(t, load(t, f, pin), "core-api"); pr.Current == nil || pr.Current.N != 3 {
		t.Errorf("an owner's change is not valid at once: %+v", pr.Current)
	}
	for _, c := range []struct {
		id   identity.Identity
		card ProjectCard
		want string
	}{
		{newID(t, "zed"), ProjectCard{Slug: "web", Owners: []string{"zed"}}, "zed is not a member"},
		{bora, ProjectCard{Slug: "web", Owners: []string{"bora", "zed"}}, "zed is not a member"},
		{bora, ProjectCard{Slug: "web", Owners: []string{"mallory"}}, "must list you among its owners"},
		{bora, ProjectCard{Slug: "Web", Owners: []string{"bora"}}, "not valid"},
	} {
		if _, err := propose(c.id, c.card); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("ProposeProject(%s, %+v) = %v, want %q", c.id.Handle, c.card, err, c.want)
		}
	}
}

// TestProjectHubContent: a symlink, directory or oversized file at a card
// or signature path makes that version invalid, never the load.
func TestProjectHubContent(t *testing.T) {
	ada, bora := newID(t, "ada"), newID(t, "bora")
	f, pin := genesis(t, ada)
	members(t, f, pin, ada, bora)
	pcard(t, f, "core-api", 1, &bora, &ada, nil)
	f.bad["projects/core-api/v2.json"] = hub.ErrNotRegular // a symlink or directory
	f.bad["projects/core-api/v3.json"] = hub.ErrTooLarge
	f.files["projects/core-api/v4.json"] = make([]byte, MaxCardSize+1)
	pcard(t, f, "web", 1, nil, &ada, nil)
	f.bad["projects/web/v1.json.sig"] = hub.ErrNotRegular
	pcard(t, f, "docs", 1, &bora, nil, nil)
	f.bad["projects/docs/v1.json.sig.d/ada.sig"] = hub.ErrTooLarge
	for i := range MaxPersonFiles + 1 {
		f.files[fmt.Sprintf("projects/flood/x%d", i)] = nil
	}
	f.bad["projects/huge/"], f.hidden["projects/huge/"] = hub.ErrTooLarge, true
	f.files["projects/Not-A-Slug/v1.json"] = []byte("{}")

	r := load(t, f, pin)
	p := project(t, r, "core-api")
	var reasons []string
	for _, v := range p.Versions[1:] {
		reasons = append(reasons, string(v.Status)+": "+v.Reason)
	}
	if want := []string{"invalid: not a regular file", "invalid: too large", "invalid: larger than 4096 bytes"}; p.Current == nil || p.Current.N != 1 || !slices.Equal(reasons, want) {
		t.Errorf("core-api: current %+v, above it %q; want v1, then %q", p.Current, reasons, want)
	}
	if v := project(t, r, "web").Versions; len(v) != 1 || v[0].Status != Invalid || !strings.Contains(v[0].Reason, "author signature") {
		t.Errorf("web: %+v", v)
	}
	if v := project(t, r, "docs").Versions; len(v) != 1 || v[0].Status != Pending {
		t.Errorf("docs: %+v", v)
	}
	for _, slug := range []string{"flood", "huge"} {
		if p := project(t, r, slug); !p.Flooded || p.Current != nil {
			t.Errorf("%s: %+v, want flooded", slug, p)
		}
	}
	ps, more, err := r.Projects()
	if err != nil || more != 0 || len(ps) != 4 || ps[0].Slug != "core-api" {
		t.Errorf("Projects: %d, %d more, %v", len(ps), more, err)
	}

	f.failAt = "projects/web/"
	r = load(t, f, pin)
	if _, err := r.Project("web"); !errors.Is(err, errIO) {
		t.Errorf("Project(web) with the hub unreadable = %v, want the error", err)
	}
	if p := project(t, r, "core-api"); p.Current == nil {
		t.Error("core-api is none of web's business")
	}
}

func TestCanPoke(t *testing.T) {
	ada, bora, carol, dan := newID(t, "ada"), newID(t, "bora"), newID(t, "carol"), newID(t, "dan")
	f, pin := genesis(t, ada)
	members(t, f, pin, ada, bora, carol)
	if _, err := load(t, f, pin).Propose(ctx, dan, created); err != nil {
		t.Fatal(err)
	}
	pcard(t, f, "core-api", 1, &bora, &ada, nil)
	pcard(t, f, "billing", 1, &bora, &ada, func(c *ProjectCard) { c.Allow = Allow{"carol"} })
	pcard(t, f, "web", 1, &bora, nil, nil) // pending
	r := load(t, f, pin)
	for _, c := range []struct {
		sender, slug string
		want         bool
		reason       string
	}{
		{"ada", "core-api", true, ""},
		{"carol", "core-api", true, ""},
		{"bora", "core-api", true, ""},
		{"dan", "core-api", false, "not a member"},
		{"zed", "core-api", false, "not a member"},
		{"Ada", "core-api", false, "not a member"},
		{"carol", "billing", true, ""},
		{"ada", "billing", false, "allow list"},
		{"ada", "web", false, "no valid card"},
		{"ada", "nope", false, "no valid card"},
		{"ada", "Core-API", false, "no valid card"},
	} {
		ok, reason, err := r.CanPoke(c.sender, c.slug)
		if ok != c.want || err != nil || !strings.Contains(reason, c.reason) || ok && reason != "" {
			t.Errorf("CanPoke(%s, %s) = %v, %q, %v; want %v, %q", c.sender, c.slug, ok, reason, err, c.want, c.reason)
		}
	}
	f.failAt = "projects/"
	if ok, _, err := load(t, f, pin).CanPoke("ada", "core-api"); ok || !errors.Is(err, errIO) {
		t.Errorf("CanPoke with the hub unreadable = %v, %v; want false and the error", ok, err)
	}
}
