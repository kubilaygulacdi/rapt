package responder

import (
	"archive/tar"
	"context"
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/kubilaygulacdi/rapt/internal/config"
	"github.com/kubilaygulacdi/rapt/internal/harness"
)

func TestUnportable(t *testing.T) {
	skipped := []string{
		"aux.c", "AUX", "Aux .c", "nul", "con.tar.gz", "com1", "LPT9.txt", "com¹", "LPT³.x", "conin$", "CONOUT$.log", "src/con/x.go",
		"a:b", "a*b", "a?b", `a"b`, "a<b", "a>b", "a|b", `a\b`, `secrets\k`, "a\x01b", "a\tb",
		"dir./x", "dir /x", "a.", "a ", "\xff.go", strings.Repeat("n", 256), strings.Repeat("😀", 128),
	}
	for _, p := range skipped {
		if unportable("windows", p) == "" {
			t.Errorf(`unportable("windows", %q) = "", want a reason`, p)
		}
		for _, goos := range []string{"linux", "darwin"} {
			if why := unportable(goos, p); why != "" {
				t.Errorf("unportable(%q, %q) = %q, want none", goos, p, why)
			}
		}
	}
	for _, p := range []string{"README", "readme", "src/main.go", ".github/x", ".env", "auxiliary.c", "console", "conin", "com0", "com10", "lpt",
		"x.con", " con", "a b", "a.b.c", "ünïcödé.md", strings.Repeat("n", 255), strings.Repeat("ü", 255)} {
		if why := unportable("windows", p); why != "" {
			t.Errorf(`unportable("windows", %q) = %q, want none`, p, why)
		}
	}
}

// tarOf returns a tar stream of regular files: name, contents, name, …
func tarOf(t *testing.T, files ...string) *strings.Reader {
	t.Helper()
	var buf strings.Builder
	tw := tar.NewWriter(&buf)
	for i := 0; i < len(files); i += 2 {
		if err := tw.WriteHeader(&tar.Header{Name: files[i], Typeflag: tar.TypeReg, Mode: 0o644, Size: int64(len(files[i+1]))}); err != nil {
			t.Fatal(err)
		}
		tw.Write([]byte(files[i+1]))
	}
	tw.Close()
	return strings.NewReader(buf.String())
}

func skippedPaths(s []skip) []string {
	var out []string
	for _, k := range s {
		out = append(out, k.Path)
	}
	return out
}

func TestExtractSkips(t *testing.T) {
	// Names Windows can't hold are skipped there and noted, without their
	// contents; a denied one is left out silently, as before.
	dir := t.TempDir()
	r := tarOf(t, "README", "r", "aux.c", sentinel, "a:b", sentinel, "secrets/a:b", sentinel, "src/con/x.go", sentinel, "ok.txt", "ok")
	got, err := extract(r, dir, DefaultDeny, "windows")
	if err != nil {
		t.Fatal(err)
	}
	if files := listFiles(t, dir); !reflect.DeepEqual(files, []string{"README", "ok.txt"}) {
		t.Errorf("wrote %q", files)
	}
	if paths := skippedPaths(got); !reflect.DeepEqual(paths, []string{"aux.c", "a:b", "src/con/x.go"}) {
		t.Errorf("skipped %q", paths)
	}
	b, _ := json.Marshal(got)
	if strings.Contains(string(b), sentinel) || strings.Count(string(b), `"kind":"skipped"`) != 3 || strings.Contains(string(b), `"why":""`) {
		t.Errorf("notes %s", b)
	}

	// A name the file system already holds, written by a twin it takes for
	// the same name, is skipped: the first one written stays.
	dir = t.TempDir()
	writeFiles(t, dir, map[string]string{"README": "first", "Makefile/x": "dir", "docs": "a file"})
	r = tarOf(t, "README", sentinel, "Makefile", sentinel, "docs/a.md", sentinel, "ok.txt", "ok", strings.Repeat("n", 300), sentinel)
	got, err = extract(r, dir, DefaultDeny, runtime.GOOS)
	if err != nil {
		t.Fatal(err)
	}
	if paths := skippedPaths(got); !reflect.DeepEqual(paths, []string{"README", "Makefile", "docs/a.md", strings.Repeat("n", 300)}) {
		t.Errorf("skipped %q", paths)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "README")); string(b) != "first" {
		t.Errorf("README = %q: a twin was written over", b)
	}
	if files := listFiles(t, dir); !reflect.DeepEqual(files, []string{"Makefile", "Makefile/x", "README", "docs", "ok.txt"}) {
		t.Errorf("wrote %q", files)
	}

	// The same name twice, or a file and a directory of one name, is a
	// malformed tree, not a twin: it fails.
	for _, files := range [][]string{{"a", "x", "a", "y"}, {"a", "x", "a/b", "y"}, {"a/b", "x", "a", "y"}, {"a/b", "x", "a/b/c", "y"}} {
		if _, err := extract(tarOf(t, files...), t.TempDir(), nil, runtime.GOOS); err == nil {
			t.Errorf("extract(%q) succeeded", files)
		}
	}
}

// TestSnapshotTwins: names a case- or normalization-insensitive file system
// takes for one are all written where it can hold them, and elsewhere the
// later one is skipped and noted. On Linux nothing is skipped.
func TestSnapshotTwins(t *testing.T) {
	repo := newRepo(t, map[string]string{"ok.txt": "ok\n"})
	blob := func(s string) string { return strings.TrimSpace(gitOut(t, repo, s, "hash-object", "-w", "--stdin")) }
	pairs := [][2]string{{"README", "readme"}, {"café.md", "café.md"}} // in git's order: NFD sorts first
	var entries []string
	want, wantSkipped := []string{"ok.txt"}, []string(nil)
	probe := t.TempDir()
	for _, p := range pairs {
		entries = append(entries, "100644 blob "+blob(p[0])+"\t"+p[0], "100644 blob "+blob(p[1])+"\t"+p[1])
		writeFiles(t, probe, map[string]string{p[0]: "x"})
		if _, err := os.Lstat(filepath.Join(probe, p[1])); err == nil {
			want, wantSkipped = append(want, p[0]), append(wantSkipped, p[1])
		} else {
			want = append(want, p[:]...)
		}
	}
	entries = append(entries, strings.TrimSpace(commitTreeEntry(t, repo)))
	o := Opts{Paths: config.Paths{Data: t.TempDir()}, Repo: repo, Env: gitEnv(t)}
	dir, skipped, _, release, err := snapshot(context.Background(), o, commitTree(t, repo, entries...), DefaultDeny)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	var got []string
	for _, f := range listFiles(t, dir) {
		b, _ := os.ReadFile(filepath.Join(dir, f))
		if f != "ok.txt" && string(b) != f { // each twin holds its own name
			t.Errorf("%s holds %q", f, b)
		}
		got = append(got, f)
	}
	if slices.Sort(want); !reflect.DeepEqual(got, want) || !reflect.DeepEqual(skippedPaths(skipped), wantSkipped) {
		t.Errorf("snapshot holds %q and skipped %q; want %q and %q", got, skippedPaths(skipped), want, wantSkipped)
	}
}

// TestSnapshotCommittedBytes: with Git for Windows' defaults in the repo's
// config, the snapshot still holds the committed bytes, LF line endings.
func TestSnapshotCommittedBytes(t *testing.T) {
	files := map[string]string{".gitattributes": "*.txt text\n", "a.txt": "one\ntwo\n", "b.go": "package b\n"}
	repo := newRepo(t, files)
	for _, kv := range [][2]string{{"core.autocrlf", "true"}, {"core.eol", "crlf"}} {
		gitOut(t, repo, "", "config", kv[0], kv[1])
	}
	o := Opts{Paths: config.Paths{Data: t.TempDir()}, Repo: repo, Env: gitEnv(t)}
	commit, err := resolve(context.Background(), o)
	if err != nil {
		t.Fatal(err)
	}
	dir, _, _, release, err := snapshot(context.Background(), o, commit, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	for name, data := range files {
		if b, _ := os.ReadFile(filepath.Join(dir, name)); string(b) != data {
			t.Errorf("%s = %q, want the committed %q", name, b, data)
		}
	}
}

// TestSnapshotNoFilters: a filter the repo's config and attributes name
// (as git-crypt's smudge, which decrypts) never runs: the snapshot holds the
// committed bytes. export-ignore leaves files out, as git archive did, a
// file or a whole directory.
func TestSnapshotNoFilters(t *testing.T) {
	files := map[string]string{".gitattributes": "*.yml filter=crypt ident\nhidden.txt export-ignore\nfixtures export-ignore\n",
		"config/prod.yml": "ciphertext $Id$\n", "kept.txt": "kept\n"}
	ignored := map[string]string{"hidden.txt": "x\n", "fixtures/a/b.txt": "x\n"}
	repo := newRepo(t, maps.Collect(func(yield func(string, string) bool) {
		for k, v := range files {
			yield(k, v)
		}
		for k, v := range ignored {
			yield(k, v)
		}
	}))
	marker := filepath.Join(t.TempDir(), "ran")
	gitOut(t, repo, "", "config", "filter.crypt.smudge", "git hash-object --stdin && echo >"+shellQuote(marker))
	gitOut(t, repo, "", "config", "filter.crypt.required", "true")
	o := Opts{Paths: config.Paths{Data: t.TempDir()}, Repo: repo, Env: gitEnv(t)}
	commit, err := resolve(context.Background(), o)
	if err != nil {
		t.Fatal(err)
	}
	dir, _, _, release, err := snapshot(context.Background(), o, commit, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	for name, data := range files {
		if b, _ := os.ReadFile(filepath.Join(dir, name)); string(b) != data {
			t.Errorf("%s = %q, want the committed %q", name, b, data)
		}
	}
	if _, err := os.Stat(marker); err == nil {
		t.Error("the smudge filter ran")
	}
	for name := range ignored {
		if _, err := os.Stat(filepath.Join(dir, name)); err == nil {
			t.Errorf("%s, export-ignore, is in the snapshot", name)
		}
	}
}

// TestSnapshotExportIgnoreFallback: where git can't read attributes from
// a commit (older than 2.40), the root .gitattributes' export-ignore
// patterns still leave files out, and the transcript notes it.
func TestSnapshotExportIgnoreFallback(t *testing.T) {
	old := attrSource
	attrSource = "--no-such-flag="
	t.Cleanup(func() { attrSource = old })
	repo := newRepo(t, map[string]string{".gitattributes": "# ours\nfixtures export-ignore\n*.log export-ignore diff\nkeep.txt -export-ignore\n",
		"fixtures/a/b.txt": "x\n", "x/y.log": "x\n", "keep.txt": "k\n", "src/main.go": "package main\n"})
	o := Opts{Paths: config.Paths{Data: t.TempDir()}, Repo: repo, Env: gitEnv(t)}
	commit, err := resolve(context.Background(), o)
	if err != nil {
		t.Fatal(err)
	}
	dir, skipped, _, release, err := snapshot(context.Background(), o, commit, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	if files := listFiles(t, dir); !reflect.DeepEqual(files, []string{".gitattributes", "keep.txt", "src", "src/main.go"}) {
		t.Errorf("snapshot holds %q", files)
	}
	if len(skipped) != 1 || skipped[0].Kind != "note" || skipped[0].Why != exportNote || skipped[0].Path != "" {
		t.Errorf("transcript lines: %+v", skipped)
	}
}

// TestSnapshotPartialClone: a file the repo lacks (a partial clone, which
// no fetch may complete here) fails the snapshot, saying what to do.
func TestSnapshotPartialClone(t *testing.T) {
	repo := newRepo(t, map[string]string{"ok.txt": "x\n"})
	missing := strings.Repeat("1", 40)
	tree := strings.TrimSpace(gitOut(t, repo, "100644 blob "+missing+"\tbig.bin\n", "mktree", "--missing"))
	commit := strings.TrimSpace(gitOut(t, repo, "", "-c", "user.name=t", "-c", "user.email=t@example.com", "commit-tree", "-m", "x", tree))
	o := Opts{Paths: config.Paths{Data: t.TempDir()}, Repo: repo, Env: gitEnv(t)}
	_, _, _, _, err := snapshot(context.Background(), o, commit, nil)
	if err == nil || !strings.Contains(err.Error(), "partial clone") || !strings.Contains(err.Error(), "git fetch --refetch, or git backfill") {
		t.Fatalf("snapshot = %v", err)
	}
}

// shellQuote quotes s for sh.
func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(filepath.ToSlash(s), "'", `'\''`) + "'"
}

// TestRunNotesSkipped: a file the snapshot skipped is a transcript line,
// path and why, before the agent's events, and the agent doesn't see it.
func TestRunNotesSkipped(t *testing.T) {
	h := &fakeHarness{version: "1", run: emitAll(initEvent, result("success", goodOutput))}
	o := newOpts(t, h)
	long := strings.Repeat("n", 300) + ".md" // longer than a name can be on Linux, macOS and Windows
	entries := strings.Split(strings.TrimSpace(gitOut(t, o.Repo, "", "ls-tree", "HEAD")), "\n")
	blob := strings.TrimSpace(gitOut(t, o.Repo, sentinel, "hash-object", "-w", "--stdin"))
	o.Commit = commitTree(t, o.Repo, append(entries, "100644 blob "+blob+"\t"+long)...)
	res, err := Run(context.Background(), o)
	if err != nil {
		t.Fatal(err)
	}
	tr, _ := os.ReadFile(res.Transcript)
	lines := strings.Split(strings.TrimSpace(string(tr)), "\n")
	var first skip
	if len(lines) != 3 || json.Unmarshal([]byte(lines[0]), &first) != nil || first.Kind != "skipped" || first.Path != long || first.Why == "" ||
		!strings.Contains(lines[1], `"kind":"`+string(harness.Init)+`"`) || strings.Contains(string(tr), sentinel) {
		t.Errorf("transcript:\n%s", tr)
	}
	for _, f := range h.files {
		if strings.HasPrefix(f, "nnn") {
			t.Errorf("the agent saw %s", f)
		}
	}
}
