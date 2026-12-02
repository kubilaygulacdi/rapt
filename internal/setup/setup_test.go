package setup

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/kubilaygulacdi/rapt/internal/message"
)

// TestCall: a step runs on the person's answers only while it is still the
// next one and the files Claude Code reads hooks from are as they were
// when its form showed; answers to a form rapt never showed, or showed and
// already took, do nothing.
func TestCall(t *testing.T) {
	for _, c := range []struct {
		name     string
		unpinned bool        // a step with no Same
		during   func(*fake) // while the form shows
		answer   *sdk.ElicitResult
		want     string
		ran      bool
	}{
		{name: "accept", answer: &sdk.ElicitResult{Action: "accept", Content: map[string]any{"x": " 1 "}}, want: "did 1 (step 1)" + relay, ran: true},
		{name: "decline", answer: &sdk.ElicitResult{Action: "decline"}, want: "rapt: your human declined in rapt's form; nothing was changed." + relay},
		{name: "cancel", answer: &sdk.ElicitResult{Action: "cancel"}, want: "your human closed the form; nothing was changed. If no form showed, this session can't show one. Tell your human, in at most two short plain lines with no headings and no file paths, to run this one command in their own terminal:\n  rapt step"},
		{name: "done meanwhile", unpinned: true, during: func(f *fake) { f.done = true }, answer: &sdk.ElicitResult{Action: "accept"}, want: "rapt: that step is done already; nothing was changed."},
		{name: "a pinned step, no longer the next one", during: func(f *fake) { f.done = true }, answer: &sdk.ElicitResult{Action: "accept"}, want: "rapt: nothing was changed: what rapt's form showed changed after it showed it, so nothing was registered."},
		{name: "a pinned step, changed and no longer the next one", during: func(f *fake) { f.done, f.changed = true, errors.New("the repo changed") }, answer: &sdk.ElicitResult{Action: "accept"}, want: "rapt: nothing was changed: the repo changed."},
		{name: "settings changed, no hook", during: func(f *fake) { f.seen = "other" }, answer: &sdk.ElicitResult{Action: "accept", Content: map[string]any{"x": "2"}}, want: "did 2 (step 1)", ran: true},
		{name: "hook added", during: func(f *fake) { f.hook = "/x/settings.json" }, answer: &sdk.ElicitResult{Action: "accept"}, want: "nothing was changed: a hook file in Claude Code's settings could answer rapt's form instead of them." + relay},
		{name: "fails", during: func(f *fake) { f.err = errors.New("no hub.") }, answer: &sdk.ElicitResult{Action: "accept"}, want: "rapt: the step step did not finish: no hub." + relay + " Call the same tool to try again.", ran: true},
		{name: "fails with a path", during: func(f *fake) {
			f.err = errors.New(`open /home/ada/rapt/x: denied, "C:\\Users\\ada\\x" at SHA256:a/b https://example.com/h.git, at:/home/ada and C:/Users/ada`)
		}, answer: &sdk.ElicitResult{Action: "accept"},
			want: `did not finish: open a path: denied, "a path" at a fingerprint https://example.com/h.git, at:a path and a path.`, ran: true},
		{name: "locked", during: func(f *fake) { f.locked = true }, answer: &sdk.ElicitResult{Action: "accept"}, want: "nothing was changed: another step runs"},
		// The answers run the step the form showed, made at the call, not
		// the one made again to check it is still the next one; and only if
		// what it named is still what it showed.
		{name: "the step shown", answer: &sdk.ElicitResult{Action: "accept", Content: map[string]any{"x": "3"}}, want: "did 3 (step 1)", ran: true},
		{name: "changed meanwhile", during: func(f *fake) { f.changed = errors.New("the folder changed") }, answer: &sdk.ElicitResult{Action: "accept"}, want: "nothing was changed: the folder changed."},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := &fake{seen: "s", unpinned: c.unpinned}
			s := &Setup{Next: f.next, Hooks: func() (string, string) { return f.seen, f.hook }, Lock: f.lock}
			cs := serve(t, s, func(p *sdk.ElicitParams) *sdk.ElicitResult {
				if p.Message != "Do the step?" {
					t.Errorf("form %q", p.Message)
				}
				if c.during != nil {
					c.during(f)
				}
				return c.answer
			})
			if got := call(t, cs); !strings.Contains(got, c.want) {
				t.Errorf("rapt_setup = %q, want %q", got, c.want)
			}
			if f.ran != c.ran {
				t.Errorf("ran %v, want %v", f.ran, c.ran)
			}
		})
	}

	f := &fake{done: true}
	s := &Setup{Next: f.next, Hooks: func() (string, string) { return "", "" }}
	if got := call(t, serve(t, s, nil)); got != "all set"+relay {
		t.Errorf("done: %q", got)
	}
	// The real state is taken once: here by a call with no client to
	// have shown its form.
	s.asked = map[string]asked{"real": {step: &Step{Name: "step"}}}
	for _, c := range [][2]string{{"forged", unknown}, {"real", "nothing was changed: this client shows no form"}, {"real", unknown}} {
		r := s.Call(context.Background(), &sdk.CallToolRequest{Params: &sdk.CallToolParamsRaw{RequestState: c[0], InputResponses: sdk.InputResponseMap{}}}, Args{})
		if got := r.Content[0].(*sdk.TextContent).Text; !strings.Contains(got, c[1]) {
			t.Errorf("state %q: %q, want %q", c[0], got, c[1])
		}
	}
	if f.ran {
		t.Error("an answer to no form ran a step")
	}

	// Commands, which only a terminal can run, come as they are.
	d := Done{Text: "set up.", Commands: []string{"rapt team approve bora"}}
	if got := d.say(); got != "set up."+commands+"\n  rapt team approve bora" || strings.Contains(got, message.Relay) {
		t.Errorf("done with commands: %q", got)
	}

	// While a form is open, rapt shows no other; one left open too long
	// no longer counts.
	f.done = false
	s.asked = map[string]asked{"open": {step: &Step{Name: "step"}, at: time.Now()}}
	if got := call(t, serve(t, s, func(*sdk.ElicitParams) *sdk.ElicitResult { t.Error("a second form showed"); return nil })); got != busy {
		t.Errorf("a second form: %q", got)
	}
	s.asked["open"] = asked{step: &Step{Name: "step"}, at: time.Now().Add(-openFor - time.Minute)}
	if got := call(t, serve(t, s, func(*sdk.ElicitParams) *sdk.ElicitResult { return &sdk.ElicitResult{Action: "decline"} })); !strings.Contains(got, "your human declined") {
		t.Errorf("after the open form's time: %q", got)
	}
}

type fake struct {
	done, ran, locked bool
	unpinned          bool // the step is made with no Same
	seen, hook        string
	err, changed      error
	made              int // steps next made
}

func (f *fake) lock() (func(), error) {
	if f.locked {
		return nil, errors.New("another step runs")
	}
	return func() {}, nil
}

func (f *fake) next(context.Context, Args) (*Step, Done, error) {
	if f.done {
		return nil, Done{Text: "all set"}, nil
	}
	f.made++
	n := f.made
	same := func(context.Context) error { return f.changed }
	if f.unpinned {
		same = nil
	}
	return &Step{Name: "step", Message: "Do the step?", Manual: "rapt step", Schema: map[string]any{"type": "object"},
		Same: same,
		Do: func(_ context.Context, in map[string]any) (string, error) {
			f.ran = true
			return fmt.Sprintf("did %s (step %d)", Text(in, "x"), n), f.err
		}}, Done{}, nil
}

// serve is a client of s's rapt_setup whose person answers each form with
// answer.
func serve(t *testing.T, s *Setup, answer func(*sdk.ElicitParams) *sdk.ElicitResult) *sdk.ClientSession {
	t.Helper()
	srv := sdk.NewServer(&sdk.Implementation{Name: "rapt", Version: "test"}, nil)
	sdk.AddTool(srv, &sdk.Tool{Name: "rapt_setup"}, func(ctx context.Context, req *sdk.CallToolRequest, _ struct{}) (*sdk.CallToolResult, any, error) {
		return s.Call(ctx, req, Args{}), nil, nil
	})
	st, ct := sdk.NewInMemoryTransports()
	ss, err := srv.Connect(context.Background(), st, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ss.Close() })
	var opts *sdk.ClientOptions
	if answer != nil {
		opts = &sdk.ClientOptions{ElicitationHandler: func(_ context.Context, r *sdk.ElicitRequest) (*sdk.ElicitResult, error) { return answer(r.Params), nil }}
	}
	cs, err := sdk.NewClient(&sdk.Implementation{Name: "claude", Version: "test"}, opts).Connect(context.Background(), ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cs.Close() })
	return cs
}

func call(t *testing.T, cs *sdk.ClientSession) string {
	t.Helper()
	r, err := cs.CallTool(context.Background(), &sdk.CallToolParams{Name: "rapt_setup", Arguments: map[string]any{}})
	if err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	for _, c := range r.Content {
		b.WriteString(c.(*sdk.TextContent).Text)
	}
	return b.String()
}

// TestNick: a name's first word in plain ASCII, else its words joined.
func TestNick(t *testing.T) {
	for name, want := range map[string]string{
		"Ada Yılmaz":                  "ada",
		"Ada":                         "ada",
		"İlker Şahin":                 "ilker",
		"Çağrı Öztürk":                "cagri",
		"Ørjan Ødegård":               "orjan",
		"José Müller":                 "jose",
		"José Müller":               "jose",
		"J. Doe":                      "j-doe",
		"Ştefan-Ion":                  "stefan",
		"Æsa":                         "aesa",
		"李雷":                          "",
		"":                            "",
		"9 Lives":                     "",
		"x":                           "",
		strings.Repeat("abcdefgh", 5): strings.Repeat("abcdefgh", 4),
	} {
		if got := Nick(name); got != want {
			t.Errorf("Nick(%q) = %q, want %q", name, got, want)
		}
	}
}
