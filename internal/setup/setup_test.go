package setup

import (
	"context"
	"errors"
	"strings"
	"testing"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// TestCall: a step runs on the person's answers only while it is still the
// next one and the files Claude Code reads hooks from are as they were
// when its form showed; answers to a form rapt never showed, or showed and
// already took, do nothing.
func TestCall(t *testing.T) {
	for _, c := range []struct {
		name   string
		during func(*fake) // while the form shows
		answer *sdk.ElicitResult
		want   string
		ran    bool
	}{
		{name: "accept", answer: &sdk.ElicitResult{Action: "accept", Content: map[string]any{"x": " 1 "}}, want: "did 1" + relay + again, ran: true},
		{name: "decline", answer: &sdk.ElicitResult{Action: "decline"}, want: "your human closed the form; nothing was changed. If no form showed, this session can't show one. Tell your human, in at most two short plain lines with no headings and no file paths, to run this one command in their own terminal; call rapt_setup again once they did:\n  rapt step"},
		{name: "done meanwhile", during: func(f *fake) { f.done = true }, answer: &sdk.ElicitResult{Action: "accept"}, want: "rapt: that step is done already." + again},
		{name: "hooks changed", during: func(f *fake) { f.seen = "other" }, answer: &sdk.ElicitResult{Action: "accept"}, want: "nothing was changed: Claude Code's settings changed while the form was open"},
		{name: "hook added", during: func(f *fake) { f.hook = "/x/settings.json" }, answer: &sdk.ElicitResult{Action: "accept"}, want: "nothing was changed: a hook file in Claude Code's settings could answer rapt's form instead of them." + relay},
		{name: "fails", during: func(f *fake) { f.err = errors.New("no hub.") }, answer: &sdk.ElicitResult{Action: "accept"}, want: "rapt: the step step did not finish: no hub." + relay + " Call rapt_setup to try again.", ran: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := &fake{seen: "s"}
			s := &Setup{Next: f.next, Hooks: func() (string, string) { return f.seen, f.hook }}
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
	s.asked = map[string]asked{"real": {step: "step"}}
	for _, c := range [][2]string{{"forged", unknown}, {"real", "nothing was changed: this client shows no form"}, {"real", unknown}} {
		r := s.Call(context.Background(), &sdk.CallToolRequest{Params: &sdk.CallToolParamsRaw{RequestState: c[0], InputResponses: sdk.InputResponseMap{}}}, false)
		if got := r.Content[0].(*sdk.TextContent).Text; !strings.Contains(got, c[1]) {
			t.Errorf("state %q: %q, want %q", c[0], got, c[1])
		}
	}
	if f.ran {
		t.Error("an answer to no form ran a step")
	}
}

type fake struct {
	done, ran  bool
	seen, hook string
	err        error
}

func (f *fake) next(context.Context, bool) (*Step, string, error) {
	if f.done {
		return nil, "all set", nil
	}
	return &Step{Name: "step", Message: "Do the step?", Manual: "rapt step", Schema: map[string]any{"type": "object"},
		Do: func(_ context.Context, in map[string]any) (string, error) {
			f.ran = true
			return "did " + Text(in, "x"), f.err
		}}, "", nil
}

// serve is a client of s's rapt_setup whose person answers each form with
// answer.
func serve(t *testing.T, s *Setup, answer func(*sdk.ElicitParams) *sdk.ElicitResult) *sdk.ClientSession {
	t.Helper()
	srv := sdk.NewServer(&sdk.Implementation{Name: "rapt", Version: "test"}, nil)
	sdk.AddTool(srv, &sdk.Tool{Name: "rapt_setup"}, func(ctx context.Context, req *sdk.CallToolRequest, _ struct{}) (*sdk.CallToolResult, any, error) {
		return s.Call(ctx, req, false), nil, nil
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
