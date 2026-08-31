package main

import (
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"testing"
)

// acquireEphemeralPort 获取一个临时端口（让 OS 分配），用于测试。
// 调用者需确保在测试期间不释放该端口。
func acquireEphemeralPort(t *testing.T) (int, net.Listener) {
	t.Helper()
	ln, err := net.Listen("tcp", "localhost:0")
	if err != nil {
		t.Fatalf("acquire ephemeral port: %v", err)
	}
	return ln.Addr().(*net.TCPAddr).Port, ln
}

// TestProbePort_Available 验证可用端口探测返回 nil。
func TestProbePort_Available(t *testing.T) {
	// 使用 port=0 让 OS 分配一个可用端口
	ln, err := net.Listen("tcp", "localhost:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	// 先关闭，再探测——此时端口应可用
	if err := ln.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}

	if err := ProbePort("localhost", port); err != nil {
		t.Errorf("ProbePort(available port %d) = %v, want nil", port, err)
	}
}

// TestProbePort_Occupied 验证被占用端口探测返回 error。
func TestProbePort_Occupied(t *testing.T) {
	port, ln := acquireEphemeralPort(t)
	defer ln.Close()

	if err := ProbePort("localhost", port); err == nil {
		t.Errorf("ProbePort(occupied port %d) = nil, want error", port)
	}
}

// TestResolveAvailablePort_FirstAvailable 验证第一个端口即可用时直接返回。
func TestResolveAvailablePort_FirstAvailable(t *testing.T) {
	// 找一个确定可用的端口：先占后放
	ln, err := net.Listen("tcp", "localhost:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	if err := ln.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}

	got, err := ResolveAvailablePort("localhost", port, 10)
	if err != nil {
		t.Fatalf("ResolveAvailablePort = %v, want nil", err)
	}
	if got != port {
		t.Errorf("ResolveAvailablePort = %d, want %d", got, port)
	}
}

// TestResolveAvailablePort_SkipOccupied 验证跳过被占用端口，返回下一个可用。
func TestResolveAvailablePort_SkipOccupied(t *testing.T) {
	// 占用端口 P，期望从 P 开始时返回 P+1
	p1, ln1 := acquireEphemeralPort(t)
	defer ln1.Close()

	// p1+1 需要确保可用——找一个与 p1 不相邻的端口验证递增逻辑更简单
	// 这里用 P 和 P+1 都占用，看是否能返回 P+2（需确保 P+2 可用）
	p2 := p1 + 1
	ln2, err := net.Listen("tcp", fmt.Sprintf("localhost:%d", p2))
	if err != nil {
		// p2 也被占用了，跳过这个测试
		t.Skipf("port %d also occupied, skip", p2)
	}
	defer ln2.Close()

	got, err := ResolveAvailablePort("localhost", p1, 5)
	if err != nil {
		t.Fatalf("ResolveAvailablePort = %v, want nil", err)
	}
	if got <= p2 {
		t.Errorf("ResolveAvailablePort = %d, want > %d (skip occupied)", got, p2)
	}
}

// TestResolveAvailablePort_AllOccupied 验证所有端口被占用时返回 error。
// 注意：必须占用连续端口，因此先用 OS 分配一个端口，然后手动占用
// 该端口及其相邻端口。
func TestResolveAvailablePort_AllOccupied(t *testing.T) {
	// 先获取一个锚点端口
	anchor, anchorLn := acquireEphemeralPort(t)
	anchorLn.Close() // 释放，让端口可用

	// 手动占用连续 3 个端口（从 anchor 开始）
	ports := []int{anchor, anchor + 1, anchor + 2}
	listeners := make([]net.Listener, 0, len(ports))
	for _, p := range ports {
		ln, err := net.Listen("tcp", fmt.Sprintf("localhost:%d", p))
		if err != nil {
			// 该端口已被占用，清理已占用的，跳过
			for _, l := range listeners {
				l.Close()
			}
			t.Skipf("port %d already occupied, skip", p)
		}
		listeners = append(listeners, ln)
	}
	defer func() {
		for _, ln := range listeners {
			ln.Close()
		}
	}()

	// 从 anchor 开始，maxRetries=2（探测 anchor, anchor+1, anchor+2），都被占用
	_, err := ResolveAvailablePort("localhost", anchor, 2)
	if err == nil {
		t.Errorf("ResolveAvailablePort(all occupied) = nil, want error")
	}
}

// TestResolveAvailablePort_InvalidStartPort 验证非法起始端口返回 error。
func TestResolveAvailablePort_InvalidStartPort(t *testing.T) {
	_, err := ResolveAvailablePort("localhost", 0, 10)
	if err == nil {
		t.Error("ResolveAvailablePort(startPort=0) = nil, want error")
	}
	_, err = ResolveAvailablePort("localhost", 70000, 10)
	if err == nil {
		t.Error("ResolveAvailablePort(startPort=70000) = nil, want error")
	}
}

// TestWriteBackPort_PortChanged 验证端口变化时成功回写。
func TestWriteBackPort_PortChanged(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "test.conf")

	// 写入初始配置
	initial := `{"listen_port": 12345, "log_level": "info"}`
	if err := os.WriteFile(path, []byte(initial), 0o644); err != nil {
		t.Fatalf("write initial: %v", err)
	}

	// 回写新端口
	if err := WriteBackPort(path, 23456); err != nil {
		t.Fatalf("WriteBackPort = %v, want nil", err)
	}

	// 验证文件内容
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read back: %v", err)
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("parse: %v", err)
	}
	var port int
	if err := json.Unmarshal(m["listen_port"], &port); err != nil {
		t.Fatalf("parse listen_port: %v", err)
	}
	if port != 23456 {
		t.Errorf("listen_port = %d, want 23456", port)
	}
	// 验证其他字段保留
	var logLevel string
	if err := json.Unmarshal(m["log_level"], &logLevel); err != nil || logLevel != "info" {
		t.Errorf("log_level = %q, want info (field should be preserved)", logLevel)
	}
}

// TestWriteBackPort_NoChange 验证端口未变化时不写入。
func TestWriteBackPort_NoChange(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "test.conf")

	// 写入初始配置并记录 mtime
	initial := `{"listen_port": 12345}`
	if err := os.WriteFile(path, []byte(initial), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	stat1, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat: %v", err)
	}

	// 回写相同端口（不应触发写入）
	if err := WriteBackPort(path, 12345); err != nil {
		t.Fatalf("WriteBackPort = %v, want nil", err)
	}

	// 验证 mtime 未变（说明未写入）
	stat2, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat: %v", err)
	}
	if !stat1.ModTime().Equal(stat2.ModTime()) {
		t.Errorf("file was modified when port unchanged (mtime %v -> %v)", stat1.ModTime(), stat2.ModTime())
	}
}

// TestWriteBackPort_NoConfigFile 验证配置文件不存在时不报错。
func TestWriteBackPort_NoConfigFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "nonexistent.conf")

	if err := WriteBackPort(path, 12345); err != nil {
		t.Errorf("WriteBackPort(missing file) = %v, want nil", err)
	}
}

// TestResolveAvailablePort_Integration 集成测试：占用一个端口后，
// 从该端口开始探测，验证能自动跳到下一个可用端口。
func TestResolveAvailablePort_Integration(t *testing.T) {
	// 占用端口 P
	occupied, ln := acquireEphemeralPort(t)
	defer ln.Close()

	// 从 P 开始探测，maxRetries=5，期望返回 > P 的某个端口
	got, err := ResolveAvailablePort("localhost", occupied, 5)
	if err != nil {
		t.Fatalf("ResolveAvailablePort = %v, want nil", err)
	}
	if got <= occupied {
		t.Errorf("ResolveAvailablePort = %d, want > %d", got, occupied)
	}
	// 验证探测到的端口确实可用
	if err := ProbePort("localhost", got); err != nil {
		t.Errorf("resolved port %d is not actually available: %v", got, err)
	}
}

// TestWriteBackPort_AtomicWrite 验证写入是原子的（tmp + rename）。
func TestWriteBackPort_AtomicWrite(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "test.conf")

	// 写入初始配置
	initial := `{"listen_port": 12345}`
	if err := os.WriteFile(path, []byte(initial), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}

	// 回写
	if err := WriteBackPort(path, 99999); err != nil {
		t.Fatalf("WriteBackPort = %v, want nil", err)
	}

	// 验证 tmp 文件不存在（已被 rename）
	if _, err := os.Stat(path + ".tmp"); err == nil {
		t.Error("tmp file still exists after WriteBackPort")
	}

	// 验证最终文件内容
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	var m map[string]int
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("parse: %v", err)
	}
	if m["listen_port"] != 99999 {
		t.Errorf("listen_port = %d, want 99999", m["listen_port"])
	}
}

// TestProbePort_LocalhostOnly 验证仅探测 localhost，不影响实际绑定行为。
func TestProbePort_LocalhostOnly(t *testing.T) {
	// 这个测试验证 ProbePort 的行为与实际 ListenAndServe 一致
	ln, err := net.Listen("tcp", "localhost:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	ln.Close()

	// 此时端口应该可用
	if err := ProbePort("localhost", port); err != nil {
		t.Errorf("ProbePort after close = %v, want nil", err)
	}

	// 占用后应该不可用
	ln2, err := net.Listen("tcp", "localhost:"+strconv.Itoa(port))
	if err != nil {
		t.Fatalf("re-listen: %v", err)
	}
	defer ln2.Close()

	if err := ProbePort("localhost", port); err == nil {
		t.Error("ProbePort while occupied = nil, want error")
	}
}
