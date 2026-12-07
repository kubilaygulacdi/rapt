package config

import "testing"

// TestResolveOnWindows: Resolve itself, on Windows, with Windows paths.
func TestResolveOnWindows(t *testing.T) {
	env := map[string]string{"LOCALAPPDATA": `C:\Users\ada\AppData\Local`, "HOME": `C:\Users\bora`}
	p, err := Resolve(func(k string) string { return env[k] })
	if want := (Paths{Config: `C:\Users\ada\AppData\Local\rapt\config`, Data: `C:\Users\ada\AppData\Local\rapt\data`}); err != nil || p != want {
		t.Errorf("Resolve = %+v, %v; want %+v", p, err, want)
	}
	if HomeVar() != "USERPROFILE" {
		t.Errorf("HomeVar = %s, want USERPROFILE", HomeVar())
	}
}
