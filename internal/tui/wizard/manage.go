package wizard

import (
	"fmt"
	"strings"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/kubilaygulacdi/rapt/internal/identity"
)

// Status is what 'rapt setup' shows once setup is done (the management
// screen): who I am, my hub, my repos, and, for an admin, what waits for
// their approval.
type Status struct {
	Name, Nick, Fingerprint string
	NameWaiting             string // a new name of mine an admin approves next
	Team, Join              string // the hub's name; for an admin, the line teammates join with
	Admin                   bool
	Waiting                 bool   // an admin approves me next
	Joining                 bool   // no card of mine approved yet: a repo I add waits for the admin with me
	Claude                  string // connected, not connected, not installed
	Here                    string // the repo rapt setup runs in, if it is no project of mine
	Repos                   []Repo
	People                  []Person // admin: people card versions waiting
	Projects                []Claim  // admin: project card versions waiting
}

// Repo is a project of mine on this machine: approved, waiting for you
// (an admin's own), waiting for an admin, or not on the hub.
type Repo struct{ Slug, Path, State string }

// Person is a pending version of a people card: a teammate joining, a
// new name, or a new key (Replaces); Own if the key is mine.
type Person struct {
	Handle, Name, Fingerprint string
	Version                   int
	Own, Replaces             bool
}

// Claim is a pending version of a project card; Own if its author's key
// is mine; AuthorWaits if its author is no member yet, so an admin
// approves them first (it is not pending until then).
type Claim struct {
	Slug, Author, Fingerprint, Owners, Allow, Description string
	Version                                               int
	Own, AuthorWaits                                      bool
}

// Action is what the person asked for on the management screen: add a
// repo, change their name, or approve a person or a project.
type Action struct {
	Kind                          string // repo, name, person, project
	Dir, Slug, Description, Allow string
	Name                          string
	Handle, Fingerprint           string // whose; the fingerprint the admin checked
	Version                       int
}

type statusMsg struct {
	st  Status
	err error
}

type actedMsg struct {
	out string
	err error
}

// item is one line of the management screen's list.
type item struct {
	label  string
	action string // repo, name, person, project, quit
	i      int    // People's or Projects' index
}

func (m *Model) loadStatus() tea.Cmd {
	m.busy = "Reading your hub…"
	return func() tea.Msg {
		st, err := m.deps.Status(m.ctx)
		return statusMsg{st, err}
	}
}

func (m *Model) act(what string, a Action) tea.Cmd {
	m.busy, m.note = what, ""
	return func() tea.Msg {
		out, err := m.deps.Act(m.ctx, a)
		return actedMsg{out, err}
	}
}

// items are the management screen's choices, in the order shown: the
// approvals waiting for me (their own frame), then the actions.
func (m *Model) items() []item {
	st := m.status
	var out []item
	for i, p := range st.People {
		l := fmt.Sprintf("Approve %s (%s) joining", p.Handle, p.Name)
		switch {
		case p.Own:
			l = fmt.Sprintf("Approve your new name, %s", p.Name)
		case p.Replaces:
			l = fmt.Sprintf("Approve a new key for %s", p.Handle)
		case p.Version > 1:
			l = fmt.Sprintf("Approve %s's card v%d (%s)", p.Handle, p.Version, p.Name)
		}
		out = append(out, item{label: l, action: "person", i: i})
	}
	for i, c := range st.Projects {
		l := fmt.Sprintf("Approve the project %s, by %s", c.Slug, c.Author)
		switch {
		case c.AuthorWaits:
			l = fmt.Sprintf("The project %s, by %s: approve %s first", c.Slug, c.Author, c.Author)
		case c.Own:
			l = fmt.Sprintf("Approve your project %s", c.Slug)
		}
		out = append(out, item{label: l, action: "project", i: i})
	}
	if !st.Waiting || st.Joining { // a new key of mine waiting can't claim a repo
		out = append(out, item{label: "Add a repo", action: "repo"})
	}
	out = append(out, item{label: "Change your name", action: "name"})
	return append(out, item{label: "Quit", action: "quit"})
}

// approval reports whether it is an approval, shown in the frame of what
// waits for me rather than with the actions.
func (it item) approval() bool { return it.action == "person" || it.action == "project" }

// manageKey handles a key on the management screens.
func (m *Model) manageKey(key string) tea.Cmd {
	switch m.phase {
	case "":
		its := m.items()
		if key == "c" && m.status.Join != "" {
			return m.copy(m.status.Join, "the join line")
		}
		if key == "q" || key == "esc" {
			m.quit = true
			return tea.Quit
		}
		return m.list(key, len(its), func(i int) tea.Cmd {
			it := its[i]
			m.pick, m.note = it, ""
			switch it.action {
			case "quit":
				m.quit = true
				return tea.Quit
			case "repo":
				m.phase, m.on = "repo", 0
				m.field = []*input{
					{label: "Folder", value: m.status.Here, hint: "a git repo, such as ~/code/core-api"},
					{label: "Project name", hint: "the folder's name"},
					{label: "Description", hint: "one line on what it is"},
					{label: "Who may ask", value: "team", hint: "team, or nicks as ada,bora"},
				}
			case "name":
				m.phase, m.on = "name", 0
				m.field = []*input{{label: "Your name", value: m.status.Name}}
			case "project":
				if c := m.status.Projects[it.i]; c.AuthorWaits {
					m.note = "Approve " + c.Author + " first: then " + c.Slug + " waits for your approval here."
					return nil
				}
				fallthrough
			case "person":
				m.phase, m.on = "approve", 0
				m.field = []*input{{label: "Fingerprint"}}
				if m.own() {
					m.field = nil
				}
			}
			return nil
		})
	case "repo":
		if key == "esc" {
			m.back()
			return nil
		}
		return m.fields(key, func() tea.Cmd {
			v := func(i int) string { return strings.TrimSpace(m.field[i].value) }
			if v(0) == "" {
				m.on, m.note = 0, "Give the repo's folder first."
				return nil
			}
			return m.act("Registering the repo…", Action{Kind: "repo", Dir: v(0), Slug: v(1), Description: v(2), Allow: v(3)})
		})
	case "name":
		switch key {
		case "esc":
			m.back()
		case "enter":
			n := strings.Join(strings.Fields(m.field[0].value), " ")
			if n == "" {
				m.note = "Type your name first."
				return nil
			}
			return m.act("Changing your name…", Action{Kind: "name", Name: n})
		}
	case "approve":
		switch key {
		case "esc":
			m.back()
		case "enter":
			return m.approve()
		}
	}
	return nil
}

// back is the management screen again, the focus on the choice picked if
// it is still there (an approval done is gone), else on the first.
func (m *Model) back() {
	m.phase, m.field, m.note, m.on = "", nil, "", 0
	for i, it := range m.items() {
		if it.action == m.pick.action && it.i == m.pick.i && !it.approval() {
			m.on = i
		}
	}
}

// own reports whether the version picked to approve is mine: nothing to
// check.
func (m *Model) own() bool {
	switch m.pick.action {
	case "person":
		p := m.status.People[m.pick.i]
		return p.Own && !p.Replaces
	case "project":
		return m.status.Projects[m.pick.i].Own
	}
	return false
}

// approve approves the version picked once the admin typed its
// fingerprint, as its owner told them: at least its last
// identity.TypedMin characters, as 'rapt team approve' takes it typed, or
// all of it for a new key.
func (m *Model) approve() tea.Cmd {
	var who, fp, what string
	a := Action{Kind: m.pick.action}
	switch m.pick.action {
	case "person":
		p := m.status.People[m.pick.i]
		who, fp, what = p.Handle, p.Fingerprint, "Approving "+p.Handle+"…"
		a.Handle, a.Version = p.Handle, p.Version
	default:
		c := m.status.Projects[m.pick.i]
		who, fp, what = c.Author, c.Fingerprint, "Approving the project "+c.Slug+"…"
		a.Slug, a.Version = c.Slug, c.Version
	}
	a.Fingerprint = fp
	if !m.own() {
		typed := strings.TrimSpace(m.field[0].value)
		whole := m.pick.action == "person" && m.status.People[m.pick.i].Replaces
		switch {
		case whole && typed != fp:
			m.note = "Type " + who + "'s whole fingerprint, as they tell you."
			return nil
		case len(typed) < identity.TypedMin:
			m.note = fmt.Sprintf("Type at least the last %d characters of %s's fingerprint, as they tell you.", identity.TypedMin, who)
			return nil
		case !strings.HasSuffix(fp, typed):
			m.note = "That is not " + who + "'s fingerprint: check it with them in person or on a call."
			return nil
		}
	}
	return m.act(what, a)
}

// manageFrames is the management screen shown now: what is set up, in
// frames, and its actions; or the action picked, in its own frame.
func (m *Model) manageFrames() string {
	st, w := m.status, m.frameW()
	head := []string{bold.Styled("rapt setup") + faint.Styled(" · Your rapt")}
	if m.notice != "" {
		head = append(head, accent.Render(m.notice))
	}
	switch m.phase {
	case "repo":
		b := []string{bold.Styled("Add a repo"), "rapt publishes a project card to your hub: its name, your description and the repo's origin URL, without credentials.", ""}
		for i, f := range m.field {
			b = append(b, m.fieldLine(i, f, 12))
		}
		return m.layout(append(head, box("Add a repo", b, w, 0)...), m.manageKeys())
	case "name":
		next := "An admin approves your new name before teammates see it."
		if st.Admin {
			next = "As the hub's admin, you approve it here too."
		}
		b := []string{bold.Styled("Change your name"), next, "", m.fieldLine(0, m.field[0], 9)}
		return m.layout(append(head, box("Change your name", b, w, 0)...), m.manageKeys())
	case "approve":
		return m.layout(append(head, box("Approve", m.approveBody(), w, 0)...), m.manageKeys())
	}
	name := st.Name + " · nick " + st.Nick
	if st.NameWaiting != "" {
		name += " (" + st.NameWaiting + " waits for an admin)"
	}
	rows := append(head, box("You", []string{
		fmt.Sprintf("%-12s %s", "Name", name),
		fmt.Sprintf("%-12s %s", "Fingerprint", st.Fingerprint),
		fmt.Sprintf("%-12s %s", "Claude Code", st.Claude),
	}, w, 0)...)
	h := hubName(st.Team)
	switch {
	case st.Admin:
		h += ", you are its admin"
	case st.Waiting:
		h += ", an admin approves you next"
	}
	hub := []string{h}
	if st.Join != "" {
		hub = append(hub, "", "Teammates join with this line; send it to them:", whole(st.Join))
	}
	rows = append(rows, box("Hub", hub, w, 0)...)
	rows = append(rows, box("Your repos", m.repoTable(), w, 0)...)
	var waits, acts []string
	for i, it := range m.items() {
		if it.approval() {
			waits = append(waits, m.item(i, it.label))
		} else {
			acts = append(acts, m.item(i, it.label))
		}
	}
	if st.Admin || len(waits) > 0 {
		if len(waits) == 0 {
			waits = []string{faint.Styled("Nothing waits for your approval.")}
		}
		rows = append(rows, box("Approvals", waits, w, 0)...)
	}
	acts = append(acts, "", faint.Styled("Your nick and your hub can't change here yet; another hub needs its own rapt home (RAPT_HOME=…)."))
	rows = append(rows, box("What to do", acts, w, 0)...)
	return m.layout(rows, m.manageKeys())
}

// repoTable is my repos, a column each for the project, its state and its
// folder.
func (m *Model) repoTable() []string {
	rs := m.status.Repos
	if len(rs) == 0 {
		return []string{"none yet"}
	}
	ws, wt := len("Project"), len("State")
	for _, r := range rs {
		ws, wt = max(ws, ansi.StringWidth(r.Slug)), max(wt, ansi.StringWidth(r.State))
	}
	out := []string{dim.Render(fmt.Sprintf("%-*s  %-*s  %s", ws, "Project", wt, "State", "Folder"))}
	for _, r := range rs {
		st := r.State
		if st == "approved" {
			st = tick.Render(st)
		}
		out = append(out, fmt.Sprintf("%-*s  %s%s  %s", ws, r.Slug, st, strings.Repeat(" ", wt-ansi.StringWidth(r.State)), r.Path))
	}
	return out
}

func (m *Model) approveBody() []string {
	var b []string
	switch m.pick.action {
	case "person":
		p := m.status.People[m.pick.i]
		switch {
		case p.Own:
			b = append(b, bold.Styled("Approve your new name, "+p.Name+"?"), "It is your own card: nothing to check.")
		case p.Replaces:
			b = append(b, bold.Styled("Approve a new key for "+p.Handle+" ("+p.Name+")?"),
				"This replaces the key "+p.Handle+" has now.",
				askFP(p.Handle, "new fingerprint", "the whole of it"))
		default:
			b = append(b, bold.Styled(fmt.Sprintf("Approve %s (%s)?", p.Handle, p.Name)),
				askFP(p.Handle, "fingerprint", "at least its last 16 characters"))
		}
	default:
		c := m.status.Projects[m.pick.i]
		card := fmt.Sprintf("owners %s, who may ask: %s", c.Owners, c.Allow)
		if c.Description != "" {
			card += fmt.Sprintf(", %q", c.Description)
		}
		if c.Own {
			b = append(b, bold.Styled("Approve your project "+c.Slug+"?"), card, "It is your own: nothing to check.")
			break
		}
		b = append(b, bold.Styled(fmt.Sprintf("Approve the project %s, by %s?", c.Slug, c.Author)), card,
			askFP(c.Author, "fingerprint", "at least its last 16 characters"))
	}
	if len(m.field) > 0 {
		b = append(b, "", m.fieldLine(0, m.field[0], 0))
	}
	return b
}

// askFP asks the admin for who's fingerprint, what, as who tells it: the
// screen never shows the one on the hub, which anyone who can write there
// could have put, so the admin can only have it from who.
func askFP(who, what, how string) string {
	return "Ask " + who + " for their " + what + " (rapt shows it on their screen), in person or on a call, and type it here: " + how + "."
}

// summary is who I am, my hub and my repos: the top of the management
// screen, and what stays in the terminal once it quits.
func (m *Model) summary() []string {
	st := m.status
	b := []string{bold.Styled("rapt is set up."), ""}
	add := func(l ...string) { b = append(b, l...) }
	row := func(k, v string) { add(fmt.Sprintf("  %-12s %s", k, v)) }
	name := st.Name + " · nick " + st.Nick
	if st.NameWaiting != "" {
		name += " (" + st.NameWaiting + " waits for an admin)"
	}
	row("You", name)
	row("Fingerprint", st.Fingerprint)
	h := hubName(st.Team)
	switch {
	case st.Admin:
		h += ", you are its admin"
	case st.Waiting:
		h += ", an admin approves you next"
	}
	row("Hub", h)
	row("Claude Code", st.Claude)
	if st.Join != "" {
		add("", "Teammates join with this line; send it to them:", whole(st.Join))
	}
	add("", bold.Styled("Your repos"))
	if len(st.Repos) == 0 {
		add("  none yet")
	}
	w := 0
	for _, r := range st.Repos {
		w = max(w, len(r.Slug))
	}
	for _, r := range st.Repos {
		add(fmt.Sprintf("  %-*s  %-20s %s", w, r.Slug, r.State, r.Path))
	}
	return b
}

// manageKeys is the key line of the management screen shown now.
func (m *Model) manageKeys() string {
	switch m.phase {
	case "repo":
		return "↑↓ field · " + m.enterKey("register") + " · esc back"
	case "name":
		return "enter change · esc back"
	case "approve":
		return "enter approve · esc back"
	}
	k := "↑↓ choose · enter select"
	if m.status.Join != "" {
		k += " · c copy the join line"
	}
	return k + " · q quit"
}
