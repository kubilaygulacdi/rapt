package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"text/tabwriter"

	"github.com/kubilaygulacdi/poke/internal/hub"
	"github.com/kubilaygulacdi/poke/internal/registry"
)

func teamCmd() *command {
	c := &command{name: "team", short: "See the hub's people and approve newcomers"}
	c.add(teamApproveCmd(), teamListCmd())
	return c
}

func teamApproveCmd() *command {
	var fp string
	return &command{
		name:  "approve",
		args:  "<handle>",
		short: "Approve a teammate's pending people card (admins only)",
		long: `Approve a teammate's pending people card once you have checked its key
fingerprint with them by a channel you already trust: pass it with
--fingerprint, or type yes on a terminal. Then every poke takes it as theirs.`,
		flags: func(fs *flag.FlagSet) {
			fs.StringVar(&fp, "fingerprint", "", "the teammate's key fingerprint, SHA256:..., as they gave it to you")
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
			p, _ := r.Person(args[0])
			v := p.Next
			if v == nil || v.Status != registry.Pending {
				return fmt.Errorf("%.40q has no pending people card (see 'poke team list')", args[0])
			}
			fmt.Fprintf(env.Stdout, "Pending people card %s:\n", v.Path)
			tw := tabwriter.NewWriter(env.Stdout, 0, 0, 2, ' ', 0)
			fmt.Fprintf(tw, "  handle\t%s\n  name\t%s\n  fingerprint\t%s\n", v.Card.Handle, v.Card.Name, v.Key.Fingerprint())
			if p.Current != nil {
				fmt.Fprintf(tw, "  replaces\t%s (v%d)\n", p.Current.Key.Fingerprint(), p.Current.Card.Version)
			}
			tw.Flush()
			if err := confirm(env, "fingerprint", fp, []string{v.Key.Fingerprint()}, "approve this card"); err != nil {
				return err
			}
			files, err := r.Countersign(id, v)
			if err == nil {
				err = g.Add(ctx, files, fmt.Sprintf("team: approve %s v%d", v.Card.Handle, v.Card.Version))
			}
			if err != nil {
				return err
			}
			fmt.Fprintf(env.Stdout, "Approved %s (v%d).\n", v.Card.Handle, v.Card.Version)
			return nil
		},
	}
}

func teamListCmd() *command {
	return &command{
		name:  "list",
		short: "List the hub's people: approved, pending and invalid cards",
		long: `Sync the hub and list everyone's people card: the approved version in use,
and a pending or invalid version after it, which is never used.`,
		run: func(ctx context.Context, env Env, args []string) error {
			if err := noArgs(args); err != nil {
				return err
			}
			_, r, err := loadTeam(ctx, env)
			if err != nil {
				return err
			}
			tw := tabwriter.NewWriter(env.Stdout, 0, 0, 2, ' ', 0)
			fmt.Fprintln(tw, "HANDLE\tNAME\tSTATUS\tFINGERPRINT\tADMIN")
			for _, p := range r.People() {
				admin := map[bool]string{true: "admin"}[r.IsAdmin(p.Handle)]
				for _, v := range []*registry.Version{p.Current, p.Next} {
					switch {
					case v == nil:
					case v.Status == registry.Invalid:
						fmt.Fprintf(tw, "%s\t-\tinvalid: %s: %s\t-\t%s\n", p.Handle, v.Path, v.Reason, admin)
					default:
						fmt.Fprintf(tw, "%s\t%s\t%s v%d\t%s\t%s\n", p.Handle, v.Card.Name, v.Status, v.Card.Version, v.Key.Fingerprint(), admin)
					}
				}
			}
			return tw.Flush()
		},
	}
}

// loadTeam syncs the hub and loads its people.
func loadTeam(ctx context.Context, env Env) (*hub.Git, *registry.Registry, error) {
	g, err := openHub(env)
	if err == nil {
		err = g.Sync(ctx)
	}
	if err != nil {
		return nil, nil, err
	}
	r, err := registry.Load(g, g.Config().Pin)
	return g, r, err
}
