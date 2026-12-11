package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"text/tabwriter"

	"github.com/kubilaygulacdi/rapt/internal/hub"
	"github.com/kubilaygulacdi/rapt/internal/registry"
)

func teamCmd() *command {
	c := &command{name: "team", short: "See the hub's people and approve newcomers"}
	c.add(teamApproveCmd(), teamListCmd())
	return c
}

func teamApproveCmd() *command {
	var fp string
	var version int
	return &command{
		name:  "approve",
		args:  "<handle>",
		short: "Approve a teammate's pending people card (admins only)",
		long: `Approve a version of a teammate's people card that is pending above their
current one. Pick it with --fingerprint, the key fingerprint the teammate
gave you by a channel you already trust, or --version; with one pending
version, typing its fingerprint (at least the last 16 characters) on a
terminal also works. A version that replaces the teammate's current key needs
--fingerprint.`,
		flags: func(fs *flag.FlagSet) {
			fs.StringVar(&fp, "fingerprint", "", "the teammate's key fingerprint, SHA256:..., as they gave it to you")
			fs.IntVar(&version, "version", 0, "the pending version to approve")
		},
		run: func(ctx context.Context, env Env, args []string) error {
			if len(args) != 1 {
				return usageError{"want one argument, the teammate's <handle>"}
			}
			_, id, err := hubOpts(env)
			if err != nil {
				return err
			}
			g, r, err := loadTeam(ctx, env)
			if err != nil {
				return err
			}
			if !r.IsAdmin(id.Handle) {
				return errors.New("only an admin of this hub can approve people cards")
			}
			p, err := r.Person(args[0])
			if err != nil {
				return err
			}
			pending := p.Pending()
			if len(pending) == 0 {
				return fmt.Errorf("%.40q has no people card version pending above its current one (see 'rapt team list')", args[0])
			}
			fmt.Fprintf(env.Stdout, "People card versions of %s:\n", p.Handle)
			tw := tabwriter.NewWriter(env.Stdout, 0, 0, 2, ' ', 0)
			if c := p.Current; c != nil {
				fmt.Fprintf(tw, "  v%d\tcurrent\t%q\n", c.N, c.Card.Name)
			}
			var v *registry.Version
			for _, c := range pending {
				fmt.Fprintf(tw, "  v%d\tpending\t%q\n", c.N, c.Card.Name) // no fingerprint: the admin has it from the teammate alone
				if (version == 0 || c.N == version) && (fp == "" || c.Key.Fingerprint() == fp) {
					v = c
				}
			}
			tw.Flush()
			switch {
			case version == 0 && fp == "" && len(pending) > 1:
				return usageError{"several versions are pending: pick one with --fingerprint or --version"}
			case v == nil:
				return errors.New("no version pending above the current one matches --version and --fingerprint; nothing was stored")
			}
			// A key rotation is checked with its owner always, even to my own key.
			replaces := p.Current != nil && p.Current.Key != v.Key
			if replaces || !ownKey(env, id, v.Key, fmt.Sprintf("%s v%d", p.Handle, v.N)) {
				if err := confirm(env, "fingerprint", fp, v.Key.Fingerprint(), fmt.Sprintf("%s's v%d key", p.Handle, v.N), replaces); err != nil {
					return err
				}
			}
			files, err := r.Countersign(id, p, v.N)
			if err == nil {
				err = g.Add(ctx, files, fmt.Sprintf("team: approve %s v%d", p.Handle, v.N))
			}
			if err != nil {
				return err
			}
			fmt.Fprintf(env.Stdout, "Approved %s v%d.\n", p.Handle, v.N)
			return nil
		},
	}
}

func teamListCmd() *command {
	return &command{
		name:  "list",
		short: "List the hub's people: approved, pending and invalid cards",
		long: `Sync the hub and list everyone's people card: the approved version in use,
and the pending or invalid versions above it, which are never used.`,
		run: func(ctx context.Context, env Env, args []string) error {
			if err := noArgs(args); err != nil {
				return err
			}
			_, r, err := loadTeam(ctx, env)
			if err != nil {
				return err
			}
			people, more, err := r.People()
			if err != nil {
				return err
			}
			tw := tabwriter.NewWriter(env.Stdout, 0, 0, 2, ' ', 0)
			fmt.Fprintln(tw, "HANDLE\tNAME\tSTATUS\tFINGERPRINT\tADMIN")
			for _, p := range people {
				admin := map[bool]string{true: "admin"}[r.IsAdmin(p.Handle)]
				if p.Flooded {
					fmt.Fprintf(tw, "%s\t-\tflooded: more than %d files, none read\t-\t%s\n", p.Handle, registry.MaxPersonFiles, admin)
				}
				for _, v := range p.Versions {
					switch {
					case p.Current != nil && v.N < p.Current.N:
					case v.Status == registry.Invalid:
						fmt.Fprintf(tw, "%s\t-\tinvalid v%d: %s\t-\t%s\n", p.Handle, v.N, v.Reason, admin)
					default:
						fmt.Fprintf(tw, "%s\t%q\t%s v%d\t%s\t%s\n", p.Handle, v.Card.Name, v.Status, v.N, v.Key.Fingerprint(), admin)
					}
				}
			}
			if more > 0 {
				fmt.Fprintf(tw, "%d more handles not shown\n", more)
			}
			return tw.Flush()
		},
	}
}

// loadTeam syncs the hub and loads its people. A sync's or load's error
// is the hub's (fromHub).
func loadTeam(ctx context.Context, env Env) (*hub.Git, *registry.Registry, error) {
	g, err := openHub(env)
	if err != nil {
		return nil, nil, err
	}
	if err = g.Sync(ctx); err != nil {
		return nil, nil, fromHub(err)
	}
	r, err := registry.Load(g, g.Config().Pin)
	return g, r, fromHub(err)
}
