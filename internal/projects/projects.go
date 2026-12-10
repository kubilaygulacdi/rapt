// Package projects is the local project mapping: which folder on this
// machine holds the repo of each project the person registered here
// (projects.json in the config directory, never published), and the
// hardened git command rapt reads such a repo with.
package projects

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"

	"github.com/kubilaygulacdi/rapt/internal/config"
	"github.com/kubilaygulacdi/rapt/internal/envvar"
	"github.com/kubilaygulacdi/rapt/internal/hub"
	"github.com/kubilaygulacdi/rapt/internal/message"
	"github.com/kubilaygulacdi/rapt/internal/safefs"
)

// LocalProject is where a project's repo is on this machine.
type LocalProject struct {
	Path   string `json:"path"`   // absolute, clean
	Branch string `json:"branch"` // the branch an older rapt answered from; "" since, and unused
}

// ProjectsFile is the local project mapping, slug to LocalProject. It is
// never published.
func ProjectsFile(p config.Paths) string { return filepath.Join(p.Config, "projects.json") }

const maxProjectsFile = 256 << 10

var branchRe = regexp.MustCompile(`^([A-Za-z0-9_][A-Za-z0-9._-]*/)*[A-Za-z0-9_][A-Za-z0-9._-]*$`)

func (l LocalProject) ok() bool {
	return filepath.IsAbs(l.Path) && filepath.Clean(l.Path) == l.Path && (l.Branch == "" ||
		len(l.Branch) <= 255 && branchRe.MatchString(l.Branch) && !strings.Contains(l.Branch, "..") && !strings.HasSuffix(l.Branch, ".lock"))
}

// LoadProjects reads the local project mapping, strictly: a regular file
// of the user's, that no one else can write, of at most 256 KiB, in the
// exact form SaveProject writes, with valid slugs, absolute clean paths and
// plain branch names. No file is no projects.
func LoadProjects(p config.Paths) (map[string]LocalProject, error) {
	name, m := ProjectsFile(p), map[string]LocalProject{}
	f, err := os.OpenFile(name, os.O_RDONLY|safefs.NoFollow|syscall.O_NONBLOCK, 0)
	if errors.Is(err, fs.ErrNotExist) {
		return m, nil
	} else if err != nil {
		return nil, fmt.Errorf("read %s: %w", name, err)
	}
	defer f.Close()
	st, err := f.Stat()
	if err == nil && !st.Mode().IsRegular() {
		err = errors.New("not a regular file")
	} else if err == nil {
		err = safefs.CheckOwner(name, st, os.Getuid(), 0o022)
	}
	var b []byte
	if err == nil {
		b, err = io.ReadAll(io.LimitReader(f, maxProjectsFile+1))
	}
	if err == nil && len(b) > maxProjectsFile {
		err = fmt.Errorf("larger than %d bytes", maxProjectsFile)
	} else if err == nil {
		err = hub.DecodeCanonical(b, &m)
	}
	for slug, l := range m {
		if err == nil && (!message.ValidSlug(slug) || !l.ok()) {
			err = fmt.Errorf("project %.50q: the slug, path or branch is not valid", slug)
		}
	}
	if err != nil {
		return nil, fmt.Errorf("read %s (change it only with 'rapt register project'): %w", name, err)
	}
	return m, nil
}

// SaveProject maps slug to l in the local project mapping. It writes the
// whole file anew, 0600, to a synced temp file renamed into place, in a
// config directory created 0700 if missing.
func SaveProject(p config.Paths, slug string, l LocalProject) error {
	if !message.ValidSlug(slug) || !l.ok() {
		return fmt.Errorf("project %.50q: the slug, path or branch is not valid", slug)
	}
	m, err := LoadProjects(p)
	if err != nil {
		return err
	}
	m[slug] = l
	if err := os.MkdirAll(p.Config, 0o700); err != nil {
		return fmt.Errorf("create config directory: %w", err)
	}
	f, err := os.CreateTemp(p.Config, ".projects-*.json") // 0600
	if err != nil {
		return fmt.Errorf("save %s: %w", ProjectsFile(p), err)
	}
	_, err = f.Write(hub.EncodeJSON(m))
	if err == nil {
		err = f.Sync()
	}
	if err = errors.Join(err, f.Close()); err == nil {
		err = os.Rename(f.Name(), ProjectsFile(p))
	}
	if err != nil {
		os.Remove(f.Name())
		return fmt.Errorf("save %s: %w", ProjectsFile(p), err)
	}
	safefs.SyncDir(p.Config)
	return nil
}

// hardened are the settings every git command on a person's repo runs
// with. The repo's own config, which an agent working in it may be able to
// write, can name commands git runs as the user, outside any sandbox: the
// file system monitor (core.fsmonitor), hooks, and the fetch that a
// promisor remote starts for a missing object (its upload-pack or ssh
// command). These turn them off: no monitor, no hooks, and no transport
// at all, so no fetch can start; GIT_NO_LAZY_FETCH (git 2.45) says the
// same. A setting on the command line wins over every config file.
var hardened = []string{
	"-c", "core.fsmonitor=false",
	"-c", "core.hooksPath=/dev/null",
	"-c", "protocol.allow=never",
	"-c", "protocol.file.allow=never",
	"-c", "protocol.git.allow=never",
	"-c", "protocol.ssh.allow=never",
	"-c", "protocol.http.allow=never",
	"-c", "protocol.https.allow=never",
	"-c", "protocol.ext.allow=never",
}

// Command returns a git command on the repo at dir, with env, for reading
// it only: with the hardened settings, without the optional locks that let
// a reading command refresh the index (--no-optional-locks), and without
// the variables that would point git at another repository.
func Command(ctx context.Context, dir string, env []string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, "git", slices.Concat([]string{"-C", dir, "--no-optional-locks"}, hardened, args)...)
	cmd.Env = append([]string{"GIT_TERMINAL_PROMPT=0", "GIT_NO_LAZY_FETCH=1", "GIT_OPTIONAL_LOCKS=0"}, slices.DeleteFunc(slices.Clone(env), func(kv string) bool {
		return envvar.Host.HasPrefix(kv, "GIT_") // git_dir is GIT_DIR on Windows
	})...)
	return cmd
}
