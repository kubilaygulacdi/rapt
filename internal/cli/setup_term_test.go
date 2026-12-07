package cli

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/kubilaygulacdi/rapt/internal/hub"
	"github.com/kubilaygulacdi/rapt/internal/identity"
	"github.com/kubilaygulacdi/rapt/internal/setup"
	"github.com/kubilaygulacdi/rapt/internal/tui/wizard"
)

// TestSetupTerm walks the steps as 'rapt setup' runs them in a terminal
// (term): no Claude Code on PATH skips connecting; the name starts empty,
// even with a git name and an OS one; Ada starts the hub, sees the join line, and
// registers her repo, which, hers as the admin, is approved at once; Bora
// joins with a nick that is Ada's, is refused with nothing stored, takes
// another and joins, then registers his repo in the same run, which waits
// for Ada to approve him first; outside a repo there is no repo step.
func TestSetupTerm(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX paths")
	}
	oldTemp := tempDirs
	tempDirs = func() []string { return nil }
	t.Cleanup(func() { tempDirs = oldTemp })
	t.Setenv("PATH", "/usr/bin:/bin") // no claude
	hubDir := filepath.Join(realTempDir(t), "team.git")
	ctx := context.Background()

	in := func(home, repo string) (*setupSteps, *setup.Setup, map[string]string, string) {
		wd := home
		switch {
		case repo == "~": // the home folder is a git repo
			gitDo(t, home, "init", "-q", "-b", "main", home)
		case repo != "":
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
		s := &setupSteps{env: env}
		return s, termSetup(s), vars, wd
	}
	person := func(gitName, repo string) (*setupSteps, *setup.Setup, map[string]string, string) {
		home := realTempDir(t)
		if gitName != "" {
			writeRepo(t, home, map[string]string{".gitconfig": "[user]\n\tname = " + gitName + "\n"})
		}
		return in(home, repo)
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
		_, err := u.Run(ctx, setup.Args{}, step, in)
		return err
	}

	var adminFP string
	// joiner joins the hub with nick, as rapt setup does, and returns why
	// not.
	joiner := func(nick string) error {
		t.Helper()
		s, u, _, _ := person("", "")
		next(s, "identity")
		if err := run(u, "identity", map[string]any{"name": "Someone", "nick": nick}); err != nil {
			t.Fatal(err)
		}
		return run(u, "hub", map[string]any{"how": "join", "where": joinCmd(adminFP, hubDir)})
	}

	// Ada: a git name, not prefilled; the nick from the name she types.
	ada, adaRun, adaVars, adaRepo := person("Ada Yılmaz", "checkout-web")
	st, _ := next(ada, "identity")
	if st.Facts["name"] != "" || st.Facts["nick"] != "" {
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
	line, adminFP := joinCmd(fp, hubDir), fp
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

	// Bora: the nick ada, taken.
	bora, boraRun, boraVars, _ := person("", "core-api")
	next(bora, "identity")
	if err := run(boraRun, "identity", map[string]any{"name": "Bora Çelik", "nick": "ada"}); err != nil {
		t.Fatal(err)
	}
	if st, _ = next(bora, "hub"); st.Facts["nick"] != "ada" {
		t.Errorf("hub facts %v", st.Facts)
	}
	if err := bora.rename("bora"); err == nil {
		t.Error("renamed with no join refused for a taken nick")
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
	// Waiting for Ada, he registers his repo all the same, in this run.
	if st, _ = next(bora, "project"); st.Facts["slug"] != "core-api" || st.Facts["waiting"] != "yes" || st.Facts["admin"] != "" {
		t.Errorf("Bora's project facts %v", st.Facts)
	}
	if out, err := boraRun.Run(ctx, setup.Args{}, "project", map[string]any{"choice": "yes", "slug": "core-api", "allow": "team"}); err != nil || out != "rapt: registered core-api; an admin approves you first, then it." {
		t.Fatalf("Bora registers while waiting: %q, %v", out, err)
	}
	if _, d = next(bora, ""); d.Facts["member"] != "waiting" || d.Facts["nick"] != "bora" || d.Facts["project"] != "core-api" || d.Facts["project_state"] != "waiting with you" {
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

	// A nick is taken only by someone who holds it: not by junk on the
	// hub, nor by a pending card of someone else's (design §4.2).
	g, err := openHub(ada.env)
	if err != nil {
		t.Fatal(err)
	}
	if err := g.Add(ctx, map[string][]byte{"people/dan/v1.json": []byte("junk")}, "junk"); err != nil {
		t.Fatal(err)
	}
	if err := joiner("dan"); err != nil {
		t.Errorf("junk blocked the nick dan: %v", err)
	}
	cem := realTempDir(t)
	if code, o, e := runIn(t, cem, "", nil, "register", "user", "--handle", "cem", "--name", "Cem"); code != exitOK {
		t.Fatalf("register: %s %s", o, e)
	}
	if code, o, e := runIn(t, cem, "", nil, "hub", "join", "--admin-fingerprint", fp, hubDir); code != exitOK {
		t.Fatalf("join: %s %s", o, e)
	}
	if err := joiner("cem"); err != nil {
		t.Errorf("a pending card blocked the nick cem: %v", err)
	}
	// Bora, approved, holds bora.
	boraID, err := identity.Load(filepath.Join(boraVars["RAPT_HOME"], "config", "identity"))
	if err != nil {
		t.Fatal(err)
	}
	if code, o, e := runIn(t, adaVars["RAPT_HOME"], "", nil, "team", "approve", "--fingerprint", boraID.PublicKey().Fingerprint(), "bora"); code != exitOK {
		t.Fatalf("approve: %s %s", o, e)
	}
	if err := joiner("bora"); !errors.Is(err, setup.ErrNickTaken) {
		t.Errorf("joined as bora, a member's nick: %v", err)
	}
	// Bora approved, his project waits for Ada next; he does nothing more.
	if _, d = next(ada, ""); !slices.Contains(d.Commands, "rapt project approve core-api") || slices.Contains(d.Commands, "rapt team approve bora") {
		t.Errorf("Ada's commands once Bora is approved: %v", d.Commands)
	}
	if _, d = next(bora, ""); d.Facts["member"] != "yes" || d.Facts["project_state"] != "waiting" {
		t.Errorf("Bora's done facts once approved: %v", d.Facts)
	}

	// Bora claims the slug shared first; Ada registering a repo named
	// shared gets it proposed, not approved over his claim.
	_, _, _, boraShared := in(boraVars["HOME"], "shared")
	if code, o, e := runIn(t, boraVars["RAPT_HOME"], boraShared, nil, "register", "project", "--description", "Bora's"); code != exitOK {
		t.Fatalf("register: %s %s", o, e)
	}
	adaShared, adaSharedRun, _, _ := in(adaVars["HOME"], "shared")
	if st, _ = next(adaShared, "project"); st.Facts["admin"] != "yes" {
		t.Fatalf("facts %v", st.Facts)
	}
	if err := run(adaSharedRun, "project", map[string]any{"choice": "yes", "slug": "shared", "description": "Ada's", "allow": "team"}); err != nil {
		t.Fatal(err)
	}
	if _, d = next(adaShared, ""); d.Facts["project_state"] != "waiting for you" {
		t.Errorf("Ada's claim over Bora's: %v", d.Facts)
	}
	if f, err := openFlow(ctx, ada.env); err != nil {
		t.Fatal(err)
	} else if p, _ := f.Reg.Project("shared"); p.Current != nil {
		t.Errorf("shared was approved: v%d by %s", p.Current.N, p.Current.Author)
	}

	// A home folder that is a git repo is no repo to offer.
	hal, halRun, _, _ := person("Hal Example", "~")
	next(hal, "identity")
	if err := run(halRun, "identity", map[string]any{"name": "Hal Example"}); err != nil {
		t.Fatal(err)
	}
	if err := run(halRun, "hub", map[string]any{"how": "start", "where": filepath.Join(realTempDir(t), "h.git")}); err != nil {
		t.Fatal(err)
	}
	if err := run(halRun, "share", nil); err != nil {
		t.Fatal(err)
	}
	if _, d = next(hal, ""); d.Facts["repo"] != "" || d.Facts["repo_home"] != "yes" {
		t.Errorf("a home repo: %v", d.Facts)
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
// step; not now skips it for this run. Run from the home folder, as after
// install.sh, with rapt in ~/.local/bin, Connect works, and its rules keep
// the agent off that binary. With rapt there already and only more to add,
// the step is an update.
func TestSetupTermConnect(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the fake claude is a shell script")
	}
	bin := realTempDir(t)
	for name, script := range map[string]string{
		"claude": `case "$2" in
add) printf '{"mcpServers":{"rapt":{"type":"stdio","command":"%s","args":["mcp"]}}}' "$7" > "$HOME/.claude.json" ;;
esac`,
		"bwrap": "exit 0", "socat": "",
	} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\n"+script+"\n"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+"/usr/bin:/bin")
	home := realTempDir(t)
	writeRepo(t, home, map[string]string{".gitconfig": "[user]\n\tname = Ada\n", ".local/bin/rapt": ""})
	exe := filepath.Join(home, ".local", "bin", "rapt")
	oldExe, oldTemp := executable, tempDirs
	executable, tempDirs = func() (string, error) { return exe, nil }, func() []string { return nil }
	t.Cleanup(func() { executable, tempDirs = oldExe, oldTemp })
	vars := map[string]string{"HOME": home, "RAPT_HOME": filepath.Join(home, "rapt")}
	steps := func() (*setupSteps, *setup.Setup) {
		s := &setupSteps{env: Env{Getenv: func(k string) string { return vars[k] }, Getwd: func() (string, error) { return home, nil },
			Environ: func() []string { return []string{"PATH=" + os.Getenv("PATH"), "HOME=" + home} }}}
		return s, termSetup(s)
	}
	s, u := steps()
	st, _, err := s.Next(context.Background(), true)
	if err != nil || st == nil || st.Name != "connect" || st.Facts["update"] != "" {
		t.Fatalf("first step %v, %v", st, err)
	}
	if _, err := u.Run(context.Background(), setup.Args{}, "connect", map[string]any{"choice": "no"}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(home, ".claude", "settings.json")); err == nil {
		t.Error("not now connected rapt")
	}
	if st, _, _ = s.Next(context.Background(), true); st == nil || st.Name != "identity" {
		t.Fatalf("after not now: %v", st)
	}

	// Another run: Connect, from home.
	s, u = steps()
	if _, err := u.Run(context.Background(), setup.Args{}, "connect", map[string]any{"choice": "yes"}); err != nil {
		t.Fatalf("connect from home with rapt in ~/.local/bin: %v", err)
	}
	b, _ := os.ReadFile(filepath.Join(home, ".claude", "settings.json"))
	if !strings.Contains(string(b), "Edit(/"+exe+")") || strings.Contains(string(b), `"sandbox"`) {
		t.Errorf("no rule keeps the agent off %s, or Connect turned the sandbox on for every session:\n%s", exe, b)
	}
	if st, _, _ = s.Next(context.Background(), true); st == nil || st.Name != "identity" {
		t.Fatalf("after connecting: %v", st)
	}

	// rapt is in Claude Code, but this rapt has more to add (here, its
	// skill): the step is an update, saying what changes.
	skill := filepath.Join(home, ".claude", "skills", "rapt", "SKILL.md")
	if err := os.Remove(skill); err != nil {
		t.Fatal(err)
	}
	s, u = steps()
	if st, _, err = s.Next(context.Background(), true); err != nil || st == nil || st.Name != "connect" || st.Facts["update"] != "yes" || st.Facts["changes"] != "its /rapt skill" {
		t.Fatalf("an update: %+v, %v", st, err)
	}
	if out, err := u.Run(context.Background(), setup.Args{}, "connect", map[string]any{"choice": "no"}); err != nil || out != "rapt in Claude Code is not updated; 'rapt setup' updates it later." {
		t.Errorf("an update, not now: %q, %v", out, err)
	}
	s, u = steps()
	if out, err := u.Run(context.Background(), setup.Args{}, "connect", map[string]any{"choice": "yes"}); err != nil || out != "rapt: updated in Claude Code, for every session on this machine." {
		t.Errorf("an update: %q, %v", out, err)
	}
	if _, err := os.Stat(skill); err != nil {
		t.Errorf("the update wrote no skill: %v", err)
	}
	if st, _, _ = s.Next(context.Background(), true); st == nil || st.Name != "identity" {
		t.Fatalf("after updating: %v", st)
	}

	// An earlier rapt turned the sandbox on for every session: the next
	// run is an update that takes rapt's sandbox values out, the person's
	// own value stays, and one line says so.
	settings, record := filepath.Join(home, ".claude", "settings.json"), filepath.Join(home, "rapt", "config", "claude-integration.json")
	b, _ = os.ReadFile(settings)
	b = bytes.Replace(b, []byte("{\n"), []byte(`{"sandbox": {"enabled": true, "allowUnsandboxedCommands": false, "autoAllowBashIfSandboxed": true},`+"\n"), 1)
	writeTestFile(t, settings, string(b))
	rec, _ := os.ReadFile(record)
	writeTestFile(t, record, string(bytes.Replace(rec, []byte(`"lists":`), []byte(`"set":["sandbox.enabled","sandbox.allowUnsandboxedCommands"],"lists":`), 1)))
	s, u = steps()
	if st, _, err = s.Next(context.Background(), true); err != nil || st == nil || st.Name != "connect" || st.Facts["update"] != "yes" ||
		st.Facts["notice"] != "rapt no longer turns on Claude Code's sandbox for every session; it is on in rapt's panes only" {
		t.Fatalf("an update of an earlier rapt's sandbox: %+v, %v", st, err)
	}
	if out, err := u.Run(context.Background(), setup.Args{}, "connect", map[string]any{"choice": "yes"}); err != nil ||
		out != "rapt: updated in Claude Code; rapt no longer turns on Claude Code's sandbox for every session; it is on in rapt's panes only." {
		t.Errorf("that update: %q, %v", out, err)
	}
	b, _ = os.ReadFile(settings)
	if !strings.Contains(string(b), "\"sandbox\": {\n    \"autoAllowBashIfSandboxed\": true\n  },") || strings.Contains(string(b), "enabled") || strings.Contains(string(b), "allowUnsandboxedCommands") {
		t.Errorf("after the update the settings are:\n%s", b)
	}
	if st, _, _ = s.Next(context.Background(), true); st == nil || st.Name != "identity" {
		t.Fatalf("after that update: %v", st)
	}
}

// termPerson is someone with a git name, running rapt setup in a terminal
// in a new repo named repo, "" for their home folder.
func termPerson(t *testing.T, gitName, repo string) (*setupSteps, map[string]string, string) {
	t.Helper()
	home := realTempDir(t)
	writeRepo(t, home, map[string]string{".gitconfig": "[user]\n\tname = " + gitName + "\n"})
	wd := home
	if repo != "" {
		wd = filepath.Join(realTempDir(t), repo)
		gitDo(t, filepath.Dir(wd), "init", "-q", "-b", "main", wd)
		gitDo(t, wd, "commit", "-q", "--allow-empty", "-m", "start")
	}
	vars := map[string]string{"HOME": home, "RAPT_HOME": filepath.Join(home, "rapt")}
	return &setupSteps{env: Env{
		Getenv:  func(k string) string { return vars[k] },
		Environ: func() []string { return []string{"PATH=" + os.Getenv("PATH"), "HOME=" + home, "GIT_CONFIG_NOSYSTEM=1"} },
		Getwd:   func() (string, error) { return wd, nil },
	}}, vars, wd
}

// TestSetupManage: the management screen's status and actions against a
// real hub: Ada, its admin, adds a repo, which is approved at once, sees
// Bora join and approves him, and his project and new name; Bora's own
// repo and name wait for her. Cem, waiting for her, adds his repo all the
// same: she approves him, then it.
func TestSetupManage(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX paths")
	}
	oldTemp := tempDirs
	tempDirs = func() []string { return nil }
	t.Cleanup(func() { tempDirs = oldTemp })
	t.Setenv("PATH", "/usr/bin:/bin")
	ctx := context.Background()
	hubDir := filepath.Join(realTempDir(t), "team.git")
	status := func(s *setupSteps) wizard.Status {
		t.Helper()
		st, err := s.status(ctx)
		if err != nil {
			t.Fatalf("status: %v", err)
		}
		return st
	}
	act := func(s *setupSteps, a wizard.Action, want string) string {
		t.Helper()
		out, err := s.act(ctx, a)
		if err != nil || !strings.Contains(out, want) {
			t.Fatalf("act %+v: %q, %v; want %q", a, out, err, want)
		}
		// The approve commands' notices, without what the screen showed.
		for _, no := range []string{"card versions of", "--fingerprint matches", "\nApproved ", "SHA256:"} {
			if strings.Contains(out, no) {
				t.Errorf("act %+v says %q:\n%s", a, no, out)
			}
		}
		return out
	}

	ada, adaVars, adaRepo := termPerson(t, "Ada Yılmaz", "checkout-web")
	for _, c := range []struct {
		step string
		in   map[string]any
	}{{"identity", map[string]any{"name": "Ada Yılmaz"}}, {"hub", map[string]any{"how": "start", "where": hubDir}}, {"share", nil}} {
		if _, err := (termSetup(ada)).Run(ctx, setup.Args{}, c.step, c.in); err != nil {
			t.Fatal(err)
		}
	}
	st := status(ada)
	if !st.Admin || st.Join == "" || st.Here != adaRepo || len(st.Repos) != 0 || st.Claude != "not installed" || st.Nick != "ada" {
		t.Errorf("Ada's status %+v", st)
	}
	for _, dir := range []string{"checkout-web", realTempDir(t)} {
		if _, err := ada.act(ctx, wizard.Action{Kind: "repo", Dir: dir}); err == nil {
			t.Errorf("added %q", dir)
		}
	}
	act(ada, wizard.Action{Kind: "repo", Dir: adaRepo, Description: "The shop's checkout"}, "registered and approved checkout-web")
	if st = status(ada); st.Here != "" || len(st.Repos) != 1 || st.Repos[0] != (wizard.Repo{Slug: "checkout-web", Path: adaRepo, State: "approved"}) {
		t.Errorf("Ada's repos %+v, here %q", st.Repos, st.Here)
	}

	// Bora joins; Ada sees him waiting and approves him with his
	// fingerprint.
	bora, boraVars, boraRepo := termPerson(t, "Bora Çelik", "core-api")
	if code, o, e := runIn(t, boraVars["RAPT_HOME"], "", nil, "register", "user", "--handle", "bora", "--name", "Bora Çelik"); code != exitOK {
		t.Fatal(o, e)
	}
	if code, o, e := runIn(t, boraVars["RAPT_HOME"], "", nil, "hub", "join", "--admin-fingerprint", st.Fingerprint, hubDir); code != exitOK {
		t.Fatal(o, e)
	}
	if bst := status(bora); !bst.Waiting || bst.Admin || bst.Join != "" {
		t.Errorf("Bora's status %+v", bst)
	}
	st = status(ada)
	if len(st.People) != 1 || st.People[0].Handle != "bora" || st.People[0].Own || st.People[0].Replaces || st.People[0].Version != 1 {
		t.Fatalf("waiting people %+v", st.People)
	}
	if _, err := ada.act(ctx, wizard.Action{Kind: "person", Handle: "bora", Fingerprint: st.Fingerprint, Version: 1}); err == nil {
		t.Error("approved bora with Ada's fingerprint")
	}
	act(ada, wizard.Action{Kind: "person", Handle: "bora", Fingerprint: st.People[0].Fingerprint, Version: 1}, "approved bora")

	// Bora's repo waits for Ada, who approves it.
	act(bora, wizard.Action{Kind: "repo", Dir: boraRepo, Allow: "ada"}, "registered core-api; an admin approves it next")
	if bst := status(bora); bst.Waiting || len(bst.Repos) != 1 || bst.Repos[0].State != "waiting for an admin" {
		t.Errorf("Bora's status %+v", bst)
	}
	st = status(ada)
	if len(st.Projects) != 1 || st.Projects[0].Slug != "core-api" || st.Projects[0].Author != "bora" || st.Projects[0].Allow != "ada" || st.Projects[0].Own {
		t.Fatalf("waiting projects %+v", st.Projects)
	}
	if out := act(ada, wizard.Action{Kind: "project", Slug: "core-api", Fingerprint: st.Projects[0].Fingerprint, Version: st.Projects[0].Version}, "approved the project core-api"); out != "rapt: approved the project core-api.\nNo card was in use before: each is a first claim." {
		t.Errorf("approving core-api says %q", out)
	}
	if bst := status(bora); bst.Repos[0].State != "approved" {
		t.Errorf("Bora's repos %+v", bst.Repos)
	}

	// Cem joins and, waiting for Ada, adds his repo on the management
	// screen: Ada sees it after him; approving it first is refused, and
	// says to approve him first. Approved, he does nothing more.
	cem, cemVars, cemRepo := termPerson(t, "Cem Kaya", "billing")
	if code, o, e := runIn(t, cemVars["RAPT_HOME"], "", nil, "register", "user", "--handle", "cem", "--name", "Cem Kaya"); code != exitOK {
		t.Fatal(o, e)
	}
	if code, o, e := runIn(t, cemVars["RAPT_HOME"], "", nil, "hub", "join", "--admin-fingerprint", st.Fingerprint, hubDir); code != exitOK {
		t.Fatal(o, e)
	}
	if cst := status(cem); !cst.Waiting || cst.Here != cemRepo {
		t.Errorf("Cem's status %+v", cst)
	}
	act(cem, wizard.Action{Kind: "repo", Dir: cemRepo}, "rapt: registered billing; an admin approves you first, then it.")
	if cst := status(cem); !cst.Waiting || len(cst.Repos) != 1 || cst.Repos[0].State != "waiting for an admin" || cst.Here != "" {
		t.Errorf("Cem's status %+v", cst)
	}
	st = status(ada)
	if len(st.People) != 1 || st.People[0].Handle != "cem" || len(st.Projects) != 1 || !st.Projects[0].AuthorWaits || st.Projects[0].Slug != "billing" || st.Projects[0].Author != "cem" {
		t.Fatalf("Ada's approvals: people %+v, projects %+v", st.People, st.Projects)
	}
	claim := st.Projects[0]
	if _, err := ada.act(ctx, wizard.Action{Kind: "project", Slug: "billing", Fingerprint: claim.Fingerprint, Version: claim.Version}); err == nil || !strings.Contains(err.Error(), "approve cem first") {
		t.Errorf("approving billing before cem: %v", err)
	}
	act(ada, wizard.Action{Kind: "person", Handle: "cem", Fingerprint: st.People[0].Fingerprint, Version: 1}, "approved cem")
	st = status(ada)
	if len(st.Projects) != 1 || st.Projects[0].AuthorWaits || st.Projects[0].Slug != "billing" || st.Projects[0].Version != claim.Version {
		t.Fatalf("Ada's approvals once cem is: %+v", st.Projects)
	}
	act(ada, wizard.Action{Kind: "project", Slug: "billing", Fingerprint: st.Projects[0].Fingerprint, Version: st.Projects[0].Version}, "approved the project billing")
	if cst := status(cem); cst.Waiting || cst.Repos[0].State != "approved" {
		t.Errorf("Cem's status once approved %+v", cst)
	}

	// Names: with the hub out of reach, nothing changes, here either.
	away := hubDir + ".away"
	if err := os.Rename(hubDir, away); err != nil {
		t.Fatal(err)
	}
	if _, err := bora.act(ctx, wizard.Action{Kind: "name", Name: "Bora X"}); err == nil {
		t.Error("a name changed with no hub")
	}
	if id, err := identity.Load(filepath.Join(boraVars["RAPT_HOME"], "config", "identity")); err != nil || id.Name != "Bora Çelik" {
		t.Errorf("with no hub, Bora's identity says %q (%v)", id.Name, err)
	}
	if err := os.Rename(away, hubDir); err != nil {
		t.Fatal(err)
	}
	// Bora's waits for Ada; hers is approved at once.
	act(bora, wizard.Action{Kind: "name", Name: "Bora Ç."}, "an admin approves it before teammates see it")
	if bst := status(bora); bst.Name != "Bora Çelik" || bst.NameWaiting != "Bora Ç." {
		t.Errorf("Bora's name %q, waiting %q", bst.Name, bst.NameWaiting)
	}
	st = status(ada)
	if len(st.People) != 1 || st.People[0].Name != "Bora Ç." || st.People[0].Version != 2 {
		t.Fatalf("waiting people %+v", st.People)
	}
	act(ada, wizard.Action{Kind: "person", Handle: "bora", Fingerprint: st.People[0].Fingerprint, Version: 2}, "approved bora")
	if bst := status(bora); bst.Name != "Bora Ç." || bst.NameWaiting != "" {
		t.Errorf("Bora's name after approval %q, waiting %q", bst.Name, bst.NameWaiting)
	}
	act(ada, wizard.Action{Kind: "name", Name: "Ada Byron"}, "your name is Ada Byron now.")
	if code, out, _ := runIn(t, adaVars["RAPT_HOME"], "", nil, "team", "list"); code != exitOK || !strings.Contains(out, `"Ada Byron"  approved v2`) || !strings.Contains(out, `"Bora Ç."`) {
		t.Errorf("team list:\n%s", out)
	}
	if st = status(ada); len(st.People) != 0 || len(st.Projects) != 0 || st.Name != "Ada Byron" {
		t.Errorf("Ada's status after %+v", st)
	}
}

// termSetup is 'rapt setup”s steps of s, as runWizard runs them.
func termSetup(s *setupSteps) *setup.Setup {
	return &setup.Setup{Next: func(ctx context.Context, _ setup.Args) (*setup.Step, setup.Done, error) { return s.Next(ctx, true) }, Lock: s.lock}
}
