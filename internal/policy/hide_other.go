//go:build !linux

package policy

// HideProcess does nothing outside Linux, where /proc/<pid>/environ
// doesn't exist; see hide_linux.go.
func HideProcess() error { return nil }
