package main

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// ReadPID returns the PID stored in path, or 0 if the file is missing/empty.
func ReadPID(path string) (int, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return 0, nil
		}
		return 0, err
	}
	s := strings.TrimSpace(string(b))
	if s == "" {
		return 0, nil
	}
	pid, err := strconv.Atoi(s)
	if err != nil {
		return 0, fmt.Errorf("malformed PID file %s: %w", path, err)
	}
	return pid, nil
}

// WritePID writes the current pid (atomically) to path.
func WritePID(path string, pid int) error {
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, []byte(strconv.Itoa(pid)), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// ClearPID removes the PID file if present.
func ClearPID(path string) error {
	err := os.Remove(path)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

// PIDAlive reports whether the given PID is currently a running process.
func PIDAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	p, err := os.FindProcess(pid)
	if err != nil {
		return false
	}
	// signal 0 → existence check
	err = p.Signal(syscall.Signal(0))
	return err == nil
}

// KillByPID delivers SIGTERM, waits up to `wait`, then SIGKILL if still alive.
// Returns nil if the pid is now gone (or was never alive).
func KillByPID(pid int, wait time.Duration) error {
	if !PIDAlive(pid) {
		return nil
	}
	p, err := os.FindProcess(pid)
	if err != nil {
		return err
	}
	_ = p.Signal(syscall.SIGTERM)
	deadline := time.Now().Add(wait)
	for time.Now().Before(deadline) {
		if !PIDAlive(pid) {
			return nil
		}
		time.Sleep(100 * time.Millisecond)
	}
	if PIDAlive(pid) {
		_ = p.Signal(syscall.SIGKILL)
		// brief second wait
		for i := 0; i < 20; i++ {
			if !PIDAlive(pid) {
				return nil
			}
			time.Sleep(100 * time.Millisecond)
		}
	}
	if PIDAlive(pid) {
		return fmt.Errorf("process %d still alive after SIGKILL", pid)
	}
	return nil
}
