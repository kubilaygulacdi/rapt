package term

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"unsafe"

	"github.com/charmbracelet/x/conpty"
	"golang.org/x/sys/windows"
)

// conPTY is a child process on a Windows pseudo-console (ConPTY, Windows
// 10 1809 and later), in a job object of its own: closing the pane, or
// rapt exiting, ends the child and everything it started.
type conPTY struct {
	c *conpty.ConPty
	// in and out are rapt's own copies of the pipe ends: conpty's Close
	// closes its handles even under a blocked Read.
	in, out *os.File
	proc    windows.Handle // closed by Wait
	job     windows.Handle
	// pid and started name the child after Wait closed its handle: the
	// root of the pane's process tree (Foreground).
	pid     uint32
	started windows.Filetime
}

func startPTY(argv []string, dir string, env []string, cols, rows int) (ptyChild, error) {
	name := argv[0]
	if filepath.Base(name) == name { // as exec.Command: look a bare name up on PATH
		var err error
		if name, err = exec.LookPath(name); err != nil {
			return nil, err
		}
	}
	c, err := conpty.New(cols, rows, 0)
	if err != nil {
		return nil, err
	}
	p := &conPTY{c: c}
	if err := p.start(name, argv, dir, env); err != nil {
		p.Close()
		return nil, err
	}
	return p, nil
}

func (p *conPTY) start(name string, argv []string, dir string, env []string) error {
	var err error
	if p.in, err = dup(p.c.InPipeWriteFd(), "conpty-in"); err != nil {
		return err
	}
	if p.out, err = dup(p.c.OutPipeReadFd(), "conpty-out"); err != nil {
		return err
	}
	if p.job, err = windows.CreateJobObject(nil, nil); err != nil {
		return fmt.Errorf("create a job object: %w", err)
	}
	var limit windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION
	limit.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
	if _, err := windows.SetInformationJobObject(p.job, windows.JobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(&limit)), uint32(unsafe.Sizeof(limit))); err != nil {
		return fmt.Errorf("set up the job object: %w", err)
	}
	// Suspended until it is in the job, so nothing it starts escapes the job.
	pid, h, err := p.c.Spawn(name, argv, &syscall.ProcAttr{Dir: dir, Env: env,
		Sys: &syscall.SysProcAttr{CreationFlags: windows.CREATE_SUSPENDED}})
	if err != nil {
		return err
	}
	p.proc, p.pid = windows.Handle(h), uint32(pid)
	var exit, kernel, user windows.Filetime
	err = windows.GetProcessTimes(p.proc, &p.started, &exit, &kernel, &user)
	if err == nil {
		err = windows.AssignProcessToJobObject(p.job, p.proc)
	}
	if err == nil {
		err = resume(uint32(pid))
	}
	if err != nil {
		_ = windows.TerminateProcess(p.proc, 1)
		_ = windows.CloseHandle(p.proc)
		return fmt.Errorf("start it in a job object: %w", err)
	}
	return nil
}

// dup is a copy of one of conpty's pipe handles, as a file rapt owns.
func dup(h uintptr, name string) (*os.File, error) {
	self, d := windows.CurrentProcess(), windows.Handle(0)
	if err := windows.DuplicateHandle(self, windows.Handle(h), self, &d, 0, false, windows.DUPLICATE_SAME_ACCESS); err != nil {
		return nil, fmt.Errorf("copy the pseudo-console's pipe: %w", err)
	}
	return os.NewFile(uintptr(d), name), nil
}

// resume starts the main thread of process pid, created suspended: Spawn
// keeps the thread's handle to itself.
func resume(pid uint32) error {
	snap, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPTHREAD, 0)
	if err != nil {
		return fmt.Errorf("list threads: %w", err)
	}
	defer windows.CloseHandle(snap)
	t := windows.ThreadEntry32{Size: uint32(unsafe.Sizeof(windows.ThreadEntry32{}))}
	for err = windows.Thread32First(snap, &t); err == nil; err = windows.Thread32Next(snap, &t) {
		if t.OwnerProcessID != pid {
			continue
		}
		h, err := windows.OpenThread(windows.THREAD_SUSPEND_RESUME, false, t.ThreadID)
		if err != nil {
			return fmt.Errorf("open its thread: %w", err)
		}
		defer windows.CloseHandle(h)
		if _, err := windows.ResumeThread(h); err != nil {
			return fmt.Errorf("resume its thread: %w", err)
		}
		return nil
	}
	return fmt.Errorf("find its thread: %w", err)
}

func (p *conPTY) Read(b []byte) (int, error)  { return p.out.Read(b) }
func (p *conPTY) Write(b []byte) (int, error) { return p.in.Write(b) }
func (p *conPTY) Resize(cols, rows int) error { return p.c.Resize(cols, rows) }

// Wait waits on the process handle, then reads the exit code.
func (p *conPTY) Wait() error {
	defer windows.CloseHandle(p.proc)
	if _, err := windows.WaitForSingleObject(p.proc, windows.INFINITE); err != nil {
		return fmt.Errorf("wait: %w", err)
	}
	var code uint32
	if err := windows.GetExitCodeProcess(p.proc, &code); err != nil {
		return fmt.Errorf("read the exit code: %w", err)
	}
	if code != 0 {
		return exitStatus(code)
	}
	return nil
}

// Hangup closes the pseudo-console, which sends its processes
// CTRL_CLOSE_EVENT. Before Windows 11 24H2 this waits until the console's
// last output is read: Session's read loop goes on reading.
func (p *conPTY) Hangup() { _ = p.c.Close() }

// Kill ends every process in the job.
func (p *conPTY) Kill() { _ = windows.TerminateJobObject(p.job, 1) }

// Close closes the job, which ends what is left in it, and the pipes.
func (p *conPTY) Close() {
	if p.job != 0 {
		_ = windows.CloseHandle(p.job)
	}
	_ = p.c.Close()
	for _, f := range []*os.File{p.in, p.out} {
		if f != nil {
			_ = f.Close()
		}
	}
}

// exitStatus is a non-zero exit code, worded as exec.ExitError words it.
type exitStatus uint32

func (e exitStatus) Error() string { return fmt.Sprintf("exit status %d", uint32(e)) }
func (e exitStatus) ExitCode() int { return int(e) }

// Size is the size of the console rapt runs in, 80 × 24 if unknown. On
// Windows f is the console's input, which has no size: its screen has.
func Size(*os.File) (cols, rows int) {
	out, err := os.OpenFile("CONOUT$", os.O_RDWR, 0)
	if err != nil {
		return 80, 24
	}
	defer out.Close()
	var info windows.ConsoleScreenBufferInfo
	if windows.GetConsoleScreenBufferInfo(windows.Handle(out.Fd()), &info) != nil {
		return 80, 24
	}
	return int(info.Window.Right-info.Window.Left) + 1, int(info.Window.Bottom-info.Window.Top) + 1
}
