package term

import (
	"bytes"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

// procs is the process table by process group, from one scan of /proc,
// shared by the calls within procsFor: the workspace checks every pane at
// once.
var procs struct {
	sync.Mutex
	at     time.Time
	groups map[int][]int
}

const procsFor = 500 * time.Millisecond

func members(pgid int) []int {
	procs.Lock()
	defer procs.Unlock()
	if time.Since(procs.at) > procsFor {
		procs.groups, procs.at = map[int][]int{}, time.Now()
		ents, _ := os.ReadDir("/proc")
		for _, e := range ents {
			pid, err := strconv.Atoi(e.Name())
			if err != nil {
				continue
			}
			// pid (comm) state ppid pgrp …; comm may hold spaces and parens.
			b, _ := os.ReadFile("/proc/" + e.Name() + "/stat")
			if i := bytes.LastIndexByte(b, ')'); i > 0 {
				if f := strings.Fields(string(b[i+1:])); len(f) > 2 {
					g, _ := strconv.Atoi(f[2])
					procs.groups[g] = append(procs.groups[g], pid)
				}
			}
		}
	}
	return procs.groups[pgid]
}

func proc(pid int) Proc {
	dir := "/proc/" + strconv.Itoa(pid) + "/"
	exe, _ := os.Readlink(dir + "exe") // the kernel's resolved path
	return Proc{Argv: nuls(os.ReadFile(dir + "cmdline")), Exe: exe, Env: nuls(os.ReadFile(dir + "environ"))}
}

// nuls splits a /proc file of NUL-terminated strings.
func nuls(b []byte, err error) []string {
	if err != nil || len(b) == 0 {
		return nil
	}
	return strings.Split(strings.TrimSuffix(string(b), "\x00"), "\x00")
}

// clockTicks is the kernel's USER_HZ, in which /proc/<pid>/stat counts a
// process's start: 100 on every Linux architecture rapt builds for.
const clockTicks = 100

// boot is when the system booted, from /proc/stat's btime, read once.
var boot = sync.OnceValue(func() time.Time {
	b, _ := os.ReadFile("/proc/stat")
	for _, l := range strings.Split(string(b), "\n") {
		if f := strings.Fields(l); len(f) == 2 && f[0] == "btime" {
			if s, err := strconv.ParseInt(f[1], 10, 64); err == nil {
				return time.Unix(s, 0)
			}
		}
	}
	return time.Time{}
})

// Created is when process pid was created, to the kernel's clock tick
// (/proc/<pid>/stat's starttime); ok is false if it has exited or can't
// be read.
func Created(pid int) (t time.Time, ok bool) {
	b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	i := bytes.LastIndexByte(b, ')')
	if err != nil || i < 0 || boot().IsZero() {
		return time.Time{}, false
	}
	// after comm: state ppid pgrp session tty tpgid flags minflt cminflt
	// majflt cmajflt utime stime cutime cstime priority nice threads
	// itrealvalue starttime
	f := strings.Fields(string(b[i+1:]))
	if len(f) < 20 {
		return time.Time{}, false
	}
	ticks, err := strconv.ParseInt(f[19], 10, 64)
	if err != nil {
		return time.Time{}, false
	}
	return boot().Add(time.Duration(ticks) * time.Second / clockTicks), true
}
