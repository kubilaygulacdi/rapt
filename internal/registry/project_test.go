package registry

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/kubilaygulacdi/rapt/internal/hub"
	"github.com/kubilaygulacdi/rapt/internal/identity"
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
	c := ProjectCard{Rapt: 1, Slug: slug, Description: "Payments and refunds", Owners: []string{"bora"},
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
		}, 0, nil, Invalid, "not signed by one of its own owners"},
		{"v1 naming a non-member owner, who just can't sign", func(t *testing.T, f *fakeHub) {
			pcard(t, f, "core-api", 1, &bora, &ada, owners("bora", "zed"))
		}, 1, []string{"bora", "zed"}, Approved, ""},
		{"v1 signed by a pending member waits for them", func(t *testing.T, f *fakeHub) {
			pcard(t, f, "core-api", 1, &dan, &ada, owners("dan"))
		}, 0, nil, Waiting, "dan, its author, is not approved yet"},
		{"v1 signed by a pending member with another key", func(t *testing.T, f *fakeHub) {
			notDan := newID(t, "dan") // a key on no card of dan's
			pcard(t, f, "core-api", 1, &notDan, &ada, owners("dan"))
		}, 0, nil, Invalid, "no valid author signature by dan"},
		{"v2 by a pending member above a current card", func(t *testing.T, f *fakeHub) {
			ok(t, f)
			pcard(t, f, "core-api", 2, &dan, nil, owners("dan"))
		}, 1, []string{"bora"}, Invalid, "not signed by an owner of v1"},
		{"v2 by a pending owner above a current card", func(t *testing.T, f *fakeHub) {
			pcard(t, f, "core-api", 1, &bora, &ada, owners("bora", "dan"))
			pcard(t, f, "core-api", 2, &dan, nil, owners("dan"))
		}, 1, []string{"bora", "dan"}, Invalid, "no valid author signature by dan"},
		{"v1 signed by a non-member", func(t *testing.T, f *fakeHub) {
			pcard(t, f, "core-api", 1, &zed, &ada, owners("zed"))
		}, 0, nil, Invalid, "no valid author signature by zed"},
		{"v2 by an owner of v1, no admin", func(t *testing.T, f *fakeHub) {
			ok(t, f)
			pcard(t, f, "core-api", 2, &bora, nil, func(c *ProjectCard) { c.Description, c.Allow = "Refunds", Allow{"ada", "carol"} })
		}, 2, []string{"bora"}, Approved, ""},
		{"v2 by a non-owner, even countersigned", func(t *testing.T, f *fakeHub) {
			ok(t, f)
			pcard(t, f, "core-api", 2, &mallory, &ada, owners("mallory"))
		}, 1, []string{"bora"}, Invalid, "not signed by an owner of v1"},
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
		}, 2, []string{"zed"}, Approved, ""},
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
		{"format 2", bad(func(c *ProjectCard) { c.Rapt = 2 }), 0, nil, Invalid, "field"},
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
		{"emoji with its style selector in description", bad(func(c *ProjectCard) { c.Description = "refunds ⚠️" }), 1, []string{"bora"}, Approved, ""},
		{"selector run in description", bad(func(c *ProjectCard) { c.Description = "refunds ⚠\U000e0100\U000e0101" }), 0, nil, Invalid, "field"},
		{"Hangul filler in description", bad(func(c *ProjectCard) { c.Description = "refunds \u3164" }), 0, nil, Invalid, "field"},
		{"description too long", bad(func(c *ProjectCard) { c.Description = strings.Repeat("x", MaxDescription+1) }), 0, nil, Invalid, "field"},
		{"newline in remote", bad(func(c *ProjectCard) { c.Remote = "https://example.com/x\nok" }), 0, nil, Invalid, "field"},
		{"allow in another case", func(t *testing.T, f *fakeHub) {
			raw := strings.Replace(string(hub.EncodeJSON(ProjectCard{Rapt: 1, Slug: "core-api", Owners: []string{"bora"}, Version: 1, Created: created})), `"team"`, `"Team"`, 1)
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
		f.files[fmt.Sprintf("projects/flood/v%d.json", i+1)] = nil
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
	if v := project(t, r, "web").Versions; len(v) != 1 || v[0].Status != Invalid || !strings.Contains(v[0].Reason, "not signed by") {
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

func TestCanAsk(t *testing.T) {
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
		{"ada", "web", false, "no current card"},
		{"ada", "nope", false, "no current card"},
		{"ada", "Core-API", false, "no current card"},
	} {
		ok, reason, err := r.CanAsk(c.sender, c.slug)
		if ok != c.want || err != nil || !strings.Contains(reason, c.reason) || ok && reason != "" {
			t.Errorf("CanAsk(%s, %s) = %v, %q, %v; want %v, %q", c.sender, c.slug, ok, reason, err, c.want, c.reason)
		}
	}
	f.failAt = "projects/"
	if ok, _, err := load(t, f, pin).CanAsk("ada", "core-api"); ok || !errors.Is(err, errIO) {
		t.Errorf("CanAsk with the hub unreadable = %v, %v; want false and the error", ok, err)
	}
}

// flood gives dir more entries than rapt reads, as a hostile hub writer can.
func flood(t *testing.T, f *fakeHub, dir string) {
	t.Helper()
	files := map[string][]byte{}
	for i := range MaxPersonFiles + 1 {
		files[fmt.Sprintf("%s/v%d.json", dir, 1000+i)] = []byte("x") // junk names alone flood nothing
	}
	put(t, f, files, nil)
}

// rotate approves a new key for id's handle, as people/<handle>/v2.
func rotate(t *testing.T, f *fakeHub, pin hub.Pin, admin, id identity.Identity) {
	t.Helper()
	if _, err := load(t, f, pin).Propose(ctx, id, created); err != nil {
		t.Fatal(err)
	}
	r := load(t, f, pin)
	files, err := r.Countersign(admin, person(t, r, id.Handle), 2)
	put(t, f, files, err)
}

// walk checks slug's card as r sees it: the current version (0: none),
// who can ask it, and the statuses of all its versions.
func walk(t *testing.T, f *fakeHub, pin hub.Pin, slug string, current int, statuses ...Status) Project {
	t.Helper()
	p := project(t, load(t, f, pin), slug)
	var got []Status
	for _, v := range p.Versions {
		got = append(got, v.Status)
	}
	n := 0
	if p.Current != nil {
		n = p.Current.N
	}
	if n != current || !slices.Equal(got, statuses) {
		t.Fatalf("%s: current v%d, statuses %v; want v%d, %v", slug, n, got, current, statuses)
	}
	return p
}

// TestProjectFloodNoRollback (review a): flooding a co-owner added in v2
// takes nothing back: v1's wider allow doesn't return.
func TestProjectFloodNoRollback(t *testing.T) {
	ada, bora, cem, mallory := newID(t, "ada"), newID(t, "bora"), newID(t, "cem"), newID(t, "mallory")
	f, pin := genesis(t, ada)
	members(t, f, pin, ada, bora, cem, mallory)
	pcard(t, f, "core-api", 1, &bora, &ada, nil) // allow team
	pcard(t, f, "core-api", 2, &bora, nil, func(c *ProjectCard) { c.Owners, c.Allow = []string{"bora", "cem"}, Allow{"bora", "cem"} })
	flood(t, f, "people/cem")
	walk(t, f, pin, "core-api", 2, Approved, Approved)
	if ok, _, err := load(t, f, pin).CanAsk("mallory", "core-api"); ok || err != nil {
		t.Errorf("after flooding a co-owner, CanAsk(mallory) = %v, %v", ok, err)
	}
}

// TestProjectRotationNoTakeover (review b): a removed co-owner's planted v4
// doesn't become current when an owner's key rotation stops the card;
// the admin ends the stop by approving the real owner's re-claim.
func TestProjectRotationNoTakeover(t *testing.T) {
	ada, bora, bora2, mallory := newID(t, "ada"), newID(t, "bora"), newID(t, "bora"), newID(t, "mallory")
	f, pin := genesis(t, ada)
	members(t, f, pin, ada, bora, mallory)
	pcard(t, f, "core-api", 1, &mallory, &ada, owners("mallory"))
	pcard(t, f, "core-api", 2, &mallory, nil, owners("bora", "mallory"))
	pcard(t, f, "core-api", 3, &bora, nil, owners("bora")) // mallory removed
	pcard(t, f, "core-api", 4, &mallory, nil, func(c *ProjectCard) { c.Owners, c.Allow = []string{"mallory"}, Allow{"mallory"} })
	pcard(t, f, "web", 1, &bora, &ada, nil)
	walk(t, f, pin, "core-api", 3, Approved, Approved, Approved, Invalid)

	rotate(t, f, pin, ada, bora2)
	p := walk(t, f, pin, "core-api", 0, Approved, Approved, Stopped, Pending)
	if v := p.Versions[2]; !strings.Contains(v.Reason, "needs re-claim: bora, its author, signed with a key that is no longer theirs") || p.Settled != 3 {
		t.Errorf("v3: %q, settled %d", v.Reason, p.Settled)
	}
	walk(t, f, pin, "web", 0, Invalid) // a claim signed with an old key: nothing to stop, a skip
	for _, h := range []string{"bora", "mallory"} {
		if ok, reason, _ := load(t, f, pin).CanAsk(h, "core-api"); ok || !strings.Contains(reason, "no current card") {
			t.Errorf("CanAsk(%s) on a stopped card = %v, %q", h, ok, reason)
		}
	}

	// The re-claim: bora's new key, approved by the admin.
	if path, err := load(t, f, pin).ProposeProject(ctx, bora2, ProjectCard{Slug: "core-api", Owners: []string{"bora"}}, created); err != nil || path != "projects/core-api/v5.json" {
		t.Fatalf("re-claim: %q, %v", path, err)
	}
	r := load(t, f, pin)
	files, err := r.CountersignProject(ada, project(t, r, "core-api"), 5)
	put(t, f, files, err)
	p = walk(t, f, pin, "core-api", 5, Approved, Approved, Stopped, Pending, Approved)
	if _, err := r.CountersignProject(ada, p, 4); err == nil {
		t.Error("the planted v4 is still approvable below the re-claim")
	}
}

// TestProjectFloodNoTakeover (review c): flooding a co-owner who wrote
// nothing changes nothing; flooding the current version's author stops
// the card, and the planted v4 is at most a claim an admin must approve.
func TestProjectFloodNoTakeover(t *testing.T) {
	ada, bora, cem, mallory := newID(t, "ada"), newID(t, "bora"), newID(t, "cem"), newID(t, "mallory")
	f, pin := genesis(t, ada)
	members(t, f, pin, ada, bora, cem, mallory)
	pcard(t, f, "core-api", 1, &mallory, &ada, owners("mallory"))
	pcard(t, f, "core-api", 2, &mallory, nil, owners("bora", "mallory"))
	pcard(t, f, "core-api", 3, &bora, nil, owners("bora", "cem")) // mallory removed, cem added
	pcard(t, f, "core-api", 4, &mallory, nil, owners("mallory"))
	flood(t, f, "people/cem")
	walk(t, f, pin, "core-api", 3, Approved, Approved, Approved, Invalid)
	flood(t, f, "people/bora")
	p := walk(t, f, pin, "core-api", 0, Approved, Approved, Stopped, Pending)
	if !strings.Contains(p.Versions[2].Reason, "people card of bora, its author, can't be read") {
		t.Errorf("v3: %q", p.Versions[2].Reason)
	}
}

// TestProjectJunkNeverCurrent: junk, even signed by an owner and
// countersigned by the admin, never becomes current, whatever happens
// later: a rotation, a flood, a re-claim.
func TestProjectJunkNeverCurrent(t *testing.T) {
	ada, bora, bora2, cem := newID(t, "ada"), newID(t, "bora"), newID(t, "bora"), newID(t, "cem")
	f, pin := genesis(t, ada)
	members(t, f, pin, ada, bora, cem)
	pcard(t, f, "core-api", 1, &bora, &ada, owners("bora", "cem"))
	put(t, f, map[string][]byte{"projects/core-api/v2.json": []byte(`{"rapt": 1, "slug": "core-api"}`)}, nil)
	signAs(t, f, bora, "projects/core-api/v2.json", A)
	signAs(t, f, ada, "projects/core-api/v2.json", C)
	walk(t, f, pin, "core-api", 1, Approved, Invalid)
	flood(t, f, "people/cem")
	walk(t, f, pin, "core-api", 1, Approved, Invalid)
	rotate(t, f, pin, ada, bora2)
	walk(t, f, pin, "core-api", 0, Invalid, Invalid) // v1, the claim, no longer counts
	pcard(t, f, "core-api", 3, &bora2, &ada, nil)    // the re-claim
	walk(t, f, pin, "core-api", 3, Invalid, Invalid, Approved)
}

// TestProposeNext: a junk version with a huge number, beyond a gap, takes
// no number from anyone: the next version is 1 + the end of the run from v1.
func TestProposeNext(t *testing.T) {
	ada, bora, bora2 := newID(t, "ada"), newID(t, "bora"), newID(t, "bora")
	f, pin := genesis(t, ada)
	members(t, f, pin, ada, bora)
	pcard(t, f, "core-api", 1, &bora, &ada, nil)
	put(t, f, map[string][]byte{"projects/core-api/v1048576.json": []byte("junk"), "people/bora/v1048576.json": []byte("junk"),
		"projects/core-api/v3.json": []byte("junk after a gap")}, nil)
	if path, err := load(t, f, pin).ProposeProject(ctx, bora, ProjectCard{Slug: "core-api", Owners: []string{"bora"}, Allow: Allow{"bora"}}, created); err != nil || path != "projects/core-api/v2.json" {
		t.Errorf("ProposeProject = %q, %v; want v2", path, err)
	}
	walk(t, f, pin, "core-api", 2, Approved, Approved, Invalid, Invalid)
	if path, err := load(t, f, pin).Propose(ctx, bora2, created); err != nil || path != "people/bora/v2.json" {
		t.Errorf("Propose = %q, %v; want v2", path, err)
	}
}

// TestProjectReclaimBaseline (re-review 1, 2): a re-claim starts from the
// last card the walk accepted, never from a stopped version, whose fields
// a flood stop lets anyone write; with none, there is no baseline.
func TestProjectReclaimBaseline(t *testing.T) {
	ada, bora, cem, mallory := newID(t, "ada"), newID(t, "bora"), newID(t, "cem"), newID(t, "mallory")
	f, pin := genesis(t, ada)
	members(t, f, pin, ada, bora, cem, mallory)
	both := func(c *ProjectCard) { c.Owners, c.Allow = []string{"bora", "cem"}, Allow{"bora", "cem"} }
	pcard(t, f, "core-api", 1, &bora, &ada, both)
	flood(t, f, "people/cem")
	fakeCem := newID(t, "cem") // no key needed: cem's card is flooded
	pcard(t, f, "core-api", 2, &fakeCem, nil, func(c *ProjectCard) { c.Owners, c.Allow = []string{"bora", "mallory"}, nil })
	p := walk(t, f, pin, "core-api", 0, Approved, Stopped)
	if b := p.Baseline(); b == nil || b.N != 1 || !slices.Equal(b.Card.Owners, []string{"bora", "cem"}) || !slices.Equal(b.Card.Allow, Allow{"bora", "cem"}) {
		t.Errorf("baseline after a flood stop: %+v, want v1", b)
	}
	if v := p.Versions[1]; v.Card.Owners != nil || v.Card.Allow != nil {
		t.Errorf("the stopped v2 kept its card: %+v", v.Card)
	}
	// Bora's re-claims: approving v3 also puts v4, her update above it, in use.
	for _, o := range [][]string{{"bora", "cem"}, {"bora", "mallory"}} {
		if _, err := load(t, f, pin).ProposeProject(ctx, bora, ProjectCard{Slug: "core-api", Owners: o, Allow: Allow{"bora", "cem"}}, created); err != nil {
			t.Fatal(err)
		}
	}
	if after, err := load(t, f, pin).ProjectIfApproved("core-api", 3); err != nil || after.Current == nil || after.Current.N != 4 {
		t.Errorf("ProjectIfApproved(3) = %+v, %v; want v4 in use", after.Current, err)
	}
	walk(t, f, pin, "core-api", 0, Approved, Stopped, Pending, Pending)

	// A rotation of the claim's author: no card was accepted, so v1's older
	// allow team can't come back; cem's v2 is a claim the admin can approve.
	f, pin = genesis(t, ada)
	members(t, f, pin, ada, bora, cem)
	pcard(t, f, "web", 1, &bora, &ada, owners("bora", "cem")) // allow team
	pcard(t, f, "web", 2, &cem, nil, func(c *ProjectCard) { c.Owners, c.Allow = []string{"bora", "cem"}, Allow{"cem"} })
	rotate(t, f, pin, ada, newID(t, "bora"))
	r := load(t, f, pin)
	if p := project(t, r, "web"); p.Baseline() != nil {
		t.Errorf("web's baseline after its claim's author rotated: v%d, want none", p.Baseline().N)
	}
	files, err := r.CountersignProject(ada, project(t, r, "web"), 2)
	put(t, f, files, err)
	if p := walk(t, f, pin, "web", 2, Invalid, Approved); !slices.Equal(p.Current.Card.Allow, Allow{"cem"}) {
		t.Errorf("web's allow: %v", p.Current.Card.Allow)
	}
}

// TestProjectNoStopWithoutCurrent (re-review 3): with no current card, a
// would-be stop is a skip, so junk planted above a claim doesn't bury it.
func TestProjectNoStopWithoutCurrent(t *testing.T) {
	ada, bora, zed := newID(t, "ada"), newID(t, "bora"), newID(t, "zed")
	f, pin := genesis(t, ada)
	members(t, f, pin, ada, bora)
	pcard(t, f, "core-api", 1, &bora, nil, nil)
	flood(t, f, "people/zed")
	pcard(t, f, "core-api", 2, &zed, nil, owners("zed"))
	p := walk(t, f, pin, "core-api", 0, Pending, Invalid)
	files, err := load(t, f, pin).CountersignProject(ada, p, 1)
	put(t, f, files, err)
	walk(t, f, pin, "core-api", 1, Approved, Invalid)
}

// TestProjectPastSignerRotation (re-review 4): a rotation by any past
// signer on the current line, not only the current version's author,
// leaves the card with no current version, until an admin approves a
// claim.
func TestProjectPastSignerRotation(t *testing.T) {
	ada, bora, cem := newID(t, "ada"), newID(t, "bora"), newID(t, "cem")
	f, pin := genesis(t, ada)
	members(t, f, pin, ada, bora, cem)
	pcard(t, f, "web", 1, &bora, &ada, nil)
	pcard(t, f, "web", 2, &bora, nil, owners("cem"))
	pcard(t, f, "web", 3, &cem, nil, owners("cem"))
	walk(t, f, pin, "web", 3, Approved, Approved, Approved)
	rotate(t, f, pin, ada, newID(t, "bora"))
	walk(t, f, pin, "web", 0, Invalid, Invalid, Pending)
}

// TestProjectByJoiner: a teammate who joined, not approved yet, claims a
// project with the key of their pending people card. The claim waits: no
// admin can approve it, and it counts for nothing, until an admin approves
// its author. Then it is a pending claim, approved as any other. The
// claim is no foothold: its author can't update a card in use, and a key
// other than the one the admin approves never makes it count.
func TestProjectByJoiner(t *testing.T) {
	ada, bora, dan := newID(t, "ada"), newID(t, "bora"), newID(t, "dan")
	f, pin := genesis(t, ada)
	members(t, f, pin, ada, bora)
	propose := func(id identity.Identity, c ProjectCard) (string, error) {
		return load(t, f, pin).ProposeProject(ctx, id, c, created)
	}
	claim := ProjectCard{Slug: "core-api", Description: "Payments", Owners: []string{"dan"}}

	// Not joined at all: refused, as before.
	if _, err := propose(dan, claim); err == nil || !strings.Contains(err.Error(), "dan is not a member") {
		t.Fatalf("a claim with no people card: %v", err)
	}
	if _, err := load(t, f, pin).Propose(ctx, dan, created); err != nil { // dan joins
		t.Fatal(err)
	}
	if p, err := propose(dan, claim); err != nil || p != "projects/core-api/v1.json" {
		t.Fatalf("dan's claim while waiting: %q, %v", p, err)
	}
	if p, err := propose(dan, claim); err != nil || p != "" {
		t.Errorf("dan's claim again: %q, %v; want nothing published", p, err)
	}
	if _, err := propose(dan, ProjectCard{Slug: "web", Owners: []string{"dan", "zed"}}); err == nil || !strings.Contains(err.Error(), "zed is not a member") {
		t.Errorf("a waiting claim adding a non-member owner: %v", err)
	}
	r := load(t, f, pin)
	pr := project(t, r, "core-api")
	if w := pr.Waiting(); pr.Current != nil || len(pr.Pending()) != 0 || len(w) != 1 || w[0].Author != "dan" || w[0].Key != dan.PublicKey() || w[0].Card.Description != "Payments" {
		t.Fatalf("while dan waits: current %+v, pending %+v, waiting %+v", pr.Current, pr.Pending(), w)
	}
	// The project before the person: nothing to approve yet.
	if _, err := r.CountersignProject(ada, pr, 1); err == nil {
		t.Error("an admin approved a claim whose author is not approved yet")
	}
	if ok, _, _ := r.CanAsk("bora", "core-api"); ok {
		t.Error("a waiting claim can be asked")
	}

	// The person first, then the project.
	files, err := r.Countersign(ada, person(t, r, "dan"), 1)
	put(t, f, files, err)
	r = load(t, f, pin)
	pr = project(t, r, "core-api")
	if ps := pr.Pending(); pr.Current != nil || len(ps) != 1 || ps[0].N != 1 || ps[0].Author != "dan" || len(pr.Waiting()) != 0 {
		t.Fatalf("dan approved: current %+v, pending %+v, waiting %+v", pr.Current, ps, pr.Waiting())
	}
	if p, err := propose(dan, claim); err != nil || p != "" {
		t.Errorf("dan's claim again once pending: %q, %v; want nothing published", p, err)
	}
	files, err = r.CountersignProject(ada, pr, 1)
	put(t, f, files, err)
	if pr = project(t, load(t, f, pin), "core-api"); pr.Current == nil || pr.Current.N != 1 || pr.Current.Author != "dan" {
		t.Fatalf("approved: current %+v", pr.Current)
	}
}

// TestProjectByJoinerOtherKey: a claim waiting on one pending key never
// counts once the admin approves another key for its author.
func TestProjectByJoinerOtherKey(t *testing.T) {
	ada, dan := newID(t, "ada"), newID(t, "dan")
	f, pin := genesis(t, ada)
	if _, err := load(t, f, pin).Propose(ctx, dan, created); err != nil { // dan v1, pending
		t.Fatal(err)
	}
	pcard(t, f, "core-api", 1, &dan, nil, owners("dan"))
	walk(t, f, pin, "core-api", 0, Waiting)
	dan2 := newID(t, "dan") // dan's card v2, with another key, is what the admin approves
	if _, err := load(t, f, pin).Propose(ctx, dan2, created); err != nil {
		t.Fatal(err)
	}
	r := load(t, f, pin)
	files, err := r.Countersign(ada, person(t, r, "dan"), 2)
	put(t, f, files, err)
	walk(t, f, pin, "core-api", 0, Invalid)
	if _, err := load(t, f, pin).ProposeProject(ctx, dan, ProjectCard{Slug: "web", Owners: []string{"dan"}}, created); err == nil {
		t.Error("a claim by the key the admin did not approve")
	}
}

// TestProjectWaitNotPinnedOnMember: a pending people version of a member
// is a key rotation anyone who can write to the hub can propose. A claim
// signed with that key is invalid, never waiting "by" the member: no one
// makes rapt tell an admin to approve a member first. Nor can that key
// propose a claim.
func TestProjectWaitNotPinnedOnMember(t *testing.T) {
	ada, bora := newID(t, "ada"), newID(t, "bora")
	f, pin := genesis(t, ada)
	members(t, f, pin, ada, bora)
	forged := newID(t, "bora") // a key of the forger's, under bora's handle
	if p, err := load(t, f, pin).Propose(ctx, forged, created); err != nil || p != "people/bora/v2.json" {
		t.Fatalf("the forged rotation: %q, %v", p, err)
	}
	pcard(t, f, "payments", 1, &forged, nil, owners("bora"))
	pr := walk(t, f, pin, "payments", 0, Invalid)
	if len(pr.Waiting()) != 0 || len(pr.Pending()) != 0 || pr.Versions[0].Author != "" || !strings.Contains(pr.Versions[0].Reason, "no valid author signature by bora") {
		t.Errorf("a claim by a member's pending key: %+v", pr.Versions[0])
	}
	if _, err := load(t, f, pin).ProposeProject(ctx, forged, ProjectCard{Slug: "web", Owners: []string{"bora"}}, created); err == nil || !strings.Contains(err.Error(), "bora is not a member of this hub (with this key)") {
		t.Errorf("a claim proposed by a member's pending key: %v", err)
	}
}

// TestJunkNames: names in a card directory that are no card version or its
// signature count for nothing, however many: they flood no member and no
// project, and a planted 2.json takes no version number. Files in people/
// or projects/ are no handle or slug, so they push no one off the listing.
func TestJunkNames(t *testing.T) {
	ada, bora := newID(t, "ada"), newID(t, "bora")
	f, pin := genesis(t, ada)
	members(t, f, pin, ada, bora)
	pcard(t, f, "core-api", 1, &bora, &ada, nil)
	for i := range 3 * MaxPersonFiles {
		f.files[fmt.Sprintf("people/bora/x%d", i)] = []byte("x")
		f.files[fmt.Sprintf("projects/core-api/x%d", i)] = []byte("x")
		f.files[fmt.Sprintf("people/a%03d", i)] = []byte("x")
	}
	f.files["people/bora/2.json"] = []byte("x")
	f.files["projects/core-api/2.json"] = []byte("x")
	r := load(t, f, pin)
	if _, ok, err := r.Member("bora"); !ok || err != nil {
		t.Errorf("bora with junk names in people/bora/: member %v, %v", ok, err)
	}
	if ok, why, err := r.CanAsk("ada", "core-api"); !ok || err != nil {
		t.Errorf("CanAsk core-api with junk names in its directory: %v, %q, %v", ok, why, err)
	}
	if ps, more, err := r.People(); err != nil || more != 0 || len(ps) != 2 {
		t.Errorf("People: %d, %d more, %v; want ada and bora", len(ps), more, err)
	}

	bora2 := newID(t, "bora")
	if path, err := r.Propose(ctx, bora2, created); err != nil || path != "people/bora/v2.json" {
		t.Errorf("Propose with a planted 2.json = %q, %v; want v2", path, err)
	}
	if v := person(t, load(t, f, pin), "bora").Pending(); len(v) != 1 || v[0].N != 2 {
		t.Errorf("bora's pending versions: %+v, want v2", v)
	}
	if path, err := load(t, f, pin).ProposeProject(ctx, bora, ProjectCard{Slug: "core-api", Owners: []string{"bora"}, Allow: Allow{"bora"}}, created); err != nil || path != "projects/core-api/v2.json" {
		t.Errorf("ProposeProject with a planted 2.json = %q, %v; want v2", path, err)
	}
	if p := project(t, load(t, f, pin), "core-api"); p.Current == nil || p.Current.N != 2 {
		t.Errorf("core-api after the update: %+v, want v2 current", p.Current)
	}
}
