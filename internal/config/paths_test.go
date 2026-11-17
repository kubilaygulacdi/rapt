package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// a is p, a slash path, as an absolute path of this OS: on the volume of
// the temp directory on Windows, so the table runs there too.
func a(p string) string { return filepath.FromSlash(filepath.VolumeName(os.TempDir()) + p) }

func TestResolve(t *testing.T) {
	tests := []struct {
		name    string
		env     map[string]string
		want    Paths
		wantErr bool
	}{
		{
			name: "defaults under HOME",
			env:  map[string]string{"HOME": a("/home/ada")},
			want: Paths{Config: a("/home/ada/.config/rapt"), Data: a("/home/ada/.local/share/rapt")},
		},
		{
			name: "XDG vars set",
			env: map[string]string{
				"HOME":            a("/home/ada"),
				"XDG_CONFIG_HOME": a("/xdg/config"),
				"XDG_DATA_HOME":   a("/xdg/data"),
			},
			want: Paths{Config: a("/xdg/config/rapt"), Data: a("/xdg/data/rapt")},
		},
		{
			name: "only XDG_CONFIG_HOME set",
			env:  map[string]string{"HOME": a("/home/ada"), "XDG_CONFIG_HOME": a("/xdg/config")},
			want: Paths{Config: a("/xdg/config/rapt"), Data: a("/home/ada/.local/share/rapt")},
		},
		{
			name: "only XDG_DATA_HOME set",
			env:  map[string]string{"HOME": a("/home/ada"), "XDG_DATA_HOME": a("/xdg/data/")},
			want: Paths{Config: a("/home/ada/.config/rapt"), Data: a("/xdg/data/rapt")},
		},
		{
			name: "empty XDG vars count as unset",
			env:  map[string]string{"HOME": a("/home/ada"), "XDG_CONFIG_HOME": "", "XDG_DATA_HOME": ""},
			want: Paths{Config: a("/home/ada/.config/rapt"), Data: a("/home/ada/.local/share/rapt")},
		},
		{
			name: "relative XDG vars are ignored",
			env:  map[string]string{"HOME": a("/home/ada"), "XDG_CONFIG_HOME": "cfg", "XDG_DATA_HOME": "./data"},
			want: Paths{Config: a("/home/ada/.config/rapt"), Data: a("/home/ada/.local/share/rapt")},
		},
		{
			name: "RAPT_HOME wins over XDG and HOME",
			env: map[string]string{
				"RAPT_HOME":       a("/tmp/rapt-ada"),
				"HOME":            a("/home/ada"),
				"XDG_CONFIG_HOME": a("/xdg/config"),
				"XDG_DATA_HOME":   a("/xdg/data"),
			},
			want: Paths{Config: a("/tmp/rapt-ada/config"), Data: a("/tmp/rapt-ada/data")},
		},
		{
			name: "RAPT_HOME without HOME",
			env:  map[string]string{"RAPT_HOME": a("/tmp/rapt-bora/")},
			want: Paths{Config: a("/tmp/rapt-bora/config"), Data: a("/tmp/rapt-bora/data")},
		},
		{
			name: "empty RAPT_HOME counts as unset",
			env:  map[string]string{"RAPT_HOME": "", "HOME": a("/home/ada")},
			want: Paths{Config: a("/home/ada/.config/rapt"), Data: a("/home/ada/.local/share/rapt")},
		},
		{
			name: "XDG vars set without HOME",
			env:  map[string]string{"XDG_CONFIG_HOME": a("/xdg/config"), "XDG_DATA_HOME": a("/xdg/data")},
			want: Paths{Config: a("/xdg/config/rapt"), Data: a("/xdg/data/rapt")},
		},
		{
			name:    "relative RAPT_HOME",
			env:     map[string]string{"RAPT_HOME": "rapt-home", "HOME": a("/home/ada")},
			wantErr: true,
		},
		{
			name:    "no HOME and no XDG",
			env:     map[string]string{},
			wantErr: true,
		},
		{
			name:    "relative HOME",
			env:     map[string]string{"HOME": "home/ada"},
			wantErr: true,
		},
		{
			name:    "no HOME, only XDG_CONFIG_HOME",
			env:     map[string]string{"XDG_CONFIG_HOME": a("/xdg/config")},
			wantErr: true,
		},
	}
	for _, goos := range []string{"linux", "darwin"} {
		for _, tt := range tests {
			t.Run(goos+"/"+tt.name, func(t *testing.T) {
				got, err := resolve(goos, func(k string) string { return tt.env[k] })
				if tt.wantErr {
					if err == nil {
						t.Fatalf("resolve() = %+v, want an error", got)
					}
					return
				}
				if err != nil {
					t.Fatalf("resolve() error: %v", err)
				}
				if got != tt.want {
					t.Errorf("resolve() = %+v, want %+v", got, tt.want)
				}
			})
		}
	}
	_, err := resolve("linux", func(string) string { return "" })
	if want := "cannot find the home directory: HOME is not set or not absolute (set XDG_CONFIG_HOME or RAPT_HOME instead)"; err == nil || err.Error() != want {
		t.Errorf("resolve() without HOME: %v, want %q", err, want)
	}
}

// TestResolveWindows checks the Windows defaults, on any OS: HOME is not
// read there, LOCALAPPDATA is, then USERPROFILE.
func TestResolveWindows(t *testing.T) {
	local := a("/Users/ada/AppData/Local")
	tests := []struct {
		name    string
		env     map[string]string
		want    Paths
		wantErr bool
	}{
		{
			name: "under LOCALAPPDATA, not APPDATA or HOME",
			env:  map[string]string{"LOCALAPPDATA": local, "APPDATA": a("/Users/ada/AppData/Roaming"), "USERPROFILE": a("/Users/bora"), "HOME": a("/home/ada")},
			want: Paths{Config: filepath.Join(local, "rapt", "config"), Data: filepath.Join(local, "rapt", "data")},
		},
		{
			name: "USERPROFILE without LOCALAPPDATA",
			env:  map[string]string{"USERPROFILE": a("/Users/ada"), "HOME": a("/home/ada")},
			want: Paths{Config: filepath.Join(local, "rapt", "config"), Data: filepath.Join(local, "rapt", "data")},
		},
		{
			name: "relative LOCALAPPDATA is ignored",
			env:  map[string]string{"LOCALAPPDATA": "AppData", "USERPROFILE": a("/Users/ada")},
			want: Paths{Config: filepath.Join(local, "rapt", "config"), Data: filepath.Join(local, "rapt", "data")},
		},
		{
			name: "XDG vars and RAPT_HOME still win",
			env:  map[string]string{"XDG_CONFIG_HOME": a("/xdg/config"), "LOCALAPPDATA": local},
			want: Paths{Config: a("/xdg/config/rapt"), Data: filepath.Join(local, "rapt", "data")},
		},
		{
			name: "RAPT_HOME",
			env:  map[string]string{"RAPT_HOME": a("/rapt"), "LOCALAPPDATA": local},
			want: Paths{Config: a("/rapt/config"), Data: a("/rapt/data")},
		},
		{
			name:    "only HOME",
			env:     map[string]string{"HOME": a("/home/ada")},
			wantErr: true,
		},
		{
			name:    "relative USERPROFILE",
			env:     map[string]string{"USERPROFILE": "Users/ada"},
			wantErr: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := resolve("windows", func(k string) string { return tt.env[k] })
			switch {
			case tt.wantErr && (err == nil || !strings.Contains(err.Error(), "LOCALAPPDATA and USERPROFILE are not set") || !strings.Contains(err.Error(), "RAPT_HOME")):
				t.Errorf("resolve() = %+v, %v; want an error naming LOCALAPPDATA, USERPROFILE and RAPT_HOME", got, err)
			case !tt.wantErr && (err != nil || got != tt.want):
				t.Errorf("resolve() = %+v, %v; want %+v", got, err, tt.want)
			}
		})
	}
}

func TestHomeVar(t *testing.T) {
	for goos, want := range map[string]string{"linux": "HOME", "darwin": "HOME", "windows": "USERPROFILE"} {
		if got := homeVar(goos); got != want {
			t.Errorf("homeVar(%s) = %s, want %s", goos, got, want)
		}
	}
}

func TestResolveCreatesNothing(t *testing.T) {
	home := filepath.Join(t.TempDir(), "rapt")
	p, err := Resolve(func(k string) string {
		if k == "RAPT_HOME" {
			return home
		}
		return ""
	})
	if err != nil {
		t.Fatalf("Resolve() error: %v", err)
	}
	for _, dir := range []string{home, p.Config, p.Data} {
		if _, err := os.Stat(dir); !os.IsNotExist(err) {
			t.Errorf("%s exists after Resolve (stat error: %v)", dir, err)
		}
	}
}
