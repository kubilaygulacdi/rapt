package term

import (
	"bytes"
	"encoding/binary"
	"path/filepath"
	"strings"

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
// an empty string.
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
	for _, kv := range f[argc:] {
		if kv == "" {
			break
		}
		p.Env = append(p.Env, kv)
	}
	return p
}
