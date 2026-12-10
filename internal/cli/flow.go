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
	"math"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/kubilaygulacdi/rapt/internal/audit"
	"github.com/kubilaygulacdi/rapt/internal/config"
	"github.com/kubilaygulacdi/rapt/internal/delivery"
	"github.com/kubilaygulacdi/rapt/internal/drafts"
	"github.com/kubilaygulacdi/rapt/internal/flow"
	"github.com/kubilaygulacdi/rapt/internal/hub"
	"github.com/kubilaygulacdi/rapt/internal/message"
	"github.com/kubilaygulacdi/rapt/internal/responder"
	"github.com/kubilaygulacdi/rapt/internal/scan"
)

func askCmd() *command {
	return draftCmd("ask", "<project>", "Draft a request to a teammate's project", `Draft a request to a project. --file is its markdown, with the sections
## Context, ## What we plan, ## What we need from <project>, ## Questions
(a **Q1.**, **Q2.**, ... line per question), ## Rules and ## Answer format.
rapt adds the front matter: a new thread id, you, the project's owners and,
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
	var agent bool
	var budget float64
	c := draftCmd("reply", "<thread>", "Draft the answer to a request to your project", `Draft an answer, as an owner of the thread's project, to its latest request
or follow-up that no answer replies to yet; answer only its questions.
--file is its markdown, with the sections ## Sources used, ## Read first,
## Answers (an **A<n>.** [answered|not_found|by_human] line per answer) and
## Still open. Its ref is the HEAD commit of the project's repo as mapped
here.

--agent, instead of --file, has the responder agent draft it: Claude Code,
headless and read-only, on a snapshot of the tip of the project's mapped
branch (never HEAD, never a commit the request names), minus the paths the
built-in list and the repo's .rapt/deny deny, with .rapt/rules.md added to
rapt's rules. The request goes to it as untrusted data. Its progress shows
on stderr; its transcript stays in the data directory, and only its SHA-256
goes in the answer. Its answers, checked again by rapt, become the draft:
sources as path:line@commit. An answer only you can give is [needs_human]
with a TODO(rapt) line: approve refuses the draft until you write it
('rapt approve --edit'). A run that stops (out of --budget, timed out)
leaves a draft with every question for you; an answer that fails rapt's
checks leaves none.`,
		func(ctx context.Context, env Env, f *flow.Flow, thread, body string) (message.Message, error) {
			return f.Reply(thread, body, now(), func(slug string) (message.Ref, error) { return repoRef(ctx, env, slug) })
		})
	flags, run := c.flags, c.run
	var file flag.Value
	c.flags = func(fs *flag.FlagSet) {
		flags(fs)
		file = fs.Lookup("file").Value
		fs.BoolVar(&agent, "agent", false, "have the responder agent draft it, instead of --file")
		fs.Float64Var(&budget, "budget", defaultBudget, "with --agent, the most the run may spend, in `USD`")
	}
	c.run = func(ctx context.Context, env Env, args []string) error {
		if !agent {
			return run(ctx, env, args)
		}
		if len(args) != 1 || file.String() != "" {
			return usageError{"want one argument, <thread>, and --agent or --file"}
		}
		return agentReply(ctx, env, args[0], budget)
	}
	return c
}

func followupCmd() *command {
	return draftCmd("followup", "<thread>", "Draft a follow-up to the answers in a thread you asked", `Draft a follow-up, as the thread's requester, to its latest answer. --file
is its markdown, with the sections ## Why (naming the A<n> it follows up
on), ## Questions (**Q<n>.** lines numbered on from the thread's last
question: Q3 after Q1 and Q2) and ## Rules. Run in a project's repo, it
carries its HEAD commit.`,
		func(ctx context.Context, env Env, f *flow.Flow, thread, body string) (message.Message, error) {
			ref, err := repoRef(ctx, env, "")
			if err != nil {
				return message.Message{}, err
			}
			return f.Followup(thread, body, ref, now())
		})
}

func noteCmd() *command {
	return draftCmd("note", "<thread>", "Draft a note in a thread you asked or own the project of", `Draft a note, free text from --file, as the thread's requester or an owner
of its project.`,
		func(_ context.Context, _ Env, f *flow.Flow, thread, body string) (message.Message, error) {
			return f.Note(thread, body, now())
		})
}

func closeCmd() *command {
	var reason string
	return &command{
		name: "close", args: "<thread>",
		short: "Draft the close of a thread; nothing is sent until you approve it",
		long: `Draft the close of a thread, as its requester or an owner of its project,
with --reason as its text. Once a close is on the hub, every later message
of the thread is invalid.

Nothing is sent: review the draft and send it with 'rapt approve <thread>'.`,
		flags: func(fs *flag.FlagSet) { fs.StringVar(&reason, "reason", "", "why the thread ends") },
		run: func(ctx context.Context, env Env, args []string) error {
			if len(args) != 1 {
				return usageError{"want one argument, <thread>"}
			}
			f, err := openFlow(ctx, env)
			var m message.Message
			if err == nil {
				m, err = f.Close(args[0], reason, now())
			}
			if err == nil {
				drafted(env, m)
			}
			return err
		},
	}
}

// draftCmd is ask or reply: draft makes the draft from --file's text.
func draftCmd(name, arg, short, long string, draft func(context.Context, Env, *flow.Flow, string, string) (message.Message, error)) *command {
	var file string
	return &command{
		name: name, args: arg, short: short + "; nothing is sent until you approve it",
		long:  long + "\n\nNothing is sent: review the draft and send it with 'rapt approve <thread>'.",
		flags: func(fs *flag.FlagSet) { fs.StringVar(&file, "file", "", "the message's markdown") },
		run: func(ctx context.Context, env Env, args []string) error {
			if len(args) != 1 || file == "" {
				return usageError{"want one argument, " + arg + ", and --file"}
			}
			body, err := readDraft(file)
			if err != nil {
				return err
			}
			f, err := openFlow(ctx, env)
			var m message.Message
			if err == nil {
				m, err = draft(ctx, env, f, args[0], body)
			}
			if err != nil {
				return err
			}
			drafted(env, m)
			return nil
		},
	}
}

// readDraft is --file's text as a body, ending in one newline, with its
// CRLF line ends made LF, as a Windows editor or PowerShell may save them.
func readDraft(file string) (string, error) {
	b, err := os.ReadFile(file)
	if err != nil {
		return "", fmt.Errorf("read --file: %w", err)
	}
	return strings.TrimSuffix(string(lf(b)), "\n") + "\n", nil
}

func drafted(env Env, m message.Message) {
	fmt.Fprintf(env.Stdout, "Drafted the %s in thread %s at seq %d: %s.\nNothing was sent; review it with 'rapt approve %s'.\n", m.Kind, m.Thread, m.Seq, about(m), m.Thread)
}

func approveCmd() *command {
	var edit, full bool
	var seq int
	return &command{
		name:  "approve",
		args:  "<thread>",
		short: "Read your draft, then sign and send its exact bytes (on a terminal)",
		long: `Show your draft in a thread as a person reads it: every line your agent or
you wrote after the gutter, its marks made plain, and only rapt's fixed
text folded; --full shows the exact bytes rapt will sign and push to the
hub. Either way with their SHA-256, through $PAGER if it is set. --edit
opens the draft in $EDITOR first (on Windows, notepad if it is unset).
Each place the scanner flags as a possible secret or personal data shows
after its line, marked ⚑; with N of them, type ack N first. A draft answer
with a [needs_human] or TODO(rapt) line is refused until you finish it
with --edit. To send it, type the thread id. approve uses only the
terminal it runs in the foreground of, and no flag skips the typing: your
coding agent can draft, only you can send. Anything else stops, and the
draft is kept.

With several drafts in the thread, --seq picks one. A draft goes at the
thread's next seq: if someone else wrote that seq first, rapt moves the
draft and shows it again, and you type the thread id again. If the draft is
on the hub already, sent by an approve whose reply was lost, approve
deletes it.`,
		flags: func(fs *flag.FlagSet) {
			fs.BoolVar(&edit, "edit", false, "edit the draft in $EDITOR first")
			fs.IntVar(&seq, "seq", 0, "the seq of the draft to send, if the thread has several")
			fs.BoolVar(&full, "full", false, "show the exact bytes, not a person's view of them")
		},
		run: func(ctx context.Context, env Env, args []string) error {
			if len(args) != 1 || !message.ValidThreadID(args[0]) {
				return usageError{"want one argument, a <thread> id like T-7f3k9q"}
			}
			term, err := terminal(env, "approve", "the draft", args[0], "Nothing was sent")
			if err != nil {
				return err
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
			m, err := f.DraftAt(args[0], seq)
			var p string
			landed := false
			if err == nil {
				p, landed, err = f.Landed(ctx, m)
			}
			if err == nil && landed {
				fmt.Fprintf(env.Stdout, "%s is on the hub already: an earlier approve sent it, and its reply was lost. Deleted the draft.\n", p)
				return nil
			}
			if err == nil {
				m, err = renumber(term, f, m)
			}
			if err == nil && edit {
				m, err = editDraft(ctx, env, term, f, m)
			}
			in := bufio.NewReader(term)
			for err == nil {
				var o flow.Outgoing
				var flags []scan.Flag
				var line string
				send := "Type " + m.Thread + " to sign and send it, anything else to stop: "
				prompt := send
				if o, err = f.Prepare(m); err == nil {
					// Shown bytes are scanned anew, so acknowledgements never carry over an edit or a move.
					if flags = scan.Scan(string(o.Bytes)); len(flags) > 0 {
						prompt = fmt.Sprintf("The scanner flagged %d places, each marked ⚑ after its line: check each. Type ack %d to acknowledge them, anything else to stop: ", len(flags), len(flags))
					}
					err = show(ctx, env, term, f, "rapt will sign and push exactly these bytes as "+o.Path, o.Bytes, o.Msg, false, full, prompt, flags...)
				}
				if err == nil {
					line, err = readLine(term, in)
				}
				if err == nil && len(flags) > 0 {
					if want := fmt.Sprintf("ack %d", len(flags)); line != want {
						err = fmt.Errorf("you typed %.20q, not %s: nothing was sent and the draft is kept", line, want)
					} else if _, err = fmt.Fprint(term, send); err == nil {
						line, err = readLine(term, in)
					}
					for _, fl := range flags {
						o.Acked = append(o.Acked, fmt.Sprintf("%s line %d", fl.Rule, fl.Line)) // as the TUI's gate names them
					}
				}
				if err != nil {
					break
				}
				sent, commit, aerr := f.Approve(ctx, o, line)
				if sent {
					fmt.Fprintf(env.Stdout, "Sent %s (hub commit %s).\n", o.Path, cmp.Or(commit, "unknown"))
					if aerr != nil {
						fmt.Fprintf(env.Stderr, "rapt approve: warning: the message was sent, but %v\n", aerr)
					}
					return nil
				}
				fmt.Fprintln(term)
				if err = aerr; errors.Is(aerr, hub.ErrPathTaken) {
					fmt.Fprintf(term, "%v.\n", aerr)
					m, err = renumber(term, f, m)
				}
			}
			return err
		},
	}
}

// drain discards what was typed before the prompt it follows: the
// terminal's pending input and what in has buffered, so text typed ahead,
// such as a doubled paste, never confirms bytes shown after it.
func drain(term io.Reader, in *bufio.Reader) error {
	if t, _ := ttyFiles(term); t != nil {
		if err := flushInput(t.Fd()); err != nil {
			return fmt.Errorf("discard what was typed ahead on the terminal: %w; nothing was sent", err)
		}
	}
	if in != nil {
		in.Reset(term)
	}
	return nil
}

// readLine discards what was typed ahead, then reads a line from the
// terminal.
func readLine(term io.Reader, in *bufio.Reader) (string, error) {
	if err := drain(term, in); err != nil {
		return "", err
	}
	line, _ := in.ReadString('\n')
	return strings.TrimSpace(line), nil
}

// renumber moves m to its thread's next seq if it is elsewhere, and says
// so on the terminal.
func renumber(term io.Writer, f *flow.Flow, m message.Message) (message.Message, error) {
	n, err := f.Renumber(m)
	if err == nil && n.Seq != m.Seq {
		fmt.Fprintf(term, "Your draft moved from seq %d to seq %d, the thread's next on the hub. Read it again:\n", m.Seq, n.Seq)
	}
	return n, err
}

// terminal opens the terminal cmd runs in the foreground of, to show what
// and read the typed thread id there, never from stdin. Without one, the
// error says to run cmd yourself, and ends with nothing.
func terminal(env Env, cmd, what, thread, nothing string) (io.ReadWriteCloser, error) {
	err := errors.New("there is none")
	var term io.ReadWriteCloser
	if env.TTY != nil {
		term, err = env.TTY()
	}
	if err != nil {
		return nil, fmt.Errorf("%s shows %s and reads your confirmation only on the terminal it runs in the foreground of, and %v: run 'rapt %s %s' yourself in a terminal, not through an agent or a '!' shell. %s", cmd, what, err, cmd, thread, nothing)
	}
	return term, nil
}

// show writes data's exact bytes, m's file, to the terminal, as the TUI's
// gate shows them: unless full, short (flow.Ask, each line with a scanner
// flag in full, flow.Summary, with the names and questions of m's thread
// in f), else header and every line, laid out by flow.Screen and marked by
// flow.Printable (a no-op on a draft Prepare passed); each scanner flag on
// a line of its own after the line it is on, with no gutter; through
// $PAGER if set; then their size and SHA-256, and prompt. With deliver it
// delivers m, an answer. A short view that would leave out lines of m's
// text (flow.Unshown) is not shown: the exact bytes are, after a line that
// says why.
func show(ctx context.Context, env Env, term io.ReadWriter, f *flow.Flow, header string, data []byte, m message.Message, deliver, full bool, prompt string, flags ...scan.Flag) error {
	var b bytes.Buffer
	lines, brief := flow.Exact(data), !full && flow.Matches(m, data)
	var ask string
	var sum []flow.Line
	if brief {
		_, msgs, _ := f.Thread(m.Thread)
		_, asked := flow.About(m, msgs)
		ask, sum = flow.AskIn(m, msgs, deliver, f.Name), flow.Summary(m, asked, f.Name)
		if n := flow.Unshown(m, sum, ask, width(term)); n > 0 {
			brief = false
			fmt.Fprintln(&b, untold(n))
		}
	}
	if brief {
		var ns []int
		for _, fl := range flags {
			ns = append(ns, fl.Line)
		}
		fmt.Fprintln(&b, ask)
		if lines = flow.Flagged(data, ns); len(lines) > 0 {
			fmt.Fprintln(&b, "Each line with a scanner flag, in full:")
		}
	} else {
		fmt.Fprintf(&b, "%s; each line follows %q, a wrapped one goes on after %q, and a tab shows as →:\n", header, flow.Gutter, flow.More)
	}
	for _, l := range lines {
		if brief {
			b.WriteString(strings.Join(l.Wrap(width(term)), "\n") + "\n")
		} else {
			b.WriteString(flow.Screen(l.Text+"\n", width(term)))
		}
		for _, fl := range flags {
			if fl.Line == l.N {
				fmt.Fprintf(&b, "  ⚑ %s %s at line %d col %d: %s\n", fl.Kind, fl.Rule, fl.Line, fl.Col, flow.Printable(fl.Excerpt))
			}
		}
	}
	if brief {
		for _, l := range flow.Lay(sum, width(term)) {
			fmt.Fprintln(&b, l)
		}
		fmt.Fprintf(&b, "--full shows all %d lines, exactly.\n", len(flow.Exact(data)))
	}
	var err error
	if pager := env.Getenv("PAGER"); pager != "" {
		err = shell(ctx, env, term, pager, &b)
	} else {
		_, err = term.Write(b.Bytes())
	}
	if err == nil {
		_, err = fmt.Fprintf(term, "%d bytes, sha256 %x\n%s", len(data), sha256.Sum256(data), prompt)
	}
	return err
}

// untold says why the exact bytes show: the short view would leave out n
// lines of the message.
func untold(n int) string {
	if n == 1 {
		return "The short view leaves out 1 line, so here is the full text."
	}
	return fmt.Sprintf("The short view leaves out %d lines, so here is the full text.", n)
}

// editDraft has the user edit m's file in $EDITOR, on a 0600 copy in the
// data directory, and makes the result the draft.
func editDraft(ctx context.Context, env Env, term io.ReadWriter, f *flow.Flow, m message.Message) (message.Message, error) {
	p, err := config.Resolve(env.Getenv)
	if err == nil && editor(env) == "" {
		err = errors.New("--edit needs $EDITOR")
	}
	b, rerr := message.Render(m)
	if err = cmp.Or(err, rerr); err != nil {
		return m, err
	}
	if b, err = edit(ctx, env, term, p.Data, b); err != nil {
		return m, fmt.Errorf("edit the draft: %w", err)
	}
	return f.Edit(m, b)
}

// editor is $EDITOR, or else this system's default: notepad on Windows,
// none on Unix.
func editor(env Env) string { return cmp.Or(env.Getenv("EDITOR"), defaultEditor) }

// edit has the user edit b in the editor, on a 0600 copy in dir, and
// returns the result with its CRLF line ends made LF, as a Windows editor
// may save them; the gate then shows the result as it will be signed.
func edit(ctx context.Context, env Env, term io.ReadWriter, dir string, b []byte) ([]byte, error) {
	tmp, err := os.CreateTemp(dir, ".edit-*.md")
	if err != nil {
		return nil, err
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.Write(b)
	if err = cmp.Or(err, tmp.Close()); err == nil {
		err = shell(ctx, env, term, editor(env), nil, tmp.Name())
	}
	if err == nil {
		b, err = os.ReadFile(tmp.Name())
	}
	return lf(b), err
}

// lf makes CRLF line ends LF, at the input boundary of a draft: --file and
// the editor's result. A lone CR stays, and the body check refuses it.
func lf(b []byte) []byte { return bytes.ReplaceAll(b, []byte("\r\n"), []byte("\n")) }

// ttyFiles are the files term reads from and writes to: term itself on
// Unix, the console's input and screen on Windows, nil if term is no file.
func ttyFiles(term any) (in, out *os.File) {
	switch t := term.(type) {
	case *os.File:
		return t, t
	case interface{ Files() (in, out *os.File) }:
		return t.Files()
	}
	return nil, nil
}

// shell runs prog, the value of $EDITOR or $PAGER, on the terminal, with
// file as its last argument if set, reading stdin if set: see program.
func shell(ctx context.Context, env Env, term io.ReadWriter, prog string, stdin io.Reader, file ...string) error {
	cmd, err := program(ctx, prog, file...)
	if err != nil {
		return err
	}
	cmd.Stdin, cmd.Stdout, cmd.Stderr = stdin, term, env.Stderr
	if in, out := ttyFiles(term); in != nil {
		cmd.Stdout = out
		if stdin == nil {
			cmd.Stdin = in
		}
	}
	if env.Environ != nil {
		cmd.Env = env.Environ()
	}
	return cmd.Run()
}

func inboxCmd() *command {
	var tui bool
	return &command{
		name:  "inbox",
		short: "Sync, then list requests to your projects, answers to your requests and documents to you",
		long: `Sync the hub, then list the requests and follow-ups to projects you own that
you have not answered, in threads not closed, the answers to your
requests, and the documents to you that are their thread's latest, in
threads not closed. Each message is checked: its format, its sender's signature with
their current key, and that the sender may write it (may ask the project;
owns it, to answer; asked, to follow up). A message failing a check is
listed as invalid, with the reason, and never acted on.

--tui opens the inbox full screen: requests to your projects (INBOX) and
yours (OUTBOX), one line per thread, newest first: ! needs you, a spinner
while something happens, ✓ done; bold until you open it. Arrows select;
enter or a click opens a row on the reading screen, each message in
full; m or a right click opens its actions: Approve and Deliver, with the
rules of 'rapt approve' and 'rapt deliver', Edit (your $VISUAL or
$EDITOR), Delete, Give to agent. It checks the hub every few seconds and
says what arrived ("New document from Ada: Refund webhook"). A request an
older rapt asked shows read only: reply with a document. q quits.`,
		flags: func(fs *flag.FlagSet) { fs.BoolVar(&tui, "tui", false, "open the inbox full screen (on a terminal)") },
		run: func(ctx context.Context, env Env, args []string) error {
			if err := noArgs(args); err != nil {
				return err
			} else if tui {
				return runTUI(ctx, env)
			}
			f, err := openFlow(ctx, env)
			var reqs, answers, docs, invalid []flow.Msg
			if err == nil {
				reqs, answers, docs, invalid, err = f.Inbox()
			}
			for _, s := range []struct {
				title string
				msgs  []flow.Msg
			}{{"Requests to your projects", reqs}, {"Answers to your requests", answers}, {"Documents to you", docs}, {"Invalid, never acted on", invalid}} {
				if err == nil && (len(s.msgs) > 0 || s.title[0] != 'I') {
					fmt.Fprintf(env.Stdout, "%s (%d):\n", s.title, len(s.msgs))
				}
				for _, m := range s.msgs {
					if m.Err != nil {
						fmt.Fprintf(env.Stdout, "  %s: %s\n", oneLine(m.Path), oneLine(m.Err.Error()))
					} else {
						fmt.Fprintf(env.Stdout, "  %s  %s  %.60q\n", m.Msg.Thread, about(m.Msg), flow.Printable(title(m.Msg.Body)))
					}
				}
			}
			return err
		},
	}
}

// oneLine is s, text from the hub such as why a file is invalid, as one
// line of rapt's output: printable, each line end shown as a space, so no
// part of it starts a line of its own.
func oneLine(s string) string { return strings.ReplaceAll(flow.Printable(s), "\n", " ") }

func showCmd() *command {
	var full bool
	return &command{
		name:  "show",
		args:  "<thread>",
		short: "Show a thread's messages, each checked as in the inbox",
		long: `Show a thread's messages, each checked as in the inbox. On a terminal it
shows what each says in short, plain words; --full, or any output that is
not a terminal (an agent's shell), shows each message's exact text. To
output that is not a terminal, a thread of documents shows the text of a
message someone else wrote only if it is a document you gave to your
agent in rapt (Give to agent), as it was given, and of a question thread
never a request or follow-up someone else asked.`,
		flags: func(fs *flag.FlagSet) { fs.BoolVar(&full, "full", false, "show each message's exact text") },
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
				err = fmt.Errorf("no thread %s on the hub ('rapt approve' shows a draft)", args[0])
			}
			tty := env.OutIsTerminal != nil && env.OutIsTerminal()
			brief := !full && tty
			// To an agent's shell, only what rapt_read would show of a
			// thread of documents: my own messages, and the documents I
			// gave to my agent (delivery.Given).
			// And of a question thread, never a request or follow-up
			// someone else asked: its person reads it in rapt and replies
			// with a document.
			asked := func(m flow.Msg) bool {
				return !tty && m.Err == nil && m.Msg.From != f.Me.Handle && (m.Msg.Kind == message.KindRequest || m.Msg.Kind == message.KindFollowup)
			}
			ungiven := func(flow.Msg) bool { return false }
			if i := slices.IndexFunc(msgs, func(m flow.Msg) bool { return m.Err == nil }); !tty && i >= 0 && msgs[i].Msg.Kind == message.KindDocument {
				p, perr := config.Resolve(env.Getenv)
				var recs []delivery.Record
				if perr == nil {
					recs, perr = delivery.Of(delivery.Dir(p.Data), args[0])
				}
				ungiven = func(m flow.Msg) bool {
					return m.Msg.From != f.Me.Handle && (perr != nil || m.Msg.Kind != message.KindDocument || !delivery.Given(recs, m))
				}
			}
			for _, m := range msgs {
				if brief {
					lines := flow.BriefIn(m.Msg, msgs, func(h string) string { return h })
					if m.Err != nil {
						lines = []flow.Line{{Head: true, Text: "INVALID, never acted on"}, {Lead: "  ", Text: oneLine(m.Err.Error())}, {Lead: "  ", Text: oneLine(m.Path)}}
					}
					fmt.Fprintf(env.Stdout, "%s\n\n", strings.Join(flow.Lay(lines, width(env.Stdout)), "\n"))
				} else if m.Err != nil {
					fmt.Fprintf(env.Stdout, "== %s\nINVALID, never acted on: %s\n\n", oneLine(m.Path), oneLine(m.Err.Error()))
				} else if asked(m) {
					fmt.Fprintf(env.Stdout, "== %s\nvalid, signed by %s: %s\n\nseq %d: not shown to your agent: your human reads it in rapt and replies with a document\n\n", m.Path, m.Msg.From, about(m.Msg), m.Msg.Seq)
				} else if ungiven(m) {
					fmt.Fprintf(env.Stdout, "== %s\nvalid, signed by %s: %s\n\nseq %d: not given to your agent: your human gives it in rapt (Give to agent)\n\n", m.Path, m.Msg.From, about(m.Msg), m.Msg.Seq)
				} else {
					// Each line of the text after the gutter, so none passes for
					// rapt's own "== " and "valid, signed by" lines; wrapped to a
					// terminal's width, and not at all for an agent's shell.
					w := math.MaxInt32
					if env.OutIsTerminal != nil && env.OutIsTerminal() {
						w = width(env.Stdout)
					}
					fmt.Fprintf(env.Stdout, "== %s\nvalid, signed by %s: %s\n\n%s\n", m.Path, m.Msg.From, about(m.Msg), flow.Screen(flow.Printable(m.Msg.Body), w))
				}
			}
			return err
		},
	}
}

func statusCmd() *command {
	return &command{
		name:  "status",
		args:  "[<thread>]",
		short: "Show the state and open questions of your threads",
		long: `Sync the hub, then show each thread you asked in or own the project of: its
state (open, partly_answered, answered or closed) and its open questions;
for a thread of documents, who opened it and how many documents it holds.
With a thread, show that thread, and each open question's latest status.
The state is computed from the thread's valid messages only; a thread whose
state can't be computed is listed invalid, with the reason.`,
		run: func(ctx context.Context, env Env, args []string) error {
			if len(args) > 1 || len(args) == 1 && !message.ValidThreadID(args[0]) {
				return usageError{"want at most one argument, a <thread> id like T-7f3k9q"}
			}
			f, err := openFlow(ctx, env)
			var ts []message.Thread
			var invalid []flow.Msg
			if err == nil {
				ts, invalid, err = f.Status(strings.Join(args, ""))
			}
			if err == nil && len(ts)+len(invalid) == 0 {
				fmt.Fprintln(env.Stdout, "You have no threads on the hub.")
			}
			for _, t := range ts {
				var b strings.Builder
				open := []string{"none"}
				for i, q := range t.Open {
					open = append(open[:i], fmt.Sprintf("Q%d", q))
					if len(args) == 1 {
						fmt.Fprintf(&b, "  Q%d  %s\n", q, cmp.Or(string(t.Status[q]), "not answered yet"))
					}
				}
				first, last := t.Messages[0], t.Messages[len(t.Messages)-1]
				if first.Kind == message.KindDocument {
					n := 0
					for _, m := range t.Messages {
						if m.Kind == message.KindDocument {
							n, last = n+1, m
						}
					}
					fmt.Fprint(env.Stdout, flow.Printable(fmt.Sprintf("%s  %-15s  %s wrote to %s  documents: %d, the latest from %s\n", t.ID, t.State, first.From, first.To.Project, n, last.From)))
					continue
				}
				fmt.Fprint(env.Stdout, flow.Printable(fmt.Sprintf("%s  %-15s  %s asked %s  open: %s\n%s", t.ID, t.State, first.From, first.To.Project, strings.Join(open, " "), b.String())))
			}
			if len(invalid) > 0 {
				fmt.Fprintf(env.Stdout, "Invalid, never acted on (%d):\n", len(invalid))
			}
			for _, m := range invalid {
				fmt.Fprintf(env.Stdout, "  %s: %s\n", oneLine(m.Path), oneLine(m.Err.Error()))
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
			top, _ = repoTop(ctx, env, wd)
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
		return message.Ref{}, fmt.Errorf("%s is not mapped to a repo on this machine: run 'rapt register project' in it", slug)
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
