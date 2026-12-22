package update

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/kubilaygulacdi/rapt/internal/update/releasetest"
)

func TestIsReleaseNewer(t *testing.T) {
	for v, want := range map[string]bool{
		"v0.1.0": true, "v1.20.3": true, "v0.2.0-rc.1": true,
		"dev": false, "0.1.0": false, "v0.1": false, "v0.1.0-3-gabcdef": false, "v0.1.0-dirty": false, "v0.1.0/x": false, "": false,
		"v1.0.0-beta.2": true, "v1.0.0-rc": false, "v1.0.0-IMPORTANT.run.rapt.update": false, "v1.0.0-run.1": false,
		"v1.0.0-rc.123456": false, "v1234567.0.0": false, "v1.0.0-rc.1\n": false,
	} {
		if got := IsRelease(v); got != want {
			t.Errorf("IsRelease(%q) = %v, want %v", v, got, want)
		}
	}
	tests := []struct {
		a, b string
		want bool
	}{
		{"v0.1.2", "v0.1.1", true},
		{"v0.1.1", "v0.1.2", false},
		{"v0.1.1", "v0.1.1", false},
		{"v0.10.0", "v0.9.9", true},
		{"v1.0.0", "v0.99.0", true},
		{"v0.2.0", "v0.2.0-rc.1", true},
		{"v0.2.0-rc.1", "v0.2.0", false},
		{"v0.2.0-rc.2", "v0.2.0-rc.1", true},
		{"v0.1.2", "dev", false},
		{"", "v0.1.0", false},
	}
	for _, tt := range tests {
		if got := Newer(tt.a, tt.b); got != tt.want {
			t.Errorf("Newer(%q, %q) = %v, want %v", tt.a, tt.b, got, tt.want)
		}
	}
}

func TestBaseArchive(t *testing.T) {
	for v, want := range map[string]string{
		"":                                 DefaultBase,
		"https://mirror.example.com/rapt/": "https://mirror.example.com/rapt",
		"http://127.0.0.1:8000":            "http://127.0.0.1:8000",
		"http://localhost:8000":            "http://localhost:8000",
		"http://[::1]:8000":                "http://[::1]:8000",
		"http://mirror.example.com":        "",
		"file:///tmp/rapt":                 "",
		"mirror.example.com":               "",
	} {
		got, err := Base(func(k string) string { return map[string]string{"RAPT_DOWNLOAD_BASE": v}[k] })
		if want == "" {
			if err == nil {
				t.Errorf("Base(%q) = %q, want an error", v, got)
			}
			continue
		}
		if err != nil || got != want {
			t.Errorf("Base(%q) = %q, %v; want %q", v, got, err, want)
		}
	}
	for tg, want := range map[string]string{
		"linux/amd64": "rapt_linux_amd64.tar.gz", "darwin/arm64": "rapt_darwin_arm64.tar.gz",
		"windows/amd64": "rapt_windows_amd64.zip", "windows/arm64": "rapt_windows_arm64.zip",
		"freebsd/amd64": "", "linux/386": "",
	} {
		goos, goarch, _ := strings.Cut(tg, "/")
		got, err := Archive(goos, goarch)
		if (err != nil) != (want == "") || got != want {
			t.Errorf("Archive(%s) = %q, %v; want %q", tg, got, err, want)
		}
	}
}

func TestLatest(t *testing.T) {
	ctx := context.Background()
	s := releasetest.New(t, "v0.1.2", []byte("new"), "linux/amd64")
	if got, err := Latest(ctx, s.Client(), s.URL); err != nil || got != "v0.1.2" {
		t.Errorf("Latest = %q, %v; want v0.1.2", got, err)
	}
	for name, h := range map[string]http.HandlerFunc{
		"no redirect":  func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("<html>")) },
		"not a tag":    func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, "/login", http.StatusFound) },
		"not a semver": func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, "/tag/latest", http.StatusFound) },
		"a path": func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "/tag/v1.0.0%2F..%2Fx", http.StatusFound)
		},
	} {
		srv := httptest.NewTLSServer(h)
		if got, err := Latest(ctx, srv.Client(), srv.URL); err == nil {
			t.Errorf("%s: Latest = %q, want an error", name, got)
		}
		srv.Close()
	}
}

func TestFetch(t *testing.T) {
	ctx := context.Background()
	s := releasetest.New(t, "v0.1.2", []byte("new rapt"), "linux/amd64", "windows/arm64")
	for _, tg := range []string{"linux/amd64", "windows/arm64"} {
		goos, goarch, _ := strings.Cut(tg, "/")
		if b, err := Fetch(ctx, s.Client(), s.URL, "v0.1.2", goos, goarch); err != nil || string(b) != "new rapt" {
			t.Errorf("Fetch(%s) = %q, %v", tg, b, err)
		}
	}
	if _, err := Fetch(ctx, s.Client(), s.URL, "v0.1.2", "darwin", "arm64"); err == nil {
		t.Error("Fetch of an archive the release lacks: no error")
	}

	// An archive that doesn't match checksums.txt, or one it doesn't list.
	good := s.Files["rapt_linux_amd64.tar.gz"]
	s.Files["rapt_linux_amd64.tar.gz"] = releasetest.TarGz(t, map[string][]byte{"rapt": []byte("evil")})
	if _, err := Fetch(ctx, s.Client(), s.URL, "v0.1.2", "linux", "amd64"); err == nil || !strings.Contains(err.Error(), "does not match checksums.txt") {
		t.Errorf("a bad checksum: %v", err)
	}
	s.Files["rapt_linux_amd64.tar.gz"] = good
	s.Files["checksums.txt"] = []byte("0000  other.tar.gz\n")
	if _, err := Fetch(ctx, s.Client(), s.URL, "v0.1.2", "linux", "amd64"); err == nil || !strings.Contains(err.Error(), "does not match checksums.txt") {
		t.Errorf("no checksum: %v", err)
	}
	if _, err := Fetch(ctx, s.Client(), s.URL, "../x", "linux", "amd64"); err == nil {
		t.Error("Fetch of no tag: no error")
	}
}

func TestExtract(t *testing.T) {
	if _, err := fromTarGz(releasetest.TarGz(t, map[string][]byte{"sub/rapt": []byte("x"), "LICENSE": []byte("l")}), "rapt"); err == nil {
		t.Error("a rapt below the archive's top was taken")
	}
	if b, err := fromTarGz(releasetest.TarGz(t, map[string][]byte{"./rapt": []byte("x")}), "rapt"); err != nil || string(b) != "x" {
		t.Errorf("./rapt: %q, %v", b, err)
	}
	if _, err := fromZip(releasetest.Zip(t, map[string][]byte{"rapt": []byte("x")}), "rapt.exe"); err == nil {
		t.Error("a zip without rapt.exe: no error")
	}
	if _, err := fromTarGz([]byte("not gzip"), "rapt"); err == nil {
		t.Error("not an archive: no error")
	}
}

func TestReplace(t *testing.T) {
	for _, goos := range []string{runtime.GOOS, "windows"} {
		t.Run(goos, func(t *testing.T) {
			dir := t.TempDir()
			exe := filepath.Join(dir, "rapt")
			if err := os.WriteFile(exe, []byte("old"), 0o750); err != nil {
				t.Fatal(err)
			}
			if err := Writable(exe); err != nil {
				t.Fatalf("Writable: %v", err)
			}
			if err := Replace(exe, []byte("new"), goos); err != nil {
				t.Fatalf("Replace: %v", err)
			}
			b, _ := os.ReadFile(exe)
			st, _ := os.Stat(exe)
			if string(b) != "new" {
				t.Errorf("exe holds %q, want new", b)
			}
			if runtime.GOOS != "windows" && st.Mode().Perm() != 0o750 {
				t.Errorf("mode %v, want 0750", st.Mode().Perm())
			}
			if ents, _ := os.ReadDir(dir); len(ents) != 1 {
				t.Errorf("left behind: %v", ents)
			}
		})
	}
}

func TestReplaceNotWritable(t *testing.T) {
	if runtime.GOOS == "windows" || os.Getuid() == 0 {
		t.Skip("needs a folder this user can't write to")
	}
	dir := t.TempDir()
	exe := filepath.Join(dir, "rapt")
	if err := os.WriteFile(exe, []byte("old"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(dir, 0o755) })
	if err := Writable(exe); !errors.Is(err, ErrNotWritable) {
		t.Errorf("Writable = %v, want ErrNotWritable", err)
	}
	if err := Replace(exe, []byte("new"), runtime.GOOS); !errors.Is(err, ErrNotWritable) {
		t.Errorf("Replace = %v, want ErrNotWritable", err)
	}
	if b, _ := os.ReadFile(exe); string(b) != "old" {
		t.Errorf("exe changed: %q", b)
	}
}

func TestManaged(t *testing.T) {
	for exe, want := range map[string]string{
		"/home/ada/.local/bin/rapt":                         "",
		"/usr/local/bin/rapt":                               "",
		"/opt/homebrew/Cellar/rapt/0.1.0/bin/rapt":          "brew upgrade rapt",
		"/home/linuxbrew/.linuxbrew/bin/rapt":               "brew upgrade rapt",
		"/usr/bin/rapt":                                     "the system's package manager",
		"/nix/store/abc-rapt-0.1.0/bin/rapt":                "Nix",
		`C:\Users\ada\scoop\apps\rapt\current\rapt.exe`:     "scoop update rapt",
		`C:\Users\ada\.local\bin\rapt.exe`:                  "",
		`C:\ProgramData\chocolatey\lib\rapt\tools\rapt.exe`: "choco upgrade rapt",
	} {
		who, cmd := Managed(exe)
		if got := cmp.Or(cmd, who); got != want {
			t.Errorf("Managed(%q) = %q, %q; want %q", exe, who, cmd, want)
		}
	}
}

func TestCheck(t *testing.T) {
	ctx := context.Background()
	s := releasetest.New(t, "v0.1.2", []byte("new"), "linux/amd64")
	data := filepath.Join(t.TempDir(), "data")
	now := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	env := map[string]string{"RAPT_DOWNLOAD_BASE": s.URL}
	c := NewCheck(func(k string) string { return env[k] }, data, "v0.1.1")
	c.Client, c.Now = s.Client(), func() time.Time { return now }

	const want = "rapt v0.1.2 is out: run 'rapt update'"
	if got := c.Notice(ctx); got != want {
		t.Errorf("Notice = %q, want %q", got, want)
	}
	st, err := os.Stat(filepath.Join(data, CheckFile))
	if err != nil {
		t.Fatal(err)
	}
	if d, _ := os.Stat(data); runtime.GOOS != "windows" && (st.Mode().Perm() != 0o600 || d.Mode().Perm() != 0o700) {
		t.Errorf("cache mode %v, folder %v; want 0600, 0700", st.Mode().Perm(), d.Mode().Perm())
	}
	// Ask asks each time; Known only reads what it kept.
	if got, err := c.Ask(ctx); got != "v0.1.2" || err != nil || s.Hits.Load() != 2 || c.Known() != got {
		t.Errorf("Ask = %q, %v, %d requests, Known %q", got, err, s.Hits.Load(), c.Known())
	}
	s.Hits.Store(1)
	// Within a day the cache answers, with no request.
	now = now.Add(23 * time.Hour)
	if got := c.Notice(ctx); got != want || s.Hits.Load() != 1 {
		t.Errorf("a day later: Notice = %q, %d requests; want %q, 1", got, s.Hits.Load(), want)
	}
	// After a day it asks again; a failed check is silent, and waits a day too.
	now = now.Add(2 * time.Hour)
	s.Close()
	if got := c.Notice(ctx); got != want || s.Hits.Load() != 1 {
		t.Errorf("server gone: Notice = %q, %d requests; want the cached %q", got, s.Hits.Load(), want)
	}
	if got, err := c.Ask(ctx); got != "v0.1.2" || err == nil || c.Known() != got {
		t.Errorf("server gone: Ask = %q, %v, Known %q; want the last answer and an error", got, err, c.Known())
	}
	// Up to date: nothing to say.
	c.Current = "v0.1.2"
	if got := c.Notice(ctx); got != "" {
		t.Errorf("up to date: Notice = %q", got)
	}

	// Another base: asked again, and its own answer.
	s2 := releasetest.New(t, "v0.1.1", []byte("x"), "linux/amd64")
	env["RAPT_DOWNLOAD_BASE"] = s2.URL
	c2 := NewCheck(func(k string) string { return env[k] }, data, "v0.1.1")
	c2.Client, c2.Now = s2.Client(), c.Now
	if got := c2.Notice(ctx); got != "" || s2.Hits.Load() != 1 {
		t.Errorf("another base: Notice = %q, %d requests; want none, 1", got, s2.Hits.Load())
	}

	// No check: opted out, a dev build, a base rapt doesn't take.
	for name, e := range map[string]map[string]string{
		"opt-out":  {"RAPT_NO_UPDATE_CHECK": "1"},
		"bad base": {"RAPT_DOWNLOAD_BASE": "http://mirror.example.com"},
	} {
		if NewCheck(func(k string) string { return e[k] }, data, "v0.1.1") != nil {
			t.Errorf("%s: a check", name)
		}
	}
	if NewCheck(func(string) string { return "" }, data, "dev") != nil {
		t.Error("dev build: a check")
	}
	if got := (*Check)(nil).Notice(ctx); got != "" {
		t.Errorf("nil check: %q", got)
	}
	if b, _ := os.ReadFile(filepath.Join(data, CheckFile)); !bytes.Contains(b, []byte(`"checked"`)) {
		t.Errorf("cache: %s", b)
	}
}

// TestRedirects: a download follows https only (http only to this
// machine), and from DefaultBase only to GitHub's hosts.
func TestRedirects(t *testing.T) {
	req := func(u string) *http.Request { r, _ := http.NewRequest("GET", u, nil); return r }
	for _, tt := range []struct {
		base, to string
		ok       bool
	}{
		{DefaultBase, "https://objects.githubusercontent.com/x", true},
		{DefaultBase, "https://github.com/kubilaygulacdi/rapt/releases/download/v0.1.2/x", true},
		{DefaultBase, "https://release-assets.githubusercontent.com/x", true},
		{DefaultBase, "https://evil.example.com/x", false},
		{DefaultBase, "https://githubusercontent.com.example.com/x", false},
		{DefaultBase, "http://objects.githubusercontent.com/x", false},
		{"https://mirror.example.com", "https://cdn.example.net/x", true},
		{"https://mirror.example.com", "http://cdn.example.net/x", false},
		{"https://mirror.example.com", "http://127.0.0.1:8000/x", true},
	} {
		err := redirects(tt.base)(req(tt.to), []*http.Request{req(tt.base)})
		if (err == nil) != tt.ok {
			t.Errorf("from %s to %s: %v, want ok %v", tt.base, tt.to, err, tt.ok)
		}
	}
	// Fetch follows the policy: the server sends the archive elsewhere, over http.
	other := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://mirror.example.com/rapt.tar.gz", http.StatusFound)
	}))
	defer other.Close()
	if _, err := Fetch(context.Background(), other.Client(), other.URL, "v0.1.2", "linux", "amd64"); err == nil || !strings.Contains(err.Error(), "https only") {
		t.Errorf("Fetch through an http redirect: %v", err)
	}
}

// TestUnpackCap: a tar.gz whose entries before rapt unpack to more than
// the cap is refused, not read through.
func TestUnpackCap(t *testing.T) {
	r := &capped{r: strings.NewReader(strings.Repeat("x", 100)), n: 10}
	b, err := io.ReadAll(r)
	if len(b) != 10 || err == nil || !strings.Contains(err.Error(), "unpacks to more than") {
		t.Errorf("capped: %d bytes, %v", len(b), err)
	}
}

// TestReplaceWindowsRecover: on Windows, a new rapt that can't take the
// old one's place puts it back; if even that fails, the error says how.
func TestReplaceWindowsRecover(t *testing.T) {
	old := rename
	t.Cleanup(func() { rename = old })
	for _, back := range []bool{true, false} {
		dir := t.TempDir()
		exe := filepath.Join(dir, "rapt.exe")
		if err := os.WriteFile(exe, []byte("old"), 0o755); err != nil {
			t.Fatal(err)
		}
		n := 0
		rename = func(from, to string) error {
			n++
			if n == 2 || n == 3 && !back { // into place, then back
				return errors.New("access denied")
			}
			return os.Rename(from, to)
		}
		err := Replace(exe, []byte("new"), "windows")
		b, _ := os.ReadFile(exe)
		switch {
		case back && (err == nil || !strings.Contains(err.Error(), "the old one is back in place") || string(b) != "old"):
			t.Errorf("put back: %v, exe %q", err, b)
		case !back && (err == nil || !strings.Contains(err.Error(), "rename "+exe+".old to rapt.exe (in PowerShell: Move-Item '"+exe+".old' '"+exe+"'), or install rapt again: "+InstallPs1)):
			t.Errorf("not put back: %v", err)
		}
	}
}

// limits makes the limits on a silent server short.
func limits(t *testing.T, answer, start, stall time.Duration) {
	oldA, oldF, oldS := AnswerFor, StartFor, StallFor
	t.Cleanup(func() { AnswerFor, StartFor, StallFor = oldA, oldF, oldS })
	AnswerFor, StartFor, StallFor = answer, start, stall
}

// TestSilentServer: a server that hangs ends an update soon, before its
// answer or in a download; a slow download that moves is finished.
func TestSilentServer(t *testing.T) {
	limits(t, 50*time.Millisecond, 2*time.Second, 300*time.Millisecond)
	s := releasetest.New(t, "v0.1.2", []byte("new"), "linux/amd64")
	stop := make(chan struct{})
	// serve is a server that hangs in the file hang, and sends the others in
	// pieces, gap apart.
	serve := func(hang string, gap time.Duration) string {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			name := path.Base(r.URL.Path)
			if name == hang {
				if name != "latest" {
					w.Write([]byte("x"))
					w.(http.Flusher).Flush()
				}
				<-stop
				return
			}
			b := s.Files[name]
			for i := range b {
				if i%(len(b)/8+1) == 0 {
					w.(http.Flusher).Flush()
					time.Sleep(gap)
				}
				w.Write(b[i : i+1])
			}
		}))
		t.Cleanup(srv.Close)
		return srv.URL
	}
	c, ctx := &http.Client{}, context.Background()
	silent, stuck, slow := serve("latest", 0), serve("rapt_linux_amd64.tar.gz", 0), serve("", 60*time.Millisecond)
	t.Cleanup(func() { close(stop) }) // before the servers close

	start := time.Now()
	if _, err := Latest(ctx, c, silent); err == nil || !strings.Contains(err.Error(), "no answer from 127.0.0.1:") || time.Since(start) > 5*time.Second {
		t.Errorf("Latest = %v in %v", err, time.Since(start))
	}
	if _, err := Fetch(ctx, c, stuck, "v0.1.2", "linux", "amd64"); err == nil || !strings.Contains(err.Error(), "the server stopped answering") {
		t.Errorf("Fetch, a server that hangs = %v", err)
	}
	start = time.Now() // in all longer than StallFor
	if b, err := Fetch(ctx, c, slow, "v0.1.2", "linux", "amd64"); err != nil || string(b) != "new" || time.Since(start) < StallFor {
		t.Errorf("Fetch, slow = %q, %v in %v", b, err, time.Since(start))
	}
}

// TestLateFirstByte: a download may take StartFor to begin, not longer.
func TestLateFirstByte(t *testing.T) {
	limits(t, time.Second, 2*time.Second, 50*time.Millisecond)
	s := releasetest.New(t, "v0.1.2", []byte("new"), "linux/amd64")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(200 * time.Millisecond)
		w.Write(s.Files[path.Base(r.URL.Path)])
	}))
	defer srv.Close()
	if b, err := Fetch(context.Background(), &http.Client{}, srv.URL, "v0.1.2", "linux", "amd64"); err != nil || string(b) != "new" {
		t.Errorf("a first byte after StallFor: %q, %v", b, err)
	}
	StartFor = 50 * time.Millisecond
	if _, err := Fetch(context.Background(), &http.Client{}, srv.URL, "v0.1.2", "linux", "amd64"); err == nil || !strings.Contains(err.Error(), "the server stopped answering") {
		t.Errorf("a first byte after StartFor: %v", err)
	}
}

// TestCacheFIFO: a FIFO in the cache's place holds no one.
func TestCacheFIFO(t *testing.T) {
	c := &Check{File: filepath.Join(t.TempDir(), CheckFile), Base: "http://127.0.0.1:9", Current: "v0.1.1"}
	if err := exec.Command("mkfifo", c.File).Run(); err != nil {
		t.Skip("no mkfifo:", err)
	}
	got := make(chan string, 1)
	go func() { got <- c.Known() }()
	select {
	case k := <-got:
		if k != "" {
			t.Errorf("Known = %q", k)
		}
	case <-time.After(5 * time.Second):
		t.Error("Known blocks on a FIFO")
	}
}

// TestCheckCancelled: a check its session ended is none: the next asks.
func TestCheckCancelled(t *testing.T) {
	s := releasetest.New(t, "v0.1.2", []byte("new"), "linux/amd64")
	c := &Check{File: filepath.Join(t.TempDir(), CheckFile), Base: s.URL, Current: "v0.1.1", Client: s.Client()}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	c.Newer(ctx)
	if got := c.Newer(context.Background()); got != "v0.1.2" {
		t.Errorf("after a cancelled check Newer = %q, want v0.1.2", got)
	}
}
