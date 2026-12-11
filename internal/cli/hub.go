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

	"github.com/kubilaygulacdi/rapt/internal/config"
	"github.com/kubilaygulacdi/rapt/internal/hub"
	"github.com/kubilaygulacdi/rapt/internal/identity"
	"github.com/kubilaygulacdi/rapt/internal/registry"
	"github.com/kubilaygulacdi/rapt/internal/setup"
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
repo, which is enough to try rapt alone or with two RAPT_HOMEs. rapt keeps a
bare copy of the hub in the data directory (see 'rapt paths'), writes
hub.json and pushes it. A rapt home is in one hub at a time. The URL must not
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
			g, err := hub.Init(ctx, o, id, args[0], strings.TrimSpace(name), func(_ *hub.Git, in hub.Info, _ hub.Admin) (map[string][]byte, error) {
				return registry.Genesis(id, in)
			})
			if err != nil {
				return err
			}
			fmt.Fprintln(env.Stdout, "Created the hub.")
			if err := printHub(ctx, env.Stdout, g); err != nil {
				return err
			}
			_, err = fmt.Fprintf(env.Stdout, "\nGive teammates your fingerprint by a channel they already trust (in person,\na call). They join with:\n  rapt hub join --admin-fingerprint %s %s\n",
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
'rapt paths') and check hub.json's signature. rapt shows the hub's admins and
trusts it only once you confirm the fingerprint of the admin who signed
hub.json, which that admin gives you by a channel you already trust: with
--admin-fingerprint, or by typing it (at least its last 16 characters) on a
terminal. Then rapt pins hub.json and its admins and publishes your people
card, pending until an admin approves it. Unconfirmed, nothing is stored. A
rapt home is in one hub at a time.`,
		flags: func(fs *flag.FlagSet) {
			fs.StringVar(&fp, "admin-fingerprint", "", "the fingerprint, SHA256:..., of the admin who signed hub.json, as they gave it to you")
		},
		run: func(ctx context.Context, env Env, args []string) error {
			if len(args) != 1 {
				return usageError{"want one argument, the hub's <git-url|path>"}
			}
			g, id, err := joinHub(ctx, env, args[0], fp, false)
			if err != nil {
				return err
			}
			fmt.Fprintf(env.Stdout, "Joined the hub. An admin approves your people card with 'rapt team approve %s';\n'rapt team list' shows its status.\n", id.Handle)
			return printHub(ctx, env.Stdout, g)
		},
	}
}

// joinHub joins the hub at url, as 'rapt hub join' does, fp the admin's
// fingerprint, "" to type it. With fresh, as rapt setup joins, it refuses
// (setup.ErrNickTaken) a hub where my handle is someone else's, or has a
// version with another key: there, joining would propose a new key for
// that handle.
func joinHub(ctx context.Context, env Env, url, fp string, fresh bool) (*hub.Git, identity.Identity, error) {
	o, id, err := hubOpts(env)
	if err != nil {
		return nil, id, err
	}
	g, err := hub.Join(ctx, o, url, func(g *hub.Git, in hub.Info, signer hub.Admin) (map[string][]byte, error) {
		tw := tabwriter.NewWriter(env.Stdout, 0, 0, 2, ' ', 0)
		fmt.Fprintf(tw, "The hub at %s:\n  id\t%s\n  name\t%q\n", hub.Redact(g.Config().URL), in.ID, in.Name)
		var want string
		for _, a := range in.Admins {
			k, _ := identity.ParsePublicKey(a.PublicKey) // checked by hub.Join
			note := ""
			if a == signer {
				want, note = k.Fingerprint(), "  (signed hub.json)"
			}
			fmt.Fprintf(tw, "  admin\t%s\t%s%s\n", a.Handle, k.Fingerprint(), note)
		}
		tw.Flush()
		if err := confirm(env, "admin-fingerprint", fp, want, signer.Handle+" (who signed hub.json)", false); err != nil {
			return nil, err
		}
		r, err := registry.Load(g, g.Config().Pin)
		if err == nil && fresh {
			err = taken(r, id)
		}
		if err == nil {
			_, err = r.Propose(ctx, id, time.Now().UTC().Truncate(time.Second))
		}
		return nil, err
	})
	return g, id, err
}

// taken is setup.ErrNickTaken if id's handle on r is someone else's: a
// pinned admin's with another key, a card in use with another key, or a
// flooded card directory. A pending or invalid version by another key
// takes nothing (design §4.2: junk never blocks a handle); the admin
// tells them apart, as for 'rapt hub join'. If the hub has a version of
// mine under the handle too, from an earlier join cut short, picking
// another nick would leave it there: then it is a plain error.
func taken(r *registry.Registry, id identity.Identity) error {
	mine := id.PublicKey()
	p, err := r.Person(id.Handle)
	if err != nil {
		return err
	}
	k, admin := r.AdminKey(id.Handle)
	if !(admin && k != mine || p.Flooded || p.Current != nil && p.Current.Key != mine) {
		return nil
	}
	if slices.ContainsFunc(p.Versions, func(v *registry.Version) bool { return v.Key == mine }) {
		return fmt.Errorf("someone on this hub is %s already, and it also holds a card of yours as %s, from an earlier join; nothing was stored: ask your admin about it", id.Handle, id.Handle)
	}
	return fmt.Errorf("%w: someone on it is %s already; nothing was stored", setup.ErrNickTaken, id.Handle)
}

// confirm passes if given, the value of --name, is want, a key
// fingerprint, or, with no flag and unless flagOnly, if the user types
// want, or at least its last identity.TypedMin characters, on a terminal. Either way the
// user has to know the fingerprint, which should come from its owner by a
// channel they already trust; a program driving a terminal can still type,
// so this is not proof that a person confirmed. who is whose key it is.
func confirm(env Env, name, given, want, who string, flagOnly bool) error {
	how := "pass it with --" + name
	if !flagOnly {
		how += ", or type it on a terminal"
	}
	refused := fmt.Errorf("not confirmed, so nothing was stored: get the fingerprint of %s from its owner by a channel you already trust (in person, a call), then %s", who, how)
	switch {
	case given != "" && given == want:
		fmt.Fprintf(env.Stdout, "--%s matches %s.\n", name, who)
		return nil
	case given != "":
		return fmt.Errorf("--%s %.80q is not the fingerprint of %s; nothing was stored", name, given, who)
	case flagOnly || env.IsTerminal == nil || !env.IsTerminal():
		return refused
	}
	fmt.Fprintf(env.Stdout, "Type the fingerprint of %s as its owner gave it to you (at least its last %d characters): ", who, identity.TypedMin)
	line, _ := bufio.NewReader(env.Stdin).ReadString('\n')
	if typed := strings.TrimSpace(line); len(typed) < identity.TypedMin || !strings.HasSuffix(want, typed) {
		fmt.Fprintln(env.Stdout)
		return refused
	}
	return nil
}

// ownKey reports whether key, a pending version's verified author key, is
// this rapt home's own identity key, compared as keys, never by handle: a
// card can name my handle with another key. Then the person has no
// fingerprint to check with anyone, and ownKey says so in one line about
// what.
func ownKey(env Env, id identity.Identity, key identity.PublicKey, what string) bool {
	if key == (identity.PublicKey{}) || key != id.PublicKey() {
		return false
	}
	fmt.Fprintf(env.Stdout, "%s is by you (your own key): no fingerprint to check.\n", what)
	return true
}

func hubStatusCmd() *command {
	return &command{
		name:  "status",
		short: "Show the hub this rapt home is in, your fingerprint and, for an admin, the line teammates join with",
		run: func(ctx context.Context, env Env, args []string) error {
			if err := noArgs(args); err != nil {
				return err
			}
			g, err := openHub(env)
			if err != nil {
				return err
			}
			if err := printHub(ctx, env.Stdout, g); err != nil {
				return err
			}
			_, id, err := hubOpts(env)
			if err != nil {
				return nil // no identity: nothing of mine to show
			}
			fp := id.PublicKey().Fingerprint()
			fmt.Fprintf(env.Stdout, "\nYou are %s, fingerprint %s.\n", id.Handle, fp)
			if info, err := g.Info(); err == nil && slices.ContainsFunc(info.Admins, func(a hub.Admin) bool {
				return a.Handle == id.Handle && a.PublicKey == id.PublicKey().String()
			}) {
				// The line alone, nothing else on it, to copy whole.
				fmt.Fprintf(env.Stdout, "Teammates join with this line; send it to them:\n%s\n", joinCmd(fp, g.Config().URL))
			}
			return nil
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
				return fromHub(err)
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
		return hub.Opts{}, id, errors.New("no identity yet: run 'rapt register user --handle <handle> --name <name>' first")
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
		return nil, fmt.Errorf("%w yet: run 'rapt hub init <git-url|path>' to start one, or 'rapt hub join <git-url|path>'", err)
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
