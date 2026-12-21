package term

import (
	"bytes"
	"encoding/binary"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

func members(pgid int) []int {
	ps, err := unix.SysctlKinfoProcSlice("kern.proc.pgrp", pgid)
	if err != nil {
		return nil
	}
	var out []int
	for _, p := range ps {
		out = append(out, int(p.Proc.P_pid))
	}
	return out
}

// proc reads kern.procargs2: argc, the executable's path and its NUL
// padding, then argc NUL-terminated arguments, then the environment up to
// an empty string. A process that wrote its title over its argv, as node
// does for process.title, leaves NULs where its arguments were: the
// environment starts after them.
func proc(pid int) Proc {
	b, err := unix.SysctlRaw("kern.procargs2", pid)
	if err != nil || len(b) < 4 {
		return Proc{}
	}
	argc := int(binary.LittleEndian.Uint32(b))
	exe, rest, _ := bytes.Cut(b[4:], []byte{0})
	f := strings.Split(string(bytes.TrimLeft(rest, "\x00")), "\x00")
	if argc < 1 || len(f) < argc {
		return Proc{}
	}
	p := Proc{Argv: f[:argc], Env: []string{}}
	if r, err := filepath.EvalSymlinks(string(exe)); err == nil && filepath.IsAbs(string(exe)) {
		p.Exe = r
	}
	env := f[argc:]
	for len(env) > 0 && env[0] == "" {
		env = env[1:]
	}
	for _, kv := range env {
		if kv == "" {
			break
		}
		p.Env = append(p.Env, kv)
	}
	return p
}

// Created is when process pid was created (kern.proc.pid's p_starttime);
// ok is false if it has exited or can't be read.
func Created(pid int) (t time.Time, ok bool) {
	k, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
	if err != nil || k.Proc.P_pid != int32(pid) {
		return time.Time{}, false
	}
	return time.Unix(k.Proc.P_starttime.Unix()), true
}
