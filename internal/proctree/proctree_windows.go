package proctree

import (
	"fmt"
	"os/exec"
	"sync"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Tree is a started command in a job object of its own.
type Tree struct {
	mu  sync.Mutex
	job windows.Handle // 0 once closed: a closed handle's value can be reused
}

// Start starts cmd suspended, puts it in a new job (NewJob) and resumes it,
// so nothing it starts escapes the job. Cancelling cmd's context ends the
// job after o.Grace. o.Group is ignored: the job is the group.
func Start(cmd *exec.Cmd, o Options) (*Tree, error) {
	job, err := NewJob()
	if err != nil {
		return nil, err
	}
	t := &Tree{job: job}
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.CreationFlags |= windows.CREATE_SUSPENDED
	arm(cmd, stop{kill: t.end}, o.Grace)
	if err := cmd.Start(); err != nil {
		t.Close()
		return nil, err
	}
	if err := t.assign(uint32(cmd.Process.Pid)); err != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		t.Close()
		return nil, fmt.Errorf("put it in a job object: %w", err)
	}
	return t, nil
}

// assign puts process pid, created suspended, in the job and resumes it.
// cmd.Process holds a handle to it, so its PID can't be reused meanwhile.
func (t *Tree) assign(pid uint32) error {
	h, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE, false, pid)
	if err != nil {
		return fmt.Errorf("open it: %w", err)
	}
	defer windows.CloseHandle(h)
	if err := windows.AssignProcessToJobObject(t.job, h); err != nil {
		return err
	}
	return Resume(pid)
}

// end ends every process in the job.
func (t *Tree) end() {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.job != 0 {
		_ = windows.TerminateJobObject(t.job, 1)
	}
}

// Close ends what is left in the job, after cmd's Wait: anything cmd left
// running. Then it closes the job.
func (t *Tree) Close() {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.job != 0 {
		_ = windows.TerminateJobObject(t.job, 1)
		_ = windows.CloseHandle(t.job)
		t.job = 0
	}
}

// NewJob is a job object with JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE: when its
// last handle is closed, also by Windows when rapt exits, every process in
// it ends.
func NewJob() (windows.Handle, error) {
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return 0, fmt.Errorf("create a job object: %w", err)
	}
	var limit windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION
	limit.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
	if _, err := windows.SetInformationJobObject(job, windows.JobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(&limit)), uint32(unsafe.Sizeof(limit))); err != nil {
		_ = windows.CloseHandle(job)
		return 0, fmt.Errorf("set up the job object: %w", err)
	}
	return job, nil
}

// Resume starts the main thread of process pid, created suspended: neither
// os/exec nor conpty's Spawn keeps the thread's handle, so the thread is
// found with a Toolhelp snapshot.
func Resume(pid uint32) error {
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
