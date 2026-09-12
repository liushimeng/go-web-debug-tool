//go:build linux

package main

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// detachedProcAttr returns the SysProcAttr used when relaunching the daemon
// detached from the parent session. On Linux this creates a new session so
// the child survives the parent's exit.
func detachedProcAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{Setsid: true}
}

// DescendantPIDs returns the set of all descendant PIDs of rootPID reachable
// via /proc/<pid>/task/<tid>/children. The set includes rootPID itself.
//
// This is the canonical way on Linux to enumerate a process's child / grand-
// child process tree without depending on the ps binary. Used by
// KillStaleChromeOnStartup to find Chrome processes that a previous,
// SIGKILL'd GoWebDebugTool instance left behind.
//
// Returns an empty map (not an error) when /proc is unavailable; callers
// should treat absence-of-data as "no cleanup needed" rather than fatal.
func DescendantPIDs(rootPID int) map[int]struct{} {
	out := make(map[int]struct{})
	if rootPID <= 0 {
		return out
	}
	const maxDepth = 16 // safety net against pathological cycles
	queue := []int{rootPID}
	visited := make(map[int]bool)
	for len(queue) > 0 && maxDepth > 0 {
		pid := queue[0]
		queue = queue[1:]
		if visited[pid] {
			continue
		}
		visited[pid] = true
		out[pid] = struct{}{}
		queue = append(queue, readChildPIDs(pid)...)
	}
	return out
}

// readChildPIDs reads /proc/<pid>/task/*/children and returns the union of
// all listed PIDs. Multi-threaded processes have a children file per TID.
func readChildPIDs(pid int) []int {
	taskDir := filepath.Join("/proc", strconv.Itoa(pid), "task")
	entries, err := os.ReadDir(taskDir)
	if err != nil {
		return nil
	}
	seen := make(map[int]bool)
	var children []int
	for _, e := range entries {
		childrenPath := filepath.Join(taskDir, e.Name(), "children")
		f, err := os.Open(childrenPath)
		if err != nil {
			continue
		}
		scanner := bufio.NewScanner(f)
		for scanner.Scan() {
			line := strings.TrimSpace(scanner.Text())
			if line == "" {
				continue
			}
			fields := strings.Fields(line)
			for _, tok := range fields {
				cpid, err := strconv.Atoi(tok)
				if err != nil || cpid <= 0 || seen[cpid] {
					continue
				}
				seen[cpid] = true
				children = append(children, cpid)
			}
		}
		_ = f.Close()
	}
	return children
}

// IsChromeProcess 粗略判定一个 PID 的 comm 是否像 Chrome/Chromium。
// 通过读 /proc/<pid>/comm，避免引入 pgrep / shell 命令依赖。
func IsChromeProcess(pid int) bool {
	if pid <= 0 {
		return false
	}
	commBytes, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "comm"))
	if err != nil {
		return false
	}
	comm := strings.TrimSpace(string(commBytes))
	return strings.EqualFold(comm, "chrome") ||
		strings.EqualFold(comm, "chromium") ||
		strings.EqualFold(comm, "chromium-browser") ||
		strings.HasPrefix(strings.ToLower(comm), "chrome-")
}

// KillProcessTree sends SIGTERM to each PID in pids, waits up to grace, then
// SIGKILLs anything still alive. Logs progress via the provided logger.
//
// Safe to call with a nil/empty pid set — returns immediately.
func KillProcessTree(pids []int, grace time.Duration, logger *Logger) int {
	if len(pids) == 0 {
		return 0
	}
	alive := make(map[int]struct{}, len(pids))
	for _, pid := range pids {
		if pid <= 0 {
			continue
		}
		if err := syscall.Kill(pid, syscall.SIGTERM); err == nil {
			alive[pid] = struct{}{}
		} else if logger != nil && !os.IsNotExist(err) {
			logger.Debugf("SIGTERM pid=%d skipped: %v", pid, err)
		}
	}
	if len(alive) == 0 {
		return 0
	}
	if logger != nil {
		logger.Infof("kill_process_tree: sent SIGTERM to %d pids, grace=%s", len(alive), grace)
	}
	deadline := time.Now().Add(grace)
	for time.Now().Before(deadline) && len(alive) > 0 {
		for pid := range alive {
			if err := syscall.Kill(pid, 0); err != nil {
				delete(alive, pid) // process gone
			}
		}
		if len(alive) == 0 {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	killed := 0
	for pid := range alive {
		if err := syscall.Kill(pid, syscall.SIGKILL); err == nil {
			killed++
			if logger != nil {
				logger.Warnf("kill_process_tree: SIGKILL pid=%d (did not exit within grace)", pid)
			}
		}
	}
	return killed
}

// MyPID returns the current process PID (used for ancestor checks).
func MyPID() int {
	return os.Getpid()
}

// IsAncestorOf walks the process tree upward from pid and checks whether
// any of its ancestors is ancestorPID. Returns true if pid == ancestorPID.
// Used to enforce "only kill Chrome whose ancestor chain includes me".
func IsAncestorOf(pid, ancestorPID int) bool {
	if pid <= 0 || ancestorPID <= 0 {
		return false
	}
	if pid == ancestorPID {
		return true
	}
	cur := pid
	for i := 0; i < 32; i++ { // depth cap to avoid cycles
		statusBytes, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(cur), "status"))
		if err != nil {
			return false
		}
		ppid := parsePPidFromStatus(statusBytes)
		if ppid <= 0 {
			return false
		}
		if ppid == ancestorPID {
			return true
		}
		cur = ppid
	}
	return false
}

// parsePPidFromStatus extracts the PPid: line from /proc/<pid>/status.
func parsePPidFromStatus(b []byte) int {
	scanner := bufio.NewScanner(bytesReader(b))
	for scanner.Scan() {
		line := scanner.Text()
		if strings.HasPrefix(line, "PPid:") {
			fields := strings.Fields(line)
			if len(fields) >= 2 {
				n, err := strconv.Atoi(fields[1])
				if err == nil {
					return n
				}
			}
		}
	}
	return 0
}

// bytesReader is a tiny helper to keep this file dependency-light.
func bytesReader(b []byte) *bufio.Reader { return bufio.NewReader(stringsReader(b)) }

func stringsReader(s []byte) *strings.Reader { return strings.NewReader(string(s)) }

// Compile-time interface check that fmt is used so future edits don't drop it.
var _ = fmt.Sprintf