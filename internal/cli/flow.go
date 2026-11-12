package cli

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"slices"
	"strings"
	"time"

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
$EDITOR first. To send it, type the thread id. This works only on a terminal
and no flag skips the typing: your coding agent can draft, only you can
send. Anything else stops, and the draft is kept.`,
		flags: func(fs *flag.FlagSet) { fs.BoolVar(&edit, "edit", false, "edit the draft in $EDITOR first") },
		run: func(ctx context.Context, env Env, args []string) error {
			if len(args) != 1 || !message.ValidThreadID(args[0]) {
				return usageError{"want one argument, a <thread> id like T-7f3k9q"}
			}
			if env.IsTerminal == nil || !env.IsTerminal() {
				return errors.New("approve works only on a terminal, where you type the thread id; nothing was sent")
			}
			f, err := openFlow(ctx, env)
			var m message.Message
			if err == nil {
				m, err = f.Draft(args[0])
			}
			if err == nil && edit {
				m, err = editDraft(ctx, env, f, m)
			}
			var o flow.Outgoing
			if err == nil {
				o, err = f.Prepare(m)
			}
			if err != nil {
				return err
			}
			fmt.Fprintf(env.Stdout, "poke will sign and push exactly these bytes as %s:\n", o.Path)
			if pager := env.Getenv("PAGER"); pager != "" {
				err = shell(ctx, env, pager, bytes.NewReader(o.Bytes))
			} else {
				_, err = fmt.Fprintf(env.Stdout, "%s\n%s%s\n", cut, o.Bytes, cut)
			}
			if err != nil {
				return err
			}
			fmt.Fprintf(env.Stdout, "Type %s to sign and send it, anything else to stop: ", o.Msg.Thread)
			line, _ := bufio.NewReader(env.Stdin).ReadString('\n')
			commit, err := f.Approve(ctx, o, strings.TrimSpace(line))
			if err != nil {
				fmt.Fprintln(env.Stdout)
				return err
			}
			fmt.Fprintf(env.Stdout, "Sent %s (hub commit %s).\n", o.Path, commit)
			return nil
		},
	}
}

// cut frames the bytes approve shows.
const cut = "-----8<-----"

// editDraft has the user edit m's file in $EDITOR, on a 0600 copy in the
// data directory, and makes the result the draft.
func editDraft(ctx context.Context, env Env, f *flow.Flow, m message.Message) (message.Message, error) {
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
		err = shell(ctx, env, env.Getenv("EDITOR")+` "$1"`, nil, tmp.Name())
	}
	if err == nil {
		b, err = os.ReadFile(tmp.Name())
	}
	if err != nil {
		return m, fmt.Errorf("edit the draft: %w", err)
	}
	return f.Edit(m, b)
}

// shell runs script with sh, reading stdin, or else the terminal.
func shell(ctx context.Context, env Env, script string, stdin io.Reader, args ...string) error {
	cmd := exec.CommandContext(ctx, "sh", append([]string{"-c", script, "sh"}, args...)...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = stdin, env.Stdout, env.Stderr
	if t, ok := env.Stdin.(*os.File); ok && stdin == nil {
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
						fmt.Fprintf(env.Stdout, "  %s  %s  %.60q\n", m.Msg.Thread, about(m.Msg), title(m.Msg.Body))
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
			dir := ""
			if err == nil {
				dir, err = f.Find(args[0])
			}
			if err == nil && dir == "" {
				err = fmt.Errorf("no thread %s on the hub ('poke approve' shows a draft)", args[0])
			}
			var msgs []flow.Msg
			if err == nil {
				msgs, err = f.Thread(dir)
			}
			for _, m := range msgs {
				if m.Err != nil {
					fmt.Fprintf(env.Stdout, "== %s\nINVALID, never acted on: %s\n\n", m.Path, flow.Printable(m.Err.Error()))
				} else {
					fmt.Fprintf(env.Stdout, "== %s\nvalid, signed by %s: %s\n\n%s\n", m.Path, m.Msg.From, about(m.Msg), flow.Printable(m.Msg.Body))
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
	return &flow.Flow{Hub: g, Reg: r, Me: id, Drafts: drafts.New(drafts.Dir(o.Paths), log), Log: log}, nil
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
