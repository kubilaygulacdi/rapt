package version

import "testing"

func TestString(t *testing.T) {
	tests := []struct {
		name                  string
		version, commit, date string
		want                  string
	}{
		{
			name:    "dev defaults",
			version: "dev", commit: "unknown", date: "unknown",
			want: "rapt dev (commit unknown, built unknown)",
		},
		{
			name:    "release build",
			version: "v0.1.0", commit: "4d5e6f7", date: "2026-11-11T10:00:00Z",
			want: "rapt v0.1.0 (commit 4d5e6f7, built 2026-11-11T10:00:00Z)",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			setVersion(t, tt.version, tt.commit, tt.date)
			if got := String(); got != tt.want {
				t.Errorf("String() = %q, want %q", got, tt.want)
			}
		})
	}
}

func setVersion(t *testing.T, version, commit, date string) {
	t.Helper()
	oldVersion, oldCommit, oldDate := Version, Commit, Date
	t.Cleanup(func() { Version, Commit, Date = oldVersion, oldCommit, oldDate })
	Version, Commit, Date = version, commit, date
}
