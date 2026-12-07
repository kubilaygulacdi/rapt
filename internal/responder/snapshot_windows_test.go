package responder

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/kubilaygulacdi/rapt/internal/config"
)

// TestSnapshotNativeWindows: on Windows itself, a commit holding names
// Windows can't hold (aux.c, a:b) and twins NTFS takes for one name
// (README, readme) makes a snapshot of README and ok.txt; the others are
// skipped and noted, in git's order, and nothing is written in their place.
func TestSnapshotNativeWindows(t *testing.T) {
	repo := newRepo(t, map[string]string{"ok.txt": "ok\n"})
	var entries []string
	for _, name := range []string{"README", "readme", "aux.c", "a:b"} { // git mktree: git add refuses the last two here
		blob := strings.TrimSpace(gitOut(t, repo, name, "hash-object", "-w", "--stdin"))
		entries = append(entries, "100644 blob "+blob+"\t"+name)
	}
	entries = append(entries, strings.TrimSpace(commitTreeEntry(t, repo)))
	o := Opts{Paths: config.Paths{Data: t.TempDir()}, Repo: repo, Env: gitEnv(t)}
	dir, skipped, _, release, err := snapshot(context.Background(), o, commitTree(t, repo, entries...), DefaultDeny)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	if got := listFiles(t, dir); !reflect.DeepEqual(got, []string{"README", "ok.txt"}) {
		t.Errorf("snapshot holds %q", got)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "README")); string(b) != "README" {
		t.Errorf("README holds %q, want its own contents", b)
	}
	if got := skippedPaths(skipped); !reflect.DeepEqual(got, []string{"a:b", "aux.c", "readme"}) {
		t.Errorf("skipped %q", got)
	}
	for _, k := range skipped {
		if k.Kind != "skipped" || k.Why == "" {
			t.Errorf("note %+v", k)
		}
	}
}
