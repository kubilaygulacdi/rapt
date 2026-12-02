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
		shows: []string{"1/4 Claude Code", "Connect rapt to Claude Code?", "rules that keep agents out of rapt's files", "command sandbox", "› Connect", "  Not now", "↑↓ choose · enter select · ctrl+c quit"},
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
		name:  "you: prefilled",
		steps: []*setup.Step{step("identity", map[string]string{"name": "Ada Yılmaz", "nick": "ada"})},
		shows: []string{"2/4 You", "› Ada Yılmaz█", "Teammates see you as Ada Yılmaz · nick ada", "tab change the nick"},
	}, {
		name:  "you: prefilled, as it is",
		steps: []*setup.Step{step("identity", map[string]string{"name": "Ada Yılmaz", "nick": "ada"})},
		keys:  []string{"enter"},
		ran:   []string{"identity"}, in: map[string]any{"name": "Ada Yılmaz", "nick": "ada"},
	}, {
		name:  "you: the nick follows the name typed",
		steps: []*setup.Step{step("identity", map[string]string{"name": "Ada", "nick": "ada"})},
		keys:  []string{"ctrl+u", "Çağrı  Öztürk "},
		shows: []string{"Teammates see you as Çağrı Öztürk · nick cagri"},
	}, {
		name:  "you: a nick of their own",
		steps: []*setup.Step{step("identity", map[string]string{"name": "Ada Yılmaz", "nick": "ada"})},
		keys:  []string{"tab", "backspace", "backspace", "backspace", "ay", "enter"},
		ran:   []string{"identity"}, in: map[string]any{"name": "Ada Yılmaz", "nick": "ay"},
	}, {
		name:  "you: the nick field",
		steps: []*setup.Step{step("identity", map[string]string{"name": "Ada Yılmaz", "nick": "ada"})},
		keys:  []string{"tab"},
		shows: []string{"  Your name Ada Yılmaz", "› Nick      ada█", "A nick is 2-32 characters", "tab back to your name"},
	}, {
		name:  "you: no name, no nick from it",
		steps: []*setup.Step{step("identity", map[string]string{"name": "", "nick": "ada"})},
		keys:  []string{"enter"},
		shows: []string{"Type your name first."},
	}, {
		name:  "you: a name rapt makes no nick of",
		steps: []*setup.Step{step("identity", nil)},
		keys:  []string{"李雷", "enter"},
		shows: []string{"Pick a nick: rapt can't make one from your name.", "› Nick"},
	}, {
		name:  "hub: a visible choice",
		steps: []*setup.Step{step("hub", nil)},
		shows: []string{"3/4 Hub", "› Start a new hub (I'm the admin)", "  Join my team's hub (I have a join line)"},
	}, {
		name:  "hub: start",
		steps: []*setup.Step{step("hub", nil)},
		keys:  []string{"enter", "~/rapt-hub", "enter"},
		ran:   []string{"hub"}, in: map[string]any{"how": "start", "where": "~/rapt-hub"},
	}, {
		name:  "hub: start, esc back",
		steps: []*setup.Step{step("hub", nil)},
		keys:  []string{"down", "enter", "esc"},
		shows: []string{"  Start a new hub", "› Join my team's hub"},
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
		shows: []string{"Someone on this hub is ada already. Pick another nick:", "› Nick ada█"},
	}, {
		name:  "hub: the nick is taken, another one",
		steps: []*setup.Step{step("hub", map[string]string{"nick": "ada"})},
		errs:  map[string][]error{"hub": {setup.ErrNickTaken}},
		keys:  []string{"down", "enter", join, "enter", "enter", "backspace", "backspace", "backspace", "ada2", "enter"},
		ran:   []string{"hub", "hub"}, in: map[string]any{"how": "join", "where": join},
	}, {
		name:  "share: the join line and fingerprint",
		steps: []*setup.Step{step("share", map[string]string{"fingerprint": "SHA256:mine", "join": join})},
		shows: []string{"Your hub is ready.", "\n" + join + "\n", "Your fingerprint: SHA256:mine", "in person or on a call", "c copy the join line · enter continue"},
	}, {
		name:  "share: on",
		steps: []*setup.Step{step("share", map[string]string{"fingerprint": "SHA256:mine", "join": join})},
		keys:  []string{"enter"},
		ran:   []string{"share"},
	}, {
		name:  "fingerprint: for the admin who approves me",
		steps: []*setup.Step{step("fingerprint", map[string]string{"fingerprint": "SHA256:mine", "team": "team", "who": "you"})},
		shows: []string{"3/4 Hub", `You joined the hub "team".`, "An admin approves you next", "SHA256:mine"},
	}, {
		name:  "fingerprint: for my project",
		steps: []*setup.Step{step("fingerprint", map[string]string{"fingerprint": "SHA256:mine", "team": "team", "who": "your project core-api"})},
		shows: []string{"4/4 This repo", `An admin of the hub "team" approves your project core-api next.`},
	}, {
		name:  "project: asks",
		steps: []*setup.Step{step("project", map[string]string{"slug": "checkout-web", "repo": "/src/checkout-web"})},
		shows: []string{"4/4 This repo", "Let teammates' agents ask this repo, checkout-web?", "› Register it", "  Not now"},
	}, {
		name:  "project: the fields, prefilled",
		steps: []*setup.Step{step("project", map[string]string{"slug": "checkout-web"})},
		keys:  []string{"enter"},
		shows: []string{"Register checkout-web", "An admin approves it next.", "  Project name checkout-web", "› Description  █", "  Who may ask  team"},
	}, {
		name:  "project: an admin approves their own",
		steps: []*setup.Step{step("project", map[string]string{"slug": "checkout-web", "admin": "yes"})},
		keys:  []string{"enter"},
		shows: []string{"As the hub's admin, you approve it here too"},
	}, {
		name:  "project: register",
		steps: []*setup.Step{step("project", map[string]string{"slug": "checkout-web"})},
		keys:  []string{"enter", "The shop's checkout", "tab", "ctrl+u", "ada,bora", "enter"},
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
		if !strings.Contains(s, w) {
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

// TestJoinLineWhole: the join line, wider than the screen, is cut at its
// width, no character lost.
func TestJoinLineWhole(t *testing.T) {
	join := "rapt hub join --admin-fingerprint SHA256:AXnQlqug6L4c0DHkVbAu89EQprlK/T48c+dfdFnOSk0 https://example.com/team/hub.git"
	m := start(&fake{steps: []*setup.Step{step("share", map[string]string{"fingerprint": "SHA256:mine", "join": join})}})
	drive(m, tea.WindowSizeMsg{Width: 40, Height: 30})
	if s := strings.ReplaceAll(screen(m), "\n", ""); !strings.Contains(s, join) {
		t.Errorf("the join line is not whole:\n%s", screen(m))
	}
	for _, l := range strings.Split(screen(m), "\n") {
		if ansi.StringWidth(l) > 40 {
			t.Errorf("a line wider than the screen: %q", l)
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
			"Next: cd '/src/checkout web' && claude", "Or run 'rapt' for the workspace.", "c copy the join line · enter quit"},
	}, {
		name:  "waiting for the admin",
		done:  setup.Done{Facts: with("member", "waiting", "repo", "/src/core-api")},
		shows: []string{"rapt is set up, but for one step: an admin approves you.", `the hub "team", an admin approves you next`, "Next: once an admin approved you, run 'rapt setup' again in your repo to register it."},
		not:   []string{"This repo", "join"},
	}, {
		name:  "outside a repo",
		done:  setup.Done{Facts: with("repo", "")},
		shows: []string{"This repo    none: rapt setup ran outside a git repo", "To register a repo, run 'rapt setup' inside it."},
	}, {
		name:  "a project waiting for an admin; no Claude Code",
		done:  setup.Done{Facts: with("repo", "/src/core-api", "project", "core-api", "project_state", "waiting", "claude", "not installed")},
		shows: []string{"core-api, an admin approves it next", "Claude Code  not installed", "Next: run 'rapt' for the workspace."},
		not:   []string{"&& claude"},
	}, {
		name: "Claude Code not now; commands waiting",
		done: setup.Done{Facts: with("repo", "/src/x", "project_state", "not registered", "claude", "not now"), Commands: []string{"rapt team approve bora"}},
		shows: []string{"This repo    not registered", "not connected: rapt setup connects it later", "Waiting for you, in your terminal:\n  rapt team approve bora",
			"Later, 'rapt ui' or 'rapt integration install claude' keeps agents out of rapt's files in Claude Code."},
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
				if !strings.Contains(s, w) {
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
