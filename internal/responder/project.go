package responder

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"unicode/utf8"

	"github.com/kubilaygulacdi/rapt/internal/config"
	"github.com/kubilaygulacdi/rapt/internal/hub"
	"github.com/kubilaygulacdi/rapt/internal/message"
	"github.com/kubilaygulacdi/rapt/internal/safefs"
)

// Policy is what a project's repo adds to the responder's lock-down, in two
// optional files committed under .rapt/:
//   - deny: deny globs on top of DefaultDeny, one per line, in .gitignore
//     syntax; blank lines and lines starting with # are skipped. A "!"
//     line is refused: a project can deny more, never less.
//   - include: globs, in the syntax of deny, of the files of the project's
//     working folder that git ignores which the answering side reads
//     anyway, on top of Markdown ones (worktree.go); deny wins over it. A
//     "!" line is refused.
//   - rules.md: extra rules for the answering agent, plain text, appended
//     after rapt's mandatory rules and marked as the project's.
//
// All are read from the commit, never from the working folder, which an
// agent working in it can write.
type Policy struct {
	Commit  string   // the full id of the commit all were read from: pass it as Opts.Commit
	Deny    []string // for Opts.Deny
	Include []string // for Opts.Include
	Rules   string   // for Opts.Rules
}

// Caps on the policy files, in bytes.
const (
	MaxDenyFile = 16 << 10
	MaxRules    = 8 << 10
)

// LoadPolicy reads the policy of repo at commit (HEAD if ""), from git, so
// it is the one the snapshot of that commit holds, never the working
// folder's. The caller passes the tip of the project's mapped branch
// (BranchTip), never a commit a requester names: an older commit could
// carry a weaker policy. A missing file adds nothing. One that is not a regular file (a symlink or a submodule), is
// larger than its cap, or holds control characters, bidi or zero-width
// marks fails the load, as does a malformed glob: a policy is never
// silently dropped. env is git's environment.
func LoadPolicy(ctx context.Context, repo, commit string, env []string) (Policy, error) {
	o := Opts{Repo: repo, Commit: commit, Env: env}
	var p Policy
	var err error
	if p.Commit, err = resolve(ctx, o); err != nil {
		return Policy{}, err
	}
	deny, err := policyFile(ctx, o, p.Commit, ".rapt/deny", MaxDenyFile)
	var include string
	if err == nil {
		include, err = policyFile(ctx, o, p.Commit, ".rapt/include", MaxDenyFile)
	}
	if err == nil {
		p.Rules, err = policyFile(ctx, o, p.Commit, ".rapt/rules.md", MaxRules)
	}
	globs := func(name, text, bang string) []string {
		var gs []string
		for line := range strings.Lines(text) {
			switch g := strings.TrimSpace(line); {
			case g == "" || strings.HasPrefix(g, "#"):
			case strings.HasPrefix(g, "!"):
				err = errors.Join(err, fmt.Errorf("%s: %.80q: %s", name, g, bang))
			default:
				gs = append(gs, g)
			}
		}
		if cerr := checkGlobs(gs); cerr != nil {
			err = errors.Join(err, fmt.Errorf("%s: %w", name, cerr))
		}
		return gs
	}
	p.Deny = globs(".rapt/deny", deny, "a project can deny more paths, never fewer")
	p.Include = globs(".rapt/include", include, `a "!" line is not read: deny paths in .rapt/deny`)
	if err != nil {
		return Policy{}, fmt.Errorf("project policy at %.12s: %w", p.Commit, err)
	}
	return p, nil
}

// BranchTip returns the full id of the commit repo's local branch
// refs/heads/<branch> points at, looked up by its exact name: never a tag
// or another ref of that name, which rev-parse falls back to when the
// branch is missing. Pass the id it returns, never the branch's name.
func BranchTip(ctx context.Context, repo, branch string, env []string) (string, error) {
	out, err := git(ctx, Opts{Repo: repo, Env: env}, "show-ref", "--verify", "--hash", "refs/heads/"+branch).Output()
	sha := strings.TrimSpace(string(out))
	if err != nil || branch == "" || !shaRe.MatchString(sha) {
		return "", fmt.Errorf("%s has no local branch %.100q: check it out, or map the project to an existing local branch with 'rapt register project'", repo, branch)
	}
	return sha, nil
}

// policyFile returns the text of the file at name in commit, "" if there is
// none.
func policyFile(ctx context.Context, o Opts, commit, name string, max int) (string, error) {
	out, err := git(ctx, o, "ls-tree", "-z", "--long", "--full-tree", commit, "--", name).Output()
	if err != nil || len(out) == 0 {
		return "", err
	}
	f := strings.Fields(strings.SplitN(string(out), "\t", 2)[0]) // <mode> <type> <object> <size>
	if len(f) != 4 || f[0] != "100644" && f[0] != "100755" {
		return "", fmt.Errorf("%s is not a regular file", name)
	}
	if n, err := strconv.Atoi(f[3]); err != nil || n > max {
		return "", fmt.Errorf("%s is larger than %d bytes", name, max)
	}
	b, err := git(ctx, o, "cat-file", "blob", f[2]).Output()
	if err == nil {
		err = checkText(name, string(b))
	}
	return string(b), err
}

// checkText refuses text with a message.Hidden rune: the rules go into the
// agent's system prompt.
func checkText(name, s string) error {
	if !utf8.ValidString(s) || message.HasHidden(s) {
		return fmt.Errorf("%s holds control characters, bidi or zero-width marks", name)
	}
	return nil
}

// projectRules is the system prompt's part for a project's rules r, framed
// between <tag> and </tag>. Run picks a random tag per run, so the rules
// can't close the frame; rapt's rules say they rank below them.
func projectRules(r, tag string) string {
	if strings.TrimSpace(r) == "" {
		return ""
	}
	return fmt.Sprintf("\nThe project's owners committed the rules between the %[1]s tags below in the repository, in .rapt/rules.md.\n\n"+
		"<%[1]s>\n%[2]s\n</%[1]s>\n", tag, strings.TrimSpace(r))
}

// LocalProject is where a project's repo is on this machine.
type LocalProject struct {
	Path   string `json:"path"`   // absolute, clean
	Branch string `json:"branch"` // the branch to answer from; "" for HEAD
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
