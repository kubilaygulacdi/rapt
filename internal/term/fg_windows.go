package term

import (
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Foreground is, on Windows, which has neither a foreground process group
// nor job control, every process in the pane's process tree: the child rapt
// started, and all it started in turn, by their parents' PIDs in a Toolhelp
// snapshot. A process created before its parent holds a reused PID and is
// no child of it, so it is left out. A process whose parent exited before
// rapt looked can't be reached. Env is always nil: Windows can't read
// another process's environment. nil once the child has exited or when the
// system can't tell. It reads the process table, so call it off the UI
// goroutine.
func (s *Session) Foreground() []Proc {
	c, ok := s.p.(*conPTY)
	if !ok {
		return nil
	}
	snap, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return nil
	}
	defer windows.CloseHandle(snap)
	parent, kids := map[uint32]uint32{}, map[uint32][]uint32{}
	e := windows.ProcessEntry32{Size: uint32(unsafe.Sizeof(windows.ProcessEntry32{}))}
	for err = windows.Process32First(snap, &e); err == nil; err = windows.Process32Next(snap, &e) {
		parent[e.ProcessID] = e.ParentProcessID
		kids[e.ParentProcessID] = append(kids[e.ParentProcessID], e.ProcessID)
	}
	root, ok := openProc(c.pid, parent[c.pid])
	if !ok || !root.Started.Equal(filetime(c.started)) { // gone; its PID may be another's now
		return nil
	}
	out, seen := []Proc{root}, map[uint32]bool{c.pid: true}
	for i := 0; i < len(out); i++ {
		for _, k := range kids[uint32(out[i].PID)] {
			if seen[k] {
				continue
			}
			if p, ok := openProc(k, uint32(out[i].PID)); ok && !p.Started.Before(out[i].Started) {
				seen[k] = true
				out = append(out, p)
			}
		}
	}
	return out
}

// Created is when process pid was created; ok is false if it has exited
// or can't be queried. A PID Windows gave to a newer process tells by a
// later time.
func Created(pid int) (t time.Time, ok bool) {
	p, ok := openProc(uint32(pid), 0)
	return p.Started, ok
}

// stillActive is the exit code of a process that has not exited.
const stillActive = 259

// openProc reads process pid, whose parent is parent: when it was created,
// its executable and its argv. ok is false if it has exited (a handle
// someone holds keeps it listed) or rapt may not query it.
func openProc(pid, parent uint32) (p Proc, ok bool) {
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return Proc{}, false
	}
	defer windows.CloseHandle(h)
	var code uint32
	var created, exit, kernel, user windows.Filetime
	if windows.GetExitCodeProcess(h, &code) != nil || code != stillActive ||
		windows.GetProcessTimes(h, &created, &exit, &kernel, &user) != nil {
		return Proc{}, false
	}
	p = Proc{PID: int(pid), Parent: int(parent), Started: filetime(created), Argv: commandLine(h)}
	for _, size := range []int{windows.MAX_PATH, windows.MAX_LONG_PATH} {
		buf := make([]uint16, size)
		if n := uint32(size); windows.QueryFullProcessImageName(h, 0, &buf[0], &n) == nil {
			p.Exe = windows.UTF16ToString(buf[:n])
			break
		}
	}
	return p, true
}

// commandLine is the argv of the process h, split as CommandLineToArgvW
// splits its command line, which Windows 8.1 and later return without
// reading the process's memory; nil if unreadable.
func commandLine(h windows.Handle) []string {
	buf := make([]byte, 1024)
	for range 2 {
		var n uint32
		err := windows.NtQueryInformationProcess(h, windows.ProcessCommandLineInformation, unsafe.Pointer(&buf[0]), uint32(len(buf)), &n)
		if err == nil {
			argv, err := windows.DecomposeCommandLine((*windows.NTUnicodeString)(unsafe.Pointer(&buf[0])).String())
			if err != nil || len(argv) == 0 {
				return nil
			}
			return argv
		}
		if n <= uint32(len(buf)) {
			return nil
		}
		buf = make([]byte, n)
	}
	return nil
}

func filetime(f windows.Filetime) time.Time { return time.Unix(0, f.Nanoseconds()) }
