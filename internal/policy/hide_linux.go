//go:build linux

package policy

import "syscall"

// HideProcess makes zenith's own process non-dumpable (PR_SET_DUMPABLE 0).
// Linux then owns its /proc/<pid> files by root, so a command the model
// runs as the same user can no longer read zenith's environment (and the
// API keys in it) from /proc/<pid>/environ, or attach a debugger to it
// (issue #13). Child processes are dumpable again after exec, and they only
// get the scrubbed environment anyway.
func HideProcess() error {
	if _, _, errno := syscall.RawSyscall(syscall.SYS_PRCTL, syscall.PR_SET_DUMPABLE, 0, 0); errno != 0 {
		return errno
	}
	return nil
}
