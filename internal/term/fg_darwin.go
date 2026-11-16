package term

import (
	"bytes"
	"encoding/binary"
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

// argv reads kern.procargs2: argc, the executable's path and its NUL
// padding, then argc NUL-terminated arguments.
func argv(pid int) []string {
	b, err := unix.SysctlRaw("kern.procargs2", pid)
	if err != nil || len(b) < 4 {
		return nil
	}
	argc := int(binary.LittleEndian.Uint32(b))
	b = b[4:]
	if i := bytes.IndexByte(b, 0); i >= 0 {
		b = bytes.TrimLeft(b[i:], "\x00")
	}
	args := strings.SplitN(string(b), "\x00", argc+1)
	if argc < 1 || len(args) < argc {
		return nil
	}
	return args[:argc]
}
