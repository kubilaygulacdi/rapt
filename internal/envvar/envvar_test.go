package envvar

import (
	"slices"
	"testing"
)

func TestNames(t *testing.T) {
	env := []string{"HOME=/home/ada", "Path=C:\\Windows", "=C:=C:\\Users\\ada", "PATHEXT=.EXE", "no-equals", "PATH=/usr/bin"}
	tests := []struct {
		goos, name string
		get        string
		set        []string // after Set(env, name, "x")
		same       bool     // Same(name, "PATH")
		prefix     bool     // HasPrefix(name+"=x", "PATH")
	}{
		{"linux", "PATH", "/usr/bin", []string{"HOME=/home/ada", "Path=C:\\Windows", "=C:=C:\\Users\\ada", "PATHEXT=.EXE", "no-equals", "PATH=x"}, true, true},
		{"darwin", "Path", "C:\\Windows", []string{"HOME=/home/ada", "=C:=C:\\Users\\ada", "PATHEXT=.EXE", "no-equals", "PATH=/usr/bin", "Path=x"}, false, false},
		{"windows", "PATH", "/usr/bin", []string{"HOME=/home/ada", "=C:=C:\\Users\\ada", "PATHEXT=.EXE", "no-equals", "PATH=x"}, true, true},
		{"windows", "path", "/usr/bin", []string{"HOME=/home/ada", "=C:=C:\\Users\\ada", "PATHEXT=.EXE", "no-equals", "path=x"}, true, true},
		{"windows", "=c:", "C:\\Users\\ada", []string{"HOME=/home/ada", "Path=C:\\Windows", "PATHEXT=.EXE", "no-equals", "PATH=/usr/bin", "=c:=x"}, false, false},
		{"windows", "no-equals", "", append(slices.Clone(env), "no-equals=x"), false, false},
		{"windows", "PAT", "", append(slices.Clone(env), "PAT=x"), false, false},
		{"linux", "path_extra", "", append(slices.Clone(env), "path_extra=x"), false, false},
		{"windows", "path_extra", "", append(slices.Clone(env), "path_extra=x"), false, true},
	}
	for _, tt := range tests {
		t.Run(tt.goos+" "+tt.name, func(t *testing.T) {
			n, before := Of(tt.goos), slices.Clone(env)
			if got := n.Get(env, tt.name); got != tt.get {
				t.Errorf("Get = %q, want %q", got, tt.get)
			}
			if got := n.Set(env, tt.name, "x"); !slices.Equal(got, tt.set) {
				t.Errorf("Set =\n %q\nwant\n %q", got, tt.set)
			}
			if !slices.Equal(env, before) {
				t.Errorf("Set changed its input: %q", env)
			}
			if got := n.Same(tt.name, "PATH"); got != tt.same {
				t.Errorf("Same = %v, want %v", got, tt.same)
			}
			if got := n.HasPrefix(tt.name+"=x", "PATH"); got != tt.prefix {
				t.Errorf("HasPrefix = %v, want %v", got, tt.prefix)
			}
		})
	}
	if got := Of("windows").Set(nil, "TERM", "dumb"); !slices.Equal(got, []string{"TERM=dumb"}) {
		t.Errorf("Set on nil = %q", got)
	}
}
