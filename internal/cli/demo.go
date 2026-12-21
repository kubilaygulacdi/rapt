package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/kubilaygulacdi/rapt/internal/envvar"
	"github.com/kubilaygulacdi/rapt/internal/tui/inbox"
)

func demoCmd() *command {
	return &command{
		name:  "demo",
		short: "Try a two-person exchange locally with sample drafts",
		long: `Try both sides of a refund integration in the real inbox. Requires Git
and an interactive terminal with mouse support. The drafts are examples.
No Claude session, account or external hub is used. Press q to leave.
The two identities, repos and local hub are temporary. The thread Refund
events moves between NEEDS YOU, WAITING and WITH AGENT as each side acts;
the line at the bottom says where to find it and what to press.`,
		run: func(ctx context.Context, env Env, args []string) error {
			if err := noArgs(args); err != nil {
				return err
			}
			if !interactive(env) {
				return errors.New("run rapt demo in an interactive terminal")
			}
			term, err := terminal(env, "demo", "the sample drafts", "", "Nothing was sent")
			if err != nil {
				return err
			}
			defer term.Close()
			fmt.Fprintln(env.Stdout, "Setting up Alex and Emma locally with sample drafts. No Claude session required.")
			return runDemo(ctx, env, term)
		},
	}
}

func runDemo(ctx context.Context, env Env, term io.ReadWriter) (err error) {
	root, err := os.MkdirTemp("", "rapt-demo-")
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, os.RemoveAll(root)) }()
	base, err := filepath.Abs(root)
	if err != nil {
		return err
	}
	alex, emma, err := demoTeam(ctx, env, base)
	if err != nil {
		return err
	}
	thread, err := demoDraft(ctx, alex, "")
	if err != nil {
		return err
	}
	for i, user := range []Env{alex, emma, emma, alex} {
		if i == 2 {
			if _, err := demoDraft(ctx, emma, thread); err != nil {
				return err
			}
		}
		next, err := demoInbox(ctx, user, term, thread, i)
		if err != nil || !next {
			return err
		}
	}
	return nil
}

// Each participant has a private home. Only the throwaway local Git remote
// is shared. Do not inherit Git redirects, templates, signing or hooks.
func demoUser(ctx context.Context, parent Env, base, name, repo, source string) (Env, string, error) {
	home := filepath.Join(base, strings.ToLower(name))
	dir := filepath.Join(home, repo)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return Env{}, "", err
	}
	vars := []string{"RAPT_HOME=" + filepath.Join(home, ".rapt"), "HOME=" + home, "USERPROFILE=" + home, "GIT_CONFIG_GLOBAL=" + os.DevNull, "GIT_CONFIG_NOSYSTEM=1", "GIT_ALLOW_PROTOCOL=file", "GIT_TERMINAL_PROMPT=0"}
	for _, key := range []string{"PATH", "SystemRoot", "ComSpec", "TEMP", "TMP", "TMPDIR", "PATHEXT", "TERM", "LANG"} {
		if v := parent.Getenv(key); v != "" {
			vars = append(vars, key+"="+v)
		}
	}
	user := parent
	user.Getwd = func() (string, error) { return dir, nil }
	user.Environ = func() []string { return vars }
	user.Getenv = func(k string) string { return envvar.Host.Get(vars, k) }
	if err := os.WriteFile(filepath.Join(dir, "refunds.ts"), []byte(source), 0600); err != nil {
		return Env{}, "", err
	}
	for _, args := range [][]string{
		{"init", "-q", "-b", "main", "--template="},
		{"add", "refunds.ts"},
		{"-c", "user.name=" + name, "-c", "user.email=" + strings.ToLower(name) + "@example.com", "commit", "-qm", "Handle refunds"},
	} {
		cmd := exec.CommandContext(ctx, "git", args...)
		cmd.Dir, cmd.Env = dir, vars
		if out, err := cmd.CombinedOutput(); err != nil {
			return Env{}, "", fmt.Errorf("create %s: %w %s", repo, err, out)
		}
	}
	if err := demoSetup(ctx, user, "register", "user", "--handle", strings.ToLower(name), "--name", name); err != nil {
		return Env{}, "", err
	}
	_, id, err := hubOpts(user)
	if err != nil {
		return Env{}, "", err
	}
	return user, id.PublicKey().Fingerprint(), nil
}

func demoSetup(ctx context.Context, user Env, args ...string) error {
	var stderr strings.Builder
	user.Stdout, user.Stderr, user.Stdin = io.Discard, &stderr, strings.NewReader("")
	user.TTY, user.IsTerminal, user.OutIsTerminal = nil, nil, nil
	if newRoot().exec(ctx, user, args) != exitOK {
		return errors.New(strings.TrimSpace(stderr.String()))
	}
	return nil
}

func demoTeam(ctx context.Context, env Env, base string) (Env, Env, error) {
	alex, aKey, err := demoUser(ctx, env, base, "Alex", "merchant-ui", `export function waitForRefund(id: string) {
  return setInterval(() => fetch("/refunds/" + id), 5000)
}
`)
	if err != nil {
		return Env{}, Env{}, err
	}
	emma, eKey, err := demoUser(ctx, env, base, "Emma", "payments-api", `type State = "pending" | "paid" | "failed"
export function onRefundChange(id: string, state: State) {
  return { event: "refund.updated", payload: { id, state } }
}
`)
	if err != nil {
		return Env{}, Env{}, err
	}
	hub := filepath.Join(base, "Payments.git")
	for _, step := range []struct {
		user Env
		args []string
	}{
		{alex, []string{"hub", "init", hub}},
		{emma, []string{"hub", "join", "--admin-fingerprint", aKey, hub}},
		{alex, []string{"team", "approve", "--fingerprint", eKey, "emma"}},
		{alex, []string{"register", "project"}},
		{alex, []string{"project", "approve", "--fingerprint", aKey, "merchant-ui"}},
		{emma, []string{"register", "project"}},
		{alex, []string{"project", "approve", "--fingerprint", eKey, "payments-api"}},
	} {
		if err := demoSetup(ctx, step.user, step.args...); err != nil {
			return Env{}, Env{}, err
		}
	}
	return alex, emma, nil
}

func demoDraft(ctx context.Context, user Env, thread string) (string, error) {
	f, err := openFlow(ctx, user)
	if err != nil {
		return "", err
	}
	ref, err := repoRef(ctx, user)
	if err != nil {
		return "", err
	}
	slug, body := "payments-api", "# Refund events\n\nThe merchant dashboard polls every five seconds. Which event can replace polling?\nWhat fields tell us whether a refund succeeded or failed?\n"
	if thread != "" {
		slug, body = "", "# Refund events\n\nUse refund.updated with { id, state }. Match the refund by id.\nStop polling when state changes from pending to paid or failed.\n"
	}
	msg, err := f.Document(slug, thread, body, ref, now())
	return msg.Thread, err
}

// A step owns one real inbox. Only a completed sync can advance the tour.
// Pass input and mouse coordinates through unchanged, including on a gate.
type demoScreen struct {
	fullScreen
	thread              string
	step, width, height int
	next                bool
}

func demoInbox(ctx context.Context, user Env, term io.ReadWriter, thread string, step int) (bool, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	box := inbox.New(ctx, tuiDeps(user, term))
	defer box.Close()
	screen := &demoScreen{fullScreen: fullScreen{box}, thread: thread, step: step}
	_, err := tea.NewProgram(screen, append(teaIO(term), tea.WithContext(ctx))...).Run()
	return screen.next, err
}

func (s *demoScreen) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	if size, ok := msg.(tea.WindowSizeMsg); ok {
		s.width, s.height = size.Width, size.Height
		if size.Height > 2 {
			size.Height -= 2
		}
		msg = size
	}
	_, cmd := s.fullScreen.Update(msg)
	if !s.Gated() && s.step < 3 {
		sent, given := s.DocumentProgress(s.thread)
		if s.step == 0 && sent == 1 || s.step == 1 && given == 1 || s.step == 2 && sent == 2 {
			s.next = true
			return s, tea.Quit
		}
	}
	return s, cmd
}

func (s *demoScreen) View() tea.View {
	v := s.fullScreen.View()
	if s.height <= 2 {
		return v
	}
	person := []string{"Alex  /  merchant-ui", "Emma  /  payments-api", "Emma  /  payments-api", "Alex  /  merchant-ui"}[s.step]
	// The list says where Refund events is; the open thread names its next
	// controls and where the thread moves. Each fits 80 columns.
	hints := [4][2]string{
		{"Your draft Refund events is under NEEDS YOU. Press Enter to open it.",
			"Press m > Approve and click Yes. Once sent, it moves to WAITING."},
		{"Alex's Refund events arrived under NEEDS YOU. Press Enter to open it.",
			"Press m > Give to agent. It waits for an agent under WAITING. None runs here."},
		{"A sample reply in Refund events is under NEEDS YOU. Press Enter to open it.",
			"Press m > Approve and click Yes. Once sent, it moves to WAITING."},
		{"Emma replied. Refund events is under NEEDS YOU. Press Enter to open it.",
			"No Claude session waits here: the reply stays under NEEDS YOU. q to finish."},
	}
	hint := hints[s.step][0]
	if s.Wide() {
		hint = hints[s.step][1]
	}
	if thread, _ := s.Selected(); thread == "" && (s.step == 1 || s.step == 3) {
		if sent, _ := s.DocumentProgress(s.thread); sent > 0 {
			hint = "Thread removed. Press q to exit and run rapt demo to start over."
		}
	}
	if s.Gated() {
		hint = "Review the text. Click Yes to send locally or press Esc to go back."
	}
	title := fmt.Sprintf(" LOCAL DEMO   %d/4   %s   |   sample drafts   |   q quit", s.step+1, person)
	v.Content += "\n\x1b[1;36m" + ansi.Truncate(title, s.width, "…") + "\x1b[0m\n" + ansi.Truncate(" "+hint, s.width, "…")
	return v
}
