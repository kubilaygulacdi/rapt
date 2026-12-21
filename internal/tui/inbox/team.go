package inbox

import (
	"cmp"
	"fmt"
	"slices"
	"strings"

	"github.com/charmbracelet/x/ansi"

	"github.com/kubilaygulacdi/rapt/internal/flow"
	"github.com/kubilaygulacdi/rapt/internal/registry"
)

// The TEAM section, below the Outbox and the Invalid group: the hub's name
// as 'rapt hub status' shows it, how many people are approved, and one row
// per person, in a tree: their name, then "you" for me, else the projects
// they own, or, for one waiting for an admin, "waiting" (a faint row), to
// an admin "waiting for you", then the projects they registered meanwhile,
// which wait with them. Display only: its rows are never selected.
// It is read from the hub as the sync left it, with the rest of the
// sidebar; everything in it that someone else wrote is printable.

// team is the TEAM section as one sync read it; hub "": none, as when the
// hub or its people could not be read.
type team struct {
	hub     string // the hub's name
	members int    // the approved people
	mates   []mate // me first, then the approved by name, then the waiting by name
	more    int    // people the registry did not list (registry.MaxListed)
}

// mate is a person's row: their display name, and what follows it, "you",
// their projects, "waiting" or "waiting for you", then, where it fits,
// the projects that wait with them; admin, a pinned admin of
// the hub; me, mine; waiting, not approved yet. A row with more > 0 is no
// person but "+N more": the people not shown.
type mate struct {
	name, what, also   string // also: the projects of one waiting, shown only where they fit whole
	admin, me, waiting bool
	more               int
}

// readTeam reads the TEAM section from what f's hub holds now. It never
// fails the sync: a hub that can't be read gives no section.
func readTeam(f *flow.Flow) team {
	info, err := f.Hub.Info()
	if err != nil {
		return team{}
	}
	people, more, err := f.Reg.People()
	if err != nil {
		return team{}
	}
	projects, _, err := f.Reg.Projects()
	if err != nil {
		return team{}
	}
	key, ok := f.Reg.AdminKey(f.Me.Handle)
	return newTeam(info.Name, people, more, projects, f.Me.Handle, ok && key == f.Me.PublicKey(), f.Reg.IsAdmin)
}

// newTeam is the TEAM section of hub, with its people, more not listed,
// and its projects, as me sees it: admin, me is a pinned admin of the hub,
// with my own key; isAdmin tells the pinned admins' handles.
func newTeam(hub string, people []registry.Person, more int, projects []registry.Project, me string, admin bool, isAdmin func(string) bool) team {
	owns := map[string][]string{}   // by handle, the projects they own, by slug
	claims := map[string][]string{} // by handle, the projects they claimed while waiting, by slug
	for _, p := range projects {
		if p.Current != nil {
			for _, o := range p.Current.Card.Owners {
				owns[o] = append(owns[o], one(p.Slug))
			}
		}
		for _, v := range p.Waiting() {
			if !slices.Contains(claims[v.Author], one(p.Slug)) {
				claims[v.Author] = append(claims[v.Author], one(p.Slug))
			}
		}
	}
	t := team{hub: one(hub), more: more}
	for _, p := range people {
		x := mate{admin: isAdmin(p.Handle)}
		switch pend := p.Pending(); {
		case p.Current != nil:
			t.members++
			x.name, x.what = p.Current.Card.Name, strings.Join(owns[p.Handle], ", ")
		case len(pend) > 0:
			x.name, x.waiting, x.what = pend[len(pend)-1].Card.Name, true, "waiting"
			if admin {
				x.what = "waiting for you"
			}
			x.also = strings.Join(claims[p.Handle], ", ")
		default: // no card that counts
			if p.Handle != me {
				continue
			}
		}
		if x.name = one(cmp.Or(x.name, p.Handle)); p.Handle == me {
			x.me, x.what, x.also = true, "you", ""
		}
		t.mates = append(t.mates, x)
	}
	// Me first, then the approved by name, then the waiting by name.
	rank := func(x mate) int {
		switch {
		case x.me:
			return 0
		case x.waiting:
			return 2
		}
		return 1
	}
	slices.SortStableFunc(t.mates, func(a, b mate) int {
		return cmp.Or(cmp.Compare(rank(a), rank(b)), cmp.Compare(strings.ToLower(a.name), strings.ToLower(b.name)), cmp.Compare(a.name, b.name))
	})
	return t
}

// rows is the TEAM section's rows: a blank line, its heading, and a
// row per person, the last with └, then "+N more" for the people not
// listed. None when there is no section.
func (t team) rows() []row {
	if t.hub == "" {
		return nil
	}
	out := []row{{kind: '-'}, {kind: 'T', label: t.hub, seq: t.members}}
	for _, x := range t.mates {
		out = append(out, row{kind: 'p', label: "├", mate: x})
	}
	if t.more > 0 {
		out = append(out, row{kind: 'p', label: "├", mate: mate{more: t.more}})
	}
	if n := len(out); n > 2 {
		out[n-1].label = "└"
	}
	return out
}

// fitTeam is rows shown down to line end: when the TEAM section's people
// go past it, those that fit but one, then "+N more" for the rest.
func fitTeam(rows []row, end int) []row {
	first := slices.IndexFunc(rows, func(r row) bool { return r.kind == 'p' })
	off := offsets(rows)
	if first < 0 || off[len(rows)] <= end {
		return rows
	}
	end -= off[first] - first // in rows: those above the people take more lines
	shown, hidden := max(end-first-1, 0), 0
	for _, r := range rows[first+shown:] {
		hidden += max(r.more, 1)
	}
	out := slices.Clone(rows[:first+shown])
	return append(out, row{kind: 'p', label: "└", mate: mate{more: hidden}})
}

// teamLine is what a TEAM section row shows, w columns wide: the blank
// line, the heading "TEAM · team-hub (3)", its hub's name cut first, then
// left out, then the count, or a
// person after their tree glyph (mateText), faint while they wait.
func teamLine(r row, w int) string {
	switch r.kind {
	case 'T':
		n := fmt.Sprintf(" (%d)", r.seq)
		if room := w - ansi.StringWidth("TEAM · "+n); room >= 2 {
			return bold.Styled("TEAM · " + fit(r.label, room) + n)
		}
		if ansi.StringWidth("TEAM"+n) <= w {
			return bold.Styled("TEAM" + n)
		}
		return bold.Styled(fit("TEAM", w))
	case 'p':
		l := fit(" "+r.label+" "+mateText(r.mate, max(w-3, 0)), w)
		if r.waiting {
			return faint.Styled(l)
		}
		return l
	}
	return ""
}

// mateText is a person's name and what follows it, at most w columns
// wide: "Bora Demir · core-api, billing", and, for an admin, a faint
// " · admin" where it fits whole. With no room, what follows is cut first,
// down to two columns, then left out, then the name is cut.
func mateText(x mate, w int) string {
	if x.more > 0 {
		return fit(fmt.Sprintf("+%d more", x.more), w)
	}
	join := func(what string) string {
		return strings.Join(slices.DeleteFunc([]string{x.name, what}, func(s string) bool { return s == "" }), " · ")
	}
	if x.also != "" && ansi.StringWidth(join(x.what+" · "+x.also)) <= w {
		x.what += " · " + x.also
	}
	s := join(x.what)
	over := ansi.StringWidth(s) - w
	switch {
	case over <= 0:
		if x.admin && ansi.StringWidth(s+" · admin") <= w {
			return s + faint.Styled(" · admin")
		}
		return s
	case x.what != "" && ansi.StringWidth(x.what)-over >= 2:
		return join(fit(x.what, ansi.StringWidth(x.what)-over))
	}
	return fit(x.name, w)
}
