package proctree

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// grandchild starts the test binary in spawn mode with Start and returns
// its tree and a handle to the child it started, the command's grandchild.
func grandchild(t *testing.T, ctx context.Context, grace time.Duration, env ...string) (*Tree, windows.Handle, func() error) {
	t.Helper()
	pidFile := filepath.Join(t.TempDir(), "pid")
	cmd := helper(ctx, "spawn", append(env, "PROCTREE_PID="+pidFile)...)
	tree, err := Start(cmd, Options{Grace: grace})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tree.Close)
	var pid int
	for i := 0; pid == 0; i++ {
		b, _ := os.ReadFile(pidFile)
		if pid, _ = strconv.Atoi(strings.TrimSpace(string(b))); pid == 0 && i == 200 {
			t.Fatal("the command started no child")
		}
		time.Sleep(25 * time.Millisecond)
	}
	// A handle keeps the PID from being reused before the checks below.
	h, err := windows.OpenProcess(windows.SYNCHRONIZE|windows.PROCESS_TERMINATE, false, uint32(pid))
	if err != nil {
		t.Fatalf("open the grandchild %d: %v", pid, err)
	}
	t.Cleanup(func() { windows.TerminateProcess(h, 1); windows.CloseHandle(h) })
	var list struct { // JOBOBJECT_BASIC_PROCESS_ID_LIST
		assigned, listed uint32
		ids              [16]uintptr
	}
	err = windows.QueryInformationJobObject(tree.job, windows.JobObjectBasicProcessIdList,
		uintptr(unsafe.Pointer(&list)), uint32(unsafe.Sizeof(list)), nil)
	if err != nil || !slices.Contains(list.ids[:min(list.listed, 16)], uintptr(pid)) {
		t.Fatalf("the grandchild %d is not in the job %v (%v)", pid, list.ids[:min(list.listed, 16)], err)
	}
	return tree, h, cmd.Wait
}

func ended(h windows.Handle) bool {
	ev, err := windows.WaitForSingleObject(h, 5000)
	return err == nil && ev == windows.WAIT_OBJECT_0
}

// TestCancelEndsTree cancels a command whose child sleeps on: the job ends
// both, after the grace.
func TestCancelEndsTree(t *testing.T) {
	const grace = 300 * time.Millisecond
	ctx, cancel := context.WithCancel(context.Background())
	_, h, wait := grandchild(t, ctx, grace)
	start := time.Now()
	cancel()
	if err := wait(); err == nil {
		t.Error("Wait = nil for a cancelled command")
	}
	if took := time.Since(start); took < grace || took > grace+5*time.Second {
		t.Errorf("Wait returned after %v, want just after the grace %v", took, grace)
	}
	if !ended(h) {
		t.Error("the grandchild outlived the cancelled command")
	}
}

// TestCloseEndsLeftovers runs a command that exits and leaves its child
// running: Close ends the child.
func TestCloseEndsLeftovers(t *testing.T) {
	tree, h, wait := grandchild(t, context.Background(), time.Second, "PROCTREE_EXIT=1")
	if err := wait(); err != nil {
		t.Fatal(err)
	}
	if ev, _ := windows.WaitForSingleObject(h, 0); ev != uint32(windows.WAIT_TIMEOUT) {
		t.Fatal("the grandchild ended with its parent; nothing left to test")
	}
	tree.Close()
	if !ended(h) {
		t.Error("the grandchild outlived Close")
	}
}
