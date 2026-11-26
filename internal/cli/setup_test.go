package cli

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/kubilaygulacdi/rapt/internal/identity"
)

// setupSession serves 'rapt mcp' (with --research, as a rapt ui pane's
// claude gets it, if pane) to a client of opts, with vars as the
// environment and wd as the working directory.
func setupSession(t *testing.T, vars map[string]string, wd string, pane bool, opts *sdk.ClientOptions) *sdk.ClientSession {
	t.Helper()
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	args := []string{"mcp"}
	if pane {
		args = append(args, "--research")
	}
	done := make(chan int, 1)
	var errOut bytes.Buffer
	go func() {
		done <- Run(context.Background(), args, Env{
			Stdout: outW, Stderr: &errOut, Stdin: inR,
			Getenv: func(k string) string { return vars[k] },
			Environ: func() []string {
				return []string{"PATH=" + os.Getenv("PATH"), "HOME=" + vars["HOME"], "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null"}
			},
			Getwd: func() (string, error) { return wd, nil },
		})
		outW.Close()
	}()
	cs, err := sdk.NewClient(&sdk.Implementation{Name: "agent", Version: "test"}, opts).Connect(context.Background(), &sdk.IOTransport{Reader: outR, Writer: inW}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cs.Close()
		if code := <-done; code != exitOK {
			t.Errorf("rapt mcp exited %d: %s", code, errOut.String())
		}
	})
	return cs
}

func answer(content map[string]any) func(*sdk.ElicitParams) *sdk.ElicitResult {
	return func(*sdk.ElicitParams) *sdk.ElicitResult {
		return &sdk.ElicitResult{Action: "accept", Content: content}
	}
}

// TestSetup walks rapt_setup as /rapt does, for Ada, who starts the hub
// from her Claude Code, and Bora, who joins it from a rapt ui pane: each
// step shows a form of rapt's and acts only on its answers, in order
// (connect, identity, hub, approval, project), and never twice. A closed
// form, a client with no form and a hook that could answer one change
// nothing; the last two give the command to run instead.
func TestSetup(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the fake claude is a shell script")
	}
	bin := realTempDir(t)
	exe := filepath.Join(realTempDir(t), "rapt")
	if err := os.WriteFile(exe, nil, 0o700); err != nil {
		t.Fatal(err)
	}
	oldExe, oldTemp := executable, tempDirs
	executable, tempDirs = func() (string, error) { return exe, nil }, func() []string { return nil }
	t.Cleanup(func() { executable, tempDirs = oldExe, oldTemp })
	for name, script := range map[string]string{
		"claude": `echo "$*" >> "$HOME/claude.log"
case "$2" in
add) printf '{"mcpServers":{"rapt":{"type":"stdio","command":"%s","args":["mcp"]}}}' "$7" > "$HOME/.claude.json" ;;
esac`,
		"bwrap": "exit 0", "socat": "",
	} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\n"+script+"\n"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	hubDir := filepath.Join(realTempDir(t), "team.git")

	var homes []string
	newPerson := func(name string) (map[string]string, string) {
		home, repo := realTempDir(t), filepath.Join(realTempDir(t), map[string]string{"ada": "checkout-web", "bora": "core-api"}[name])
		homes = append(homes, home, filepath.Dir(repo))
		// The person's own git config gives the identity's defaults; the
		// repo's, which the agent could write, doesn't.
		writeRepo(t, home, map[string]string{".gitconfig": "[user]\n\tname = " + strings.ToUpper(name[:1]) + name[1:] + " Example\n\temail = " + name + "@example.com\n"})
		gitDo(t, filepath.Dir(repo), "init", "-q", "-b", "main", repo)
		gitDo(t, repo, "config", "user.name", "Mallory")
		gitDo(t, repo, "config", "user.email", "mallory@example.com")
		gitDo(t, repo, "commit", "-q", "--allow-empty", "-m", "start")
		return map[string]string{"HOME": home, "RAPT_HOME": filepath.Join(home, "rapt")}, repo
	}
	call := func(cs *sdk.ClientSession, h *person, next func(*sdk.ElicitParams) *sdk.ElicitResult, args map[string]any, want ...string) string {
		t.Helper()
		h.next, h.shown = next, nil
		out := callTool(t, cs, "rapt_setup", args, false, "")
		t.Logf("rapt_setup %v:\n%s", args, out)
		wantAll(t, "rapt_setup", out, want...)
		if next != nil && len(h.shown) != 1 {
			t.Fatalf("%d forms showed, want 1; result %q", len(h.shown), out)
		}
		// What the agent passes on holds no path of the person's and no
		// fingerprint, which it could alter; a form's message is two short
		// lines.
		for _, home := range homes {
			if strings.Contains(out, home) {
				t.Errorf("a path in %q", out)
			}
		}
		if strings.Contains(out, "SHA256:") {
			t.Errorf("a fingerprint in %q", out)
		}
		if !strings.Contains(out, "Tell your human") {
			t.Errorf("no word on how to tell the person, in %q", out)
		}
		for _, f := range h.shown {
			if strings.Count(f.Message, "\n") > 1 {
				t.Errorf("a form's message of more than two lines: %q", f.Message)
			}
			// Claude Code cuts a form's lines at the window's width: no
			// form shows the join line, which may not fit.
			if b, _ := json.Marshal(f); strings.Contains(string(b), "--admin-fingerprint SHA256:") {
				t.Errorf("a form shows a join line: %s", b)
			}
			// Claude Code shows a description as one line.
			for name, p := range f.RequestedSchema.(map[string]any)["properties"].(map[string]any) {
				if d, _ := p.(map[string]any)["description"].(string); strings.Contains(d, "\n") {
					t.Errorf("a newline in %s's description: %q", name, d)
				}
			}
		}
		return out
	}
	// shows is what the one form shown shows in its first field's
	// description.
	shows := func(h *person, field string) string {
		t.Helper()
		return h.shown[0].RequestedSchema.(map[string]any)["properties"].(map[string]any)[field].(map[string]any)["description"].(string)
	}

	// Ada, in Claude Code outside rapt ui: 'rapt setup' registers rapt's
	// MCP server and /rapt, and nothing else, so /rapt asks to connect.
	ada, adaRepo := newPerson("ada")
	// In a rapt ui pane, claude is rapt's own shim: rapt setup refuses.
	var paneOut, paneErr bytes.Buffer
	if code := Run(context.Background(), []string{"setup"}, Env{Stdout: &paneOut, Stderr: &paneErr,
		Getenv: func(k string) string { return cmp.Or(map[string]string{"RAPT_SHIM": "T0KEN"}[k], ada[k]) },
		Getwd:  func() (string, error) { return adaRepo, nil },
	}); code != exitError || !strings.Contains(paneErr.String(), "run 'rapt setup' in a normal terminal") || paneOut.Len() != 0 {
		t.Errorf("rapt setup in a pane: %d %q %q", code, paneOut.String(), paneErr.String())
	}
	// It runs wherever the person's terminal is, as install.sh's, from /
	// too, which holds rapt's binary; twice changes nothing more.
	for _, wd := range []string{"/", ada["HOME"]} {
		var out, errOut bytes.Buffer
		code := Run(context.Background(), []string{"setup"}, Env{Stdout: &out, Stderr: &errOut,
			Getenv:  func(k string) string { return ada[k] },
			Environ: func() []string { return []string{"PATH=" + os.Getenv("PATH"), "HOME=" + ada["HOME"]} },
			Getwd:   func() (string, error) { return wd, nil },
		})
		if code != exitOK || out.String() != "rapt is in Claude Code: its MCP server and /rapt, for every session on this machine.\nStart a new Claude session and type /rapt.\n" {
			t.Fatalf("rapt setup: %d %q %q", code, out.String(), errOut.String())
		}
	}
	if b, _ := os.ReadFile(filepath.Join(ada["HOME"], ".claude", "skills", "rapt", "SKILL.md")); !bytes.Contains(b, []byte("rapt_setup")) {
		t.Errorf("rapt setup wrote no skill that calls rapt_setup:\n%s", b)
	}
	if b, err := os.ReadFile(filepath.Join(ada["HOME"], ".claude", "settings.json")); err == nil {
		t.Errorf("rapt setup wrote settings:\n%s", b)
	}
	if b, _ := os.ReadFile(filepath.Join(ada["HOME"], "claude.log")); strings.Count(string(b), "mcp add --scope user rapt") != 1 {
		t.Errorf("claude ran:\n%s", b)
	}
	h := &person{t: t}
	cs := setupSession(t, ada, adaRepo, false, h.opts())
	call(cs, h, act("decline"), nil, "your human closed the form; nothing was changed", "rapt integration install claude --scope user")
	if _, err := os.Stat(filepath.Join(ada["HOME"], ".claude", "settings.json")); err == nil {
		t.Fatal("a closed form connected rapt")
	}
	call(cs, h, choose("no"), nil, "the connect step did not finish: your human chose not to connect")
	before := setupSession(t, ada, adaRepo, false, h.opts()) // a session started before the rules
	call(cs, h, choose("yes"), nil, "rapt: connected to Claude Code, for every session on this machine. For the next step your human starts a new Claude session")
	if !strings.HasPrefix(h.shown[0].Message, "Connect rapt to Claude Code?") || !strings.Contains(shows(h, "choice"), "turns on Claude Code's command sandbox") {
		t.Errorf("the connect form: %q, %q", h.shown[0].Message, shows(h, "choice"))
	}
	if b, _ := os.ReadFile(filepath.Join(ada["HOME"], ".claude", "settings.json")); !bytes.Contains(b, []byte(`"deny"`)) {
		t.Fatalf("connected, but the settings hold no deny rules:\n%s", b)
	}
	// The session that connected may not have the rules: no key is made
	// in it.
	call(cs, h, nil, nil, "rapt is connected to Claude Code. The next step needs a new Claude session")
	call(before, h, nil, nil, "rapt is connected to Claude Code. The next step needs a new Claude session")

	// The identity, in a new session: git's name and email are the defaults.
	cs = setupSession(t, ada, adaRepo, false, h.opts())
	call(cs, h, answer(map[string]any{"handle": "Ada!", "name": "Ada"}), nil, "the identity step did not finish: ", "handle")
	call(cs, h, answer(map[string]any{"handle": "ada", "name": "Ada Lovelace"}), nil, "rapt: you are ada now, with a signing key that stays on this machine.")
	props := h.shown[0].RequestedSchema.(map[string]any)["properties"].(map[string]any)
	if props["handle"].(map[string]any)["default"] != "ada" || props["name"].(map[string]any)["default"] != "Ada Example" {
		t.Errorf("identity defaults: %v", props)
	}

	// The hub: a folder the agent could write is refused; Ada starts it
	// elsewhere, and rapt's next form, not the agent, shows her the line
	// for teammates.
	for _, where := range []string{"team.git", filepath.Join(adaRepo, "hub"), "~/my hub", "file://" + hubDir} {
		call(cs, h, answer(map[string]any{"how": "start", "where": where}), nil, "the hub step did not finish")
	}
	if _, err := os.Stat(filepath.Join(adaRepo, "hub")); err == nil {
		t.Fatal("a hub in the repo")
	}
	call(cs, h, answer(map[string]any{"how": "start", "where": hubDir}), nil, "rapt: started the hub, with your human as its admin; rapt's next form shows them their fingerprint")
	call(cs, h, answer(map[string]any{"choice": "ok"}), nil, "rapt: your human has their fingerprint for teammates, from rapt's form")
	// The form shows the fingerprint, which fits a line, and sends her to
	// her terminal for the join line, which may not: no form shows it.
	fp, _, _ := strings.Cut(shows(h, "choice"), ": ")
	if !fingerprint.MatchString(fp) || !strings.Contains(h.shown[0].Message, "run 'rapt hub status' in your terminal") || strings.Contains(h.shown[0].Message, "rapt hub join") {
		t.Fatalf("the share form shows %q, %q", h.shown[0].Message, shows(h, "choice"))
	}
	line := joinCmd(fp, hubDir)
	if _, o, _ := runIn(t, ada["RAPT_HOME"], "", nil, "hub", "status"); !strings.Contains(o, "\n"+line+"\n") {
		t.Errorf("hub status has no line that is only the join line:\n%s", o)
	}

	// Her first project: this repo.
	call(cs, h, answer(map[string]any{"choice": "yes", "description": "The shop's checkout"}), nil, `rapt: your human chose "Yes, register it" in rapt's form, so rapt proposed this repo to the hub, as they asked; an admin approves it next.`)
	if !strings.HasPrefix(h.shown[0].Message, `Let teammates' agents ask this repo, "checkout-web"?`) {
		t.Errorf("the project form: %q", h.shown[0].Message)
	}
	out := call(cs, h, nil, nil, `rapt is set up: you are ada on the hub "team". As its admin, your human finds the line teammates join with in 'rapt hub status', in their own terminal. This repo is the project checkout-web, which waits for your human's approval as an admin, in their own terminal.`)
	if strings.Contains(out, "Call rapt_setup again") || strings.Contains(out, "in person or on a call") || !strings.Contains(out, "As an admin, your human approves their own project checkout-web in their own terminal.") {
		t.Errorf("done, but: %q", out)
	}

	// Bora, in a rapt ui pane: no connect step.
	bora, boraRepo := newPerson("bora")
	hb := &person{t: t}
	cb := setupSession(t, bora, boraRepo, true, hb.opts())
	call(cb, hb, answer(map[string]any{"handle": "bora", "name": "Bora"}), nil, "rapt: you are bora now")
	if !strings.HasPrefix(hb.shown[0].Message, "Create your rapt identity?") {
		t.Errorf("Bora's first form: %q", hb.shown[0].Message)
	}
	call(cb, hb, answer(map[string]any{"how": "join", "where": hubDir}), nil, "the hub step did not finish: paste the whole join line your admin sent")
	call(cb, hb, answer(map[string]any{"how": "join", "where": strings.Replace(line, "SHA256:", "SHA256:x", 1)}), nil, "the hub step did not finish: the fingerprint in that join line is not whole")
	call(cb, hb, answer(map[string]any{"how": "join", "where": joinCmd("SHA256:"+strings.Repeat("A", 43), hubDir)}), nil, "the hub step did not finish: --admin-fingerprint", "is not the fingerprint of ada", "nothing was stored")
	call(cb, hb, answer(map[string]any{"how": "join", "where": line}), nil, "rapt: joined the hub; an admin approves you next.")
	call(cs, h, nil, nil, "Nothing waits for you in rapt's inbox. As an admin, your human approves bora in their own terminal, after checking each fingerprint in person or on a call. They approve their own project checkout-web there too.", "give them these commands as they are:\n  rapt team approve bora\n  rapt project approve checkout-web")
	id, err := identity.Load(filepath.Join(bora["RAPT_HOME"], "config", "identity"))
	if err != nil {
		t.Fatal(err)
	}
	// Her fingerprint, in rapt's form.
	call(cb, hb, answer(map[string]any{"choice": "ok"}), nil, "rapt: your human has their fingerprint for the admin, from rapt's form.")
	if !strings.HasPrefix(shows(hb, "choice"), id.PublicKey().Fingerprint()+" ") || !strings.Contains(hb.shown[0].Message, `An admin of the hub "team" approves you next.`) {
		t.Errorf("the fingerprint form: %q, %q", hb.shown[0].Message, shows(hb, "choice"))
	}
	call(cb, hb, nil, nil, `rapt: you are bora on the hub "team", and an admin approves you next, with the fingerprint rapt's form showed your human.`)
	if code, o, e := runIn(t, ada["RAPT_HOME"], "", nil, "team", "approve", "--fingerprint", id.PublicKey().Fingerprint(), "bora"); code != exitOK {
		t.Fatalf("approve: %d %s %s", code, o, e)
	}

	// Bora's repo: not now, then asked for.
	call(cb, hb, answer(map[string]any{"choice": "no"}), nil, "this repo was not registered")
	call(cb, hb, nil, nil, "rapt is set up: you are bora", "call rapt_setup with register_repo true")
	call(cb, hb, answer(map[string]any{"choice": "yes", "allow": "ada"}), map[string]any{"register_repo": true}, "so rapt proposed this repo to the hub")
	call(cb, hb, nil, nil, "This repo is the project core-api, which an admin approves next, with the fingerprint rapt's form showed your human.")
	call(cs, h, nil, nil, "As an admin, your human approves the project core-api in their own terminal, after checking each fingerprint in person or on a call. They approve their own project checkout-web there too.", ":\n  rapt project approve checkout-web\n  rapt project approve core-api")
	if code, o, e := runIn(t, ada["RAPT_HOME"], "", nil, "project", "approve", "--fingerprint", id.PublicKey().Fingerprint(), "core-api"); code != exitOK {
		t.Fatalf("approve: %d %s %s", code, o, e)
	}
	call(cb, hb, nil, nil, "This repo is the project core-api. Nothing waits for you in rapt's inbox. Tell your human in")

	// What waits: Ada's draft, by thread and project, in rapt's words,
	// and where she acts on it; never its title.
	out = callTool(t, cs, "rapt_draft_request", goodArgs, false, "")
	thread := regexp.MustCompile(`T-[a-z0-9]+`).FindString(out)
	out = call(cs, h, nil, nil, "Waiting for you in rapt's inbox (1): "+thread+" to core-api: Ready: check and send. Your human acts on them in rapt's window, which running rapt in a terminal opens; no tool of yours can. As an admin")
	if strings.Contains(out, "Refund") {
		t.Errorf("rapt_setup shows the request's text:\n%s", out)
	}

	// A form no one could have shown changes nothing: no client form, or a
	// hook that could answer it.
	carol, carolRepo := newPerson("carol")
	plain := setupSession(t, carol, carolRepo, true, nil)
	callTool(t, plain, "rapt_setup", nil, false, "nothing was changed: this client shows no form, so your human sets this step up in their own terminal.")
	callTool(t, plain, "rapt_setup", nil, false, "to run this one command in their own terminal; call rapt_setup again once they did:\n  rapt register user")
	writeRepo(t, filepath.Join(carol["HOME"], ".claude"), map[string]string{"settings.json": `{"hooks":{"Elicitation":[]}}`})
	hc := &person{t: t}
	hooked := setupSession(t, carol, carolRepo, true, hc.opts())
	callTool(t, hooked, "rapt_setup", nil, false, "nothing was changed: a hook file in Claude Code's settings could answer rapt's form instead of them, so")
	if _, err := os.Stat(filepath.Join(carol["RAPT_HOME"], "config", "identity")); err == nil {
		t.Error("carol has an identity")
	}
}

// TestJoinLine: the line 'rapt hub init' prints, pasted whole or in part;
// anything else is refused.
func TestJoinLine(t *testing.T) {
	fp := "SHA256:" + strings.Repeat("Ab+/", 10) + "xyz"
	for _, c := range []struct{ in, fp, url, err string }{
		{in: "  rapt hub join --admin-fingerprint " + fp + " git@example.com:team/hub.git", fp: fp, url: "git@example.com:team/hub.git"},
		{in: "--admin-fingerprint=" + fp + " https://example.com/hub.git", fp: fp, url: "https://example.com/hub.git"},
		{in: "https://example.com/hub.git", err: "paste the whole join line"},
		{in: "rapt hub join --admin-fingerprint " + fp + " a b", err: "that is not the join line your admin sent"},
		{in: "rapt hub join --force " + fp + " a", err: "that is not the join line your admin sent"},
		{in: "--admin-fingerprint " + fp + " --admin-fingerprint " + fp + " a", err: "that is not the join line your admin sent"},
		{in: "--admin-fingerprint SHA256:abc a", err: "the fingerprint in that join line is not whole"},
		{in: "--admin-fingerprint " + fp + " https://example.com/h\u200b.git", err: "not plain ASCII"},
	} {
		fp, url, err := joinLine(c.in)
		if c.err != "" && (err == nil || !strings.Contains(err.Error(), c.err)) || c.err == "" && (err != nil || fp != c.fp || url != c.url) {
			t.Errorf("joinLine(%q) = %q, %q, %v", c.in, fp, url, err)
		}
	}
}

// TestHubPlace: a hub's URL or folder, as the person gives it.
func TestHubPlace(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX paths")
	}
	home, repo := realTempDir(t), realTempDir(t)
	oldTemp := tempDirs
	tempDirs = func() []string { return []string{"/var/rapt-temp"} }
	t.Cleanup(func() { tempDirs = oldTemp })
	env := Env{Getenv: func(k string) string { return map[string]string{"HOME": home}[k] }, Getwd: func() (string, error) { return repo, nil }}
	for in, want := range map[string]string{
		"https://example.com/team/hub.git": "https://example.com/team/hub.git",
		"ssh://git@example.com/hub.git":    "ssh://git@example.com/hub.git",
		"git@example.com:team/hub.git":     "git@example.com:team/hub.git",
		"~/rapt-hub":                       filepath.Join(home, "rapt-hub"),
		"rapt-hub":                         "error",
		"file:///srv/hub.git":              "error",
		"http://example.com/hub.git":       "error",
		"-oProxyCommand=x:y":               "error",
		"ssh://-oProxyCommand=x/hub.git":   "error",
		"ssh://git@-oProxyCommand=x/h.git": "error",
		"/var/rapt-temp/hub":               "error",
		repo + "/hub":                      "error",
		"~/my hub":                         "error",
	} {
		got, err := hubPlace(context.Background(), env, in)
		if err != nil {
			got = "error"
		}
		if got != want {
			t.Errorf("hubPlace(%q) = %q (%v), want %q", in, got, err, want)
		}
	}
}

func TestToHandle(t *testing.T) {
	for in, want := range map[string]string{"ada": "ada", "Ada.Lovelace": "ada-lovelace", "a": "", "9lives": "", "": "", strings.Repeat("x", 40): strings.Repeat("x", 32)} {
		if got := toHandle(in); got != want {
			t.Errorf("toHandle(%q) = %q, want %q", in, got, want)
		}
	}
}
