//go:build !linux

package main

import (
	"os"
	"syscall"
	"time"
)

// detachedProcAttr returns the SysProcAttr used when relaunching the daemon
// detached from the parent session. On non-Linux platforms (e.g. Windows)
// the field Setsid does not exist, so a nil attr is used.
func detachedProcAttr() *syscall.SysProcAttr { return nil }

// DescendantPIDs is a no-op on non-Linux platforms. Returns an empty map.
func DescendantPIDs(rootPID int) map[int]struct{} {
	return map[int]struct{}{}
}

// IsChromeProcess returns false on non-Linux platforms.
func IsChromeProcess(pid int) bool { return false }

// KillProcessTree is a no-op on non-Linux platforms; returns 0.
func KillProcessTree(pids []int, grace time.Duration, logger *Logger) int {
	if logger != nil {
		logger.Debugf("KillProcessTree: no-op on non-linux platform")
	}
	return 0
}

// IsAncestorOf returns false on non-Linux platforms.
func IsAncestorOf(pid, ancestorPID int) bool { return false }

// MyPID returns the current process PID (used for ancestor checks).
func MyPID() int {
	return os.Getpid()
}