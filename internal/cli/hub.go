package cli

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"slices"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/kubilaygulacdi/poke/internal/config"
	"github.com/kubilaygulacdi/poke/internal/hub"
	"github.com/kubilaygulacdi/poke/internal/identity"
	"github.com/kubilaygulacdi/poke/internal/registry"
)

func hubCmd() *command {
	c := &command{name: "hub", short: "Set up and sync the hub, the git repo your team shares"}
	c.add(hubInitCmd(), hubJoinCmd(), hubStatusCmd(), hubSyncCmd())
	return c
}

func hubInitCmd() *command {
	var name string
	return &command{
		name:  "init",
		args:  "<git-url|path>",
		short: "Make an empty git repo your team's hub, with you as its first admin",
		long: `Make an empty git repo your team's hub, with you as its first admin.

The repo must have no commits. A local path that doesn't exist becomes a bare
repo, which is enough to try poke alone or with two POKE_HOMEs. poke keeps a
bare copy of the hub in the data directory (see 'poke paths'), writes
hub.json and pushes it. A poke home is in one hub at a time. The URL must not
carry a password or token: use a git credential helper or SSH.`,
		flags: func(fs *flag.FlagSet) {
			fs.StringVar(&name, "name", "", "the team's name for the hub (default: the repo's name)")
		},
		run: func(ctx context.Context, env Env, args []string) error {
			if len(args) != 1 {
				return usageError{"want one argument, the hub's <git-url|path>"}
			}
			o, id, err := hubOpts(env)
			if err != nil {
				return err
			}
			g, err := hub.Init(ctx, o, id, args[0], strings.TrimSpace(name), func(_ *hub.Git, in hub.Info) (map[string][]byte, error) {
				return registry.Genesis(id, in)
			})
			if err != nil {
				return err
			}
			fmt.Fprintln(env.Stdout, "Created the hub.")
			if err := printHub(ctx, env.Stdout, g); err != nil {
				return err
			}
			_, err = fmt.Fprintf(env.Stdout, "\nGive teammates your fingerprint by a channel they already trust (in person,\na call). They join with:\n  poke hub join --admin-fingerprint %s %s\n",
				id.PublicKey().Fingerprint(), hub.Redact(g.Config().URL))
			return err
		},
	}
}

func hubJoinCmd() *command {
	var fp string
	return &command{
		name:  "join",
		args:  "<git-url|path>",
		short: "Join your team's hub",
		long: `Join your team's hub: fetch it into a bare repo in the data directory (see
'poke paths') and check hub.json's signature. Once you confirm an admin's key
fingerprint, told you by a channel you already trust, with --admin-fingerprint
or by typing yes on a terminal, poke pins hub.json and its admins and
publishes your people card, pending until an admin approves it. Unconfirmed,
nothing is stored. A poke home is in one hub at a time.`,
		flags: func(fs *flag.FlagSet) {
			fs.StringVar(&fp, "admin-fingerprint", "", "an admin's key fingerprint, SHA256:..., as the admin gave it to you")
		},
		run: func(ctx context.Context, env Env, args []string) error {
			if len(args) != 1 {
				return usageError{"want one argument, the hub's <git-url|path>"}
			}
			o, id, err := hubOpts(env)
			if err != nil {
				return err
			}
			g, err := hub.Join(ctx, o, args[0], func(g *hub.Git, in hub.Info) (map[string][]byte, error) {
				tw := tabwriter.NewWriter(env.Stdout, 0, 0, 2, ' ', 0)
				fmt.Fprintf(tw, "The hub at %s:\n  id\t%s\n  name\t%s\n", hub.Redact(g.Config().URL), in.ID, in.Name)
				var fps []string
				for _, a := range in.Admins {
					k, _ := identity.ParsePublicKey(a.PublicKey) // checked by hub.Join
					fps = append(fps, k.Fingerprint())
					fmt.Fprintf(tw, "  admin\t%s\t%s\n", a.Handle, k.Fingerprint())
				}
				tw.Flush()
				if err := confirm(env, "admin-fingerprint", fp, fps, "trust this hub and its admins"); err != nil {
					return nil, err
				}
				r, err := registry.Load(g, g.Config().Pin)
				if err != nil {
					return nil, err
				}
				return r.Propose(id, time.Now().UTC().Truncate(time.Second))
			})
			if err != nil {
				return err
			}
			fmt.Fprintf(env.Stdout, "Joined the hub. An admin approves your people card with 'poke team approve %s';\n'poke team list' shows its status.\n", id.Handle)
			return printHub(ctx, env.Stdout, g)
		},
	}
}

// confirm passes if given, a fingerprint from the flag --name, is one of
// want, or, with no flag, if the user types yes on a terminal. It never
// takes a yes from a pipe, so a script or agent can't confirm blindly.
func confirm(env Env, name, given string, want []string, what string) error {
	refused := fmt.Errorf("not confirmed, so nothing was stored. Check a fingerprint above with its owner by a channel you already trust (in person, a call), then run again with --%s <fingerprint>, or on a terminal and type yes", name)
	switch {
	case given != "" && slices.Contains(want, given):
		fmt.Fprintf(env.Stdout, "--%s matches %s.\n", name, given)
		return nil
	case given != "":
		return fmt.Errorf("--%s %.80q matches no fingerprint above; nothing was stored", name, given)
	case env.IsTerminal == nil || !env.IsTerminal():
		return refused
	}
	fmt.Fprintf(env.Stdout, "Checked a fingerprint with its owner? Type yes to %s: ", what)
	if line, _ := bufio.NewReader(env.Stdin).ReadString('\n'); strings.TrimSpace(line) != "yes" {
		fmt.Fprintln(env.Stdout)
		return refused
	}
	return nil
}

func hubStatusCmd() *command {
	return &command{
		name:  "status",
		short: "Show the hub this poke home is in",
		run: func(ctx context.Context, env Env, args []string) error {
			if err := noArgs(args); err != nil {
				return err
			}
			g, err := openHub(env)
			if err != nil {
				return err
			}
			return printHub(ctx, env.Stdout, g)
		},
	}
}

func hubSyncCmd() *command {
	return &command{
		name:  "sync",
		short: "Fetch the hub and adopt its new files",
		run: func(ctx context.Context, env Env, args []string) error {
			if err := noArgs(args); err != nil {
				return err
			}
			g, err := openHub(env)
			if err != nil {
				return err
			}
			before, err := g.Head(ctx)
			if err != nil {
				return err
			}
			if err := g.Sync(ctx); err != nil {
				return err
			}
			n, err := g.Added(ctx, before)
			if err != nil {
				return err
			}
			head, err := g.Head(ctx)
			if err != nil {
				return err
			}
			files := "files"
			if n == 1 {
				files = "file"
			}
			fmt.Fprintf(env.Stdout, "Synced: %d new %s, head %s.\n", n, files, head)
			return nil
		},
	}
}

// hubOpts gathers what every hub command needs: the paths, and the local
// identity, whose handle authors hub commits.
func hubOpts(env Env) (hub.Opts, identity.Identity, error) {
	p, err := config.Resolve(env.Getenv)
	if err != nil {
		return hub.Opts{}, identity.Identity{}, fmt.Errorf("resolve paths: %w", err)
	}
	id, err := identity.Load(identity.Dir(p))
	if errors.Is(err, fs.ErrNotExist) {
		return hub.Opts{}, id, errors.New("no identity yet: run 'poke register user --handle <handle> --name <name>' first")
	} else if err != nil {
		return hub.Opts{}, id, fmt.Errorf("load identity: %w", err)
	}
	var environ []string
	if env.Environ != nil {
		environ = env.Environ()
	}
	return hub.Opts{Paths: p, Handle: id.Handle, Env: environ}, id, nil
}

func openHub(env Env) (*hub.Git, error) {
	o, _, err := hubOpts(env)
	if err != nil {
		return nil, err
	}
	g, err := hub.Open(o)
	if errors.Is(err, hub.ErrNotJoined) {
		return nil, fmt.Errorf("%w yet: run 'poke hub init <git-url|path>' to start one, or 'poke hub join <git-url|path>'", err)
	}
	return g, err
}

func printHub(ctx context.Context, w io.Writer, g *hub.Git) error {
	info, err := g.Info()
	if err != nil {
		return err
	}
	head, err := g.Head(ctx)
	if err != nil {
		return err
	}
	var admins []string
	for _, a := range info.Admins {
		admins = append(admins, a.Handle)
	}
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintf(tw, "url\t%s\nid\t%s\nname\t%s\nadmins\t%s\nhead\t%s\nlast sync\t%s\nrepo\t%s\n",
		hub.Redact(g.Config().URL), g.ID(), info.Name, strings.Join(admins, ", "),
		head, g.LastSync().Format(time.RFC3339), g.Dir())
	return tw.Flush()
}
