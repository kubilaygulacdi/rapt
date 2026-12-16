package integration

import (
	"errors"
	"path/filepath"
	"strings"
)

// NoCmd is why rapt refuses npm's claude.cmd (or a .bat) on Windows: for
// install and for rapt ui's shim.
const NoCmd = "rapt needs Claude Code's own claude.exe on Windows: npm's claude.cmd can't pass rapt's arguments intact. Install it with: irm https://claude.ai/install.ps1 | iex"

// CheckBin refuses a claude at path that goos runs through cmd.exe: a .cmd
// or .bat on Windows. cmd.exe re-parses its arguments, which Go does not
// escape for it: a newline in rapt's rules would end the command, and the
// quotes in its JSON would be mangled.
func CheckBin(goos, path string) error {
	if ext := strings.ToLower(filepath.Ext(path)); goos == "windows" && (ext == ".cmd" || ext == ".bat") {
		return errors.New(NoCmd)
	}
	return nil
}
