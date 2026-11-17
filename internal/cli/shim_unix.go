//go:build unix

package cli

import "os"

// openLock opens the shim's lock file, to lock it.
func openLock(name string) (*os.File, error) { return os.Open(name) }
