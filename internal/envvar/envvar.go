// Package envvar reads and sets variables in an environment list, the
// NAME=value entries os.Environ returns, comparing names the way the OS
// does: exactly on Linux and macOS, without regard to case on Windows,
// where PATH is usually spelled Path.
package envvar

import (
	"runtime"
	"strings"
)

// Names compares variable names the way one OS does.
type Names struct{ fold bool }

// Of is how goos compares names.
func Of(goos string) Names { return Names{fold: goos == "windows"} }

// Host is how this OS compares names.
var Host = Of(runtime.GOOS)

// Same reports whether a and b name the same variable.
func (n Names) Same(a, b string) bool {
	if n.fold {
		return strings.EqualFold(a, b)
	}
	return a == b
}

// HasPrefix reports whether s, a name or a NAME=value entry, starts with
// prefix, which holds no =.
func (n Names) HasPrefix(s, prefix string) bool {
	return len(s) >= len(prefix) && n.Same(s[:len(prefix)], prefix)
}

// Get is the value of name in env, "" if it has none. The last entry wins,
// as in os/exec.
func (n Names) Get(env []string, name string) (v string) {
	for _, kv := range env {
		if k, val := split(kv); n.Same(k, name) {
			v = val
		}
	}
	return v
}

// Set is a copy of env with exactly one entry for name: name=value, last.
func (n Names) Set(env []string, name, value string) []string {
	out := make([]string, 0, len(env)+1)
	for _, kv := range env {
		if k, _ := split(kv); !n.Same(k, name) {
			out = append(out, kv)
		}
	}
	return append(out, name+"="+value)
}

// split is kv's name and value; "" for an entry without =, which names
// nothing. A name may start with = on Windows, where =C: holds the working
// directory of drive C, as os/exec reads it.
func split(kv string) (k, v string) {
	i := strings.Index(kv, "=")
	if i == 0 {
		i = strings.Index(kv[1:], "=") + 1
	}
	if i <= 0 {
		return "", ""
	}
	return kv[:i], kv[i+1:]
}
