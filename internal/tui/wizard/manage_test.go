package wizard

import (
	"context"
	"reflect"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/kubilaygulacdi/rapt/internal/setup"
)

// managed is the management screen over st; acts records what it did.
func managed(t *testing.T, st Status, first *setup.Step) (*Model, *[]Action) {
	t.Helper()
	var acts []Action
	f := &fake{}
	if first != nil {
		f.steps = []*setup.Step{first}
	}
	d := f.deps()
	d.Status = func(context.Context) (Status, error) { return st, nil }
	d.Act = func(_ context.Context, a Action) (string, error) {
		acts = append(acts, a)
		return "rapt: did it.", nil
	}
	m := New(context.Background(), d)
	drive(m, tea.WindowSizeMsg{Width: 200, Height: 40})
	drive(m, m.Init()())
	return m, &acts
}

var admin = Status{
	Name: "Ada Yılmaz", Nick: "ada", Fingerprint: "SHA256:mine", Team: "team", Admin: true, Claude: "connected",
	Join:  "rapt hub join --admin-fingerprint SHA256:mine https://example.com/hub.git",
	Here:  "/src/core-api",
	Repos: []Repo{{Slug: "checkout-web", Path: "~/src/checkout-web", State: "approved"}},
	People: []Person{
		{Handle: "bora", Name: "Bora Çelik", Fingerprint: "SHA256:bora0123456789abcdefghij", Version: 1},
		{Handle: "cem", Name: "Cem", Fingerprint: "SHA256:cemnewkey99999999", Version: 3, Replaces: true},
		{Handle: "ada", Name: "Ada Byron", Fingerprint: "SHA256:mine", Version: 2, Own: true},
	},
	Projects: []Claim{
		{Slug: "core-api", Author: "bora", Fingerprint: "SHA256:bora0123456789abcdefghij", Owners: "bora", Allow: "team", Version: 1},
		{Slug: "shop", Author: "ada", Fingerprint: "SHA256:mine", Owners: "ada", Allow: "team", Version: 1, Own: true},
	},
}

// joiner is an admin's screen with a teammate who joined and registered
// their repo in the same run: both wait for the admin, the person first.
var joiner = Status{
	Name: "Ada Yılmaz", Nick: "ada", Fingerprint: "SHA256:mine", Team: "team", Admin: true, Claude: "connected",
	People:   []Person{{Handle: "bora", Name: "Bora Çelik", Fingerprint: "SHA256:bora0123456789abcdefghij", Version: 1}},
	Projects: []Claim{{Slug: "core-api", Author: "bora", Fingerprint: "SHA256:bora0123456789abcdefghij", Owners: "bora", Allow: "team", Version: 1, AuthorWaits: true}},
}

// TestManage: setup run again shows what is set up and its actions; each
// action runs with what the person typed, and an approval only once the
// admin typed the fingerprint the teammate told them.
func TestManage(t *testing.T) {
	for _, c := range []struct {
		name  string
		st    Status
		first *setup.Step
		keys  []string
		shows []string
		not   []string
		acts  []Action
	}{{
		name: "the screen",
		st:   admin,
		shows: []string{"rapt setup · Your rapt", "You ─", "Name Ada Yılmaz · nick ada", "Fingerprint SHA256:mine", `Hub ─ the hub "team", you are its admin`,
			"Teammates join with this line; send it to them:\nrapt hub join", "Your repos ─ Project State Folder checkout-web approved ~/src/checkout-web",
			"Approvals ─ ❯ Approve bora (Bora Çelik) joining", "  Approve a new key for cem", "  Approve your new name, Ada Byron",
			"  Approve the project core-api, by bora", "  Approve your project shop",
			"What to do ─   Add a repo", "  Change your name", "  Quit",
			"Your nick and your hub can't change here yet", "c copy the join line · q quit"},
	}, {
		name:  "an admin with nothing waiting still has the approvals frame",
		st:    Status{Name: "Ada", Nick: "ada", Team: "team", Admin: true, Claude: "connected"},
		shows: []string{"Approvals ─ Nothing waits for your approval.", "What to do ─ ❯ Add a repo"},
	}, {
		name:  "a re-run in a repo that is no project yet opens it, not the repo step",
		st:    Status{Name: "Bora", Nick: "bora", Team: "team", Claude: "connected", Here: "/src/core-api"},
		first: step("project", map[string]string{"slug": "core-api"}),
		shows: []string{"Your repos ─ none yet", "❯ Add a repo"},
		not:   []string{"Approve", "Teammates join", "Approvals"},
	}, {
		name:  "waiting for the admin: a repo to add all the same",
		st:    Status{Name: "Bora", Nick: "bora", Team: "team", Waiting: true, Joining: true, NameWaiting: "Bora Ç.", Here: "/src/billing"},
		shows: []string{`the hub "team", an admin approves you next`, "Bora · nick bora (Bora Ç. waits for an admin)", "❯ Add a repo", "  Change your name"},
		not:   []string{"Approvals"},
	}, {
		name: "waiting for the admin: adding a repo",
		st:   Status{Name: "Bora", Nick: "bora", Team: "team", Waiting: true, Joining: true, Here: "/src/billing"},
		keys: []string{"enter", "enter", "enter", "enter", "enter"},
		acts: []Action{{Kind: "repo", Dir: "/src/billing", Allow: "team"}},
	}, {
		name: "waiting for the admin: my repo waits too",
		st: Status{Name: "Bora", Nick: "bora", Team: "team", Waiting: true, Joining: true,
			Repos: []Repo{{Slug: "core-api", Path: "~/src/core-api", State: "waiting for an admin"}}},
		shows: []string{"Your repos ─ Project State Folder core-api waiting for an admin ~/src/core-api"},
	}, {
		name:  "an admin: a project whose author waits, shown with who comes first",
		st:    joiner,
		shows: []string{"Approvals ─ ❯ Approve bora (Bora Çelik) joining", "  The project core-api, by bora: approve bora first"},
	}, {
		name:  "an admin: picking that project says to approve its author first",
		st:    joiner,
		keys:  []string{"down", "enter"},
		shows: []string{"Approve bora first: then core-api waits for your approval here.", "❯ The project core-api, by bora: approve bora first"},
		not:   []string{"❯ Fingerprint"},
	}, {
		name:  "add a repo: this one by default",
		st:    admin,
		keys:  []string{"up", "up", "up", "enter"},
		shows: []string{"Add a repo", "❯ Folder       /src/core-api█", "  Project name the folder's name", "  Who may ask  team", "↑↓ field · enter next · esc back"},
	}, {
		name:  "add a repo",
		st:    admin,
		keys:  []string{"up", "up", "up", "enter", "tab", "api", "tab", "The core API", "tab", "enter"},
		acts:  []Action{{Kind: "repo", Dir: "/src/core-api", Slug: "api", Description: "The core API", Allow: "team"}},
		shows: []string{"Did it."},
	}, {
		name:  "add a repo: enter walks the fields, registers on the last",
		st:    admin,
		keys:  []string{"up", "up", "up", "enter", "enter", "api", "enter", "The core API", "enter"},
		shows: []string{"❯ Who may ask  team█", "↑↓ field · enter register · esc back"},
	}, {
		name: "add a repo: enter on the last field registers",
		st:   admin,
		keys: []string{"up", "up", "up", "enter", "enter", "api", "enter", "The core API", "enter", "enter"},
		acts: []Action{{Kind: "repo", Dir: "/src/core-api", Slug: "api", Description: "The core API", Allow: "team"}},
	}, {
		name:  "add a repo: no folder, back to it",
		st:    admin,
		keys:  []string{"up", "up", "up", "enter", "ctrl+u", "enter", "enter", "enter", "enter"},
		shows: []string{"Give the repo's folder first.", "❯ Folder"},
	}, {
		name:  "add a repo: esc back",
		st:    admin,
		keys:  []string{"up", "up", "up", "enter", "esc"},
		shows: []string{"❯ Add a repo"},
	}, {
		name: "change my name",
		st:   admin,
		keys: []string{"up", "up", "enter", "ctrl+u", "Ada  Byron", "enter"},
		acts: []Action{{Kind: "name", Name: "Ada Byron"}},
	}, {
		name:  "change my name: a member's waits for an admin",
		st:    Status{Name: "Bora", Nick: "bora", Team: "team"},
		keys:  []string{"down", "enter"},
		shows: []string{"An admin approves your new name before teammates see it.", "❯ Your name Bora█"},
	}, {
		name:  "approve a teammate: the check",
		st:    admin,
		keys:  []string{"enter"},
		shows: []string{"Approve bora (Bora Çelik)?", "Ask bora for their fingerprint (rapt shows it on their screen), in person or on a call, and type it here: at least its last 16 characters.", "❯ Fingerprint", "enter approve · esc back"},
		not:   []string{"SHA256:", "on the hub"},
	}, {
		name:  "a new key: asked for, never shown",
		st:    admin,
		keys:  []string{"down", "enter"},
		shows: []string{"Approve a new key for cem (Cem)?", "This replaces the key cem has now.", "Ask cem for their new fingerprint (rapt shows it on their screen), in person or on a call, and type it here: the whole of it."},
		not:   []string{"SHA256:", "on the hub"},
	}, {
		name:  "a teammate's project: the fingerprint asked for, never shown",
		st:    admin,
		keys:  []string{"down", "down", "down", "enter"},
		shows: []string{"Approve the project core-api, by bora?", "Ask bora for their fingerprint (rapt shows it on their screen), in person or on a call, and type it here: at least its last 16 characters."},
		not:   []string{"SHA256:", "on the hub"},
	}, {
		name:  "a member whose new key waits: no repo to add",
		st:    Status{Name: "Bora", Nick: "bora", Team: "team", Waiting: true},
		shows: []string{`the hub "team", an admin approves you next`, "❯ Change your name"},
		not:   []string{"Add a repo"},
	}, {
		name:  "approve a teammate: no fingerprint, no approval",
		st:    admin,
		keys:  []string{"enter", "enter"},
		shows: []string{"Type at least the last 16 characters of bora's fingerprint, as they tell you."},
	}, {
		name:  "approve a teammate: a wrong one",
		st:    admin,
		keys:  []string{"enter", "9999999999999999", "enter"},
		shows: []string{"That is not bora's fingerprint: check it with them in person or on a call."},
	}, {
		name:  "approve a teammate: 15 characters are too few",
		st:    admin,
		keys:  []string{"enter", "56789abcdefghij", "enter"},
		shows: []string{"Type at least the last 16 characters of bora's fingerprint"},
	}, {
		name: "approve a teammate: the last 16 characters",
		st:   admin,
		keys: []string{"enter", "456789abcdefghij", "enter"},
		acts: []Action{{Kind: "person", Handle: "bora", Fingerprint: "SHA256:bora0123456789abcdefghij", Version: 1}},
	}, {
		name:  "a new key: the whole fingerprint",
		st:    admin,
		keys:  []string{"down", "enter", "99999999", "enter"},
		shows: []string{"This replaces the key cem has now.", "Type cem's whole fingerprint, as they tell you."},
	}, {
		name: "a new key, the whole fingerprint typed",
		st:   admin,
		keys: []string{"down", "enter", "SHA256:cemnewkey99999999", "enter"},
		acts: []Action{{Kind: "person", Handle: "cem", Fingerprint: "SHA256:cemnewkey99999999", Version: 3}},
	}, {
		name:  "my own new name: nothing to check",
		st:    admin,
		keys:  []string{"down", "down", "enter"},
		shows: []string{"Approve your new name, Ada Byron?", "It is your own card: nothing to check."},
		not:   []string{"❯ Fingerprint"},
	}, {
		name: "a teammate's project",
		st:   admin,
		keys: []string{"down", "down", "down", "enter", "SHA256:bora0123456789abcdefghij", "enter"},
		acts: []Action{{Kind: "project", Slug: "core-api", Fingerprint: "SHA256:bora0123456789abcdefghij", Version: 1}},
	}, {
		name: "my own project",
		st:   admin,
		keys: []string{"down", "down", "down", "down", "enter", "enter"},
		acts: []Action{{Kind: "project", Slug: "shop", Fingerprint: "SHA256:mine", Version: 1}},
	}} {
		t.Run(c.name, func(t *testing.T) {
			m, acts := managed(t, c.st, c.first)
			press(m, c.keys...)
			s := screen(m)
			for _, w := range c.shows {
				if !hasWords(s, w) {
					t.Errorf("no %q in:\n%s", w, s)
				}
			}
			for _, w := range c.not {
				if strings.Contains(s, w) {
					t.Errorf("%q in:\n%s", w, s)
				}
			}
			if !reflect.DeepEqual(*acts, c.acts) {
				t.Errorf("acts %+v, want %+v", *acts, c.acts)
			}
		})
	}
}

// TestManageQuit: q quits, and what is set up stays in the terminal.
func TestManageQuit(t *testing.T) {
	m, _ := managed(t, admin, nil)
	press(m, "q")
	if !m.quit || !strings.Contains(m.Final(), "Ada Yılmaz · nick ada") || !strings.Contains(m.Final(), admin.Join) || strings.Contains(m.Final(), "Add a repo") {
		t.Errorf("final %q", m.Final())
	}
}

// TestFirstRunNoManage: a first run goes on to the repo step after the
// hub, never to the management screen.
func TestFirstRunNoManage(t *testing.T) {
	f := &fake{steps: []*setup.Step{step("hub", nil), step("project", map[string]string{"slug": "checkout-web"})}}
	d := f.deps()
	d.Status = func(context.Context) (Status, error) {
		t.Error("the management screen on a first run")
		return Status{}, nil
	}
	m := New(context.Background(), d)
	drive(m, m.Init()())
	press(m, "enter", "~/rapt-hub", "enter")
	if !strings.Contains(screen(m), "● This repo") {
		t.Errorf("after the hub:\n%s", screen(m))
	}
}

// TestManageNotices: what an approval also did shows on the screen, line
// by line.
func TestManageNotices(t *testing.T) {
	f := &fake{}
	d := f.deps()
	d.Status = func(context.Context) (Status, error) { return admin, nil }
	d.Act = func(context.Context, Action) (string, error) {
		return "rapt: approved the project core-api.\nApproving v1 also puts v2 in use, written by bora above it: owners bora, allow team.\n  v2  ! allow: adds team", nil
	}
	m := New(context.Background(), d)
	drive(m, tea.WindowSizeMsg{Width: 200, Height: 40})
	drive(m, m.Init()())
	press(m, "down", "down", "down", "enter", "SHA256:bora0123456789abcdefghij", "enter")
	s := screen(m)
	for _, w := range []string{"Approved the project core-api.\nApproving v1 also puts v2 in use", "  v2  ! allow: adds team"} {
		if !hasWords(s, w) {
			t.Errorf("no %q in:\n%s", w, s)
		}
	}
}

// TestManageFrames: the management screen fits the screen, wide or
// narrow, its repos a table and the join line whole across its lines.
func TestManageFrames(t *testing.T) {
	st := admin
	st.Repos = append(st.Repos, Repo{Slug: "api", Path: "~/src/core-api", State: "waiting for an admin"})
	for _, w := range []int{200, 40} {
		m, _ := managed(t, st, nil)
		drive(m, tea.WindowSizeMsg{Width: w, Height: 80})
		s := screen(m)
		for _, l := range strings.Split(s, "\n") {
			if ansi.StringWidth(l) > min(w, maxW) {
				t.Errorf("width %d: a line too wide: %q", w, l)
			}
		}
		if !strings.Contains(strings.Join(inner(m.Screen()), ""), st.Join) {
			t.Errorf("width %d: the join line is not whole:\n%s", w, s)
		}
		if w == 200 {
			for _, r := range []string{
				"│ Project       State                 Folder",
				"│ api           waiting for an admin  ~/src/core-api",
				"│ checkout-web  approved              ~/src/checkout-web",
			} {
				if !strings.Contains(s, r) {
					t.Errorf("no %q in:\n%s", r, s)
				}
			}
		}
	}
}

// TestManageNotice: the management screen says when a newer rapt is out,
// from Deps.Notice, in the background.
func TestManageNotice(t *testing.T) {
	m, _ := managed(t, admin, nil)
	if s := screen(m); strings.Contains(s, "is out") {
		t.Errorf("a notice with no Deps.Notice:\n%s", s)
	}
	m.deps.Notice = func(context.Context) string { return "rapt v0.1.2 is out: run 'rapt update'" }
	drive(m, m.checkNotice()())
	if s := screen(m); !strings.Contains(s, "rapt setup · Your rapt\nrapt v0.1.2 is out: run 'rapt update'\n") {
		t.Errorf("no notice under the title:\n%s", s)
	}
}
