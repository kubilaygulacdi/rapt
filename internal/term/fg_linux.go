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
