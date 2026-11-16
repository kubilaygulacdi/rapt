package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestResolve(t *testing.T) {
	tests := []struct {
		name    string
		env     map[string]string
		want    Paths
		wantErr bool
	}{
		{
			name: "defaults under HOME",
			env:  map[string]string{"HOME": "/home/ada"},
			want: Paths{Config: "/home/ada/.config/rapt", Data: "/home/ada/.local/share/rapt"},
		},
		{
			name: "XDG vars set",
			env: map[string]string{
				"HOME":            "/home/ada",
				"XDG_CONFIG_HOME": "/xdg/config",
				"XDG_DATA_HOME":   "/xdg/data",
			},
			want: Paths{Config: "/xdg/config/rapt", Data: "/xdg/data/rapt"},
		},
		{
			name: "only XDG_CONFIG_HOME set",
			env:  map[string]string{"HOME": "/home/ada", "XDG_CONFIG_HOME": "/xdg/config"},
			want: Paths{Config: "/xdg/config/rapt", Data: "/home/ada/.local/share/rapt"},
		},
		{
			name: "only XDG_DATA_HOME set",
			env:  map[string]string{"HOME": "/home/ada", "XDG_DATA_HOME": "/xdg/data/"},
			want: Paths{Config: "/home/ada/.config/rapt", Data: "/xdg/data/rapt"},
		},
		{
			name: "empty XDG vars count as unset",
			env:  map[string]string{"HOME": "/home/ada", "XDG_CONFIG_HOME": "", "XDG_DATA_HOME": ""},
			want: Paths{Config: "/home/ada/.config/rapt", Data: "/home/ada/.local/share/rapt"},
		},
		{
			name: "relative XDG vars are ignored",
			env:  map[string]string{"HOME": "/home/ada", "XDG_CONFIG_HOME": "cfg", "XDG_DATA_HOME": "./data"},
			want: Paths{Config: "/home/ada/.config/rapt", Data: "/home/ada/.local/share/rapt"},
		},
		{
			name: "RAPT_HOME wins over XDG and HOME",
			env: map[string]string{
				"RAPT_HOME":       "/tmp/rapt-ada",
				"HOME":            "/home/ada",
				"XDG_CONFIG_HOME": "/xdg/config",
				"XDG_DATA_HOME":   "/xdg/data",
			},
			want: Paths{Config: "/tmp/rapt-ada/config", Data: "/tmp/rapt-ada/data"},
		},
		{
			name: "RAPT_HOME without HOME",
			env:  map[string]string{"RAPT_HOME": "/tmp/rapt-bora/"},
			want: Paths{Config: "/tmp/rapt-bora/config", Data: "/tmp/rapt-bora/data"},
		},
		{
			name: "empty RAPT_HOME counts as unset",
			env:  map[string]string{"RAPT_HOME": "", "HOME": "/home/ada"},
			want: Paths{Config: "/home/ada/.config/rapt", Data: "/home/ada/.local/share/rapt"},
		},
		{
			name: "XDG vars set without HOME",
			env:  map[string]string{"XDG_CONFIG_HOME": "/xdg/config", "XDG_DATA_HOME": "/xdg/data"},
			want: Paths{Config: "/xdg/config/rapt", Data: "/xdg/data/rapt"},
		},
		{
			name:    "relative RAPT_HOME",
			env:     map[string]string{"RAPT_HOME": "rapt-home", "HOME": "/home/ada"},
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
			env:     map[string]string{"XDG_CONFIG_HOME": "/xdg/config"},
			wantErr: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := Resolve(func(k string) string { return tt.env[k] })
			if tt.wantErr {
				if err == nil {
					t.Fatalf("Resolve() = %+v, want an error", got)
				}
				return
			}
			if err != nil {
				t.Fatalf("Resolve() error: %v", err)
			}
			if got != tt.want {
				t.Errorf("Resolve() = %+v, want %+v", got, tt.want)
			}
		})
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
