// Package update is 'rapt update': it finds rapt's latest release the way
// install.sh and install.ps1 do (the same base URL, RAPT_DOWNLOAD_BASE, the
// same archive names and checksums.txt), checks the archive's SHA-256,
// takes the rapt binary out of it and puts it in place of the running one,
// next to it and then renamed over it. Check is the look for a newer
// release behind 'rapt ui”s question and the notices.
package update

import (
	"archive/tar"
	"archive/zip"
	"bufio"
	"bytes"
	"cmp"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/kubilaygulacdi/rapt/internal/safefs"
)

// DefaultBase is where releases are, as in the install scripts;
// RAPT_DOWNLOAD_BASE replaces it.
const DefaultBase = "https://github.com/kubilaygulacdi/rapt/releases"

// The install scripts' one-line commands, which install for the person
// alone, in ~/.local/bin, with no sudo or admin rights.
const (
	InstallSh  = "curl -fsSL https://raw.githubusercontent.com/kubilaygulacdi/rapt/main/install.sh | sh"
	InstallPs1 = `powershell -c "irm https://raw.githubusercontent.com/kubilaygulacdi/rapt/main/install.ps1 | iex"`
)

// Install is the install script's command on goos.
func Install(goos string) string {
	if goos == "windows" {
		return InstallPs1
	}
	return InstallSh
}

// Limits on what a download may be, so a wrong server can't fill the disk
// or the memory.
const (
	maxArchive   = 256 << 20
	maxChecksums = 1 << 20
	maxBinary    = 512 << 20
	maxUnpacked  = 1 << 30 // all a tar.gz's entries, read through to find rapt
)

// Base is RAPT_DOWNLOAD_BASE, or DefaultBase, without a trailing slash.
// Only https is taken, or http to this machine (a test mirror).
func Base(getenv func(string) string) (string, error) {
	b := strings.TrimRight(cmp.Or(getenv("RAPT_DOWNLOAD_BASE"), DefaultBase), "/")
	u, err := url.Parse(b)
	if err != nil || u.Host == "" {
		return "", fmt.Errorf("RAPT_DOWNLOAD_BASE is no URL: %q", b)
	}
	switch {
	case u.Scheme == "https":
	case u.Scheme == "http" && loopback(u.Hostname()):
	default:
		return "", fmt.Errorf("RAPT_DOWNLOAD_BASE must be an https URL (or http to this machine), got %q", b)
	}
	return b, nil
}

// Local reports whether base is http to this machine: a test mirror.
func Local(base string) bool {
	u, err := url.Parse(base)
	return err == nil && u.Scheme == "http" && loopback(u.Hostname())
}

// redirects is the redirect policy of a download from base: https only,
// or http to this machine; from DefaultBase only to github.com and
// *.githubusercontent.com, where GitHub keeps release assets.
func redirects(base string) func(*http.Request, []*http.Request) error {
	return func(req *http.Request, via []*http.Request) error {
		if len(via) >= 10 {
			return errors.New("too many redirects")
		}
		u := req.URL
		switch {
		case u.Scheme == "https":
		case u.Scheme == "http" && loopback(u.Hostname()):
		default:
			return fmt.Errorf("refused a redirect to %s: https only", u.Redacted())
		}
		if base == DefaultBase {
			h := strings.ToLower(u.Hostname())
			if h != "github.com" && !strings.HasSuffix(h, ".githubusercontent.com") {
				return fmt.Errorf("refused a redirect to %s: rapt's releases are on github.com", u.Redacted())
			}
		}
		return nil
	}
}

func loopback(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// Archive is the release archive for goos and goarch, as goreleaser names
// it: rapt_linux_amd64.tar.gz, rapt_windows_arm64.zip.
func Archive(goos, goarch string) (string, error) {
	switch goos {
	case "linux", "darwin", "windows":
	default:
		return "", fmt.Errorf("no rapt release is built for %s (rapt runs on Linux, macOS and Windows)", goos)
	}
	switch goarch {
	case "amd64", "arm64":
	default:
		return "", fmt.Errorf("no rapt release is built for the CPU %s (rapt is built for amd64 and arm64)", goarch)
	}
	if goos == "windows" {
		return "rapt_" + goos + "_" + goarch + ".zip", nil
	}
	return "rapt_" + goos + "_" + goarch + ".tar.gz", nil
}

// tagRE is a release's tag: v1.2.3, or a pre-release such as v1.2.3-rc.1.
// A git describe of a commit after a tag (v1.2.3-4-gabcdef) or a dirty
// tree is none. Its numbers are short and its words three: a server names
// the tag, and rapt repeats it to an agent, so it can carry no text.
var tagRE = regexp.MustCompile(`^v(\d{1,5})\.(\d{1,5})\.(\d{1,5})(?:-((?:alpha|beta|rc)\.\d{1,5}))?$`)

// IsRelease reports whether v is a release's version, not a dev build.
func IsRelease(v string) bool {
	return tagRE.MatchString(v)
}

// Newer reports whether release a is newer than b. A pre-release comes
// before its release; two pre-releases of one version compare as text.
func Newer(a, b string) bool {
	ma, mb := tagRE.FindStringSubmatch(a), tagRE.FindStringSubmatch(b)
	if ma == nil || mb == nil {
		return false
	}
	for i := 1; i <= 3; i++ {
		x, _ := strconv.Atoi(ma[i])
		y, _ := strconv.Atoi(mb[i])
		if x != y {
			return x > y
		}
	}
	switch {
	case ma[4] == mb[4]:
		return false
	case ma[4] == "":
		return true
	case mb[4] == "":
		return false
	}
	return ma[4] > mb[4]
}

// AnswerFor is how long base may take to name its latest release, StartFor
// how long a download may take to bring its first byte (a company proxy may
// scan the whole file first), and StallFor how long it may bring nothing
// after that: a server that hangs ends an update soon, and a slow download
// that moves can take its time. Tests make them short.
var (
	AnswerFor = 5 * time.Second
	StartFor  = 60 * time.Second
	StallFor  = 10 * time.Second
)

// errQuiet is why a download that brought nothing for that long ended.
var errQuiet = errors.New("the server stopped answering")

// Latest is the latest release's tag: base/latest answers with a redirect
// to base/tag/<tag>, which is not followed. GitHub's latest skips
// pre-releases.
func Latest(ctx context.Context, c *http.Client, base string) (string, error) {
	nc := *c
	nc.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	ctx, cancel := context.WithTimeoutCause(ctx, AnswerFor, errQuiet)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/latest", nil)
	if err != nil {
		return "", fmt.Errorf("ask for the latest release: %w", err)
	}
	resp, err := nc.Do(req)
	if err != nil {
		if context.Cause(ctx) == errQuiet {
			err = fmt.Errorf("no answer from %s in %v", req.URL.Host, AnswerFor)
		}
		return "", fmt.Errorf("ask for the latest release: %w", err)
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	resp.Body.Close()
	loc, err := resp.Location()
	if err != nil || resp.StatusCode < 300 || resp.StatusCode > 399 {
		return "", fmt.Errorf("%s/latest names no release (%s)", base, resp.Status)
	}
	dir, tag := path.Split(strings.TrimRight(loc.Path, "/"))
	if !strings.HasSuffix(dir, "/tag/") || !IsRelease(tag) {
		return "", fmt.Errorf("%s/latest names no release: it points at %q", base, loc.Path)
	}
	return tag, nil
}

// Fetch downloads the release tag's archive for goos and goarch from
// base/download/<tag>/, checks it against that release's checksums.txt,
// and returns the rapt binary in it.
func Fetch(ctx context.Context, c *http.Client, base, tag, goos, goarch string) ([]byte, error) {
	if !IsRelease(tag) {
		return nil, fmt.Errorf("no release: %q", tag)
	}
	name, err := Archive(goos, goarch)
	if err != nil {
		return nil, err
	}
	dir := base + "/download/" + tag + "/"
	nc := *c
	nc.CheckRedirect = redirects(base)
	c = &nc
	archive, err := get(ctx, c, dir+name, maxArchive)
	if err != nil {
		return nil, err
	}
	sums, err := get(ctx, c, dir+"checksums.txt", maxChecksums)
	if err != nil {
		return nil, err
	}
	want := checksum(sums, name)
	got := sha256.Sum256(archive)
	if want == "" || !strings.EqualFold(want, hex.EncodeToString(got[:])) {
		return nil, fmt.Errorf("%s does not match checksums.txt; nothing was changed", name)
	}
	exe := "rapt"
	if goos == "windows" {
		return fromZip(archive, exe+".exe")
	}
	return fromTarGz(archive, exe)
}

// get is the body of url, at most limit bytes. It gives up once the server
// sent nothing for StartFor, or for StallFor after its first byte.
func get(ctx context.Context, c *http.Client, url string, limit int64) (body []byte, err error) {
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	quiet := time.AfterFunc(StartFor, func() { cancel(errQuiet) })
	defer quiet.Stop()
	defer func() {
		if err != nil && context.Cause(ctx) == errQuiet {
			err = fmt.Errorf("download %s: %w", url, errQuiet)
		}
	}()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, fmt.Errorf("download %s: %w", url, err)
	}
	resp, err := c.Do(req)
	if err != nil {
		return nil, fmt.Errorf("download %s: %w", url, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("download %s: %s", url, resp.Status)
	}
	b, err := io.ReadAll(io.LimitReader(moving{resp.Body, quiet}, limit+1))
	if err != nil {
		return nil, fmt.Errorf("download %s: %w", url, err)
	}
	if int64(len(b)) > limit {
		return nil, fmt.Errorf("download %s: larger than %d MiB", url, limit>>20)
	}
	return b, nil
}

// moving is r, each read that brings something giving quiet StallFor more.
type moving struct {
	r     io.Reader
	quiet *time.Timer
}

func (m moving) Read(p []byte) (int, error) {
	n, err := m.r.Read(p)
	if n > 0 {
		m.quiet.Reset(StallFor)
	}
	return n, err
}

// checksum is name's SHA-256 in sums, a sha256sum listing, "" if none.
func checksum(sums []byte, name string) string {
	sc := bufio.NewScanner(bytes.NewReader(sums))
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) == 2 && strings.TrimPrefix(f[1], "*") == name {
			return f[0]
		}
	}
	return ""
}

// fromTarGz is the regular file name at the top of a tar.gz archive.
func fromTarGz(archive []byte, name string) ([]byte, error) {
	zr, err := gzip.NewReader(bytes.NewReader(archive))
	if err != nil {
		return nil, fmt.Errorf("read the archive: %w", err)
	}
	tr := tar.NewReader(&capped{r: zr, n: maxUnpacked})
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return nil, fmt.Errorf("the archive holds no %s", name)
		}
		if err != nil {
			return nil, fmt.Errorf("read the archive: %w", err)
		}
		if path.Clean(h.Name) != name || h.Typeflag != tar.TypeReg {
			continue
		}
		return readAll(tr, name)
	}
}

// capped reads at most n bytes of r, then fails: entries before rapt
// can't make a tar.gz be read through forever.
type capped struct {
	r io.Reader
	n int64
}

func (c *capped) Read(p []byte) (int, error) {
	if c.n <= 0 {
		return 0, fmt.Errorf("the archive unpacks to more than %d MiB", maxUnpacked>>20)
	}
	if int64(len(p)) > c.n {
		p = p[:c.n]
	}
	n, err := c.r.Read(p)
	c.n -= int64(n)
	return n, err
}

// fromZip is the file name at the top of a zip archive.
func fromZip(archive []byte, name string) ([]byte, error) {
	zr, err := zip.NewReader(bytes.NewReader(archive), int64(len(archive)))
	if err != nil {
		return nil, fmt.Errorf("read the archive: %w", err)
	}
	for _, f := range zr.File {
		if path.Clean(f.Name) != name || !f.Mode().IsRegular() {
			continue
		}
		r, err := f.Open()
		if err != nil {
			return nil, fmt.Errorf("read %s in the archive: %w", name, err)
		}
		defer r.Close()
		return readAll(r, name)
	}
	return nil, fmt.Errorf("the archive holds no %s", name)
}

func readAll(r io.Reader, name string) ([]byte, error) {
	b, err := io.ReadAll(io.LimitReader(r, maxBinary+1))
	if err != nil {
		return nil, fmt.Errorf("read %s in the archive: %w", name, err)
	}
	if len(b) > maxBinary || len(b) == 0 {
		return nil, fmt.Errorf("%s in the archive is empty or too large", name)
	}
	return b, nil
}

// Executable is the running rapt, symlinks resolved.
func Executable() (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", fmt.Errorf("find the running rapt: %w", err)
	}
	if exe, err = filepath.EvalSymlinks(exe); err != nil {
		return "", fmt.Errorf("find the running rapt: %w", err)
	}
	return exe, nil
}

// Managed names the package manager that owns exe, if exe is where one
// keeps its files, and the command that updates rapt with it ("" if
// there is none to give); "" if none owns it.
func Managed(exe string) (manager, command string) {
	p := strings.ReplaceAll(exe, `\`, "/") // Windows paths too, on any OS
	lp := strings.ToLower(p)
	switch {
	case strings.Contains(p, "/Cellar/") || strings.Contains(p, "/.linuxbrew/"):
		return "Homebrew", "brew upgrade rapt"
	case strings.HasPrefix(p, "/nix/store/"):
		return "Nix", ""
	case strings.HasPrefix(p, "/snap/"):
		return "snap", "snap refresh rapt"
	case strings.Contains(lp, "/scoop/apps/"):
		return "Scoop", "scoop update rapt"
	case strings.Contains(lp, "/chocolatey/"):
		return "Chocolatey", "choco upgrade rapt"
	case strings.Contains(lp, "/winget/packages/"):
		return "WinGet", "winget upgrade rapt"
	case strings.HasPrefix(p, "/usr/bin/"), strings.HasPrefix(p, "/bin/"), strings.HasPrefix(p, "/usr/sbin/"), strings.HasPrefix(p, "/sbin/"):
		return "the system's package manager", ""
	}
	return "", ""
}

// rename is os.Rename; tests make it fail.
var rename = os.Rename

// ErrNotWritable is Writable's error when the person can't write exe's
// folder: rapt never uses sudo.
var ErrNotWritable = errors.New("not writable")

// Writable checks that a new binary can be put next to exe and renamed
// over it: a file can be made in its folder, and exe itself replaced.
func Writable(exe string) error {
	f, err := os.CreateTemp(filepath.Dir(exe), ".rapt-update-*")
	if err != nil {
		if errors.Is(err, os.ErrPermission) {
			return fmt.Errorf("%s: %w", filepath.Dir(exe), ErrNotWritable)
		}
		return fmt.Errorf("check %s: %w", filepath.Dir(exe), err)
	}
	f.Close()
	os.Remove(f.Name())
	return nil
}

// Replace puts bin in place of exe, with exe's file mode: written next to
// it, then renamed over it, so a rapt still running from exe keeps
// working and a cut short update leaves exe as it was; the folder is
// synced after the rename. On Windows a running exe can't be replaced,
// but it can be renamed: it is moved aside to exe.old first (Cleanup
// removes it on a later run), and back if the new one can't take its
// place; if that fails too, the error says how to put it back by hand.
func Replace(exe string, bin []byte, goos string) error {
	st, err := os.Stat(exe)
	if err != nil {
		return fmt.Errorf("read %s: %w", exe, err)
	}
	dir := filepath.Dir(exe)
	f, err := os.CreateTemp(dir, ".rapt-update-*")
	if err != nil {
		if errors.Is(err, os.ErrPermission) {
			return fmt.Errorf("%s: %w", dir, ErrNotWritable)
		}
		return fmt.Errorf("write next to %s: %w", exe, err)
	}
	tmp := f.Name()
	defer os.Remove(tmp) // gone once renamed
	_, err = f.Write(bin)
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Chmod(tmp, st.Mode().Perm())
	}
	if err != nil {
		return fmt.Errorf("write next to %s: %w", exe, err)
	}
	if goos == "windows" {
		old := exe + ".old"
		_ = os.Remove(old)
		if err := rename(exe, old); err != nil {
			return fmt.Errorf("move %s aside: %w", exe, err)
		}
		if err := rename(tmp, exe); err != nil {
			if berr := rename(old, exe); berr != nil {
				return fmt.Errorf("put the new rapt at %s: %w; and the old one could not be put back (%v): rename %s to %s (in PowerShell: Move-Item '%s' '%s'), or install rapt again: %s", exe, err, berr, old, filepath.Base(exe), old, exe, InstallPs1)
			}
			return fmt.Errorf("put the new rapt at %s: %w; the old one is back in place", exe, err)
		}
		_ = os.Remove(old) // fails while the old one still runs
		return nil
	}
	if err := rename(tmp, exe); err != nil {
		return fmt.Errorf("put the new rapt at %s: %w", exe, err)
	}
	safefs.SyncDir(dir)
	return nil
}

// Cleanup removes the exe.old an update on Windows left next to the
// running rapt, once that one no longer runs.
func Cleanup() {
	if exe, err := Executable(); err == nil {
		_ = os.Remove(exe + ".old")
	}
}
