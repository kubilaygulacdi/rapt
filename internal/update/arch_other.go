//go:build !darwin

package update

// Arch is the CPU whose release to fetch: goarch.
func Arch(goarch string) string { return goarch }
