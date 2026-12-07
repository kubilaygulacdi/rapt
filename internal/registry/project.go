package registry

// Project cards (docs/design.md §4.3) are projects/<slug>/v<n>.json, read
// like people cards: at most MaxCardSize bytes, canonical, with the author
// signature <file>.sig and maybe an admin's countersignature
// <file>.sig.d/<admin>.sig. A version is well-formed when it is a canonical
// card whose slug is its directory and whose version is n, with rapt 1,
// created in UTC, a printable description and remote, 1 to MaxOwners owners
// and allow "team" or a list, both sorted lists of distinct handles, and
// prev linking it to v<n-1> as for people cards (whatever v<n-1>'s status).
//
// The card is a forward-only walk over the versions, v1 first, that never
// falls back. current starts as none. Each well-formed version's author is
// the signer its .sig names, and then:
//   - claim: with current none, it becomes current if its author is one of
//     its own owners, the signature verifies with the author's current
//     member key, and a pinned admin countersigned it. Without the
//     countersignature it is pending, for an admin to approve.
//   - update: with current set, it becomes current if its author is an
//     owner of current and the signature verifies with the author's current
//     member key. No admin needed.
//   - stop: with current set, if its author is an owner of current and the
//     signature verifies only with one of the author's previous approved
//     keys, or the author's people card is flooded, current becomes none:
//     the project needs a re-claim. A stopped version keeps no card: a
//     flood stop needs no key, so anyone could have written its fields.
//   - wait: with current none, a claim its author, who has no approved
//     people card at all, signed with the key of their own pending people
//     card is waiting. (A member's pending version is a key rotation that
//     anyone who can write to the hub can propose: a claim signed with it
//     is invalid, so no one pins a waiting claim on a member.) It
//     counts for nothing, as an invalid version, and no admin can approve
//     it; once an admin approved that people card, the same claim, read
//     again, is a claim as above: pending until an admin approves it too.
//     So a teammate who joined can register their repo at once, and the
//     admin approves them first, then their project.
//   - skip: anything else (junk, another author, a bad signature, a broken
//     prev, and what would be a stop while current is none) is invalid and
//     leaves current, and what an admin can approve, as they are.
//
// Owners need not be members; one who isn't just can't sign. So no later
// event (a key rotation, a flood, a membership change) makes an older or
// planted version current: at worst it stops the card, a denial of service
// an admin ends by approving a re-claim, by its author's fingerprint. A
// re-claim starts from Baseline, the last card the walk accepted, never
// from a stopped version.

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/kubilaygulacdi/rapt/internal/hub"
	"github.com/kubilaygulacdi/rapt/internal/identity"
	"github.com/kubilaygulacdi/rapt/internal/message"
)

// Caps on a project card's fields.
const (
	MaxOwners      = message.MaxOwners // each owner costs a people lookup
	MaxDescription = 200               // characters
	MaxRemote      = 300               // characters
)

// ProjectCard is one version of a project's card.
type ProjectCard struct {
	Rapt        int       `json:"rapt"`        // format version, 1
	Slug        string    `json:"slug"`        // must be the directory's name; message.ValidSlug
	Description string    `json:"description"` // one printable line, may be empty
	Owners      []string  `json:"owners"`      // handles of members
	Allow       Allow     `json:"allow"`       // who may ask the project
	Remote      string    `json:"remote"`      // the repo's git remote, normalised: display only, never trusted
	Version     int       `json:"version"`     // n in v<n>.json
	Created     time.Time `json:"created"`     // UTC
	Prev        *string   `json:"prev"`        // hex SHA-256 of v<n-1>.json's bytes; null for v1
}

// Allow is who may ask a project: every member (nil, "team" in JSON) or
// the handles listed.
type Allow []string

func (a Allow) MarshalJSON() ([]byte, error) {
	if a == nil {
		return []byte(`"team"`), nil
	}
	return json.Marshal([]string(a))
}

func (a *Allow) UnmarshalJSON(b []byte) error {
	if string(b) == `"team"` {
		*a = nil
		return nil
	}
	return json.Unmarshal(b, (*[]string)(a))
}

// String is allow as list commands show it.
func (a Allow) String() string { return cmp.Or(strings.Join(a, ","), "team") }

// ProjectVersion is a project card version. Author is the owner whose
// signature counts, Key their member key.
type ProjectVersion = entry[ProjectCard]

// Project is a slug's cards.
type Project struct {
	Slug string
	versions[ProjectCard]
}

// Project reads slug's cards, projects/<slug>/, and the people cards of the
// owners they name.
func (r *Registry) Project(slug string) (Project, error) {
	r.pmu.Lock()
	defer r.pmu.Unlock()
	if p, ok := r.projects[slug]; ok {
		return p, nil
	}
	p, err := r.loadProject(slug, 0)
	if err == nil {
		r.projects[slug] = p
	}
	return p, err
}

// Projects returns, sorted by slug, the projects of the first MaxListed
// slugs in projects/, and how many more slugs there are.
func (r *Registry) Projects() ([]Project, int, error) {
	return list(r, "projects", message.ValidSlug, r.Project)
}

// CanAsk reports whether sender may ask slug: sender is a member, and
// slug's card allows the team or lists sender. If not, reason, our own
// text, says why. A hub that can't be read is an error, and also a no.
func (r *Registry) CanAsk(sender, slug string) (bool, string, error) {
	if _, ok, err := r.Member(sender); err != nil || !ok {
		return false, fmt.Sprintf("%.40q is not a member of this hub", sender), err
	}
	p, err := r.Project(slug)
	switch {
	case err != nil:
		return false, "the hub could not be read", err
	case p.Current == nil:
		return false, fmt.Sprintf("project %.50q has no current card", slug), nil
	case p.Current.Card.Allow != nil && !slices.Contains(p.Current.Card.Allow, sender):
		return false, fmt.Sprintf("%s is not on project %s's allow list", sender, slug), nil
	}
	return true, "", nil
}

// ProjectIfApproved is slug's card as it would be if an admin approved its
// pending version n. Approving a claim can put a later version in use too:
// one its owners wrote above it then follows as an update.
func (r *Registry) ProjectIfApproved(slug string, n int) (Project, error) {
	return r.loadProject(slug, n)
}

// loadProject walks slug's versions; a claim at version assumed counts as
// countersigned.
func (r *Registry) loadProject(slug string, assumed int) (Project, error) {
	p := Project{Slug: slug}
	if !message.ValidSlug(slug) {
		return p, nil
	}
	var err error
	p.versions, err = loadVersions(r, "projects/"+slug, func(d cardDir, n int, cur *ProjectVersion) (*ProjectVersion, error) {
		return r.projectVersion(d, slug, n, cur, assumed)
	})
	return p, err
}

// projectVersion reads and judges v<n> of slug's card, given the current
// version so far. Only reading its author's people card can fail.
func (r *Registry) projectVersion(d cardDir, slug string, n int, cur *ProjectVersion, assumed int) (*ProjectVersion, error) {
	dir := "projects/" + slug
	v, c := &ProjectVersion{N: n, Path: vpath(dir, n), Status: Invalid}, ProjectCard{}
	b, why := readCard(d, v.Path, &c)
	switch {
	case why != "":
		v.Reason = why
	case c.Rapt != 1 || c.Slug != slug || c.Version != n || c.Created.IsZero() || c.Created.Location() != time.UTC || !c.fieldsOK():
		v.Reason = "a field is wrong: rapt, slug, version, created, description, owners, allow or remote"
	default:
		v.Reason = checkPrev(d, dir, n, c.Prev)
	}
	if v.Reason != "" {
		return v, nil
	}
	signers, whose := c.Owners, "one of its own owners"
	if cur != nil {
		signers, whose = cur.Card.Owners, fmt.Sprintf("an owner of v%d", cur.N)
	}
	sig, _ := d.read(v.Path + ".sig")
	s, perr := identity.ParseSig(sig)
	if perr != nil || !slices.Contains(signers, s.Signer) {
		v.Reason = "not signed by " + whose
		return v, nil
	}
	p, err := r.Person(s.Signer)
	if err != nil {
		return nil, err
	}
	verifies := func(k identity.PublicKey) bool {
		return identity.Verify(k, s.Signer, target(r.hub, v.Path, identity.Author), b, sig) == nil
	}
	old := func(pv *Version) bool { return pv.Status == Approved && verifies(pv.Key) }
	stop := cur != nil // only a current card can stop
	pending := slices.IndexFunc(p.Pending(), func(pv *Version) bool { return verifies(pv.Key) })
	switch {
	case p.Current != nil && verifies(p.Current.Key):
		v.Author, v.Key = s.Signer, p.Current.Key
		return accept(r, d, v, c, b, cur == nil && n != assumed), nil
	case p.Flooded:
		v.Reason = fmt.Sprintf("the people card of %s, its author, can't be read", s.Signer)
	case slices.ContainsFunc(p.Versions, old):
		v.Reason = fmt.Sprintf("%s, its author, signed with a key that is no longer theirs", s.Signer)
	case cur == nil && p.Current == nil && pending >= 0: // never a member yet: a pending key of a member is a rotation anyone can write
		v.Status, v.Card, v.Author, v.Key = Waiting, c, s.Signer, p.Pending()[pending].Key
		v.Reason = fmt.Sprintf("%s, its author, is not approved yet: an admin approves them first", s.Signer)
		return v, nil
	default:
		v.Reason, stop = fmt.Sprintf("no valid author signature by %s, %s", s.Signer, whose), false
	}
	if stop {
		v.Status, v.Author, v.Reason = Stopped, s.Signer, "needs re-claim: "+v.Reason
	}
	return v, nil
}

// Baseline is the last card the walk accepted: Current, or, with none, the
// one in use before the last stop; nil if there never was one. A re-claim
// starts from it, and an admin approving one sees what it changes from it.
func (p Project) Baseline() *ProjectVersion {
	var b *ProjectVersion
	for _, v := range p.Versions {
		if v.Status == Approved {
			b = v
		}
	}
	return b
}

// Waiting returns the claims above Settled whose authors an admin has not
// approved yet: an admin approves each author first (with 'rapt team
// approve'), and the claim is then pending.
func (p Project) Waiting() []*ProjectVersion {
	var out []*ProjectVersion
	for _, v := range p.Versions {
		if v.Status == Waiting && v.N > p.Settled {
			out = append(out, v)
		}
	}
	return out
}

// fieldsOK checks the fields a proposer chooses.
func (c ProjectCard) fieldsOK() bool {
	return message.ValidSlug(c.Slug) && printable(c.Description, MaxDescription) && printable(c.Remote, MaxRemote) &&
		handles(c.Owners) && len(c.Owners) <= MaxOwners && (c.Allow == nil || handles(c.Allow))
}

// handles reports whether hs is a sorted list of distinct valid handles,
// not empty.
func handles(hs []string) bool {
	for i, h := range hs {
		if identity.ValidHandle(h) != nil || i > 0 && hs[i-1] >= h {
			return false
		}
	}
	return len(hs) > 0
}

// printable reports whether s is at most n characters on one line, none
// of them message.Hidden, since other people's terminals show it.
func printable(s string, n int) bool {
	return utf8.ValidString(s) && utf8.RuneCountInString(s) <= n && !message.HasHiddenOrBreak(s)
}

// ProposeProject publishes c, signed by id, as the next version of its card
// (versions.next), filling in Rapt, Version, Created and Prev. With a
// current version, id must be one of its owners, and the new version is an
// update, current at once. Without (none yet, or stopped), it is a claim:
// c's owners must include id, and it is pending until an admin approves it.
// id must be a member, or, for a claim, have no approved people card yet
// and id's key on a pending one: the claim then waits for an admin to approve them (see
// the walk). Every owner it adds to the baseline but id must be a member,
// as a guard against typos; owners already there need not be. It
// publishes nothing, and returns "", if the current version, or id's latest
// pending or waiting claim, already says what c says.
func (r *Registry) ProposeProject(ctx context.Context, id identity.Identity, c ProjectCard, created time.Time) (string, error) {
	if !c.fieldsOK() {
		return "", errors.New("the card's slug, description, owners, allow or remote is not valid")
	}
	notMember := fmt.Errorf("%s is not a member of this hub (with this key): an admin approves members with 'rapt team approve'", id.Handle)
	waiting := false // id's key is on a pending people card of theirs, not approved yet
	if k, ok, err := r.Member(id.Handle); err != nil {
		return "", err
	} else if ok && k != id.PublicKey() {
		return "", notMember
	} else if !ok {
		p, err := r.Person(id.Handle)
		if err != nil {
			return "", err
		}
		if !slices.ContainsFunc(p.Pending(), func(v *Version) bool { return v.Key == id.PublicKey() }) {
			return "", notMember
		}
		waiting = true
	}
	dir := "projects/" + c.Slug
	defer func() { r.pmu.Lock(); delete(r.projects, c.Slug); r.pmu.Unlock() }()
	return propose(r, ctx, dir, func() (versions[ProjectCard], bool, error) {
		p, err := r.loadProject(c.Slug, 0)
		cur := p.Current
		if err == nil && cur != nil && waiting {
			err = notMember // an update counts only by a member's key
		} else if err == nil && cur != nil && !slices.Contains(cur.Card.Owners, id.Handle) {
			err = fmt.Errorf("project %s belongs to %s: only an owner can change its card", c.Slug, strings.Join(cur.Card.Owners, ", "))
		} else if err == nil && cur == nil && !slices.Contains(c.Owners, id.Handle) {
			err = fmt.Errorf("project %s has no current card, so a claim must list you among its owners", c.Slug)
		}
		for _, o := range c.Owners { // a guard against typos: owners it adds must be members
			if base := p.Baseline(); err == nil && o != id.Handle && (base == nil || !slices.Contains(base.Card.Owners, o)) {
				if _, ok, merr := r.Member(o); merr != nil || !ok {
					err = cmp.Or(merr, fmt.Errorf("%s is not a member of this hub: only members can be added as owners", o))
				}
			}
		}
		var last *ProjectVersion // id's latest pending or waiting claim
		for _, v := range p.Versions {
			if (v.Status == Pending || v.Status == Waiting) && v.N > p.Settled && v.Author == id.Handle && v.Key == id.PublicKey() {
				last = v
			}
		}
		return p.versions, cur != nil && sameCard(cur.Card, c) || last != nil && sameCard(last.Card, c), err
	}, func(n int, prev []byte) (map[string][]byte, error) {
		c.Rapt, c.Version, c.Created, c.Prev = 1, n, created, nil
		if n > 1 {
			h := sum(prev)
			c.Prev = &h
		}
		b := hub.EncodeJSON(c)
		files := map[string][]byte{vpath(dir, n): b}
		return files, sign(id, r.hub, vpath(dir, n), identity.Author, b, files)
	})
}

// sameCard reports whether a and b say the same: description, owners,
// allow and remote.
func sameCard(a, b ProjectCard) bool {
	return a.Description == b.Description && a.Remote == b.Remote && slices.Equal(a.Owners, b.Owners) &&
		(a.Allow == nil) == (b.Allow == nil) && slices.Equal(a.Allow, b.Allow)
}

// CountersignProject returns admin's countersignature of p's version n,
// which must be pending above its current version, as the file to publish.
func (r *Registry) CountersignProject(admin identity.Identity, p Project, n int) (map[string][]byte, error) {
	return countersign(r, admin, p.Slug, p.versions, n)
}
