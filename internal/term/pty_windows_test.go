package term

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

func cmd(script string) []string { return []string{"cmd", "/c", script} }

func TestConPTYRoundTrip(t *testing.T) {
	dir := t.TempDir()
	s := start(t, Config{
		Argv: []string{"cmd", "/v:on", "/c", "echo ready %TERM% %COLORTERM% %FOO% %CD%& set /p line=& echo got:!line!& exit 3"},
		Dir:  dir,
		Env:  append(os.Environ(), "FOO=bar"),
		Cols: 200,
	})
	waitScreen(t, s, "ready xterm-256color truecolor bar ")
	waitScreen(t, s, filepath.Base(dir))
	if _, err := s.Write([]byte("hello\r")); err != nil {
		t.Fatal(err)
	}
	waitScreen(t, s, "got:hello")
	waitDone(t, s)
	var exit interface{ ExitCode() int }
	if err := s.Exit(); err == nil || err.Error() != "exit status 3" || !errors.As(err, &exit) || exit.ExitCode() != 3 {
		t.Errorf("Exit() = %v, want exit status 3", err)
	}
}

func TestConPTYResize(t *testing.T) {
	s := start(t, Config{
		Argv: []string{"powershell", "-NoProfile", "-Command",
			"while ($true) { 'size {0}x{1}' -f [Console]::WindowWidth,[Console]::WindowHeight; [void][Console]::ReadLine() }"},
		Env: os.Environ(), Cols: 80, Rows: 24,
	})
	waitScreen(t, s, "size 80x24")
	s.Resize(100, 30)
	// The resize and the input reach the console on different pipes: ask
	// until the new size shows.
	for deadline := time.Now().Add(10 * time.Second); !strings.Contains(screen(s.Emulator()), "size 100x30"); time.Sleep(100 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("the console never saw 100x30:\n%s", screen(s.Emulator()))
		}
		_, _ = s.Write([]byte("\r"))
	}
}

// jobProcs waits until the pane's job holds at least n processes and
// returns a handle to each, to wait on.
func jobProcs(t *testing.T, s *Session, n int) map[uint32]windows.Handle {
	t.Helper()
	var list struct {
		Assigned, Listed uint32
		IDs              [32]uintptr
	}
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		if err := windows.QueryInformationJobObject(s.p.(*conPTY).job, windows.JobObjectBasicProcessIdList,
			uintptr(unsafe.Pointer(&list)), uint32(unsafe.Sizeof(list)), nil); err != nil {
			t.Fatal(err)
		}
		if int(list.Listed) >= n {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the job holds %d processes, want %d", list.Listed, n)
		}
	}
	procs := map[uint32]windows.Handle{}
	for _, id := range list.IDs[:list.Listed] {
		h, err := windows.OpenProcess(windows.SYNCHRONIZE, false, uint32(id))
		if err != nil {
			continue // it exited meanwhile
		}
		t.Cleanup(func() { _ = windows.CloseHandle(h) })
		procs[uint32(id)] = h
	}
	return procs
}

func waitGone(t *testing.T, procs map[uint32]windows.Handle) {
	t.Helper()
	for pid, h := range procs {
		if ev, err := windows.WaitForSingleObject(h, 10000); err != nil || ev != windows.WAIT_OBJECT_0 {
			t.Errorf("process %d still runs after Close", pid)
		}
	}
}

// TestConPTYCloseEndsTree: Close ends the shell, a child on the pane's
// console and one in a console of its own, which the hangup never reaches.
func TestConPTYCloseEndsTree(t *testing.T) {
	s := start(t, Config{Argv: cmd("start /min ping -n 600 127.0.0.1& echo ready& ping -n 600 127.0.0.1"), Env: os.Environ()})
	waitScreen(t, s, "ready")
	procs := jobProcs(t, s, 3)
	s.Close()
	waitGone(t, procs)
}

// TestConPTYCloseEndsLeftovers: the shell has exited by itself, and Close
// still ends what it left behind.
func TestConPTYCloseEndsLeftovers(t *testing.T) {
	s := start(t, Config{Argv: cmd("start /min ping -n 600 127.0.0.1"), Env: os.Environ()})
	waitDone(t, s)
	procs := jobProcs(t, s, 1)
	s.Close()
	waitGone(t, procs)
}
