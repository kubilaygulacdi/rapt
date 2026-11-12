package cli

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"slices"
	"strings"
	"syscall"
	"time"
	"unsafe"

	"github.com/kubilaygulacdi/poke/internal/audit"
	"github.com/kubilaygulacdi/poke/internal/config"
	"github.com/kubilaygulacdi/poke/internal/drafts"
	"github.com/kubilaygulacdi/poke/internal/flow"
	"github.com/kubilaygulacdi/poke/internal/message"
	"github.com/kubilaygulacdi/poke/internal/responder"
)

func askCmd() *command {
	return draftCmd("ask", "<project>", "Draft a request to a teammate's project", `Draft a request to a project. --file is its markdown, with the sections
## Context, ## What we plan, ## What we need from <project>, ## Questions
(a **Q1.**, **Q2.**, ... line per question), ## Rules and ## Answer format.
poke adds the front matter: a new thread id, you, the project's owners and,
run in a project's repo, its HEAD commit.`,
		func(ctx context.Context, env Env, f *flow.Flow, slug, body string) (message.Message, error) {
			ref, err := repoRef(ctx, env, "")
			if err != nil {
				return message.Message{}, err
			}
			return f.Ask(slug, body, ref, now())
		})
}

func replyCmd() *command {
	return draftCmd("reply", "<thread>", "Draft the answer to a request to your project", `Draft the answer to a thread's request, as an owner of its project. --file
is its markdown, with the sections ## Sources used, ## Read first, ## Answers
(an **A<n>.** [answered|not_found|by_human] line per answer) and ## Still
open. Its ref is the HEAD commit of the project's repo as mapped here.`,
		func(ctx context.Context, env Env, f *flow.Flow, thread, body string) (message.Message, error) {
			return f.Reply(thread, body, now(), func(slug string) (message.Ref, error) { return repoRef(ctx, env, slug) })
		})
}

// draftCmd is ask or reply: draft makes the draft from --file's text.
func draftCmd(name, arg, short, long string, draft func(context.Context, Env, *flow.Flow, string, string) (message.Message, error)) *command {
	var file string
	return &command{
		name: name, args: arg, short: short + "; nothing is sent until you approve it",
		long:  long + "\n\nNothing is sent: review the draft and send it with 'poke approve <thread>'.",
		flags: func(fs *flag.FlagSet) { fs.StringVar(&file, "file", "", "the message's markdown") },
		run: func(ctx context.Context, env Env, args []string) error {
			if len(args) != 1 || file == "" {
				return usageError{"want one argument, " + arg + ", and --file"}
			}
			b, err := os.ReadFile(file)
			if err != nil {
				return fmt.Errorf("read --file: %w", err)
			}
			f, err := openFlow(ctx, env)
			var m message.Message
			if err == nil {
				m, err = draft(ctx, env, f, args[0], strings.TrimSuffix(string(b), "\n")+"\n")
			}
			if err != nil {
				return err
			}
			fmt.Fprintf(env.Stdout, "Drafted the %s in thread %s: %s.\nNothing was sent; review it with 'poke approve %s'.\n", m.Kind, m.Thread, about(m), m.Thread)
			return nil
		},
	}
}

func approveCmd() *command {
	var edit bool
	return &command{
		name:  "approve",
		args:  "<thread>",
		short: "Read your draft's exact bytes, then sign and send it (on a terminal)",
		long: `Show the exact bytes of your draft in a thread, as poke will sign and push
them to the hub, through $PAGER if it is set; --edit opens the draft in
$EDITOR first. To send it, type the thread id. approve uses only the terminal
it runs in the foreground of, and no flag skips the typing: your coding agent
can draft, only you can send. Anything else stops, and the draft is kept.`,
		flags: func(fs *flag.FlagSet) { fs.BoolVar(&edit, "edit", false, "edit the draft in $EDITOR first") },
		run: func(ctx context.Context, env Env, args []string) error {
			if len(args) != 1 || !message.ValidThreadID(args[0]) {
				return usageError{"want one argument, a <thread> id like T-7f3k9q"}
			}
			err := errors.New("there is none")
			var term io.ReadWriteCloser
			if env.TTY != nil {
				term, err = env.TTY()
			}
			if err != nil {
				return fmt.Errorf("approve shows the draft and reads your confirmation only on the terminal it runs in the foreground of, and %v: run 'poke approve %s' yourself in a terminal, not through an agent or a '!' shell. Nothing was sent", err, args[0])
			}
			defer term.Close()
			f, err := openFlow(ctx, env)
			unlock := func() {}
			if err == nil {
				unlock, err = f.Lock(args[0])
			}
			if err != nil {
				return err
			}
			defer unlock()
			m, err := f.Draft(args[0])
			if err == nil && edit {
				m, err = editDraft(ctx, env, term, f, m)
			}
			var o flow.Outgoing
			if err == nil {
				o, err = f.Prepare(m)
			}
			if err == nil {
				err = show(ctx, env, term, o)
			}
			if err != nil {
				return err
			}
			line, _ := bufio.NewReader(term).ReadString('\n')
			sent, commit, err := f.Approve(ctx, o, strings.TrimSpace(line))
			if !sent {
				fmt.Fprintln(term)
				return err
			}
			fmt.Fprintf(env.Stdout, "Sent %s (hub commit %s).\n", o.Path, cmp.Or(commit, "unknown"))
			if err != nil {
				fmt.Fprintf(env.Stderr, "poke approve: warning: the message was sent, but %v\n", err)
			}
			return nil
		},
	}
}

// gutter starts every line of the bytes approve shows, and more every
// screen line a long line wraps onto, so no line of the text can pass for
// poke's own output.
const gutter, more = "│ ", "│↪ "

// show writes o's exact bytes to the terminal, laid out by screen, through
// $PAGER if set; then their size and SHA-256, and the prompt.
func show(ctx context.Context, env Env, term io.ReadWriter, o flow.Outgoing) error {
	var b bytes.Buffer
	fmt.Fprintf(&b, "poke will sign and push exactly these bytes as %s; each line follows %q, a wrapped one goes on after %q, and a tab shows as →:\n", o.Path, gutter, more)
	b.WriteString(screen(string(o.Bytes), width(term)))
	var err error
	if pager := env.Getenv("PAGER"); pager != "" {
		err = shell(ctx, env, term, pager, &b)
	} else {
		_, err = term.Write(b.Bytes())
	}
	if err == nil {
		_, err = fmt.Fprintf(term, "%d bytes, sha256 %x\nType %s to sign and send it, anything else to stop: ", len(o.Bytes), sha256.Sum256(o.Bytes), o.Msg.Thread)
	}
	return err
}

// screen lays text out for a terminal width columns wide: each line after
// the gutter, each tab as tabs draws it, and a line too long for the
// terminal hard-wrapped onto screen lines after the continuation gutter,
// so the terminal never wraps one itself. A non-ASCII rune counts as two
// columns: wrapping early, never late.
func screen(text string, width int) string {
	cols := func(r rune) int { return 1 + min(int(r)/0x80, 1) }
	var b strings.Builder
	for line := range strings.Lines(text) {
		b.WriteString(gutter)
		used := 3 // the gutter, its │ counted as two
		for _, r := range tabs(strings.TrimSuffix(line, "\n")) {
			if used+cols(r) > max(width, 20) {
				b.WriteString("\n" + more)
				used = 5
			}
			b.WriteRune(r)
			used += cols(r)
		}
		b.WriteString("\n")
	}
	return b.String()
}

// tabs shows each tab in s as → and the spaces to the next 8-column stop.
func tabs(s string) string {
	var b strings.Builder
	col := 0
	for _, r := range s {
		if r == '\t' {
			n := 8 - col%8
			b.WriteString("→" + strings.Repeat(" ", n-1))
			col += n
		} else {
			b.WriteRune(r)
			col++
		}
	}
	return b.String()
}

// width is the terminal's width in columns (TIOCGWINSZ), 80 if unknown.
func width(term io.Writer) int {
	var ws struct{ Row, Col, X, Y uint16 }
	if f, ok := term.(*os.File); ok {
		if _, _, e := syscall.Syscall(syscall.SYS_IOCTL, f.Fd(), syscall.TIOCGWINSZ, uintptr(unsafe.Pointer(&ws))); e == 0 && ws.Col > 0 {
			return int(ws.Col)
		}
	}
	return 80
}

// editDraft has the user edit m's file in $EDITOR, on a 0600 copy in the
// data directory, and makes the result the draft.
func editDraft(ctx context.Context, env Env, term io.ReadWriter, f *flow.Flow, m message.Message) (message.Message, error) {
	p, err := config.Resolve(env.Getenv)
	if err == nil && env.Getenv("EDITOR") == "" {
		err = errors.New("--edit needs $EDITOR")
	}
	b, rerr := message.Render(m)
	var tmp *os.File
	if err = cmp.Or(err, rerr); err == nil {
		tmp, err = os.CreateTemp(p.Data, ".edit-*.md")
	}
	if err != nil {
		return m, err
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.Write(b)
	if err = cmp.Or(err, tmp.Close()); err == nil {
		err = shell(ctx, env, term, env.Getenv("EDITOR")+` "$1"`, nil, tmp.Name())
	}
	if err == nil {
		b, err = os.ReadFile(tmp.Name())
	}
	if err != nil {
		return m, fmt.Errorf("edit the draft: %w", err)
	}
	return f.Edit(m, b)
}

// shell runs script with sh on the terminal, reading stdin if set.
func shell(ctx context.Context, env Env, term io.ReadWriter, script string, stdin io.Reader, args ...string) error {
	cmd := exec.CommandContext(ctx, "sh", append([]string{"-c", script, "sh"}, args...)...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = stdin, term, env.Stderr
	if t, ok := term.(*os.File); ok && stdin == nil {
		cmd.Stdin = t
	}
	if env.Environ != nil {
		cmd.Env = env.Environ()
	}
	return cmd.Run()
}

func inboxCmd() *command {
	return &command{
		name:  "inbox",
		short: "Sync, then list requests to your projects and answers to your requests",
		long: `Sync the hub, then list the requests to projects you own that you have not
answered, and the answers to your requests. Each message is checked: its
format, its sender's signature with their current key, and that the sender
may write it (may poke the project; owns it, to answer). A message failing a
check is listed as invalid, with the reason, and never acted on.`,
		run: func(ctx context.Context, env Env, args []string) error {
			if err := noArgs(args); err != nil {
				return err
			}
			f, err := openFlow(ctx, env)
			var reqs, answers, invalid []flow.Msg
			if err == nil {
				reqs, answers, invalid, err = f.Inbox()
			}
			for _, s := range []struct {
				title string
				msgs  []flow.Msg
			}{{"Requests to your projects", reqs}, {"Answers to your requests", answers}, {"Invalid, never acted on", invalid}} {
				if err == nil && (len(s.msgs) > 0 || s.title[0] != 'I') {
					fmt.Fprintf(env.Stdout, "%s (%d):\n", s.title, len(s.msgs))
				}
				for _, m := range s.msgs {
					if m.Err != nil {
						fmt.Fprintf(env.Stdout, "  %s: %s\n", m.Path, flow.Printable(m.Err.Error()))
					} else {
						fmt.Fprintf(env.Stdout, "  %s  %s  %.60q\n", m.Msg.Thread, about(m.Msg), flow.Printable(title(m.Msg.Body)))
					}
				}
			}
			return err
		},
	}
}

func showCmd() *command {
	return &command{
		name:  "show",
		args:  "<thread>",
		short: "Show a thread's messages, each checked as in the inbox",
		run: func(ctx context.Context, env Env, args []string) error {
			if len(args) != 1 || !message.ValidThreadID(args[0]) {
				return usageError{"want one argument, a <thread> id like T-7f3k9q"}
			}
			f, err := openFlow(ctx, env)
			var msgs []flow.Msg
			if err == nil {
				_, msgs, err = f.Thread(args[0])
			}
			if err == nil && len(msgs) == 0 {
				err = fmt.Errorf("no thread %s on the hub ('poke approve' shows a draft)", args[0])
			}
			for _, m := range msgs {
				if m.Err != nil {
					fmt.Fprintf(env.Stdout, "== %s\nINVALID, never acted on: %s\n\n", m.Path, flow.Printable(m.Err.Error()))
				} else {
					fmt.Fprintf(env.Stdout, "== %s\nvalid, signed by %s: %s\n\n%s\n", m.Path, m.Msg.From, about(m.Msg), tabs(flow.Printable(m.Msg.Body)))
				}
			}
			return err
		},
	}
}

// openFlow syncs the hub and gathers what the flow commands need.
func openFlow(ctx context.Context, env Env) (*flow.Flow, error) {
	o, id, err := hubOpts(env)
	if err != nil {
		return nil, err
	}
	g, r, err := loadTeam(ctx, env)
	if err != nil {
		return nil, err
	}
	log := audit.New(audit.Path(o.Paths))
	return &flow.Flow{Hub: g, Reg: r, Me: id, Drafts: drafts.New(drafts.Dir(o.Paths), log), Log: log, Data: o.Paths.Data}, nil
}

// repoRef is the ref of slug's repo as mapped on this machine: the slug and
// its HEAD commit. With slug "" it is that of the repo the working
// directory is in, or none if that is no mapped project.
func repoRef(ctx context.Context, env Env, slug string) (message.Ref, error) {
	p, err := config.Resolve(env.Getenv)
	projects := map[string]responder.LocalProject{}
	if err == nil {
		projects, err = responder.LoadProjects(p)
	}
	optional, top := slug == "", ""
	if env.Getwd != nil && optional {
		if wd, werr := env.Getwd(); werr == nil {
			top, _ = repoGit(ctx, env, wd, "rev-parse", "--show-toplevel")
		}
	}
	for _, s := range slices.Sorted(maps.Keys(projects)) {
		if slug == "" && top != "" && projects[s].Path == top {
			slug = s
		}
	}
	l, ok := projects[slug]
	switch {
	case err != nil || !ok && optional:
		return message.Ref{}, err
	case !ok:
		return message.Ref{}, fmt.Errorf("%s is not mapped to a repo on this machine: run 'poke register project' in it", slug)
	}
	head, err := repoGit(ctx, env, l.Path, "rev-parse", "--verify", "HEAD^{commit}")
	if err != nil {
		return message.Ref{}, fmt.Errorf("read the HEAD commit of %s in %s: %w", slug, l.Path, err)
	}
	return message.Ref{Project: slug, Commit: head}, nil
}

// about sums up a valid message's front matter.
func about(m message.Message) string {
	s := fmt.Sprintf("%s from %s to %s (owners %s), %s", m.Kind, m.From, m.To.Project, strings.Join(m.To.Owners, ","), m.Created.Format(time.RFC3339))
	if m.Ref != (message.Ref{}) {
		s += fmt.Sprintf(", at %s@%.12s", m.Ref.Project, m.Ref.Commit)
	}
	if n := len(m.Questions); n > 0 {
		s += fmt.Sprintf(", Q%d-Q%d", m.Questions[0], m.Questions[n-1])
	}
	n := map[message.AnswerStatus]int{}
	for _, st := range m.Answers {
		n[st]++
	}
	for _, st := range []message.AnswerStatus{message.Answered, message.ByHuman, message.NotFound} {
		if n[st] > 0 {
			s += fmt.Sprintf(", %d %s", n[st], st)
		}
	}
	return s
}

// title is the body's first "# " heading.
func title(body string) string {
	for line := range strings.Lines(body) {
		if t, ok := strings.CutPrefix(line, "# "); ok {
			return strings.TrimSpace(t)
		}
	}
	return ""
}

func now() time.Time { return time.Now().UTC().Truncate(time.Second) }
