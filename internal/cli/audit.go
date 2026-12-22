package cli

import (
	"cmp"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/kubilaygulacdi/rapt/internal/audit"
	"github.com/kubilaygulacdi/rapt/internal/config"
	"github.com/kubilaygulacdi/rapt/internal/flow"
	"github.com/kubilaygulacdi/rapt/internal/message"
)

func auditCmd() *command {
	var thread string
	c := &command{
		name:  "audit",
		short: "Print the local audit log",
		long: `Print the local audit log, oldest first: what rapt did on this machine, such
as drafts saved, messages approved and pushed, answers delivered. The log is
audit.jsonl in the data directory (see 'rapt paths'). It holds ids, paths,
hashes and short details, never message text.

Each entry carries the hash of the entry before it. If that chain is broken,
this prints what it can read and fails; 'rapt audit verify' checks the chain.`,
		flags: func(fs *flag.FlagSet) {
			fs.StringVar(&thread, "thread", "", "show only the entries of the thread of this document, e.g. \"emma 7\"")
		},
		run: func(ctx context.Context, env Env, args []string) error {
			if err := noArgs(args); err != nil {
				return err
			}
			if thread != "" && !flow.IsRef(thread) {
				return usageError{fmt.Sprintf("--thread %q is not a document's number, like \"emma 7\"", thread)}
			}
			if thread != "" && !message.ValidThreadID(thread) { // the numbers are the hub's; an id needs no hub
				f, err := openFlow(ctx, env)
				if err != nil {
					return err
				}
				x, _, err := f.Find(thread)
				if err != nil {
					return err
				}
				thread = x.Thread
			}
			log, _, err := auditLog(env)
			if err != nil {
				return err
			}
			entries, err := log.Read()
			var breaks audit.Breaks
			if err != nil && !errors.As(err, &breaks) {
				return err
			}
			printEntries(env.Stdout, entries, thread)
			if breaks != nil {
				return fmt.Errorf("the entries above cannot be trusted: %w", breaks)
			}
			return nil
		},
	}
	c.add(auditVerifyCmd())
	return c
}

func auditVerifyCmd() *command {
	return &command{
		name:  "verify",
		short: "Check the audit log's hash chain",
		long: `Check every line of the audit log and the hash chain that links them. Exit 0
if the chain is intact. Otherwise exit 1 and list every bad line and why: a
line edited, deleted, reordered or inserted, or cut off by a crash. A break
is "marked" when rapt found the line invalid as it appended after it, and
restarted the chain there: a crash, or tampering; it can't tell which.

The chain catches accidents and naive edits only. Its hash has no key, so
anyone who can write the file can rewrite its end with fresh hashes, append
forged entries, or cut whole lines off the end, and verify cannot see it.`,
		run: func(_ context.Context, env Env, args []string) error {
			if err := noArgs(args); err != nil {
				return err
			}
			log, path, err := auditLog(env)
			if err != nil {
				return err
			}
			n, err := log.Verify()
			if err != nil {
				return err
			}
			fmt.Fprintf(env.Stdout, "%s: %d entries, chain intact\n", path, n)
			return nil
		},
	}
}

func auditLog(env Env) (*audit.Log, string, error) {
	p, err := config.Resolve(env.Getenv)
	if err != nil {
		return nil, "", fmt.Errorf("resolve paths: %w", err)
	}
	path := audit.Path(p)
	return audit.New(path), path, nil
}

// printEntries prints entries as a table, only thread's if thread is set.
// Entry fields are printable by construction, so this is terminal-safe.
func printEntries(w io.Writer, entries []audit.Entry, thread string) {
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	n := 0
	for _, e := range entries {
		if thread != "" && e.Thread != thread {
			continue
		}
		if n++; n == 1 {
			fmt.Fprintln(tw, "SEQ\tTIME (UTC)\tEVENT\tTHREAD\tDETAILS")
		}
		var more []string
		if e.MsgID != "" {
			more = append(more, "msg "+e.MsgID)
		}
		if e.Path != "" {
			more = append(more, e.Path)
		}
		if e.ContentSHA256 != "" {
			more = append(more, "sha256:"+e.ContentSHA256[:12])
		}
		if e.Detail != "" {
			more = append(more, e.Detail)
		}
		fmt.Fprintf(tw, "%d\t%s\t%s\t%s\t%s\n", e.Seq, e.Time.Format(time.DateTime), e.Event, cmp.Or(e.Thread, "-"), strings.Join(more, "  "))
	}
	tw.Flush()
	if n == 0 {
		fmt.Fprintln(w, "No audit entries.")
	}
}
