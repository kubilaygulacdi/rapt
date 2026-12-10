package integration

import "testing"

func TestCheckBin(t *testing.T) {
	tests := []struct {
		goos, path string
		refused    bool
	}{
		{"windows", `C:\Users\ada\AppData\Roaming\npm\claude.cmd`, true},
		{"windows", `C:\Users\ada\AppData\Roaming\npm\CLAUDE.CMD`, true},
		{"windows", `C:\tools\claude.bat`, true},
		{"windows", `C:\Users\ada\.local\bin\claude.exe`, false},
		{"windows", "claude", false}, // not found: running it fails instead
		{"linux", "/opt/npm/claude.cmd", false},
		{"darwin", "/usr/local/bin/claude", false},
	}
	for _, tt := range tests {
		if err := CheckBin(tt.goos, tt.path); (err != nil) != tt.refused || err != nil && err.Error() != NoCmd {
			t.Errorf("CheckBin(%s, %q) = %v, want refused %v", tt.goos, tt.path, err, tt.refused)
		}
	}
}
