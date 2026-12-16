package cli

import (
	"bytes"
	"context"
	"io"
	"os"
	"testing"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// mcpSessionAt is mcpSession as a rapt ui pane's claude runs it ('rapt mcp
// --pane'), in wd, the repo the agent works in, with the variables of
// extra too.
func mcpSessionAt(t *testing.T, tm *team, name, wd string, extra ...map[string]string) *sdk.ClientSession {
	t.Helper()
	return mcpWith(t, tm, name, wd, nil, extra...)
}

// mcpWith is mcpSessionAt with a client of opts; wd "" has no working
// directory.
func mcpWith(t *testing.T, tm *team, name, wd string, opts *sdk.ClientOptions, extra ...map[string]string) *sdk.ClientSession {
	t.Helper()
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	home := tm.homes[name]
	done := make(chan int, 1)
	var errOut bytes.Buffer
	go func() {
		done <- Run(context.Background(), []string{"mcp", "--pane"}, Env{
			Stdout: outW, Stderr: &errOut, Stdin: inR,
			Getenv: func(k string) string {
				for _, e := range extra {
					if v, ok := e[k]; ok {
						return v
					}
				}
				return map[string]string{"RAPT_HOME": home}[k]
			},
			Environ: func() []string {
				return []string{"PATH=" + os.Getenv("PATH"), "HOME=" + home, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null"}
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
			t.Errorf("rapt mcp as %s exited %d: %s", name, code, errOut.String())
		}
	})
	return cs
}
