// Package wizard is 'rapt setup' in a terminal: rapt's first-time setup
// on screens of its own, one step at a time, before any Claude session.
// It drives rapt's setup steps (setup.Step, in internal/cli): it
// asks Deps.Next for the step setup still needs, shows its screen, and
// runs it with the person's answers through Deps.Run, which runs it only
// if it is still the next one, so a step done meanwhile, by hand or in
// another session, is skipped. Choices are lists on screen, never hidden;
// each screen says its keys at the bottom; esc goes back within a step;
// ctrl+c quits, and what is done stays done.
package wizard

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"unicode"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/kubilaygulacdi/rapt/internal/flow"
	"github.com/kubilaygulacdi/rapt/internal/setup"
)

// Deps is what the wizard uses of rapt.
type Deps struct {
	// Next is the step setup still needs, or nil and what is set up.
	Next func(ctx context.Context) (*setup.Step, setup.Done, error)
	// Run runs the step named step with in, if it is still the next one
	// (setup.ErrDone if not).
	Run func(ctx context.Context, step string, in map[string]any) (string, error)
	// JoinLine is the admin's fingerprint in a join line, or why it is
	// not one.
	JoinLine func(line string) (fingerprint string, err error)
	// Rename gives my identity a new nick, while no hub knows it.
	Rename func(nick string) error
	// Copy puts text on the clipboard; the wizard also writes OSC 52.
	Copy func(text string)
	// Status is what is set up, for the management screen, which 'rapt
	// setup' opens when no step is left as it starts; nil: none.
	Status func(ctx context.Context) (Status, error)
	// Act does what the person asked for there, and says what it did.
	Act func(ctx context.Context, a Action) (string, error)
	// Notice is the line that says a newer rapt is out, "" if none is,
	// shown on the management screen; it may ask the network, so it runs
	// in the background. nil: none.
	Notice func(ctx context.Context) string
	// Once shows only the first step Next gives, if any, as 'rapt
	// update' asks for the Claude Code update: no done or management
	// screen; Final is then what the step did, "" if none was due.
	Once bool
}

var (
	bold  = ansi.Style{}.Bold()
	faint = ansi.Style{}.Faint()
	red   = ansi.Style{}.ForegroundColor(ansi.Red)
	green = ansi.Style{}.ForegroundColor(ansi.Green)
)

// Model is the wizard.
type Model struct {
	ctx           context.Context
	deps          Deps
	width, height int // height 0: the terminal did not say

	step *setup.Step
	done *setup.Done
	busy string // what runs now, "" if nothing
	note string // why the last try failed, or what a key did
	quit bool   // ctrl+c, or done
	fail string // why the wizard stopped, if rapt failed
	ran  bool   // a first-time step (identity, hub) ran in this session
	skip bool   // the person said not now to Claude Code

	phase string   // the screen within the step
	on    int      // the list item, or the field, with the focus
	field []*input // the step's text fields, if it has any
	how   string   // the hub: start or join
	admin string   // the admin's fingerprint in the join line
	nick  bool     // the person typed a nick of their own (else rapt fills it on reaching its field)

	manage bool   // the management screen: setup was done as this started
	notice string // a newer rapt is out (Deps.Notice)
	over   bool   // Once: the step is done, or none was due
	said   string // Once: what the step did
	status Status // what it shows
	pick   item   // the action picked there
	good   bool   // the note says what an action did
}

// input is a one-line text field.
type input struct {
	label, value, hint string
}

// New is the wizard; Init asks for the first step.
func New(ctx context.Context, d Deps) *Model {
	return &Model{ctx: ctx, deps: d, width: 80, busy: "Checking what is set up…"}
}

type nextMsg struct {
	step *setup.Step
	done setup.Done
	err  error
}

type ranMsg struct {
	step, out string
	err       error
}

type renamedMsg struct{ err error }

type noticeMsg string

// checkNotice asks Deps.Notice, in the background.
func (m *Model) checkNotice() tea.Cmd {
	if m.deps.Notice == nil {
		return nil
	}
	return func() tea.Msg { return noticeMsg(m.deps.Notice(m.ctx)) }
}

func (m *Model) next() tea.Cmd {
	return func() tea.Msg {
		st, d, err := m.deps.Next(m.ctx)
		return nextMsg{st, d, err}
	}
}

// run runs the step shown with in.
func (m *Model) run(what string, in map[string]any) tea.Cmd {
	m.busy, m.note = what, ""
	name := m.step.Name
	return func() tea.Msg {
		out, err := m.deps.Run(m.ctx, name, in)
		return ranMsg{name, out, err}
	}
}

// Init asks for the first step.
func (m *Model) Init() tea.Cmd { return m.next() }

// Done reports whether the wizard got to the end: setup has no step left,
// or, Once, the step shown is done.
func (m *Model) Done() bool { return m.done != nil || m.over }

// Update handles a message.
func (m *Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = max(msg.Width, 20), max(msg.Height, 0)
	case nextMsg:
		m.busy = ""
		if msg.err != nil {
			m.fail = "rapt could not check what is set up: " + msg.err.Error()
			m.quit = true
			return m, tea.Quit
		}
		if m.deps.Once && msg.step == nil {
			m.over, m.quit = true, true
			return m, tea.Quit
		}
		// Run again with setup done, only what is optional left: the
		// management screen, where adding this repo is one action.
		if !m.ran && m.deps.Status != nil && (msg.step == nil || msg.step.Name == "project" || msg.step.Name == "fingerprint" && msg.step.Facts["who"] != "you") {
			m.manage = true
			return m, tea.Batch(m.loadStatus(), m.checkNotice())
		}
		m.show(msg.step, msg.done)
	case statusMsg:
		m.busy = ""
		if msg.err != nil {
			m.fail = "rapt could not read what is set up: " + msg.err.Error()
			m.quit = true
			return m, tea.Quit
		}
		note, good := m.note, m.good
		m.status = msg.st
		m.back()
		m.note, m.good = note, good
	case actedMsg:
		m.busy = ""
		if msg.err != nil {
			m.note, m.good = msg.err.Error(), false
			return m, nil
		}
		m.note, m.good = sentence(strings.TrimPrefix(msg.out, "rapt: ")), true
		return m, m.loadStatus()
	case noticeMsg:
		m.notice = string(msg)
	case ranMsg:
		m.busy = ""
		switch {
		case m.deps.Once && (msg.err == nil || errors.Is(msg.err, setup.ErrDone)):
			if msg.err == nil {
				m.said = sentence(strings.TrimPrefix(msg.out, "rapt: "))
			}
			m.over, m.quit = true, true
			return m, tea.Quit
		case msg.err == nil || errors.Is(msg.err, setup.ErrDone):
			m.ran = m.ran || msg.step == "identity" || msg.step == "hub"
			m.busy = "Checking what is set up…"
			return m, m.next()
		case errors.Is(msg.err, setup.ErrNickTaken):
			m.phase, m.note = "taken", ""
			m.field = []*input{{label: "Nick", value: m.step.Facts["nick"], hint: nickHint}}
			m.on = 0
		default:
			m.note = msg.err.Error()
		}
	case renamedMsg:
		m.busy = ""
		if msg.err != nil {
			m.note = msg.err.Error()
			return m, nil
		}
		m.step.Facts["nick"] = m.field[0].value
		return m, m.joinNow()
	case tea.PasteMsg:
		if f := m.focused(); f != nil && m.busy == "" {
			f = m.typing(f)
			f.value += oneLine(msg.Content)
			m.note = ""
		}
	case tea.KeyPressMsg:
		return m, m.key(msg)
	}
	return m, nil
}

// show shows st, or, with st nil, what is set up.
func (m *Model) show(st *setup.Step, d setup.Done) {
	m.step, m.phase, m.on, m.field, m.note = st, "", 0, nil, ""
	if st == nil {
		m.done = &d
		return
	}
	if st.Facts == nil {
		st.Facts = map[string]string{}
	}
	switch st.Name {
	case "identity":
		m.field, m.nick = []*input{{label: "Your name"}, {label: "Nick", hint: "made from your name when you get here, or type one"}}, false
	case "project":
		m.field = []*input{
			{label: "Project name", value: st.Facts["slug"]},
			{label: "Description", hint: "one line on what it is"},
			{label: "Who may ask", value: "team", hint: "team, or nicks as ada,bora"},
		}
	}
}

const nickHint = "2-32 characters: a-z, 0-9 and -, starting with a letter"

// focused is the text field with the focus, nil if none has it.
func (m *Model) focused() *input {
	if m.manage && m.busy == "" && m.phase != "" && m.on < len(m.field) {
		return m.field[m.on]
	}
	if m.step == nil || m.busy != "" {
		return nil
	}
	switch {
	case m.step.Name == "identity" && m.on < len(m.field),
		m.step.Name == "project" && m.phase == "fields" && m.on < len(m.field),
		m.phase == "taken", m.phase == "where":
		return m.field[m.on]
	}
	return nil
}

// oneLine is s, pasted, as one line: its line ends as spaces, trimmed.
func oneLine(s string) string {
	return strings.TrimSpace(strings.Map(func(r rune) rune {
		if r == '\n' || r == '\r' || r == '\t' {
			return ' '
		}
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, s))
}

// key handles a key pressed.
func (m *Model) key(k tea.KeyPressMsg) tea.Cmd {
	key := k.String()
	if key == "ctrl+c" {
		m.quit = true
		return tea.Quit
	}
	if m.busy != "" {
		return nil
	}
	m.good = false // a key clears what an action said
	if m.done != nil {
		if key == "enter" || key == "q" || key == "esc" {
			m.quit = true
			return tea.Quit
		}
		if key == "c" && m.done.Facts["join"] != "" {
			return m.copy(m.done.Facts["join"], "the join line")
		}
		return nil
	}
	if f := m.focused(); f != nil {
		switch key {
		case "backspace":
			f = m.typing(f)
			if r := []rune(f.value); len(r) > 0 {
				f.value = string(r[:len(r)-1])
			}
			m.note = ""
			return nil
		case "ctrl+u":
			f = m.typing(f)
			f.value, m.note = "", ""
			return nil
		}
		if t := k.Text; t != "" && key != "enter" && key != "tab" && !strings.HasPrefix(key, "shift+tab") {
			f = m.typing(f)
			f.value += oneLine(t)
			if t == " " {
				f.value += " "
			}
			m.note = ""
			return nil
		}
	}
	if m.manage {
		if key != "c" {
			m.note = ""
		}
		return m.manageKey(key)
	}
	if m.step == nil {
		return nil
	}
	switch m.step.Name {
	case "connect":
		return m.list(key, 2, func(i int) tea.Cmd {
			if i == 0 && m.step.Facts["update"] == "yes" {
				return m.run("Updating rapt in Claude Code…", map[string]any{"choice": "yes"})
			}
			if i == 0 {
				return m.run("Connecting rapt to Claude Code…", map[string]any{"choice": "yes"})
			}
			m.skip = true
			return m.run("", map[string]any{"choice": "no"})
		})
	case "identity":
		return m.identityKey(key)
	case "hub":
		return m.hubKey(key)
	case "share", "fingerprint":
		switch key {
		case "c":
			return m.copy(m.copyText())
		case "enter":
			return m.run("", nil)
		}
	case "project":
		return m.projectKey(key)
	}
	return nil
}

// copyText is what c copies on the share or fingerprint screen.
func (m *Model) copyText() (string, string) {
	if m.step.Name == "share" && m.step.Facts["join"] != "" {
		return m.step.Facts["join"], "the join line"
	}
	return m.step.Facts["fingerprint"], "your fingerprint"
}

// copy copies text: OSC 52, and the clipboard tool off the key handler,
// so a tool that hangs can't freeze the screen.
func (m *Model) copy(text, what string) tea.Cmd {
	m.note = "Copied " + what + "."
	cmds := []tea.Cmd{tea.SetClipboard(text)}
	if c := m.deps.Copy; c != nil {
		cmds = append(cmds, func() tea.Msg { c(text); return nil })
	}
	return tea.Batch(cmds...)
}

// list moves the focus among n items, or picks one with enter.
func (m *Model) list(key string, n int, pick func(int) tea.Cmd) tea.Cmd {
	switch key {
	case "up", "k", "shift+tab":
		m.on = (m.on + n - 1) % n
	case "down", "j", "tab":
		m.on = (m.on + 1) % n
	case "enter":
		return pick(m.on)
	}
	return nil
}

// nickOf is the nick for the name typed: the one in the nick field,
// else, unless the person cleared one of their own, the one rapt makes of
// the name (setup.Nick).
func (m *Model) nickOf() string {
	if v := strings.TrimSpace(m.field[1].value); v != "" || m.nick {
		return v
	}
	return setup.Nick(strings.Join(strings.Fields(m.field[0].value), " "))
}

// identity reports whether the screen is the You step.
func (m *Model) identity() bool {
	return !m.manage && m.step != nil && m.step.Name == "identity" && len(m.field) == 2
}

// typing is f, about to be edited. On the You step the nick doesn't follow
// the name as it is typed: editing the name empties a nick rapt filled in,
// and editing the nick makes it the person's own.
func (m *Model) typing(f *input) *input {
	switch {
	case !m.identity():
	case m.on == 0 && !m.nick:
		m.field[1].value = ""
	case m.on == 1:
		m.nick = true
	}
	return f
}

// arrive fills the You step's nick from the name, once the focus reaches
// it, unless the person typed a nick of their own.
func (m *Model) arrive() {
	if m.identity() && m.on == 1 && !m.nick {
		m.field[1].value = setup.Nick(strings.Join(strings.Fields(m.field[0].value), " "))
	}
}

// fields moves the focus among the screen's text fields: tab, ↓ and enter
// to the next one, shift+tab and ↑ back; enter on the last does the
// screen's action, last.
func (m *Model) fields(key string, last func() tea.Cmd) tea.Cmd {
	n := len(m.field)
	switch key {
	case "tab", "down":
		m.on = (m.on + 1) % n
	case "shift+tab", "up":
		m.on = (m.on + n - 1) % n
	case "enter":
		if m.on < n-1 {
			m.on++
			m.arrive()
			return nil
		}
		return last()
	}
	m.arrive()
	return nil
}

// enterKey is what enter does on the field with the focus: next, or the
// screen's action, what, on the last field.
func (m *Model) enterKey(what string) string {
	if m.on < len(m.field)-1 {
		return "enter next"
	}
	return "enter " + what
}

func (m *Model) identityKey(key string) tea.Cmd {
	if key == "esc" {
		m.on = 0
		return nil
	}
	return m.fields(key, func() tea.Cmd {
		v := strings.Join(strings.Fields(m.field[0].value), " ")
		n := m.nickOf()
		switch {
		case v == "":
			m.on, m.note = 0, "Type your name first."
			return nil
		case n == "":
			m.on, m.note = 1, "Pick a nick: rapt can't make one from your name."
			return nil
		}
		return m.run("Creating your identity and signing key…", map[string]any{"name": v, "nick": n})
	})
}

func (m *Model) hubKey(key string) tea.Cmd {
	switch m.phase {
	case "":
		return m.list(key, 2, func(i int) tea.Cmd {
			m.how, m.phase = []string{"start", "join"}[i], "where"
			m.field, m.on = []*input{{}}, 0
			return nil
		})
	case "where":
		switch key {
		case "esc":
			m.phase, m.note, m.on = "", "", map[string]int{"start": 0, "join": 1}[m.how]
		case "enter":
			v := strings.TrimSpace(m.field[0].value)
			switch {
			case v == "":
				m.note = map[string]string{"start": "Give the new hub's URL or folder first.", "join": "Paste the join line first."}[m.how]
			case m.how == "start":
				return m.run("Starting the hub…", map[string]any{"how": "start", "where": v})
			default:
				fp, err := m.deps.JoinLine(v)
				if err != nil {
					m.note = err.Error()
					return nil
				}
				m.admin, m.phase, m.note = fp, "check", ""
			}
		}
	case "check":
		switch key {
		case "esc":
			m.phase, m.note = "where", ""
		case "enter":
			return m.joinNow()
		}
	case "taken":
		switch key {
		case "esc":
			m.phase, m.note = "check", ""
			m.field = []*input{{value: m.joinText()}}
		case "enter":
			n := strings.TrimSpace(m.field[0].value)
			m.busy, m.note = "Changing your nick…", ""
			return func() tea.Msg { return renamedMsg{m.deps.Rename(n)} }
		}
	}
	return nil
}

// joinText is the join line typed, kept while the nick is changed.
func (m *Model) joinText() string {
	return m.step.Facts["line"]
}

// joinNow joins the hub with the join line typed.
func (m *Model) joinNow() tea.Cmd {
	line := m.step.Facts["line"]
	if m.phase != "taken" {
		line = strings.TrimSpace(m.field[0].value)
		m.step.Facts["line"] = line
	}
	return m.run("Joining the hub…", map[string]any{"how": "join", "where": line})
}

func (m *Model) projectKey(key string) tea.Cmd {
	switch m.phase {
	case "":
		return m.list(key, 2, func(i int) tea.Cmd {
			if i == 1 {
				return m.run("", map[string]any{"choice": "no"})
			}
			m.phase, m.on = "fields", 1
			return nil
		})
	case "fields":
		if key == "esc" {
			m.phase, m.on, m.note = "", 0, ""
			return nil
		}
		return m.fields(key, func() tea.Cmd {
			what := "Registering this repo…"
			if m.step.Facts["admin"] == "yes" {
				what = "Registering and approving this repo…"
			}
			return m.run(what, map[string]any{"choice": "yes",
				"slug": strings.TrimSpace(m.field[0].value), "description": strings.TrimSpace(m.field[1].value), "allow": strings.TrimSpace(m.field[2].value)})
		})
	}
	return nil
}

// View draws the wizard. Once it quits it draws nothing: Final is printed
// in its place, uncut, so the join line and fingerprint stay whole in the
// terminal.
func (m *Model) View() tea.View {
	if m.quit {
		return tea.NewView("")
	}
	return tea.NewView(m.Screen())
}

// Final is what stays in the terminal once the wizard quits: what is set
// up, or where the person stopped.
func (m *Model) Final() string {
	switch {
	case m.over && m.said != "":
		return m.said + "\n"
	case m.over:
		return ""
	case m.done != nil:
		return m.doneScreen()
	case m.manage && m.fail == "" && m.status.Nick != "":
		return strings.Join(m.summary(), "\n") + "\n"
	case m.manage && m.fail == "":
		return ""
	case m.fail != "":
		return red.Styled(flow.Printable(m.fail)) + "\n" // an error can quote a remote's text
	}
	return "Stopped. What is set up stays set up: run 'rapt setup' again to go on.\n"
}

// Screen is the screen shown now, keys at the bottom.
func (m *Model) Screen() string {
	if m.done != nil {
		return m.doneFrames()
	}
	if m.manage && m.status.Nick != "" {
		return m.manageFrames()
	}
	if m.step == nil {
		return faint.Styled(m.busy) + "\n"
	}
	var b []string
	key, keys := m.body(&b)
	n, label := stepOf(key)
	w := m.frameW()
	if w < wideW || n == 0 {
		if n > 0 {
			label = fmt.Sprintf("%d/%d · %s", n, len(stepList), label)
		}
		return m.layout(box(label, b, w, 0), keys)
	}
	main := box(label, b, w-railW, len(stepList))
	return m.layout(beside(box("rapt setup", m.rail(n), railW, len(main)-2), main), keys)
}

// rail is the step list: done ✓, skipped –, the one shown ●, next ○.
func (m *Model) rail(now int) []string {
	var out []string
	for i, s := range stepList {
		switch n := i + 1; {
		case n < now && s.key == "connect" && m.skip:
			out = append(out, dim.Render("– "+s.label))
		case n < now:
			out = append(out, tick.Render("✓")+" "+s.label)
		case n == now:
			out = append(out, accent.Render("● "+s.label))
		default:
			out = append(out, dim.Render("○")+" "+s.label)
		}
	}
	return out
}

// noteStyle is a note red, unless it says what a key did.
func noteStyle(s string) string {
	if strings.HasPrefix(s, "Copied ") {
		return green.Styled(s)
	}
	return red.Styled(s)
}

// whole marks l to be cut at the frame's width only, no character lost.
func whole(l string) string { return "\x00" + l }

// item is a list item, ❯ and highlighted if it has the focus.
func (m *Model) item(i int, s string) string {
	if i == m.on {
		return focus(accent.Render("❯ " + s))
	}
	return "  " + s
}

// fieldLine is a text field, highlighted with the cursor if it has the
// focus.
func (m *Model) fieldLine(i int, f *input, width int) string {
	label := ""
	if f.label != "" {
		label = fmt.Sprintf("%-*s ", width, f.label)
	}
	if i == m.on && m.busy == "" {
		return focus(accent.Render("❯ "+label) + f.value + accent.Render("█"))
	}
	v := f.value
	if v == "" && f.hint != "" {
		v = faint.Styled(f.hint)
	}
	return "  " + label + v
}

// body is the step's screen, the step it belongs to (stepList) and its
// keys.
func (m *Model) body(b *[]string) (key, keys string) {
	st, add := m.step, func(l ...string) { *b = append(*b, l...) }
	key = st.Name
	if key == "share" || key == "fingerprint" {
		key = "hub"
	}
	switch st.Name {
	case "connect":
		if st.Facts["update"] == "yes" {
			add(bold.Styled("Update rapt in Claude Code?"), "This rapt changes "+cmpOr(st.Facts["changes"], "its files")+", for every Claude Code session on this machine.")
			add("Restart rapt and Claude Code after updating. Both sides need rapt v0.2 or later to exchange documents.")
			if n := st.Facts["notice"]; n != "" {
				add(n + ".")
			}
			add("", m.item(0, "Update"), m.item(1, "Not now"))
			return key, "↑↓ choose · enter select"
		}
		what := "Every Claude Code session on this machine gets rapt's tools and /rapt, and rules that keep the agent's file tools out of rapt's files."
		if st.Facts["sandbox"] == "yes" {
			what += " Claude Code's command sandbox is turned on in rapt's own panes only."
		}
		add(bold.Styled("Connect rapt to Claude Code?"), what, "", m.item(0, "Connect"), m.item(1, "Not now"))
		return key, "↑↓ choose · enter select"
	case "identity":
		add(bold.Styled("Who are you?"), "Your name, as teammates see it in rapt, and your nick.", "",
			m.fieldLine(0, m.field[0], 9), m.fieldLine(1, m.field[1], 9), "", faint.Styled("A nick is "+nickHint+"."))
		if m.on == 0 {
			return key, "type your name · ↑↓ field · enter next"
		}
		return key, "type the nick · ↑↓ field · enter continue"
	case "hub":
		return m.hubBody(add)
	case "share":
		add(bold.Styled("Your hub is ready."), "Send teammates this line; they paste it into 'rapt setup' to join:", "",
			whole(st.Facts["join"]), "",
			"Your fingerprint: "+bold.Styled(st.Facts["fingerprint"]),
			"Teammates check it with you in person or on a call before they join.")
		return key, "c copy the join line · enter continue"
	case "fingerprint":
		team := hubName(st.Facts["team"])
		if who := st.Facts["who"]; who == "you" {
			add(bold.Styled("You joined "+team+"."), "An admin approves you next. Tell them your fingerprint, in person or on a call:")
		} else {
			key = "project"
			add(bold.Styled("An admin of "+team+" approves "+who+" next."), "Tell them your fingerprint, in person or on a call:")
		}
		add("", whole(bold.Styled(st.Facts["fingerprint"])))
		return key, "c copy · enter continue"
	case "project":
		repo := cmpOr(st.Facts["slug"], "this repo")
		if m.phase == "" {
			add(bold.Styled("Let teammates' agents ask this repo, "+repo+"?"),
				"Questions come to you; nothing leaves this machine until you approve an answer.", "",
				m.item(0, "Register it"), m.item(1, "Not now"))
			return key, "↑↓ choose · enter select"
		}
		next := "An admin approves it next."
		switch {
		case st.Facts["admin"] == "yes":
			next = "As the hub's admin, you approve it here too: it is your own."
		case st.Facts["waiting"] == "yes":
			next = "An admin approves you first, then it."
		}
		add(bold.Styled("Register "+repo), "rapt publishes a project card to your hub: its name, your description and the repo's origin URL, without credentials. "+next, "")
		for i, f := range m.field {
			add(m.fieldLine(i, f, 12))
		}
		return key, "↑↓ field · " + m.enterKey("register") + " · esc back"
	}
	add(st.Message)
	return st.Name, "enter continue"
}

func (m *Model) hubBody(add func(...string)) (key, keys string) {
	key = "hub"
	switch m.phase {
	case "":
		add(bold.Styled("Your team's hub"), "The hub is a git repo your team shares, on any host.", "",
			m.item(0, "Start a new hub (I'm the admin)"), m.item(1, "Join my team's hub (I have a join line)"))
		return key, "↑↓ choose · enter select"
	case "where":
		if m.how == "start" {
			add(bold.Styled("Start a new hub"), "An empty git repo: its https:// or ssh:// URL, or, to try rapt alone, a folder such as ~/rapt-hub.", "", m.fieldLine(0, m.field[0], 0))
			return key, "enter start · esc back"
		}
		add(bold.Styled("Join my team's hub"), "Paste the join line your admin sent you.", "", m.fieldLine(0, m.field[0], 0))
		return key, "enter next · esc back"
	case "check":
		add(bold.Styled("Join my team's hub"), "Your admin's fingerprint, from the join line:", "", whole("  "+bold.Styled(m.admin)), "",
			"Check it with your admin in person or on a call: it must be exactly theirs.")
		return key, "enter it matches: join · esc back"
	case "taken":
		add(bold.Styled("Join my team's hub"), "Someone on this hub is "+m.step.Facts["nick"]+" already. Pick another nick:", "", m.fieldLine(0, m.field[0], 0))
		return key, "enter join · esc back"
	}
	return key, ""
}

// sentence is s with its first letter upper case.
func sentence(s string) string {
	r := []rune(s)
	if len(r) > 0 {
		r[0] = unicode.ToUpper(r[0])
	}
	return string(r)
}

func cmpOr(s, or string) string {
	if s == "" {
		return or
	}
	return s
}

// hubName is how the screens name the hub.
func hubName(team string) string {
	if team == "" {
		return "your hub"
	}
	return fmt.Sprintf("the hub %.40q", team)
}

// done is what the done screen says, for Final in plain lines and on
// screen in frames.
type done struct {
	head  string
	rows  [][2]string // what is set up: its name, how it is
	notes [][]string  // what can come later, each its own lines
	join  string      // the line teammates join with
	cmds  []string    // commands waiting for the person
	next  []string    // the next step
}

// doneOf is what is set up, and the one next step.
func (m *Model) doneOf() done {
	f := m.done.Facts
	if f == nil {
		f = map[string]string{}
	}
	d := done{head: "rapt is set up.", join: f["join"], cmds: m.done.Commands}
	if f["member"] == "waiting" {
		d.head = "rapt is set up, but for one step: an admin approves you."
	}
	row := func(k, v string) { d.rows = append(d.rows, [2]string{k, v}) }
	if f["nick"] != "" {
		row("You", f["name"]+" · nick "+f["nick"])
		row("Fingerprint", f["fingerprint"])
	}
	hubLine := hubName(f["team"])
	switch {
	case f["admin"] == "yes":
		hubLine += ", you are its admin"
	case f["member"] == "waiting":
		hubLine += ", an admin approves you next"
	}
	if f["member"] != "" {
		row("Hub", hubLine)
	}
	repo := ""
	switch {
	case f["repo_home"] == "yes":
		row("This repo", "none: your home folder is not offered as a repo")
	case f["repo"] == "":
		row("This repo", "none: rapt setup ran outside a git repo")
	case f["project"] != "":
		state := map[string]string{
			"approved":         "approved",
			"waiting":          "an admin approves it next",
			"waiting for you":  "waiting for your approval: rapt project approve " + f["project"],
			"waiting with you": "an admin approves you first, then it",
		}[f["project_state"]]
		row("This repo", f["project"]+", "+state)
		repo = f["repo"]
	default:
		row("This repo", "not registered")
	}
	row("Claude Code", map[string]string{
		"connected":     "connected",
		"updated":       "connected, updated now",
		"not now":       "not connected: rapt setup connects it later",
		"not updated":   "connected, not updated: rapt setup updates it later",
		"not installed": "not installed",
	}[f["claude"]])
	if f["claude"] == "not now" || f["claude"] == "not installed" {
		d.notes = append(d.notes, []string{"Later, 'rapt ui' keeps agents out of rapt's files in its own Claude panes; 'rapt integration install claude' keeps the agent's file tools out of them in other sessions."})
	}
	if fix := strings.TrimSpace(f["sandbox_fix"]); fix != "" {
		d.notes = append(d.notes, append([]string{"Optional: Claude Code's command sandbox can't run here yet; rapt works without it."}, strings.Split(fix, "\n")...))
	}
	switch {
	case f["member"] == "waiting" && f["project"] != "":
		d.next = []string{"Next: tell your admin your fingerprint. Once they approved you and " + f["project"] + ", run 'rapt' for the workspace."}
	case f["member"] == "waiting":
		d.next = []string{"Next: tell your admin your fingerprint. Once they approved you, run 'rapt' for the workspace; to register a repo, run 'rapt setup' inside it."}
	case repo != "" && (f["claude"] == "connected" || f["claude"] == "updated" || f["claude"] == "not updated"):
		d.next = []string{"Next: " + bold.Styled("cd "+shellQuote(repo)+" && claude"), "Or run 'rapt' for the workspace."}
	case f["repo"] == "":
		d.next = []string{"Next: run 'rapt' for the workspace. To register a repo, run 'rapt setup' inside it."}
	default:
		d.next = []string{"Next: run 'rapt' for the workspace."}
	}
	return d
}

// doneScreen is what is set up, and the one next step, in plain lines:
// what stays in the terminal, every line whole.
func (m *Model) doneScreen() string {
	d := m.doneOf()
	out := []string{bold.Styled(d.head), ""}
	for _, r := range d.rows {
		out = append(out, fmt.Sprintf("  %-12s %s", r[0], r[1]))
	}
	for _, n := range d.notes {
		out = append(append(out, ""), n...)
	}
	if d.join != "" {
		out = append(out, "", "Teammates join with this line; send it to them:", d.join)
	}
	if len(d.cmds) > 0 {
		out = append(out, "", "Waiting for you, in your terminal:")
		for _, l := range d.cmds {
			out = append(out, "  "+l)
		}
	}
	out = append(append(out, ""), d.next...)
	return strings.Join(out, "\n") + "\n"
}

// doneFrames is the done screen while the wizard runs: what is set up,
// the join line, commands waiting and the next step, each in its frame.
func (m *Model) doneFrames() string {
	d, w := m.doneOf(), m.frameW()
	b := []string{bold.Styled(d.head), ""}
	for _, r := range d.rows {
		b = append(b, fmt.Sprintf("%-12s %s", r[0], r[1]))
	}
	for _, n := range d.notes {
		b = append(append(b, ""), n...)
	}
	rows := box("rapt setup", b, w, 0)
	keys := "enter quit"
	if d.join != "" {
		rows = append(rows, box("Join line", []string{"Teammates join with this line; send it to them:", whole(d.join)}, w, 0)...)
		keys = "c copy the join line · enter quit"
	}
	if len(d.cmds) > 0 {
		c := []string{"Waiting for you, in your terminal:"}
		for _, l := range d.cmds {
			c = append(c, "  "+l)
		}
		rows = append(rows, box("Waiting for you", c, w, 0)...)
	}
	next := []string{sentence(strings.TrimPrefix(d.next[0], "Next: "))}
	rows = append(rows, box("Next", append(next, d.next[1:]...), w, 0)...)
	return m.layout(rows, keys)
}

// shellQuote is p as a POSIX shell word: as it is if it needs no quotes.
func shellQuote(p string) string {
	if p != "" && strings.IndexFunc(p, func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("/._-~:\\", r))
	}) < 0 {
		return p
	}
	return "'" + strings.ReplaceAll(p, "'", `'\''`) + "'"
}
