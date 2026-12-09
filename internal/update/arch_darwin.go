package update

import "syscall"

// Arch is the CPU whose release to fetch: goarch, but on Apple silicon an
// amd64 rapt running under Rosetta gets the native build, as install.sh
// does.
func Arch(goarch string) string {
	if t, err := syscall.SysctlUint32("sysctl.proc_translated"); err == nil && t == 1 {
		return "arm64"
	}
	return goarch
}
