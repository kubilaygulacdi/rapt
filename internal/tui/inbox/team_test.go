package inbox

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/kubilaygulacdi/rapt/internal/registry"
)

// people is a hub's people for newTeam: ada (me, an admin) owns
// checkout-web, bora core-api and billing; cem and dan wait for an admin,
// cem with payments, registered meanwhile; eve has no card that counts.
func people() ([]registry.Person, []registry.Project) {
	approved := func(handle, name string) registry.Person {
		p := registry.Person{Handle: handle}
		p.Current = &registry.Version{N: 1, Status: registry.Approved, Card: registry.Card{Handle: handle, Name: name}}
		p.Versions, p.Settled = []*registry.Version{p.Current}, 1
		return p
	}
	waiting := func(handle, name string) registry.Person {
		p := registry.Person{Handle: handle}
		p.Versions = []*registry.Version{{N: 1, Status: registry.Pending, Card: registry.Card{Handle: handle, Name: name}}}
		return p
	}
	project := func(slug string, owners ...string) registry.Project {
		p := registry.Project{Slug: slug}
		p.Current = &registry.ProjectVersion{N: 1, Status: registry.Approved, Card: registry.ProjectCard{Slug: slug, Owners: owners}}
		return p
	}
	claimed := registry.Project{Slug: "payments"} // cem registered it while waiting
	claimed.Versions = []*registry.ProjectVersion{{N: 1, Status: registry.Waiting, Author: "cem", Card: registry.ProjectCard{Slug: "payments", Owners: []string{"cem"}}}}
	eve := registry.Person{Handle: "eve"}
	eve.Versions = []*registry.Version{{N: 1, Status: registry.Invalid}}
	return []registry.Person{
		approved("ada", "Ada Yılmaz"), approved("bora", "Bora Demir"), waiting("cem", "Cem Kaya"),
		waiting("dan", "Dan Ek"), eve, approved("zed", "ali Zed"),
	}, []registry.Project{
		project("billing", "bora"), project("checkout-web", "ada"), project("core-api", "bora"),
		claimed, {Slug: "stopped"},
	}
}

// TestNewTeam: me first, then the approved by name, then those waiting
// for an admin; each with their projects, "you", or "waiting", which an
// admin reads as "waiting for you", with the projects that wait with them. Only the approved count as members; a
// person with no card that counts is left out.
func TestNewTeam(t *testing.T) {
	ps, prs := people()
	isAdmin := func(h string) bool { return h == "ada" }
	for _, c := range []struct {
		me    string
		admin bool
		want  []string
	}{
		{"ada", true, []string{"Ada Yılmaz · you · admin", "ali Zed", "Bora Demir · billing, core-api", "Cem Kaya · waiting for you · payments", "Dan Ek · waiting for you"}},
		{"bora", false, []string{"Bora Demir · you", "Ada Yılmaz · checkout-web · admin", "ali Zed", "Cem Kaya · waiting · payments", "Dan Ek · waiting"}},
		{"cem", false, []string{"Cem Kaya · you", "Ada Yılmaz · checkout-web · admin", "ali Zed", "Bora Demir · billing, core-api", "Dan Ek · waiting"}},
	} {
		tm := newTeam("team-hub", ps, 0, prs, c.me, c.admin, isAdmin)
		var got []string
		for _, x := range tm.mates {
			got = append(got, ansi.Strip(mateText(x, 80)))
		}
		if tm.hub != "team-hub" || tm.members != 3 || !slices.Equal(got, c.want) {
			t.Errorf("as %s: %q (%d) %q, want team-hub (3) %q", c.me, tm.hub, tm.members, got, c.want)
		}
		if w := tm.mates[0]; !w.me || w.waiting != (c.me == "cem") {
			t.Errorf("as %s: first row %+v, want me, waiting only for cem", c.me, w)
		}
	}
}

// TestTeamView: below the Outbox, a blank line, then "TEAM · <hub>
// (<members>)" and a person per row in a tree, those waiting faint; in the
// workspace's 30-column sidebar a person's projects are cut first. Its
// rows are never selected, by keys or by a click.
func TestTeamView(t *testing.T) {
	ps, prs := people()
	for _, c := range []struct {
		w    int
		want []string
	}{
		{120, []string{
			"",
			"TEAM · team-hub (3)",
			" ├ Ada Yılmaz · you · admin",
			" ├ ali Zed",
			" ├ Bora Demir · billing, core-api",
			" ├ Cem Kaya · waiting for you · payments",
			" └ Dan Ek · waiting for you",
		}},
		{30, []string{
			"",
			"TEAM · team-hub (3)",
			" ├ Ada Yılmaz · you · admin",
			" ├ ali Zed",
			" ├ Bora Demir · billing, cor…",
			" ├ Cem Kaya · waiting for you",
			" └ Dan Ek · waiting for you",
		}},
	} {
		m := sidebar()
		m.snap.secs[0] = nil // 10 lines of threads: NEEDS YOU's 3, WAITING's 1
		m.snap.team = newTeam("team-hub", ps, 0, prs, "ada", true, func(h string) bool { return h == "ada" })
		m.SetSize(c.w, 24)
		m.cur = 5 // Taxes, the last row I can select
		lines := strings.Split(m.View().Content, "\n")
		for i, w := range c.want {
			row, _, _ := strings.Cut(lines[10+i], "│")
			if got := strings.TrimRight(ansi.Strip(row), " "); got != w {
				t.Errorf("at %d, line %d = %q, want %q", c.w, 10+i, got, w)
			}
		}
		if !strings.HasPrefix(lines[15], faint.String()) || strings.HasPrefix(lines[14], faint.String()) {
			t.Errorf("at %d, want Cem's row faint and Bora's not:\n%q\n%q", c.w, lines[14], lines[15])
		}
		m.move(1)
		m.Update(tea.MouseClickMsg{X: 3, Y: 13, Button: tea.MouseLeft})
		m.Update(tea.KeyPressMsg{Code: tea.KeyDown})
		if th, _ := m.Selected(); m.cur != 5 || th != "T-8" || m.thread {
			t.Errorf("at %d, selected row %d (%s), thread open %v; want 5 (T-8), closed", c.w, m.cur, th, m.thread)
		}
	}

	// No hub read: no section.
	m := sidebar()
	m.SetSize(120, 24)
	if v := ansi.Strip(m.View().Content); strings.Contains(v, "TEAM") {
		t.Errorf("a TEAM section with no hub read:\n%s", v)
	}
}

// TestMateText: a person's row where it has no room: what follows the
// name is cut first, to two columns, then left out, then the name is cut;
// an admin's marker shows only whole. Names are counted in columns, wide
// letters too.
func TestMateText(t *testing.T) {
	bora := mate{name: "Bora Demir", what: "billing, core-api"}
	ada := mate{name: "Ada Yılmaz", what: "you", me: true, admin: true}
	wide := mate{name: "李小龍", what: "waiting", waiting: true}
	for _, c := range []struct {
		x    mate
		w    int
		want string
	}{
		{bora, 40, "Bora Demir · billing, core-api"},
		{bora, 25, "Bora Demir · billing, co…"},
		{bora, 15, "Bora Demir · b…"},
		{bora, 14, "Bora Demir"},
		{bora, 8, "Bora De…"},
		{bora, 0, ""},
		{ada, 30, "Ada Yılmaz · you · admin"},
		{ada, 23, "Ada Yılmaz · you"},
		{ada, 15, "Ada Yılmaz · y…"},
		{ada, 12, "Ada Yılmaz"},
		{wide, 20, "李小龍 · waiting"},
		{wide, 12, "李小龍 · wa…"},
		{wide, 9, "李小龍"},
		{wide, 5, "李小…"},
		{mate{more: 12}, 20, "+12 more"},
		{mate{name: "Dan Ek"}, 20, "Dan Ek"},
	} {
		if got := mateText(c.x, c.w); ansi.Strip(got) != c.want || ansi.StringWidth(got) > c.w {
			t.Errorf("%s at %d = %q, want %q", c.x.name, c.w, got, c.want)
		}
	}
	for _, c := range []struct {
		w    int
		want string
	}{
		{30, "TEAM · team-hub (3)"},
		{17, "TEAM · team-… (3)"},
		{13, "TEAM · t… (3)"},
		{12, "TEAM (3)"},
		{6, "TEAM"},
		{3, "TE…"},
	} {
		if got := ansi.Strip(teamLine(row{kind: 'T', label: "team-hub", seq: 3}, c.w)); got != c.want {
			t.Errorf("heading at %d = %q, want %q", c.w, got, c.want)
		}
	}
}

// TestTeamMany: with more people than the sidebar has room for, those
// that fit, then "+N more", counting those the registry did not list.
func TestTeamMany(t *testing.T) {
	var ps []registry.Person
	for i := range 30 {
		p := registry.Person{Handle: fmt.Sprintf("p%02d", i)}
		p.Current = &registry.Version{N: 1, Status: registry.Approved, Card: registry.Card{Name: fmt.Sprintf("Person %02d", i)}}
		ps = append(ps, p)
	}
	m := sidebar()
	m.snap.secs[0] = nil
	m.snap.team = newTeam("team-hub", ps, 5, nil, "p00", false, func(string) bool { return false })
	m.SetSize(60, 18) // 17 lines: 10 of threads, the blank line, the heading, 5 left
	lines := strings.Split(ansi.Strip(m.View().Content), "\n")
	want := []string{"TEAM · team-hub (30)", " ├ Person 00 · you", " ├ Person 01", " ├ Person 02", " ├ Person 03", " └ +31 more"}
	for i, w := range want {
		row, _, _ := strings.Cut(lines[11+i], "│")
		if got := strings.TrimRight(row, " "); got != w {
			t.Errorf("line %d = %q, want %q", 11+i, got, w)
		}
	}
	// Room for all: every person, then the 5 not listed; no room for
	// one: the heading and "+N more" for all.
	for h, want := range map[int][]string{60: {" ├ Person 29", " └ +5 more"}, 14: {"TEAM · team-hub (30)", " └ +35 more"}} {
		m.SetSize(60, h)
		lines := strings.Split(ansi.Strip(m.View().Content), "\n")
		var rows []string
		for _, l := range lines {
			row, _, _ := strings.Cut(l, "│")
			rows = append(rows, strings.TrimRight(row, " "))
		}
		if i := slices.Index(rows, want[0]); i < 0 || rows[i+1] != want[1] || slices.ContainsFunc(rows[i+2:], func(r string) bool { return strings.HasPrefix(r, " ") }) {
			t.Errorf("at height %d, want %q after %q:\n%s", h, want[1], want[0], strings.Join(rows, "\n"))
		}
	}
}

// TestTeamHostile: names and the hub's name are other people's text: on
// one line, their control characters shown, never sent to the terminal.
func TestTeamHostile(t *testing.T) {
	p := registry.Person{Handle: "mal"}
	p.Versions = []*registry.Version{{N: 1, Status: registry.Pending, Card: registry.Card{Name: "Mal\x1b[2J\nlory\x07"}}}
	tm := newTeam("hub\x1b]0;x\x07", []registry.Person{p}, 0, nil, "ada", true, func(string) bool { return false })
	m := sidebar()
	m.snap.team = tm
	m.SetSize(120, 24)
	v := m.View().Content
	if strings.Contains(v, "\x1b[2J") || strings.Contains(v, "\x07") || strings.Contains(v, "\x1b]0") {
		t.Errorf("a control character reached the terminal: %q", v)
	}
	if s := ansi.Strip(v); !strings.Contains(s, "TEAM · hub<U+001B>]0;x<U+0007> (0)") || !strings.Contains(s, " └ Mal<U+001B>[2J lory<U+0007> · waiting") {
		t.Errorf("the hostile names:\n%s", s)
	}
}
