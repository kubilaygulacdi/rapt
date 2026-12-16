package wizard

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/kubilaygulacdi/rapt/internal/setup"
)

// fake is setup's steps, in order: Next gives the first left, Run runs it
// (records its answers) and moves on, unless errs holds an error for it.
type fake struct {
	steps   []*setup.Step
	done    setup.Done
	ran     []string
	answers []map[string]any
	errs    map[string][]error
	renamed []string
	copied  []string
}

func (f *fake) deps() Deps {
	return Deps{
		Next: func(context.Context) (*setup.Step, setup.Done, error) {
			if len(f.steps) == 0 {
				return nil, f.done, nil
			}
			return f.steps[0], setup.Done{}, nil
		},
		Run: func(_ context.Context, name string, in map[string]any) (string, error) {
			f.ran, f.answers = append(f.ran, name), append(f.answers, in)
			if e := f.errs[name]; len(e) > 0 {
				f.errs[name] = e[1:]
				if errors.Is(e[0], setup.ErrDone) { // done by another session meanwhile
					f.steps = f.steps[1:]
				}
				if e[0] != nil {
					return "", e[0]
				}
			}
			if len(f.steps) == 0 || f.steps[0].Name != name {
				return "", setup.ErrDone
			}
			f.steps = f.steps[1:]
			return "ok", nil
		},
		JoinLine: func(line string) (string, error) {
			if !strings.Contains(line, "--admin-fingerprint SHA256:") {
				return "", errors.New("paste the whole join line your admin sent")
			}
			return "SHA256:admin", nil
		},
		Rename: func(nick string) error { f.renamed = append(f.renamed, nick); return nil },
		Copy:   func(s string) { f.copied = append(f.copied, s) },
	}
}

// drive feeds m msg, and every message its commands make, as Bubble Tea
// would, but for quitting and the clipboard.
func drive(m *Model, msg tea.Msg) {
	_, cmd := m.Update(msg)
	for cmd != nil {
		next := cmd()
		switch next.(type) {
		case nextMsg, ranMsg, renamedMsg, statusMsg, actedMsg:
			_, cmd = m.Update(next)
		default:
			return
		}
	}
}

// press presses each key: a name (enter, tab, down, …) or text typed.
func press(m *Model, keys ...string) {
	for _, k := range keys {
		var msg tea.KeyPressMsg
		switch k {
		case "enter":
			msg = tea.KeyPressMsg{Code: tea.KeyEnter}
		case "tab":
			msg = tea.KeyPressMsg{Code: tea.KeyTab}
		case "shift+tab":
			msg = tea.KeyPressMsg{Code: tea.KeyTab, Mod: tea.ModShift}
		case "down":
			msg = tea.KeyPressMsg{Code: tea.KeyDown}
		case "up":
			msg = tea.KeyPressMsg{Code: tea.KeyUp}
		case "esc":
			msg = tea.KeyPressMsg{Code: tea.KeyEscape}
		case "backspace":
			msg = tea.KeyPressMsg{Code: tea.KeyBackspace}
		case "ctrl+u":
			msg = tea.KeyPressMsg{Code: 'u', Mod: tea.ModCtrl}
		case "ctrl+c":
			msg = tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl}
		default:
			for _, r := range k {
				drive(m, tea.KeyPressMsg{Code: r, Text: string(r)})
			}
			continue
		}
		drive(m, msg)
	}
}

func start(f *fake) *Model {
	m := New(context.Background(), f.deps())
	drive(m, tea.WindowSizeMsg{Width: 200, Height: 40})
	drive(m, m.Init()())
	return m
}

func screen(m *Model) string { return ansi.Strip(m.Screen()) }

// words is s's words: no frame edges, each run of spaces and line ends
// one space, so a check holds wherever a frame wraps a line.
func words(s string) string {
	s = strings.Map(func(r rune) rune {
		if strings.ContainsRune("│╭╮╰╯─", r) {
			return ' '
		}
		return r
	}, ansi.Strip(s))
	return strings.Join(strings.Fields(s), " ")
}

// hasWords reports whether the screen has w's words, in order.
// A step's own frame is checked alone too: beside the step list, its
// lines interleave with the list's.
func hasWords(s, w string) bool {
	return strings.Contains(words(s), words(w)) || strings.Contains(words(strings.Join(inner(s), "\n")), words(w))
}

// inner is each line's text in its last frame, between the edges.
func inner(s string) []string {
	var out []string
	for _, l := range strings.Split(ansi.Strip(s), "\n") {
		if p := strings.Split(l, "│"); len(p) >= 3 {
			t := p[len(p)-2]
			out = append(out, t[1:len(t)-1])
		}
	}
	return out
}

func step(name string, facts map[string]string) *setup.Step {
	return &setup.Step{Name: name, Facts: facts}
}

// TestWizard walks each step's screens with keys: what each shows, and
// the answers it runs its step with.
func TestWizard(t *testing.T) {
	join := "rapt hub join --admin-fingerprint SHA256:admin https://example.com/team/hub.git"
	for _, c := range []struct {
		name  string
		steps []*setup.Step
		errs  map[string][]error
		keys  []string
		shows []string // on the last screen
		ran   []string
		in    map[string]any // the last step's answers
	}{{
		name:  "connect",
		steps: []*setup.Step{step("connect", map[string]string{"sandbox": "yes"})},
		keys:  nil,
		shows: []string{"● Claude Code", "Claude Code ─", "Connect rapt to Claude Code?", "rules that keep the agent's file tools out of rapt's files", "command sandbox is turned on in rapt's own panes only", "❯ Connect", "  Not now", "↑↓ choose · enter select · ctrl+c quit"},
	}, {
		name:  "connect: yes",
		steps: []*setup.Step{step("connect", nil)},
		keys:  []string{"enter"},
		ran:   []string{"connect"}, in: map[string]any{"choice": "yes"},
	}, {
		name:  "connect: not now",
		steps: []*setup.Step{step("connect", nil)},
		keys:  []string{"down", "enter"},
		ran:   []string{"connect"}, in: map[string]any{"choice": "no"},
	}, {
		name:  "connect: an update, rapt there already",
		steps: []*setup.Step{step("connect", map[string]string{"sandbox": "yes", "update": "yes", "changes": "its rules in Claude Code's settings and its /rapt skill"})},
		shows: []string{"● Claude Code", "Update rapt in Claude Code?", "This rapt changes its rules in Claude Code's settings and its /rapt skill, for every Claude Code session on this machine.", "❯ Update", "  Not now"},
	}, {
		name:  "connect: an update that takes the sandbox out of every session",
		steps: []*setup.Step{step("connect", map[string]string{"update": "yes", "changes": "its rules in Claude Code's settings", "notice": "rapt no longer turns on Claude Code's sandbox for every session; it is on in rapt's panes only"})},
		shows: []string{"Update rapt in Claude Code?", "rapt no longer turns on Claude Code's sandbox for every session; it is on in rapt's panes only.", "❯ Update"},
	}, {
		name:  "connect: update",
		steps: []*setup.Step{step("connect", map[string]string{"update": "yes"})},
		keys:  []string{"enter"},
		ran:   []string{"connect"}, in: map[string]any{"choice": "yes"},
	}, {
		name:  "you: both fields, the name empty",
		steps: []*setup.Step{step("identity", nil)},
		shows: []string{"● You", "❯ Your name █", "  Nick      made from your name when you get here, or type one", "A nick is 2-32 characters", "type your name · ↑↓ field · enter next"},
	}, {
		name:  "you: the nick doesn't follow the name as it is typed",
		steps: []*setup.Step{step("identity", nil)},
		keys:  []string{"Çağrı  Öztürk "},
		shows: []string{"❯ Your name Çağrı  Öztürk █", "  Nick      made from your name when you get here"},
	}, {
		name:  "you: the nick is filled on reaching it",
		steps: []*setup.Step{step("identity", nil)},
		keys:  []string{"Çağrı  Öztürk ", "enter"},
		shows: []string{"  Your name Çağrı  Öztürk", "❯ Nick      cagri█"},
	}, {
		name:  "you: back to the name, a filled nick waits for the new name",
		steps: []*setup.Step{step("identity", nil)},
		keys:  []string{"Ada", "enter", "up", "ctrl+u", "Bora", "enter", "enter"},
		ran:   []string{"identity"}, in: map[string]any{"name": "Bora", "nick": "bora"},
	}, {
		name:  "you: enter on the name goes to the nick",
		steps: []*setup.Step{step("identity", nil)},
		keys:  []string{"Ada Yılmaz", "enter"},
		shows: []string{"  Your name Ada Yılmaz", "❯ Nick      ada█", "type the nick · ↑↓ field · enter continue"},
	}, {
		name:  "you: enter on the nick continues",
		steps: []*setup.Step{step("identity", nil)},
		keys:  []string{"Ada Yılmaz", "enter", "enter"},
		ran:   []string{"identity"}, in: map[string]any{"name": "Ada Yılmaz", "nick": "ada"},
	}, {
		name:  "you: a nick of their own, kept when the name changes",
		steps: []*setup.Step{step("identity", nil)},
		keys:  []string{"Ada Yılmaz", "enter", "backspace", "backspace", "backspace", "ay", "up", "ctrl+u", "Ada Y.", "enter", "enter"},
		ran:   []string{"identity"}, in: map[string]any{"name": "Ada Y.", "nick": "ay"},
	}, {
		name:  "you: tab and shift+tab still move",
		steps: []*setup.Step{step("identity", nil)},
		keys:  []string{"Ada", "tab", "shift+tab"},
		shows: []string{"❯ Your name Ada█", "  Nick      ada"},
	}, {
		name:  "you: no name",
		steps: []*setup.Step{step("identity", nil)},
		keys:  []string{"enter", "enter"},
		shows: []string{"Type your name first.", "❯ Your name"},
	}, {
		name:  "you: a name rapt makes no nick of",
		steps: []*setup.Step{step("identity", nil)},
		keys:  []string{"李雷", "enter", "enter"},
		shows: []string{"Pick a nick: rapt can't make one from your name.", "❯ Nick"},
	}, {
		name:  "hub: a visible choice",
		steps: []*setup.Step{step("hub", nil)},
		shows: []string{"● Hub", "❯ Start a new hub (I'm the admin)", "  Join my team's hub (I have a join line)"},
	}, {
		name:  "hub: start",
		steps: []*setup.Step{step("hub", nil)},
		keys:  []string{"enter", "~/rapt-hub", "enter"},
		ran:   []string{"hub"}, in: map[string]any{"how": "start", "where": "~/rapt-hub"},
	}, {
		name:  "hub: start, esc back",
		steps: []*setup.Step{step("hub", nil)},
		keys:  []string{"down", "enter", "esc"},
		shows: []string{"  Start a new hub", "❯ Join my team's hub"},
	}, {
		name:  "hub: start, empty",
		steps: []*setup.Step{step("hub", nil)},
		keys:  []string{"enter", "enter"},
		shows: []string{"Give the new hub's URL or folder first."},
	}, {
		name:  "hub: join shows the admin's fingerprint first",
		steps: []*setup.Step{step("hub", nil)},
		keys:  []string{"down", "enter", join, "enter"},
		shows: []string{"Your admin's fingerprint, from the join line:", "SHA256:admin", "in person or on a call", "enter it matches: join · esc back"},
	}, {
		name:  "hub: join",
		steps: []*setup.Step{step("hub", nil)},
		keys:  []string{"down", "enter", join, "enter", "enter"},
		ran:   []string{"hub"}, in: map[string]any{"how": "join", "where": join},
	}, {
		name:  "hub: not a join line",
		steps: []*setup.Step{step("hub", nil)},
		keys:  []string{"down", "enter", "https://example.com/hub.git", "enter"},
		shows: []string{"Paste the join line your admin sent you.", "paste the whole join line your admin sent"},
	}, {
		name:  "hub: a failed step says why, on its screen",
		steps: []*setup.Step{step("hub", nil)},
		errs:  map[string][]error{"hub": {errors.New("the repo has commits")}},
		keys:  []string{"enter", "https://example.com/hub.git", "enter"},
		shows: []string{"Start a new hub", "the repo has commits"},
	}, {
		name:  "hub: the nick is taken",
		steps: []*setup.Step{step("hub", map[string]string{"nick": "ada"})},
		errs:  map[string][]error{"hub": {setup.ErrNickTaken}},
		keys:  []string{"down", "enter", join, "enter", "enter"},
		shows: []string{"Someone on this hub is ada already. Pick another nick:", "❯ Nick ada█"},
	}, {
		name:  "hub: the nick is taken, another one",
		steps: []*setup.Step{step("hub", map[string]string{"nick": "ada"})},
		errs:  map[string][]error{"hub": {setup.ErrNickTaken}},
		keys:  []string{"down", "enter", join, "enter", "enter", "backspace", "backspace", "backspace", "ada2", "enter"},
		ran:   []string{"hub", "hub"}, in: map[string]any{"how": "join", "where": join},
	}, {
		name:  "share: the join line and fingerprint",
		steps: []*setup.Step{step("share", map[string]string{"fingerprint": "SHA256:mine", "join": join})},
		shows: []string{"Your hub is ready.", "Your fingerprint: SHA256:mine", "in person or on a call", "c copy the join line · enter continue"},
	}, {
		name:  "share: on",
		steps: []*setup.Step{step("share", map[string]string{"fingerprint": "SHA256:mine", "join": join})},
		keys:  []string{"enter"},
		ran:   []string{"share"},
	}, {
		name:  "fingerprint: for the admin who approves me",
		steps: []*setup.Step{step("fingerprint", map[string]string{"fingerprint": "SHA256:mine", "team": "team", "who": "you"})},
		shows: []string{"● Hub", `You joined the hub "team".`, "An admin approves you next", "SHA256:mine"},
	}, {
		name:  "fingerprint: for my project",
		steps: []*setup.Step{step("fingerprint", map[string]string{"fingerprint": "SHA256:mine", "team": "team", "who": "your project core-api"})},
		shows: []string{"● This repo", `An admin of the hub "team" approves your project core-api next.`},
	}, {
		name:  "project: asks",
		steps: []*setup.Step{step("project", map[string]string{"slug": "checkout-web", "repo": "/src/checkout-web"})},
		shows: []string{"● This repo", "Let teammates' agents ask this repo, checkout-web?", "❯ Register it", "  Not now"},
	}, {
		name:  "project: the fields, prefilled",
		steps: []*setup.Step{step("project", map[string]string{"slug": "checkout-web"})},
		keys:  []string{"enter"},
		shows: []string{"Register checkout-web", "An admin approves it next.", "  Project name checkout-web", "❯ Description  █", "  Who may ask  team", "↑↓ field · enter next · esc back"},
	}, {
		name:  "project: enter walks the fields",
		steps: []*setup.Step{step("project", map[string]string{"slug": "checkout-web"})},
		keys:  []string{"enter", "The shop's checkout", "enter"},
		shows: []string{"  Description  The shop's checkout", "❯ Who may ask  team█", "↑↓ field · enter register · esc back"},
	}, {
		name:  "project: an admin approves their own",
		steps: []*setup.Step{step("project", map[string]string{"slug": "checkout-web", "admin": "yes"})},
		keys:  []string{"enter"},
		shows: []string{"As the hub's admin, you approve it here too"},
	}, {
		name:  "project: register",
		steps: []*setup.Step{step("project", map[string]string{"slug": "checkout-web"})},
		keys:  []string{"enter", "The shop's checkout", "enter", "ctrl+u", "ada,bora", "enter"},
		ran:   []string{"project"}, in: map[string]any{"choice": "yes", "slug": "checkout-web", "description": "The shop's checkout", "allow": "ada,bora"},
	}, {
		name:  "project: not now",
		steps: []*setup.Step{step("project", map[string]string{"slug": "checkout-web"})},
		keys:  []string{"down", "enter"},
		ran:   []string{"project"}, in: map[string]any{"choice": "no"},
	}, {
		name:  "a step done meanwhile is skipped",
		steps: []*setup.Step{step("share", map[string]string{"fingerprint": "SHA256:mine"}), step("project", map[string]string{"slug": "core-api"})},
		errs:  map[string][]error{"share": {setup.ErrDone}},
		keys:  []string{"enter"},
		shows: []string{"Let teammates' agents ask this repo, core-api?"},
		ran:   []string{"share"},
	}} {
		t.Run(c.name, func(t *testing.T) {
			f := &fake{steps: c.steps, errs: c.errs}
			m := start(f)
			press(m, c.keys...)
			checkScreen(t, m, c.shows)
			if c.ran != nil && !reflect.DeepEqual(f.ran, c.ran) {
				t.Errorf("ran %v, want %v", f.ran, c.ran)
			}
			if c.in != nil && (len(f.answers) == 0 || !reflect.DeepEqual(f.answers[len(f.answers)-1], c.in)) {
				t.Errorf("answers %v, want %v", f.answers, c.in)
			}
			if c.name == "hub: the nick is taken, another one" && !reflect.DeepEqual(f.renamed, []string{"ada2"}) {
				t.Errorf("renamed %v", f.renamed)
			}
		})
	}
}

func checkScreen(t *testing.T, m *Model, shows []string) {
	t.Helper()
	s := screen(m)
	for _, w := range shows {
		if !hasWords(s, w) {
			t.Errorf("the screen has no %q:\n%s", w, s)
		}
	}
	// Every screen says its keys at the bottom.
	if lines := strings.Split(strings.TrimRight(s, "\n"), "\n"); !strings.Contains(lines[len(lines)-1], "quit") {
		t.Errorf("the screen's last line names no keys:\n%s", s)
	}
}

// TestCopy: c copies the join line, through the clipboard tool and OSC 52.
func TestCopy(t *testing.T) {
	f := &fake{steps: []*setup.Step{step("share", map[string]string{"fingerprint": "SHA256:mine", "join": "rapt hub join x"})}}
	m := start(f)
	_, cmd := m.Update(tea.KeyPressMsg{Code: 'c', Text: "c"})
	if len(f.copied) != 0 {
		t.Error("the clipboard tool ran in the key handler")
	}
	if b, ok := cmd().(tea.BatchMsg); ok { // as Bubble Tea runs it, off the handler
		for _, c := range b {
			c()
		}
	}
	if !reflect.DeepEqual(f.copied, []string{"rapt hub join x"}) || !strings.Contains(screen(m), "Copied the join line.") {
		t.Errorf("copied %v, screen:\n%s", f.copied, screen(m))
	}
}

// TestJoinLineWhole: the join line, wider than its frame, is cut at the
// frame's width, no character lost, on a wide and a narrow screen alike,
// and printed whole once the wizard ends.
func TestJoinLineWhole(t *testing.T) {
	join := "rapt hub join --admin-fingerprint SHA256:AXnQlqug6L4c0DHkVbAu89EQprlK/T48c+dfdFnOSk0 https://example.com/team/hub.git"
	for _, w := range []int{120, 72, 40, 20} {
		m := start(&fake{steps: []*setup.Step{step("share", map[string]string{"fingerprint": "SHA256:mine", "join": join})}})
		drive(m, tea.WindowSizeMsg{Width: w, Height: 30})
		if s := strings.Join(inner(m.Screen()), ""); !strings.Contains(s, join) {
			t.Errorf("width %d: the join line is not whole:\n%s", w, screen(m))
		}
		for _, l := range strings.Split(screen(m), "\n") {
			if ansi.StringWidth(l) > w {
				t.Errorf("width %d: a line wider than the screen: %q", w, l)
			}
		}
	}
	d := setup.Done{Facts: map[string]string{"nick": "ada", "member": "yes", "admin": "yes", "join": join, "claude": "connected"}}
	m := start(&fake{done: d})
	drive(m, tea.WindowSizeMsg{Width: 40, Height: 30})
	if s := strings.Join(inner(m.Screen()), ""); !strings.Contains(s, join) {
		t.Errorf("done: the join line is not whole:\n%s", screen(m))
	}
	press(m, "enter")
	if !strings.Contains(m.Final(), "\n"+join+"\n") {
		t.Errorf("final: the join line is not whole on its line:\n%s", m.Final())
	}
}

// TestFrames: a step on a wide screen is the step list beside the step,
// each in its frame; on a narrow one, the step alone, its number in its
// title; on a low one, cut around the focus.
func TestFrames(t *testing.T) {
	steps := func() []*setup.Step {
		return []*setup.Step{step("connect", nil), step("identity", map[string]string{"name": "Ada", "nick": "ada"}), step("hub", nil)}
	}
	wide := `╭─ rapt setup ───╮╭─ Hub ─────────────────────────────────────────────────╮
│ – Claude Code  ││ Your team's hub                                       │
│ ✓ You          ││ The hub is a git repo your team shares, on any host.  │
│ ● Hub          ││                                                       │
│ ○ This repo    ││ ❯ Start a new hub (I'm the admin)                     │
│                ││   Join my team's hub (I have a join line)             │
╰────────────────╯╰───────────────────────────────────────────────────────╯

  ↑↓ choose · enter select · ctrl+c quit`
	narrow := `╭─ 3/4 · Hub ────────────────────────────────────────╮
│ Your team's hub                                    │
│ The hub is a git repo your team shares, on any     │
│ host.                                              │
│                                                    │
│ ❯ Start a new hub (I'm the admin)                  │
│   Join my team's hub (I have a join line)          │
╰────────────────────────────────────────────────────╯

  ↑↓ choose · enter select · ctrl+c quit`
	for _, c := range []struct {
		w    int
		want string
	}{{75, wide}, {54, narrow}} {
		m := start(&fake{steps: steps()})
		drive(m, tea.WindowSizeMsg{Width: c.w, Height: 30})
		press(m, "down", "enter", "Ada", "enter", "enter") // Claude Code: not now; my name, then the nick made of it
		if s := screen(m); s != c.want {
			t.Errorf("width %d:\n%s\nwant:\n%s", c.w, s, c.want)
		}
	}

	// Wider screens keep the frames at maxW.
	m := start(&fake{steps: steps()})
	drive(m, tea.WindowSizeMsg{Width: 300, Height: 30})
	for _, l := range strings.Split(screen(m), "\n") {
		if ansi.StringWidth(l) > maxW {
			t.Errorf("a line wider than %d: %q", maxW, l)
		}
	}

	// A low screen: the focus stays in view, the keys at the bottom.
	for h := 0; h <= 12; h++ {
		m := start(&fake{steps: []*setup.Step{step("hub", nil)}})
		drive(m, tea.WindowSizeMsg{Width: 75, Height: h})
		press(m, "down")
		s := strings.Split(strings.TrimSuffix(screen(m), "\n"), "\n")
		if h > 0 && len(s) > h {
			t.Errorf("height %d: %d lines:\n%s", h, len(s), screen(m))
		}
		if h >= 5 && !strings.Contains(screen(m), "❯ Join my team's hub") {
			t.Errorf("height %d: the focus is cut:\n%s", h, screen(m))
		}
		if h >= 1 && !strings.Contains(s[len(s)-1], "quit") {
			t.Errorf("height %d: no keys at the bottom:\n%s", h, screen(m))
		}
	}
}

// TestDone: what is set up, and the one next step.
func TestDone(t *testing.T) {
	base := map[string]string{"name": "Ada Yılmaz", "nick": "ada", "fingerprint": "SHA256:mine", "team": "team", "member": "yes", "claude": "connected"}
	with := func(kv ...string) map[string]string {
		out := map[string]string{}
		for k, v := range base {
			out[k] = v
		}
		for i := 0; i < len(kv); i += 2 {
			out[kv[i]] = kv[i+1]
		}
		return out
	}
	for _, c := range []struct {
		name  string
		done  setup.Done
		shows []string
		not   []string
	}{{
		name: "an admin, their repo approved",
		done: setup.Done{Facts: with("admin", "yes", "join", "rapt hub join --admin-fingerprint SHA256:mine /hub", "repo", "/src/checkout web", "project", "checkout-web", "project_state", "approved")},
		shows: []string{"rapt is set up.", "You          Ada Yılmaz · nick ada", "Fingerprint  SHA256:mine", `Hub          the hub "team", you are its admin`,
			"This repo    checkout-web, approved", "Claude Code  connected", "Teammates join with this line; send it to them:\nrapt hub join --admin-fingerprint SHA256:mine /hub",
			"Next ─", "cd '/src/checkout web' && claude", "Or run 'rapt' for the workspace.", "c copy the join line · enter quit"},
	}, {
		name:  "waiting for the admin, the repo not registered",
		done:  setup.Done{Facts: with("member", "waiting", "repo", "/src/core-api", "project_state", "not registered")},
		shows: []string{"rapt is set up, but for one step: an admin approves you.", `the hub "team", an admin approves you next`, "This repo    not registered", "Tell your admin your fingerprint. Once they approved you, run 'rapt' for the workspace; to register a repo, run 'rapt setup' inside it."},
		not:   []string{"join", "&& claude"},
	}, {
		name:  "waiting for the admin, the repo registered",
		done:  setup.Done{Facts: with("member", "waiting", "repo", "/src/core-api", "project", "core-api", "project_state", "waiting with you")},
		shows: []string{"rapt is set up, but for one step: an admin approves you.", "This repo    core-api, an admin approves you first, then it", "Tell your admin your fingerprint. Once they approved you and core-api, run 'rapt' for the workspace."},
		not:   []string{"join", "&& claude"},
	}, {
		name:  "Claude Code updated in this run",
		done:  setup.Done{Facts: with("repo", "/src/core-api", "project", "core-api", "project_state", "approved", "claude", "updated")},
		shows: []string{"Claude Code  connected, updated now", "cd /src/core-api && claude"},
	}, {
		name:  "Claude Code not updated",
		done:  setup.Done{Facts: with("repo", "/src/core-api", "project", "core-api", "project_state", "approved", "claude", "not updated")},
		shows: []string{"Claude Code  connected, not updated: rapt setup updates it later"},
		not:   []string{"keeps agents out"},
	}, {
		name:  "outside a repo",
		done:  setup.Done{Facts: with("repo", "")},
		shows: []string{"This repo    none: rapt setup ran outside a git repo", "To register a repo, run 'rapt setup' inside it."},
	}, {
		name:  "a project waiting for an admin; no Claude Code",
		done:  setup.Done{Facts: with("repo", "/src/core-api", "project", "core-api", "project_state", "waiting", "claude", "not installed")},
		shows: []string{"core-api, an admin approves it next", "Claude Code  not installed", "Run 'rapt' for the workspace."},
		not:   []string{"&& claude"},
	}, {
		name: "Claude Code not now; commands waiting",
		done: setup.Done{Facts: with("repo", "/src/x", "project_state", "not registered", "claude", "not now"), Commands: []string{"rapt team approve bora"}},
		shows: []string{"This repo    not registered", "not connected: rapt setup connects it later", "Waiting for you, in your terminal:\n  rapt team approve bora",
			"Later, 'rapt ui' keeps agents out of rapt's files in its own Claude panes; 'rapt integration install claude' keeps the agent's file tools out of them in other sessions."},
	}, {
		name:  "a home folder that is a repo",
		done:  setup.Done{Facts: with("repo", "", "repo_home", "yes")},
		shows: []string{"This repo    none: your home folder is not offered as a repo"},
		not:   []string{"keeps agents out"},
	}, {
		name:  "the sandbox can't run: its fix, optional",
		done:  setup.Done{Facts: with("repo", "", "sandbox_fix", "sudo apt-get install bubblewrap socat\nThen check again: rapt integration status\n")},
		shows: []string{"Optional: Claude Code's command sandbox can't run here yet; rapt works without it.\nsudo apt-get install bubblewrap socat\nThen check again"},
	}} {
		t.Run(c.name, func(t *testing.T) {
			f := &fake{done: c.done}
			m := start(f)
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
			press(m, "enter")
			if !m.quit || !m.Done() || ansi.Strip(m.Final()) == "" || strings.Contains(m.Final(), "enter quit") {
				t.Errorf("enter on the done screen: quit %v, final %q", m.quit, m.Final())
			}
		})
	}
}

// TestQuit: ctrl+c quits at any step; what is done stays done.
func TestQuit(t *testing.T) {
	m := start(&fake{steps: []*setup.Step{step("hub", nil)}})
	press(m, "enter", "abc", "ctrl+c")
	if !m.quit || m.Done() || !strings.Contains(m.Final(), "What is set up stays set up: run 'rapt setup' again") || m.View().Content != "" {
		t.Errorf("quit %v, done %v, final %q", m.quit, m.Done(), m.Final())
	}
}

// TestErrorPrintable: an error the wizard shows can quote a remote's or
// the hub's text: its escape sequences show marked, never raw.
func TestErrorPrintable(t *testing.T) {
	m := start(&fake{steps: []*setup.Step{step("connect", nil)}})
	drive(m, ranMsg{step: "connect", err: errors.New("join: \x1b]52;c;cmFwdA==\x07 failed")})
	if s := m.Screen(); strings.Contains(s, "\x1b]52") || !strings.Contains(ansi.Strip(s), "<U+001B>]52;c;cmFwdA==<U+0007>") {
		t.Errorf("the note shows the escape raw:\n%q", s)
	}
}

// TestOnce: 'rapt update' shows Claude Code's update step alone, if one
// is due, and quits after it, saying what it did; with none due it shows
// nothing and says nothing.
func TestOnce(t *testing.T) {
	f := &fake{}
	d := f.deps()
	d.Once = true
	m := New(context.Background(), d)
	drive(m, m.Init()())
	if !m.Done() || m.Final() != "" || !m.quit {
		t.Errorf("none due: done %v, quit %v, final %q", m.Done(), m.quit, m.Final())
	}

	f = &fake{steps: []*setup.Step{step("connect", map[string]string{"update": "yes", "changes": "its rules in Claude Code's settings"}), step("identity", nil)}}
	d = f.deps()
	d.Once = true
	m = New(context.Background(), d)
	drive(m, tea.WindowSizeMsg{Width: 100, Height: 30})
	drive(m, m.Init()())
	if s := screen(m); !hasWords(s, "Update rapt in Claude Code?") || !hasWords(s, "❯ Update") ||
		!hasWords(s, "Restart rapt and Claude Code after updating. Both sides need rapt v0.2 or later to exchange documents.") {
		t.Fatalf("screen:\n%s", s)
	}
	press(m, "enter")
	if !m.Done() || !m.quit || m.Final() != "Ok\n" || len(f.ran) != 1 || m.step.Name != "connect" {
		t.Errorf("after Update: done %v, quit %v, final %q, ran %v, step %s", m.Done(), m.quit, m.Final(), f.ran, m.step.Name)
	}
}
