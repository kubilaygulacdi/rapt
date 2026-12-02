package cli

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/kubilaygulacdi/rapt/internal/hub"
	"github.com/kubilaygulacdi/rapt/internal/identity"
	"github.com/kubilaygulacdi/rapt/internal/setup"
)

// TestSetupTerm walks the steps as 'rapt setup' runs them in a terminal
// (term): no Claude Code on PATH skips connecting; the name comes from
// git, else from the OS; Ada starts the hub, sees the join line, and
// registers her repo, which, hers as the admin, is approved at once; Bora
// joins with a nick that is Ada's, is refused with nothing stored, takes
// another and joins; outside a repo there is no repo step.
func TestSetupTerm(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX paths")
	}
	oldTemp, oldName := tempDirs, osName
	tempDirs, osName = func() []string { return nil }, func() string { return "Bora Çelik" }
	t.Cleanup(func() { tempDirs, osName = oldTemp, oldName })
	t.Setenv("PATH", "/usr/bin:/bin") // no claude
	hubDir := filepath.Join(realTempDir(t), "team.git")
	ctx := context.Background()

	person := func(gitName, repo string) (*setupSteps, *setup.Setup, map[string]string, string) {
		home := realTempDir(t)
		if gitName != "" {
			writeRepo(t, home, map[string]string{".gitconfig": "[user]\n\tname = " + gitName + "\n"})
		}
		wd := home
		if repo != "" {
			wd = filepath.Join(realTempDir(t), repo)
			gitDo(t, filepath.Dir(wd), "init", "-q", "-b", "main", wd)
			gitDo(t, wd, "commit", "-q", "--allow-empty", "-m", "start")
		}
		vars := map[string]string{"HOME": home, "RAPT_HOME": filepath.Join(home, "rapt")}
		env := Env{
			Getenv: func(k string) string { return vars[k] },
			Environ: func() []string {
				return []string{"PATH=" + os.Getenv("PATH"), "HOME=" + home, "GIT_CONFIG_NOSYSTEM=1"}
			},
			Getwd: func() (string, error) { return wd, nil },
		}
		s := &setupSteps{env: env, term: true, since: time.Now()}
		return s, &setup.Setup{Next: s.Next, Lock: s.lock}, vars, wd
	}
	next := func(s *setupSteps, want string) (*setup.Step, setup.Done) {
		t.Helper()
		st, d, err := s.Next(ctx, true)
		switch {
		case err != nil:
			t.Fatalf("Next: %v", err)
		case want == "" && st != nil:
			t.Fatalf("step %s, want none", st.Name)
		case want != "" && (st == nil || st.Name != want):
			t.Fatalf("step %v, want %s; done %q", st, want, d.Text)
		}
		return st, d
	}
	run := func(u *setup.Setup, step string, in map[string]any) error {
		t.Helper()
		_, err := u.Run(ctx, true, step, in)
		return err
	}

	// Ada: her git name, the nick from it.
	ada, adaRun, adaVars, adaRepo := person("Ada Yılmaz", "checkout-web")
	st, _ := next(ada, "identity")
	if st.Facts["name"] != "Ada Yılmaz" || st.Facts["nick"] != "ada" {
		t.Errorf("identity facts %v", st.Facts)
	}
	if err := run(adaRun, "hub", nil); !errors.Is(err, setup.ErrDone) {
		t.Errorf("a step that is not the next one ran: %v", err)
	}
	if err := run(adaRun, "identity", map[string]any{"name": "Ada Yılmaz"}); err != nil {
		t.Fatal(err)
	}
	if err := run(adaRun, "hub", map[string]any{"how": "start", "where": hubDir}); err != nil {
		t.Fatal(err)
	}
	st, _ = next(ada, "share")
	id, err := identity.Load(filepath.Join(adaVars["RAPT_HOME"], "config", "identity"))
	if err != nil {
		t.Fatal(err)
	}
	fp := id.PublicKey().Fingerprint()
	line := joinCmd(fp, hubDir)
	if st.Facts["fingerprint"] != fp || st.Facts["join"] != line {
		t.Errorf("share facts %v", st.Facts)
	}
	if err := run(adaRun, "share", nil); err != nil {
		t.Fatal(err)
	}
	st, _ = next(ada, "project")
	if st.Facts["slug"] != "checkout-web" || st.Facts["admin"] != "yes" || st.Facts["repo"] != adaRepo {
		t.Errorf("project facts %v", st.Facts)
	}
	if err := run(adaRun, "project", map[string]any{"choice": "yes", "slug": "checkout-web", "description": "The shop's checkout", "allow": "team"}); err != nil {
		t.Fatal(err)
	}
	_, d := next(ada, "")
	for k, v := range map[string]string{"nick": "ada", "admin": "yes", "join": line, "member": "yes", "project": "checkout-web", "project_state": "approved", "claude": "not installed", "repo": adaRepo} {
		if d.Facts[k] != v {
			t.Errorf("done fact %s = %q, want %q", k, d.Facts[k], v)
		}
	}
	if code, out, _ := runIn(t, adaVars["RAPT_HOME"], "", nil, "project", "list"); code != exitOK || !strings.Contains(out, "checkout-web") || strings.Contains(out, "pending") {
		t.Errorf("project list:\n%s", out)
	}

	// Bora: no git name, so the OS's; the nick ada, taken.
	bora, boraRun, boraVars, _ := person("", "core-api")
	st, _ = next(bora, "identity")
	if st.Facts["name"] != "Bora Çelik" || st.Facts["nick"] != "bora" {
		t.Errorf("identity facts %v", st.Facts)
	}
	if err := run(boraRun, "identity", map[string]any{"name": "Bora Çelik", "nick": "ada"}); err != nil {
		t.Fatal(err)
	}
	if st, _ = next(bora, "hub"); st.Facts["nick"] != "ada" {
		t.Errorf("hub facts %v", st.Facts)
	}
	if err := run(boraRun, "hub", map[string]any{"how": "join", "where": line}); !errors.Is(err, setup.ErrNickTaken) {
		t.Fatalf("joined with a taken nick: %v", err)
	}
	if _, err := openHub(bora.env); !errors.Is(err, hub.ErrNotJoined) {
		t.Fatalf("a refused join stored the hub: %v", err)
	}
	if err := bora.rename("Bora!"); err == nil || !strings.Contains(err.Error(), "invalid nick") {
		t.Errorf("rename to a bad nick: %v", err)
	}
	if err := bora.rename("bora"); err != nil {
		t.Fatal(err)
	}
	if err := run(boraRun, "hub", map[string]any{"how": "join", "where": line}); err != nil {
		t.Fatal(err)
	}
	if err := bora.rename("bora2"); err == nil {
		t.Error("renamed in a hub")
	}
	if st, _ = next(bora, "fingerprint"); st.Facts["who"] != "you" || st.Facts["team"] != "team" {
		t.Errorf("fingerprint facts %v", st.Facts)
	}
	if err := run(boraRun, "fingerprint", nil); err != nil {
		t.Fatal(err)
	}
	if _, d = next(bora, ""); d.Facts["member"] != "waiting" || d.Facts["nick"] != "bora" {
		t.Errorf("done facts %v", d.Facts)
	}
	if code, out, _ := runIn(t, boraVars["RAPT_HOME"], "", nil, "hub", "status"); code != exitOK || !strings.Contains(out, "You are bora,") {
		t.Errorf("hub status:\n%s", out)
	}

	// Ada's done screen lists Bora's approval as a command; outside a repo
	// there is no repo step.
	if _, d = next(ada, ""); len(d.Commands) != 1 || d.Commands[0] != "rapt team approve bora" {
		t.Errorf("Ada's commands %v", d.Commands)
	}
	carol, carolRun, _, _ := person("Carol Example", "")
	next(carol, "identity")
	if err := run(carolRun, "identity", map[string]any{"name": "Carol Example"}); err != nil {
		t.Fatal(err)
	}
	if err := run(carolRun, "hub", map[string]any{"how": "start", "where": filepath.Join(realTempDir(t), "c.git")}); err != nil { // a hub of her own
		t.Fatal(err)
	}
	if err := run(carolRun, "share", nil); err != nil {
		t.Fatal(err)
	}
	if _, d = next(carol, ""); d.Facts["repo"] != "" || d.Facts["project"] != "" {
		t.Errorf("outside a repo: %v", d.Facts)
	}
}

// TestSetupTermConnect: with Claude Code on PATH, connecting is the first
// step; not now skips it for this run, and the done screen says so.
func TestSetupTermConnect(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the fake claude is a shell script")
	}
	bin := realTempDir(t)
	if err := os.WriteFile(filepath.Join(bin, "claude"), []byte("#!/bin/sh\nexit 0\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+"/usr/bin:/bin")
	home := realTempDir(t)
	writeRepo(t, home, map[string]string{".gitconfig": "[user]\n\tname = Ada\n"})
	vars := map[string]string{"HOME": home, "RAPT_HOME": filepath.Join(home, "rapt")}
	s := &setupSteps{env: Env{Getenv: func(k string) string { return vars[k] }, Getwd: func() (string, error) { return home, nil },
		Environ: func() []string { return []string{"PATH=" + os.Getenv("PATH"), "HOME=" + home} }}, term: true, since: time.Now()}
	u := &setup.Setup{Next: s.Next, Lock: s.lock}
	st, _, err := s.Next(context.Background(), true)
	if err != nil || st == nil || st.Name != "connect" {
		t.Fatalf("first step %v, %v", st, err)
	}
	if _, err := u.Run(context.Background(), true, "connect", map[string]any{"choice": "no"}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(home, ".claude", "settings.json")); err == nil {
		t.Error("not now connected rapt")
	}
	if st, _, _ = s.Next(context.Background(), true); st == nil || st.Name != "identity" {
		t.Fatalf("after not now: %v", st)
	}
}
