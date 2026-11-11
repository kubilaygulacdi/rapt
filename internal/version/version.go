// Package version holds the build metadata of the poke binary.
package version

import "fmt"

// Set at link time, for example:
//
//	go build -ldflags "-X github.com/kubilaygulacdi/poke/internal/version.Version=v0.1.0"
//
// A plain `go build` keeps the dev defaults.
var (
	Version = "dev"
	Commit  = "unknown"
	Date    = "unknown"
)

// String is the one-line version that `poke version` prints.
func String() string {
	return fmt.Sprintf("poke %s (commit %s, built %s)", Version, Commit, Date)
}
