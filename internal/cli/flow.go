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
	"github.com/kubilaygulacdi/rapt/internal/projects"
	"github.com/kubilaygulacdi/rapt/internal/scan"
)

func noteCmd() *command {
	return draftCmd("note", "<document>", "Draft a note in a thread you asked or own the project of", `Draft a note, free text from --file, in the thread of a document, named by
its number ("emma 7"), as the thread's requester or an owner of its
project.`,
		func(_ context.Context, _ Env, f *flow.Flow, thread, body string) (message.Message, error) {
			return f.Note(thread, body, now())
		})
}

func closeCmd() *command {
	var reason string
	return &command{
		name: "close", args: "<document>",
		short: "Draft the close of a thread; nothing is sent until you approve it",
		long: `Draft the close of the thread of a document, named by its number ("emma
7"), as its requester or an owner of its project, with --reason as its text. Once a close is on the hub, every later message
of the thread is invalid.

Nothing is sent: review the draft and send it with 'rapt approve', as
its output says.`,
		flags: func(fs *flag.FlagSet) { fs.StringVar(&reason, "reason", "", "why the thread ends") },
		run: func(ctx context.Context, env Env, args []string) error {
			name, ok := named(args)
			if !ok {
				return usageError{"want " + wantNamed}
			}
			f, err := openFlow(ctx, env)
			var x flow.Found
			var m message.Message
			if err == nil {
				x, _, err = f.Find(name)
			}
			if err == nil {
				m, err = f.Close(x.Thread, reason, now())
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
		long:  long + "\n\nNothing is sent: review the draft and send it with 'rapt approve', as\nits output says.",
		flags: func(fs *flag.FlagSet) { fs.StringVar(&file, "file", "", "the message's markdown") },
		run: func(ctx context.Context, env Env, args []string) error {
			name, ok := named(args)
			if !ok || file == "" {
				return usageError{"want " + wantNamed + ", and --file"}
			}
			body, err := readDraft(file)
			if err != nil {
				return err
			}
			f, err := openFlow(ctx, env)
			var x flow.Found
			var m message.Message
			if err == nil {
				x, _, err = f.Find(name)
			}
			if err == nil {
				m, err = draft(ctx, env, f, x.Thread, body)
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
		args:  "<draft>",
		short: "Read your draft, then sign and send its exact bytes (on a terminal)",
		long: `Show your draft, named by its thread's id (T-7f3k9q) as rapt gave it when
it was drafted, or by a document of its thread ("emma 7"), as a person
reads it: every line your agent or
you wrote after the gutter, its marks made plain, and only rapt's fixed
text folded; --full shows the exact bytes rapt will sign and push to the
hub. Both views use $PAGER if set. --edit opens the draft in $EDITOR
first (on Windows, notepad if it is unset).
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
			name, ok := named(args)
			if !ok {
				return usageError{"want your draft: its thread's id, like T-7f3k9q, or a document of its thread, like emma 7"}
			}
			term, err := terminal(env, "approve", "the draft", name, "Nothing was sent")
			if err != nil {
				return err
			}
			defer term.Close()
			f, err := openFlow(ctx, env)
			unlock := func() {}
			var x flow.Found
			if err == nil {
				x, _, err = f.Find(name)
			}
			if err == nil {
				unlock, err = f.Lock(x.Thread)
			}
			if err != nil {
				return err
			}
			defer unlock()
			m, err := f.DraftAt(x.Thread, seq)
			var p string
			landed := false
			if err == nil {
				p, landed, err = f.Landed(ctx, m)
			}
			if err == nil && landed {
				fmt.Fprintf(env.Stdout, "%s is on the hub already: an earlier approve sent it, and its reply was lost. Deleted the draft.\n", sentAs(f, p, m))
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
					err = show(ctx, env, term, f, "rapt will sign and send this text as "+o.Path, o.Bytes, o.Msg, false, full, prompt, flags...)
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
				sent, _, aerr := f.Approve(ctx, o, line)
				if sent {
					fmt.Fprintf(env.Stdout, "Sent %s.\n", sentAs(f, o.Path, o.Msg))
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

// sentAs names m, a message of mine now on the hub at path: by its number,
// "emma 7", or as "your note", which has none.
func sentAs(f *flow.Flow, path string, m message.Message) string {
	if n, err := f.Numbers(); err == nil {
		if ref := n.Ref(n.Of(path)); ref != "" {
			return ref
		}
	}
	return "your " + string(m.Kind)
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
// $PAGER if set, followed by the prompt. With deliver it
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
		_, err = io.WriteString(term, prompt)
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
listed as invalid, with the reason, and never acted on. To output that is
not a terminal (an agent's shell), each message shows without its title,
by its number, kind, sender, project and time, unless it is one given or
delivered to your agent, and an invalid file only counted: what another
person wrote reaches your agent only once you give or deliver it.

--tui opens the inbox full screen, threads grouped by where they stand
for you: NEEDS YOU, WAITING, WITH AGENT, and CLOSED (folded; enter
opens it). Each thread is two lines, newest first: its title, then what
happens next, the other person and how long ago; bold until you open
it. Arrows select; enter or a click opens a row on the reading screen,
with its latest document in full; a click, or tab and enter, opens an
earlier one from its title (▸); z gives the document the whole screen, z
or esc goes back; m or a right click opens the row's
actions: Approve and Deliver, with the rules of 'rapt approve' and
'rapt deliver', Edit (your $VISUAL or $EDITOR), Delete, Give to agent.
Delete for me removes a sent or received thread from your local lists
until the next message. The shared history
stays on the hub. It checks the hub every few seconds and
says what arrived ("New document from Ada: Refund webhook"). A request an
older rapt asked is read-only. Once both sides have v0.2 or later,
start a new document thread. q quits.`,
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
				reqs, answers, docs, invalid, err = f.VisibleInbox()
			}
			var n *flow.Numbers
			if err == nil {
				n, err = f.Numbers()
			}
			agent := toAgent(env)
			for _, s := range []struct {
				title string
				msgs  []flow.Msg
			}{{"Requests to your projects", reqs}, {"Answers to your requests", answers}, {"Documents to you", docs}, {"Invalid, never acted on", invalid}} {
				if err == nil && (len(s.msgs) > 0 || s.title[0] != 'I') {
					fmt.Fprintf(env.Stdout, "%s (%d):\n", s.title, len(s.msgs))
				}
				for i, m := range s.msgs {
					switch {
					case m.Err != nil && agent:
						if i == 0 {
							fmt.Fprintf(env.Stdout, "  %s\n", hubText)
						}
					case m.Err != nil:
						fmt.Fprintf(env.Stdout, "  %s: %s\n", oneLine(m.Path), oneLine(m.Err.Error()))
					case agent && !given(f, m):
						fmt.Fprintf(env.Stdout, "  %s  %s\n", refOf(n, m), about(m.Msg))
					default:
						fmt.Fprintf(env.Stdout, "  %s  %s  %.60q\n", refOf(n, m), about(m.Msg), flow.Printable(title(m.Msg.Body)))
					}
				}
			}
			return fromHub(err) // a read of the hub's
		},
	}
}

// toAgent reports whether env's output is not a terminal: an agent's shell
// may read it, so the commands print there no text another person wrote
// that was not given or delivered to the agent, and no text of the hub's
// invalid files, whose names and contents anyone who can push chose.
func toAgent(env Env) bool { return env.OutIsTerminal == nil || !env.OutIsTerminal() }

// hubText is what an agent's shell reads in place of the hub's invalid
// files.
const hubText = "not shown to your agent: your human reads them in rapt, or in their own terminal"

// given reports whether m, someone's message, was given or delivered to my
// agent as it is on the hub (delivery.Given): a document or an answer,
// never a request or follow-up someone else asked; false if the records
// can't be read.
func given(f *flow.Flow, m flow.Msg) bool {
	if m.Msg.Kind != message.KindDocument && m.Msg.Kind != message.KindAnswer {
		return false
	}
	recs, err := delivery.Of(delivery.Dir(f.Data), m.Msg.Thread)
	return err == nil && delivery.Given(recs, m)
}

// oneLine is s, text from the hub such as why a file is invalid, as one
// line of rapt's output: printable, each line end shown as a space, so no
// part of it starts a line of its own.
func oneLine(s string) string { return strings.ReplaceAll(flow.Printable(s), "\n", " ") }

func showCmd() *command {
	var full bool
	return &command{
		name:  "show",
		args:  "<document>",
		short: "Show the messages of a document's thread, each checked as in the inbox",
		long: `Show the messages of the thread a document is in, named by its number
("rapt show emma 7"), each checked as in the inbox. On a terminal it
shows what each says in short, plain words; --full, or any output that is
not a terminal (an agent's shell), shows each message's exact text. To
output that is not a terminal, a thread of documents shows the text of a
message someone else wrote only if it is a document you gave to your
agent in rapt (Give to agent), as it was given: your agent reads any
other with its rapt_read tool, which records that it did. A question thread an
older rapt asked shows only an answer delivered to your agent, as it
was delivered: never a request or follow-up someone else asked, nor an
invalid file's name or why it is invalid.`,
		flags: func(fs *flag.FlagSet) { fs.BoolVar(&full, "full", false, "show each message's exact text") },
		run: func(ctx context.Context, env Env, args []string) error {
			name, ok := named(args)
			if !ok {
				return usageError{"want " + wantNamed}
			}
			f, err := openFlow(ctx, env)
			var x flow.Found
			var n *flow.Numbers
			var msgs []flow.Msg
			if err == nil {
				x, n, err = f.Find(name)
			}
			if err == nil {
				n = f.Numbered(n)
				_, msgs, err = f.Thread(x.Thread)
			}
			// head names m above what it says: by its number, a note or a
			// close, which has none, by its kind, and any other with none
			// (flow.Numbers.Ref) by its thread's id and seq.
			head := func(m flow.Msg) string {
				if m.Msg.Kind == message.KindNote || m.Msg.Kind == message.KindClose {
					return m.Msg.Kind.A()
				}
				return cmp.Or(n.Ref(n.Of(m.Path)), fmt.Sprintf("seq %d of thread %s", m.Msg.Seq, m.Msg.Thread))
			}
			if err == nil && len(msgs) == 0 {
				err = fmt.Errorf("no thread %s on the hub ('rapt approve' shows a draft)", x.Thread)
			}
			tty := env.OutIsTerminal != nil && env.OutIsTerminal()
			brief := !full && tty
			// To an agent's shell, my own messages, and of someone else's, in
			// a thread of documents only those I gave to my agent
			// (delivery.Given): any other it reads with rapt_read alone,
			// which records the read; in a question thread the answers delivered to it, byte for byte.
			// Never a request or follow-up someone else asked: its person
			// reads it in rapt and replies with a document.
			asked := func(m flow.Msg) bool {
				return !tty && m.Err == nil && m.Msg.From != f.Me.Handle && (m.Msg.Kind == message.KindRequest || m.Msg.Kind == message.KindFollowup)
			}
			ungiven, undelivered := func(flow.Msg) bool { return false }, func(flow.Msg) bool { return false }
			if i := slices.IndexFunc(msgs, func(m flow.Msg) bool { return m.Err == nil }); !tty && i >= 0 {
				p, perr := config.Resolve(env.Getenv)
				var recs []delivery.Record
				if perr == nil {
					recs, perr = delivery.Of(delivery.Dir(p.Data), x.Thread)
				}
				theirs := func(m flow.Msg) bool { return m.Msg.From != f.Me.Handle }
				if msgs[i].Msg.Kind == message.KindDocument {
					ungiven = func(m flow.Msg) bool {
						return theirs(m) && (perr != nil || m.Msg.Kind != message.KindDocument || !delivery.Given(recs, m))
					}
				} else {
					undelivered = func(m flow.Msg) bool {
						return theirs(m) && (perr != nil || m.Msg.Kind != message.KindAnswer || !delivery.Given(recs, m))
					}
				}
			}
			for _, m := range msgs {
				if brief {
					lines := flow.BriefIn(m.Msg, msgs, func(h string) string { return h })
					if ref := n.Ref(n.Of(m.Path)); ref != "" && m.Err == nil {
						lines[0].Text = ref + " · " + lines[0].Text
					}
					if m.Err != nil {
						lines = []flow.Line{{Head: true, Text: "INVALID, never acted on"}, {Lead: "  ", Text: oneLine(m.Err.Error())}, {Lead: "  ", Text: oneLine(m.Path)}}
					}
					fmt.Fprintf(env.Stdout, "%s\n\n", strings.Join(flow.Lay(lines, width(env.Stdout)), "\n"))
				} else if m.Err != nil && !tty {
					fmt.Fprintf(env.Stdout, "== an invalid file of the thread\nINVALID, never acted on: %s\n\n", strings.Replace(hubText, "them", "it", 1))
				} else if m.Err != nil {
					fmt.Fprintf(env.Stdout, "== %s\nINVALID, never acted on: %s\n\n", oneLine(m.Path), oneLine(m.Err.Error()))
				} else if asked(m) {
					fmt.Fprintf(env.Stdout, "== %s\nvalid, signed by %s: %s\n\nnot shown to your agent: your human reads it in rapt and replies with a document\n\n", head(m), m.Msg.From, about(m.Msg))
				} else if ungiven(m) {
					why := "not shown to your agent: your human reads it in rapt"
					if m.Msg.Kind == message.KindDocument {
						by := fmt.Sprintf("thread %s, seq %d", m.Msg.Thread, m.Msg.Seq)
						if ref := n.Ref(n.Of(m.Path)); ref != "" {
							by = fmt.Sprintf("document %q", ref)
						}
						why = fmt.Sprintf("not shown here: your agent reads it with rapt_read (%s)", by)
					}
					fmt.Fprintf(env.Stdout, "== %s\nvalid, signed by %s: %s\n\n%s\n\n", head(m), m.Msg.From, about(m.Msg), why)
				} else if undelivered(m) {
					why := "not shown to your agent: your human reads it in rapt"
					if m.Msg.Kind == message.KindAnswer {
						why = "not delivered to your agent: your human delivers it in rapt"
					}
					fmt.Fprintf(env.Stdout, "== %s\nvalid, signed by %s: %s\n\n%s\n\n", head(m), m.Msg.From, about(m.Msg), why)
				} else {
					// Each line of the text after the gutter, so none passes for
					// rapt's own "== " and "valid, signed by" lines; wrapped to a
					// terminal's width, and not at all for an agent's shell.
					w := math.MaxInt32
					if env.OutIsTerminal != nil && env.OutIsTerminal() {
						w = width(env.Stdout)
					}
					fmt.Fprintf(env.Stdout, "== %s\nvalid, signed by %s: %s\n\n%s\n", head(m), m.Msg.From, about(m.Msg), flow.Screen(flow.Printable(m.Msg.Body), w))
				}
			}
			return fromHub(err) // a read of the hub's
		},
	}
}

func statusCmd() *command {
	return &command{
		name:  "status",
		args:  "[<document>]",
		short: "Show the state and open questions of your threads",
		long: `Sync the hub, then show each thread you asked in or own the project of: its
state (open, partly_answered, answered or closed) and its open questions;
for a thread of documents, who opened it and how many documents it holds.
Each is named by its latest document's number. With a document ("emma 7"),
show its thread, and each open question's latest status.
The state is computed from the thread's valid messages only; a thread whose
state can't be computed is listed invalid, with the reason, which to
output that is not a terminal (an agent's shell) is only counted.`,
		run: func(ctx context.Context, env Env, args []string) error {
			name, ok := named(args)
			if len(args) > 0 && !ok {
				return usageError{"want nothing, or " + wantNamed}
			}
			f, err := openFlow(ctx, env)
			var x flow.Found
			var n *flow.Numbers
			switch {
			case err != nil:
			case name != "":
				if x, n, err = f.Find(name); err == nil {
					n = f.Numbered(n)
				}
			default:
				n, err = f.Numbers()
			}
			var ts []message.Thread
			var invalid []flow.Msg
			if err == nil {
				ts, invalid, err = f.Status(x.Thread)
			}
			if err == nil && len(ts)+len(invalid) == 0 {
				fmt.Fprintln(env.Stdout, "You have no threads on the hub.")
			}
			for _, t := range ts {
				_, msgs, _ := f.Thread(t.ID)
				ref := cmp.Or(n.Ref(n.Latest(msgs)), t.ID)
				var b strings.Builder
				open := []string{"none"}
				for i, q := range t.Open {
					open = append(open[:i], fmt.Sprintf("Q%d", q))
					if name != "" {
						fmt.Fprintf(&b, "  Q%d  %s\n", q, cmp.Or(string(t.Status[q]), "not answered yet"))
					}
				}
				first, last := t.Messages[0], t.Messages[len(t.Messages)-1]
				if first.Kind == message.KindDocument {
					docs := 0
					for _, m := range t.Messages {
						if m.Kind == message.KindDocument {
							docs, last = docs+1, m
						}
					}
					fmt.Fprint(env.Stdout, flow.Printable(fmt.Sprintf("%s  %-15s  %s wrote to %s  documents: %d, the latest from %s\n", ref, t.State, first.From, first.To.Project, docs, last.From)))
					continue
				}
				fmt.Fprint(env.Stdout, flow.Printable(fmt.Sprintf("%s  %-15s  %s asked %s  open: %s\n%s", ref, t.State, first.From, first.To.Project, strings.Join(open, " "), b.String())))
			}
			if len(invalid) > 0 {
				fmt.Fprintf(env.Stdout, "Invalid, never acted on (%d):\n", len(invalid))
			}
			for i, m := range invalid {
				if toAgent(env) {
					if i == 0 {
						fmt.Fprintf(env.Stdout, "  %s\n", hubText)
					}
					continue
				}
				fmt.Fprintf(env.Stdout, "  %s: %s\n", oneLine(m.Path), oneLine(m.Err.Error()))
			}
			return fromHub(err) // a read of the hub's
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

// repoRef is the ref of the repo the working directory is in, if it is a
// project mapped on this machine: its slug and HEAD commit; none if not.
func repoRef(ctx context.Context, env Env) (message.Ref, error) {
	p, err := config.Resolve(env.Getenv)
	mapped := map[string]projects.LocalProject{}
	if err == nil {
		mapped, err = projects.LoadProjects(p)
	}
	top := ""
	if env.Getwd != nil {
		if wd, werr := env.Getwd(); werr == nil {
			top, _ = repoTop(ctx, env, wd)
		}
	}
	slug := ""
	for _, s := range slices.Sorted(maps.Keys(mapped)) {
		if top != "" && mapped[s].Path == top {
			slug = s
		}
	}
	if err != nil || slug == "" {
		return message.Ref{}, err
	}
	head, err := repoGit(ctx, env, top, "rev-parse", "--verify", "HEAD^{commit}")
	if err != nil {
		return message.Ref{}, fmt.Errorf("read the HEAD commit of %s in %s: %w", slug, top, err)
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
