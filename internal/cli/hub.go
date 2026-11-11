package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/kubilaygulacdi/poke/internal/config"
	"github.com/kubilaygulacdi/poke/internal/hub"
	"github.com/kubilaygulacdi/poke/internal/identity"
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
		run: setup("Created the hub.", func(ctx context.Context, o hub.Opts, url string) (*hub.Git, error) {
			return hub.Init(ctx, o, url, strings.TrimSpace(name))
		}),
	}
}

func hubJoinCmd() *command {
	return &command{
		name:  "join",
		args:  "<git-url|path>",
		short: "Join your team's hub",
		long: `Join your team's hub: fetch it into a bare repo in the data directory (see
'poke paths') and read its hub.json. A poke home is in one hub at a time.`,
		run: setup("Joined the hub.", hub.Join),
	}
}

// setup runs hub init or join on its one <git-url|path> argument.
func setup(done string, do func(context.Context, hub.Opts, string) (*hub.Git, error)) func(context.Context, Env, []string) error {
	return func(ctx context.Context, env Env, args []string) error {
		if len(args) != 1 {
			return usageError{"want one argument, the hub's <git-url|path>"}
		}
		o, err := hubOpts(env)
		if err != nil {
			return err
		}
		g, err := do(ctx, o, args[0])
		if err != nil {
			return err
		}
		fmt.Fprintln(env.Stdout, done)
		return printHub(ctx, env.Stdout, g)
	}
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
func hubOpts(env Env) (hub.Opts, error) {
	p, err := config.Resolve(env.Getenv)
	if err != nil {
		return hub.Opts{}, fmt.Errorf("resolve paths: %w", err)
	}
	id, err := identity.Load(identity.Dir(p))
	if errors.Is(err, fs.ErrNotExist) {
		return hub.Opts{}, errors.New("no identity yet: run 'poke register user --handle <handle> --name <name>' first")
	} else if err != nil {
		return hub.Opts{}, fmt.Errorf("load identity: %w", err)
	}
	var environ []string
	if env.Environ != nil {
		environ = env.Environ()
	}
	return hub.Opts{Paths: p, Handle: id.Handle, Env: environ}, nil
}

func openHub(env Env) (*hub.Git, error) {
	o, err := hubOpts(env)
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
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintf(tw, "url\t%s\nid\t%s\nname\t%s\nadmins\t%s\nhead\t%s\nlast sync\t%s\nrepo\t%s\n",
		hub.Redact(g.Config().URL), g.ID(), info.Name, strings.Join(info.Admins, ", "),
		head, g.LastSync().Format(time.RFC3339), g.Dir())
	return tw.Flush()
}
