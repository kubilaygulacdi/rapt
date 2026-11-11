package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"
	"text/tabwriter"

	"github.com/kubilaygulacdi/poke/internal/config"
	"github.com/kubilaygulacdi/poke/internal/identity"
)

func registerCmd() *command {
	c := &command{name: "register", short: "Register yourself and your projects"}
	c.add(registerUserCmd(), registerProjectCmd())
	return c
}

func registerUserCmd() *command {
	var handle, name string
	return &command{
		name:  "user",
		short: "Create your identity: a handle, a name and a signing key",
		long: `Create your poke identity: a handle, a display name and an ed25519 signing
key. They are stored in the identity directory under the config directory
(see 'poke paths'): the directory 0700, the files 0600.

The identity is local only; no hub knows about it. poke never replaces an
identity or a key: if one exists, this prints it and fails.`,
		flags: func(fs *flag.FlagSet) {
			fs.StringVar(&handle, "handle", "", "your handle: 2-32 characters from a-z, 0-9 and -, starting with a letter")
			fs.StringVar(&name, "name", "", "your display name, e.g. \"Ada Lovelace\"")
		},
		run: func(_ context.Context, env Env, args []string) error {
			if err := noArgs(args); err != nil {
				return err
			}
			name = strings.TrimSpace(name)
			if handle == "" || name == "" {
				return usageError{"--handle and --name are required"}
			}
			if err := errors.Join(identity.ValidHandle(handle), identity.ValidName(name)); err != nil {
				return usageError{err.Error()}
			}
			p, err := config.Resolve(env.Getenv)
			if err != nil {
				return fmt.Errorf("resolve paths: %w", err)
			}
			dir := identity.Dir(p)

			id, newKey, err := identity.Create(dir, handle, name)
			if errors.Is(err, identity.ErrExists) {
				old, lerr := identity.Load(dir)
				if lerr != nil {
					return fmt.Errorf("%w, but it cannot be loaded: %w", err, lerr)
				}
				printIdentity(env.Stdout, old, dir)
				return fmt.Errorf("%w; poke never replaces it", err)
			}
			if err != nil {
				return fmt.Errorf("create identity: %w", err)
			}
			printIdentity(env.Stdout, id, dir)
			if newKey {
				fmt.Fprintln(env.Stdout, "\nCreated a new signing key.")
			} else {
				fmt.Fprintln(env.Stdout, "\nKept the signing key already in the directory.")
			}
			fmt.Fprintln(env.Stdout, "This identity is local only; no hub knows about it.")
			return nil
		},
	}
}

func printIdentity(w io.Writer, id identity.Identity, dir string) {
	pub := id.PublicKey()
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintf(tw, "handle\t%s\nname\t%s\npublic key\t%s\nfingerprint\t%s\ndirectory\t%s\n",
		id.Handle, id.Name, pub, pub.Fingerprint(), dir)
	tw.Flush()
}
