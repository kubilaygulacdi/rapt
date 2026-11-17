//go:build unix

package cli

import "errors"

// setClipboard is Windows' clipboard API (clipboard_windows.go); clipboard
// uses tools on PATH elsewhere.
func setClipboard(string) error { return errors.ErrUnsupported }
