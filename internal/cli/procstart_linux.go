package cli

import (
	"os"
	"strconv"
	"strings"
)

// procStart is when process pid started, as a string to compare: field 22
// of /proc/<pid>/stat, in clock ticks since boot. A process that took a
// gone one's PID later has another. ok is false if pid is gone.
func procStart(pid int) (string, bool) {
	b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	i := strings.LastIndexByte(string(b), ')') // the name, field 2, may hold anything
	if err != nil || i < 0 {
		return "", false
	}
	f := strings.Fields(string(b[i+1:])) // from field 3
	if len(f) < 20 {
		return "", false
	}
	return f[19], true
}
